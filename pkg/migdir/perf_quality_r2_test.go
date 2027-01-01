package migdir

import (
	"strings"
	"testing"
)

func TestR2_SplitSQL_PreservesEndIfInsideRoutineAndTrigger(t *testing.T) {
	pgSQL := `
CREATE FUNCTION add_pos(a int, b int) RETURNS int
LANGUAGE SQL
BEGIN ATOMIC
  CASE WHEN a > 0 THEN a + b ELSE 0 END;
END;
SELECT 1;
`
	f := &File{Name: "001_fn.sql", Bytes: []byte(pgSQL)}
	stmts, err := SplitStatements(f, "postgres")
	if err != nil {
		t.Fatalf("SplitStatements pg: %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
	}

	pgIfSQL := `
CREATE FUNCTION check_val(a int) RETURNS void
LANGUAGE SQL
BEGIN ATOMIC
  IF a > 0 THEN
    INSERT INTO logs VALUES (a);
  END IF;
  INSERT INTO logs VALUES (0);
END;
SELECT 2;
`
	f2 := &File{Name: "002_fn_if.sql", Bytes: []byte(pgIfSQL)}
	stmts2, err := SplitStatements(f2, "postgres")
	if err != nil {
		t.Fatalf("SplitStatements pg IF: %v", err)
	}
	if len(stmts2) != 2 {
		t.Fatalf("expected 2 statements (END IF must not close BEGIN ATOMIC), got %d: %#v", len(stmts2), stmts2)
	}
	if !strings.Contains(stmts2[0].Text, "INSERT INTO logs VALUES (0)") {
		t.Fatalf("routine body was prematurely split at END IF: %q", stmts2[0].Text)
	}
}

func TestR2_DetectMergeConflict_ZeroAllocScanner(t *testing.T) {
	if DetectMergeConflict([]byte("CREATE TABLE t (id INT);\n-- normal comment\n")) {
		t.Fatal("false positive on clean SQL")
	}
	if !DetectMergeConflict([]byte("CREATE TABLE t (id INT);\n<<<<<<< HEAD\nALTER TABLE t ADD c INT;\n=======\n>>>>>>> main\n")) {
		t.Fatal("expected merge conflict detection")
	}
}
