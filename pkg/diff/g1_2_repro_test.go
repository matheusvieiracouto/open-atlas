package diff_test

import (
	"context"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/schema"
)

// A2: Compare must not silently return 0 changes for unique index, FK, PK, CHECK, trigger, view, collation, generated col.
func TestG12_A2_CompareDetectsAllTableObjects(t *testing.T) {
	eng := diff.NewEngine()
	base := &schema.Table{
		Name:    "items",
		Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}, {Name: "code", Type: "TEXT"}},
	}
	cases := []struct {
		name string
		mod  func(tbl *schema.Table, sc *schema.Schema)
	}{
		{"unique_index", func(tbl *schema.Table, _ *schema.Schema) {
			tbl.Indexes = []*schema.Index{{Name: "idx_code", Unique: true, Parts: []schema.IndexPart{{Column: "code"}}}}
		}},
		{"foreign_key", func(tbl *schema.Table, _ *schema.Schema) {
			tbl.ForeignKeys = []*schema.ForeignKey{{Name: "fk_p", Columns: []string{"id"}, RefTable: "parents", RefColumns: []string{"id"}}}
		}},
		{"primary_key", func(tbl *schema.Table, _ *schema.Schema) {
			tbl.PrimaryKey = &schema.PrimaryKey{Columns: []string{"id"}}
		}},
		{"check", func(tbl *schema.Table, _ *schema.Schema) {
			tbl.Checks = []*schema.Check{{Name: "chk_id", Expr: "id > 0"}}
		}},
		{"trigger", func(tbl *schema.Table, _ *schema.Schema) {
			tbl.Triggers = []*schema.Trigger{{Name: "trg_items", Table: "items", Timing: "AFTER", Events: []string{"INSERT"}, Definition: "BEGIN SELECT 1; END"}}
		}},
		{"view", func(_ *schema.Table, sc *schema.Schema) {
			sc.Views = []*schema.View{{Name: "v_items", Definition: "SELECT id FROM items"}}
		}},
		{"collation", func(tbl *schema.Table, _ *schema.Schema) {
			tbl.Columns[1].Collation = "NOCASE"
		}},
		{"generated", func(tbl *schema.Table, _ *schema.Schema) {
			tbl.Columns[1].Generated = &schema.GeneratedSpec{Expr: "CAST(id AS TEXT)", Type: "STORED"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fromSc := &schema.Schema{Name: "main", Tables: []*schema.Table{base}}
			toTbl := *base
			toCols := make([]*schema.Column, len(base.Columns))
			for i, c := range base.Columns {
				cp := *c
				toCols[i] = &cp
			}
			toTbl.Columns = toCols
			toSc := &schema.Schema{Name: "main", Tables: []*schema.Table{&toTbl}}
			tc.mod(&toTbl, toSc)

			changes, err := eng.Compare(context.Background(), &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, nil, plan.Capabilities{})
			if err == nil && len(changes) == 0 {
				t.Fatalf("case %s: Compare returned 0 changes and nil error (silent diff omission!)", tc.name)
			}
		})
	}
}
