package executor_test

import (
	"context"
	"path/filepath"
	"testing"

	"stratum/pkg/executor"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

func TestA4_PartialWriteRolledBackAndMultiStmtRejectedSQLite(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a4.db")
	prov := sqlite.New()
	sess, err := prov.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `
		CREATE TABLE src (v INT);
		INSERT INTO src VALUES (1), (2), (1);
		CREATE TABLE dst (v INT UNIQUE);
	`); err != nil {
		t.Fatalf("setup: %v", err)
	}

	// Case 1 from audit: SQLite INSERT OR FAIL ... SELECT with an invalid row.
	// Previously, ExecNonTx wrote 2 rows, cleared in_progress on SQLITE_CONSTRAINT,
	// and a 2nd run wrote 2 more rows (or failed again with partial writes left behind).
	// Rule A4: any statement that accepts transactions runs in its own tx WITH its checkpoint.
	// So on failure, the tx rolls back and 0 rows remain in dst.
	err = executor.ApplyNonTxWithResumeHash(ctx, sess, "20260101000001", "insert_fail", "h1:a41", []string{
		`INSERT OR FAIL INTO dst(v) SELECT v FROM src`,
	}, nil)
	if err == nil {
		t.Fatalf("expected error from INSERT OR FAIL unique violation, got nil")
	}

	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin check: %v", err)
	}
	var cnt int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM dst`).Scan(&cnt); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("count dst: %v", err)
	}
	_ = tx.Rollback(ctx)
	if cnt != 0 {
		t.Fatalf("expected 0 rows in dst after failed INSERT OR FAIL (rolled back in per-stmt tx), got %d", cnt)
	}

	// Case 2: Multi-statement text in a single step MUST be rejected BEFORE executing anything.
	err = executor.ApplyNonTxWithResumeHash(ctx, sess, "20260101000002", "multi_stmt", "h1:a42", []string{
		`INSERT INTO dst(v) VALUES (10); INSERT INTO dst(v) VALUES (20)`,
	}, nil)
	if err == nil {
		t.Fatalf("expected multi-statement step to be rejected before execution, got nil")
	}
	tx, err = sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin check 2: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM dst`).Scan(&cnt); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("count dst 2: %v", err)
	}
	_ = tx.Rollback(ctx)
	if cnt != 0 {
		t.Fatalf("expected 0 rows in dst after rejected multi-statement, got %d", cnt)
	}

	// Case 3: Mixed transactional + non-transactional (VACUUM) migration succeeds cleanly.
	err = executor.ApplyNonTxWithResumeHash(ctx, sess, "20260101000003", "mixed_ok", "h1:a43", []string{
		`INSERT INTO dst(v) VALUES (100)`,
		`VACUUM`,
		`INSERT INTO dst(v) VALUES (200)`,
	}, nil)
	if err != nil {
		t.Fatalf("expected mixed tx + VACUUM migration to succeed, got: %v", err)
	}
	tx, err = sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin check 3: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM dst`).Scan(&cnt); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("count dst 3: %v", err)
	}
	_ = tx.Rollback(ctx)
	if cnt != 2 {
		t.Fatalf("expected 2 rows in dst after mixed migration, got %d", cnt)
	}
}
