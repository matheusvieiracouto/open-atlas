package diff

import (
	"context"
	"errors"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

type r1DummyRenderer struct{}

func (r1DummyRenderer) RenderGroups(_ context.Context, _ plan.PlanRequest) ([]plan.PlanGroup, error) {
	return []plan.PlanGroup{
		{
			ID:     "g1",
			TxMode: plan.TxModeAtomicTx,
			Operations: []plan.Operation{
				{ID: "op1", Description: "create table", SQL: "CREATE TABLE t (id INT);"},
			},
		},
	}, nil
}

// TestG13_R1_GeneratePlanSetsToStateHash verifies that GeneratePlan populates ToStateHash
// and that PlanHash changes when ToState changes (Round 1 adversarial finding).
func TestG13_R1_GeneratePlanSetsToStateHash(t *testing.T) {
	from := &schema.Realm{
		Schemas: []*schema.Schema{{Name: "main"}},
	}
	to1 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name:    "t",
				Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}},
			}},
		}},
	}
	to2 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "t",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER"},
					{Name: "name", Type: "TEXT"},
				},
			}},
		}},
	}

	eng := NewEngine()
	ctx := context.Background()

	ep1, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "0.1.0",
		FromState:   from,
		ToState:     to1,
	}, nil, r1DummyRenderer{})
	if err != nil {
		t.Fatalf("GeneratePlan(to1): %v", err)
	}
	wantTo1, err := plan.HashState(to1)
	if err != nil {
		t.Fatalf("HashState(to1): %v", err)
	}
	if ep1.ToStateHash == "" {
		t.Fatalf("expected non-empty ToStateHash, got empty string")
	}
	if ep1.ToStateHash != wantTo1 {
		t.Fatalf("ToStateHash mismatch: got %q, want %q", ep1.ToStateHash, wantTo1)
	}

	ep2, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "0.1.0",
		FromState:   from,
		ToState:     to2,
	}, nil, r1DummyRenderer{})
	if err != nil {
		t.Fatalf("GeneratePlan(to2): %v", err)
	}
	if ep1.ToStateHash == ep2.ToStateHash {
		t.Fatalf("expected distinct ToStateHash for distinct ToState values")
	}
	if ep1.PlanHash == ep2.PlanHash {
		t.Fatalf("expected PlanHash to cover ToStateHash and differ when ToState changes")
	}
}

// TestG13_R3_CloneRealmPreservesInt64Precision verifies that cloneRealm preserves >2^53
// integer precision in Extensions via json.Decoder.UseNumber() instead of silently
// collapsing distinct int64 values into the same float64 (Round 3 finding).
func TestG13_R3_CloneRealmPreservesInt64Precision(t *testing.T) {
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name:       "t",
				Columns:    []*schema.Column{{Name: "id", Type: "INTEGER"}},
				Extensions: map[string]any{"max_id": int64(9007199254740992)},
			}},
		}},
	}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name:       "t",
				Columns:    []*schema.Column{{Name: "id", Type: "INTEGER"}},
				Extensions: map[string]any{"max_id": int64(9007199254740993)},
			}},
		}},
	}

	eng := NewEngine()
	changes, err := eng.Compare(context.Background(), from, to, nil, plan.Capabilities{})
	if len(changes) == 0 && !errors.Is(err, provider.ErrUnhandledDifference) {
		t.Fatalf("expected change or ErrUnhandledDifference for distinct int64 Extensions values, got changes=%v err=%v", changes, err)
	}
}

// TestG13_R5_CompareRejectsInvalidUTF8 verifies that Compare rejects invalid UTF-8 bytes
// rather than silently collapsing distinct invalid byte sequences to U+FFFD via json.Marshal (Round 5 finding).
func TestG13_R5_CompareRejectsInvalidUTF8(t *testing.T) {
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name:    "t",
				Columns: []*schema.Column{{Name: "id", Type: "INTEGER", Comment: "\xff"}},
			}},
		}},
	}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name:    "t",
				Columns: []*schema.Column{{Name: "id", Type: "INTEGER", Comment: "\xfe"}},
			}},
		}},
	}
	eng := NewEngine()
	_, err := eng.Compare(context.Background(), from, to, nil, plan.Capabilities{})
	if !errors.Is(err, plan.ErrInvalidUTF8) {
		t.Fatalf("expected plan.ErrInvalidUTF8 for invalid UTF-8 in Compare, got %v", err)
	}
}
