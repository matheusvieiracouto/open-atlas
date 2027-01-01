package libsql

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

func openTestLibSQLSession(t *testing.T, m *mockHranaServer) *session {
	t.Helper()
	tr := NewHTTPClient(m.httpSrv.URL, m.expectedJWT, nil, nil)
	return &session{
		transport: tr,
	}
}

func TestR4_LibSQL_ExecuteBatch5xxReturnsAmbiguousStep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("upstream timeout"))
	}))
	defer srv.Close()

	cli := NewHTTPClient(srv.URL, "jwt", nil, nil)
	_, err := cli.ExecuteBatch(context.Background(), []Stmt{
		{SQL: "INSERT INTO t VALUES (1)"},
	})
	if err == nil {
		t.Fatal("expected error on 503")
	}
	if !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("expected ErrAmbiguousStep on 503 write batch, got %v", err)
	}
}

func TestR4_LibSQL_RecordAppliedStrictNoOverwrite(t *testing.T) {
	m := newMockHranaServer(t, "jwt1")
	sess := openTestLibSQLSession(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	rev := provider.Revision{
		Version:         "20270101000010",
		Description:     "v1",
		Applied:         1,
		Total:           1,
		ExecutedAt:      time.Now().UTC(),
		Hash:            "h1",
		OperatorVersion: "stratum",
	}
	if err := sess.RecordApplied(ctx, nil, rev); err != nil {
		t.Fatalf("first RecordApplied: %v", err)
	}
	if err := sess.RecordApplied(ctx, nil, rev); err == nil {
		t.Fatal("expected duplicate RecordApplied to fail")
	}
}

func TestR4_LibSQL_RecordStepAppliedAtomicAndInProgress(t *testing.T) {
	m := newMockHranaServer(t, "jwt1")
	sess := openTestLibSQLSession(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	if err := sess.RecordInProgress(ctx, provider.Revision{
		Version:         "20270101000011",
		Description:     "multi",
		Applied:         0,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 40,
		Error:           "stratum:in_progress",
		Hash:            "h_all",
		OperatorVersion: "stratum",
	}); err != nil {
		t.Fatalf("RecordInProgress: %v", err)
	}

	if err := sess.RecordStepApplied(ctx, "20270101000011", 1, "s1", 100); err != nil {
		t.Fatalf("RecordStepApplied step 1: %v", err)
	}
	revs, err := sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 || revs[0].Error != "stratum:in_progress" || revs[0].ExecutionTimeNS != 140 {
		t.Fatalf("unexpected rev after step 1: %+v", revs)
	}
	if len(revs[0].PartialHashes) != 1 || revs[0].PartialHashes[0] != "s1" {
		t.Fatalf("unexpected partial_hashes: %+v", revs[0].PartialHashes)
	}

	if err := sess.RecordStepApplied(ctx, "20270101000011", 2, "s2", 200); err != nil {
		t.Fatalf("RecordStepApplied step 2: %v", err)
	}
	revs, err = sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if revs[0].Error != "" || len(revs[0].PartialHashes) != 0 || revs[0].ExecutionTimeNS != 340 {
		t.Fatalf("unexpected rev after step 2: %+v", revs[0])
	}

	if err := sess.RecordStepApplied(ctx, "does_not_exist", 1, "s", 10); err == nil {
		t.Fatal("expected error when RecordStepApplied updates 0 rows")
	}
}

func TestR4_LibSQL_DecodeRevisionsPropagatesBadExecutedAt(t *testing.T) {
	m := newMockHranaServer(t, "jwt1")
	sess := openTestLibSQLSession(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	_, err := m.db.Exec(`INSERT INTO atlas_schema_revisions
		(version, description, type, applied, total, executed_at, execution_time, hash, operator_version)
		VALUES ('20270101000012', 'bad', 2, 1, 1, 'bad-date', 0, 'h', 'stratum')`)
	if err != nil {
		t.Fatalf("direct insert: %v", err)
	}
	if _, err := sess.ListRevisions(ctx); err == nil {
		t.Fatal("expected ListRevisions to fail on corrupt executed_at")
	}
}

func TestR4_LibSQL_VerifySameTxDetectsNoActiveTx(t *testing.T) {
	m := newMockHranaServer(t, "jwt1")
	sess := openTestLibSQLSession(t, m)
	ctx := context.Background()

	tx, err := sess.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	if err := tx.VerifySameTx(ctx); err != nil {
		t.Fatalf("VerifySameTx inside active tx: %v", err)
	}
	// Simulate an out-of-band ROLLBACK on the underlying stream.
	ltx := tx.(*libsqlTxHandle)
	if _, err := ltx.stream.Execute(ctx, "ROLLBACK"); err != nil {
		t.Fatalf("simulate rollback: %v", err)
	}
	if err := tx.VerifySameTx(ctx); err == nil {
		t.Fatal("expected VerifySameTx to fail after transaction was rolled back")
	}
	_ = tx.Rollback(ctx)
}

func TestR4_LibSQL_OpRestoreSettingRefusesForeignKeysInTx(t *testing.T) {
	m := newMockHranaServer(t, "jwt1")
	sess := openTestLibSQLSession(t, m)
	ctx := context.Background()

	tx, err := sess.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	state := &provider.RuntimeState{
		CapturedSettings: map[string]string{"foreign_keys": "1"},
	}
	err = sess.ExecuteTypedOp(ctx, tx, plan.TypedOperation{
		Kind:   plan.OpRestoreSetting,
		Target: "foreign_keys",
	}, state)
	if err == nil {
		t.Fatal("expected OpRestoreSetting(foreign_keys) inside active tx to return an error")
	}
}
