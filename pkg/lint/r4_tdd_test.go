package lint

import (
	"testing"

	"stratum/pkg/migdir"
)

func TestR4_AlterTableIfExistsOnly(t *testing.T) {
	sql := "ALTER TABLE IF EXISTS ONLY users DROP COLUMN email;\n" +
		"ALTER TABLE IF EXISTS ONLY users ADD COLUMN age INT NOT NULL;\n"
	f := &migdir.File{Name: "20260101000000_alter_if_exists_only.sql", Bytes: []byte(sql)}
	rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "postgres"})
	if err != nil {
		t.Fatalf("AnalyzeFiles failed: %v", err)
	}
	codes := map[string]bool{}
	for _, d := range rep.Files[0].Diagnostics {
		codes[d.Code] = true
	}
	if !codes["DS103"] {
		t.Errorf("expected DS103 for ALTER TABLE IF EXISTS ONLY DROP COLUMN, got %+v", rep.Files[0].Diagnostics)
	}
	if !codes["DD101"] {
		t.Errorf("expected DD101 for ALTER TABLE IF EXISTS ONLY ADD COLUMN NOT NULL, got %+v", rep.Files[0].Diagnostics)
	}
}

func TestR4_SQLiteRebuildPlusExtraDrop(t *testing.T) {
	sql := "CREATE TABLE __new_users (id INTEGER PRIMARY KEY, name TEXT);\n" +
		"INSERT INTO __new_users (id, name) SELECT id, name FROM users;\n" +
		"DROP TABLE users;\n" +
		"ALTER TABLE __new_users RENAME TO users;\n" +
		"DROP TABLE users;\n"
	f := &migdir.File{Name: "20260101000000_rebuild_plus_drop.sql", Bytes: []byte(sql)}
	rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "sqlite"})
	if err != nil {
		t.Fatalf("AnalyzeFiles failed: %v", err)
	}
	ds102Count := 0
	for _, d := range rep.Files[0].Diagnostics {
		if d.Code == "DS102" {
			ds102Count++
		}
	}
	if ds102Count != 1 {
		t.Errorf("expected exactly 1 DS102 for trailing destructive DROP TABLE users, got %d (%+v)", ds102Count, rep.Files[0].Diagnostics)
	}
}

func TestR4_DialectAliasPG(t *testing.T) {
	sql := "CREATE INDEX idx_users_email ON users (email);\n"
	f := &migdir.File{Name: "20260101000000_pg_alias.sql", Bytes: []byte(sql)}
	rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "pg"})
	if err != nil {
		t.Fatalf("AnalyzeFiles failed: %v", err)
	}
	foundPG101 := false
	for _, d := range rep.Files[0].Diagnostics {
		if d.Code == "PG101" {
			foundPG101 = true
		}
	}
	if !foundPG101 {
		t.Errorf("expected PG101 when Dialect is 'pg', got %+v", rep.Files[0].Diagnostics)
	}
}
