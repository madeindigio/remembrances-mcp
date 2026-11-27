//go:build integration

package migratev4

// End-to-end migrate-v4 against real binaries.
//
//	go test -tags integration -run TestMigrateV4EndToEnd ./internal/storage/migratev4/
//
// Needs:
//   - the 3.x embedded library (the default internal/embedded/libs/.../cpu
//     copy), which writes the RocksDB fixture; with the 4.x library loaded
//     the test is skipped, because 4.x cannot write a 3.x store;
//   - a SurrealDB 3.x and a 4.x `surreal` binary: MIGRATEV4_SURREAL3 and
//     MIGRATEV4_SURREAL4, or Docker, from which the test copies /surreal out
//     of surrealdb/surrealdb:v3.3.5 and :v4.0.1 into a temp dir. Binaries are
//     never written into the repository.
//
// It builds a RocksDB datastore through the storage layer (schema at the
// current version, facts, vectors, events, an entity), runs Migrate, then
// opens the SurrealKV result on a 4.x server through the storage layer and
// checks the rows and a vector and a full-text search.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/storedetect"
	"github.com/madeindigio/remembrances-mcp/v2/internal/surrealembedded"
)

func binaryFor(t *testing.T, env, image string) string {
	t.Helper()
	if os.Getenv("SURREALDB_URL") != "" {
		t.Skip("migrate-v4 is exercised by the embedded run of the suite")
	}
	if p := os.Getenv(env); p != "" {
		return p
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skipf("set %s or install docker", env)
	}
	dir := t.TempDir()
	out, err := exec.Command("docker", "create", image).Output()
	if err != nil {
		t.Skipf("docker create %s: %v", image, err)
	}
	id := string(bytes.TrimSpace(out))
	defer exec.Command("docker", "rm", id).Run()
	dst := filepath.Join(dir, "surreal")
	if out, err := exec.Command("docker", "cp", id+":/surreal", dst).CombinedOutput(); err != nil {
		t.Skipf("docker cp: %v %s", err, out)
	}
	return dst
}

func vec(axis int) []float32 {
	v := make([]float32, storage.EmbeddingDimension())
	v[axis%len(v)] = 1
	return v
}

func TestMigrateV4EndToEnd(t *testing.T) {
	ctx := context.Background()
	if v, ok, _ := surrealembedded.EngineVersion(ctx); ok {
		t.Skipf("the loaded embedded engine is %s; the fixture needs the 3.x library", v)
	}
	s3 := binaryFor(t, "MIGRATEV4_SURREAL3", "surrealdb/surrealdb:v3.3.5")
	s4 := binaryFor(t, "MIGRATEV4_SURREAL4", "surrealdb/surrealdb:v4.0.1")

	root := t.TempDir()
	src := filepath.Join(root, "remembrances.db")

	// 1. A 3.x RocksDB datastore written by the storage layer, in a child
	// process: RocksDB keeps writing (flush, compaction) until the process
	// that opened it exits, so the fingerprint is taken only after that.
	child := exec.Command(os.Args[0], "-test.run", "^TestBuildRocksDBFixture$", "-test.v")
	child.Env = append(os.Environ(), "MIGRATEV4_FIXTURE="+src)
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("building the fixture failed: %v\n%s", err, out)
	}

	if kind, _ := storedetect.Detect(src); kind != storedetect.RocksDB {
		t.Fatalf("the fixture is %v, not RocksDB", kind)
	}
	before, _ := storedetect.Fingerprint(src)

	// 2. Dry run, then the real run.
	target := filepath.Join(root, "remembrances4.db")
	deps := Deps{Runner: ExecRunner{}, SQL: HTTPSQL{}}
	opts := Options{Source: src, Target: target, Surreal3Binary: s3, Surreal4Binary: s4, DryRun: true}
	var out bytes.Buffer
	if _, err := Migrate(ctx, deps, opts, &out); err != nil {
		t.Fatalf("dry run: %v\n%s", err, out.String())
	}
	if same, diff := storedetect.SameFingerprint(before, mustFP(t, src)); !same {
		t.Fatalf("the dry run changed the source: %s", diff)
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatal("the dry run created the target")
	}

	opts.DryRun = false
	out.Reset()
	rep, err := Migrate(ctx, deps, opts, &out)
	t.Log(out.String())
	if err != nil {
		t.Fatalf("migrate-v4: %v", err)
	}
	if same, diff := storedetect.SameFingerprint(before, mustFP(t, src)); !same {
		t.Fatalf("migrate-v4 changed the source: %s", diff)
	}
	if same, diff := storedetect.SameFingerprint(before, mustFP(t, rep.BackupPath)); !same {
		t.Fatalf("the backup differs from the source: %s", diff)
	}
	if kind, _ := storedetect.Detect(target); kind != storedetect.SurrealKV4 {
		t.Fatalf("the target is %v", kind)
	}

	// 3. Open the result on a 4.x server through the storage layer.
	port, _ := freePort()
	srv := exec.Command(s4, "start", "surrealkv://"+target)
	srv.Env = append(os.Environ(), "SURREAL_USER=root", "SURREAL_PASS=root", "SURREAL_BIND=127.0.0.1:"+strconv.Itoa(port), "SURREAL_LOG=warn")
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Process.Kill(); _ = srv.Wait() }()
	rctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := (HTTPSQL{}).Ready(rctx, Endpoint{URL: fmt.Sprintf("http://127.0.0.1:%d", port)}); err != nil {
		t.Fatal(err)
	}
	st4 := storage.NewSurrealDBStorage(&storage.ConnectionConfig{
		URL: fmt.Sprintf("ws://127.0.0.1:%d", port), Username: "root", Password: "root",
		Namespace: "remembrances", Database: "main",
	})
	if err := st4.Connect(ctx); err != nil {
		t.Fatalf("connect to the migrated store: %v", err)
	}
	defer st4.Close()
	if err := st4.InitializeSchema(ctx); err != nil {
		t.Fatalf("schema on the migrated store: %v", err)
	}
	facts, err := st4.ListFacts(ctx, "alice")
	if err != nil || len(facts) != 3 {
		t.Fatalf("facts after the migration: %v %v", facts, err)
	}
	similar, err := st4.SearchSimilar(ctx, "alice", vec(1), 1)
	if err != nil || len(similar) != 1 || similar[0].Content != "note 1" {
		t.Fatalf("vector search after the migration: %+v %v", similar, err)
	}
	events, err := st4.SearchEvents(ctx, storage.EventSearchParams{UserID: "alice", Query: "deploy", Limit: 10})
	if err != nil || len(events) != 2 {
		t.Fatalf("full-text search after the migration: %+v %v", events, err)
	}
	if e, err := st4.GetEntity(ctx, "Alice"); err != nil || e == nil {
		t.Fatalf("entity after the migration: %+v %v", e, err)
	}
}

func mustFP(t *testing.T, dir string) map[string]string {
	t.Helper()
	fp, err := storedetect.Fingerprint(dir)
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

// TestBuildRocksDBFixture is the child half of TestMigrateV4EndToEnd; it only
// runs when MIGRATEV4_FIXTURE names the directory to write.
func TestBuildRocksDBFixture(t *testing.T) {
	src := os.Getenv("MIGRATEV4_FIXTURE")
	if src == "" {
		t.Skip("run by TestMigrateV4EndToEnd")
	}
	ctx := context.Background()
	st := storage.NewSurrealDBStorage(&storage.ConnectionConfig{DBPath: src, Namespace: "remembrances", Database: "main", UseEmbeddedLibs: true})
	if err := st.Connect(ctx); err != nil {
		t.Fatalf("open the 3.x fixture: %v", err)
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("schema: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := st.SaveFact(ctx, "alice", fmt.Sprintf("k%d", i), "v"); err != nil {
			t.Fatal(err)
		}
		if err := st.IndexVector(ctx, "alice", fmt.Sprintf("note %d", i), vec(i), nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{"deploy pipeline failed during release", "weekly standup notes", "deploy checklist reviewed"} {
		if _, _, err := st.SaveEvent(ctx, "alice", "work", c, vec(7), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateEntity(ctx, "person", "Alice", nil); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
}

// TestMigrateV4InPlaceExperimental runs --in-place-experimental on a RocksDB
// fixture: the backup must equal the original bytes, and the upgraded store
// must hold the same rows.
func TestMigrateV4InPlaceExperimental(t *testing.T) {
	ctx := context.Background()
	if v, ok, _ := surrealembedded.EngineVersion(ctx); ok {
		t.Skipf("the loaded embedded engine is %s; the fixture needs the 3.x library", v)
	}
	s4 := binaryFor(t, "MIGRATEV4_SURREAL4", "surrealdb/surrealdb:v4.0.1")
	src := filepath.Join(t.TempDir(), "remembrances.db")
	child := exec.Command(os.Args[0], "-test.run", "^TestBuildRocksDBFixture$", "-test.v")
	child.Env = append(os.Environ(), "MIGRATEV4_FIXTURE="+src)
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("building the fixture failed: %v\n%s", err, out)
	}
	before := mustFP(t, src)

	var out bytes.Buffer
	rep, err := Migrate(ctx, Deps{Runner: ExecRunner{}, SQL: HTTPSQL{}},
		Options{Source: src, Surreal4Binary: s4, InPlaceExperimental: true}, &out)
	t.Log(out.String())
	if err != nil {
		t.Fatalf("in-place: %v", err)
	}
	if same, diff := storedetect.SameFingerprint(before, mustFP(t, rep.BackupPath)); !same {
		t.Fatalf("the backup differs from the original: %s", diff)
	}
	counts := map[string]int{}
	for _, tc := range rep.Tables {
		counts[tc.Table] = tc.Target
	}
	if counts["kv_memories"] != 3 || counts["events"] != 3 || counts["vector_memories"] != 3 {
		t.Fatalf("rows after the in-place upgrade: %v", counts)
	}
	kind, _ := storedetect.Detect(src)
	t.Logf("the upgraded store is now %v", kind)
	found := false
	for _, r := range rep.DumpRewrites {
		found = found || strings.Contains(r, "kv_memories.value")
	}
	if !found {
		t.Fatalf("the v8 kv_memories.value definition was not re-applied: %v", rep.DumpRewrites)
	}

	// The upgraded catalog holds the 4.x-parsable definition: open it again
	// and read the field back.
	port, _ := freePort()
	srv := exec.Command(s4, "start", "surrealkv://"+src)
	srv.Env = append(os.Environ(), "SURREAL_USER=root", "SURREAL_PASS=root", "SURREAL_BIND=127.0.0.1:"+strconv.Itoa(port), "SURREAL_LOG=warn")
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Process.Kill(); _ = srv.Wait() }()
	ep := Endpoint{URL: fmt.Sprintf("http://127.0.0.1:%d", port), User: "root", Pass: "root"}
	rctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := (HTTPSQL{}).Ready(rctx, ep); err != nil {
		t.Fatal(err)
	}
	res, err := (HTTPSQL{}).Query(ctx, ep, "remembrances", "main", "INFO FOR TABLE kv_memories;")
	if err != nil {
		t.Fatal(err)
	}
	def := fmt.Sprint(res[0].(map[string]interface{})["fields"].(map[string]interface{})["value"])
	t.Logf("kv_memories.value after the upgrade: %s", def)
	if strings.Contains(def, "any FLEXIBLE") {
		t.Fatalf("the upgraded catalog still holds %s", def)
	}
}
