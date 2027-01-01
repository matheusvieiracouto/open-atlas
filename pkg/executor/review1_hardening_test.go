package executor

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

type rollbackTrackingTx struct {
	provider.TxHandle
	commitErr     error
	rollbackCalls int
}

func (t *rollbackTrackingTx) Commit(ctx context.Context) error {
	return t.commitErr
}

func (t *rollbackTrackingTx) Rollback(ctx context.Context) error {
	t.rollbackCalls++
	return t.TxHandle.Rollback(ctx)
}

type rollbackTrackingSession struct {
	provider.Session
	tx *rollbackTrackingTx
}

type rollbackTrackingExec struct {
	provider.Executor
	sess *rollbackTrackingSession
}

func (s *rollbackTrackingSession) Executor() provider.Executor {
	return &rollbackTrackingExec{Executor: s.Session.Executor(), sess: s}
}

func (e *rollbackTrackingExec) BeginAtomic(ctx context.Context) (provider.TxHandle, error) {
	inner, err := e.Executor.BeginAtomic(ctx)
	if err != nil {
		return nil, err
	}
	e.sess.tx = &rollbackTrackingTx{
		TxHandle:  inner,
		commitErr: fmt.Errorf("%w: deferred FK violation", provider.ErrDefiniteDBReject),
	}
	return e.sess.tx, nil
}

func TestReview1_Executor_NonTxRollsBackOnDefiniteCommitError(t *testing.T) {
	ctx := context.Background()
	baseSess, err := sqlite.New().Open(ctx, "sqlite://:memory:", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer baseSess.Close(ctx)
	sess := &rollbackTrackingSession{Session: baseSess}

	err = ApplyNonTxWithResumeHash(
		ctx, sess, "20260101000001", "test_rollback", "normhash",
		[]string{"CREATE TABLE t (id INT)"},
		nil,
	)
	if !errors.Is(err, provider.ErrDefiniteDBReject) {
		t.Fatalf("expected ErrDefiniteDBReject, got %v", err)
	}
	if sess.tx == nil || sess.tx.rollbackCalls != 1 {
		t.Fatalf("expected tx.Rollback called once on definite Commit error, got %v", sess.tx)
	}
}
