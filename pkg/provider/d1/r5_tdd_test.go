package d1

import (
	"context"
	"strings"
	"testing"
	"time"

	"stratum/pkg/provider"
)

func TestR5_D1_RecordStepAppliedTxMultiStepAndInProgress(t *testing.T) {
	m := newMockD1Server(t, "acc1", "db1", "tok1")
	sess := openTestD1Session(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}

	// Step 1 of 2 inside atomic batch tx
	tx1, err := sess.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic 1: %v", err)
	}
	if err := tx1.Exec(ctx, `CREATE TABLE r5_t1 (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("tx1.Exec: %v", err)
	}
	rev1 := provider.Revision{
		Version:         "20270101000501",
		Description:     "multi-step tx",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 100,
		Hash:            "h_all",
		OperatorVersion: "stratum",
	}
	if err := sess.RecordStepAppliedTx(ctx, tx1, rev1, "s1"); err != nil {
		t.Fatalf("RecordStepAppliedTx step 1: %v", err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("tx1.Commit: %v", err)
	}

	revs, err := sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions 1: %v", err)
	}
	if len(revs) != 1 || revs[0].Error != "stratum:in_progress" || revs[0].Applied != 1 {
		t.Fatalf("expected stratum:in_progress after step 1, got %+v", revs)
	}
	if len(revs[0].PartialHashes) != 1 || revs[0].PartialHashes[0] != "s1" {
		t.Fatalf("expected partial_hashes=[s1], got %+v", revs[0].PartialHashes)
	}

	// Step 2 of 2 inside atomic batch tx (must UPSERT, not fail UNIQUE)
	tx2, err := sess.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic 2: %v", err)
	}
	if err := tx2.Exec(ctx, `CREATE TABLE r5_t2 (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("tx2.Exec: %v", err)
	}
	rev2 := rev1
	rev2.Applied = 2
	rev2.ExecutionTimeNS = 250
	if err := sess.RecordStepAppliedTx(ctx, tx2, rev2, "s2"); err != nil {
		t.Fatalf("RecordStepAppliedTx step 2: %v", err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("tx2.Commit: %v", err)
	}

	revs, err = sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions 2: %v", err)
	}
	if len(revs) != 1 || revs[0].Error != "" || revs[0].Applied != 2 || len(revs[0].PartialHashes) != 0 || revs[0].ExecutionTimeNS != 350 {
		t.Fatalf("unexpected rev after step 2: %+v", revs)
	}
}

func TestR5_D1_RejectsNULByteInInlineLiteral(t *testing.T) {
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
	defer func() { _ = tx.Rollback(ctx) }()

	err = sess.RecordApplied(ctx, tx, provider.Revision{
		Version:     "20270101000502",
		Description: "bad\x00desc",
		Applied:     1,
		Total:       1,
		ExecutedAt:  time.Now().UTC(),
		Hash:        "h",
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "nul") {
		t.Fatalf("expected NUL byte rejection error, got %v", err)
	}
}

func TestR5_D1_RecordStepAppliedHandlesNonArrayPartialHashes(t *testing.T) {
	m := newMockD1Server(t, "acc1", "db1", "tok1")
	sess := openTestD1Session(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	if err := sess.ExecNonTx(ctx, `
		INSERT INTO atlas_schema_revisions (version, description, type, applied, total, executed_at, execution_time, error, hash, partial_hashes, operator_version)
		VALUES ('20270101000503', 'corrupt', 2, 0, 2, '2027-01-01T00:00:00Z', 0, 'stratum:in_progress', 'h', '{}', 'stratum')`); err != nil {
		t.Fatalf("seed row: %v", err)
	}
	if err := sess.RecordStepApplied(ctx, "20270101000503", 1, "s1", 50); err != nil {
		t.Fatalf("RecordStepApplied should recover from non-array JSON '{}', got %v", err)
	}
	revs, err := sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 || len(revs[0].PartialHashes) != 1 || revs[0].PartialHashes[0] != "s1" {
		t.Fatalf("unexpected partial_hashes: %+v", revs)
	}
}

func TestR5_D1_IdentityCached(t *testing.T) {
	m := newMockD1Server(t, "acc1", "db1", "tok1")
	sess := openTestD1Session(t, m)
	ctx := context.Background()

	id1, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity 1: %v", err)
	}
	hitsAfterFirst := m.hitCount.Load()
	id2, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity 2: %v", err)
	}
	if m.hitCount.Load() != hitsAfterFirst {
		t.Fatalf("expected second Identity() to be cached (0 extra HTTP hits), got %d extra", m.hitCount.Load()-hitsAfterFirst)
	}
	if id1.EngineVersion != id2.EngineVersion {
		t.Fatalf("identity mismatch: %q vs %q", id1.EngineVersion, id2.EngineVersion)
	}
}
