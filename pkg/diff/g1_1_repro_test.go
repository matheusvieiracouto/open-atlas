package diff_test

import (
	"context"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/schema"
)

type noopRenderer struct{}

func (noopRenderer) RenderGroups(_ context.Context, _ plan.PlanRequest) ([]plan.PlanGroup, error) {
	return nil, nil
}

// Reproduces item 4 (Q-002): ToState==nil must not silently emit DROP TABLE when AllowDestructive=false.
func TestRepro_ToStateNilBlockedWithoutAllowDestructive(t *testing.T) {
	eng := diff.NewEngine()
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name:   "main",
			Tables: []*schema.Table{{Name: "users", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}}}},
		}},
	}
	_, err := eng.GeneratePlan(context.Background(), plan.PlanRequest{
		ToolVersion:    "test",
		TargetIdentity: plan.TargetIdentity{Dialect: "sqlite", DatabaseID: "db1"},
		FromState:      from,
		ToState:        nil,
		Options:        plan.PlanOptions{AllowDestructive: false},
	}, nil, noopRenderer{})
	if err == nil {
		t.Fatalf("expected error when ToState is nil, got nil")
	}
}

// Reproduces item 1 (T-05): Compare must not silently return 0 changes for dropped/modified columns or indexes.
func TestRepro_CompareDetectsColumnDropAndModify(t *testing.T) {
	eng := diff.NewEngine()
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "bio", Type: "TEXT", Null: true},
				},
			}},
		}},
	}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "TEXT", Null: false},
				},
			}},
		}},
	}
	changes, err := eng.Compare(context.Background(), from, to, nil, plan.Capabilities{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(changes) == 0 {
		t.Fatalf("expected changes for dropped column 'bio' and modified column 'id', got 0")
	}
}

// Reproduces item 4 (Q-002): Destructive changes must be blocked when AllowDestructive=false in GeneratePlan.
func TestRepro_DestructiveChangeBlocked(t *testing.T) {
	eng := diff.NewEngine()
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name:   "main",
			Tables: []*schema.Table{{Name: "users", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}}}},
		}},
	}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{Name: "main"}},
	}
	_, err := eng.GeneratePlan(context.Background(), plan.PlanRequest{
		ToolVersion:    "test",
		TargetIdentity: plan.TargetIdentity{Dialect: "sqlite", DatabaseID: "db1"},
		FromState:      from,
		ToState:        to,
		Options:        plan.PlanOptions{AllowDestructive: false},
	}, nil, noopRenderer{})
	if err == nil {
		t.Fatalf("expected destructive change error when AllowDestructive=false, got nil")
	}
}
