//go:build integration

package storage

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestConnectRefusesARemote3xServer checks that a remote SurrealDB 3.x
// server is refused with ErrOutdatedRemote and a pointer at migrate-v4.
// It needs a 3.x server in SURREALDB3_URL (SURREALDB3_USER and
// SURREALDB3_PASS, default root) and is skipped without one.
func TestConnectRefusesARemote3xServer(t *testing.T) {
	url := envOrEmpty("SURREALDB3_URL")
	if url == "" {
		t.Skip("SURREALDB3_URL is not set")
	}
	st := NewSurrealDBStorage(&ConnectionConfig{
		URL:       url,
		Username:  envOr("SURREALDB3_USER", "root"),
		Password:  envOr("SURREALDB3_PASS", "root"),
		Namespace: "itest",
		Database:  "remote_version",
	})
	err := st.Connect(context.Background())
	if err == nil {
		_ = st.Close()
		t.Fatal("a 3.x server was accepted")
	}
	if !errors.Is(err, ErrOutdatedRemote) {
		t.Fatalf("error = %v, want ErrOutdatedRemote", err)
	}
	if !strings.Contains(err.Error(), "migrate-v4") {
		t.Errorf("the refusal does not point at migrate-v4: %v", err)
	}
}
