package migratev4

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/storedetect"
)

// fakeRunner stands in for the surreal binaries.
type fakeRunner struct {
	mu       sync.Mutex
	versions map[string]string // binary -> `version` output
	calls    []call
	// servers maps a bind address to the binary started on it, so fakeSQL
	// can answer as the right side.
	servers map[string]string
	// failOn makes a subcommand ("export", "import", "start") fail.
	failOn string
}

type call struct {
	env  []string
	name string
	args []string
}

func newRunner() *fakeRunner {
	return &fakeRunner{
		versions: map[string]string{"surreal3": "3.3.5 for linux on x86_64", "surreal4": "4.0.1 for linux on x86_64"},
		servers:  map[string]string{},
	}
}

func (f *fakeRunner) Run(ctx context.Context, env []string, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{env, name, args})
	if len(args) > 0 && args[0] == f.failOn {
		return "boom", errors.New("command failed")
	}
	switch args[0] {
	case "version":
		v, ok := f.versions[name]
		if !ok {
			return "", errors.New("not found")
		}
		return v, nil
	case "export":
		return "", os.WriteFile(args[len(args)-1], []byte("-- dump\nINSERT INTO kv_memories [];\n"), 0o600)
	}
	return "ok", nil
}

func (f *fakeRunner) Start(ctx context.Context, env []string, name string, args ...string) (Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{env, name, args})
	if f.failOn == "start" {
		return nil, errors.New("cannot start")
	}
	for _, e := range env {
		if strings.HasPrefix(e, "SURREAL_BIND=") {
			f.servers["http://"+strings.TrimPrefix(e, "SURREAL_BIND=")] = name
		}
	}
	return fakeProc{}, nil
}

type fakeProc struct{}

func (fakeProc) Stop() error { return nil }

// fakeSQL answers as a 3.x source or a 4.x target holding kv_memories and
// events in test/test.
type fakeSQL struct {
	runner *fakeRunner
	counts map[string]map[string]int // binary -> table -> rows
	// targetIDs overrides the ids a search returns on the target.
	targetIDs []interface{}
	removed   []string
	defined   []string
	// rootUser simulates a source store that already defines a root user.
	rootUser string
}

func (s *fakeSQL) side(ep Endpoint) string {
	s.runner.mu.Lock()
	defer s.runner.mu.Unlock()
	if b, ok := s.runner.servers[ep.URL]; ok {
		return b
	}
	if strings.Contains(ep.URL, "source") {
		return "surreal3"
	}
	return "surreal4"
}

func (s *fakeSQL) Ready(ctx context.Context, ep Endpoint) error { return nil }

func (s *fakeSQL) Query(ctx context.Context, ep Endpoint, ns, db, sql string) ([]interface{}, error) {
	side := s.side(ep)
	switch {
	case strings.HasPrefix(sql, "DEFINE FIELD OVERWRITE value ON kv_memories"):
		s.defined = append(s.defined, ns+"/"+db+": "+sql)
		return []interface{}{nil}, nil
	case strings.HasPrefix(sql, "SELECT compatibility"), strings.HasPrefix(sql, "SELECT id FROM"):
		return []interface{}{[]interface{}{}}, nil
	case strings.HasPrefix(sql, "REMOVE USER"):
		s.removed = append(s.removed, sql)
		return []interface{}{nil}, nil
	case strings.HasPrefix(sql, "INFO FOR ROOT") && s.rootUser != "" && ep.User != s.rootUser && s.side(ep) == "surreal3":
		return nil, errors.New("HTTP 401: There was a problem with authentication")
	case strings.HasPrefix(sql, "INFO FOR ROOT"):
		return []interface{}{map[string]interface{}{"namespaces": map[string]interface{}{"test": "DEFINE NAMESPACE test"}}}, nil
	case strings.HasPrefix(sql, "INFO FOR NS"):
		return []interface{}{map[string]interface{}{"databases": map[string]interface{}{"test": "DEFINE DATABASE test"}}}, nil
	case strings.HasPrefix(sql, "INFO FOR DB"):
		return []interface{}{map[string]interface{}{"tables": map[string]interface{}{"kv_memories": "", "events": ""}}}, nil
	case strings.HasPrefix(sql, "SELECT count()"):
		for table, n := range s.counts[side] {
			if strings.Contains(sql, "`"+table+"`") {
				return []interface{}{[]interface{}{map[string]interface{}{"n": float64(n)}}}, nil
			}
		}
		return []interface{}{[]interface{}{}}, nil
	case strings.Contains(sql, "SELECT VALUE embedding FROM events"):
		return []interface{}{[]interface{}{[]interface{}{0.1, 0.2}}}, nil
	case strings.Contains(sql, "SELECT VALUE embedding"):
		return []interface{}{[]interface{}{}}, nil
	case strings.Contains(sql, "SELECT VALUE content FROM events"):
		return []interface{}{[]interface{}{"standup notes about the release"}}, nil
	case strings.Contains(sql, "SELECT VALUE id"):
		if side == "surreal4" && s.targetIDs != nil {
			return []interface{}{s.targetIDs}, nil
		}
		return []interface{}{[]interface{}{"events:a", "events:b"}}, nil
	}
	return nil, fmt.Errorf("unexpected query %q", sql)
}

func newDeps(r *fakeRunner) (Deps, *fakeSQL) {
	sql := &fakeSQL{runner: r, counts: map[string]map[string]int{
		"surreal3": {"kv_memories": 3, "events": 2},
		"surreal4": {"kv_memories": 3, "events": 2},
	}}
	return Deps{Runner: r, SQL: sql}, sql
}

func rocksSource(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "db")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"CURRENT": "MANIFEST-000005\n", "MANIFEST-000005": "m", "OPTIONS-000007": "o", "000004.log": "data"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func kv3Source(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "kv")
	if err := os.MkdirAll(filepath.Join(dir, "manifest"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 8)
	binary.BigEndian.PutUint16(b, 1)
	if err := os.WriteFile(filepath.Join(dir, "manifest", "00000000000000000000.manifest"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

var fixedNow = func() time.Time { return time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC) }

func baseOpts(src string) Options {
	return Options{
		Source:         src,
		Target:         filepath.Join(filepath.Dir(src), "db4"),
		Surreal3Binary: "surreal3",
		Surreal4Binary: "surreal4",
		Now:            fixedNow,
		DiskFree:       func(string) (uint64, error) { return 1 << 40, nil },
	}
}

func fingerprint(t *testing.T, dir string) map[string]string {
	t.Helper()
	fp, err := storedetect.Fingerprint(dir)
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

func assertUnchanged(t *testing.T, dir string, before map[string]string) {
	t.Helper()
	if same, diff := storedetect.SameFingerprint(before, fingerprint(t, dir)); !same {
		t.Fatalf("the source changed: %s", diff)
	}
}

func TestMigrateExportImportHappyPath(t *testing.T) {
	src := rocksSource(t)
	before := fingerprint(t, src)
	r := newRunner()
	deps, _ := newDeps(r)
	opts := baseOpts(src)

	rep, err := Migrate(context.Background(), deps, opts, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if len(deps.SQL.(*fakeSQL).removed) != 1 || !strings.Contains(deps.SQL.(*fakeSQL).removed[0], "migrate_") {
		t.Fatalf("the temporary root user was not removed from the target: %v", deps.SQL.(*fakeSQL).removed)
	}
	if !rep.OK || rep.SourceKind != "rocksdb" || len(rep.Tables) != 2 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	assertUnchanged(t, src, before)
	backup := src + ".backup-20261127T180000Z"
	assertUnchanged(t, backup, before)

	// The 3.x server ran on a working copy, never on the source or backup.
	var started []string
	for _, c := range r.calls {
		if len(c.args) > 0 && c.args[0] == "start" {
			started = append(started, c.name+" "+c.args[1])
		}
	}
	if len(started) != 2 || !strings.HasPrefix(started[0], "surreal3 rocksdb://") || strings.Contains(started[0], src+" ") ||
		strings.HasSuffix(started[0], "://"+src) || strings.HasSuffix(started[0], "://"+backup) {
		t.Fatalf("servers started: %v", started)
	}
	if started[1] != "surreal4 surrealkv://"+opts.Target {
		t.Fatalf("4.x server: %v", started[1])
	}

	// The report exists, 0600, and parses.
	b, err := os.ReadFile(opts.Target + ".migrate-v4-report.json")
	if err != nil {
		t.Fatal(err)
	}
	var parsed Report
	if err := json.Unmarshal(b, &parsed); err != nil || !parsed.OK {
		t.Fatalf("report: %v %+v", err, parsed)
	}
	for _, d := range rep.Dumps {
		if st, err := os.Stat(d); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("dump %s mode %v (%v)", d, st.Mode(), err)
		}
	}
}

func TestCredentialsNeverReachArgv(t *testing.T) {
	src := rocksSource(t)
	r := newRunner()
	deps, _ := newDeps(r)
	if _, err := Migrate(context.Background(), deps, baseOpts(src), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var passes []string
	for _, c := range r.calls {
		for _, e := range c.env {
			if strings.HasPrefix(e, "SURREAL_PASS=") {
				passes = append(passes, strings.TrimPrefix(e, "SURREAL_PASS="))
			}
		}
	}
	if len(passes) == 0 {
		t.Fatal("no credentials were passed through the environment")
	}
	for _, c := range r.calls {
		joined := strings.Join(c.args, " ")
		for _, p := range passes {
			if strings.Contains(joined, p) {
				t.Fatalf("a password reached argv: %s %s", c.name, joined)
			}
		}
		if strings.Contains(joined, "--pass") || strings.Contains(joined, "--password") {
			t.Fatalf("a password flag reached argv: %s", joined)
		}
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) string{"rocksdb": rocksSource, "surrealkv-3x": kv3Source} {
		t.Run(name, func(t *testing.T) {
			src := mk(t)
			before := fingerprint(t, src)
			parent := filepath.Dir(src)
			entries, _ := os.ReadDir(parent)
			r := newRunner()
			deps, _ := newDeps(r)
			opts := baseOpts(src)
			opts.DryRun = true
			rep, err := Migrate(context.Background(), deps, opts, &bytes.Buffer{})
			if err != nil || !rep.DryRun || len(rep.Plan) == 0 {
				t.Fatalf("dry run: %v %+v", err, rep)
			}
			assertUnchanged(t, src, before)
			after, _ := os.ReadDir(parent)
			if len(after) != len(entries) {
				t.Fatalf("the dry run created files next to the source: %v", after)
			}
			for _, c := range r.calls {
				if c.args[0] != "version" {
					t.Fatalf("the dry run ran %s %v", c.name, c.args)
				}
			}
		})
	}
}

func TestRefusals(t *testing.T) {
	cases := []struct {
		name string
		mod  func(t *testing.T, o *Options, r *fakeRunner)
		want error
		msg  string
	}{
		{"target exists", func(t *testing.T, o *Options, r *fakeRunner) {
			_ = os.MkdirAll(o.Target, 0o755)
		}, ErrTargetExists, ""},
		{"source is already 4.x", func(t *testing.T, o *Options, r *fakeRunner) {
			dir := kv3Source(t)
			b := make([]byte, 8)
			binary.BigEndian.PutUint16(b, 2)
			_ = os.WriteFile(filepath.Join(dir, "manifest", "00000000000000000000.manifest"), b, 0o644)
			o.Source = dir
		}, ErrNotA3xStore, "already"},
		{"source missing", func(t *testing.T, o *Options, r *fakeRunner) {
			o.Source = filepath.Join(t.TempDir(), "nothing")
		}, ErrNotA3xStore, "does not exist"},
		{"surreal3 is a 4.x binary", func(t *testing.T, o *Options, r *fakeRunner) {
			r.versions["surreal3"] = "4.0.1 for linux"
		}, ErrBinaryTooOld, ""},
		{"surreal3 too old", func(t *testing.T, o *Options, r *fakeRunner) {
			r.versions["surreal3"] = "3.1.9 for linux"
		}, ErrBinaryTooOld, ""},
		{"surreal4 is a 3.x binary", func(t *testing.T, o *Options, r *fakeRunner) {
			r.versions["surreal4"] = "3.3.5 for linux"
		}, ErrBinaryTooOld, ""},
		{"low disk", func(t *testing.T, o *Options, r *fakeRunner) {
			o.DiskFree = func(string) (uint64, error) { return 10, nil }
		}, ErrLowDisk, ""},
		{"remote without a backup", func(t *testing.T, o *Options, r *fakeRunner) {
			o.Source, o.Target = "ws://source:8000", "ws://target:8000"
		}, ErrNeedsBackupFlag, ""},
		{"remote in place", func(t *testing.T, o *Options, r *fakeRunner) {
			o.Source, o.Target, o.InPlaceExperimental, o.IHaveABackup = "ws://source:8000", "", true, true
		}, ErrInPlaceForRemote, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := rocksSource(t)
			before := fingerprint(t, src)
			r := newRunner()
			deps, _ := newDeps(r)
			opts := baseOpts(src)
			c.mod(t, &opts, r)
			_, err := Migrate(context.Background(), deps, opts, &bytes.Buffer{})
			if !errors.Is(err, c.want) || !strings.Contains(fmt.Sprint(err), c.msg) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			assertUnchanged(t, src, before)
			if _, err := os.Stat(src + ".backup-20261127T180000Z"); err == nil {
				t.Fatal("a refused run made a backup")
			}
			for _, cl := range r.calls {
				if cl.args[0] == "start" {
					t.Fatalf("a refused run started a server: %v", cl)
				}
			}
		})
	}
}

func TestBackupVerificationFailureStops(t *testing.T) {
	src := rocksSource(t)
	before := fingerprint(t, src)
	orig := verifyBackup
	verifyBackup = func(string, string, map[string]string) (int, error) {
		return 0, fmt.Errorf("%w (changed 000004.log)", ErrBackupMismatch)
	}
	defer func() { verifyBackup = orig }()

	r := newRunner()
	deps, _ := newDeps(r)
	_, err := Migrate(context.Background(), deps, baseOpts(src), &bytes.Buffer{})
	if !errors.Is(err, ErrBackupMismatch) {
		t.Fatalf("got %v", err)
	}
	assertUnchanged(t, src, before)
	for _, c := range r.calls {
		if c.args[0] == "start" || c.args[0] == "export" {
			t.Fatalf("the run went on after a failed backup: %v", c)
		}
	}
}

func TestCountMismatchFails(t *testing.T) {
	src := rocksSource(t)
	r := newRunner()
	deps, sql := newDeps(r)
	sql.counts["surreal4"]["events"] = 1
	opts := baseOpts(src)
	rep, err := Migrate(context.Background(), deps, opts, &bytes.Buffer{})
	if !errors.Is(err, ErrCountMismatch) || rep.OK || len(rep.CountMismatch) != 1 {
		t.Fatalf("got %v %+v", err, rep)
	}
	if _, err := os.Stat(opts.Target + ".migrate-v4-report.json"); err != nil {
		t.Fatal("a failed verification must still write the report")
	}
}

func TestSearchParityMismatchFails(t *testing.T) {
	src := rocksSource(t)
	r := newRunner()
	deps, sql := newDeps(r)
	sql.targetIDs = []interface{}{"events:a"}
	rep, err := Migrate(context.Background(), deps, baseOpts(src), &bytes.Buffer{})
	if err == nil || rep.OK || !strings.Contains(err.Error(), "parity") {
		t.Fatalf("got %v %+v", err, rep)
	}
}

func TestExportFailureStops(t *testing.T) {
	src := rocksSource(t)
	before := fingerprint(t, src)
	r := newRunner()
	r.failOn = "export"
	deps, _ := newDeps(r)
	opts := baseOpts(src)
	if _, err := Migrate(context.Background(), deps, opts, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "export") {
		t.Fatalf("got %v", err)
	}
	assertUnchanged(t, src, before)
	if _, err := os.Stat(opts.Target); err == nil {
		t.Fatal("the target was created although the export failed")
	}
}

func TestInPlaceExperimental(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) string{"rocksdb": rocksSource, "surrealkv-3x": kv3Source} {
		t.Run(name, func(t *testing.T) {
			src := mk(t)
			before := fingerprint(t, src)
			r := newRunner()
			deps, _ := newDeps(r)
			opts := baseOpts(src)
			opts.Target = ""
			opts.InPlaceExperimental = true
			rep, err := Migrate(context.Background(), deps, opts, &bytes.Buffer{})
			if err != nil || rep.Mode != "in-place-experimental" {
				t.Fatalf("%v %+v", err, rep)
			}
			assertUnchanged(t, rep.BackupPath, before)
			var start *call
			for i := range r.calls {
				if r.calls[i].args[0] == "start" {
					start = &r.calls[i]
				}
			}
			if start == nil || start.name != "surreal4" || start.args[1] != "surrealkv://"+src {
				t.Fatalf("in-place start: %+v", start)
			}
			if !strings.Contains(strings.Join(start.env, " "), "SURREAL_EXPERIMENTAL_UPGRADE_FROM_3X=true") {
				t.Fatalf("the upgrade flag was not set: %v", start.env)
			}
			defined := deps.SQL.(*fakeSQL).defined
			if len(defined) != 1 || !strings.Contains(defined[0], "test/test: "+migrations.KVValueFieldStatement) {
				t.Fatalf("the v8 kv_memories.value definition was not re-applied: %v", defined)
			}
		})
	}
}

func TestRemoteExportImport(t *testing.T) {
	r := newRunner()
	deps, _ := newDeps(r)
	opts := Options{
		Source: "ws://source:8000", Target: "wss://target:8000/rpc",
		Surreal3Binary: "surreal3", Surreal4Binary: "surreal4",
		SourceUser: "root", SourcePass: "s3cret", TargetUser: "root", TargetPass: "t0ps3cret",
		IHaveABackup: true, WorkDir: t.TempDir(), ReportPath: filepath.Join(t.TempDir(), "r.json"), Now: fixedNow,
	}
	var out bytes.Buffer
	rep, err := Migrate(context.Background(), deps, opts, &out)
	if err != nil || !rep.OK {
		t.Fatalf("%v %+v", err, rep)
	}
	if !strings.Contains(out.String(), "RUNBOOK") {
		t.Error("the runbook warning was not printed")
	}
	for _, c := range r.calls {
		joined := strings.Join(c.args, " ")
		if strings.Contains(joined, "s3cret") || strings.Contains(joined, "t0ps3cret") {
			t.Fatalf("a password reached argv: %s", joined)
		}
		if c.args[0] == "import" && !strings.Contains(joined, "https://target:8000") {
			t.Fatalf("import endpoint: %s", joined)
		}
	}
}

func TestRewriteDump(t *testing.T) {
	in := "DEFINE FIELD value ON kv_memories TYPE any FLEXIBLE PERMISSIONS FULL;\nDEFINE FIELD md ON t TYPE object FLEXIBLE;\n"
	out, changes := RewriteDump(in)
	if strings.Contains(out, "any FLEXIBLE") || !strings.Contains(out, "TYPE object FLEXIBLE") || len(changes) != 1 {
		t.Fatalf("%q %v", out, changes)
	}
	if again, ch := RewriteDump(out); again != out || len(ch) != 0 {
		t.Fatal("RewriteDump is not idempotent")
	}
}

func TestFreeSpaceCoversThePeak(t *testing.T) {
	src := rocksSource(t)
	size, _ := treeSize(src)
	need := uint64(FreeSpaceMargin * 3 * float64(size))
	for _, c := range []struct {
		free uint64
		ok   bool
	}{{need - 1, false}, {need + 1, true}} {
		r := newRunner()
		deps, _ := newDeps(r)
		opts := baseOpts(src)
		opts.DryRun = true
		opts.DiskFree = func(string) (uint64, error) { return c.free, nil }
		_, err := Migrate(context.Background(), deps, opts, &bytes.Buffer{})
		if c.ok != (err == nil) || (!c.ok && !errors.Is(err, ErrLowDisk)) {
			t.Errorf("free %d (need %d): %v", c.free, need, err)
		}
	}
}

func TestTheWorkingCopyIsGoneBeforeTheImportAndTheTargetIsRechecked(t *testing.T) {
	src := rocksSource(t)
	r := newRunner()
	deps, _ := newDeps(r)
	opts := baseOpts(src)
	calls := 0
	opts.DiskFree = func(string) (uint64, error) {
		calls++
		if calls == 1 {
			return 1 << 40, nil
		}
		return 1, nil // the re-check after the export
	}
	_, err := Migrate(context.Background(), deps, opts, &bytes.Buffer{})
	if !errors.Is(err, ErrLowDisk) || !strings.Contains(err.Error(), "nothing was imported") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(opts.Target); err == nil {
		t.Fatal("the target was created despite the failed re-check")
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(opts.Target), ".db4.migrate-v4-*", "source-copy"))
	if len(matches) != 0 {
		t.Fatalf("the working copy was not deleted after the export: %v", matches)
	}
	for _, c := range r.calls {
		if c.args[0] == "import" {
			t.Fatal("an import ran after the failed re-check")
		}
	}
}

func TestASourceWithRootUsersNeedsItsCredentials(t *testing.T) {
	src := rocksSource(t)
	r := newRunner()
	deps, sql := newDeps(r)
	sql.rootUser = "root"
	_, err := Migrate(context.Background(), deps, baseOpts(src), &bytes.Buffer{})
	if !errors.Is(err, ErrSourceAuth) || !strings.Contains(err.Error(), "--source-user") || !strings.Contains(err.Error(), "--source-pass") {
		t.Fatalf("got %v", err)
	}
	for _, c := range r.calls {
		if c.args[0] == "export" {
			t.Fatal("an export ran with refused credentials")
		}
	}

	r = newRunner()
	deps, sql = newDeps(r)
	sql.rootUser = "root"
	opts := baseOpts(src)
	opts.Target += "-2"
	opts.Now = func() time.Time { return fixedNow().Add(time.Minute) }
	opts.SourceUser, opts.SourcePass = "root", "hunter2"
	if _, err := Migrate(context.Background(), deps, opts, &bytes.Buffer{}); err != nil {
		t.Fatalf("with the store's credentials: %v", err)
	}
	for _, c := range r.calls {
		if strings.Contains(strings.Join(c.args, " "), "hunter2") {
			t.Fatal("the source password reached argv")
		}
	}
}

func TestResolveSecret(t *testing.T) {
	t.Setenv("MV4_TEST_PASS", "from-env")
	t.Setenv("MV4_FALLBACK", "from-fallback")
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	_ = os.WriteFile(good, []byte("from-file\nignored\n"), 0o600)
	loose := filepath.Join(dir, "loose")
	_ = os.WriteFile(loose, []byte("x"), 0o644)

	for spec, want := range map[string]string{"env:MV4_TEST_PASS": "from-env", "file:" + good: "from-file", "": "from-fallback"} {
		if got, err := ResolveSecret(spec, "MV4_FALLBACK"); err != nil || got != want {
			t.Errorf("ResolveSecret(%q) = %q, %v", spec, got, err)
		}
	}
	for _, spec := range []string{"hunter2", "file:" + loose, "env:MV4_UNSET_VAR"} {
		if _, err := ResolveSecret(spec, ""); err == nil {
			t.Errorf("ResolveSecret(%q) accepted it", spec)
		}
	}
}
