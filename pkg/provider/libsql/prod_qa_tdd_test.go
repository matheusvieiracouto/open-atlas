package libsql

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

type stubRebuildTransport struct {
	seqVal      int64
	restoredSeq int64
}

func (st *stubRebuildTransport) Execute(ctx context.Context, sqlStmt string, args ...any) (*StmtResult, error) {
	q := strings.ToLower(sqlStmt)
	switch {
	case strings.Contains(q, "sqlite_master"):
		return &StmtResult{Rows: [][]Value{{{Type: "integer", Value: "1"}}}}, nil
	case strings.HasPrefix(q, "select seq from sqlite_sequence"):
		return &StmtResult{Rows: [][]Value{{{Type: "integer", Value: jsonNumberStr(st.seqVal)}}}}, nil
	case strings.HasPrefix(q, "update sqlite_sequence"):
		if len(args) > 0 {
			if n, ok := args[0].(int64); ok {
				st.restoredSeq = n
			}
		}
		return &StmtResult{}, nil
	case strings.Contains(q, `"users"`):
		return &StmtResult{Rows: [][]Value{{{Type: "integer", Value: "1"}, {Type: "text", Value: "alice"}}}}, nil
	case strings.Contains(q, `"__new_users"`):
		return &StmtResult{Rows: [][]Value{{{Type: "integer", Value: "1"}, {Type: "text", Value: "alice"}}}}, nil
	case strings.Contains(q, `"__bad_users"`):
		return &StmtResult{Rows: [][]Value{{{Type: "integer", Value: "1"}, {Type: "integer", Value: "0"}}}}, nil
	default:
		return &StmtResult{}, nil
	}
}

func (st *stubRebuildTransport) ExecuteBatch(ctx context.Context, stmts []Stmt) (*BatchResult, error) {
	return &BatchResult{}, nil
}
func (st *stubRebuildTransport) Close(ctx context.Context) error                     { return nil }
func (st *stubRebuildTransport) OpenStream(ctx context.Context) (hranaStream, error) { return nil, nil }

func jsonNumberStr(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestLibSQL_ExecuteTypedOp_RebuildVerifyAndSequence(t *testing.T) {
	tr := &stubRebuildTransport{seqVal: 4000}
	s := &session{transport: tr}
	state := &provider.RuntimeState{}
	colsJSON, _ := json.Marshal([]string{"id", "name"})

	if err := s.ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpVerifyRebuildExpected,
		Target: "users",
		Params: map[string]string{"from_table": "users", "tmp_table": "__new_users", "columns": string(colsJSON)},
	}, state); err != nil {
		t.Fatalf("matching rebuild verify failed: %v", err)
	}

	err := s.ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpVerifyRebuildExpected,
		Target: "users",
		Params: map[string]string{"from_table": "users", "tmp_table": "__bad_users", "columns": string(colsJSON)},
	}, state)
	if err == nil || !strings.Contains(err.Error(), "typed content hash mismatch") {
		t.Fatalf("expected typed content hash mismatch error, got %v", err)
	}

	if err := s.ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpPreserveSequence,
		Target: "users",
		Params: map[string]string{"phase": "capture", "table": "users"},
	}, state); err != nil {
		t.Fatalf("capture sequence: %v", err)
	}
	if state.Sequences["users"] != 4000 {
		t.Fatalf("expected captured seq 4000, got %d", state.Sequences["users"])
	}
	tr.seqVal = 3999
	if err := s.ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpPreserveSequence,
		Target: "users",
		Params: map[string]string{"phase": "restore", "from_table": "users", "table": "users"},
	}, state); err != nil {
		t.Fatalf("restore sequence: %v", err)
	}
	if tr.restoredSeq != 4000 {
		t.Fatalf("expected restored seq 4000, got %d", tr.restoredSeq)
	}
}
