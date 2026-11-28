//go:build !windows

package team

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func fakeTeamService() *Service {
	return NewService(&fakeDB{
		team: map[string]interface{}{"slug": "acme", "name": "Acme", "org": "org:team_acme", "scope": "mem_scope:team_acme"},
	})
}

func startAdmin(t *testing.T, path string) *AdminServer {
	t.Helper()
	srv, err := ListenAdmin(path, fakeTeamService(), nil)
	if err != nil {
		t.Fatalf("ListenAdmin: %v", err)
	}
	go func() { _ = srv.Serve() }()
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func TestPeerAllowed(t *testing.T) {
	cases := []struct {
		peer, self uint32
		want       bool
	}{
		{1000, 1000, true},
		{0, 1000, true},
		{0, 0, true},
		{1001, 1000, false},
		{65534, 1000, false},
		{1000, 0, false},
	}
	for _, c := range cases {
		if got := peerAllowed(c.peer, c.self); got != c.want {
			t.Errorf("peerAllowed(%d, %d) = %v, want %v", c.peer, c.self, got, c.want)
		}
	}
}

func TestAdminSocketRoundTripAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), AdminSocketName)
	srv := startAdmin(t, path)

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, want a 0600 socket", fi.Mode())
	}

	resp, err := SocketClient{Path: path}.Do(context.Background(), AdminRequest{Op: OpTeamShow})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resp.Err() != nil || resp.Team == nil || resp.Team.Slug != "acme" {
		t.Fatalf("team.show = %+v", resp)
	}
	resp, err = SocketClient{Path: path}.Do(context.Background(), AdminRequest{Op: "nope"})
	if err != nil || resp.Err() == nil {
		t.Fatalf("an unknown op must be an error response: %+v, %v", resp, err)
	}

	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket survives shutdown: %v", err)
	}
	if _, err := (SocketClient{Path: path}).Do(context.Background(), AdminRequest{Op: OpTeamShow}); !errors.Is(err, ErrNoServer) {
		t.Fatalf("with no server Do = %v, want ErrNoServer", err)
	}
}

func TestStaleSocketHandling(t *testing.T) {
	dir := t.TempDir()

	t.Run("a dead socket is replaced", func(t *testing.T) {
		path := filepath.Join(dir, "stale.sock")
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		l.(*net.UnixListener).SetUnlinkOnClose(false)
		_ = l.Close()
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("setup: the stale socket is gone: %v", err)
		}
		startAdmin(t, path)
	})

	t.Run("a live server is never displaced", func(t *testing.T) {
		path := filepath.Join(dir, "live.sock")
		startAdmin(t, path)
		if _, err := ListenAdmin(path, fakeTeamService(), nil); !errors.Is(err, ErrAdminRunning) {
			t.Fatalf("second ListenAdmin = %v, want ErrAdminRunning", err)
		}
	})

	t.Run("a regular file is left alone", func(t *testing.T) {
		path := filepath.Join(dir, "file.sock")
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ListenAdmin(path, fakeTeamService(), nil); err == nil {
			t.Fatal("ListenAdmin replaced a regular file")
		}
		if b, _ := os.ReadFile(path); string(b) != "x" {
			t.Fatal("the regular file was modified")
		}
	})
}

// helperEnv makes the test binary act as an admin client of another user.
const helperEnv = "REMEMBRANCES_TEAM_ADMIN_HELPER_SOCKET"

func TestAdminHelperProcess(t *testing.T) {
	path := os.Getenv(helperEnv)
	if path == "" {
		t.Skip("helper process only")
	}
	resp, err := SocketClient{Path: path}.Do(context.Background(), AdminRequest{Op: OpTeamShow})
	out, _ := json.Marshal(map[string]interface{}{"resp": resp, "err": errString(err)})
	_, _ = os.Stdout.Write(append(out, '\n'))
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestAnotherUserIsRefused connects as uid 65534 and expects the server to
// close the connection without answering. The socket is opened up to 0777 for
// the test so it is the peer check, not the file mode, that refuses.
func TestAnotherUserIsRefused(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to run a client as another uid; the uid rule itself is covered by TestPeerAllowed")
	}
	dir, err := os.MkdirTemp("/tmp", "rm-admin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, AdminSocketName)
	startAdmin(t, path)
	if err := os.Chmod(path, 0o777); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The test binary must be executable by the other user.
	bin := filepath.Join(dir, "client.test")
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bin, "-test.run=^TestAdminHelperProcess$")
	cmd.Env = append(os.Environ(), helperEnv+"="+path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	done := make(chan struct{})
	var out []byte
	go func() { out, err = cmd.Output(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the helper did not finish")
	}
	if err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out)
	}
	line := strings.SplitN(string(out), "\n", 2)[0]
	var got struct {
		Resp *AdminResponse `json:"resp"`
		Err  string         `json:"err"`
	}
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("helper output %q: %v", out, err)
	}
	if got.Resp != nil || got.Err == "" {
		t.Fatalf("another uid was answered: %+v", got)
	}
}

func TestWriteSecretFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := WriteSecretFile(path, "rmt_x_y"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v; want 0600", fi.Mode(), err)
	}
	if b, _ := os.ReadFile(path); string(b) != "rmt_x_y\n" {
		t.Fatalf("content = %q", b)
	}
	if err := WriteSecretFile(path, "other"); err == nil {
		t.Fatal("an existing file was overwritten")
	}
	if b, _ := os.ReadFile(path); string(b) != "rmt_x_y\n" {
		t.Fatal("the existing file was modified")
	}
}

func TestAdminSocketPath(t *testing.T) {
	wd, _ := os.Getwd()
	cases := []struct {
		override, db, want string
	}{
		{"/run/rm/admin.sock", "/data/x.db", "/run/rm/admin.sock"},
		{"", "/data/remembrances.db", "/data/admin.sock"},
		{"", "surrealkv:///data/remembrances.db", "/data/admin.sock"},
		{"", "rocksdb:///var/lib/rm/db", "/var/lib/rm/admin.sock"},
		{"", "./remembrances.db", filepath.Join(wd, "admin.sock")},
		{"", "memory", filepath.Join(wd, "admin.sock")},
		{"", "", filepath.Join(wd, "admin.sock")},
	}
	for _, c := range cases {
		got, err := AdminSocketPath(c.override, c.db)
		if err != nil || got != c.want {
			t.Errorf("AdminSocketPath(%q, %q) = %q, %v; want %q", c.override, c.db, got, err, c.want)
		}
	}
}
