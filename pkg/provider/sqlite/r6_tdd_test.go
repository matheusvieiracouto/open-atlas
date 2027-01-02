package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"stratum/pkg/provider"
)

func TestR6_SQLite_ParseSingleQuotedTableName(t *testing.T) {
	tbl, err := parseSQLiteCreateTable("CREATE TABLE 'docs_fts_config'(k PRIMARY KEY, v) WITHOUT ROWID", "main", true, false)
	if err != nil {
		t.Fatalf("parseSQLiteCreateTable single-quoted table failed: %v", err)
	}
	if tbl.Name != "docs_fts_config" {
		t.Fatalf("expected docs_fts_config, got %q", tbl.Name)
	}
}

func TestR6_SQLite_ShortenedTxModeNoneResumeUpdatesTotal(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "r6.db")
	sess, err := New().Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}

	tx1, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginTx 1: %v", err)
	}
	if err := rs.RecordStepAppliedTx(ctx, tx1, provider.Revision{
		Version: "20270101000001", Applied: 1, Total: 3, Hash: "h3",
	}, "s1"); err != nil {
		_ = tx1.Rollback(ctx)
		t.Fatalf("step 1: %v", err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("commit 1: %v", err)
	}

	// Shortened migration now has total=2; step 2 of 2 must complete cleanly.
	tx2, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginTx 2: %v", err)
	}
	if err := rs.RecordStepAppliedTx(ctx, tx2, provider.Revision{
		Version: "20270101000001", Applied: 2, Total: 2, Hash: "h2",
	}, "s2"); err != nil {
		_ = tx2.Rollback(ctx)
		t.Fatalf("step 2: %v", err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("commit 2: %v", err)
	}

	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(revs) != 1 || revs[0].Applied != 2 || revs[0].Total != 2 || revs[0].Error != "" || revs[0].Hash != "h2" {
		t.Fatalf("unexpected revision after shortened resume: %+v", revs)
	}
}

func TestR7_SQLite_TriggerUpdateOfQuotedCanonical(t *testing.T) {
	t1, err := parseSQLiteCreateTrigger("main", "trg_a", "tbl_01", `CREATE TRIGGER trg_a AFTER UPDATE OF amount ON tbl_01 WHEN NEW.amount > 10 BEGIN SELECT 1; END`)
	if err != nil {
		t.Fatalf("parse unquoted trigger: %v", err)
	}
	t2, err := parseSQLiteCreateTrigger("main", "trg_a", "tbl_01", `CREATE TRIGGER "trg_a" AFTER UPDATE OF "amount" ON "tbl_01" WHEN NEW.amount > 10 BEGIN SELECT 1; END`)
	if err != nil {
		t.Fatalf("parse quoted trigger: %v", err)
	}
	if len(t1.Events) != 1 || len(t2.Events) != 1 || t1.Events[0] != t2.Events[0] {
		t.Fatalf("expected canonical UPDATE OF event match, got %v vs %v", t1.Events, t2.Events)
	}
}
