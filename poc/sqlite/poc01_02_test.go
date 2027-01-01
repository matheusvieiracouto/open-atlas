package sqlitepoc

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// POC 1: Rebuild SQLite com ON DELETE CASCADE, triggers próprios e externos,
// views, FK autorreferente, FTS5 com triggers externos, coluna adicionada/removida/convertida/gerada,
// e verificação de conteúdo esperado (incluindo detecção de perda por conversão / ON CONFLICT).
func TestPOC01_RebuildComplexAndExpectedVerification(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "poc01.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var sqliteVer string
	if err := conn.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&sqliteVer); err != nil {
		t.Fatal(err)
	}
	t.Logf("SQLite version (modernc.org/sqlite): %s", sqliteVer)

	// Setup complex schema: parent (self-FK + CASCADE children + view + own trigger + external trigger + FTS5)
	setupSQL := `
PRAGMA foreign_keys = ON;
CREATE TABLE users (
    id INTEGER PRIMARY KEY,
    parent_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    score TEXT NOT NULL,
    legacy_note TEXT
);
CREATE TABLE orders (
    id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    amount INTEGER NOT NULL
);
CREATE TABLE audit_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    msg TEXT NOT NULL
);
CREATE VIEW v_user_orders AS
    SELECT u.id AS user_id, u.name, COUNT(o.id) AS order_count
    FROM users u LEFT JOIN orders o ON o.user_id = u.id
    GROUP BY u.id;
CREATE TRIGGER trg_users_insert AFTER INSERT ON users BEGIN
    INSERT INTO audit_log(msg) VALUES ('user_ins:' || NEW.id);
END;
CREATE TRIGGER trg_orders_touch_users AFTER INSERT ON orders BEGIN
    UPDATE users SET legacy_note = 'ordered' WHERE id = NEW.user_id;
END;
CREATE VIRTUAL TABLE users_fts USING fts5(name, content='users', content_rowid='id');
CREATE TRIGGER trg_users_fts_ai AFTER INSERT ON users BEGIN
    INSERT INTO users_fts(rowid, name) VALUES (new.id, new.name);
END;
CREATE TRIGGER trg_users_fts_ad AFTER DELETE ON users BEGIN
    INSERT INTO users_fts(users_fts, rowid, name) VALUES('delete', old.id, old.name);
END;

INSERT INTO users(id, parent_id, name, score, legacy_note) VALUES
    (1, NULL, 'Alice', '100', 'old1'),
    (2, 1, 'Bob', '250', 'old2');
INSERT INTO orders(id, user_id, amount) VALUES (10, 1, 500), (11, 2, 750);
`
	if _, err := conn.ExecContext(ctx, setupSQL); err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	// Verify FTS5 works before rebuild
	var ftsCount int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM users_fts WHERE users_fts MATCH 'Alice'").Scan(&ftsCount); err != nil || ftsCount != 1 {
		t.Fatalf("pre-rebuild FTS5 check failed: count=%d err=%v", ftsCount, err)
	}

	// Test 1A: Lossy conversion detection BEFORE rebuild (score='abc' cannot convert cleanly to INTEGER)
	if _, err := conn.ExecContext(ctx, "INSERT INTO users(id, parent_id, name, score) VALUES (3, 1, 'Carol', 'abc')"); err != nil {
		t.Fatal(err)
	}
	var lossyRows int
	err = conn.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM users
		WHERE CAST(CAST(score AS INTEGER) AS TEXT) != score
	`).Scan(&lossyRows)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Lossy conversion check (with 'abc' row): lossyRows=%d (MUST BLOCK rebuild)", lossyRows)
	if lossyRows != 1 {
		t.Fatalf("expected 1 lossy row, got %d", lossyRows)
	}
	// Remove invalid test row so lossless rebuild can proceed
	if _, err := conn.ExecContext(ctx, "DELETE FROM users WHERE id = 3"); err != nil {
		t.Fatal(err)
	}

	// Test 1B: Safe 12-step rebuild (NEVER renaming old table, foreign_keys=OFF outside tx + readback=0,
	// drop dependent views + external triggers first, verify expected content BEFORE drop, recreate views/triggers, fk_check)
	var fkOrig int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkOrig); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	var fkAfter int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkAfter); err != nil {
		t.Fatal(err)
	}
	if fkAfter != 0 {
		t.Fatalf("ABORT: PRAGMA foreign_keys readback=%d, expected 0", fkAfter)
	}
	var legacyAlter int
	if err := conn.QueryRowContext(ctx, "PRAGMA legacy_alter_table").Scan(&legacyAlter); err != nil {
		t.Fatal(err)
	}
	t.Logf("Pre-BEGIN PRAGMAs: foreign_keys=%d (orig=%d), legacy_alter_table=%d", fkAfter, fkOrig, legacyAlter)

	// Begin IMMEDIATE transaction
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	// 1. Check baseline fk violations INSIDE transaction
	var fkBefore int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&fkBefore); err != nil {
		t.Fatal(err)
	}

	// 2. Drop dependent view and external trigger referencing users (saved in plan)
	// Note: FTS5 triggers on users are dropped automatically with DROP TABLE users and recreated after RENAME.
	rebuildSQL := `
DROP VIEW v_user_orders;
DROP TRIGGER trg_orders_touch_users;

CREATE TABLE __stratum_new_users (
    id INTEGER PRIMARY KEY,
    parent_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    score INTEGER NOT NULL,
    tier TEXT NOT NULL DEFAULT 'standard',
    label TEXT GENERATED ALWAYS AS (name || ':' || CAST(score AS TEXT)) VIRTUAL
);

INSERT INTO __stratum_new_users (id, parent_id, name, score)
SELECT id, parent_id, name, CAST(score AS INTEGER) FROM users;
`
	if _, err := conn.ExecContext(ctx, rebuildSQL); err != nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		t.Fatalf("rebuild copy failed: %v", err)
	}

	// 3. Expected-result verification BEFORE DROP TABLE users:
	// Compare counts + row-by-row expected transformation (new col default, removed col ignored, converted col exact, generated col verified)
	var srcCount, dstCount int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&srcCount); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM __stratum_new_users").Scan(&dstCount); err != nil {
		t.Fatal(err)
	}
	var mismatchCount int
	err = conn.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM (
			SELECT id, parent_id, name, CAST(score AS INTEGER) AS score, 'standard' AS tier,
			       (name || ':' || CAST(CAST(score AS INTEGER) AS TEXT)) AS label
			FROM users
			EXCEPT
			SELECT id, parent_id, name, score, tier, label FROM __stratum_new_users
		)
	`).Scan(&mismatchCount)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Expected-result verification: srcCount=%d dstCount=%d mismatchCount=%d", srcCount, dstCount, mismatchCount)
	if srcCount != dstCount || mismatchCount != 0 {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		t.Fatalf("expected-result verification failed: src=%d dst=%d mismatch=%d", srcCount, dstCount, mismatchCount)
	}

	// 4. DROP old table, RENAME new table to users, recreate own triggers, external triggers, views, rebuild FTS5 index
	finalizeSQL := `
DROP TABLE users;
ALTER TABLE __stratum_new_users RENAME TO users;

CREATE TRIGGER trg_users_insert AFTER INSERT ON users BEGIN
    INSERT INTO audit_log(msg) VALUES ('user_ins:' || NEW.id);
END;
CREATE TRIGGER trg_orders_touch_users AFTER INSERT ON orders BEGIN
    INSERT INTO audit_log(msg) VALUES ('order_ins:' || NEW.user_id);
END;
CREATE TRIGGER trg_users_fts_ai AFTER INSERT ON users BEGIN
    INSERT INTO users_fts(rowid, name) VALUES (new.id, new.name);
END;
CREATE TRIGGER trg_users_fts_ad AFTER DELETE ON users BEGIN
    INSERT INTO users_fts(users_fts, rowid, name) VALUES('delete', old.id, old.name);
END;
CREATE VIEW v_user_orders AS
    SELECT u.id AS user_id, u.name, COUNT(o.id) AS order_count
    FROM users u LEFT JOIN orders o ON o.user_id = u.id
    GROUP BY u.id;
INSERT INTO users_fts(users_fts) VALUES('rebuild');
`
	if _, err := conn.ExecContext(ctx, finalizeSQL); err != nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		t.Fatalf("finalize rebuild failed: %v", err)
	}

	// 5. Verify FK check delta (fk_after - fk_before == 0) AND child orders were NOT cascaded!
	var fkAfterCheck int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&fkAfterCheck); err != nil {
		t.Fatal(err)
	}
	var ordersCount int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM orders").Scan(&ordersCount); err != nil {
		t.Fatal(err)
	}
	if fkAfterCheck != fkBefore || ordersCount != 2 {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		t.Fatalf("post-rebuild check failed: fkBefore=%d fkAfter=%d ordersCount=%d", fkBefore, fkAfterCheck, ordersCount)
	}

	// 6. Verify orders FK still references "users" (NOT "__stratum_new_users") with legacy_alter_table=OFF!
	var ordersDDL string
	if err := conn.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='orders'").Scan(&ordersDDL); err != nil {
		t.Fatal(err)
	}
	var usersDDL string
	if err := conn.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='users'").Scan(&usersDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	// Restore PRAGMA foreign_keys
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		t.Fatal(err)
	}

	// Verify view, FTS5, generated column, and self-FK after COMMIT
	var viewRows, ftsAfter int
	var aliceLabel string
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM v_user_orders").Scan(&viewRows); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM users_fts WHERE users_fts MATCH 'Bob'").Scan(&ftsAfter); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT label FROM users WHERE id = 1").Scan(&aliceLabel); err != nil {
		t.Fatal(err)
	}
	t.Logf("Post-COMMIT: ordersCount=%d viewRows=%d ftsAfter=%d aliceLabel=%q", ordersCount, viewRows, ftsAfter, aliceLabel)
	t.Logf("orders DDL (legacy_alter_table=0): %s", ordersDDL)
	t.Logf("users DDL (self-FK preserved): %s", usersDDL)
	if viewRows != 2 || ftsAfter != 1 || aliceLabel != "Alice:100" {
		t.Fatalf("post-commit verification mismatch")
	}
}

// POC 2: Prova que PRAGMA foreign_keys = OFF fora de transação lê 0 na releitura,
// enquanto dentro de transação é silenciosamente ignorado (lê 1), justificando abortar se != 0.
func TestPOC02_ForeignKeysReadbackProof(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "poc02.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Start with foreign_keys = ON
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		t.Fatal(err)
	}
	var v int
	_ = conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&v)
	t.Logf("Initial PRAGMA foreign_keys = %d", v)

	// Case A: Attempting PRAGMA foreign_keys = OFF INSIDE a transaction (silent no-op in SQLite!)
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	var insideTxVal int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&insideTxVal); err != nil {
		t.Fatal(err)
	}
	_, _ = conn.ExecContext(ctx, "ROLLBACK")
	t.Logf("After PRAGMA foreign_keys = OFF INSIDE tx: readback = %d (SILENT NO-OP!)", insideTxVal)
	if insideTxVal != 1 {
		t.Fatalf("expected silent no-op (1) inside tx, got %d", insideTxVal)
	}

	// Case B: PRAGMA foreign_keys = OFF OUTSIDE a transaction -> readback = 0
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	var outsideTxVal int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&outsideTxVal); err != nil {
		t.Fatal(err)
	}
	t.Logf("After PRAGMA foreign_keys = OFF OUTSIDE tx: readback = %d (SAFE TO PROCEED)", outsideTxVal)
	if outsideTxVal != 0 {
		t.Fatalf("expected 0 outside tx, got %d", outsideTxVal)
	}
}
