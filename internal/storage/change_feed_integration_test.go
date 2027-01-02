//go:build integration

package storage

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

// mirror is a consumer that keeps rows by id. The last one wins and it compares
// no versions. In a page it writes first and deletes then.
type mirror map[string]int64

func (m mirror) apply(page []Change) {
	for _, c := range page {
		if !c.Deleted {
			m[c.ID] = c.Version
		}
	}
	for _, c := range page {
		if c.Deleted {
			delete(m, c.ID)
		}
	}
}

// pull applies the feed until a page is empty.
func (m mirror) pull(t *testing.T, st *SurrealDBStorage, ctx context.Context, from string, limit int) string {
	t.Helper()
	for {
		page, next, err := st.ListChanges(ctx, "", from, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			return next
		}
		if next == from {
			t.Fatal("the cursor did not advance")
		}
		m.apply(page)
		from = next
	}
}

// wantStore checks that the consumer has the live facts of the store.
func (m mirror) wantStore(t *testing.T, st *SurrealDBStorage, name string) {
	t.Helper()
	result, err := st.query(context.Background(), "SELECT id, version, valid_to FROM kv_memories", nil)
	if err != nil {
		t.Error(err)
		return
	}
	live, missing, kept := 0, 0, 0
	for _, row := range (*result)[0].Result {
		id, _ := RecordIDString(row["id"])
		version, _ := ToInt64(row["version"])
		got, ok := m[id]
		if !getTime(row, "valid_to").IsZero() {
			if ok {
				kept++
			}
			continue
		}
		if live++; got != version {
			missing++
		}
	}
	if missing > 0 || kept > 0 || len(m) != live {
		t.Errorf("%s: the consumer has %d rows and the store %d; %d are missing and %d were deleted", name, len(m), live, missing, kept)
	}
}

func TestConsumerWithAnOldCursor(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	save := func(i int, value string) {
		t.Helper()
		if err := st.SaveFact(ctx, "", fmt.Sprint("k", i), value); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 12 {
		save(i, "one")
	}
	m := mirror{}
	page, _, err := st.ListChanges(ctx, "", "", 7)
	if err != nil {
		t.Fatal(err)
	}
	m.apply(page)
	last := page[len(page)-1]
	old := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("1|%d|%d|`%s`", last.Version, last.UpdatedAt.UnixNano(), last.ID)))
	for i := range 6 {
		save(2*i, "two")
	}
	for i := range 4 {
		if err := st.DeleteFact(ctx, "", fmt.Sprint("k", 3*i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, limit := range []int{1, 2, 5, 100} {
		again := mirror{}
		for id, version := range m {
			again[id] = version
		}
		end := again.pull(t, st, ctx, old, limit)
		again.wantStore(t, st, fmt.Sprint("pages of ", limit))
		// To read all of it once more changes nothing.
		again.pull(t, st, ctx, old, limit)
		again.wantStore(t, st, fmt.Sprint("again, pages of ", limit))
		if again.pull(t, st, ctx, end, limit) != end {
			t.Error("the end moved")
		}
	}
}

// A write that is still open when a later one commits.
func TestFeedWaitsForAShortWrite(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	st.feedSettle = time.Second
	done := make(chan error, 1)
	go func() {
		_, err := st.query(ctx, `{ CREATE kv_memories SET org_id = org:a, scope = mem_scope:a1, user_id = 'u', key = 'slow', value = 1, content_hash = 'slow',
			updated_at = time::now(), version = sequence::nextval('mem_version'); sleep(400ms); RETURN [{ done: true }]; }`, nil)
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := st.SaveFact(ctx, "", "fast", "x"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Skip("the machine is too slow for this test")
	default:
	}
	page, next, err := st.ListChanges(ctx, "", "", 10)
	if err != nil || len(page) != 2 || page[0].Payload["key"] != "slow" || page[1].Payload["key"] != "fast" {
		t.Errorf("%+v %v", page, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// What is old does not wait.
	time.Sleep(time.Second)
	start := time.Now()
	if page, _, err = st.ListChanges(ctx, "", "", 10); err != nil || len(page) != 2 {
		t.Errorf("%+v %v", page, err)
	}
	if page, _, err = st.ListChanges(ctx, "", next, 10); err != nil || len(page) != 0 {
		t.Errorf("%+v %v", page, err)
	}
	if took := time.Since(start); took > 800*time.Millisecond {
		t.Errorf("it waited %v", took)
	}

	st.feedSettle = time.Minute
	stopped, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, _, err := st.ListChanges(stopped, "", "", 10); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("cancelled: %v after %v", err, time.Since(start))
	}
}

// Many writers, and consumers that poll all the time. A poll waits, so there are
// several to have many. FEED_WRITES makes it longer.
func TestFeedWithManyWriters(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	st.feedSettle = 0 // the real time
	want, err := strconv.Atoi(os.Getenv("FEED_WRITES"))
	if err != nil {
		want = 500
	}
	// A page is empty when all its rows change again during the wait. This one
	// does not, so the first page has a row however slow the machine is.
	if err := st.SaveFact(ctx, "", "rests", "x"); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int64
	var writers sync.WaitGroup
	for g := range 8 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for i := 0; writes.Load() < int64(want); i++ {
				key := fmt.Sprint(g, "-", i/3)
				var err error
				if i%3 == 2 && i%2 == 0 {
					err = st.DeleteFact(ctx, "", key)
				} else {
					err = st.SaveFact(ctx, "", key, fmt.Sprint(g, " ", i))
				}
				if err != nil {
					t.Error(err)
					return
				}
				writes.Add(1)
			}
		}()
	}
	done := make(chan struct{})
	go func() { writers.Wait(); close(done) }()

	var polls atomic.Int64
	var consumers sync.WaitGroup
	for n := range 16 {
		consumers.Add(1)
		go func() {
			defer consumers.Done()
			time.Sleep(time.Duration(n) * 120 * time.Millisecond)
			m, cursor, empty := mirror{}, "", 0
			for running := true; running; {
				select {
				case <-done:
					running = false
				default:
					written := writes.Load() > 0
					page, next, err := st.ListChanges(ctx, "", cursor, 1000)
					if err != nil {
						t.Error(err)
						return
					}
					if polls.Add(1); len(page) == 0 {
						if written {
							empty++
						}
					} else if next == cursor {
						t.Error("the cursor did not advance")
						return
					}
					m.apply(page)
					cursor = next
				}
			}
			if empty > 0 {
				t.Errorf("%d polls gave nothing while there were writes", empty)
			}
			for {
				page, next, err := st.ListChanges(ctx, "", cursor, 1000)
				if err != nil {
					t.Error(err)
					return
				}
				if len(page) == 0 {
					break
				}
				m.apply(page)
				cursor = next
			}
			m.wantStore(t, st, fmt.Sprint("consumer ", n))
		}()
	}
	consumers.Wait()
	t.Logf("%d writes, %d polls", writes.Load(), polls.Load())
}

// Writes of many rows at once, each longer than it is alone. FEED_ROUNDS makes
// it longer.
func TestFeedWithManyWritersOfManyRows(t *testing.T) {
	tn := newTenants(t)
	ctx, st := as(tn.alice), tn.st
	st.feedSettle = 0 // the real time
	rounds, err := strconv.Atoi(os.Getenv("FEED_ROUNDS"))
	if err != nil {
		rounds = 1
	}
	pieces := make([][]float32, 50)
	for i := range pieces {
		pieces[i] = vec(i)
	}
	var mu sync.Mutex
	longest := map[string]time.Duration{}
	write := func(name string, run func() error) bool {
		start := time.Now()
		err := run()
		mu.Lock()
		longest[name] = max(longest[name], time.Since(start).Round(time.Millisecond))
		mu.Unlock()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		return err == nil
	}
	var writers sync.WaitGroup
	for g := range 12 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for round := range rounds {
				name := fmt.Sprint(g, "-", round)
				var event string
				ok := write("IndexVectorPieces", func() error { return st.IndexVectorPieces(ctx, "", name, vec(g), pieces, nil) }) &&
					write("UpdateVectorPieces", func() error {
						found, err := st.query(ctx, "SELECT id FROM vector_memories WHERE content = $name", map[string]interface{}{"name": name})
						if err != nil {
							return err
						}
						return st.UpdateVectorPieces(ctx, extractRecordID((*found)[0].Result[0]["id"]), "", name+" again", vec(g), pieces, nil)
					}) &&
					write("SaveEventPieces", func() error {
						_, _, err := st.SaveEventPieces(ctx, "", "s", name, vec(g), pieces, nil)
						return err
					}) &&
					write("SaveEventPieces, a few", func() (err error) {
						event, _, err = st.SaveEventPieces(ctx, "", "s", name, vec(g), pieces[:5], nil)
						return err
					}) &&
					write("DeleteEvent", func() error { return st.DeleteEvent(ctx, event, "") })
				for i := 0; ok && i < 50; i++ {
					ok = write("CreateEntity", func() error { return st.CreateEntity(ctx, "person", name, nil) })
				}
				if !ok || !write("DeleteEntity", func() error { return st.DeleteEntity(ctx, name) }) {
					return
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { writers.Wait(); close(done) }()
	facts := make(chan struct{})
	go func() {
		defer close(facts)
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			case <-time.After(10 * time.Millisecond):
				if !write("SaveFact", func() error { return st.SaveFact(ctx, "", fmt.Sprint("fact", i), "x") }) {
					return
				}
			}
		}
	}()

	seen, cursor := map[string]Change{}, ""
	for running := true; ; {
		select {
		case <-facts:
			running = false
		default:
		}
		page, next, err := st.ListChanges(ctx, "", cursor, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page {
			seen[c.ID] = c
		}
		cursor = next
		if !running && len(page) == 0 {
			break
		}
	}
	<-done
	wantDelivered(t, st, "many writers", seen, "mem_scope:a1", "vector_memories", "events", "entities", "kv_memories")
	noLeases(t, st)
	t.Logf("%d rows, the longest writes: %v", len(seen), longest)
}
