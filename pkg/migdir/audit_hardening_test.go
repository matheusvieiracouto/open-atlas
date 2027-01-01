package migdir

import (
	"strings"
	"testing"

	"stratum/pkg/plan"
)

func TestAuditMigDir_WriteFileAtomicRejectsPathTraversal(t *testing.T) {
	d := &LocalDir{Path: t.TempDir()}
	for _, bad := range []string{"", ".", "..", "../escape.sql", "sub/file.sql", "/tmp/abs.sql"} {
		if err := d.WriteFileAtomic(bad, []byte("SELECT 1;")); err == nil {
			t.Fatalf("expected WriteFileAtomic(%q) to fail", bad)
		}
	}
}

func TestAuditMigDir_FormatUsesDialectForNestedPGCommentConcurrently(t *testing.T) {
	ep := &plan.ExecutionPlan{
		Groups: []plan.PlanGroup{{
			ID:     "g1",
			TxMode: plan.TxModeAtomicTx,
			Operations: []plan.Operation{{
				SQL: "/* outer /* inner */ */ CREATE INDEX CONCURRENTLY idx_t ON t(a);",
			}},
		}},
	}
	out, err := FormatMigrationSQL(ep, FormatOptions{Dialect: "postgres"})
	if err != nil {
		t.Fatalf("FormatMigrationSQL: %v", err)
	}
	if !strings.HasPrefix(string(out), "-- atlas:txmode none") {
		t.Fatalf("expected -- atlas:txmode none for PG CONCURRENTLY after nested block comment, got:\n%s", string(out))
	}
}
