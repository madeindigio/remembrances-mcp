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
			}{"where": {c.where(), true}, "whereRanked": {c.whereRanked(), true}, "whereAny": {c.whereAny(), false}} {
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
