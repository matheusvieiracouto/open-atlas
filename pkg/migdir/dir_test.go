package migdir

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHashFile_RoundTrip_And_IgnoreDirective(t *testing.T) {
	files := []*File{
		{Name: "20260101000001_init.sql", Bytes: []byte("CREATE TABLE users (id INTEGER PRIMARY KEY);\n")},
		{Name: "20260101000002_ignored.sql", Bytes: []byte("-- atlas:sum ignore\nCREATE TABLE temp_notes (id INT);\n")},
		{Name: "20260101000003_posts.sql", Bytes: []byte("CREATE TABLE posts (id INTEGER PRIMARY KEY, user_id INTEGER);\n")},
	}
	hf, err := NewHashFile(files)
	if err != nil {
		t.Fatalf("NewHashFile: %v", err)
	}
	if len(hf) != 2 {
		t.Fatalf("expected 2 entries (ignored omitted), got %d", len(hf))
	}
	if hf[0].N != "20260101000001_init.sql" || hf[1].N != "20260101000003_posts.sql" {
		t.Fatalf("unexpected entry names: %+v", hf)
	}
	raw, err := hf.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText: %v", err)
	}
	var parsed HashFile
	if err := parsed.UnmarshalText(raw); err != nil {
		t.Fatalf("UnmarshalText: %v", err)
	}
	if !hashFilesEqual(hf, parsed) {
		t.Fatalf("roundtrip mismatch: %+v vs %+v", hf, parsed)
	}
}

func TestValidateSum_CRLFDiagnostic_And_MergeConflict(t *testing.T) {
	tmp := t.TempDir()
	dir, err := Open(tmp)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	contentLF := []byte("CREATE TABLE users (\n  id INTEGER PRIMARY KEY\n);\n")
	if err := dir.WriteMigrationAndSum("20260101000001_init.sql", contentLF); err != nil {
		t.Fatalf("WriteMigrationAndSum: %v", err)
	}
	if err := ValidateSum(dir); err != nil {
		t.Fatalf("expected valid sum, got %v", err)
	}

	// Rewrite file with CRLF -> must trigger specific CRLF diagnostic
	contentCRLF := []byte("CREATE TABLE users (\r\n  id INTEGER PRIMARY KEY\r\n);\r\n")
	if err := os.WriteFile(filepath.Join(tmp, "20260101000001_init.sql"), contentCRLF, 0o644); err != nil {
		t.Fatalf("write crlf: %v", err)
	}
	err = ValidateSum(dir)
	if !errors.Is(err, ErrChecksumMismatch) || !strings.Contains(err.Error(), "CRLF") {
		t.Fatalf("expected CRLF checksum mismatch diagnostic, got: %v", err)
	}

	// Merge conflict in atlas.sum -> must trigger ErrMergeConflict
	conflict := "h1:abc\n<<<<<<< HEAD\n20260101000001_init.sql h1:aaa\n=======\n20260101000001_init.sql h1:bbb\n>>>>>>> branch\n"
	if err := os.WriteFile(filepath.Join(tmp, HashFileName), []byte(conflict), 0o644); err != nil {
		t.Fatalf("write conflict: %v", err)
	}
	err = ValidateSum(dir)
	if !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict, got: %v", err)
	}
}

func TestSplitStatements_TriggerAndDelimiter(t *testing.T) {
	trigSQL := `
CREATE TABLE audit (id INTEGER PRIMARY KEY, msg TEXT);
CREATE TRIGGER trg_audit AFTER INSERT ON audit
BEGIN
  INSERT INTO audit(msg) VALUES (CASE WHEN NEW.msg = '' THEN 'empty' ELSE 'ok' END);
  UPDATE audit SET msg = 'done' WHERE id = NEW.id;
END;
CREATE INDEX idx_audit ON audit(msg);
`
	f := &File{Name: "001_trig.sql", Bytes: []byte(trigSQL)}
	stmts, err := SplitStatements(f, "sqlite")
	if err != nil {
		t.Fatalf("SplitStatements: %v", err)
	}
	if len(stmts) != 3 {
		t.Fatalf("expected 3 statements (table, trigger, index), got %d: %+v", len(stmts), stmts)
	}
	if !strings.Contains(stmts[1].Text, "CREATE TRIGGER") || !strings.HasSuffix(strings.TrimSpace(stmts[1].Text), "END") {
		t.Fatalf("trigger statement broken: %q", stmts[1].Text)
	}

	delimSQL := "-- atlas:delimiter ;;\nCREATE TABLE a (id INT);;\nCREATE TABLE b (id INT);;\n"
	f2 := &File{Name: "002_delim.sql", Bytes: []byte(delimSQL)}
	stmts2, err := SplitStatements(f2, "sqlite")
	if err != nil {
		t.Fatalf("SplitStatements delim: %v", err)
	}
	if len(stmts2) != 2 {
		t.Fatalf("expected 2 statements with custom delimiter, got %d", len(stmts2))
	}
}

func TestValidateDir_MIG15(t *testing.T) {
	tmp := t.TempDir()
	dir, _ := Open(tmp)
	if err := dir.WriteMigrationAndSum("20260101000001_tx.sql", []byte("BEGIN;\nCREATE TABLE t (id INT);\nCOMMIT;\n")); err != nil {
		t.Fatalf("WriteMigrationAndSum: %v", err)
	}
	_, err := ValidateDir(dir, "sqlite")
	if err == nil || !strings.Contains(err.Error(), "MIG-15") {
		t.Fatalf("expected MIG-15 error, got: %v", err)
	}

	// With -- atlas:txmode none, manual transaction is allowed
	tmp2 := t.TempDir()
	dir2, _ := Open(tmp2)
	if err := dir2.WriteMigrationAndSum("20260101000001_tx.sql", []byte("-- atlas:txmode none\n\nBEGIN;\nCREATE TABLE t (id INT);\nCOMMIT;\n")); err != nil {
		t.Fatalf("WriteMigrationAndSum: %v", err)
	}
	rep, err := ValidateDir(dir2, "sqlite")
	if err != nil {
		t.Fatalf("expected valid with txmode none, got: %v", err)
	}
	if rep.FileCount != 1 || rep.StmtCount != 3 {
		t.Fatalf("unexpected report: %+v", rep)
	}
}

func TestNextVersion_Monotonic_And_SanitizeName(t *testing.T) {
	tmp := t.TempDir()
	dir, _ := Open(tmp)
	fixed := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	v1, err := dir.NextVersion(fixed)
	if err != nil || v1 != "20261229120000" {
		t.Fatalf("v1=%q err=%v", v1, err)
	}
	if err := dir.WriteMigrationAndSum(v1+"_init.sql", []byte("CREATE TABLE t (id INT);\n")); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	// Same timestamp must advance by +1 second
	v2, err := dir.NextVersion(fixed)
	if err != nil || v2 != "20261229120001" {
		t.Fatalf("v2=%q err=%v (expected 20261229120001)", v2, err)
	}

	if _, err := SanitizeName("../evil"); err == nil {
		t.Fatal("expected error for path traversal name")
	}
	if got, err := SanitizeName("add_users_table"); err != nil || got != "add_users_table" {
		t.Fatalf("SanitizeName valid failed: got=%q err=%v", got, err)
	}
}
