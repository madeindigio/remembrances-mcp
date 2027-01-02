//go:build integration

package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage/migrations"
	"github.com/madeindigio/remembrances-mcp/v2/pkg/principal"
)

func raw(t *testing.T, st *SurrealDBStorage, query string) []map[string]interface{} {
	t.Helper()
	result, err := st.query(context.Background(), query, nil)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if result == nil || len(*result) == 0 {
		return nil
	}
	return (*result)[0].Result
}

// follow polls the feed all the time, while run goes on and another writer
// saves a fact every 20 ms, and then reads the rest. It returns the last
// version it got of each row.
func follow(t *testing.T, st *SurrealDBStorage, ctx context.Context, cursor string, run func()) (map[string]Change, string) {
	t.Helper()
	seen := map[string]Change{}
	poll := func() int {
		changes, next, err := st.ListChanges(ctx, "", cursor, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range changes {
			if old, ok := seen[c.ID]; ok && old.Version >= c.Version {
				t.Errorf("%s came twice", c.ID)
			}
			seen[c.ID] = c
		}
		cursor = next
		return len(changes)
	}
	done, written := make(chan struct{}), make(chan error, 1)
	go func() { defer close(done); run() }()
	go func() {
		for i := 0; ; i++ {
			select {
			case <-done:
				written <- nil
				return
			case <-time.After(20 * time.Millisecond):
				if err := st.SaveFact(ctx, "", fmt.Sprint("other", i), "x"); err != nil {
					written <- err
					return
				}
			}
		}
	}()
	for {
		select {
		case err := <-written:
			if err != nil {
				t.Error(err)
			}
			<-done
			for poll() > 0 {
			}
			return seen, cursor
		default:
			poll()
		}
	}
}

// wantDelivered checks that the consumer has the present version of every row
// of scope.
func wantDelivered(t *testing.T, st *SurrealDBStorage, name string, seen map[string]Change, scope string, tables ...string) {
	t.Helper()
	for _, table := range tables {
		rows, lost := raw(t, st, "SELECT id, version, valid_to FROM "+table+" WHERE scope = "+scope), 0
		for _, row := range rows {
			version, _ := ToInt64(row["version"])
			c, ok := seen[extractRecordID(row["id"])]
			if !ok || c.Version != version || c.Deleted == getTime(row, "valid_to").IsZero() {
				lost++
			}
		}
		if lost > 0 || len(rows) == 0 {
			t.Errorf("%s: %d of %d rows of %s were not delivered", name, lost, len(rows), table)
		}
	}
}

// feedSettleForTests is longer than a short write and shorter than the long
// ones of these tests.
const feedSettleForTests = 250 * time.Millisecond

func TestFeedLosesNothingOfALongWrite(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	st.feedSettle = feedSettleForTests
	const n = 600
	chunks, vectors := make([]string, n), make([][]float32, n)
	for i := range chunks {
		chunks[i], vectors[i] = fmt.Sprint("chunk ", i), vec(i)
	}
	saveKB := func() error {
		_, err := st.SaveKBDocument(ctx, KBDocWrite{Doc: KBDoc{FilePath: "kb.md", Title: "kb", Content: "c"}, Chunks: chunks, Embeddings: vectors})
		return err
	}
	all, cursor, event := map[string]Change{}, "", ""
	for _, step := range []struct {
		name   string
		tables []string
		run    func() error
	}{
		{"SaveKBDocument", []string{"knowledge_base"}, saveKB},
		{"UpdateKBDocumentMetadata", []string{"knowledge_base"}, func() error {
			title := "another"
			_, err := st.UpdateKBDocumentMetadata(ctx, "kb.md", KBMetadataPatch{Title: &title})
			return err
		}},
		{"DeleteKBDocument", []string{"knowledge_base"}, func() error {
			_, err := st.DeleteKBDocument(ctx, "kb.md")
			return err
		}},
		{"SaveDocumentChunks with a companion", []string{"knowledge_base"}, func() error {
			return st.SaveDocumentChunks(WithWriteCompanion(ctx, NewWriteCompanion("", nil)), "doc.md", chunks, vectors, nil)
		}},
		{"SaveDocumentChunks", []string{"knowledge_base"}, func() error {
			return st.SaveDocumentChunks(ctx, "doc.md", chunks, vectors, nil)
		}},
		{"DeleteDocument", []string{"knowledge_base"}, func() error { return st.DeleteDocument(ctx, "doc.md") }},
		{"IndexVectorPieces", []string{"vector_memories"}, func() error {
			return st.IndexVectorPieces(ctx, "", "long", vec(1), vectors, nil)
		}},
		{"DeleteVector", []string{"vector_memories"}, func() error {
			return st.DeleteVector(ctx, extractRecordID(raw(t, st, "SELECT id FROM vector_memories")[0]["id"]), "")
		}},
		{"SaveEventPieces", []string{"events"}, func() error {
			_, _, err := st.SaveEventPieces(ctx, "", "s", "long", vec(1), vectors, nil)
			return err
		}},
		{"SaveEventPieces, a few", []string{"events"}, func() error {
			var err error
			event, _, err = st.SaveEventPieces(ctx, "", "s", "short", vec(1), vectors[:20], nil)
			return err
		}},
		{"DeleteEvent", []string{"events"}, func() error { return st.DeleteEvent(ctx, event, "") }},
	} {
		var err error
		var seen map[string]Change
		start := time.Now()
		seen, cursor = follow(t, st, ctx, cursor, func() { err = step.run(); t.Logf("%s: %v", step.name, time.Since(start)) })
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		for id, c := range seen {
			all[id] = c
		}
		wantDelivered(t, st, step.name, all, "mem_scope:a1", append(step.tables, "kv_memories")...)
	}
}

// A label also changes the rows that nobody owns, and every other label reads
// them.
func TestLongLegacyWriteHoldsBothScopes(t *testing.T) {
	tn := newTenants(t)
	st := tn.st
	st.feedSettle = feedSettleForTests
	one, other := as(PrincipalForUser("one")), as(PrincipalForUser("other"))
	n := 500
	chunks, vectors := make([]string, n), make([][]float32, n)
	for i := range chunks {
		chunks[i], vectors[i] = fmt.Sprint("chunk ", i), vec(i)
	}
	save := func(ctx context.Context) {
		t.Helper()
		if err := st.SaveFact(ctx, "", "first", "x"); err != nil {
			t.Fatal(err)
		}
	}
	save(one)
	save(other)
	if err := st.SaveDocumentChunks(one, "doc.md", chunks, vectors, nil); err != nil {
		t.Fatal(err)
	}
	raw(t, st, "UPDATE knowledge_base SET scope = "+migrations.LegacyUnassignedScopeID+" RETURN NONE")
	// What changed has the version of before, and this consumer starts there.
	all, cursor := follow(t, st, other, "", func() {})
	var err error
	seen, _ := follow(t, st, other, cursor, func() { err = st.DeleteDocument(one, "doc.md") })
	if err != nil {
		t.Fatal(err)
	}
	for id, c := range seen {
		all[id] = c
	}
	wantDelivered(t, st, "DeleteDocument", all, migrations.LegacyUnassignedScopeID, "knowledge_base")
	noLeases(t, st)
}

func noLeases(t *testing.T, st *SurrealDBStorage) {
	t.Helper()
	if rows := raw(t, st, "SELECT * FROM feed_lease"); len(rows) != 0 {
		t.Errorf("leases left: %v", rows)
	}
}

// The store can get the request that makes a lease after the caller gave up.
func TestCancelledWriteLeavesNoLease(t *testing.T) {
	tn := newTenants(t)
	st := tn.st
	if _, err := st.SaveKBDocument(as(tn.alice), KBDocWrite{Doc: KBDoc{FilePath: "kb.md", Title: "kb", Content: "c"}, Chunks: []string{"c"}, Embeddings: [][]float32{vec(1)}}); err != nil {
		t.Fatal(err)
	}
	cancelled := 0
	for i := range 120 {
		ctx, cancel := context.WithCancel(as(tn.alice))
		time.AfterFunc(time.Duration(i%60)*500*time.Microsecond, cancel)
		title := fmt.Sprint("title ", i)
		if _, err := st.UpdateKBDocumentMetadata(ctx, "kb.md", KBMetadataPatch{Title: &title}); err != nil {
			cancelled++
		}
		cancel()
		if rows := raw(t, st, "SELECT * FROM feed_lease"); len(rows) != 0 {
			t.Fatalf("cancelled after %d of 120: leases left: %v", i%60, rows)
		}
	}
	time.Sleep(200 * time.Millisecond)
	noLeases(t, st)
	t.Logf("%d of 120 were cancelled", cancelled)
}

func TestLeaseWithoutAnAnswer(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	own, err := st.scope(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("it did not panic")
			}
		}()
		_ = st.withFeedLease(ctx, own, []string{"mem_scope:a1"}, func(FeedLease) error { panic("no") })
	}()
	noLeases(t, st)

	// The CREATE is answered with a timeout, and runs after the DELETE.
	var late func() error
	noAnswer := errors.New("no answer")
	err = WithFeedLease(ctx, func(ctx context.Context, stmt string, params map[string]interface{}) error {
		if strings.HasPrefix(stmt, "CREATE") {
			late = func() error { _, err := st.query(context.Background(), stmt, params); return err }
			return noAnswer
		}
		_, err := st.query(ctx, stmt, params)
		return err
	}, "org:a", []string{"mem_scope:a1"}, func(FeedLease) error { t.Error("it wrote without a lease"); return nil })
	if !errors.Is(err, noAnswer) {
		t.Error(err)
	}
	if err := late(); err != nil {
		t.Fatal(err)
	}
	if rows := raw(t, st, "SELECT id FROM feed_lease WHERE expires_at > time::now() AND expires_at <= time::now() + 30s"); len(rows) != 1 {
		t.Errorf("the lease must end soon: %v", raw(t, st, "SELECT * FROM feed_lease"))
	}
}

func TestFeedLeases(t *testing.T) {
	tn := newTenants(t)
	st := tn.st
	count := func(p *principal.Principal) int {
		t.Helper()
		_, changes := drainFeed(t, st, as(p), "")
		return len(changes)
	}
	save := func(p *principal.Principal, key string) {
		t.Helper()
		if err := st.SaveFact(as(p), "", key, "x"); err != nil {
			t.Fatal(err)
		}
	}
	lease := func(key, expires string) {
		t.Helper()
		raw(t, st, "CREATE feed_lease:"+key+" SET org_id = org:a, scopes = [mem_scope:a1], floor = sequence::nextval('mem_version'), expires_at = time::now() "+expires)
	}
	// A table of this name from before v20 has rows without these columns.
	raw(t, st, "REMOVE TABLE feed_lease")
	raw(t, st, "CREATE feed_lease:old SET org_id = org:a, scope = mem_scope:a1, from_entity = 'a'")
	for _, el := range migrations.Statements(migrations.FeedLeaseVersion, EmbeddingDimension()) {
		raw(t, st, el.Statement)
	}
	save(tn.alice, "zero")
	if got := count(tn.alice); got != 1 || len(raw(t, st, "SELECT id FROM feed_lease")) != 1 {
		t.Errorf("with an old row: %d changes", got)
	}
	raw(t, st, "DELETE feed_lease; DELETE kv_memories")
	save(tn.alice, "before")
	lease("live", "+ 1h")
	save(tn.alice, "after")
	save(tn.amy, "after")
	save(tn.bob, "after")
	// Who reads the scope waits, and nobody else notices.
	for p, want := range map[*principal.Principal]int{tn.alice: 1, tn.nosy: 1, tn.amy: 1, tn.bob: 1} {
		if got := count(p); got != want {
			t.Errorf("%s %v: %d changes, want %d", p.WriteScope, p.Scopes, got, want)
		}
	}
	raw(t, st, "DELETE feed_lease")
	if got := count(tn.alice); got != 2 {
		t.Errorf("after the lease: %d changes", got)
	}
	// What a crash leaves.
	lease("crashed", "- 1s")
	save(tn.alice, "later")
	if got := count(tn.amy); got != 1 || len(raw(t, st, "SELECT id FROM feed_lease")) != 1 {
		t.Errorf("a lease of a scope that is not readable: %d changes", got)
	}
	if got := count(tn.alice); got != 3 {
		t.Errorf("an expired lease holds the feed: %d changes", got)
	}
	noLeases(t, st)
	// A store without the table.
	raw(t, st, "REMOVE TABLE feed_lease")
	raw(t, st, "REMOVE TABLE wrote")
	if got := count(tn.alice); got != 3 {
		t.Errorf("without some tables: %d changes", got)
	}
}

// A write that lasts longer than its lease cannot commit below a cursor.
func TestWriteThatLosesItsLease(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	own, err := st.scope(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	tries := 0
	seen, _ := follow(t, st, ctx, "", func() {
		err = st.withFeedLease(ctx, own, []string{"mem_scope:a1"}, func(lease FeedLease) error {
			tries++
			if tries == 1 {
				raw(t, st, "UPDATE feed_lease SET expires_at = time::now() + 100ms")
			}
			w, params := lease.addTo(companionWrite{}, own.params(map[string]interface{}{"n": tries}))
			_, err := st.query(ctx, "{ "+w.before[0]+"; CREATE kv_memories CONTENT { "+own.contentFields()+"user_id: 'u', key: 'long', value: $n, content_hash: 'h' }; sleep(400ms); RETURN [{ done: true }]; }", params)
			return err
		})
	})
	if err != nil || tries != 2 {
		t.Errorf("%d tries, %v", tries, err)
	}
	if rows := raw(t, st, "SELECT * FROM kv_memories WHERE key = 'long'"); len(rows) != 1 || fmt.Sprint(rows[0]["value"]) != "2" {
		t.Errorf("the first try was committed: %v", rows)
	}
	wantDelivered(t, st, "long", seen, "mem_scope:a1", "kv_memories")
	noLeases(t, st)

	failed := errors.New("no")
	if err := st.withFeedLease(ctx, own, []string{"mem_scope:a1"}, func(FeedLease) error { return failed }); !errors.Is(err, failed) {
		t.Error(err)
	}
	noLeases(t, st)
}
