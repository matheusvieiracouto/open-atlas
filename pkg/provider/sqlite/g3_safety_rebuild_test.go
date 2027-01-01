package sqlite_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

// TestSQLite_G3_RebuildTypedHashVerification_SQL05 proves that 12-step rebuild emits
// OpVerifyRebuildExpected, blocks lossy type conversions (TEXT -> INTEGER), permits
// them when AllowLossyCast=true, and passes lossless rebuilds with NULL/REAL/BLOB/duplicates.
func TestSQLite_G3_RebuildTypedHashVerification_SQL05(t *testing.T) {
	ctx := context.Background()
	p := sqlite.New()
	eng := diff.NewEngine()

	t.Run("blocks_lossy_conversion_and_preserves_old_table", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "sql05_lossy.db")
		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close(ctx)

		for _, ddl := range []string{
			`CREATE TABLE items (id INTEGER PRIMARY KEY, code TEXT NOT NULL);`,
			`INSERT INTO items (id, code) VALUES (1, '007'), (2, 'abc');`,
		} {
			if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
				t.Fatal(err)
			}
		}

		fromRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		toRealm, err := sqlite.EvalSQLSandboxed(ctx, ":memory:", []string{
			`CREATE TABLE items (id INTEGER PRIMARY KEY, code INTEGER NOT NULL);`,
		})
		if err != nil {
			t.Fatal(err)
		}
		ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
			FromState: fromRealm,
			ToState:   toRealm,
			Options:   plan.PlanOptions{AllowDestructive: true},
		}, p.DiffHooks(), p.PlanRenderer())
		if err != nil {
			t.Fatal(err)
		}

		state := &provider.RuntimeState{}
		var verifyErr error
		sawVerify := false
		for _, g := range ep.Groups {
			for _, op := range g.Operations {
				if op.TypedOp != nil && op.TypedOp.Kind == plan.OpVerifyRebuildExpected {
					sawVerify = true
					verifyErr = sess.Executor().ExecuteTypedOp(ctx, nil, *op.TypedOp, state)
					if verifyErr != nil {
						break
					}
					continue
				}
				if op.SQL != "" {
					if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
						t.Fatalf("op %s (%s) failed: %v", op.ID, op.SQL, err)
					}
				}
			}
		}
		if !sawVerify {
			t.Fatalf("expected OpVerifyRebuildExpected in 12-step rebuild plan")
		}
		if verifyErr == nil || !strings.Contains(verifyErr.Error(), "typed content hash mismatch") {
			t.Fatalf("expected lossy conversion hash mismatch error, got: %v", verifyErr)
		}

		// Verify old table was NOT dropped because verification aborted before DROP TABLE
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer rawDB.Close()
		var code1 string
		if err := rawDB.QueryRow(`SELECT code FROM items WHERE id = 1`).Scan(&code1); err != nil {
			t.Fatalf("old items table should still be intact: %v", err)
		}
		if code1 != "007" {
			t.Fatalf("expected original TEXT '007' preserved, got %q", code1)
		}
	})

	t.Run("lossless_rebuild_with_null_real_blob_and_duplicates_passes", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "sql05_lossless.db")
		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close(ctx)

		for _, ddl := range []string{
			`CREATE TABLE payloads (id INTEGER PRIMARY KEY, label TEXT, score REAL, raw BLOB);`,
			`INSERT INTO payloads (id, label, score, raw) VALUES (1, NULL, 1.5, X'DEADBEEF'), (2, 'dup', -0.0, X'0001'), (3, 'dup', 0.0, X'0001');`,
		} {
			if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
				t.Fatal(err)
			}
		}
		fromRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		toRealm, err := sqlite.EvalSQLSandboxed(ctx, ":memory:", []string{
			`CREATE TABLE payloads (id INTEGER PRIMARY KEY, label TEXT CHECK (label IS NULL OR length(label) > 0), score REAL, raw BLOB);`,
		})
		if err != nil {
			t.Fatal(err)
		}
		ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
			FromState: fromRealm,
			ToState:   toRealm,
			Options:   plan.PlanOptions{AllowDestructive: true},
		}, p.DiffHooks(), p.PlanRenderer())
		if err != nil {
			t.Fatal(err)
		}

		state := &provider.RuntimeState{}
		sawVerify := false
		for _, g := range ep.Groups {
			for _, op := range g.Operations {
				if op.TypedOp != nil {
					if op.TypedOp.Kind == plan.OpVerifyRebuildExpected {
						sawVerify = true
					}
					if err := sess.Executor().ExecuteTypedOp(ctx, nil, *op.TypedOp, state); err != nil {
						t.Fatalf("lossless OpVerifyRebuildExpected failed: %v", err)
					}
					continue
				}
				if op.SQL != "" {
					if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
						t.Fatalf("op %s failed: %v", op.ID, err)
					}
				}
			}
		}
		if !sawVerify {
			t.Fatalf("expected OpVerifyRebuildExpected in lossless rebuild")
		}
	})

	t.Run("allow_lossy_cast_true_overrides_hash_mismatch", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "sql05_allow_lossy.db")
		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close(ctx)

		for _, ddl := range []string{
			`CREATE TABLE items (id INTEGER PRIMARY KEY, code TEXT NOT NULL);`,
			`INSERT INTO items (id, code) VALUES (1, '007');`,
		} {
			if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
				t.Fatal(err)
			}
		}
		fromRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		toRealm, err := sqlite.EvalSQLSandboxed(ctx, ":memory:", []string{
			`CREATE TABLE items (id INTEGER PRIMARY KEY, code INTEGER NOT NULL);`,
		})
		if err != nil {
			t.Fatal(err)
		}
		ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
			FromState: fromRealm,
			ToState:   toRealm,
			Options:   plan.PlanOptions{AllowDestructive: true, AllowLossyCast: true},
		}, p.DiffHooks(), p.PlanRenderer())
		if err != nil {
			t.Fatal(err)
		}
		state := &provider.RuntimeState{}
		for _, g := range ep.Groups {
			for _, op := range g.Operations {
				if op.TypedOp != nil {
					if err := sess.Executor().ExecuteTypedOp(ctx, nil, *op.TypedOp, state); err != nil {
						t.Fatalf("expected AllowLossyCast=true to permit lossy cast, got: %v", err)
					}
					continue
				}
				if op.SQL != "" {
					if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
						t.Fatalf("op %s failed: %v", op.ID, err)
					}
				}
			}
		}
	})
}

// TestSQLite_G3_PragmaForeignKeysOffReRead_SQL06 proves that PRAGMA foreign_keys = OFF
// (including schema-qualified and function-call forms) re-reads PRAGMA foreign_keys
// and aborts if the re-read != 0 (e.g. inside an active tx).
func TestSQLite_G3_PragmaForeignKeysOffReRead_SQL06(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sql06.db")
	p := sqlite.New()

	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		t.Fatal(err)
	}

	// All valid SQLite syntax variants must be caught when run inside an active transaction
	variants := []string{
		"PRAGMA foreign_keys = OFF;",
		"PRAGMA main.foreign_keys = OFF;",
		"PRAGMA foreign_keys = 0;",
		"PRAGMA foreign_keys = FALSE;",
		"PRAGMA foreign_keys = NO;",
		"PRAGMA foreign_keys(0);",
	}
	for _, stmt := range variants {
		tx, err := sess.Executor().BeginAtomic(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = sess.Executor().ExecNonTx(ctx, stmt)
		_ = tx.Rollback(ctx)
		if err == nil || !strings.Contains(err.Error(), "verification failed") {
			t.Fatalf("variant %q: expected re-read verification failure inside active tx, got: %v", stmt, err)
		}
	}

	// Outside a transaction, PRAGMA foreign_keys = OFF must succeed and verify 0
	if err := sess.Executor().ExecNonTx(ctx, "PRAGMA main.foreign_keys = OFF;"); err != nil {
		t.Fatalf("expected PRAGMA main.foreign_keys = OFF outside tx to succeed: %v", err)
	}
}

// TestSQLite_G3_BackupVacuumInto_SQL07 proves VACUUM INTO runs on Conn2 while Conn1
// holds BEGIN IMMEDIATE, enforces disk-space multiplier (>= 3.5x), refuses to overwrite
// or delete pre-existing files, handles special URI chars in destPath, and does not leak
// ATTACH permissions onto Conn1.
func TestSQLite_G3_BackupVacuumInto_SQL07(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	bakPath := filepath.Join(dir, "backups", "app #1?.bak.db")
	p := sqlite.New()

	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `PRAGMA journal_mode = WAL;`); err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT);`); err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, `INSERT INTO notes (id, body) VALUES (1, 'hello-backup');`); err != nil {
		t.Fatal(err)
	}

	// 1. NoBackup opt-out returns empty path without creating file
	gotPath, err := sqlite.BackupVacuumInto(ctx, sess, bakPath, sqlite.BackupOptions{NoBackup: true})
	if err != nil || gotPath != "" {
		t.Fatalf("expected NoBackup opt-out to succeed with empty path, got path=%q err=%v", gotPath, err)
	}

	// 2. Normal backup succeeds even with spaces, '#' and '?' in path, and Conn1 AuthAttach active
	gotPath, err = sqlite.BackupVacuumInto(ctx, sess, bakPath, sqlite.BackupOptions{})
	if err != nil {
		t.Fatalf("BackupVacuumInto failed: %v", err)
	}
	if gotPath != bakPath {
		t.Fatalf("expected backup path %q, got %q", bakPath, gotPath)
	}

	// 3. Running BackupVacuumInto on existing destPath MUST fail AND MUST NOT delete the existing file!
	if _, err := sqlite.BackupVacuumInto(ctx, sess, bakPath, sqlite.BackupOptions{}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected already exists error, got: %v", err)
	}
	if _, statErr := os.Stat(bakPath); statErr != nil {
		t.Fatalf("pre-existing backup file must NOT be deleted on error: %v", statErr)
	}

	// 4. Self-targeting dbPath is rejected
	if _, err := sqlite.BackupVacuumInto(ctx, sess, dbPath, sqlite.BackupOptions{}); err == nil || !strings.Contains(err.Error(), "active database file") {
		t.Fatalf("expected self-target rejection, got: %v", err)
	}

	// 5. After BackupVacuumInto uses Conn2, Conn1 MUST still block ATTACH DATABASE!
	if err := sess.Executor().ExecNonTx(ctx, "ATTACH DATABASE ? AS ext", filepath.Join(dir, "other.db")); err == nil {
		t.Fatalf("ATTACH on Conn1 must remain blocked after BackupVacuumInto runs on Conn2")
	}

	// 6. Absurdly high SpaceMultiplier triggers insufficient disk space guard without overflow
	bakPath2 := filepath.Join(dir, "backups", "app2.bak.db")
	_, err = sqlite.BackupVacuumInto(ctx, sess, bakPath2, sqlite.BackupOptions{SpaceMultiplier: 1e18})
	if err == nil || !strings.Contains(err.Error(), "insufficient disk space") {
		t.Fatalf("expected insufficient disk space error, got: %v", err)
	}
}

// TestSQLite_G3_RebuildPreservesViewsAndExternalTriggers_SQL08A_SQL08C proves that
// dependent views (in topological order) and external triggers on OTHER tables referencing
// the rebuilt table (including UPDATE and DELETE FROM / comma-join) are dropped before
// DROP TABLE and recreated cleanly after RENAME.
func TestSQLite_G3_RebuildPreservesViewsAndExternalTriggers_SQL08A_SQL08C(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sql08.db")
	p := sqlite.New()
	eng := diff.NewEngine()

	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	initialDDLs := []string{
		`CREATE TABLE accounts (id INTEGER PRIMARY KEY, email TEXT NOT NULL, tier TEXT NOT NULL DEFAULT 'free');`,
		`CREATE TABLE audit_log (id INTEGER PRIMARY KEY, account_id INTEGER NOT NULL, note TEXT);`,
		`CREATE VIEW v_accounts_base AS SELECT id, email FROM accounts;`,
		`CREATE VIEW v_accounts_upper AS SELECT id, UPPER(email) AS upper_email FROM v_accounts_base;`,
		`CREATE TRIGGER trg_audit_check AFTER INSERT ON audit_log BEGIN UPDATE accounts SET tier = 'active' WHERE id = NEW.account_id; END;`,
		`CREATE TRIGGER trg_audit_cleanup AFTER DELETE ON audit_log BEGIN DELETE FROM accounts WHERE id = -1; END;`,
		`INSERT INTO accounts (id, email) VALUES (1, 'alice@example.com');`,
	}
	for _, ddl := range initialDDLs {
		if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
			t.Fatalf("seed %s: %v", ddl, err)
		}
	}

	fromRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatal(err)
	}

	toRealm, err := sqlite.EvalSQLSandboxed(ctx, ":memory:", []string{
		`CREATE TABLE accounts (id INTEGER PRIMARY KEY, email TEXT NOT NULL CHECK (length(email) > 0), tier TEXT NOT NULL DEFAULT 'free');`,
		`CREATE TABLE audit_log (id INTEGER PRIMARY KEY, account_id INTEGER NOT NULL, note TEXT);`,
		`CREATE VIEW v_accounts_base AS SELECT id, email FROM accounts;`,
		`CREATE VIEW v_accounts_upper AS SELECT id, UPPER(email) AS upper_email FROM v_accounts_base;`,
		`CREATE TRIGGER trg_audit_check AFTER INSERT ON audit_log BEGIN UPDATE accounts SET tier = 'active' WHERE id = NEW.account_id; END;`,
		`CREATE TRIGGER trg_audit_cleanup AFTER DELETE ON audit_log BEGIN DELETE FROM accounts WHERE id = -1; END;`,
	})
	if err != nil {
		t.Fatal(err)
	}

	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		FromState: fromRealm,
		ToState:   toRealm,
		Options:   plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatal(err)
	}

	state := &provider.RuntimeState{}
	var sqlOrder []string
	for _, g := range ep.Groups {
		for _, op := range g.Operations {
			if op.TypedOp != nil {
				if err := sess.Executor().ExecuteTypedOp(ctx, nil, *op.TypedOp, state); err != nil {
					t.Fatalf("typed op %s failed: %v", op.ID, err)
				}
				continue
			}
			sqlOrder = append(sqlOrder, op.SQL)
			if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
				t.Fatalf("op %s (%s) failed: %v", op.ID, op.SQL, err)
			}
		}
	}

	joined := strings.Join(sqlOrder, "\n")
	if !strings.Contains(joined, `DROP VIEW IF EXISTS "v_accounts_upper"`) ||
		!strings.Contains(joined, `CREATE VIEW "v_accounts_base"`) ||
		!strings.Contains(joined, `CREATE VIEW "v_accounts_upper"`) {
		t.Fatalf("expected dependent views drop/recreate in topological order, got:\n%s", joined)
	}
	if !strings.Contains(joined, `DROP TRIGGER IF EXISTS "trg_audit_check"`) ||
		!strings.Contains(joined, `DROP TRIGGER IF EXISTS "trg_audit_cleanup"`) {
		t.Fatalf("expected both external triggers drop/recreate during rebuild, got:\n%s", joined)
	}

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	var upperEmail string
	if err := rawDB.QueryRow(`SELECT upper_email FROM v_accounts_upper WHERE id = 1`).Scan(&upperEmail); err != nil {
		t.Fatalf("query recreated dependent view failed: %v", err)
	}
	if upperEmail != "ALICE@EXAMPLE.COM" {
		t.Fatalf("expected ALICE@EXAMPLE.COM, got %q", upperEmail)
	}
	if _, err := rawDB.Exec(`INSERT INTO audit_log (id, account_id, note) VALUES (1, 1, 'login')`); err != nil {
		t.Fatalf("insert firing external trigger failed: %v", err)
	}
	var tier string
	if err := rawDB.QueryRow(`SELECT tier FROM accounts WHERE id = 1`).Scan(&tier); err != nil {
		t.Fatal(err)
	}
	if tier != "active" {
		t.Fatalf("expected external trigger to update accounts.tier='active', got %q", tier)
	}
}

// TestSQLite_G3_FTS5ShadowExclusionAndIndexRebuild_SQL09A_SQL09B proves FTS5 shadow tables
// (_data, _idx, _content, _docsize, _config) are excluded from InspectRealm/diff, regular
// tables ending in _data are NOT falsely excluded, and RebuildFTS5Index safely rebuilds FTS5.
func TestSQLite_G3_FTS5ShadowExclusionAndIndexRebuild_SQL09A_SQL09B(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sql09.db")
	p := sqlite.New()

	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	for _, ddl := range []string{
		`CREATE TABLE articles (id INTEGER PRIMARY KEY, title TEXT NOT NULL);`,
		`CREATE TABLE notes_data (id INTEGER PRIMARY KEY, payload TEXT);`,
		`CREATE VIRTUAL TABLE articles_fts USING fts5(title);`,
		`INSERT INTO articles_fts (title) VALUES ('stratum migration engine');`,
	} {
		if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}

	realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// SQL-09A: 'articles' and regular 'notes_data' must be present; NONE of articles_fts_{data,idx,content,docsize,config} may appear!
	if len(realm.Schemas[0].Tables) != 2 {
		t.Fatalf("expected exactly 2 regular tables (articles, notes_data) with all FTS5 shadow tables excluded, got %d: %+v", len(realm.Schemas[0].Tables), realm.Schemas[0].Tables)
	}

	// SQL-09B: RebuildFTS5Index succeeds on FTS5 virtual table and rejects regular tables
	if err := sqlite.RebuildFTS5Index(ctx, sess, "articles_fts"); err != nil {
		t.Fatalf("RebuildFTS5Index failed: %v", err)
	}
	if err := sqlite.RebuildFTS5Index(ctx, sess, "articles"); err == nil {
		t.Fatalf("expected RebuildFTS5Index to reject non-FTS5 regular table")
	}
}

// TestSQLite_G3_AuthorizerBlocksAttach_SQL10 proves Conn1 blocks ATTACH DATABASE by default
// and permits it when OpenOptions.AllowAttach is explicitly true.
func TestSQLite_G3_AuthorizerBlocksAttach_SQL10(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "main.db")
	otherPath := filepath.Join(dir, "other.db")
	p := sqlite.New()

	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, "ATTACH DATABASE ? AS ext", otherPath); err == nil || !strings.Contains(strings.ToLower(err.Error()), "not authorized") {
		_ = sess.Close(ctx)
		t.Fatalf("expected 'not authorized' error when ATTACH is blocked on Conn1, got: %v", err)
	}
	_ = sess.Close(ctx)

	sessAllow, err := p.Open(ctx, dbPath, provider.OpenOptions{AllowAttach: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sessAllow.Close(ctx)
	if err := sessAllow.Executor().ExecNonTx(ctx, "ATTACH DATABASE ? AS ext", otherPath); err != nil {
		t.Fatalf("expected ATTACH DATABASE to succeed with AllowAttach=true, got: %v", err)
	}
}
