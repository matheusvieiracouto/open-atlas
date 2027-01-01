package executor_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stratum/pkg/executor"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

func TestG12_A8_AmbiguousInProgressDMLAlwaysStops(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a8_dml.db")
	p := sqlite.New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE log_tbl (id INTEGER PRIMARY KEY AUTOINCREMENT, msg TEXT);`); err != nil {
		t.Fatal(err)
	}
	if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		"INSERT INTO log_tbl (msg) VALUES ('once');",
	}
	// Simulate crash AFTER executing INSERT and BEFORE RecordStepApplied!
	if err := sess.Executor().ExecNonTx(ctx, stmts[0]); err != nil {
		t.Fatal(err)
	}
	if err := sess.RevisionStore().RecordInProgress(ctx, provider.Revision{
		Version:         "20261229010101",
		Description:     "insert_once",
		Type:            provider.RevisionTypeExecute,
		Applied:         0,
		Total:           1,
		ExecutedAt:      time.Now().UTC(),
		ErrorStmt:       stmts[0],
		OperatorVersion: "stratum-g1.2",
	}); err != nil {
		t.Fatal(err)
	}

	// Resume MUST fail with ErrAmbiguousStep and MUST NOT insert a second row!
	err = executor.ApplyNonTxWithResume(ctx, sess, "20261229010101", "insert_once", stmts, func(context.Context, string) (bool, error) {
		return true, nil // even a careless prover cannot allow blind DML retry
	})
	if !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("expected ErrAmbiguousStep for in_progress DML, got %v", err)
	}

	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var cnt int
	if err := tx.QueryRow(ctx, "SELECT COUNT(*) FROM log_tbl").Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatalf("A8: DML ran twice! expected 1 row, got %d", cnt)
	}
}

func TestG12_A9_HashFormatAndRevisionTypeExecute(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a9_fmt.db")
	p := sqlite.New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	h := executor.HashStatement("", "CREATE TABLE t (id INT);")
	if !strings.HasPrefix(h, "h1:") {
		t.Fatalf("expected Atlas CE h1: prefix, got %q", h)
	}

	stmts := []string{
		"CREATE TABLE t1 (id INTEGER PRIMARY KEY);",
		"CREATE TABLE t2 (id INTEGER PRIMARY KEY);",
	}
	if err := executor.ApplyNonTxWithResume(ctx, sess, "20261229020202", "two_tables", stmts, nil); err != nil {
		t.Fatal(err)
	}
	revs, err := sess.RevisionStore().ListRevisions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 1 {
		t.Fatalf("expected 1 revision, got %d", len(revs))
	}
	if revs[0].Type != provider.RevisionTypeExecute {
		t.Fatalf("expected Type=%d (RevisionTypeExecute), got %d", provider.RevisionTypeExecute, revs[0].Type)
	}
	if len(revs[0].PartialHashes) != 0 {
		t.Fatalf("expected partial_hashes cleared upon completion, got %v", revs[0].PartialHashes)
	}
}

func TestG12_Audit_DMLBypassAndHashVerify(t *testing.T) {
	dmlCases := []string{
		"INSERT\nINTO t VALUES (1)",
		"/* backfill */ INSERT INTO t VALUES (1)",
		"-- comment\nDELETE FROM t WHERE id=1",
		"WITH cte AS (SELECT 1) INSERT INTO t SELECT * FROM cte",
		"UPDATE\tt SET x = 1",
	}
	for _, stmt := range dmlCases {
		if !executor.IsDML(stmt) {
			t.Fatalf("expected executor.IsDML(%q) == true", stmt)
		}
	}
	if executor.IsDML("CREATE TABLE t(id INT)") {
		t.Fatalf("expected DDL not to be classified as DML")
	}
}

func TestG13_Item6_CanProveStatementAllowlist(t *testing.T) {
	allowed := []string{
		"CREATE TABLE users (id INTEGER PRIMARY KEY);",
		"/* c */ CREATE UNIQUE INDEX idx_u ON users(id)",
		"-- c\nCREATE VIEW v_users AS SELECT id FROM users",
	}
	for _, s := range allowed {
		if !executor.CanProveStatement(s) {
			t.Errorf("expected CanProveStatement(%q) == true", s)
		}
	}
	rejected := []string{
		"INSERT INTO t VALUES (1)",
		"WITH cte AS (SELECT 1) SELECT * FROM cte",
		"CREATE TABLE a (id INT); INSERT INTO a VALUES (1);",
		"CREATE TABLE t AS SELECT * FROM other",
		"CALL do_something()",
		"SELECT setval('my_seq', 42)",
		"TRUNCATE TABLE users",
		"COPY users FROM STDIN",
		"DO $$ BEGIN PERFORM 1; END $$",
		"ALTER TABLE users ADD COLUMN x INT",
		"DROP TABLE users",
	}
	for _, s := range rejected {
		if executor.CanProveStatement(s) {
			t.Errorf("expected CanProveStatement(%q) == false", s)
		}
	}
}

func TestG13_Item6_ApplyAtomicWithCheckpoint(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "atomic.db")
	p := sqlite.New()
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	// Atomic rollback: 2nd statement fails -> neither table 1 nor revision row is committed!
	err = executor.ApplyAtomicWithCheckpoint(ctx, sess, "202612290001", "fail_atomic", "h1:file", []string{
		"CREATE TABLE rolled_back (id INTEGER PRIMARY KEY);",
		"INVALID SQL SYNTAX HERE;",
	})
	if err == nil {
		t.Fatalf("expected atomic failure")
	}
	revs, err := sess.RevisionStore().ListRevisions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 0 {
		t.Fatalf("expected 0 revisions after atomic rollback, got %+v", revs)
	}
	realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(realm.Schemas[0].Tables) != 0 {
		t.Fatalf("expected 0 tables after atomic rollback, got %+v", realm.Schemas[0].Tables)
	}

	// Atomic commit: both tables + revision row commit together.
	err = executor.ApplyAtomicWithCheckpoint(ctx, sess, "202612290002", "ok_atomic", "h1:file2", []string{
		"CREATE TABLE ok1 (id INTEGER PRIMARY KEY);",
		"CREATE TABLE ok2 (id INTEGER PRIMARY KEY);",
	})
	if err != nil {
		t.Fatalf("atomic apply failed: %v", err)
	}
	revs, _ = sess.RevisionStore().ListRevisions(ctx)
	if len(revs) != 1 || revs[0].Applied != 2 || revs[0].Total != 2 || revs[0].Hash != "file2" {
		t.Fatalf("unexpected atomic revision: %+v", revs)
	}
}
