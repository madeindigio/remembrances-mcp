//go:build integration

package storage

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"
)

// The events hybrid ranking fixtures (A3). They pin the order SearchEvents
// returns for one query in each mode, so a change of engine scoring (3.x to
// 4.x BM25) or of the weights shows up as a test failure rather than as a
// quiet drift in what an agent recalls.
//
// The query is the text "deploy pipeline" with an embedding along axis 0.
// Each event has a known cosine to that embedding:
//
//	both     lexical match, cosine 0.8  -> must rank first in hybrid
//	semantic no lexical match, cosine 1.0
//	lexical  lexical match (twice), cosine 0
//	partial  one query term, cosine 0.5
//	noise*   no match, cosine 0          -> must never be returned in hybrid
var rankingFixture = []struct {
	name    string
	content string
	axes    map[int]float32
}{
	{"both", "the deploy pipeline failed during the release", map[int]float32{0: 0.8, 1: 0.6}},
	{"semantic", "shipping the build to production broke", map[int]float32{0: 1}},
	{"lexical", "deploy pipeline notes: deploy pipeline checklist", map[int]float32{2: 1}},
	{"partial", "the pipeline for data exports", map[int]float32{0: 0.5, 3: 0.866}},
	{"noise1", "lunch menu for friday", map[int]float32{4: 1}},
	{"noise2", "weekly sync agenda and notes", map[int]float32{5: 1}},
	{"noise3", "holiday calendar for the office", map[int]float32{6: 1}},
	{"noise4", "coffee machine is broken again", map[int]float32{7: 1}},
}

func axisVec(axes map[int]float32) []float32 {
	out := make([]float32, EmbeddingDimension())
	var n float64
	for i, v := range axes {
		out[i] = v
		n += float64(v * v)
	}
	for i := range out {
		out[i] /= float32(math.Sqrt(n))
	}
	return out
}

func seedRanking(t *testing.T) (*tenants, context.Context) {
	t.Helper()
	tn := newTenants(t)
	ctx := as(tn.alice)
	for _, e := range rankingFixture {
		if _, _, err := tn.st.SaveEvent(ctx, "", "ranking", e.content, axisVec(e.axes), map[string]interface{}{"fixture": e.name}); err != nil {
			t.Fatalf("SaveEvent %s: %v", e.name, err)
		}
	}
	return tn, ctx
}

func rankedNames(t *testing.T, got []EventSearchResult) []string {
	t.Helper()
	byContent := map[string]string{}
	for _, e := range rankingFixture {
		byContent[e.content] = e.name
	}
	var names []string
	for _, r := range got {
		names = append(names, byContent[r.Event.Content])
		t.Logf("  %-8s relevance %.4f", byContent[r.Event.Content], r.Relevance)
	}
	return names
}

// expectedRanking is the pinned order per search mode. It is the same on 3.x
// and 4.x for every mode with the saturated BM25 (see surrealdb_events.go);
// before the re-tune, 4.0 put "partial" above "semantic" in hybrid mode.
var expectedRanking = map[string][]string{
	"hybrid": {"both", "semantic", "partial", "lexical"},
	"text":   {"lexical", "both", "partial"}, // every term first, then "partial"
	"vector": {"semantic", "both", "partial"},
}

func TestEventsHybridRanking(t *testing.T) {
	tn, ctx := seedRanking(t)
	version, _ := tn.st.EngineVersion(context.Background())
	t.Logf("engine %s", version)

	q := axisVec(map[int]float32{0: 1})
	modes := map[string]EventSearchParams{
		"hybrid": {Subject: "ranking", Query: "deploy pipeline", Embedding: q, Limit: 10},
		"text":   {Subject: "ranking", Query: "deploy pipeline", Limit: 10},
		"vector": {Subject: "ranking", Embedding: q, Limit: 3},
	}
	for _, mode := range []string{"hybrid", "text", "vector"} {
		t.Run(mode, func(t *testing.T) {
			got, err := tn.st.SearchEvents(ctx, modes[mode])
			if err != nil {
				t.Fatalf("SearchEvents: %v", err)
			}
			names := rankedNames(t, got)
			want := expectedRanking[mode]
			if strings.Join(names, ",") != strings.Join(want, ",") {
				t.Fatalf("%s order on %s = %v, want %v", mode, version, names, want)
			}
			for _, r := range got {
				if r.Relevance < 0 || r.Relevance > 1 {
					t.Errorf("relevance %.4f outside [0,1]", r.Relevance)
				}
			}
		})
	}
}

// A question rarely repeats every word of the event that answers it. Without
// an embedding there is no semantic leg to recover it, so one shared term is
// enough, and an event without any shared term stays out.
func TestEventsTextSearchMatchesAnyTerm(t *testing.T) {
	tn, ctx := seedRanking(t)

	search := func(query string, limit int) []string {
		t.Helper()
		got, err := tn.st.SearchEvents(ctx, EventSearchParams{Subject: "ranking", Query: query, Limit: limit})
		if err != nil {
			t.Fatalf("SearchEvents %q: %v", query, err)
		}
		return rankedNames(t, got)
	}

	if got := search("which machine makes the coffee", 1); len(got) != 1 || got[0] != "noise4" {
		t.Errorf("a question sharing some terms = %v, want [noise4]", got)
	}
	if got := search("?! ...", 10); len(got) != 0 {
		t.Errorf("a query of punctuation = %v, want nothing", got)
	}
	if got := search("zarquon", 10); len(got) != 0 {
		t.Errorf("a query sharing no term = %v, want nothing", got)
	}

	other, err := tn.st.SearchEvents(as(tn.bob), EventSearchParams{Query: "deploy coffee", Limit: 10})
	if err != nil {
		t.Fatalf("SearchEvents as the other org: %v", err)
	}
	if len(other) != 0 {
		t.Errorf("another org sees %d events, want none", len(other))
	}
}

// An event with every term keeps its place whatever BM25 thinks of the partial
// ones: here short events with one term score above the long event with both.
func TestEventsTextSearchPutsEveryTermFirst(t *testing.T) {
	tn := newTenants(t)
	ctx := as(tn.alice)
	save := func(subject, content string) {
		t.Helper()
		if _, _, err := tn.st.SaveEvent(ctx, "", subject, content, axisVec(map[int]float32{0: 1}), nil); err != nil {
			t.Fatalf("SaveEvent: %v", err)
		}
	}
	full := "kafka and zookeeper " + strings.Repeat("were reviewed along with many other parts of the platform ", 12)
	save("ops", full)
	for i := 0; i < 6; i++ {
		save("ops", "zookeeper zookeeper zookeeper "+strings.Repeat("x", i+1))
	}
	save("other", "zookeeper")

	got, err := tn.st.SearchEvents(ctx, EventSearchParams{Subject: "ops", Query: "kafka zookeeper", Limit: 3})
	if err != nil {
		t.Fatalf("SearchEvents: %v", err)
	}
	if len(got) != 3 || got[0].Event.Content != full {
		t.Fatalf("got %d events, want 3 with the one that has every term first", len(got))
	}
	seen := map[string]bool{}
	for _, r := range got {
		if r.Event.Subject != "ops" {
			t.Errorf("the subject filter let %q through", r.Event.Subject)
		}
		if seen[r.Event.ID] {
			t.Errorf("event %s returned twice", r.Event.ID)
		}
		seen[r.Event.ID] = true
	}

	past := time.Now().Add(-time.Hour)
	old, err := tn.st.SearchEvents(ctx, EventSearchParams{Query: "zookeeper", ToDate: &past, Limit: 10})
	if err != nil {
		t.Fatalf("SearchEvents with to_date: %v", err)
	}
	if len(old) != 0 {
		t.Errorf("the date filter let %d events through", len(old))
	}
}
