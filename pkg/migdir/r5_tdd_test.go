package migdir

import (
	"testing"
)

func TestR5_Migdir_SQLiteCustomDelimiterIgnoresPGStringEscapes(t *testing.T) {
	f1 := &File{Name: "1.sql", Bytes: []byte("-- atlas:delimiter ;;\nSELECT * FROM files WHERE path LIKE'C:\\';;\nSELECT 2;;\n")}
	stmts, err := SplitStatements(f1, "sqlite")
	if err != nil {
		t.Fatalf("SplitStatements(sqlite): %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements in SQLite, got %d: %#v", len(stmts), stmts)
	}

	f2 := &File{Name: "2.sql", Bytes: []byte("-- atlas:delimiter ;;\nSELECT '$a$' || id FROM t;;\nSELECT 2;;\n")}
	stmts2, err := SplitStatements(f2, "sqlite")
	if err != nil {
		t.Fatalf("SplitStatements(sqlite dollar): %v", err)
	}
	if len(stmts2) != 2 {
		t.Fatalf("expected 2 statements, got %d: %#v", len(stmts2), stmts2)
	}

	f3 := &File{Name: "3.sql", Bytes: []byte("-- atlas:delimiter ;;\nSELECT * FROM files WHERE path LIKE'C:\\';;\nSELECT 2;;\n")}
	pgStmts, err := SplitStatements(f3, "postgres")
	if err != nil {
		t.Fatalf("SplitStatements(postgres): %v", err)
	}
	if len(pgStmts) != 2 {
		t.Fatalf("expected 2 statements in PG for LIKE'C:\\', got %d: %#v", len(pgStmts), pgStmts)
	}
}

func TestR5_Migdir_ParseAtlasPosFastPath(t *testing.T) {
	pos, err := ParseAtlasPos([]byte("CREATE TABLE t (id INT);\r\n-- normal comment\r\n"))
	if err != nil {
		t.Fatalf("ParseAtlasPos: %v", err)
	}
	if len(pos) != 0 {
		t.Fatalf("expected 0 positions, got %d", len(pos))
	}
	pos2, err := ParseAtlasPos([]byte("-- atlas:pos users[type=table] schema.sql:10\r\nCREATE TABLE users (id INT);\r\n"))
	if err != nil {
		t.Fatalf("ParseAtlasPos with directive: %v", err)
	}
	if len(pos2) != 1 || pos2[0].Target != "users" || pos2[0].Line != 10 {
		t.Fatalf("unexpected pos2: %+v", pos2)
	}
}
