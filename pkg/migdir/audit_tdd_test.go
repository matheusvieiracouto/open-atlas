package migdir_test

import (
	"bytes"
	"strings"
	"testing"

	"stratum/pkg/migdir"
	"stratum/pkg/plan"
)

func TestFileDirective_BlockCommentAndSQLAfterComment(t *testing.T) {
	f1 := &migdir.File{
		Name:  "001_block.sql",
		Bytes: []byte("/* atlas:txmode none */\nPRAGMA foreign_keys = off;\n"),
	}
	if got := f1.TxMode(); got != "none" {
		t.Fatalf("expected TxMode 'none' from block comment directive, got %q", got)
	}

	f2 := &migdir.File{
		Name:  "002_after_sql.sql",
		Bytes: []byte("/* header */ CREATE TABLE t (id INT);\n-- atlas:txmode none\n"),
	}
	if got := f2.TxMode(); got != "" {
		t.Fatalf("expected empty TxMode when SQL precedes directive on same line as block comment, got %q", got)
	}
}

func TestSplitStatements_CustomDelimiterRespectsDollarQuotes(t *testing.T) {
	src := "-- atlas:delimiter //\nCREATE FUNCTION f() RETURNS text AS $$\nBEGIN\n  RETURN 'a//b';\nEND;\n$$ LANGUAGE plpgsql;//\nSELECT 1;//\n"
	stmts, err := migdir.SplitStatements(&migdir.File{Name: "001_fn.sql", Bytes: []byte(src)}, "postgres")
	if err != nil {
		t.Fatalf("SplitStatements: %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements with dollar-quoted // inside function, got %d: %#v", len(stmts), stmts)
	}
	if !strings.Contains(stmts[0].Text, "RETURN 'a//b';") {
		t.Fatalf("first statement was split inside dollar-quoted body: %q", stmts[0].Text)
	}
}

func TestDetectMergeConflict_LongLineOver64KiB(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("INSERT INTO big VALUES ('")
	buf.Write(bytes.Repeat([]byte("a"), 70*1024))
	buf.WriteString("');\n<<<<<<< HEAD\nCREATE TABLE a(id int);\n=======\nCREATE TABLE b(id int);\n>>>>>>> branch\n")
	if !migdir.DetectMergeConflict(buf.Bytes()) {
		t.Fatal("expected DetectMergeConflict to detect conflict marker after >64KiB line")
	}
}

func TestFormatMigrationSQL_PragmaForeignKeysWithLeadingCommentOrSpaces(t *testing.T) {
	ep := &plan.ExecutionPlan{
		Groups: []plan.PlanGroup{{
			ID:     "g1",
			TxMode: plan.TxModeAtomicTx,
			Operations: []plan.Operation{
				{ID: "op1", SQL: "-- disable fk\nPRAGMA  foreign_keys = off;"},
				{ID: "op2", SQL: "CREATE TABLE t (id INTEGER PRIMARY KEY);"},
				{ID: "op3", SQL: "PRAGMA foreign_keys = on;"},
			},
		}},
	}
	out, _ := migdir.FormatMigrationSQL(ep, migdir.FormatOptions{Dialect: "sqlite"})
	if !strings.HasPrefix(string(out), "-- atlas:txmode none\n") {
		t.Fatalf("expected -- atlas:txmode none header for PRAGMA foreign_keys with leading comment/spaces, got:\n%s", string(out))
	}
}
