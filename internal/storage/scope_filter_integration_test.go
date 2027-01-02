//go:build integration

package storage

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

// The scope filter has one text per number of scopes, so that the engine can
// use its indexes. Every text must select the rows the plain definition of
// "readable" does: the caller's org, one of its scopes and, for a live read,
// not invalidated.
func TestScopeFilterSelectsTheReadableRows(t *testing.T) {
	tn := newTenants(t)
	ctx := context.Background()
	type row struct {
		org, scope, key string
		live            bool
	}
	var rows []row
	const perOrg = 40
	for _, org := range []string{"a", "b"} {
		for i := 0; i < perOrg; i++ {
			for _, live := range []bool{true, false} {
				r := row{"org:" + org, fmt.Sprintf("mem_scope:f%d", i), fmt.Sprintf("%s-%d-%t", org, i, live), live}
				rows = append(rows, r)
				until := "NONE"
				if !live {
					until = "time::now()"
				}
				if _, err := tn.st.Query(ctx, "CREATE kv_memories SET org_id = type::record($o), scope = type::record($s), user_id = 'u', key = $k, value = $k, content_hash = $k, valid_to = "+until+";",
					map[string]interface{}{"o": r.org, "s": r.scope, "k": r.key}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	scopes := func(n int) []string {
		var out []string
		for i := 0; i < n; i++ {
			out = append(out, fmt.Sprintf("mem_scope:f%d", i))
		}
		return out
	}
	old := func(live bool) string {
		out := "WHERE org_id = type::record($__org) AND scope IN $__scopes.map(|$s| type::record($s))"
		if live {
			out += " AND valid_to = NONE"
		}
		return out
	}
	for name, sc := range map[string][]string{
		"one":               scopes(1),
		"two":               scopes(2),
		"three, unordered":  {"mem_scope:f7", "mem_scope:f2", "mem_scope:f31"},
		"repeated":          {"mem_scope:f1", "mem_scope:f2", "mem_scope:f1"},
		"one missing":       {"mem_scope:f3", "mem_scope:does_not_exist"},
		"the most branches": scopes(maxScopeBranches),
		"more than that":    scopes(maxScopeBranches + 1),
	} {
		for _, org := range []string{"org:a", "org:b"} {
			c := &tenancy{p: &principal.Principal{Org: org, User: "app_user:alice", WriteScope: sc[0], Scopes: sc[1:]}}
			for kind, clause := range map[string]struct {
				text string
				live bool
			}{"where": {c.where(), true}, "whereByScope": {c.whereByScope(), true}, "whereByScopeInVersionOrder": {c.whereByScopeInVersionOrder(), true}, "whereAny": {c.whereAny(), false}} {
				var want []string
				for _, r := range rows {
					if r.org == org && containsString(sc, r.scope) && (r.live || !clause.live) {
						want = append(want, r.key)
					}
				}
				sort.Strings(want)
				for form, text := range map[string]string{"new": clause.text, "old": old(clause.live)} {
					res, err := tn.st.Query(ctx, "SELECT key FROM kv_memories "+text+" ORDER BY key;", c.params(nil))
					if err != nil {
						t.Fatalf("%s, %s, %s, %s: %v", name, org, kind, form, err)
					}
					var got []string
					for _, r := range res {
						got = append(got, fmt.Sprint(r["key"]))
					}
					sort.Strings(got)
					if strings.Join(got, ",") != strings.Join(want, ",") {
						t.Errorf("%s, %s, %s, %s form: %d rows, want %d", name, org, kind, form, len(got), len(want))
					}
				}
			}
		}
	}
}

// The vector index returns the same rows, in the same order, with both forms.
func TestScopeFilterWithTheVectorIndex(t *testing.T) {
	tn := newTenants(t)
	ctx := context.Background()
	for i := 0; i < 60; i++ {
		c := as(tn.alice)
		if i%2 == 1 {
			c = as(tn.amy)
		}
		v := make([]float32, EmbeddingDimension())
		v[0], v[1+i%7], v[10+i] = 1, float32(i%5)/4, 0.5
		if err := tn.st.IndexVector(c, "", fmt.Sprintf("v%d", i), v, nil); err != nil {
			t.Fatal(err)
		}
	}
	q := make([]float32, EmbeddingDimension())
	q[0], q[3] = 1, 0.6
	knn := knnCondition("vector_memories", "embedding", "q", 10, knnEF)
	for name, p := range map[string]*principal.Principal{"alice": tn.alice, "amy": tn.amy, "nosy": tn.nosy, "bob": tn.bob} {
		c := &tenancy{p: p}
		run := func(where string) string {
			rows, err := tn.st.Query(ctx, "SELECT content, vector::similarity::cosine(embedding, $q) AS s FROM vector_memories "+where+" ORDER BY s DESC, content;", c.params(map[string]interface{}{"q": q}))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			var out []string
			for _, r := range rows {
				out = append(out, fmt.Sprint(r["content"]))
			}
			return strings.Join(out, ",")
		}
		old := run("WHERE org_id = type::record($__org) AND scope IN $__scopes.map(|$s| type::record($s)) AND valid_to = NONE AND " + knn)
		got := run(c.where(knn))
		if got != old {
			t.Errorf("%s: %s, want %s", name, got, old)
		}
		if n := strings.Count(got, "v"); (name == "bob") != (n == 0) || (name != "bob" && n != 10) {
			t.Errorf("%s: %d rows", name, n)
		}
	}
}

// A read whose condition has an index keeps that index, however many rows its
// scopes hold, and a read that only the scope narrows uses the scope's.
func TestScopeFilterLeavesEachReadItsIndex(t *testing.T) {
	tn := newTenants(t)
	for name, p := range map[string]*principal.Principal{"one scope": tn.alice, "two scopes": tn.nosy} {
		c := &tenancy{p: p}
		for _, tc := range []struct{ query, want, not string }{
			{"SELECT id FROM entities " + c.where("name = 'n'"), "idx_entity_name", "idx_entity_valid"},
			{"SELECT id FROM events " + c.where("id = type::record('events', 'e')"), "RecordIdScan", "idx_"},
			{"SELECT id FROM events " + c.where("subject = 's'"), "idx_events_subject", "idx_events_valid"},
			{"SELECT id FROM kv_memories " + c.whereByScope(), "idx_kv_valid", "idx_kv_org_version"},
			{"SELECT count() FROM kv_memories " + c.whereByScope() + " GROUP ALL", "", "BitmapScan"}, // counted from the index, no row read
			{"SELECT id, version FROM kv_memories " + c.whereByScopeInVersionOrder() + " ORDER BY version", "idx_kv_valid", "idx_kv_org_version"},
		} {
			rows, err := tn.st.Query(context.Background(), "RETURN [{ plan: ("+tc.query+" EXPLAIN) }];", c.params(nil))
			if err != nil || len(rows) == 0 {
				t.Fatalf("%s: %s: %v", name, tc.query, err)
			}
			plan := fmt.Sprint(rows[0]["plan"])
			if !strings.Contains(plan, tc.want) || strings.Contains(plan, tc.not) {
				t.Errorf("%s: %s\nwants %s and not %s: %s", name, tc.query, tc.want, tc.not, plan)
			}
		}
	}
}
