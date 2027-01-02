//go:build integration

package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
)

// grant.perms takes the four permissions and nothing else, in a new datastore
// and in one that v3.1.1 created, and the rows that were there stay.
func TestGrantPermissionsCanBeWritten(t *testing.T) {
	tn := newTenants(t)
	ctx := context.Background()
	n := 0
	write := func(perms string) error {
		n++
		_, err := tn.st.Query(ctx, fmt.Sprintf(
			"CREATE `grant` SET org = org:a, scope = mem_scope:a1, principal_kind = 'user', principal = 'p%d', perms = %s", n, perms), nil)
		return err
	}
	check := func(when string) {
		t.Helper()
		for _, ok := range []string{"[]", "['read']", "['share', 'delete', 'write', 'read']", "['read', 'read']"} {
			if err := write(ok); err != nil {
				t.Errorf("%s: %s refused: %v", when, ok, err)
			}
		}
		for _, bad := range []string{"['admin']", "['read', 'admin']", "['READ']", "['']", "'read'", "NONE", "[['read']]"} {
			if write(bad) == nil {
				t.Errorf("%s: %s accepted", when, bad)
			}
		}
	}
	rows := func() string {
		r, err := tn.st.Query(ctx, "SELECT * FROM `grant` ORDER BY id", nil)
		if err != nil || len(r) == 0 {
			t.Fatalf("%d rows, %v", len(r), err)
		}
		return fmt.Sprint(r)
	}
	check("new datastore")
	before := rows()

	old := "DEFINE FIELD OVERWRITE perms ON `grant` TYPE array<string> ASSERT $value.all(|$p| $p IN ['read', 'write', 'delete', 'share']);"
	for _, q := range []string{old, "UPSERT schema_version:current SET version = 18;"} {
		if _, err := tn.st.query(ctx, q, nil); err != nil {
			t.Fatal(err)
		}
	}
	if tn.st.useEmbedded && write("['read']") == nil {
		t.Error("fixture: the old definition is expected to refuse every write on the embedded engine")
	}
	if err := tn.st.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := tn.st.getCurrentSchemaVersion(ctx); err != nil || v != migrations.TargetVersion {
		t.Errorf("version %d, %v", v, err)
	}
	if after := rows(); after != before {
		t.Errorf("rows changed:\n%s\n%s", before, after)
	}
	info, err := tn.st.Query(ctx, "RETURN [{ f: (INFO FOR TABLE `grant`).fields.perms }]", nil)
	if err != nil || strings.Contains(fmt.Sprint(info), "|") {
		t.Errorf("definition after the migration: %v, %v", info, err)
	}
	check("migrated datastore")
}
