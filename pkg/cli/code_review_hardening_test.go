package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

type stubNonTxExecSession struct {
	provider.Session
	exec *stubNonTxExecutor
}

func (s *stubNonTxExecSession) Executor() provider.Executor { return s.exec }

type stubNonTxExecutor struct {
	executed []string
	failOn   string
}

func (e *stubNonTxExecutor) BeginAtomic(context.Context) (provider.TxHandle, error) {
	return nil, errors.New("not implemented")
}

func (e *stubNonTxExecutor) ExecNonTx(_ context.Context, query string, _ ...any) error {
	e.executed = append(e.executed, query)
	if e.failOn != "" && strings.Contains(query, e.failOn) {
		return errors.New("simulated REPACK failure")
	}
	return nil
}

func (e *stubNonTxExecutor) ExecuteTypedOp(context.Context, provider.TxHandle, plan.TypedOperation, *provider.RuntimeState) error {
	return nil
}

func (e *stubNonTxExecutor) DiscardMigrationConn() error { return nil }

func TestCodeReview_TxModeNoneRestoresStatementTimeoutOnError(t *testing.T) {
	exec := &stubNonTxExecutor{failOn: "REPACK (CONCURRENTLY)"}
	sess := &stubNonTxExecSession{exec: exec}
	ep := &plan.ExecutionPlan{
		Groups: []plan.PlanGroup{{
			ID:     "pg-repack-public-items",
			TxMode: plan.TxModeNone,
			Operations: []plan.Operation{
				{ID: "op1", SQL: "SET statement_timeout = 0;"},
				{ID: "op2", SQL: `REPACK (CONCURRENTLY) "public"."items";`},
				{ID: "op3", SQL: "RESET statement_timeout;"},
			},
		}},
	}

	err := executeExecutionPlan(context.Background(), "postgres", sess, ep)
	if err == nil {
		t.Fatalf("expected error from failing REPACK op")
	}
	if len(exec.executed) != 3 {
		t.Fatalf("expected 3 ExecNonTx calls (SET, REPACK, deferred RESET), got %d: %+v", len(exec.executed), exec.executed)
	}
	if exec.executed[2] != "RESET statement_timeout;" {
		t.Fatalf("expected deferred RESET statement_timeout; on error, got %q", exec.executed[2])
	}
}

func TestCodeReview_SharedCLILockName(t *testing.T) {
	if defaultCLILockName != "atlas_migrate_execute" {
		t.Fatalf("expected shared CLI lock name atlas_migrate_execute, got %q", defaultCLILockName)
	}
	_ = time.Second
}
