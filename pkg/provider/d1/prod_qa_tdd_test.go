package d1

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

func TestStripTxModeDirective_PreservesStringLiterals(t *testing.T) {
	src := "-- atlas:txmode none\nINSERT INTO notes (id, body) VALUES (1, 'hello\n-- atlas:txmode none\nworld');\n"
	got := stripTxModeDirective(src)
	if strings.HasPrefix(strings.TrimSpace(got), "-- atlas:txmode") {
		t.Fatalf("expected top-level directive stripped, got:\n%s", got)
	}
	wantLiteral := "'hello\n-- atlas:txmode none\nworld'"
	if !strings.Contains(got, wantLiteral) {
		t.Fatalf("string literal was corrupted by stripTxModeDirective:\n%s", got)
	}
}

func TestExecuteTypedOp_VerifyRebuildExpectedAndPreserveSequence(t *testing.T) {
	var seqVal int64 = 100
	var restoredSeq int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req QueryRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		sqlLower := strings.ToLower(req.SQL)
		var res []map[string]any
		switch {
		case strings.Contains(sqlLower, "sqlite_master"):
			res = []map[string]any{{"cnt": 1}}
		case strings.HasPrefix(sqlLower, "select seq from sqlite_sequence"):
			if restoredSeq > 0 {
				res = []map[string]any{{"seq": restoredSeq}}
			} else {
				res = []map[string]any{{"seq": seqVal}}
			}
		case strings.HasPrefix(sqlLower, "update sqlite_sequence"):
			if len(req.Params) > 0 {
				if f, ok := req.Params[0].(float64); ok {
					restoredSeq = int64(f)
				}
			}
		case strings.Contains(sqlLower, `"users"`):
			res = []map[string]any{{"__t_0": "integer", "__v_0": 1, "__t_1": "text", "__v_1": "alice"}}
		case strings.Contains(sqlLower, `"__new_users"`):
			res = []map[string]any{{"__t_0": "integer", "__v_0": 1, "__t_1": "text", "__v_1": "alice"}}
		case strings.Contains(sqlLower, `"__bad_users"`):
			res = []map[string]any{{"__t_0": "integer", "__v_0": 1, "__t_1": "integer", "__v_1": 0}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"result":  []map[string]any{{"results": res, "success": true}},
		})
	}))
	defer srv.Close()

	t.Setenv("STRATUM_D1_API_BASE", srv.URL)
	t.Setenv("CLOUDFLARE_API_TOKEN", "d1_test_tok_999")
	p := New()
	sess, err := p.Open(context.Background(), "d1://acc1/db1", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(context.Background())

	state := &provider.RuntimeState{}
	colsJSON, _ := json.Marshal([]string{"id", "name"})
	// 1. Matching rebuild hash passes
	if err := sess.Executor().ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpVerifyRebuildExpected,
		Target: "users",
		Params: map[string]string{"from_table": "users", "tmp_table": "__new_users", "columns": string(colsJSON)},
	}, state); err != nil {
		t.Fatalf("expected matching rebuild verify to pass: %v", err)
	}
	// 2. Lossy mismatch is blocked
	err = sess.Executor().ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpVerifyRebuildExpected,
		Target: "users",
		Params: map[string]string{"from_table": "users", "tmp_table": "__bad_users", "columns": string(colsJSON)},
	}, state)
	if err == nil || !strings.Contains(err.Error(), "typed content hash mismatch") {
		t.Fatalf("expected typed content hash mismatch error, got %v", err)
	}
	// 3. Preserve sequence capture + restore
	if err := sess.Executor().ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpPreserveSequence,
		Target: "users",
		Params: map[string]string{"phase": "capture", "table": "users"},
	}, state); err != nil {
		t.Fatalf("capture sequence: %v", err)
	}
	if state.Sequences["users"] != 100 {
		t.Fatalf("expected captured seq 100, got %d", state.Sequences["users"])
	}
	seqVal = 50
	if err := sess.Executor().ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpPreserveSequence,
		Target: "users",
		Params: map[string]string{"phase": "restore", "from_table": "users", "table": "users"},
	}, state); err != nil {
		t.Fatalf("restore sequence: %v", err)
	}
	if restoredSeq != 100 {
		t.Fatalf("expected restored seq 100, got %d", restoredSeq)
	}
}
