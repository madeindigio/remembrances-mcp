//go:build integration

package storage

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/treesitter"
)

// liveIDs returns the live record ids of a table in one scope.
func liveIDs(t *testing.T, st *SurrealDBStorage, table, scope string) []string {
	t.Helper()
	rows, err := st.Query(context.Background(),
		"SELECT id FROM "+table+" WHERE valid_to = NONE AND scope = "+scope+" ORDER BY id", nil)
	if err != nil {
		t.Fatalf("reading %s: %v", table, err)
	}
	ids := []string{}
	for _, r := range rows {
		id, _ := RecordIDString(r["id"])
		ids = append(ids, id)
	}
	return ids
}

// Reading a scope does not allow changing it. Each write runs as a principal
// that can read the scope of another user of its org and writes to its own.
func TestAReadableScopeIsNotWritable(t *testing.T) {
	tn := newTenants(t)
	owner, reader := as(tn.alice), as(tn.nosy)
	const theirs, own = "mem_scope:a1", "mem_scope:a2"

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(tn.st.SaveFact(owner, "", "colour", "green"))
	must(tn.st.SaveFact(owner, "", "size", "large"))
	must(tn.st.SaveFact(owner, "", "shape", "round"))
	must(tn.st.IndexVectorPieces(owner, "", "text", vec(1), [][]float32{vec(2), vec(3)}, nil))
	_, _, err := tn.st.SaveEvent(owner, "", "ops", "restart", vec(1), nil)
	must(err)
	must(tn.st.CreateEntity(owner, "person", "ann", nil))
	must(tn.st.SaveDocument(owner, "doc.md", "text", vec(1), nil))
	must(tn.st.SaveDocument(owner, "theirs.md", "text", vec(1), nil))

	vector := liveIDs(t, tn.st, "vector_memories", theirs)[0]
	event := liveIDs(t, tn.st, "events", theirs)[0]
	entity := liveIDs(t, tn.st, "entities", theirs)[0]

	for _, tc := range []struct {
		name    string
		tables  []string
		creates bool // the write leaves a row in the reader's own scope
		write   func() error
	}{
		{"SaveFact", []string{"kv_memories"}, true, func() error { return tn.st.SaveFact(reader, "", "colour", "red") }},
		{"UpdateFact", []string{"kv_memories"}, true, func() error { return tn.st.UpdateFact(reader, "", "size", "small") }},
		{"DeleteFact", []string{"kv_memories"}, false, func() error { return tn.st.DeleteFact(reader, "", "shape") }},
		{"UpdateVector", []string{"vector_memories", "vector_pieces"}, false, func() error { return tn.st.UpdateVector(reader, vector, "", "new", vec(4), nil) }},
		{"DeleteVector", []string{"vector_memories", "vector_pieces"}, false, func() error { return tn.st.DeleteVector(reader, vector, "") }},
		{"DeleteEvent", []string{"events"}, false, func() error { return tn.st.DeleteEvent(reader, event, "") }},
		{"DeleteEntity", []string{"entities"}, false, func() error { return tn.st.DeleteEntity(reader, entity) }},
		{"DeleteEntity by name", []string{"entities"}, false, func() error { return tn.st.DeleteEntity(reader, "ann") }},
		{"SaveDocument", []string{"knowledge_base"}, true, func() error { return tn.st.SaveDocument(reader, "doc.md", "mine", vec(5), nil) }},
		{"SaveDocumentChunks", []string{"knowledge_base"}, true, func() error {
			return tn.st.SaveDocumentChunks(reader, "doc.md", []string{"a", "b"}, [][]float32{vec(5), vec(6)}, nil)
		}},
		{"DeleteDocument", []string{"knowledge_base"}, false, func() error { return tn.st.DeleteDocument(reader, "theirs.md") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := map[string]int{}
			for _, table := range tc.tables {
				before[table] = len(liveIDs(t, tn.st, table, theirs))
			}
			err := tc.write()
			if tc.creates && err != nil {
				t.Errorf("the reader could not write to its own scope: %v", err)
			}
			if !tc.creates && !errors.Is(err, ErrReadOnlyScope) {
				t.Errorf("err = %v, want ErrReadOnlyScope", err)
			}
			for _, table := range tc.tables {
				if got := len(liveIDs(t, tn.st, table, theirs)); got != before[table] || got == 0 {
					t.Errorf("%s: the other scope has %d live rows, want %d", table, got, before[table])
				}
			}
			if tc.creates && len(liveIDs(t, tn.st, tc.tables[0], own)) == 0 {
				t.Errorf("%s: nothing was written to the reader's own scope", tc.tables[0])
			}
		})
	}
}

// The single local user keeps control of the rows the v13 backfill could not
// assign: before scopes existed they were simply theirs.
func TestTheLocalUserStillChangesUnassignedRows(t *testing.T) {
	tn := newTenants(t)
	ctx := as(LocalPrincipal())
	for _, key := range []string{"replaced", "deleted"} {
		if err := tn.st.SaveFact(ctx, "", key, "old"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tn.st.query(context.Background(),
		"UPDATE kv_memories SET scope = "+migrations.LegacyUnassignedScopeID+" WHERE key IN ['replaced', 'deleted']", nil); err != nil {
		t.Fatal(err)
	}
	if n := len(liveIDs(t, tn.st, "kv_memories", migrations.LegacyUnassignedScopeID)); n != 2 {
		t.Fatalf("fixture: %d unassigned facts, want 2", n)
	}

	if err := tn.st.SaveFact(ctx, "", "replaced", "new"); err != nil {
		t.Fatal(err)
	}
	if err := tn.st.DeleteFact(ctx, "", "deleted"); err != nil {
		t.Fatal(err)
	}
	if n := len(liveIDs(t, tn.st, "kv_memories", migrations.LegacyUnassignedScopeID)); n != 0 {
		t.Errorf("%d unassigned facts are still live, want none", n)
	}
	if got, err := tn.st.GetFact(ctx, "", "deleted"); err != nil || got != nil {
		t.Errorf("the deleted fact = %v, %v", got, err)
	}
}

// Something the caller cannot even read must look the same as something that
// does not exist.
func TestARefusalNeverRevealsAnUnreadableRow(t *testing.T) {
	tn := newTenants(t)
	if err := tn.st.SaveFact(as(tn.alice), "", "secret", "v"); err != nil {
		t.Fatal(err)
	}
	for name, ctx := range map[string]context.Context{"same org": as(tn.amy), "other org": as(tn.bob)} {
		hidden := tn.st.DeleteFact(ctx, "", "secret")
		missing := tn.st.DeleteFact(ctx, "", "no such key")
		if hidden != nil || missing != nil {
			t.Errorf("%s: hidden = %v, missing = %v, want both nil", name, hidden, missing)
		}
	}
	if got, err := tn.st.GetFact(as(tn.alice), "", "secret"); err != nil || got != "v" {
		t.Errorf("the owner reads %v, %v", got, err)
	}
}

// The code index of a readable scope is read-only too. Its rows are deleted
// for real, so the whole content is compared, not only the count.
func TestAReadableCodeIndexIsNotWritable(t *testing.T) {
	tn := newTenants(t)
	owner, reader := as(tn.alice), as(tn.nosy)
	file := func(hash string) *treesitter.CodeFile {
		return &treesitter.CodeFile{ProjectID: "proj", FilePath: "a.go", Language: "go", FileHash: hash}
	}
	symbol := func(name string) *treesitter.CodeSymbol {
		return &treesitter.CodeSymbol{ProjectID: "proj", FilePath: "a.go", Language: "go", Name: name,
			NamePath: "F", SymbolType: "function", Embedding: vec(1)}
	}
	chunk := func(text string) *CodeChunk {
		return &CodeChunk{ProjectID: "proj", FilePath: "a.go", Language: "go", SymbolID: "sym", SymbolName: "F",
			SymbolType: "function", ChunkCount: 1, Content: text, Embedding: vec(1)}
	}
	for _, err := range []error{
		tn.st.CreateCodeProject(owner, codeProjectFixture()),
		tn.st.SaveCodeFile(owner, file("h1")),
		tn.st.SaveCodeSymbol(owner, symbol("F")),
		tn.st.SaveCodeChunk(owner, chunk("text")),
	} {
		if err != nil {
			t.Fatalf("fixture: %v", err)
		}
	}
	job, err := tn.st.CreateIndexingJob(owner, &treesitter.IndexingJob{ProjectID: "proj", ProjectPath: "/p", Status: treesitter.IndexingStatusPending})
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}

	snapshot := func() map[string]interface{} {
		t.Helper()
		out := map[string]interface{}{}
		for _, table := range []string{"code_projects", "code_files", "code_symbols", "code_chunks", "code_indexing_jobs"} {
			rows, err := tn.st.Query(context.Background(), "SELECT * FROM "+table+" ORDER BY id", nil)
			if err != nil || len(rows) == 0 {
				t.Fatalf("%s: %d rows, %v", table, len(rows), err)
			}
			out[table] = rows
		}
		return out
	}
	before := snapshot()

	renamed := codeProjectFixture()
	renamed.RootPath = "/elsewhere"
	for name, write := range map[string]func() error{
		"CreateCodeProject":    func() error { return tn.st.CreateCodeProject(reader, renamed) },
		"UpdateProjectStatus":  func() error { return tn.st.UpdateProjectStatus(reader, "proj", treesitter.IndexingStatusFailed) },
		"UpdateProjectWatcher": func() error { return tn.st.UpdateProjectWatcher(reader, "proj", true) },
		"SaveCodeFile":         func() error { return tn.st.SaveCodeFile(reader, file("h2")) },
		"SaveCodeSymbol":       func() error { return tn.st.SaveCodeSymbol(reader, symbol("G")) },
		"SaveCodeChunk":        func() error { return tn.st.SaveCodeChunk(reader, chunk("other")) },
		"UpdateIndexingJob": func() error {
			return tn.st.UpdateIndexingJob(reader, job, treesitter.IndexingStatusFailed, 1, 1, nil)
		},
		"DeleteChunksBySymbol": func() error { return tn.st.DeleteChunksBySymbol(reader, "sym") },
		"DeleteChunksByFile":   func() error { return tn.st.DeleteChunksByFile(reader, "proj", "a.go") },
		"DeleteSymbolsByFile":  func() error { return tn.st.DeleteSymbolsByFile(reader, "proj", "a.go") },
		"DeleteCodeFile":       func() error { return tn.st.DeleteCodeFile(reader, "proj", "a.go") },
		"DeleteCodeProject":    func() error { return tn.st.DeleteCodeProject(reader, "proj") },
	} {
		err := write()
		if !errors.Is(err, ErrReadOnlyScope) && !errors.Is(err, ErrCodeProjectUnavailable) {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
		if after := snapshot(); !reflect.DeepEqual(before, after) {
			t.Fatalf("%s changed the code index of the other scope", name)
		}
	}

	if err := tn.st.DeleteCodeProject(owner, "proj"); err != nil {
		t.Errorf("the owner could not delete its project: %v", err)
	}
}

// A relationship is a new row in the caller's own scope. Its ends only have to
// be readable, and they stay as they were.
func TestARelationshipMayEndInAReadableScope(t *testing.T) {
	tn := newTenants(t)
	owner, reader := as(tn.alice), as(tn.nosy)
	if err := tn.st.CreateEntity(owner, "person", "ann", nil); err != nil {
		t.Fatal(err)
	}
	if err := tn.st.CreateEntity(reader, "person", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if err := tn.st.CreateRelationship(reader, "ben", "ann", "related_to", nil); err != nil {
		t.Fatalf("CreateRelationship to a readable entity: %v", err)
	}
	got, err := tn.st.TraverseGraph(reader, "ben", "related_to", 1)
	if err != nil || len(got) != 1 || got[0].Entity.Name != "ann" {
		t.Errorf("TraverseGraph = %+v, %v, want ann", got, err)
	}
	if n := len(liveIDs(t, tn.st, "related_to", "mem_scope:a2")); n != 1 {
		t.Errorf("%d relationships in the reader's scope, want 1", n)
	}
	if n := len(liveIDs(t, tn.st, "related_to", "mem_scope:a1")); n != 0 {
		t.Errorf("%d relationships in the other scope, want none", n)
	}
	if n := len(liveIDs(t, tn.st, "entities", "mem_scope:a1")); n != 1 {
		t.Errorf("%d entities in the other scope, want 1", n)
	}
}

// The document tools follow the same rule as the older memory methods.
func TestAReadableKBDocumentIsNotWritable(t *testing.T) {
	tn := newTenants(t)
	owner, reader := as(tn.alice), as(tn.nosy)
	kbSave(t, tn.st, owner, kbFixtureDoc{path: "x.md", title: "Theirs"})

	title := "Changed"
	if _, err := tn.st.UpdateKBDocumentMetadata(reader, "x.md", KBMetadataPatch{Title: &title}); !errors.Is(err, ErrReadOnlyScope) {
		t.Errorf("metadata: err = %v, want ErrReadOnlyScope", err)
	}
	if _, err := tn.st.DeleteKBDocument(reader, "x.md"); !errors.Is(err, ErrReadOnlyScope) {
		t.Errorf("delete: err = %v, want ErrReadOnlyScope", err)
	}
	if ok, err := tn.st.DeleteKBDocument(as(tn.amy), "x.md"); ok || err != nil {
		t.Errorf("a document the caller cannot read = %v, %v, want the answer for a missing one", ok, err)
	}
	rows := kbRawLive(t, tn.st, "mem_scope:a1", "x.md")
	if len(rows) != 1 || getString(rows[0], "title") != "Theirs" {
		t.Errorf("the document changed: %v", rows)
	}
	if n := kbRawLiveChunks(t, tn.st, "mem_scope:a1", "x.md"); n != 1 {
		t.Errorf("%d live chunks, want 1", n)
	}
	if ok, err := tn.st.DeleteKBDocument(owner, "x.md"); err != nil || !ok {
		t.Errorf("the owner's delete = %v, %v", ok, err)
	}
}

// Older versions let a reader index a project of another scope, which left
// rows of one project in two scopes. The owner of the project must be able to
// update and delete all of them: an update that changes nothing and reports
// success leaves stale offsets, and the next edit then corrupts the file.
func TestTheProjectOwnerControlsRowsOfAnotherScope(t *testing.T) {
	tn := newTenants(t)
	// alice owns the project and can also read the scope the rows are in.
	owner := as(&principal.Principal{Org: "org:a", User: "app_user:alice", WriteScope: "mem_scope:a1", Scopes: []string{"mem_scope:a2"}})
	symbol := &treesitter.CodeSymbol{ProjectID: "proj", FilePath: "a.go", Language: "go", Name: "F", NamePath: "F",
		SymbolType: "function", EndByte: 10}
	file := &treesitter.CodeFile{ProjectID: "proj", FilePath: "a.go", Language: "go", FileHash: "h1"}
	chunk := &CodeChunk{ProjectID: "proj", FilePath: "a.go", Language: "go", SymbolID: "sym", SymbolName: "F",
		SymbolType: "function", ChunkCount: 1, Content: "old", Embedding: vec(1)}
	save := func() {
		t.Helper()
		for _, err := range []error{tn.st.SaveCodeFile(owner, file), tn.st.SaveCodeSymbol(owner, symbol), tn.st.SaveCodeChunk(owner, chunk)} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	tables := []string{"code_files", "code_symbols", "code_chunks"}
	count := func(where string) (n int) {
		t.Helper()
		for _, table := range tables {
			rows, err := tn.st.Query(context.Background(), "SELECT id FROM "+table+" WHERE "+where, nil)
			if err != nil {
				t.Fatal(err)
			}
			n += len(rows)
		}
		return n
	}
	if err := tn.st.CreateCodeProject(owner, codeProjectFixture()); err != nil {
		t.Fatal(err)
	}
	save()
	for _, table := range tables {
		if _, err := tn.st.Query(context.Background(), "UPDATE "+table+" SET scope = mem_scope:a2", nil); err != nil {
			t.Fatal(err)
		}
	}

	symbol.EndByte, file.FileHash, chunk.Content = 99, "h2", "new"
	save()
	if n := count("end_byte = 99 OR file_hash = 'h2' OR content = 'new'"); n != 3 {
		t.Errorf("%d rows were updated, want 3", n)
	}

	if err := tn.st.DeleteCodeFile(owner, "proj", "a.go"); err != nil {
		t.Fatal(err)
	}
	if n := count("project_id = 'proj'"); n != 0 {
		t.Errorf("%d rows are left after deleting the file, want none", n)
	}
}

// A write that carries a companion builds its own transaction. It keeps the
// same limit, and a refused one commits nothing.
func TestACompanionWriteStaysInTheWriteScope(t *testing.T) {
	tn := newTenants(t)
	owner, reader := as(tn.alice), as(tn.nosy)
	for _, err := range []error{
		tn.st.SaveFact(owner, "", "colour", "green"),
		tn.st.SaveDocument(owner, "doc.md", "text", vec(1), nil),
		tn.st.SaveDocumentChunks(owner, "long.md", []string{"one", "two"}, [][]float32{vec(1), vec(2)}, nil),
		tn.st.IndexVectorPieces(owner, "", "text", vec(1), [][]float32{vec(2), vec(3)}, nil),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	vector := liveIDs(t, tn.st, "vector_memories", "mem_scope:a1")[0]

	for name, tc := range map[string]struct {
		refused bool
		write   func(context.Context) error
	}{
		"SaveFact":     {false, func(ctx context.Context) error { return tn.st.SaveFact(ctx, "", "colour", "red") }},
		"SaveDocument": {false, func(ctx context.Context) error { return tn.st.SaveDocument(ctx, "doc.md", "mine", vec(5), nil) }},
		"SaveDocumentChunks": {false, func(ctx context.Context) error {
			return tn.st.SaveDocumentChunks(ctx, "long.md", []string{"mine"}, [][]float32{vec(5)}, nil)
		}},
		"UpdateVector": {true, func(ctx context.Context) error { return tn.st.UpdateVector(ctx, vector, "", "new", vec(4), nil) }},
		"DeleteVector": {true, func(ctx context.Context) error { return tn.st.DeleteVector(ctx, vector, "") }},
	} {
		c := NewWriteCompanion("LET $own = 1", nil)
		err := tc.write(WithWriteCompanion(reader, c))
		if tc.refused != errors.Is(err, ErrReadOnlyScope) || (!tc.refused && err != nil) {
			t.Errorf("%s: err = %v", name, err)
		}
		if c.Committed() == tc.refused {
			t.Errorf("%s: committed = %v", name, c.Committed())
		}
	}
	for table, want := range map[string]int{"kv_memories": 1, "knowledge_base": 3, "vector_memories": 1, "vector_pieces": 2} {
		if got := len(liveIDs(t, tn.st, table, "mem_scope:a1")); got != want {
			t.Errorf("%s: the other scope has %d live rows, want %d", table, got, want)
		}
	}
}
