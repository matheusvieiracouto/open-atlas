package hclschema

import (
	"testing"

	"stratum/pkg/schema"
)

func TestR2_SQLiteSimpleDefaultLiteral_RejectsCompoundAndGoFloatSpecials(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		// Valid simple literals: outer parens may be stripped.
		{raw: "(42)", want: "42"},
		{raw: "(-3.14)", want: "-3.14"},
		{raw: "(X'DEADBEEF')", want: "X'DEADBEEF'"},
		// Compound hex expression and Go-only ParseFloat tokens MUST keep outer parens in SQLite.
		{raw: "(X'AB' + X'CD')", want: "(X'AB' + X'CD')"},
		{raw: "(inf)", want: "(inf)"},
		{raw: "(NaN)", want: "(NaN)"},
		{raw: "(1_000)", want: "(1_000)"},
	}
	for _, tc := range cases {
		got := normalizeHCLDefault(tc.raw, false)
		if got != tc.want {
			t.Errorf("normalizeHCLDefault(%q, false) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestR2_Marshal_DeterministicTriggerOrder(t *testing.T) {
	makeRealm := func(t1, t2 *schema.Table) *schema.Realm {
		return &schema.Realm{
			Schemas: []*schema.Schema{{
				Name:   "main",
				Tables: []*schema.Table{t1, t2},
			}},
		}
	}
	tblA := &schema.Table{
		Schema:  "main",
		Name:    "alpha",
		Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}},
		Triggers: []*schema.Trigger{{
			Name:       "trg_alpha",
			Schema:     "main",
			Table:      "alpha",
			Timing:     "AFTER",
			Events:     []string{"INSERT"},
			Definition: "BEGIN SELECT 1; END",
		}},
	}
	tblZ := &schema.Table{
		Schema:  "main",
		Name:    "zeta",
		Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}},
		Triggers: []*schema.Trigger{{
			Name:       "trg_zeta",
			Schema:     "main",
			Table:      "zeta",
			Timing:     "AFTER",
			Events:     []string{"INSERT"},
			Definition: "BEGIN SELECT 1; END",
		}},
	}

	out1, err := MarshalSQLite(makeRealm(tblA, tblZ))
	if err != nil {
		t.Fatalf("MarshalSQLite(A,Z): %v", err)
	}
	out2, err := MarshalSQLite(makeRealm(tblZ, tblA))
	if err != nil {
		t.Fatalf("MarshalSQLite(Z,A): %v", err)
	}
	if out1 != out2 {
		t.Fatalf("MarshalSQLite trigger output is non-deterministic:\n--- A,Z ---\n%s\n--- Z,A ---\n%s", out1, out2)
	}
}
