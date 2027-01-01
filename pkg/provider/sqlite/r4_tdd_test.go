package sqlite

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"stratum/pkg/provider"
)

func TestR4_SQLite_RecordStepApplied1StmtAndInProgress(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "r4_step.db")
	sess, err := New().Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	if err := rs.RecordInProgress(ctx, provider.Revision{
		Version:         "20270101000100",
		Description:     "r4 step test",
		Type:            provider.RevisionTypeExecute,
		Applied:         0,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 50,
		Hash:            "h_all",
		OperatorVersion: "stratum",
	}); err != nil {
		t.Fatalf("RecordInProgress: %v", err)
	}

	if err := rs.RecordStepApplied(ctx, "20270101000100", 1, "h1", 100); err != nil {
		t.Fatalf("RecordStepApplied step 1: %v", err)
	}
	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 || revs[0].Error != "stratum:in_progress" || revs[0].ExecutionTimeNS != 150 {
		t.Fatalf("unexpected rev after step 1: %+v", revs)
	}
	if len(revs[0].PartialHashes) != 1 || revs[0].PartialHashes[0] != "h1" {
		t.Fatalf("unexpected partial_hashes: %+v", revs[0].PartialHashes)
	}

	if err := rs.RecordStepApplied(ctx, "20270101000100", 2, "h2", 200); err != nil {
		t.Fatalf("RecordStepApplied step 2: %v", err)
	}
	revs, err = rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if revs[0].Error != "" || len(revs[0].PartialHashes) != 0 || revs[0].ExecutionTimeNS != 350 {
		t.Fatalf("unexpected rev after step 2: %+v", revs[0])
	}

	if err := rs.RecordStepApplied(ctx, "missing", 1, "h", 10); err == nil {
		t.Fatal("expected error for missing version")
	}
}

func TestR4_SQLite_RecordStepAppliedTx1StmtUpsert(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "r4_steptx.db")
	sess, err := New().Open(ctx, dbPath, provider.OpenOptions{})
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
	rev1 := provider.Revision{
		Version:         "20270101000101",
		Description:     "tx step",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 100,
		Hash:            "h_all",
		OperatorVersion: "stratum",
	}
	if err := rs.RecordStepAppliedTx(ctx, tx, rev1, "s1"); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("RecordStepAppliedTx step 1: %v", err)
	}
	rev2 := rev1
	rev2.Applied = 2
	rev2.ExecutionTimeNS = 250
	if err := rs.RecordStepAppliedTx(ctx, tx, rev2, "s2"); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("RecordStepAppliedTx step 2: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 || revs[0].Applied != 2 || revs[0].Error != "" || len(revs[0].PartialHashes) != 0 || revs[0].ExecutionTimeNS != 350 {
		t.Fatalf("unexpected rev after RecordStepAppliedTx: %+v", revs)
	}
}

func TestR4_SQLite_ConcurrentMigConnSerialized(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "r4_conc.db")
	sess, err := New().Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			v := time.Now().UTC().Format("20060102150405") + string(rune('a'+id))
			if err := rs.RecordInProgress(ctx, provider.Revision{
				Version:         v,
				Description:     "conc",
				Type:            provider.RevisionTypeExecute,
				Applied:         0,
				Total:           1,
				ExecutedAt:      time.Now().UTC(),
				Hash:            "h",
				OperatorVersion: "stratum",
			}); err != nil {
				errs <- err
				return
			}
			if err := rs.RecordStepApplied(ctx, v, 1, "s1", 10); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent migConn op failed: %v", err)
	}
}
