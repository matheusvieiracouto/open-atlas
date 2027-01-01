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

	_ "modernc.org/sqlite"
)

func seedMigDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "migrations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, sqlText := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(sqlText), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ld, err := migdir.Open("file://" + dir)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := ld.Files()
	if err != nil {
		t.Fatal(err)
	}
	hf, err := migdir.NewHashFile(fs)
	if err != nil {
		t.Fatal(err)
	}
	if err := ld.WriteSumFile(hf); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestG4b_MigrateDown_DryRun_ApprovalGuard_Revert_And_RevisionsCleanup(t *testing.T) {
	migPath := seedMigDir(t, map[string]string{
		"20260101000001_init.sql":  `CREATE TABLE "users" ("id" INTEGER PRIMARY KEY, "email" TEXT NOT NULL);`,
		"20260101000002_posts.sql": `CREATE TABLE "posts" ("id" INTEGER PRIMARY KEY, "title" TEXT NOT NULL);`,
	})
	dbPath := filepath.Join(t.TempDir(), "app.db")

	// Apply both migrations first.
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"migrate", "apply",
		"--url", "sqlite://" + dbPath,
		"--dir", "file://" + migPath,
		"--no-backup",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate apply failed (exit=%d): %s", code, errBuf.String())
	}

	// 1. migrate down without --auto-approve fails with ExitSafetyBlock (4).
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "down", "1",
		"--url", "sqlite://" + dbPath,
		"--dir", "file://" + migPath,
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock without --auto-approve, got %d stderr=%s", code, errBuf.String())
	}

	// 2. Dry-run previews DROP TABLE "posts" without mutating DB.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "down", "1",
		"--url", "sqlite://" + dbPath,
		"--dir", "file://" + migPath,
		"--dry-run",
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate down --dry-run failed (exit=%d): %s", code, errBuf.String())
	}
	var dryRep struct {
		DryRun     bool     `json:"dry_run"`
		Reverted   []string `json:"reverted"`
		Current    string   `json:"current"`
		Statements []string `json:"statements"`
	}
	if err := json.Unmarshal(out.Bytes(), &dryRep); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if !dryRep.DryRun || len(dryRep.Reverted) != 1 || dryRep.Reverted[0] != "20260101000002" || dryRep.Current != "20260101000001" {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}

	// 3. Revert 1 revision with --auto-approve creates backup, drops posts, updates atlas_schema_revisions.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "down", "1",
		"--url", "sqlite://" + dbPath,
		"--dir", "file://" + migPath,
		"--auto-approve",
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate down --auto-approve failed (exit=%d): %s", code, errBuf.String())
	}
	var rep struct {
		BackupPath string   `json:"backup_path"`
		Reverted   []string `json:"reverted"`
		Current    string   `json:"current"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if rep.BackupPath == "" || rep.Current != "20260101000001" {
		t.Fatalf("unexpected down report: %+v", rep)
	}
	if _, err := os.Stat(rep.BackupPath); err != nil {
		t.Fatalf("expected backup file at %s: %v", rep.BackupPath, err)
	}

	// Verify posts is gone and users still exists.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var postsCnt, usersCnt int
	_ = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='posts'`).Scan(&postsCnt)
	_ = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='users'`).Scan(&usersCnt)
	_ = db.Close()
	if postsCnt != 0 || usersCnt != 1 {
		t.Fatalf("expected posts=0 users=1 after down, got posts=%d users=%d", postsCnt, usersCnt)
	}

	// Verify migrate status now shows 20260101000002 as pending again.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "status",
		"--url", "sqlite://" + dbPath,
		"--dir", "file://" + migPath,
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate status failed: %s", errBuf.String())
	}
	var st struct {
		Applied []string `json:"applied"`
		Pending []string `json:"pending"`
	}
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Applied) != 1 || len(st.Pending) != 1 || st.Pending[0] != "20260101000002" {
		t.Fatalf("unexpected status after down: %+v", st)
	}
}

func TestG4b_MigrateCheckpoint_ConsolidatesAndUpdatesSum(t *testing.T) {
	migPath := seedMigDir(t, map[string]string{
		"20260101000001_init.sql":    `CREATE TABLE "users" ("id" INTEGER PRIMARY KEY, "email" TEXT NOT NULL);`,
		"20260101000002_add_bio.sql": `ALTER TABLE "users" ADD COLUMN "bio" TEXT;`,
	})

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"migrate", "checkpoint",
		"--dir", "file://" + migPath,
		"--tag", "v1_base",
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate checkpoint failed (exit=%d): %s", code, errBuf.String())
	}
	var rep struct {
		File string `json:"file"`
		Path string `json:"path"`
		Sum  string `json:"sum"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if !strings.HasSuffix(rep.File, "_v1_base.sql") || rep.Sum == "" {
		t.Fatalf("unexpected checkpoint report: %+v", rep)
	}
	raw, err := os.ReadFile(rep.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), "-- atlas:checkpoint\n") || !strings.Contains(string(raw), `"bio"`) {
		t.Fatalf("unexpected checkpoint SQL:\n%s", string(raw))
	}
	// Verify atlas.sum validates cleanly.
	ld, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := migdir.ValidateSum(ld); err != nil {
		t.Fatalf("atlas.sum invalid after checkpoint: %v", err)
	}
}

func TestG4b_MigrateRebase_RenamesAndRecalculatesSum(t *testing.T) {
	migPath := seedMigDir(t, map[string]string{
		"20260101000001_alpha.sql": `CREATE TABLE "a" ("id" INTEGER PRIMARY KEY);`,
		"20260101000002_beta.sql":  `CREATE TABLE "b" ("id" INTEGER PRIMARY KEY);`,
	})

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"migrate", "rebase", "20260101000001",
		"--dir", "file://" + migPath,
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate rebase failed (exit=%d): %s", code, errBuf.String())
	}
	var rep struct {
		Rebased []struct {
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"rebased"`
		Sum string `json:"sum"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Rebased) != 1 || rep.Rebased[0].From != "20260101000001_alpha.sql" || !strings.HasSuffix(rep.Rebased[0].To, "_alpha.sql") {
		t.Fatalf("unexpected rebase report: %+v", rep)
	}
	if rep.Rebased[0].To <= "20260101000002_beta.sql" {
		t.Fatalf("expected rebased version > 20260101000002, got %s", rep.Rebased[0].To)
	}
	// Verify migrate validate succeeds.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "validate", "--dir", "file://" + migPath}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate validate after rebase failed: %s", errBuf.String())
	}
}

func TestG4b_MigrateEdit_EditorAndSumRecalculation(t *testing.T) {
	migPath := seedMigDir(t, map[string]string{
		"20260101000001_init.sql": `CREATE TABLE "users" ("id" INTEGER PRIMARY KEY);`,
	})
	editorScript := filepath.Join(t.TempDir(), "fake_editor.sh")
	_ = os.WriteFile(editorScript, []byte("#!/bin/sh\necho 'CREATE TABLE \"extra\" (\"id\" INTEGER PRIMARY KEY);' >> \"$1\"\n"), 0o755)
	t.Setenv("EDITOR", editorScript)

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"migrate", "edit", "20260101000001",
		"--dir", "file://" + migPath,
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate edit failed (exit=%d): %s", code, errBuf.String())
	}

	raw, err := os.ReadFile(filepath.Join(migPath, "20260101000001_init.sql"))
	if err != nil || !strings.Contains(string(raw), `"extra"`) {
		t.Fatalf("expected edited migration to contain extra table, got: %s (err=%v)", string(raw), err)
	}
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "validate", "--dir", "file://" + migPath}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate validate after edit failed: %s", errBuf.String())
	}
}

func TestG4b_MigrateRm_BlocksApplied_RemovesUnapplied_And_UpdatesSum(t *testing.T) {
	migPath := seedMigDir(t, map[string]string{
		"20260101000001_init.sql":  `CREATE TABLE "users" ("id" INTEGER PRIMARY KEY);`,
		"20260101000002_draft.sql": `CREATE TABLE "drafts" ("id" INTEGER PRIMARY KEY);`,
	})
	dbPath := filepath.Join(t.TempDir(), "app.db")

	// Apply ONLY the first migration.
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"migrate", "apply", "1",
		"--url", "sqlite://" + dbPath,
		"--dir", "file://" + migPath,
		"--no-backup",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate apply 1 failed: %s", errBuf.String())
	}

	// 1. Removing already-applied v1 must be blocked with ExitSafetyBlock (4).
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "rm", "20260101000001",
		"--dir", "file://" + migPath,
		"--url", "sqlite://" + dbPath,
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock removing applied migration, got %d stderr=%s", code, errBuf.String())
	}

	// 2. Removing unapplied v2 succeeds and updates atlas.sum.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "rm", "20260101000002",
		"--dir", "file://" + migPath,
		"--url", "sqlite://" + dbPath,
		"--format", "json",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate rm unapplied failed (exit=%d): %s", code, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(migPath, "20260101000002_draft.sql")); !os.IsNotExist(err) {
		t.Fatalf("expected 20260101000002_draft.sql to be removed")
	}
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "validate", "--dir", "file://" + migPath}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate validate after rm failed: %s", errBuf.String())
	}
}

func TestG4b_CustomHCLLintRules_LNT09_ErrorWarningAndNolint(t *testing.T) {
	migPath := seedMigDir(t, map[string]string{
		"20260101000001_bad.sql": `CREATE VIEW "v_all" AS SELECT * FROM "users";`,
	})
	cfgPath := filepath.Join(t.TempDir(), "atlas.hcl")
	_ = os.WriteFile(cfgPath, []byte(`
lint {
  rule "CUST01" {
    description = "Disallow SELECT * in views/migrations"
    match       = "(?i)\\bSELECT\\s+\\*"
    message     = "Avoid SELECT * in migrations"
    severity    = "error"
  }
}

env "local" {
  migration {
    dir = "file://`+migPath+`"
  }
}
`), 0o644)

	// 1. Custom rule CUST01 triggers ExitLintError (2).
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"migrate", "lint",
		"--config", "file://" + cfgPath,
		"--env", "local",
		"--format", "json",
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitLintError {
		t.Fatalf("expected ExitLintError (2) from custom rule CUST01, got %d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), `"CUST01"`) || !strings.Contains(out.String(), "Avoid SELECT * in migrations") {
		t.Fatalf("expected CUST01 diagnostic in output:\n%s", out.String())
	}

	// 2. Suppressing CUST01 with -- atlas:nolint CUST01 passes cleanly!
	migPath2 := seedMigDir(t, map[string]string{
		"20260101000001_ok.sql": "-- atlas:nolint CUST01\nCREATE VIEW \"v_all\" AS SELECT * FROM \"users\";",
	})
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "lint",
		"--config", "file://" + cfgPath,
		"--dir", "file://" + migPath2,
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("expected ExitOK when CUST01 is suppressed via nolint, got %d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
}

func TestG4b_CodeReviewFixes_SecondCheckpoint_EditMIG15Rollback_And_InvalidRegex(t *testing.T) {
	// 1. Running migrate checkpoint twice succeeds (EffectiveReplayFiles starts at latest checkpoint).
	migPath := seedMigDir(t, map[string]string{
		"20260101000001_init.sql": `CREATE TABLE "users" ("id" INTEGER PRIMARY KEY);`,
	})
	var out, errBuf bytes.Buffer
	if code := cli.Run([]string{"migrate", "checkpoint", "--dir", "file://" + migPath, "--tag", "cp1"}, &out, &errBuf); code != cli.ExitOK {
		t.Fatalf("first checkpoint failed: %s", errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "checkpoint", "--dir", "file://" + migPath, "--tag", "cp2"}, &out, &errBuf); code != cli.ExitOK {
		t.Fatalf("second checkpoint failed (EffectiveReplayFiles bug): %s", errBuf.String())
	}

	// 2. migrate edit inserting manual BEGIN/COMMIT fails MIG-15 and restores original file.
	migPath2 := seedMigDir(t, map[string]string{
		"20260101000001_init.sql": `CREATE TABLE "users" ("id" INTEGER PRIMARY KEY);`,
	})
	badEditor := filepath.Join(t.TempDir(), "bad_editor.sh")
	_ = os.WriteFile(badEditor, []byte("#!/bin/sh\necho 'BEGIN; CREATE TABLE x(id INT); COMMIT;' > \"$1\"\n"), 0o755)
	t.Setenv("EDITOR", badEditor)

	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "edit", "20260101000001", "--dir", "file://" + migPath2}, &out, &errBuf); code == cli.ExitOK {
		t.Fatalf("expected MIG-15 error from migrate edit with manual BEGIN/COMMIT")
	}
	restored, err := os.ReadFile(filepath.Join(migPath2, "20260101000001_init.sql"))
	if err != nil || !strings.Contains(string(restored), `"users"`) || strings.Contains(string(restored), "BEGIN") {
		t.Fatalf("expected original file restored after MIG-15 failure, got: %s", string(restored))
	}

	// 3. Invalid regex in atlas.hcl lint.rule fails fast during config load.
	badCfg := filepath.Join(t.TempDir(), "atlas.hcl")
	_ = os.WriteFile(badCfg, []byte(`
lint {
  rule "BADRE" {
    match = "[unclosed"
  }
}
`), 0o644)
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "lint", "--config", "file://" + badCfg, "--dir", "file://" + migPath2}, &out, &errBuf); code == cli.ExitOK {
		t.Fatalf("expected config load failure for invalid regex in lint.rule")
	}
}
