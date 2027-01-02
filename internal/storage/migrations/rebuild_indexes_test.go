package migrations

import (
	"context"
	"strings"
	"testing"
)

// unfinishedIndex answers like an engine that was killed while it built one
// index with the current parameters: nothing goes on until it is defined again.
type unfinishedIndex struct {
	t       *testing.T
	defined int
}

func (e *unfinishedIndex) Query(_ context.Context, query string, _ map[string]interface{}) ([]map[string]interface{}, error) {
	switch {
	case strings.Contains(query, "INFO FOR TABLE vector_memories"):
		def := strings.TrimSuffix(hnswIndex("idx_vector_embedding", "vector_memories", "embedding", 768, false), ";")
		return []map[string]interface{}{{"idx": map[string]interface{}{"idx_vector_embedding": def}}}, nil
	case strings.Contains(query, "INFO FOR TABLE"):
		return []map[string]interface{}{{"idx": map[string]interface{}{}}}, nil
	case strings.Contains(query, "INFO FOR INDEX"):
		status := "ready"
		if e.defined == 0 {
			status = "indexing"
		}
		return []map[string]interface{}{{"b": map[string]interface{}{"status": status, "compacting": false}}}, nil
	case query == "SELECT count() AS count FROM vector_memories GROUP ALL;":
		return []map[string]interface{}{{"count": uint64(1000)}}, nil
	case strings.HasPrefix(query, "DEFINE INDEX OVERWRITE idx_vector_embedding") && strings.HasSuffix(query, "CONCURRENTLY;"):
		e.defined++
		return nil, nil
	}
	e.t.Errorf("unexpected query %s", query)
	return nil, nil
}

func TestRebuildFinishesAnInterruptedIndex(t *testing.T) {
	e := &unfinishedIndex{t: t}
	for i, want := range []int{1, 1, 0} {
		n, memory, err := RebuildVectorIndexes(context.Background(), e, i == 0)
		if err != nil || n != want {
			t.Errorf("pass %d: %d indexes, want %d (%v)", i, n, want, err)
		}
		if wantMemory := int64(1000 * 768 * rebuildBytesPerValue); (i == 0) != (memory == wantMemory) {
			t.Errorf("pass %d: %d bytes", i, memory)
		}
	}
	if e.defined != 1 {
		t.Errorf("defined %d times", e.defined)
	}
}
