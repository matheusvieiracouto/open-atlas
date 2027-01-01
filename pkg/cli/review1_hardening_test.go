package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReview1_CLI_SchemaApplyAcceptsBarePlanHash(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.db")
	schemaPath := filepath.Join(dir, "schema.sql")
	if err := os.WriteFile(schemaPath, []byte("CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var dryOut, dryErr bytes.Buffer
	code := Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + schemaPath,
		"--dry-run",
		"--no-backup",
	}, &dryOut, &dryErr)
	if code != 0 {
		t.Fatalf("dry-run failed (%d): %s", code, dryErr.String())
	}
	outStr := dryOut.String()
	idx := strings.Index(outStr, "plan_hash=")
	if idx < 0 {
		t.Fatalf("plan_hash not found in dry-run output: %s", outStr)
	}
	rest := outStr[idx+len("plan_hash="):]
	end := strings.IndexAny(rest, ")\n ")
	if end > 0 {
		rest = rest[:end]
	}
	bareHex := strings.TrimPrefix(rest, "sha256:")
	if bareHex == rest || len(bareHex) != 64 {
		t.Fatalf("unexpected plan_hash format: %q", rest)
	}

	var applyOut, applyErr bytes.Buffer
	code = Run([]string{
		"schema", "apply",
		"--url", "sqlite://" + dbPath,
		"--to", "file://" + schemaPath,
		"--auto-approve",
		"--no-backup",
		"--expect-plan-hash", bareHex,
	}, &applyOut, &applyErr)
	if code != 0 {
		t.Fatalf("schema apply with bare hex --expect-plan-hash failed (%d): %s", code, applyErr.String())
	}
}
