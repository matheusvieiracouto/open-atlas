package d1

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"stratum/pkg/provider"
)

func TestRealSQLD_D1_RecordFailurePreservesAppliedAndPartialHashes(t *testing.T) {
	var capturedSQL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SQL string `json:"sql"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		capturedSQL = body.SQL
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"result":[{"success":true,"results":[],"meta":{"changes":1}}]}`))
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		APIBase:   srv.URL,
		AccountID:  "acc1",
		DatabaseID: "db1",
		Token:   "tok1",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	s := &session{client: c}
	if err := s.RecordFailure(context.Background(), provider.Revision{
		Version:         "202601010001",
		Error:           "boom",
		ErrorStmt:       "SELECT * FROM missing",
		ExecutionTimeNS: 42,
	}); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if !strings.Contains(capturedSQL, "CASE WHEN excluded.applied > 0 THEN excluded.applied ELSE atlas_schema_revisions.applied END") {
		t.Fatalf("D1 RecordFailure must preserve existing applied count, got SQL:\n%s", capturedSQL)
	}
	if !strings.Contains(capturedSQL, "ELSE atlas_schema_revisions.partial_hashes END") {
		t.Fatalf("D1 RecordFailure must preserve existing partial_hashes, got SQL:\n%s", capturedSQL)
	}
}
