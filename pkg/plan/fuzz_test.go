package plan_test

import (
	"testing"
	"unicode/utf8"

	"stratum/pkg/plan"
)

func FuzzComputeHash_RejectsInvalidUTF8AndIsDeterministic(f *testing.F) {
	f.Add("SELECT 1", "op1", "g1")
	f.Add("CREATE TABLE t (id INT)", "op_a", "grp")
	f.Add("\xfe", "op_bad", "grp")
	f.Add("\xff", "op_bad2", "grp")

	f.Fuzz(func(t *testing.T, sql, opID, grpID string) {
		p := &plan.ExecutionPlan{
			SchemaVersion: plan.SchemaVersion,
			ToolVersion:   "fuzz",
			Groups: []plan.PlanGroup{{
				ID:     grpID,
				TxMode: plan.TxModeAtomicTx,
				Operations: []plan.Operation{{
					ID:  opID,
					SQL: sql,
				}},
			}},
		}
		h1, err1 := plan.ComputeHash(p)
		valid := utf8.ValidString(sql) && utf8.ValidString(opID) && utf8.ValidString(grpID)
		if !valid {
			if err1 == nil {
				t.Fatalf("expected error on invalid UTF-8 input, got hash %s", h1)
			}
			return
		}
		if err1 != nil {
			t.Fatalf("unexpected error on valid UTF-8: %v", err1)
		}
		h2, err2 := plan.ComputeHash(p)
		if err2 != nil || h1 != h2 {
			t.Fatalf("non-deterministic hash: h1=%s err1=%v h2=%s err2=%v", h1, err1, h2, err2)
		}
	})
}
