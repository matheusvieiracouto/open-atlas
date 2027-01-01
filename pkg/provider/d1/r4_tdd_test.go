package d1

import (
	"context"
	"testing"
	"time"

	"stratum/pkg/provider"
)

func openTestD1Session(t *testing.T, m *mockD1Server) *session {
	t.Helper()
	cli, err := NewClient(Config{
		APIBase:    m.srv.URL,
		AccountID:  m.accountID,
		DatabaseID: m.databaseID,
		Token:      m.expectedToken,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return &session{
		client: cli,
	}
}

func TestR4_D1_AtomicDDLPlusRecordAppliedInBatch(t *testing.T) {
	m := newMockD1Server(t, "acc1", "db1", "tok1")
	sess := openTestD1Session(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	tx, err := sess.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	if err := tx.Exec(ctx, `CREATE TABLE r4_items (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`); err != nil {
		t.Fatalf("tx.Exec DDL: %v", err)
	}
	rev := provider.Revision{
		Version:         "20270101000001",
		Description:     "create r4_items with 'quote'",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           1,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 12345,
		Hash:            "h1_hash",
		OperatorVersion: "stratum-test",
	}
	if err := sess.RecordApplied(ctx, tx, rev); err != nil {
		t.Fatalf("RecordApplied inside D1 batch tx failed: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("tx.Commit: %v", err)
	}
	revs, err := sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 || revs[0].Version != rev.Version || revs[0].Description != rev.Description {
		t.Fatalf("unexpected revisions: %+v", revs)
	}
}

func TestR4_D1_RecordAppliedStrictNoOverwrite(t *testing.T) {
	m := newMockD1Server(t, "acc1", "db1", "tok1")
	sess := openTestD1Session(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	rev := provider.Revision{
		Version:         "20270101000002",
		Description:     "v1",
		Applied:         1,
		Total:           1,
		ExecutedAt:      time.Now().UTC(),
		Hash:            "hash1",
		OperatorVersion: "stratum",
	}
	if err := sess.RecordApplied(ctx, nil, rev); err != nil {
		t.Fatalf("first RecordApplied: %v", err)
	}
	if err := sess.RecordApplied(ctx, nil, rev); err == nil {
		t.Fatal("expected duplicate RecordApplied to fail with UNIQUE constraint error")
	}
}

func TestR4_D1_RecordStepAppliedAtomic1RTTAndInProgress(t *testing.T) {
	m := newMockD1Server(t, "acc1", "db1", "tok1")
	sess := openTestD1Session(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	if err := sess.RecordInProgress(ctx, provider.Revision{
		Version:         "20270101000003",
		Description:     "multi-step",
		Applied:         0,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 50,
		Error:           "stratum:in_progress",
		Hash:            "h_all",
		OperatorVersion: "stratum",
	}); err != nil {
		t.Fatalf("RecordInProgress: %v", err)
	}

	before := m.hitCount.Load()
	if err := sess.RecordStepApplied(ctx, "20270101000003", 1, "step1_hash", 100); err != nil {
		t.Fatalf("RecordStepApplied step 1: %v", err)
	}
	if hits := m.hitCount.Load() - before; hits != 1 {
		t.Fatalf("expected 1 HTTP RTT for RecordStepApplied, got %d", hits)
	}

	revs, err := sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 {
		t.Fatalf("expected 1 revision, got %d", len(revs))
	}
	if revs[0].Error != "stratum:in_progress" {
		t.Fatalf("expected error='stratum:in_progress' while applied < total, got %q", revs[0].Error)
	}
	if revs[0].ExecutionTimeNS != 150 {
		t.Fatalf("expected accumulated execution_time=150, got %d", revs[0].ExecutionTimeNS)
	}
	if len(revs[0].PartialHashes) != 1 || revs[0].PartialHashes[0] != "step1_hash" {
		t.Fatalf("unexpected partial_hashes: %+v", revs[0].PartialHashes)
	}

	before = m.hitCount.Load()
	if err := sess.RecordStepApplied(ctx, "20270101000003", 2, "step2_hash", 200); err != nil {
		t.Fatalf("RecordStepApplied step 2: %v", err)
	}
	if hits := m.hitCount.Load() - before; hits != 1 {
		t.Fatalf("expected 1 HTTP RTT for final RecordStepApplied, got %d", hits)
	}

	revs, err = sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if revs[0].Error != "" {
		t.Fatalf("expected cleared error on completion, got %q", revs[0].Error)
	}
	if len(revs[0].PartialHashes) != 0 {
		t.Fatalf("expected cleared partial_hashes on completion, got %+v", revs[0].PartialHashes)
	}
	if revs[0].ExecutionTimeNS != 350 {
		t.Fatalf("expected accumulated execution_time=350, got %d", revs[0].ExecutionTimeNS)
	}

	// Non-existent version must fail.
	if err := sess.RecordStepApplied(ctx, "missing_version", 1, "h", 10); err == nil {
		t.Fatal("expected error when RecordStepApplied updates 0 rows")
	}
}

func TestR4_D1_ListRevisionsPropagatesBadExecutedAt(t *testing.T) {
	m := newMockD1Server(t, "acc1", "db1", "tok1")
	sess := openTestD1Session(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	_, err := m.db.Exec(`INSERT INTO atlas_schema_revisions
		(version, description, type, applied, total, executed_at, execution_time, hash, operator_version)
		VALUES ('20270101000004', 'bad', 2, 1, 1, 'not-a-timestamp', 0, 'h', 'stratum')`)
	if err != nil {
		t.Fatalf("direct insert: %v", err)
	}
	if _, err := sess.ListRevisions(ctx); err == nil {
		t.Fatal("expected ListRevisions to return error on corrupt executed_at")
	}
}
