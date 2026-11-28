package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseExpiry(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		in      string
		want    *time.Time
		wantErr bool
	}{
		{"", nil, false},
		{"never", nil, false},
		{"72h", ptr(now.Add(72 * time.Hour)), false},
		{"30d", ptr(now.Add(30 * 24 * time.Hour)), false},
		{"2026-12-31T00:00:00Z", ptr(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)), false},
		{"2026-01-01T00:00:00Z", nil, true},
		{"-5h", nil, true},
		{"0d", nil, true},
		{"soon", nil, true},
	}
	for _, c := range cases {
		got, err := parseExpiry(c.in, now)
		if (err != nil) != c.wantErr {
			t.Errorf("parseExpiry(%q) error = %v, wantErr %v", c.in, err, c.wantErr)
			continue
		}
		if (got == nil) != (c.want == nil) || (got != nil && !got.Equal(*c.want)) {
			t.Errorf("parseExpiry(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func ptr(t time.Time) *time.Time { return &t }

func TestTeamCLIUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}, {"token"}, {"token", "revoke"}, {"invite", "nope"}} {
		var out, errOut bytes.Buffer
		cli := &teamCLI{stdout: &out, stderr: &errOut}
		if code := cli.run(context.Background(), args); code != 2 {
			t.Errorf("run(%v) = %d, want 2", args, code)
		}
		if out.Len() != 0 {
			t.Errorf("run(%v) wrote to stdout: %q", args, out.String())
		}
	}
}

func TestEmitSecret(t *testing.T) {
	var out, errOut bytes.Buffer
	cli := &teamCLI{stdout: &out, stderr: &errOut}
	if code := cli.emitSecret("", "rmt_a_b", "team token"); code != 0 || out.String() != "rmt_a_b\n" {
		t.Fatalf("stdout path: code %d, stdout %q", code, out.String())
	}
	if strings.Contains(errOut.String(), "rmt_a_b") {
		t.Fatal("the secret reached stderr")
	}

	out.Reset()
	path := filepath.Join(t.TempDir(), "tok")
	if code := cli.emitSecret(path, "rmt_c_d", "team token"); code != 0 || out.Len() != 0 {
		t.Fatalf("file path: code %d, stdout %q", code, out.String())
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode %v, %v", fi.Mode(), err)
	}
	if code := cli.emitSecret(path, "rmt_e_f", "team token"); code == 0 {
		t.Fatal("an existing token file was overwritten")
	}
}
