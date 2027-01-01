package diff

import (
	"context"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/schema"
)

func TestAuditDiff_MaterializedViewDropIndexCaseInsensitiveWithPos(t *testing.T) {
	caps := plan.Capabilities{
		SupportsSchemas: true,
	}
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "public",
			MaterializedViews: []*schema.MaterializedView{{
				Name:       "mv_sales",
				Definition: "SELECT 1 AS id",
				Indexes: []*schema.Index{{
					Name:  "Idx_MV_Sales",
					Parts: []schema.IndexPart{{Column: "id"}},
					Pos:   &schema.SourcePos{Filename: "schema.sql", Start: 10},
				}},
			}},
		}},
	}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "public",
			MaterializedViews: []*schema.MaterializedView{{
				Name:       "mv_sales",
				Definition: "SELECT 1 AS id",
			}},
		}},
	}
	changes, err := NewEngine().Compare(context.Background(), from, to, nil, caps)
	if err != nil {
		t.Fatalf("Compare MV drop index with mixed case + Pos failed: %v", err)
	}
	if len(changes) != 1 || changes[0].Kind != plan.ChangeDropIndex {
		t.Fatalf("expected 1 ChangeDropIndex, got %+v", changes)
	}
}

func TestAuditDiff_NormalizeFuncArgsDefaultAfterParen(t *testing.T) {
	a := normalizeFuncArgs("x varchar(10)DEFAULT 'a'")
	b := normalizeFuncArgs("x character varying")
	if a != b {
		t.Fatalf("expected normalizeFuncArgs to strip DEFAULT right after ')': got %q vs %q", a, b)
	}
}
