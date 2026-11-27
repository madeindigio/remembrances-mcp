package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/madeindigio/remembrances-mcp/v2/internal/storage"
)

// TestHealthReportsADegradedRepair asserts /health stays a 200 liveness
// probe and names the failed startup repair in its status.
func TestHealthReportsADegradedRepair(t *testing.T) {
	h := NewHTTPTransport(":0")
	read := func() (int, string) {
		rec := httptest.NewRecorder()
		h.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		var body map[string]string
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("health body is not JSON: %v", err)
		}
		return rec.Code, body["status"]
	}

	t.Cleanup(func() { storage.SetDegradedReason("") })
	if code, status := read(); code != http.StatusOK || status != "ok" {
		t.Fatalf("healthy: got %d %q", code, status)
	}
	storage.SetDegradedReason("v13 repair failed: boom")
	if code, status := read(); code != http.StatusOK || status != "degraded: v13 repair failed: boom" {
		t.Errorf("degraded: got %d %q", code, status)
	}
}
