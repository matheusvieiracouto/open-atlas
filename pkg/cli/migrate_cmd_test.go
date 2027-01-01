package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrateDiff_Hash_Validate_EndToEnd(t *testing.T) {
	tmp := t.TempDir()
	migDir := filepath.Join(tmp, "migrations")
	schemaPath := filepath.Join(tmp, "schema.hcl")

	// Step 1: Initial schema
	schemaV1 := `
schema "main" {}

table "users" {
  schema = schema.main
  column "id" {
    type = integer
    null = false
  }
  column "email" {
    type = text
    null = false
  }
  primary_key {
    columns = [column.id]
  }
}
`
	if err := os.WriteFile(schemaPath, []byte(schemaV1), 0o644); err != nil {
		t.Fatalf("write schema v1: %v", err)
	}

	// Dry-run should not create files
	var out, errBuf bytes.Buffer
	code := Run([]string{"migrate", "diff", "initial", "--dir", "file://" + migDir, "--to", "file://" + schemaPath, "--dry-run"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("dry-run failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "CREATE TABLE") {
		t.Fatalf("expected CREATE TABLE in dry-run output, got: %s", out.String())
	}
	if _, err := os.Stat(migDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create migration dir")
	}

	// Real migrate diff
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "diff", "initial", "--dir", "file://" + migDir, "--to", "file://" + schemaPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate diff v1 failed (%d): %s", code, errBuf.String())
	}
	createdV1 := strings.TrimSpace(out.String())
	if !strings.HasSuffix(createdV1, "_initial.sql") {
		t.Fatalf("expected _initial.sql, got: %q", createdV1)
	}
	if _, err := os.Stat(filepath.Join(migDir, "atlas.sum")); err != nil {
		t.Fatalf("atlas.sum not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(migDir, ".gitattributes")); err != nil {
		t.Fatalf(".gitattributes not created: %v", err)
	}

	// Synced run -> no changes
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "diff", "noop", "--dir", "file://" + migDir, "--to", "file://" + schemaPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate diff noop failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "no changes to be made") {
		t.Fatalf("expected synced message, got: %s", out.String())
	}

	// Step 2: Evolve schema with a change requiring SQLite 12-step rebuild (make email nullable + change PK or add CHECK)
	schemaV2 := `
schema "main" {}

table "users" {
  schema = schema.main
  column "id" {
    type = integer
    null = false
  }
  column "email" {
    type = text
    null = true
  }
  primary_key {
    columns = [column.id]
  }
}
`
	if err := os.WriteFile(schemaPath, []byte(schemaV2), 0o644); err != nil {
		t.Fatalf("write schema v2: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "diff", "make_email_nullable", "--dir", "file://" + migDir, "--to", "file://" + schemaPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate diff v2 failed (%d): %s", code, errBuf.String())
	}
	createdV2 := strings.TrimSpace(out.String())
	b2, err := os.ReadFile(createdV2)
	if err != nil {
		t.Fatalf("read v2 migration: %v", err)
	}
	if !strings.HasPrefix(string(b2), "-- atlas:txmode none\n") {
		t.Fatalf("12-step rebuild migration must start with '-- atlas:txmode none', got:\n%s", string(b2))
	}

	// Validate must pass (including replay of both migrations!)
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "validate", "--dir", "file://" + migDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate validate failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "2 files") {
		t.Fatalf("expected 2 files in validate output, got: %s", out.String())
	}

	// Tamper with v1 file -> migrate validate must fail, migrate hash fixes it
	if err := os.WriteFile(createdV1, append([]byte("-- comment\n"), "CREATE TABLE users (id INTEGER NOT NULL PRIMARY KEY, email TEXT NOT NULL);\n"...), 0o644); err != nil {
		t.Fatalf("tamper v1: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "validate", "--dir", "file://" + migDir}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected migrate validate to fail after tampering")
	}

	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "hash", "--dir", "file://" + migDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate hash failed (%d): %s", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "validate", "--dir", "file://" + migDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate validate after hash failed (%d): %s", code, errBuf.String())
	}

	// Reject atlas:// URLs
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "diff", "--dir", "atlas://myorg/mig", "--to", "file://" + schemaPath}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected atlas:// --dir to be rejected")
	}
}

func TestMigrateNew_CLI14(t *testing.T) {
	tmp := t.TempDir()
	migDir := filepath.Join(tmp, "migrations")

	// 1. Create named empty migration in non-existent directory
	var out, errBuf bytes.Buffer
	code := Run([]string{"migrate", "new", "add_audit_log", "--dir", "file://" + migDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate new failed (code=%d): %s", code, errBuf.String())
	}
	createdPath := strings.TrimSpace(out.String())
	if !strings.HasSuffix(createdPath, "_add_audit_log.sql") {
		t.Fatalf("expected *_add_audit_log.sql, got %q", createdPath)
	}
	data, err := os.ReadFile(createdPath)
	if err != nil {
		t.Fatalf("read created migration: %v", err)
	}
	if len(data) != 0 {
		t.Fatalf("expected empty migration file, got %q", string(data))
	}
	sumPath := filepath.Join(migDir, "atlas.sum")
	if _, err := os.Stat(sumPath); err != nil {
		t.Fatalf("expected atlas.sum to be created: %v", err)
	}

	// 2. Create unnamed migration (monotonic version increment)
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "new", "--dir", "file://" + migDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate new (unnamed) failed (code=%d): %s", code, errBuf.String())
	}
	created2 := strings.TrimSpace(out.String())
	if created2 == createdPath || !strings.HasSuffix(created2, ".sql") {
		t.Fatalf("expected distinct .sql path, got %q", created2)
	}

	// 3. migrate validate must pass with both empty files and atlas.sum
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "validate", "--dir", "file://" + migDir, "--dev-url", "sqlite://file?mode=memory"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate validate after migrate new failed (code=%d): %s", code, errBuf.String())
	}

	// 4. Reject creating new migration when atlas.sum is out of sync (corrupted)
	if err := os.WriteFile(createdPath, []byte("SELECT 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "new", "should_fail", "--dir", "file://" + migDir}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected migrate new to fail when atlas.sum is out of sync")
	}

	// 5. Reject extra positional arguments
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "new", "a", "b", "--dir", "file://" + migDir}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected migrate new to reject >1 positional arg")
	}
}
