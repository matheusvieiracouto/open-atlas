package diff

import (
	"context"
	"errors"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

func TestReview7_TopoSortTablesAddAndDrop(t *testing.T) {
	eng := NewEngine()
	// Child "a_child" sorts alphabetically BEFORE parent "z_parent", so only topo sort puts z_parent first on ADD and a_child first on DROP.
	realm := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{
				{
					Schema:  "main",
					Name:    "a_child",
					Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}, {Name: "pid", Type: "INTEGER"}},
					ForeignKeys: []*schema.ForeignKey{{
						Name:       "fk_parent",
						Columns:    []string{"pid"},
						RefTable:   "z_parent",
						RefColumns: []string{"id"},
					}},
				},
				{
					Schema:  "main",
					Name:    "z_parent",
					Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}},
				},
			},
		}},
	}
	empty := &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}}

	addChanges, err := eng.Compare(context.Background(), empty, realm, nil, provider.Capabilities{})
	if err != nil {
		t.Fatalf("Compare add: %v", err)
	}
	if len(addChanges) != 2 || addChanges[0].ObjectName != "z_parent" || addChanges[1].ObjectName != "a_child" {
		t.Fatalf("expected ADD order [z_parent, a_child], got %+v", addChanges)
	}

	dropChanges, err := eng.Compare(context.Background(), realm, empty, nil, provider.Capabilities{})
	if err != nil {
		t.Fatalf("Compare drop: %v", err)
	}
	if len(dropChanges) != 2 || dropChanges[0].ObjectName != "a_child" || dropChanges[1].ObjectName != "z_parent" {
		t.Fatalf("expected DROP order [a_child, z_parent], got %+v", dropChanges)
	}
}

func TestReview7_GeneratePlanBlocksModifyTableCheckDrop(t *testing.T) {
	eng := NewEngine()
	from := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "main",
		Tables: []*schema.Table{{
			Schema:  "main",
			Name:    "t",
			Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}},
			Checks:  []*schema.Check{{Name: "chk_pos", Expr: "id > 0"}},
		}},
	}}}
	to := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "main",
		Tables: []*schema.Table{{
			Schema:  "main",
			Name:    "t",
			Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}},
		}},
	}}}
	_, err := eng.GeneratePlan(context.Background(), plan.PlanRequest{
		ToolVersion: "test",
		FromState:   from,
		ToState:     to,
		Changes: []plan.Change{{
			Kind:        plan.ChangeModifyTable,
			Schema:      "main",
			ParentName:  "t",
			ObjectName:  "chk_pos",
			Destructive: false, // intentionally false to verify GeneratePlan enforces check drop safety
			Payload:     [2]*schema.Check{{Name: "chk_pos", Expr: "id > 0"}, nil},
		}},
	}, nil, review7StubRenderer{})
	if !errors.Is(err, provider.ErrDestructiveBlocked) {
		t.Fatalf("expected ErrDestructiveBlocked for CHECK drop via req.Changes, got %v", err)
	}
}

func TestReview7_NormalizeFuncArgsQuotedCommaAndTimestamps(t *testing.T) {
	got := normalizeFuncArgs(`a text DEFAULT 'x, y', b timestamp, c time`)
	want := "text, timestamp without time zone, time without time zone"
	if got != want {
		t.Fatalf("normalizeFuncArgs got %q, want %q", got, want)
	}
}

type review7StubRenderer struct{}

func (review7StubRenderer) RenderGroups(_ context.Context, _ plan.PlanRequest) ([]plan.PlanGroup, error) {
	return nil, nil
}
