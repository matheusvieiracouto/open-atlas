package cli_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/cli"
	"stratum/pkg/migdir"
)

func TestRestore_CLI19C(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "app.db")
	migPath := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteMigrationAndSum("20260101000001_init.sql", []byte("CREATE TABLE accounts (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\nINSERT INTO accounts (id, name) VALUES (1, 'Alice');\n")); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "apply", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--no-backup"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("initial apply failed (code=%d): %s", code, errBuf.String())
	}

	if err := dir.WriteMigrationAndSum("20260101000002_drop.sql", []byte("DROP TABLE accounts;\n")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "apply", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("second apply failed (code=%d): %s", code, errBuf.String())
	}
	var applyRep struct {
		BackupPath string `json:"backup_path"`
	}
	if err := json.Unmarshal(out.Bytes(), &applyRep); err != nil {
		t.Fatalf("unmarshal apply json: %v\n%s", err, out.String())
	}
	if applyRep.BackupPath == "" {
		t.Fatalf("expected backup_path from migrate apply")
	}
	if tableExistsSQLite(t, dbPath, "accounts") {
		t.Fatalf("expected accounts table to be dropped after migration 2")
	}

	// Restore using file:// URI
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"restore", "-u", "sqlite://" + dbPath, "--from", "file://" + applyRep.BackupPath, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("stratum restore failed (code=%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var resRep struct {
		Status      string `json:"status"`
		PagesCopied int    `json:"pages_copied"`
	}
	if err := json.Unmarshal(out.Bytes(), &resRep); err != nil {
		t.Fatalf("unmarshal restore json: %v\n%s", err, out.String())
	}
	if resRep.Status != "restored" || resRep.PagesCopied <= 0 {
		t.Fatalf("unexpected restore report: %+v", resRep)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var name string
	if err := db.QueryRow(`SELECT name FROM accounts WHERE id = 1`).Scan(&name); err != nil {
		t.Fatalf("expected restored accounts row: %v", err)
	}
	if name != "Alice" {
		t.Fatalf("expected 'Alice', got %q", name)
	}

	// Validation edge cases
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"non_sqlite", []string{"restore", "-u", "postgres://localhost/db", "--from", applyRep.BackupPath}, "apenas para SQLite"},
		{"memory_target", []string{"restore", "-u", "sqlite://:memory:", "--from", applyRep.BackupPath}, ":memory:"},
		{"repeated_from", []string{"restore", "-u", "sqlite://" + dbPath, "--from", applyRep.BackupPath, "--from", applyRep.BackupPath}, "não pode ser repetida"},
		{"atlas_scheme", []string{"restore", "-u", "sqlite://" + dbPath, "--from", "atlas://org/bak"}, "local-only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var o, e bytes.Buffer
			c := cli.Run(tc.args, &o, &e)
			if c == 0 || !strings.Contains(e.String(), tc.want) {
				t.Fatalf("expected error containing %q, got code=%d stderr=%q", tc.want, c, e.String())
			}
		})
	}

	// Failed restore against non-existent target must not leave an empty orphan file on disk
	orphanDB := filepath.Join(tmp, "should_not_exist.db")
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"restore", "-u", "sqlite://" + orphanDB, "--from", filepath.Join(tmp, "missing.bak.db")}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected failure for missing backup file")
	}
	if _, err := os.Stat(orphanDB); !os.IsNotExist(err) {
		t.Fatalf("expected no orphan target DB file after failed restore")
	}
}

func TestMigrateDrift_CLI12B(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "drift.db")
	migPath := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteMigrationAndSum("20260101000001_init.sql", []byte("CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);\n")); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "apply", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--no-backup"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("apply failed: %s", errBuf.String())
	}

	// 1. In sync -> exit 0
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "drift", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--format", "json", "--detailed-exit-codes"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0 when in sync, got %d (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
	var rep struct {
		Status           string `json:"status"`
		AppliedRevisions int    `json:"applied_revisions"`
		Changes          []any  `json:"changes"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal drift json: %v\n%s", err, out.String())
	}
	if rep.Status != "in_sync" || rep.AppliedRevisions != 1 || len(rep.Changes) != 0 {
		t.Fatalf("expected in_sync with 1 applied revision, got %+v", rep)
	}

	// 2. --dev-url == --url blocked fail-closed with ExitSafetyBlock (4)
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "drift", "-u", "sqlite://" + dbPath, "--dev-url", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--detailed-exit-codes"}, &out, &errBuf)
	if code != cli.ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock (%d) when --dev-url == --url, got %d (stderr=%s)", cli.ExitSafetyBlock, code, errBuf.String())
	}

	// 3. Introduce manual out-of-band drift on live DB -> ExitDrift (3)
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`CREATE TABLE rogue_manual_table (id INTEGER PRIMARY KEY)`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "drift", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--format", "json", "--detailed-exit-codes"}, &out, &errBuf)
	if code != cli.ExitDrift {
		t.Fatalf("expected ExitDrift (%d), got %d (stdout=%s stderr=%s)", cli.ExitDrift, code, out.String(), errBuf.String())
	}
	var driftRep struct {
		Status  string `json:"status"`
		Changes []struct {
			Kind       string `json:"kind"`
			ObjectName string `json:"object"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(out.Bytes(), &driftRep); err != nil {
		t.Fatalf("unmarshal drifted json: %v\n%s", err, out.String())
	}
	if driftRep.Status != "drifted" || len(driftRep.Changes) != 1 || driftRep.Changes[0].ObjectName != "rogue_manual_table" {
		t.Fatalf("unexpected drift report: %+v", driftRep)
	}

	// 4. Without --detailed-exit-codes, returns ExitError (1)
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "drift", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath}, &out, &errBuf)
	if code != cli.ExitError {
		t.Fatalf("expected ExitError (1) without --detailed-exit-codes, got %d", code)
	}

	// 5. Dirty/partial revision in atlas_schema_revisions fails closed with clear error
	rawDB2, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB2.Exec(`UPDATE atlas_schema_revisions SET error = 'boom', applied = 0, total = 1 WHERE version = '20260101000001'`)
	rawDB2.Close()
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "drift", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath}, &out, &errBuf)
	if code == 0 || !strings.Contains(errBuf.String(), "estado parcial/com erro") {
		t.Fatalf("expected dirty revision error, got code=%d stderr=%q", code, errBuf.String())
	}

	// 6. Applied revision missing from --dir fails closed
	rawDB3, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rawDB3.Exec(`UPDATE atlas_schema_revisions SET error = NULL, applied = 1, total = 1, version = '20990101000099' WHERE version = '20260101000001'`)
	rawDB3.Close()
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "drift", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath}, &out, &errBuf)
	if code == 0 || !strings.Contains(errBuf.String(), "ausente(s) no diretório") {
		t.Fatalf("expected missing applied revision error, got code=%d stderr=%q", code, errBuf.String())
	}

	// 7. Clean DB with 0 revisions and pre-existing table reports drifted
	noRevDB := filepath.Join(tmp, "norev.db")
	rawNoRev, err := sql.Open("sqlite", noRevDB)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rawNoRev.Exec(`CREATE TABLE pre_existing (id INTEGER PRIMARY KEY)`)
	rawNoRev.Close()
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "drift", "-u", "sqlite://" + noRevDB, "--dir", "file://" + migPath, "--detailed-exit-codes"}, &out, &errBuf)
	if code != cli.ExitDrift {
		t.Fatalf("expected ExitDrift (%d) for 0-revision DB with pre-existing table, got %d", cli.ExitDrift, code)
	}
}

func TestMigrateTest_CLI12D(t *testing.T) {
	tmp := t.TempDir()
	migPath := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteMigrationAndSum("20260101000001_users.sql", []byte("CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL UNIQUE);\n")); err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteMigrationAndSum("20260101000002_posts.sql", []byte("CREATE TABLE posts (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), title TEXT NOT NULL);\n")); err != nil {
		t.Fatal(err)
	}

	testHCL := `
test "migrate" "unique_email_and_fk_enforcement" {
  migrate {
    to = "20260101000001"
  }
  exec {
    sql = "INSERT INTO users (id, email) VALUES (1, 'a@b.com');"
  }
  migrate {}
  exec {
    sql = "INSERT INTO posts (id, user_id, title) VALUES (10, 1, 'Hello');"
  }
  assert {
    sql = "SELECT COUNT(*) = 1 FROM posts WHERE user_id = 1;"
  }
  catch {
    sql   = "INSERT INTO users (id, email) VALUES (2, 'a@b.com');"
    error = "UNIQUE constraint failed"
  }
  catch {
    sql   = "INSERT INTO posts (id, user_id, title) VALUES (11, 999, 'Orphan');"
    error = "FOREIGN KEY constraint failed"
  }
}
`
	if err := os.WriteFile(filepath.Join(migPath, "migrations.test.hcl"), []byte(testHCL), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. All tests pass (replay_all_migrations + unique_email_and_fk_enforcement)
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "test", "--dir", "file://" + migPath, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected migrate test to pass, got code=%d (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
	var rep struct {
		Passed int `json:"passed"`
		Failed int `json:"failed"`
		Total  int `json:"total"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal migrate test json: %v\n%s", err, out.String())
	}
	if rep.Passed != 2 || rep.Failed != 0 || rep.Total != 2 {
		t.Fatalf("expected 2 passed / 0 failed, got %+v", rep)
	}

	// 2. --run filter executes only matching test case
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "test", "--dir", "file://" + migPath, "--run", "unique_email", "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected filtered migrate test to pass, got code=%d (stderr=%s)", code, errBuf.String())
	}
	var filteredRep struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(out.Bytes(), &filteredRep); err != nil {
		t.Fatal(err)
	}
	if filteredRep.Total != 1 {
		t.Fatalf("expected 1 test with --run filter, got %d", filteredRep.Total)
	}

	// 3. Invalid migrate.to version and 0-row assertion both fail cleanly
	badHCL := `
test "migrate" "invalid_target_version" {
  migrate {
    to = "20991231235959"
  }
}

test "migrate" "empty_assert_rows" {
  migrate {}
  assert {
    sql = "SELECT 1 FROM users WHERE id = 999;"
  }
}
`
	if err := os.WriteFile(filepath.Join(migPath, "edge_fail.test.hcl"), []byte(badHCL), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "test", "--dir", "file://" + migPath, "--run", "invalid_target_version"}, &out, &errBuf)
	if code == 0 || !strings.Contains(out.String(), "not found in pending migrations") {
		t.Fatalf("expected invalid migrate.to failure, got code=%d stdout=%q", code, out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "test", "--dir", "file://" + migPath, "--run", "empty_assert_rows"}, &out, &errBuf)
	if code == 0 || !strings.Contains(out.String(), "query returned no rows") {
		t.Fatalf("expected empty assert rows failure, got code=%d stdout=%q", code, out.String())
	}
}
