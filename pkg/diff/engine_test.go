package diff

import (
	"context"
	"errors"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

type stubRenderer struct{}

func (stubRenderer) RenderGroups(_ context.Context, req plan.PlanRequest) ([]plan.PlanGroup, error) {
	var ops []plan.Operation
	for i, ch := range req.Changes {
		ops = append(ops, plan.Operation{
			ID:          ch.ObjectName,
			Description: string(ch.Kind),
			SQL:         "-- " + string(ch.Kind) + " " + ch.ObjectName,
			DisplaySQL:  "-- " + string(ch.Kind) + " " + ch.ObjectName,
		})
		_ = i
	}
	return []plan.PlanGroup{{ID: "g1", TxMode: plan.TxModeAtomicTx, Operations: ops}}, nil
}

func TestDiff_DiffHooksNoCycleContract(t *testing.T) {
	eng := NewEngine()
	from := &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{
				{Name: "users", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}}},
			},
		}},
	}
	ep, err := eng.GeneratePlan(context.Background(), plan.PlanRequest{
		ToolVersion: "0.1.0-dev",
		TargetIdentity: plan.TargetIdentity{
			Dialect:    "sqlite",
			Engine:     "sqlite",
			DatabaseID: "mem",
		},
		FromState: from,
		ToState:   to,
	}, nil, stubRenderer{})
	if err != nil {
		t.Fatalf("GeneratePlan: %v", err)
	}
	if ep.PlanHash == "" {
		t.Fatalf("GeneratePlan must seal PlanHash")
	}
	if len(ep.Groups) != 1 || len(ep.Groups[0].Operations) != 1 {
		t.Fatalf("expected 1 group with 1 operation, got %+v", ep.Groups)
	}
}

func TestDiff_BlocksUnsupportedObjectsNeverDrops(t *testing.T) {
	eng := NewEngine()
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			UnsupportedObjects: []schema.UnsupportedObject{
				{Kind: "virtual_table", Name: "geo_idx", Reason: "unknown module rtree_custom"},
			},
		}},
	}
	to := &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}}
	_, err := eng.GeneratePlan(context.Background(), plan.PlanRequest{
		FromState: from,
		ToState:   to,
	}, nil, stubRenderer{})
	if !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject, got %v", err)
	}
}
