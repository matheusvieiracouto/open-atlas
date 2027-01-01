package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"stratum/pkg/provider"
)

func TestR5_SQLite_RecordStepAppliedTxEmptyHashAndNonArrayJSON(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "r5.db")
	p := New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}

	// Step 1 with empty stmtHash must NOT store `[""]` in partial_hashes
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	rev := provider.Revision{
		Version:         "20270101000701",
		Description:     "empty hash",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 10,
		Hash:            "h_all",
		OperatorVersion: "stratum",
	}
	if err := rs.RecordStepAppliedTx(ctx, tx, rev, ""); err != nil {
		t.Fatalf("RecordStepAppliedTx: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 || len(revs[0].PartialHashes) != 0 {
		t.Fatalf("expected empty PartialHashes when stmtHash is empty, got %+v", revs)
	}

	// Corrupt partial_hashes with non-array JSON '{}' and verify RecordStepApplied recovers
	if err := sess.Executor().ExecNonTx(ctx, `UPDATE atlas_schema_revisions SET partial_hashes = '{}' WHERE version = '20270101000701'`); err != nil {
		t.Fatalf("corrupt partial_hashes: %v", err)
	}
	if err := rs.RecordStepApplied(ctx, "20270101000701", 1, "h1", 20); err != nil {
		t.Fatalf("RecordStepApplied should recover from '{}', got %v", err)
	}
	revs, err = rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions 2: %v", err)
	}
	if len(revs) != 1 || len(revs[0].PartialHashes) != 1 || revs[0].PartialHashes[0] != "h1" {
		t.Fatalf("expected partial_hashes=[h1], got %+v", revs)
	}
}

func TestR5_SQLite_ActiveTxGuardsSessionRevisionCalls(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "r5_tx.db")
	p := New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}

	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	// While tx is active on migConn, non-tx session revision calls must fail cleanly instead of corrupting tx state.
	if err := rs.RecordStepApplied(ctx, "20270101000702", 1, "h1", 10); err == nil {
		t.Fatal("expected error calling RecordStepApplied while a transaction is active on migConn")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
}
