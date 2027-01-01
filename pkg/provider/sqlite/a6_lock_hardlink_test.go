package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"stratum/pkg/executor"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

func TestA6_LockNextToDBAndRefuseHardlinkAndStrictInsertSQLite(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "a6.db")
	prov := sqlite.New()

	sess, err := prov.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	// 1. Lockfile MUST live next to the realpath DB (<db>.stratum.lock), NOT in TMPDIR.
	unlock, err := sess.Locker().Acquire(ctx, "mig", 2*time.Second)
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}
	realDB, err := filepath.EvalSymlinks(dbPath)
	if err != nil {
		realDB = dbPath
	}
	wantLock := realDB + ".stratum.lock"
	if _, err := os.Stat(wantLock); err != nil {
		_ = unlock(ctx)
		t.Fatalf("expected lockfile next to DB at %q, stat failed: %v", wantLock, err)
	}
	_ = unlock(ctx)

	// 2. Strict INSERT in RecordApplied: inserting the same version twice MUST fail!
	if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	tx1, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin 1: %v", err)
	}
	rev := provider.Revision{
		Version:         "20260101000001",
		Description:     "first",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           1,
		ExecutedAt:      time.Now().UTC(),
		Hash:            "h1",
		OperatorVersion: "stratum",
	}
	if err := sess.RevisionStore().RecordApplied(ctx, tx1, rev); err != nil {
		_ = tx1.Rollback(ctx)
		t.Fatalf("first RecordApplied: %v", err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("commit 1: %v", err)
	}

	tx2, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin 2: %v", err)
	}
	if err := sess.RevisionStore().RecordApplied(ctx, tx2, rev); err == nil {
		_ = tx2.Rollback(ctx)
		t.Fatalf("expected duplicate RecordApplied to FAIL (strict INSERT), got nil")
	}
	_ = tx2.Rollback(ctx)

	// 3. Hardlink refusal: if DB file has nlink > 1, write operations MUST be refused.
	hardlinkPath := filepath.Join(tmp, "a6_hardlink.db")
	if err := os.Link(dbPath, hardlinkPath); err != nil {
		t.Skipf("SKIP-WIN-SYMLINK-PRIV: hardlinks not supported in this filesystem: %v", err)
	}
	defer os.Remove(hardlinkPath)

	if _, err := sess.Locker().Acquire(ctx, "mig", time.Second); err == nil {
		t.Fatalf("expected Acquire on hardlinked SQLite DB (nlink>1) to be refused, got nil")
	}
	if tx, err := sess.Executor().BeginAtomic(ctx); err == nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("expected BeginAtomic on hardlinked SQLite DB (nlink>1) to be refused, got nil")
	}
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE should_fail (id INT)`); err == nil {
		t.Fatalf("expected ExecNonTx on hardlinked SQLite DB (nlink>1) to be refused, got nil")
	}

	// Remove hardlink -> writes work again, and concurrent ApplyAtomicWithCheckpoint
	// racing on the same version executes the statement AT MOST ONCE.
	_ = os.Remove(hardlinkPath)
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE race_cnt (v INT)`); err != nil {
		t.Fatalf("create race_cnt: %v", err)
	}

	sessA, err := prov.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{BusyTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("open A: %v", err)
	}
	defer sessA.Close(ctx)
	sessB, err := prov.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{BusyTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("open B: %v", err)
	}
	defer sessB.Close(ctx)

	errCh := make(chan error, 2)
	for _, s := range []provider.Session{sessA, sessB} {
		go func(s provider.Session) {
			errCh <- executor.ApplyAtomicWithCheckpoint(ctx, s, "20260101000099", "race", "h1:race", []string{
				`INSERT INTO race_cnt VALUES (1)`,
			})
		}(s)
	}
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent ApplyAtomicWithCheckpoint returned unexpected error: %v", err)
		}
	}
	txCheck, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin check: %v", err)
	}
	var cnt int
	if err := txCheck.QueryRow(ctx, `SELECT COUNT(*) FROM race_cnt`).Scan(&cnt); err != nil {
		_ = txCheck.Rollback(ctx)
		t.Fatalf("count: %v", err)
	}
	_ = txCheck.Rollback(ctx)
	if cnt != 1 {
		t.Fatalf("expected race_cnt to have exactly 1 row after concurrent ApplyAtomicWithCheckpoint, got %d", cnt)
	}
}
