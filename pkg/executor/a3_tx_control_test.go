package executor_test

import (
	"context"
	"path/filepath"
	"testing"

	"stratum/pkg/executor"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

func TestA3_AtomicRejectsTxControlSQLite(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a3.db")
	prov := sqlite.New()
	sess, err := prov.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
		t.Fatalf("ensure rev table: %v", err)
	}
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE t (v TEXT); CREATE TABLE log (v TEXT);`); err != nil {
		t.Fatalf("setup: %v", err)
	}

	// Case from audit: INSERT 1; COMMIT; INSERT 2 in ApplyAtomicWithCheckpoint
	err = executor.ApplyAtomicWithCheckpoint(ctx, sess, "20260101000001", "tx_break", "h1:aaa", []string{
		`INSERT INTO t VALUES ('1'); COMMIT; INSERT INTO t VALUES ('2')`,
	})
	if err == nil {
		t.Fatalf("expected error for embedded COMMIT in atomic mode, got nil")
	}

	// Verify 0 rows were written (rejected BEFORE executing anything)
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin check: %v", err)
	}
	var cnt int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM t`).Scan(&cnt); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("count: %v", err)
	}
	_ = tx.Rollback(ctx)
	if cnt != 0 {
		t.Fatalf("expected 0 rows in t after rejected atomic migration, got %d", cnt)
	}

	revs, err := sess.RevisionStore().ListRevisions(ctx)
	if err != nil {
		t.Fatalf("list revs: %v", err)
	}
	if len(revs) != 0 {
		t.Fatalf("expected 0 revisions recorded, got %d", len(revs))
	}

	// All forbidden transaction control statements must be rejected before execution
	forbidden := []string{
		`BEGIN`,
		`BEGIN IMMEDIATE`,
		`START TRANSACTION`,
		`COMMIT`,
		`COMMIT TRANSACTION`,
		`END`,
		`END TRANSACTION`,
		`ROLLBACK`,
		`ROLLBACK TO sp1`,
		`ABORT`,
		`SAVEPOINT sp1`,
		`RELEASE sp1`,
		`RELEASE SAVEPOINT sp1`,
		`PREPARE TRANSACTION 'tx1'`,
		`INSERT INTO t VALUES ('a'); /* comment */ COMMIT`,
		`CREATE TRIGGER tr_bad AFTER INSERT ON t BEGIN INSERT INTO log VALUES ('x'); END; COMMIT;`,
	}
	for i, bad := range forbidden {
		err := executor.ApplyAtomicWithCheckpoint(ctx, sess, "2026010100010"+string(rune('a'+i)), "bad", "h1:bad", []string{bad})
		if err == nil {
			t.Errorf("case %d (%q): expected rejection in atomic mode, got nil", i, bad)
		}
	}

	// Verify still 0 rows in t
	tx, err = sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin check 2: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM t`).Scan(&cnt); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("count 2: %v", err)
	}
	_ = tx.Rollback(ctx)
	if cnt != 0 {
		t.Fatalf("expected 0 rows after all rejected cases, got %d", cnt)
	}

	// Positive cases that MUST be allowed in atomic mode:
	// comments, string literals, quoted identifiers, CASE...END, and CREATE TRIGGER ... BEGIN ... END.
	allowed := []string{
		`-- COMMIT; ROLLBACK; BEGIN
		INSERT INTO t VALUES ('COMMIT; BEGIN; ROLLBACK; SAVEPOINT')`,
		`/* END; ABORT; PREPARE TRANSACTION */
		INSERT INTO t VALUES (CASE WHEN 1=1 THEN 'case_ok' ELSE 'no' END)`,
		`CREATE TABLE "commit" ("begin" TEXT, "rollback" TEXT)`,
		`CREATE TRIGGER tr_ok AFTER INSERT ON t BEGIN
			INSERT INTO log VALUES (CASE WHEN NEW.v = 'x' THEN 'y' ELSE 'z' END);
		END`,
	}
	if err := executor.ApplyAtomicWithCheckpoint(ctx, sess, "20260101000200", "allowed", "h1:ok", allowed); err != nil {
		t.Fatalf("expected allowed statements to succeed in atomic mode, got: %v", err)
	}
}

func TestA3_VerifySameTxCatchesBypassedCommitAndRestartSQLite(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a3_layer2.db")
	prov := sqlite.New()
	sess, err := prov.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	// Baseline: same tx verifies cleanly
	if err := tx.VerifySameTx(ctx); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("expected VerifySameTx to succeed on intact tx, got: %v", err)
	}
	// Simulate bypassed COMMIT followed by a NEW BEGIN IMMEDIATE
	if err := tx.Exec(ctx, "COMMIT"); err != nil {
		t.Fatalf("raw commit: %v", err)
	}
	if err := tx.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("raw begin: %v", err)
	}
	// Layer 2 MUST detect that this is NOT the same transaction we opened!
	if err := tx.VerifySameTx(ctx); err == nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("expected VerifySameTx to fail after COMMIT + BEGIN, got nil")
	}
	_ = tx.Rollback(ctx)
}
