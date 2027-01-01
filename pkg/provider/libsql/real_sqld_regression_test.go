package libsql

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"stratum/pkg/provider"
)

func TestRealSQLD_HranaV2HTTPBatchResultField(t *testing.T) {
	// Real sqld 0.24.32 / Turso Cloud returns "type":"batch" with "result":{step_results, step_errors}
	// (not "batch_result"). StreamResponse.UnmarshalJSON must decode both shapes.
	raw := []byte(`{
		"baton": null,
		"results": [{
			"type": "ok",
			"response": {
				"type": "batch",
				"result": {
					"step_results": [
						{"cols": [], "rows": [], "affected_row_count": 0},
						{"cols": [{"name": "owner_id"}], "rows": [[{"type": "text", "value": "owner-abc"}]], "affected_row_count": 0}
					],
					"step_errors": [null, null]
				}
			}
		}]
	}`)
	var pr PipelineResp
	if err := json.Unmarshal(raw, &pr); err != nil {
		t.Fatalf("unmarshal real sqld batch response: %v", err)
	}
	if len(pr.Results) != 1 || pr.Results[0].Response == nil || pr.Results[0].Response.Batch == nil {
		t.Fatalf("expected decoded BatchResult from 'result' field, got %+v", pr)
	}
	br := pr.Results[0].Response.Batch
	if len(br.StepResults) != 2 || len(br.StepResults[1].Rows) != 1 {
		t.Fatalf("unexpected StepResults: %+v", br.StepResults)
	}
	v, err := br.StepResults[1].Rows[0][0].GoValue()
	if err != nil || v != "owner-abc" {
		t.Fatalf("expected owner-abc, got %v (err=%v)", v, err)
	}
}

func TestRealSQLD_RecordFailurePreservesAppliedAndPartialHashes(t *testing.T) {
	var capturedSQL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req PipelineReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Requests) > 0 && req.Requests[0].Stmt != nil {
			capturedSQL = req.Requests[0].Stmt.SQL
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"baton":null,"results":[{"type":"ok","response":{"type":"execute","result":{"cols":[],"rows":[],"affected_row_count":1}}},{"type":"ok","response":{"type":"close"}}]}`))
	}))
	defer srv.Close()

	c := NewHTTPClient(srv.URL, "", srv.Client(), nil)
	s := &session{transport: c}
	if err := s.RecordFailure(context.Background(), provider.Revision{
		Version:         "202601010001",
		Error:           "boom",
		ErrorStmt:       "SELECT * FROM missing",
		ExecutionTimeNS: 42,
	}); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}
	if !strings.Contains(capturedSQL, "CASE WHEN excluded.applied > 0 THEN excluded.applied ELSE atlas_schema_revisions.applied END") {
		t.Fatalf("libSQL RecordFailure must preserve existing applied count when excluded.applied == 0, got SQL:\n%s", capturedSQL)
	}
	if !strings.Contains(capturedSQL, "ELSE atlas_schema_revisions.partial_hashes END") {
		t.Fatalf("libSQL RecordFailure must preserve existing partial_hashes when excluded.partial_hashes is empty/null, got SQL:\n%s", capturedSQL)
	}
}
