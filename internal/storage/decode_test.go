package storage

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

func TestToInt64AcceptsEveryNumericKind(t *testing.T) {
	cases := []struct {
		name string
		in   interface{}
		want int64
	}{
		{"int", int(7), 7},
		{"int8", int8(-7), -7},
		{"int16", int16(7), 7},
		{"int32", int32(7), 7},
		{"int64", int64(math.MaxInt64), math.MaxInt64},
		{"uint", uint(7), 7},
		{"uint8", uint8(7), 7},
		{"uint16", uint16(7), 7},
		{"uint32", uint32(math.MaxUint32), math.MaxUint32},
		{"uint64", uint64(7), 7},
		{"float32", float32(7), 7},
		{"float64 from JSON", float64(42), 42},
		{"json.Number int", json.Number("42"), 42},
		{"json.Number float", json.Number("42.0"), 42},
		{"numeric string", " 13 ", 13},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ToInt64(c.in)
			if err != nil {
				t.Fatalf("ToInt64(%T %v): %v", c.in, c.in, err)
			}
			if got != c.want {
				t.Errorf("ToInt64(%T %v) = %d, want %d", c.in, c.in, got, c.want)
			}
		})
	}
}

func TestToInt64RefusesWhatIsNotAnInteger(t *testing.T) {
	cases := map[string]interface{}{
		"nil":               nil,
		"bool":              true,
		"struct":            struct{}{},
		"slice":             []interface{}{1},
		"map":               map[string]interface{}{"count": 1},
		"non-numeric":       "seven",
		"fractional float":  1.5,
		"NaN":               math.NaN(),
		"Inf":               math.Inf(1),
		"uint64 overflow":   uint64(math.MaxUint64),
		"float overflow":    1e30,
		"bad json.Number":   json.Number("x"),
		"fractional number": json.Number("1.5"),
		"record id":         models.NewRecordID("t", "k"),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if got, err := ToInt64(in); err == nil {
				t.Errorf("ToInt64(%T %v) = %d, want an error", in, in, got)
			}
		})
	}
}

func TestToFloat64AcceptsEveryNumericKind(t *testing.T) {
	cases := []struct {
		in   interface{}
		want float64
	}{
		{float64(0.5), 0.5},
		{float32(0.5), 0.5},
		{int64(-3), -3},
		{uint64(3), 3},
		{uint64(math.MaxUint64), float64(math.MaxUint64)},
		{uint8(3), 3},
		{int(3), 3},
		{json.Number("0.25"), 0.25},
		{models.DecimalString("-0.25"), -0.25},
		{"79228162514264337593543950335", 79228162514264337593543950335},
	}
	for _, c := range cases {
		got, err := ToFloat64(c.in)
		if err != nil {
			t.Fatalf("ToFloat64(%T %v): %v", c.in, c.in, err)
		}
		if got != c.want {
			t.Errorf("ToFloat64(%T %v) = %v, want %v", c.in, c.in, got, c.want)
		}
	}
	for _, bad := range []interface{}{nil, "x", "", "NaN", "inf", "0x1p-2", "1_000", " 1", "1e999", "secret", models.DecimalString("x"), true, json.Number("x"), json.Number("NaN"), json.Number("0x1p-2"), json.Number("1_0"), struct{}{}} {
		if got, err := ToFloat64(bad); err == nil {
			t.Errorf("ToFloat64(%T %v) = %v, want an error", bad, bad, got)
		} else if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), `"`) {
			t.Errorf("the error quotes the value: %v", err)
		}
	}
}

func TestRecordIDStringReadsEveryShape(t *testing.T) {
	rid := models.NewRecordID("entities", "john-doe")
	cases := []struct {
		name string
		in   interface{}
		want string
	}{
		{"nil is absent", nil, ""},
		{"string from the embedded path", "entities:abc", "entities:abc"},
		{"remote struct", rid, rid.String()},
		{"remote pointer", &rid, rid.String()},
		{"nil pointer", (*models.RecordID)(nil), ""},
		{"JSON round trip of the struct", map[string]interface{}{"Table": "entities", "ID": "abc"}, "entities:abc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := RecordIDString(c.in)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("RecordIDString = %q, want %q", got, c.want)
			}
		})
	}
	// The key is never truncated at the hyphen.
	if got, _ := RecordIDString(rid); !strings.Contains(got, "john-doe") {
		t.Errorf("RecordIDString lost the key: %q", got)
	}
	for _, bad := range []interface{}{42, true, map[string]interface{}{"Table": "t"}, struct{ A int }{1}} {
		if got, err := RecordIDString(bad); err == nil {
			t.Errorf("RecordIDString(%T %v) = %q, want an error", bad, bad, got)
		}
	}
}

// TestNormalizeRemoteRowFoldsTheCBORKinds pins the contract the helpers above
// rely on: after normalizeRemoteRow a remote row carries strings for ids,
// time.Time for datetimes, int64 for integers and float64 for floats, at any
// depth.
func TestNormalizeRemoteRowFoldsTheCBORKinds(t *testing.T) {
	when := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	rid := models.NewRecordID("mem_scope", "a1")
	row := map[string]interface{}{
		"id":      models.NewRecordID("entities", "john-doe"),
		"scope":   &rid,
		"when":    models.CustomDateTime{Time: when},
		"count":   uint64(3),
		"huge":    uint64(math.MaxUint64),
		"small":   int8(-1),
		"u32":     uint32(9),
		"score":   float32(0.5),
		"nested":  map[string]interface{}{"n": uint16(2), "ref": models.NewRecordID("t", "k")},
		"list":    []interface{}{uint8(1), models.NewRecordID("t", "k")},
		"missing": nil,
	}
	got := normalizeRemoteRow(row)

	if id, ok := got["id"].(string); !ok || !strings.Contains(id, "john-doe") {
		t.Errorf("id = %#v, want the full record id string", got["id"])
	}
	if got["scope"] != "mem_scope:a1" {
		t.Errorf("scope = %#v", got["scope"])
	}
	if got["when"] != when {
		t.Errorf("when = %#v", got["when"])
	}
	for key, want := range map[string]int64{"count": 3, "small": -1, "u32": 9} {
		if got[key] != want {
			t.Errorf("%s = %#v (%T), want int64 %d", key, got[key], got[key], want)
		}
	}
	if got["huge"] != uint64(math.MaxUint64) {
		t.Errorf("huge = %#v, want the uint64 kept rather than wrapped", got["huge"])
	}
	if got["score"] != float64(0.5) {
		t.Errorf("score = %#v (%T)", got["score"], got["score"])
	}
	nested := got["nested"].(map[string]interface{})
	if nested["n"] != int64(2) || nested["ref"] != "t:k" {
		t.Errorf("nested = %#v", nested)
	}
	list := got["list"].([]interface{})
	if list[0] != int64(1) || list[1] != "t:k" {
		t.Errorf("list = %#v", list)
	}
	if v, ok := got["missing"]; !ok || v != nil {
		t.Errorf("missing = %#v, %v", v, ok)
	}
}

func TestChangesFromResultDecodesEveryKindAndRefusesTheRest(t *testing.T) {
	rid := models.NewRecordID("vector_memories", "one")
	result := &[]QueryResult{{Status: "OK", Result: []map[string]interface{}{
		{"id": rid, "scope": "mem_scope:a1", "version": uint64(5)},
		{"id": "vector_memories:two", "scope": nil, "version": float64(6)},
		{"id": "vector_memories:three", "version": json.Number("7")},
	}}}
	changes, _, err := changesFromResult(result, "vector")
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 3 {
		t.Fatalf("changes = %+v", changes)
	}
	if changes[0].ID != "vector_memories:one" || changes[0].Scope != "mem_scope:a1" {
		t.Errorf("first change = %+v", changes[0])
	}
	for i, want := range []int64{5, 6, 7} {
		if changes[i].Version != want {
			t.Errorf("change %d version = %d, want %d", i, changes[i].Version, want)
		}
	}

	for name, row := range map[string]map[string]interface{}{
		"version":  {"id": "vector_memories:x", "version": true},
		"id":       {"id": 42, "version": int64(1)},
		"scope id": {"id": "vector_memories:x", "scope": 1.5, "version": int64(1)},
	} {
		bad := &[]QueryResult{{Status: "OK", Result: []map[string]interface{}{row}}}
		if got, _, err := changesFromResult(bad, "vector"); err == nil {
			t.Errorf("an undecodable %s was accepted: %+v", name, got)
		}
	}
}

func TestEmbeddingFromRowReadsEveryNumericKind(t *testing.T) {
	got, err := embeddingFromRow([]interface{}{float64(0.5), int64(1), uint64(0), float32(0.25), json.Number("2")})
	if err != nil {
		t.Fatal(err)
	}
	want := []float32{0.5, 1, 0, 0.25, 2}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("embedding = %v, want %v", got, want)
		}
	}
	if got, err := embeddingFromRow(nil); err != nil || got != nil {
		t.Errorf("an absent embedding = %v, %v", got, err)
	}
	if _, err := embeddingFromRow([]interface{}{0.5, "x"}); err == nil {
		t.Error("a non-numeric element was read as a number")
	}
}

func TestGetFloat64(t *testing.T) {
	row := map[string]interface{}{"a": int64(1), "b": float64(0.5), "c": nil, "d": "x"}
	if v, err := getFloat64(row, "a"); err != nil || v != 1 {
		t.Errorf("int64 = %v, %v", v, err)
	}
	if v, err := getFloat64(row, "b"); err != nil || v != 0.5 {
		t.Errorf("float64 = %v, %v", v, err)
	}
	if v, err := getFloat64(row, "c"); err != nil || v != 0 {
		t.Errorf("NONE = %v, %v", v, err)
	}
	if v, err := getFloat64(row, "absent"); err != nil || v != 0 {
		t.Errorf("absent = %v, %v", v, err)
	}
	if _, err := getFloat64(row, "d"); err == nil {
		t.Error("a string was read as a number")
	}
}

func TestParseEventResultsDecodesIDAndRelevance(t *testing.T) {
	s := &SurrealDBStorage{}
	rid := models.NewRecordID("events", "e1")
	result := &[]QueryResult{{Status: "OK", Result: []map[string]interface{}{
		{"id": rid, "relevance": int64(1), "created_at": time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)},
		{"id": "events:e2", "relevance": float64(0.25), "created_at": "2026-11-27T00:00:00Z"},
		{"id": "events:e3"},
	}}}
	got, err := s.parseEventResults(result)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("results = %+v", got)
	}
	if got[0].Event.ID != "events:e1" || got[0].Relevance != 1 {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Relevance != 0.25 || got[1].Event.CreatedAt.IsZero() {
		t.Errorf("second = %+v", got[1])
	}
	if got[0].Event.CreatedAt.IsZero() {
		t.Error("a remote time.Time created_at was dropped")
	}
	if got[2].Relevance != 1 {
		t.Errorf("a row without relevance = %v, want 1", got[2].Relevance)
	}

	bad := &[]QueryResult{{Status: "OK", Result: []map[string]interface{}{
		{"id": "events:e4", "relevance": "high"},
	}}}
	if _, err := s.parseEventResults(bad); err == nil {
		t.Error("a non-numeric relevance was accepted")
	}
}
