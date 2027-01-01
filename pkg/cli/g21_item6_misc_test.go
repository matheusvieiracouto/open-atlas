package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestG21_Item6_CaseOnlyRenameAndExternalSchemaProcessGroupTimeout(t *testing.T) {
	tmp := t.TempDir()

	t.Run("case_only_table_and_column_rename_produces_zero_changes_in_sqlite", func(t *testing.T) {
		dbPath := filepath.Join(tmp, "case.db")
		createSQLiteDB(t, dbPath,
			`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);`,
			`INSERT INTO users (id, email) VALUES (1, 'a@b.com');`,
		)
		desiredHCL := filepath.Join(tmp, "Users.hcl")
		if err := os.WriteFile(desiredHCL, []byte(`
schema "main" {}
table "Users" {
  schema = schema.main
  column "ID" {
    null = true
    type = integer
  }
  column "Email" {
    null = false
    type = text
  }
  primary_key {
    columns = [column.ID]
  }
}
`), 0o600); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runStratum(t, tmp, "schema", "diff", "--from", "sqlite://"+dbPath, "--to", "file://"+desiredHCL)
		if code != 0 {
			t.Fatalf("schema diff failed (exit=%d): stderr=%s", code, stderr)
		}
		if strings.Contains(stdout, "DROP TABLE") || strings.Contains(stdout, "CREATE TABLE") {
			t.Fatalf("case-only rename generated destructive CREATE/DROP:\n%s", stdout)
		}
		if !strings.Contains(stdout, "Schemas are synced") {
			t.Fatalf("expected 0 changes for SQLite case-only rename, got:\n%s", stdout)
		}
	})

	t.Run("external_schema_timeout_kills_grandchild_process_group_promptly", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("SKIP-WIN-POSIX-MODE: unix sh grandchild test")
		}
		atlasHCL := filepath.Join(tmp, "atlas_timeout.hcl")
		// Spawns a background grandchild (sleep 30) inheriting stdout/stderr pipes, then waits.
		if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
data "external_schema" "hang" {
  program = ["sh", "-c", "sleep 30 & wait"]
  timeout = "500ms"
}
env "local" {
  src = data.external_schema.hang.url
}
`)), 0o600); err != nil {
			t.Fatal(err)
		}

		start := time.Now()
		code, _, stderr := runStratum(t, tmp, "schema", "inspect", "--config", "file://"+atlasHCL, "--env", "local", "-u", "external://hang")
		elapsed := time.Since(start)
		if code == 0 {
			t.Fatalf("expected timeout error, got exit 0")
		}
		if elapsed > 4*time.Second {
			t.Fatalf("external_schema timeout hung waiting for grandchild: took %s (stderr=%s)", elapsed, stderr)
		}
		if !strings.Contains(strings.ToLower(stderr), "timeout") {
			t.Fatalf("expected timeout error message, got stderr=%q", stderr)
		}
	})
}
