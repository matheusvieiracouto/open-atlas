package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/migdir"
)

func TestAuditCLI_ShortFlagFromAtlasSchemeRejected(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := Run([]string{"schema", "diff", "-f", "atlas://org/db", "--to", "file://schema.sql"}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected -f atlas:// to be rejected, got code=0")
	}
	if !strings.Contains(strings.ToLower(errBuf.String()), "atlas://") {
		t.Fatalf("expected atlas:// rejection message, got: %s", errBuf.String())
	}
}

func TestAuditCLI_MigrateSetRejectsRevisionsSchemaOnSQLite(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "app.db")
	var out, errBuf bytes.Buffer
	code := Run([]string{"migrate", "set", "--url", "sqlite://" + dbPath, "--revisions-schema", "custom"}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected migrate set --revisions-schema on sqlite to fail")
	}
}

func TestAuditCLI_MigrateImportNumericOrderOverSixDigits(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := filepath.Join(t.TempDir(), "migrations")
	if err := os.WriteFile(filepath.Join(srcDir, "V200000__first.sql"), []byte("CREATE TABLE t1 (id INTEGER PRIMARY KEY);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "V1000000__second.sql"), []byte("CREATE TABLE t2 (id INTEGER PRIMARY KEY);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	code := Run([]string{"migrate", "import", "--from", srcDir, "--dir", "file://" + dstDir, "--dir-format", "flyway"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate import failed (code=%d): %s", code, errBuf.String())
	}
	if compareImportVersions("200000", "1000000") >= 0 {
		t.Fatalf("expected 200000 < 1000000 in numeric version comparison")
	}
}

func TestAuditCLI_MigrateDriftEnvDevURLAndCheckpointReplay(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "app.db")
	migPath := filepath.Join(tmp, "migrations")
	d, err := migdir.Open(migPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.WriteFileAtomic("000001_init.sql", []byte("CREATE TABLE t (id INTEGER PRIMARY KEY);\n")); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteFileAtomic("000002_checkpoint.sql", []byte("-- atlas:checkpoint\nCREATE TABLE t (id INTEGER PRIMARY KEY);\n")); err != nil {
		t.Fatal(err)
	}
	files, err := d.Files()
	if err != nil {
		t.Fatal(err)
	}
	hf, err := migdir.NewHashFile(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.WriteSumFile(hf); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := Run([]string{"migrate", "apply", "--url", "sqlite://" + dbPath, "--dir", "file://" + migPath}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate apply failed: %s", errBuf.String())
	}
	hclPath := filepath.Join(tmp, "atlas.hcl")
	if err := os.WriteFile(hclPath, []byte("env \"local\" {\n  dev = \"sqlite://:memory:\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"migrate", "drift", "-c", "file://" + hclPath, "--env", "local", "--url", "sqlite://" + dbPath, "--dev-url", "env://dev", "--dir", "file://" + migPath}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate drift with env:// dev-url and checkpoint failed: %s", errBuf.String())
	}
}
