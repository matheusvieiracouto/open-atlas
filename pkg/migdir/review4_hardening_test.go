package migdir

import (
	"os"
	"path/filepath"
	"testing"

	"stratum/pkg/plan"
)

func TestReview4_Migdir_RejectsSymlinks(t *testing.T) {
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "outside.sql")
	if err := os.WriteFile(secretFile, []byte("CREATE TABLE t (id INT);\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dirPath := t.TempDir()
	if err := os.Symlink(secretFile, filepath.Join(dirPath, "20260101000000_link.sql")); err != nil {
		t.Fatal(err)
	}
	d, err := Open(dirPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Files(); err == nil {
		t.Fatal("expected symlink .sql file to be rejected by LocalDir.Files()")
	}

	// Also reject symlinked atlas.sum.
	dirPath2 := t.TempDir()
	sumTarget := filepath.Join(outside, "atlas.sum")
	if err := os.WriteFile(sumTarget, []byte("h1:abc=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sumTarget, filepath.Join(dirPath2, HashFileName)); err != nil {
		t.Fatal(err)
	}
	d2, err := Open(dirPath2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d2.ReadSumFile(); err == nil {
		t.Fatal("expected symlink atlas.sum to be rejected by LocalDir.ReadSumFile()")
	}
}

func TestReview4_Migdir_SplitSQL_PGBeginAtomicAndTxModeNone(t *testing.T) {
	f := &File{
		Name: "20260101000000_fn.sql",
		Bytes: []byte(`CREATE OR REPLACE FUNCTION add_one(x int) RETURNS int
BEGIN ATOMIC
  SELECT x;
  SELECT x + 1;
END;
CREATE TABLE t (id int);
`),
	}
	stmts, err := splitSQL(string(f.Bytes), "postgres", ";")
	if err != nil {
		t.Fatalf("splitSQL failed: %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements (BEGIN ATOMIC function + CREATE TABLE), got %d: %+v", len(stmts), stmts)
	}

	ep := &plan.ExecutionPlan{
		Groups: []plan.PlanGroup{{
			TxMode: plan.TxModeAtomicTx,
			Operations: []plan.Operation{{
				SQL: "ALTER TYPE status ADD VALUE IF NOT EXISTS 'archived'",
			}},
		}},
	}
	if !planRequiresTxModeNone(ep, "postgres") {
		t.Fatal("expected planRequiresTxModeNone=true for ALTER TYPE ... ADD VALUE")
	}
}

func TestRound1_Migdir_EmptyDirBrokenSymlinkSumRejected(t *testing.T) {
	dirPath := t.TempDir()
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing.sum"), filepath.Join(dirPath, HashFileName)); err != nil {
		t.Fatal(err)
	}
	d, err := Open(dirPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateSum(d); err == nil {
		t.Fatal("expected broken symlink atlas.sum in empty dir to be rejected by ValidateSum")
	}
}
