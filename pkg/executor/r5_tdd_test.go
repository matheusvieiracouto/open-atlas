package executor

import (
	"context"
	"testing"

	"stratum/pkg/provider"
)

type mockRowScanner struct {
	vals []any
	err  error
}

func (m *mockRowScanner) Scan(dest ...any) error {
	if m.err != nil {
		return m.err
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *bool:
			*d = m.vals[i].(bool)
		case *string:
			*d = m.vals[i].(string)
		}
	}
	return nil
}

type nonTxQueryExec struct {
	provider.Executor
	beginCalls   int
	nonTxQueries int
	row          provider.RowScanner
}

func (e *nonTxQueryExec) BeginAtomic(context.Context) (provider.TxHandle, error) {
	e.beginCalls++
	return nil, nil
}
func (e *nonTxQueryExec) QueryRowNonTx(context.Context, string, ...any) provider.RowScanner {
	e.nonTxQueries++
	return e.row
}

type nonTxQuerySession struct {
	provider.Session
	exec *nonTxQueryExec
}

func (s *nonTxQuerySession) Executor() provider.Executor { return s.exec }

func TestR5_Executor_VerifyPGConcurrentIndexUsesNonTxQueryRower(t *testing.T) {
	exec := &nonTxQueryExec{
		row: &mockRowScanner{vals: []any{true, "CREATE INDEX idx_u ON public.users (email)"}},
	}
	sess := &nonTxQuerySession{exec: exec}
	exists, valid, def, err := verifyPGConcurrentIndex(context.Background(), sess, "public", "idx_u")
	if err != nil {
		t.Fatalf("verifyPGConcurrentIndex: %v", err)
	}
	if !exists || !valid || def == "" {
		t.Fatalf("unexpected result: exists=%v valid=%v def=%q", exists, valid, def)
	}
	if exec.beginCalls != 0 {
		t.Fatalf("expected 0 BeginAtomic calls when NonTxQueryRower is supported, got %d", exec.beginCalls)
	}
	if exec.nonTxQueries != 1 {
		t.Fatalf("expected 1 QueryRowNonTx call, got %d", exec.nonTxQueries)
	}
}
