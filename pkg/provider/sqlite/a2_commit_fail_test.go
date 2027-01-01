package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"stratum/pkg/executor"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

// TestA2_CommitFailureRollsBackAndLeavesCleanSession verifies Parte A2:
// Case 1: journal_mode=delete + active external reader -> COMMIT returns database is locked;
//
//	after reader exits, another writer succeeds (no lingering open transaction).
//
// Case 2: deferred FK violated at COMMIT -> subsequent CREATE TABLE on same session persists after Close().
// Case 3: unknown COMMIT outcome (io.ErrUnexpectedEOF) -> returns ErrAmbiguousStep.
func TestA2_CommitFailureRollsBackAndLeavesCleanSession(t *testing.T) {
	ctx := context.Background()

	t.Run("case1_journal_delete_locked_commit_does_not_leak_tx", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "a2_lock.db")

		// Prepare DB in journal_mode=delete with an initial table.
		raw, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("sql.Open: %v", err)
		}
		defer raw.Close()
		if _, err := raw.Exec(`PRAGMA journal_mode = DELETE; CREATE TABLE seed (id INTEGER PRIMARY KEY); INSERT INTO seed VALUES (1);`); err != nil {
			t.Fatalf("setup: %v", err)
		}

		// Hold a SHARED read lock on a separate connection so COMMIT in journal_mode=delete fails with SQLITE_BUSY.
		readerConn, err := raw.Conn(ctx)
		if err != nil {
			t.Fatalf("readerConn: %v", err)
		}
		if _, err := readerConn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
			t.Fatalf("reader BEGIN: %v", err)
		}
		var cnt int
		if err := readerConn.QueryRowContext(ctx, "SELECT COUNT(*) FROM seed").Scan(&cnt); err != nil {
			t.Fatalf("reader SELECT: %v", err)
		}

		// Open Stratum session with short lock timeout so COMMIT fails quickly.
		p := sqlite.New()
		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{LockTimeout: 50 * time.Millisecond})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer sess.Close(ctx)

		// Ensure revisions table exists BEFORE reader? Wait: reader holds SHARED lock,
		// so BEGIN IMMEDIATE succeeds (takes RESERVED), DDL runs, and COMMIT tries to upgrade to EXCLUSIVE -> FAILS!
		// First let's pre-create atlas_schema_revisions before holding reader? No, ApplyAtomicWithCheckpoint calls EnsureTable outside tx!
		// Release reader briefly to let EnsureTable succeed, then re-acquire reader before BeginAtomic!
		_, _ = readerConn.ExecContext(ctx, "ROLLBACK")
		if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
			t.Fatalf("EnsureTable: %v", err)
		}
		if _, err := readerConn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
			t.Fatalf("reader BEGIN 2: %v", err)
		}
		if err := readerConn.QueryRowContext(ctx, "SELECT COUNT(*) FROM seed").Scan(&cnt); err != nil {
			t.Fatalf("reader SELECT 2: %v", err)
		}

		// ApplyAtomicWithCheckpoint: BEGIN IMMEDIATE succeeds (RESERVED), INSERT succeeds, COMMIT fails with database is locked.
		err = executor.ApplyAtomicWithCheckpoint(ctx, sess, "001", "insert", "h1", []string{
			`INSERT INTO seed VALUES (2);`,
		})
		if err == nil {
			t.Fatalf("expected COMMIT failure while reader holds shared lock in journal_mode=delete")
		}

		// Reader exits.
		if _, err := readerConn.ExecContext(ctx, "ROLLBACK"); err != nil {
			t.Fatalf("reader ROLLBACK: %v", err)
		}
		_ = readerConn.Close()

		// Now another independent writer MUST be able to write immediately (sess must NOT hold an open tx!).
		writerDB, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(200)")
		if err != nil {
			t.Fatalf("writer open: %v", err)
		}
		defer writerDB.Close()
		if _, err := writerDB.Exec(`INSERT INTO seed VALUES (99);`); err != nil {
			t.Fatalf("A2 FAIL: external writer blocked after failed COMMIT (session leaked open transaction!): %v", err)
		}
	})

	t.Run("case2_deferred_fk_commit_fail_next_stmt_persists", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "a2_fk.db")
		p := sqlite.New()
		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if err := sess.Executor().ExecNonTx(ctx, `PRAGMA foreign_keys = ON;`); err != nil {
			t.Fatalf("fk on: %v", err)
		}
		if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE parent (id INTEGER PRIMARY KEY);`); err != nil {
			t.Fatalf("create parent: %v", err)
		}
		if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE child (id INTEGER PRIMARY KEY, pid INTEGER REFERENCES parent(id) DEFERRABLE INITIALLY DEFERRED);`); err != nil {
			t.Fatalf("create child: %v", err)
		}

		// Insert invalid FK inside atomic tx -> fails only at COMMIT!
		err = executor.ApplyAtomicWithCheckpoint(ctx, sess, "001", "bad_fk", "h1", []string{
			`INSERT INTO child VALUES (1, 999);`,
		})
		if err == nil {
			t.Fatalf("expected deferred FK failure at COMMIT")
		}

		// Next command on the SAME session must run outside any leaked transaction and persist after Close!
		if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE depois (id INTEGER PRIMARY KEY);`); err != nil {
			t.Fatalf("CREATE TABLE depois failed: %v", err)
		}
		if err := sess.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}

		// Reopen and verify table `depois` actually persisted!
		raw, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		defer raw.Close()
		var name string
		if err := raw.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='depois'`).Scan(&name); err != nil {
			t.Fatalf("A2 FAIL: table 'depois' vanished after Close() because previous failed COMMIT left transaction open! err=%v", err)
		}
	})

	t.Run("case3_unknown_commit_outcome_returns_ambiguous", func(t *testing.T) {
		p := sqlite.New()
		baseSess, err := p.Open(ctx, ":memory:", provider.OpenOptions{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer baseSess.Close(ctx)

		wrap := &commitFailSession{Session: baseSess, commitErr: io.ErrUnexpectedEOF}
		err = executor.ApplyAtomicWithCheckpoint(ctx, wrap, "001", "c", "h1", []string{"CREATE TABLE t (id INT);"})
		if !errors.Is(err, provider.ErrAmbiguousStep) {
			t.Fatalf("A2 FAIL: expected ErrAmbiguousStep on unknown COMMIT outcome (io.ErrUnexpectedEOF), got %v", err)
		}
		if !wrap.discarded {
			t.Fatalf("A2 FAIL: expected DiscardMigrationConn called after unknown COMMIT outcome")
		}
	})
}

type commitFailSession struct {
	provider.Session
	commitErr error
	discarded bool
}

func (s *commitFailSession) Executor() provider.Executor {
	return &commitFailExec{Executor: s.Session.Executor(), parent: s}
}

type commitFailExec struct {
	provider.Executor
	parent *commitFailSession
}

func (e *commitFailExec) BeginAtomic(ctx context.Context) (provider.TxHandle, error) {
	tx, err := e.Executor.BeginAtomic(ctx)
	if err != nil {
		return nil, err
	}
	return &commitFailTx{TxHandle: tx, commitErr: e.parent.commitErr}, nil
}

func (e *commitFailExec) DiscardMigrationConn() error {
	e.parent.discarded = true
	return e.Executor.DiscardMigrationConn()
}

type commitFailTx struct {
	provider.TxHandle
	commitErr error
}

func (t *commitFailTx) Commit(_ context.Context) error { return t.commitErr }
