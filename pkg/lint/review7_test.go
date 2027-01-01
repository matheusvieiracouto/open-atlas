package lint

import (
	"testing"

	"stratum/pkg/migdir"
)

func TestReview7_SQLiteRebuildSuppressionStrictAndDialectScoped(t *testing.T) {
	// Without INSERT INTO __new_users ... SELECT ... FROM users, DROP TABLE users MUST still emit DS102.
	noCopy := &migdir.File{
		Name: "20260101000000_no_copy.sql",
		Bytes: []byte(`
CREATE TABLE __new_users (id INTEGER PRIMARY KEY);
DROP TABLE users;
ALTER TABLE __new_users RENAME TO users;
`),
	}
	rep, err := AnalyzeFiles([]*migdir.File{noCopy}, Options{Dialect: "sqlite", DestructiveError: true})
	if err != nil {
		t.Fatalf("AnalyzeFiles sqlite no-copy: %v", err)
	}
	if rep.ErrorCount == 0 {
		t.Fatalf("expected DS102 when SQLite rebuild omits INSERT INTO __new_users SELECT FROM users")
	}

	// Even WITH INSERT SELECT, PostgreSQL must NOT suppress DS102.
	withCopy := &migdir.File{
		Name: "20260101000001_with_copy.sql",
		Bytes: []byte(`
CREATE TABLE __new_users (id INT PRIMARY KEY);
INSERT INTO __new_users (id) SELECT id FROM users;
DROP TABLE users;
ALTER TABLE __new_users RENAME TO users;
`),
	}
	repPG, err := AnalyzeFiles([]*migdir.File{withCopy}, Options{Dialect: "postgres", DestructiveError: true})
	if err != nil {
		t.Fatalf("AnalyzeFiles postgres: %v", err)
	}
	foundDS102 := false
	for _, f := range repPG.Files {
		for _, d := range f.Diagnostics {
			if d.Code == "DS102" {
				foundDS102 = true
			}
		}
	}
	if !foundDS102 {
		t.Fatalf("expected DS102 to remain active on PostgreSQL for DROP TABLE users")
	}

	// On SQLite WITH full 4-stage copy sequence, DS102 is suppressed.
	repSQLite, err := AnalyzeFiles([]*migdir.File{withCopy}, Options{Dialect: "sqlite", DestructiveError: true})
	if err != nil {
		t.Fatalf("AnalyzeFiles sqlite full rebuild: %v", err)
	}
	if repSQLite.ErrorCount != 0 {
		t.Fatalf("expected 0 errors on valid 4-stage SQLite rebuild, got %d (%+v)", repSQLite.ErrorCount, repSQLite.Files)
	}
}

func TestReview7_DropForeignAndCheckNotFlaggedAsDS103(t *testing.T) {
	f := &migdir.File{
		Name:  "20260101000002_alter.sql",
		Bytes: []byte("ALTER TABLE orders DROP FOREIGN KEY fk_user;\nALTER TABLE orders DROP CHECK chk_amt;\n"),
	}
	rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "sqlite", DestructiveError: true})
	if err != nil {
		t.Fatalf("AnalyzeFiles: %v", err)
	}
	if rep.ErrorCount != 0 {
		t.Fatalf("expected 0 DS103 errors for DROP FOREIGN KEY / DROP CHECK, got %+v", rep.Files)
	}
}
