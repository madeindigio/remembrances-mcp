package storage

import "testing"

func TestKeyOfTableAcceptsOnlyIdsOfTheTable(t *testing.T) {
	cases := []struct {
		id, table, key string
		ok             bool
	}{
		{"entities:abc123", "entities", "abc123", true},
		{"entities:⟨john-doe⟩", "entities", "john-doe", true},
		{"entities:`john-doe`", "entities", "john-doe", true},
		{"entities:john-doe", "entities", "john-doe", true},
		{"Alice", "entities", "", false},
		{"Acme: Corp", "entities", "", false},
		{"events:abc", "entities", "", false},
		{"entities:", "entities", "", false},
		{"entities:⟨⟩", "entities", "", false},
		{"vector_memories:x", "vector_memories", "x", true},
	}
	for _, c := range cases {
		key, ok := keyOfTable(c.id, c.table)
		if key != c.key || ok != c.ok {
			t.Errorf("keyOfTable(%q, %q) = %q, %v; want %q, %v", c.id, c.table, key, ok, c.key, c.ok)
		}
	}
}
