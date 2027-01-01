package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestAuditR1_CLIHardening(t *testing.T) {
	tmp := t.TempDir()
	dbA := filepath.Join(tmp, "a.db")
	dbB := filepath.Join(tmp, "b.db")
	for _, p := range []string{dbA, dbB} {
		db, err := sql.Open("sqlite", p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT);`); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}

	// 1. --config without command rejects cloud block and unknown fields via config.Load
	badCfg := filepath.Join(tmp, "bad.hcl")
	if err := os.WriteFile(badCfg, []byte(`cloud { token = "x" }`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := Run([]string{"--config", badCfg}, &out, &errBuf); code != ExitError {
		t.Fatalf("expected exit 1 for cloud block without command, got %d (stderr=%s)", code, errBuf.String())
	}

	// 2. schema inspect with --dev-url pointing to same DB must fail with safety block
	out.Reset()
	errBuf.Reset()
	code := Run([]string{"schema", "inspect", "--url", "sqlite://" + dbA, "--dev-url", "sqlite://" + dbA, "--detailed-exit-codes"}, &out, &errBuf)
	if code != ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock (4) for dev==target on schema inspect, got %d (stderr=%s)", code, errBuf.String())
	}

	// 3. schema diff --format json when synced emits valid JSON
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"schema", "diff", "--from", "sqlite://" + dbA, "--to", "sqlite://" + dbB, "--format", "json"}, &out, &errBuf)
	if code != ExitOK {
		t.Fatalf("expected ExitOK for synced json diff, got %d (stderr=%s)", code, errBuf.String())
	}
	var parsed map[string]any
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("synced --format json must output valid JSON, got %q: %v", out.String(), err)
	}

	// 4. schema diff --detailed-exit-codes returns ExitDrift (3) when drift exists
	sqlB := filepath.Join(tmp, "to.sql")
	if err := os.WriteFile(sqlB, []byte(`CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT, extra INTEGER);`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"schema", "diff", "--from", "sqlite://" + dbA, "--to", "file://" + sqlB, "--detailed-exit-codes"}, &out, &errBuf)
	if code != ExitDrift {
		t.Fatalf("expected ExitDrift (3), got %d (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "ALTER TABLE") {
		t.Fatalf("expected diff SQL on stdout, got %q", out.String())
	}

	// 5. Invalid glob in --exclude rejected upfront
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"schema", "inspect", "--url", "sqlite://" + dbA, "--exclude", "[invalid"}, &out, &errBuf)
	if code != ExitError || !strings.Contains(errBuf.String(), "glob") {
		t.Fatalf("expected glob error, code=%d stderr=%q", code, errBuf.String())
	}

	// 6. Write-only flag --no-backup rejected on schema inspect
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"schema", "inspect", "--url", "sqlite://" + dbA, "--no-backup"}, &out, &errBuf)
	if code != ExitError {
		t.Fatalf("expected write-only flag rejection on schema inspect, got %d", code)
	}

	// 7. -u --help must NOT trigger help (treats --help as value of -u)
	if hasFlag([]string{"schema", "inspect", "-u", "--help"}, "--help") {
		t.Fatalf("hasFlag must not match flag value '--help' after '-u'")
	}
}
