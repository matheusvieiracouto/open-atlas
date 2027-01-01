package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/cli"
	"stratum/pkg/migdir"
)

// TestMigrateApply_AllowAttach_CLI20L proves that SQLite ATTACH DATABASE is blocked by
// default during `migrate apply` (SQL-10) and permitted when `--allow-attach` is passed (CLI-20L),
// and also verifies automatic pre-migration VACUUM INTO backup vs `--no-backup` (SQL-07).
func TestMigrateApply_AllowAttach_CLI20L(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "main.db")
	extPath := filepath.Join(tmp, "ext.db")
	migPath := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	migSQL := fmt.Sprintf("ATTACH DATABASE '%s' AS ext;\nCREATE TABLE main.attach_ok (id INTEGER PRIMARY KEY);\n", filepath.ToSlash(extPath))
	if err := dir.WriteMigrationAndSum("20260101000001_attach.sql", []byte(migSQL)); err != nil {
		t.Fatal(err)
	}

	// 1. Without --allow-attach, migrate apply MUST fail with SQLite authorizer denial ('not authorized')
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"migrate", "apply",
		"-u", "sqlite://" + dbPath,
		"--dir", "file://" + migPath,
		"--tx-mode", "none",
	}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected migrate apply without --allow-attach to fail on ATTACH DATABASE (stdout=%s)", out.String())
	}
	if !strings.Contains(strings.ToLower(errBuf.String()), "not authorized") {
		t.Fatalf("expected 'not authorized' in stderr, got: %s", errBuf.String())
	}

	// 2. With --allow-attach and default backup enabled, migrate apply succeeds AND creates a verified backup
	dbPath2 := filepath.Join(tmp, "main_allow.db")
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "apply",
		"-u", "sqlite://" + dbPath2,
		"--dir", "file://" + migPath,
		"--tx-mode", "none",
		"--allow-attach",
		"--format", "json",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected migrate apply with --allow-attach to succeed, got code=%d (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
	var rep struct {
		BackupPath string   `json:"backup_path"`
		Applied    []string `json:"applied"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal apply json: %v\n%s", err, out.String())
	}
	if rep.BackupPath == "" {
		t.Fatalf("expected automatic pre-migration backup_path when --no-backup is not set")
	}
	if _, err := os.Stat(rep.BackupPath); err != nil {
		t.Fatalf("expected backup file %q to exist on disk: %v", rep.BackupPath, err)
	}

	// 3. With --no-backup, no backup is created and backup_path is empty
	dbPath3 := filepath.Join(tmp, "main_nobak.db")
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "apply",
		"-u", "sqlite://" + dbPath3,
		"--dir", "file://" + migPath,
		"--tx-mode", "none",
		"--allow-attach",
		"--no-backup",
		"--format", "json",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected migrate apply with --no-backup to succeed, got code=%d (stderr=%s)", code, errBuf.String())
	}
	var repNoBak struct {
		BackupPath string `json:"backup_path"`
	}
	if err := json.Unmarshal(out.Bytes(), &repNoBak); err != nil {
		t.Fatalf("unmarshal no-backup json: %v", err)
	}
	if repNoBak.BackupPath != "" {
		t.Fatalf("expected empty backup_path with --no-backup, got %q", repNoBak.BackupPath)
	}
}
