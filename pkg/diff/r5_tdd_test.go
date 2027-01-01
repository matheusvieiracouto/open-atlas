package diff

import (
	"context"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

type pgCaseSensitiveHooks struct{}

func (pgCaseSensitiveHooks) NormalizeType(raw string) (string, error)    { return raw, nil }
func (pgCaseSensitiveHooks) NormalizeDefault(raw string) (string, error) { return raw, nil }
func (pgCaseSensitiveHooks) NormalizeExpr(raw string) (string, error)    { return raw, nil }
func (pgCaseSensitiveHooks) NormalizeIdent(raw string) string            { return raw }
func (pgCaseSensitiveHooks) CaseInsensitiveIdentifiers() bool            { return false }
func (pgCaseSensitiveHooks) NeedsTableRebuild(_, _ *schema.Table, _ provider.Capabilities) (bool, string) { return false, "" }

func TestR5_Diff_TopoSortCaseSensitiveTablesAndViews(t *testing.T) {
	from := &schema.Realm{
		Schemas: []*schema.Schema{{Name: "public"}},
	}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "public",
			Tables: []*schema.Table{
				{Name: "Users", Columns: []*schema.Column{{Name: "id", Type: "integer"}}},
				{Name: "users", Columns: []*schema.Column{{Name: "id", Type: "integer"}}},
			},
			Views: []*schema.View{
				{Name: "Report", Schema: "public", Definition: "SELECT 1"},
				{Name: "report", Schema: "public", Definition: "SELECT 2"},
			},
		}},
	}
	eng := &DefaultEngine{}
	changes, err := eng.Compare(context.Background(), from, to, pgCaseSensitiveHooks{}, plan.Capabilities{})
	if err != nil {
		t.Fatalf("Compare failed: %v", err)
	}
	addTables := 0
	addViews := 0
	for _, ch := range changes {
		if ch.Kind == plan.ChangeAddTable {
			addTables++
		}
		if ch.Kind == plan.ChangeAddView {
			addViews++
		}
	}
	if addTables != 2 {
		t.Fatalf("expected 2 AddTable changes for Users & users, got %d", addTables)
	}
	if addViews != 2 {
		t.Fatalf("expected 2 AddView changes for Report & report, got %d", addViews)
	}
}
