package cli

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestCLI_SQLite_ExcludeFTS5VirtualTable_SchemaApplySucceeds(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "fts.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
		INSERT INTO users (id, name) VALUES (1, 'Ada');
		CREATE VIRTUAL TABLE docs_fts USING fts5(title, body);
		INSERT INTO docs_fts (title, body) VALUES ('hello', 'world');
	`); err != nil {
		_ = db.Close()
		t.Fatalf("seed db: %v", err)
	}
	_ = db.Close()

	desiredPath := filepath.Join(tmp, "desired.sql")
	if err := os.WriteFile(desiredPath, []byte(`
		CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, email TEXT);
	`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var out, errBuf bytes.Buffer
	code := Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + desiredPath,
		"--exclude", "docs_fts",
		"--auto-approve",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected schema apply --exclude docs_fts to succeed, got code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	// Verify docs_fts and its data remain intact and email column was added.
	db2, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = db2.Close() }()
	var cnt int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM docs_fts WHERE title = 'hello'`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("expected docs_fts preserved with 1 row, got cnt=%d err=%v", cnt, err)
	}
	if _, err := db2.Exec(`UPDATE users SET email = 'ada@example.com' WHERE id = 1`); err != nil {
		t.Fatalf("expected new email column on users, got err=%v", err)
	}
}

func TestCLI_SQLite_LockTimeoutZero_FailsFastUnderContention(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "lock.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`PRAGMA journal_mode = WAL; CREATE TABLE t (id INTEGER PRIMARY KEY);`); err != nil {
		t.Fatalf("init db: %v", err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO t (id) VALUES (1)`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("INSERT: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	desiredPath := filepath.Join(tmp, "desired.sql")
	if err := os.WriteFile(desiredPath, []byte(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT);`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var out, errBuf bytes.Buffer
	start := time.Now()
	code := Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + desiredPath,
		"--lock-timeout", "0s",
		"--no-backup",
		"--auto-approve",
	}, &out, &errBuf)
	elapsed := time.Since(start)
	if code == 0 {
		t.Fatalf("expected contention failure with --lock-timeout 0s, got code=0")
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("expected --lock-timeout 0s to fail fast (<2s), took %v (stderr=%s)", elapsed, errBuf.String())
	}
}

func TestCLI_ValidateRevisionsSchema_SQLiteFamily(t *testing.T) {
	for _, dialect := range []string{"sqlite", "libsql", "turso", "d1"} {
		if err := validateRevisionsSchema(dialect, ""); err != nil {
			t.Fatalf("dialect %s empty revSchema: unexpected err %v", dialect, err)
		}
		if err := validateRevisionsSchema(dialect, "main"); err != nil {
			t.Fatalf("dialect %s main revSchema: unexpected err %v", dialect, err)
		}
		err := validateRevisionsSchema(dialect, "bogus_schema")
		if err == nil || !strings.Contains(err.Error(), "não é suportado") {
			t.Fatalf("dialect %s bogus_schema: expected rejection, got %v", dialect, err)
		}
	}
}
