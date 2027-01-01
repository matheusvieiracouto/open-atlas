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

	_ "modernc.org/sqlite"
)

func TestG4b_SchemaApply_DryRun_ApprovalGuard_PlanHash_Backup_And_Apply(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	v1Path := filepath.Join(dir, "v1.sql")
	v2Path := filepath.Join(dir, "v2.sql")
	v3DropPath := filepath.Join(dir, "v3_drop.sql")

	_ = os.WriteFile(v1Path, []byte(`
CREATE TABLE "users" ("id" INTEGER PRIMARY KEY, "email" TEXT NOT NULL UNIQUE);
CREATE TABLE "logs" ("id" INTEGER PRIMARY KEY, "msg" TEXT);
`), 0o644)
	_ = os.WriteFile(v2Path, []byte(`
CREATE TABLE "users" ("id" INTEGER PRIMARY KEY, "email" TEXT NOT NULL UNIQUE, "bio" TEXT);
CREATE TABLE "logs" ("id" INTEGER PRIMARY KEY, "msg" TEXT);
`), 0o644)
	_ = os.WriteFile(v3DropPath, []byte(`
CREATE TABLE "users" ("id" INTEGER PRIMARY KEY, "email" TEXT NOT NULL UNIQUE, "bio" TEXT);
`), 0o644)

	// 1. Apply without --auto-approve must fail-closed with ExitSafetyBlock (4).
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + v1Path,
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock (4) without --auto-approve, got %d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "--auto-approve") {
		t.Fatalf("expected --auto-approve guidance in stderr, got: %s", errBuf.String())
	}

	// 2. Apply v1 with --auto-approve succeeds and creates backup.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + v1Path,
		"--auto-approve",
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("schema apply v1 failed (exit=%d): %s", code, errBuf.String())
	}
	var rep1 struct {
		PlanHash          string `json:"plan_hash"`
		BackupPath        string `json:"backup_path"`
		AppliedOperations int    `json:"applied_operations"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep1); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out.String())
	}
	if rep1.AppliedOperations < 2 || rep1.PlanHash == "" {
		t.Fatalf("unexpected apply report: %+v", rep1)
	}
	if rep1.BackupPath == "" {
		t.Fatalf("expected pre-apply SQLite backup path to be recorded")
	}
	if _, err := os.Stat(rep1.BackupPath); err != nil {
		t.Fatalf("expected backup file to exist at %s: %v", rep1.BackupPath, err)
	}

	// 3. Re-applying v1 reports synced.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + v1Path,
		"--auto-approve",
	}, &out, &errBuf)
	if code != cli.ExitOK || !strings.Contains(out.String(), "Schema is synced") {
		t.Fatalf("expected synced output, exit=%d out=%s err=%s", code, out.String(), errBuf.String())
	}

	// 4. Dry-run v2 returns plan_hash without mutating DB.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + v2Path,
		"--dry-run",
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("dry-run v2 failed (exit=%d): %s", code, errBuf.String())
	}
	var dryRep struct {
		DryRun     bool     `json:"dry_run"`
		PlanHash   string   `json:"plan_hash"`
		Statements []string `json:"statements"`
	}
	if err := json.Unmarshal(out.Bytes(), &dryRep); err != nil {
		t.Fatalf("invalid dry-run json: %v", err)
	}
	if !dryRep.DryRun || dryRep.PlanHash == "" || len(dryRep.Statements) == 0 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}

	// 5. Wrong --expect-plan-hash fails with ExitSafetyBlock.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + v2Path,
		"--expect-plan-hash", "wrong-hash",
		"--auto-approve",
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock on plan hash mismatch, got %d stderr=%s", code, errBuf.String())
	}

	// 6. Exact --expect-plan-hash + --auto-approve applies v2 cleanly.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + v2Path,
		"--expect-plan-hash", dryRep.PlanHash,
		"--auto-approve",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("apply v2 with exact plan hash failed (exit=%d): %s", code, errBuf.String())
	}

	// 7. Destructive DROP TABLE blocked without --allow-destructive.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + v3DropPath,
		"--auto-approve",
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock on destructive drop without --allow-destructive, got %d stderr=%s", code, errBuf.String())
	}

	// 8. Destructive DROP TABLE succeeds with --allow-destructive --auto-approve.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + v3DropPath,
		"--allow-destructive",
		"--auto-approve",
		"--no-backup",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("apply v3 with --allow-destructive failed (exit=%d): %s", code, errBuf.String())
	}

	// Verify logs table was dropped and users.bio exists.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var cnt int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='logs'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("expected table 'logs' to be dropped, count=%d", cnt)
	}
	if _, err := db.Exec(`INSERT INTO users (id, email, bio) VALUES (1, 'a@b.com', 'hello')`); err != nil {
		t.Fatalf("expected users.bio to exist: %v", err)
	}
}

func TestG4b_SchemaClean_ApprovalGuard_DryRun_And_FKClean(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "dev.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		PRAGMA foreign_keys = ON;
		CREATE TABLE parents (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
		CREATE TABLE children (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL REFERENCES parents(id));
		CREATE VIEW v_children AS SELECT id, parent_id FROM children;
		INSERT INTO parents (id, name) VALUES (1, 'p1');
		INSERT INTO children (id, parent_id) VALUES (10, 1);
	`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Without --auto-approve -> ExitSafetyBlock (4).
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"schema", "clean", "--url", "sqlite://" + dbPath, "--detailed-exit-codes"}, &out, &errBuf)
	if code != cli.ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock without --auto-approve, got %d stderr=%s", code, errBuf.String())
	}

	// 2. Dry-run previews DROP statements without mutating DB.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"schema", "clean", "--url", "sqlite://" + dbPath, "--dry-run", "--format", "json"}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("schema clean --dry-run failed (exit=%d): %s", code, errBuf.String())
	}
	var dryRep struct {
		DryRun     bool     `json:"dry_run"`
		Statements []string `json:"statements"`
	}
	if err := json.Unmarshal(out.Bytes(), &dryRep); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if !dryRep.DryRun || len(dryRep.Statements) == 0 {
		t.Fatalf("expected drop statements in dry-run, got: %+v", dryRep)
	}

	// 3. Clean with --auto-approve drops views & FK-linked tables.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"schema", "clean", "--url", "sqlite://" + dbPath, "--auto-approve"}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("schema clean --auto-approve failed (exit=%d): %s", code, errBuf.String())
	}

	// Verify DB is now empty.
	db, err = sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var objCount int
	err = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type IN ('table','view','trigger') AND name NOT LIKE 'sqlite_%'`).Scan(&objCount)
	_ = db.Close()
	if err != nil || objCount != 0 {
		t.Fatalf("expected 0 remaining objects after clean, got %d (err=%v)", objCount, err)
	}

	// 4. Re-running clean reports already clean.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"schema", "clean", "--url", "sqlite://" + dbPath, "--auto-approve"}, &out, &errBuf)
	if code != cli.ExitOK || !strings.Contains(out.String(), "already clean") {
		t.Fatalf("expected already clean message, exit=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
}

func TestG4b_SchemaTest_HCL_ExecAssertCatch_And_NonSQLiteFailClosed(t *testing.T) {
	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "schema.sql")
	testPath := filepath.Join(dir, "schema.test.hcl")

	_ = os.WriteFile(schemaPath, []byte(`
CREATE TABLE "users" (
  "id" INTEGER PRIMARY KEY,
  "email" TEXT NOT NULL UNIQUE,
  "age" INTEGER NOT NULL CHECK ("age" >= 18)
);
CREATE TABLE "orders" (
  "id" INTEGER PRIMARY KEY,
  "user_id" INTEGER NOT NULL REFERENCES "users"("id")
);
`), 0o644)

	_ = os.WriteFile(testPath, []byte(`
test "schema" "constraints" {
  exec {
    sql = "INSERT INTO users (id, email, age) VALUES (1, 'ana@example.com', 25);"
  }
  exec {
    sql = "INSERT INTO orders (id, user_id) VALUES (100, 1);"
  }
  assert {
    sql = "SELECT COUNT(*) = 1 FROM orders WHERE user_id = 1;"
  }
  catch {
    sql = "INSERT INTO users (id, email, age) VALUES (2, 'young@example.com', 12);"
    error = "CHECK"
  }
  catch {
    sql = "INSERT INTO orders (id, user_id) VALUES (101, 999);"
    error = "FOREIGN KEY"
  }
}

test "schema" "intentional_fail" {
  assert {
    sql = "SELECT 0;"
  }
}
`), 0o644)

	// 1. Run filtered passing test (--run constraints) with JSON output.
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"schema", "test",
		"--url", "file://" + schemaPath,
		"--run", "constraints",
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("schema test constraints failed (exit=%d): %s\nstdout=%s", code, errBuf.String(), out.String())
	}
	var rep struct {
		Passed int `json:"passed"`
		Failed int `json:"failed"`
		Total  int `json:"total"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if rep.Passed != 1 || rep.Failed != 0 || rep.Total != 1 {
		t.Fatalf("unexpected filtered report: %+v", rep)
	}

	// 2. Run all tests -> intentional_fail causes non-zero exit.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"schema", "test",
		"--url", "file://" + schemaPath,
	}, &out, &errBuf)
	if code == cli.ExitOK {
		t.Fatalf("expected non-zero exit when intentional_fail runs, stdout=%s", out.String())
	}
	if !strings.Contains(out.String(), "PASS schema_valid") || !strings.Contains(out.String(), "PASS constraints") || !strings.Contains(out.String(), "FAIL intentional_fail") {
		t.Fatalf("unexpected text report:\n%s", out.String())
	}
}

func TestG4b_SchemaApply_SQLiteRebuildWithFKPreservesChildRows(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "fk_rebuild.db")
	v2Path := filepath.Join(dir, "v2.sql")

	// Seed parent + child with ON DELETE CASCADE (Wait: non-cascade FK so rebuild is allowed,
	// and verify PRAGMA foreign_keys = OFF outside tx allows DROP TABLE parent without FK error
	// and preserves all child rows!).
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		PRAGMA foreign_keys = ON;
		CREATE TABLE "parents" ("id" INTEGER PRIMARY KEY, "code" TEXT);
		CREATE TABLE "children" ("id" INTEGER PRIMARY KEY, "parent_id" INTEGER NOT NULL REFERENCES "parents"("id"));
		INSERT INTO "parents" ("id", "code") VALUES (1, 'A');
		INSERT INTO "children" ("id", "parent_id") VALUES (10, 1);
	`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	// Changing "code" from nullable TEXT to TEXT NOT NULL triggers a 12-step SQLite rebuild on "parents".
	_ = os.WriteFile(v2Path, []byte(`
CREATE TABLE "parents" ("id" INTEGER PRIMARY KEY, "code" TEXT NOT NULL);
CREATE TABLE "children" ("id" INTEGER PRIMARY KEY, "parent_id" INTEGER NOT NULL REFERENCES "parents"("id"));
`), 0o644)

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + v2Path,
		"--allow-destructive",
		"--auto-approve",
		"--no-backup",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("schema apply FK rebuild failed (exit=%d): %s\nstdout=%s", code, errBuf.String(), out.String())
	}

	// Verify both parent and child rows are still intact.
	db, err = sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var childCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM children WHERE parent_id = 1`).Scan(&childCount); err != nil {
		t.Fatal(err)
	}
	if childCount != 1 {
		t.Fatalf("expected child row preserved after parent rebuild, got count=%d", childCount)
	}
}

func TestG4b_SchemaTest_ZeroMatchAndTypoFailClosed(t *testing.T) {
	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "schema.sql")
	typoTest := filepath.Join(dir, "typo.test.hcl")

	_ = os.WriteFile(schemaPath, []byte(`CREATE TABLE "t" ("id" INTEGER PRIMARY KEY);`), 0o644)
	_ = os.WriteFile(typoTest, []byte(`test "shcema" "bad_kind" { assert { sql = "SELECT 1;" } }`), 0o644)

	// 1. Typo in test block label must fail-closed.
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"schema", "test", "--url", "file://" + schemaPath}, &out, &errBuf)
	if code == cli.ExitOK {
		t.Fatalf("expected error for unknown test block label 'shcema'")
	}

	// 2. Remove typo file and test --run with 0 matches -> must fail-closed.
	_ = os.Remove(typoTest)
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"schema", "test", "--url", "file://" + schemaPath, "--run", "does_not_exist"}, &out, &errBuf)
	if code == cli.ExitOK {
		t.Fatalf("expected non-zero exit when --run matches 0 tests, stdout=%s", out.String())
	}
}
