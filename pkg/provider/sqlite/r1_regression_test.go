package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"stratum/pkg/provider"
)

// TestG13_R1_RecordInProgressUpdatesMetadataOnConflict verifies that SQLite RecordInProgress
// updates metadata columns on conflict while preserving applied and partial_hashes.
func TestG13_R1_RecordInProgressUpdatesMetadataOnConflict(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "r1.db")
	p := New()
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureStore: %v", err)
	}

	ver := "20261229999902"
	t1 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)

	if err := rs.RecordInProgress(ctx, provider.Revision{
		Version:         ver,
		Description:     "initial_desc",
		Type:            2,
		Applied:         1,
		Total:           3,
		ExecutedAt:      t1,
		ExecutionTimeNS: 100,
		ErrorStmt:       "SELECT 1;",
		Hash:            "hash_v1",
		PartialHashes:   []string{"ph1"},
		OperatorVersion: "stratum-0.1",
	}); err != nil {
		t.Fatalf("RecordInProgress(1): %v", err)
	}

	if err := rs.RecordInProgress(ctx, provider.Revision{
		Version:         ver,
		Description:     "updated_desc",
		Type:            2,
		Applied:         0,
		Total:           3,
		ExecutedAt:      t2,
		ExecutionTimeNS: 250,
		ErrorStmt:       "SELECT 2;",
		Hash:            "hash_v2",
		PartialHashes:   nil,
		OperatorVersion: "stratum-0.2",
	}); err != nil {
		t.Fatalf("RecordInProgress(2): %v", err)
	}

	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 {
		t.Fatalf("expected 1 revision, got %d", len(revs))
	}
	r := revs[0]
	if r.Description != "updated_desc" || r.Hash != "hash_v2" || r.OperatorVersion != "stratum-0.2" {
		t.Fatalf("RecordInProgress did not update metadata on conflict: %+v", r)
	}
	if r.Applied != 1 || len(r.PartialHashes) != 1 || r.PartialHashes[0] != "ph1" || r.ExecutionTimeNS != 100 {
		t.Fatalf("RecordInProgress must preserve applied/partial_hashes/execution_time on conflict: %+v", r)
	}
}

// TestG13_R2_ExecutionTimeAccumulatesAcrossSteps verifies that execution_time accumulates
// across multiple RecordInProgress + RecordStepApplied steps and is never reset to 0 (Round 2 finding).
func TestG13_R2_ExecutionTimeAccumulatesAcrossSteps(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "r2_exec_time.db")
	p := New()
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}

	ver := "20261229999903"
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for step := 1; step <= 3; step++ {
		if err := rs.RecordInProgress(ctx, provider.Revision{
			Version:         ver,
			Description:     "multi_step",
			Type:            provider.RevisionTypeExecute,
			Total:           3,
			ExecutedAt:      now,
			ExecutionTimeNS: 0,
			ErrorStmt:       "SELECT 1;",
			Hash:            "h",
			OperatorVersion: "stratum-test",
		}); err != nil {
			t.Fatalf("RecordInProgress step %d: %v", step, err)
		}
		if err := rs.RecordStepApplied(ctx, ver, step, "step_hash", 100_000_000); err != nil {
			t.Fatalf("RecordStepApplied step %d: %v", step, err)
		}
	}

	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 {
		t.Fatalf("expected 1 revision, got %d", len(revs))
	}
	if revs[0].ExecutionTimeNS != 300_000_000 {
		t.Fatalf("expected accumulated ExecutionTimeNS=300000000, got %d", revs[0].ExecutionTimeNS)
	}
}
