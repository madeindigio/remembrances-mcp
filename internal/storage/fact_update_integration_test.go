//go:build integration

package storage

import (
	"context"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// TestAFactCanBeSavedTwice is the regression test for the v1 global
// (user_id, key) index: a second save of the same key invalidates the first
// row and must not then collide with its tombstone.
func TestAFactCanBeSavedTwice(t *testing.T) {
	tn := newTenants(t)
	ctx := context.Background()

	for _, v := range []string{"green", "blue", "red"} {
		if err := tn.st.SaveFact(as(tn.alice), "", "colour", v); err != nil {
			t.Fatalf("SaveFact(%s): %v", v, err)
		}
	}
	if err := tn.st.SaveFact(as(tn.bob), "", "colour", "black"); err != nil {
		t.Fatalf("another org saving the same key: %v", err)
	}
	for _, v := range []string{"a", "b"} {
		if err := tn.st.SaveFact(ctx, "local", "colour", v); err != nil {
			t.Fatalf("legacy SaveFact(%s): %v", v, err)
		}
	}
	got, err := tn.st.GetFact(as(tn.alice), "", "colour")
	if err != nil || got != "red" {
		t.Fatalf("GetFact = %v, %v; want red", got, err)
	}
}

// TestTheSameFactKeyLivesInTwoOrgs asserts the fact index is scoped by
// tenant: the same user_id label and key in two orgs are two facts, each
// saved twice, and neither org sees the other's value.
func TestTheSameFactKeyLivesInTwoOrgs(t *testing.T) {
	tn := newTenants(t)

	alice := *tn.alice
	alice.LegacyUserID = "shared"
	bob := *tn.bob
	bob.LegacyUserID = "shared"

	for _, v := range []string{"one", "two"} {
		if err := tn.st.SaveFact(as(&alice), "", "colour", "a-"+v); err != nil {
			t.Fatalf("org a SaveFact(%s): %v", v, err)
		}
		if err := tn.st.SaveFact(as(&bob), "", "colour", "b-"+v); err != nil {
			t.Fatalf("org b SaveFact(%s): %v", v, err)
		}
	}
	for _, c := range []struct {
		p    *principal.Principal
		want string
	}{{&alice, "a-two"}, {&bob, "b-two"}} {
		got, err := tn.st.GetFact(as(c.p), "", "colour")
		if err != nil || got != c.want {
			t.Errorf("GetFact for %s = %v, %v; want %s", c.p.Org, got, err, c.want)
		}
	}
}

// TestFactIndexRepairRecutsAnOldStore takes a store that reached v14 with the
// v1 fact index, runs the startup path, and expects the scoped index in its
// place, a second save to work, and a second startup to change nothing. A
// fresh store must already end in the same state, and replaying the chain
// from v1 must not leave the old index behind.
func TestFactIndexRepairRecutsAnOldStore(t *testing.T) {
	ctx := context.Background()
	tn := newTenants(t)
	st := tn.st

	assertFactIndexes := func(when string) {
		t.Helper()
		if !hasIndexNamed(t, st, "kv_memories", migrations.FactIndex) {
			t.Errorf("%s: %s is missing", when, migrations.FactIndex)
		}
		if hasIndexNamed(t, st, "kv_memories", migrations.LegacyFactIndex) {
			t.Errorf("%s: %s is still defined", when, migrations.LegacyFactIndex)
		}
	}
	assertFactIndexes("fresh store")

	// Replaying v1 recreates the old index; the rest of the chain and the
	// startup repair must take it away again.
	for version := 1; version <= migrations.TargetVersion; version++ {
		if err := st.applyMigrationWithData(ctx, version, migrations.V13Options{}); err != nil {
			t.Fatalf("replaying v%d failed: %v", version, err)
		}
	}
	assertFactIndexes("after replaying the chain")

	// The state a v2.4.0 store is in.
	for _, stmt := range []string{
		"REMOVE INDEX IF EXISTS " + migrations.FactIndex + " ON kv_memories;",
		"DEFINE INDEX IF NOT EXISTS " + migrations.LegacyFactIndex + " ON kv_memories FIELDS user_id, key UNIQUE;",
	} {
		if _, err := st.query(ctx, stmt, nil); err != nil {
			t.Fatalf("failed to restore the old index: %v", err)
		}
	}
	if err := st.InitializeSchema(ctx); err != nil {
		t.Fatalf("startup failed: %v", err)
	}
	assertFactIndexes("after the startup repair")

	for _, v := range []string{"green", "blue"} {
		if err := st.SaveFact(as(tn.alice), "", "colour", v); err != nil {
			t.Fatalf("SaveFact(%s) after the repair: %v", v, err)
		}
	}

	report, err := migrations.RepairFactIndex(ctx, st)
	if err != nil {
		t.Fatalf("second repair failed: %v", err)
	}
	if report.Defined || report.LegacyRemoved {
		t.Errorf("a repaired store must need nothing more: %+v", report)
	}
}

// TestTwoUsersSaveTheSameKeyInOneScope covers principal-based facts, whose
// user_id is NONE: two users writing the same key into one shared scope, in
// turn, must never be refused by the fact index.
//
// It also pins the engine behaviour the index shape relies on: on 3.2 a
// NONE field exempts a row from a UNIQUE index, so two tombstones with
// user_id NONE and the same valid_to do not collide. If a future engine
// starts enforcing NONE, this test fails, and the index needs a non-NONE
// discriminator such as created_by.
func TestTwoUsersSaveTheSameKeyInOneScope(t *testing.T) {
	tn := newTenants(t)
	ctx := context.Background()
	amyInA1 := &principal.Principal{Org: "org:a", User: "app_user:amy", WriteScope: "mem_scope:a1"}

	for i, p := range []*principal.Principal{tn.alice, amyInA1, tn.alice, amyInA1} {
		if err := tn.st.SaveFact(as(p), "", "colour", i); err != nil {
			t.Fatalf("save %d by %s: %v", i, p.User, err)
		}
	}
	if _, err := tn.st.GetFact(as(tn.alice), "", "colour"); err != nil {
		t.Fatalf("GetFact: %v", err)
	}

	for i := 0; i < 2; i++ {
		if _, err := tn.st.query(ctx, `
CREATE kv_memories SET key = 'pinned', value = $v, org_id = org:a, scope = mem_scope:a1,
	content_hash = crypto::sha256(<string> $v), valid_to = d'2026-01-01T00:00:00Z';`,
			map[string]interface{}{"v": i}); err != nil {
			t.Fatalf("tombstone %d with user_id NONE collided on the fact index: %v", i, err)
		}
	}
}
