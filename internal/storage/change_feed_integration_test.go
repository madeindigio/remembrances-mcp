//go:build integration

package storage

import (
	"context"
	"encoding/base64"
	"fmt"
	"testing"
)

// awkwardKeys are record keys that engines and drivers print, quote and order
// in different ways.
var awkwardKeys = []string{
	"'abc'", "'ABC'", "'Abd'", "'a'", "'_a'", "'10'", "'9'", "'018d'", "'1e3'",
	"'018f5b5e-7c1a-7cc2-8b3a-0c6f1f1e2d3c'", "'018F5B5E-7C1A-7CC2-8B3A-0C6F1F1E2D3D'",
	"'with space'", "'a:b'", "'entities:abc'", "'1:2'", "'a|b'", "'a`b'", "'a⟩b'", `"it's"`, "'ñandú'", "'zebra'", "'Ärger'", "'日本'", "'😀'", "'ﬀ'",
	"9", "10", "-3", "u'018f5b5e-7c1a-7cc2-8b3a-0c6f1f1e2d3c'", "['a', 2]", "['a', 10]", "{ a: 1 }",
}

// pages reads the feed to its end and counts how often each row came.
func pages(t *testing.T, st *SurrealDBStorage, ctx context.Context, from string, limit int) (map[string]int, string) {
	t.Helper()
	seen := map[string]int{}
	for range 1000 {
		changes, next, err := st.ListChanges(ctx, "", from, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) == 0 {
			return seen, next
		}
		if next == from {
			t.Fatal("the cursor did not advance")
		}
		for _, c := range changes {
			if _, leaked := c.Payload[feedKeyColumn]; leaked {
				t.Fatal("the payload has the key column of the feed")
			}
			seen[c.ID]++
		}
		from = next
	}
	t.Fatal("the feed has no end")
	return nil, ""
}

func TestChangeFeedWithEqualVersions(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	seed := func(table, key, set string, version int) {
		t.Helper()
		if _, err := st.query(ctx, fmt.Sprintf("CREATE type::record('%s', %s) SET org_id = org:a, scope = mem_scope:a1, version = %d, %s", table, key, version, set), nil); err != nil {
			t.Fatalf("%s %s: %v", table, key, err)
		}
	}
	total := 0
	for i, key := range awkwardKeys {
		// Two versions, and the same keys in several tables.
		version := 1 + i%2
		seed("entities", key, "name = 'n', entity_type = 't', properties = {}", version)
		seed("kv_memories", key, fmt.Sprintf("user_id = 'u', key = 'k%d', value = 1, content_hash = 'h%d'", i, i), version)
		seed("knowledge_base", key, fmt.Sprintf("file_path = 'f%d', content = 'c', embedding = array::repeat(0f, %d)", i, EmbeddingDimension()), 1)
		total += 3
	}

	once := func(name string, seen map[string]int, want int) {
		t.Helper()
		if len(seen) != want {
			t.Errorf("%s: %d rows of %d", name, len(seen), want)
		}
		for id, n := range seen {
			if n != 1 {
				t.Errorf("%s: %s came %d times", name, id, n)
			}
		}
	}
	all, end := pages(t, st, ctx, "", 1000)
	once("one page", all, total)
	for limit := 1; limit <= 10; limit++ {
		seen, last := pages(t, st, ctx, "", limit)
		once(fmt.Sprint("pages of ", limit), seen, total)
		if last != end {
			t.Errorf("pages of %d end at another cursor", limit)
		}
		// At the end nothing comes twice, and a new row comes once.
		if again, _ := pages(t, st, ctx, last, limit); len(again) != 0 {
			t.Errorf("pages of %d: %d rows after the end", limit, len(again))
		}
	}

	// A cursor of format 1 repeats its version and loses nothing.
	old := func(version int, key string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("1|%d|1700000000000000000|%s", version, key)))
	}
	second := 0
	for i := range awkwardKeys {
		second += i % 2 * 2
	}
	for _, key := range []string{"", "abc", "`018f5b5e-7c1a-7cc2-8b3a-0c6f1f1e2d3c`", "⟨zz-z⟩", "zzzz"} {
		seen, _ := pages(t, st, ctx, old(1, key), 3)
		once("format 1, version 1, "+key, seen, total)
		seen, _ = pages(t, st, ctx, old(2, key), 3)
		once("format 1, version 2, "+key, seen, second)
	}

	seed("kv_memories", "'later'", "user_id = 'u', key = 'later', value = 1, content_hash = 'later'", 3)
	seen, _ := pages(t, st, ctx, end, 1)
	once("a later row", seen, 1)
}
