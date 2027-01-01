package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

func TestAuditSQLite_ExecNonTxVacuumDoesNotBypassAttachAuthorizer(t *testing.T) {
	ctx := context.Background()
	p := New()
	sess, err := p.Open(ctx, ":memory:", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	exec := sess.Executor()
	var wg sync.WaitGroup
	bypassed := make(chan bool, 1)
	stop := make(chan struct{})

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = exec.ExecNonTx(ctx, "VACUUM")
			}
		}
	}()

	for i := 0; i < 40; i++ {
		if err := exec.ExecNonTx(ctx, "ATTACH '' AS leak_test"); err == nil {
			select {
			case bypassed <- true:
			default:
			}
			break
		}
	}
	close(stop)
	wg.Wait()
	select {
	case <-bypassed:
		t.Fatalf("ATTACH '' bypassed authorizer during concurrent VACUUM")
	default:
	}
}

func TestAuditSQLite_BackupRejectsDanglingSymlinkDest(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	p := New()
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)
	if err := sess.Executor().ExecNonTx(ctx, "CREATE TABLE t (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatalf("CREATE TABLE: %v", err)
	}
	symlinkDest := filepath.Join(dir, "evil.bak")
	if err := os.Symlink(dbPath+"-wal", symlinkDest); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	_, err = BackupVacuumInto(ctx, sess, symlinkDest, BackupOptions{})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected BackupVacuumInto to reject dangling symlink dest, got: %v", err)
	}
}

func TestAuditSQLite_FlockRejectsSymlinkLockfile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "app.db.stratum.lock")
	if err := os.Symlink(target, lockPath); err != nil {
		t.Fatal(err)
	}
	lk, err := acquireOSLock(context.Background(), lockPath, 100*time.Millisecond)
	if err == nil {
		_ = lk.Release()
		t.Fatalf("expected acquireOSLock to reject symlink lockfile via O_NOFOLLOW")
	}
}

func TestAuditSQLite_SandboxAllowTxNoneWithSQLiteMemoryURI(t *testing.T) {
	stmts := []LabeledStmt{
		{File: "001.sql", Index: 1, SQL: "PRAGMA foreign_keys = OFF;", TxMode: "none"},
		{File: "001.sql", Index: 2, SQL: "CREATE TABLE items (id INTEGER PRIMARY KEY);", TxMode: "none"},
		{File: "001.sql", Index: 3, SQL: "PRAGMA foreign_keys = ON;", TxMode: "none"},
	}
	realm, err := EvalSQLStatementsSandboxed(context.Background(), "sqlite://:memory:", stmts)
	if err != nil {
		t.Fatalf("EvalSQLStatementsSandboxed(sqlite://:memory:) failed: %v", err)
	}
	if len(realm.Schemas) == 0 || len(realm.Schemas[0].Tables) != 1 {
		t.Fatalf("expected 1 table in sandbox realm, got %+v", realm)
	}
}

func TestAuditSQLite_IsVirtualTableDDLWithLeadingComment(t *testing.T) {
	ddl := "/* custom comment */ CREATE   VIRTUAL\n TABLE docs USING rtree(id, minX, maxX)"
	if !isVirtualTableDDL(ddl) {
		t.Fatalf("expected isVirtualTableDDL to detect virtual table with leading comment and extra whitespace")
	}
}

func TestAuditSQLite_RebuildPreservesAutoIncrementSequence(t *testing.T) {
	ctx := context.Background()
	p := New()
	sess, err := p.Open(ctx, ":memory:", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	exec := sess.Executor()
	if err := exec.ExecNonTx(ctx, `CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)`); err != nil {
		t.Fatalf("CREATE TABLE: %v", err)
	}
	for _, n := range []string{"a", "b", "c"} {
		if err := exec.ExecNonTx(ctx, `INSERT INTO items(name) VALUES (?)`, n); err != nil {
			t.Fatalf("INSERT: %v", err)
		}
	}
	if err := exec.ExecNonTx(ctx, `DELETE FROM items WHERE id = 3`); err != nil {
		t.Fatalf("DELETE: %v", err)
	}

	fromRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm: %v", err)
	}
	fromTbl := fromRealm.Schemas[0].Tables[0]
	idCol := *fromTbl.Columns[0]
	toTbl := &schema.Table{
		Name: "items",
		Columns: []*schema.Column{
			&idCol,
			{Name: "name", Type: "TEXT", Null: false},
		},
		PrimaryKey: fromTbl.PrimaryKey,
	}
	ops, err := buildRebuildTableOps(1, fromTbl, toTbl, "not_null_change", false, fromRealm, fromRealm)
	if err != nil {
		t.Fatalf("buildRebuildTableOps: %v", err)
	}
	state := &provider.RuntimeState{
		CapturedSettings: map[string]string{},
		Sequences:        map[string]int64{},
	}
	tx, err := exec.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	for _, op := range ops {
		if op.TypedOp != nil {
			if err := exec.ExecuteTypedOp(ctx, tx, *op.TypedOp, state); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("ExecuteTypedOp(%s): %v", op.TypedOp.Kind, err)
			}
			continue
		}
		low := strings.ToLower(strings.TrimSpace(op.SQL))
		if strings.HasPrefix(low, "pragma foreign_keys") {
			continue
		}
		if err := tx.Exec(ctx, op.SQL); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("tx.Exec(%s): %v", op.SQL, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := exec.ExecNonTx(ctx, `INSERT INTO items(name) VALUES ('d')`); err != nil {
		t.Fatalf("INSERT after rebuild: %v", err)
	}
	tx2, err := exec.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic 2: %v", err)
	}
	var newID int64
	if err := tx2.QueryRow(ctx, `SELECT id FROM items WHERE name = 'd'`).Scan(&newID); err != nil {
		_ = tx2.Rollback(ctx)
		t.Fatalf("SELECT id: %v", err)
	}
	_ = tx2.Rollback(ctx)
	if newID != 4 {
		t.Fatalf("expected AUTOINCREMENT sequence to be preserved (new id=4), got %d", newID)
	}
}
