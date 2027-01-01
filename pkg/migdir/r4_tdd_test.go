package migdir

import "testing"

func TestR4_CustomDelimiterPostgresBracketSubscript(t *testing.T) {
	sql := "-- atlas:delimiter //\nSELECT arr[1] FROM t WHERE s = 'a]//b'//\nSELECT 2//\n"
	f := &File{Name: "20260101000000_pg_delim.sql", Bytes: []byte(sql)}
	stmts, err := SplitStatements(f, "postgres")
	if err != nil {
		t.Fatalf("SplitStatements failed: %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("expected 2 intact statements, got %d: %+v", len(stmts), stmts)
	}
	if stmts[1].Text != "SELECT 2" {
		t.Errorf("second stmt got %q, want %q", stmts[1].Text, "SELECT 2")
	}
}
