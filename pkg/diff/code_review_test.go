package diff

import (
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/schema"
)

func TestCodeReview_SimulateAlterConstraintEnforcedInvalidPayload(t *testing.T) {
	sc := &schema.Schema{
		Name: "public",
		Tables: []*schema.Table{{
			Name:   "t",
			Schema: "public",
		}},
	}
	ok := simulatePGAdvancedChange(plan.Change{
		Kind:       ChangeAlterConstraintEnforced,
		Schema:     "public",
		ParentName: "t",
		ObjectName: "chk_1",
		Payload:    "invalid-payload-type",
	}, sc, false)
	if ok {
		t.Fatalf("expected simulatePGAdvancedChange to return false for invalid ChangeAlterConstraintEnforced payload")
	}
}
