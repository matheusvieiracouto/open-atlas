package diff_test

import (
	"context"
	"errors"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

func TestG12_A2_UnhandledDifferencesFailClosed(t *testing.T) {
	eng := diff.NewEngine()
	base := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name:    "t",
				Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}},
			}},
		}},
	}

	cases := []struct {
		name string
		mut  func(r *schema.Realm)
	}{
		{"schema_enum", func(r *schema.Realm) {
			r.Schemas[0].Enums = []*schema.EnumType{{Name: "status", Values: []string{"a"}}}
		}},
		{"schema_func", func(r *schema.Realm) {
			r.Schemas[0].Functions = []*schema.Function{{Name: "f1", Definition: "SELECT 1"}}
		}},
		{"schema_seq", func(r *schema.Realm) {
			r.Schemas[0].Sequences = []*schema.Sequence{{Name: "s1", Start: 1}}
		}},
		{"realm_role", func(r *schema.Realm) {
			r.Roles = []*schema.Role{{Name: "app_user", Login: true}}
		}},
		{"table_rls", func(r *schema.Realm) {
			r.Schemas[0].Tables[0].RLSEnabled = true
		}},
		{"table_strict", func(r *schema.Realm) {
			r.Schemas[0].Tables[0].Strict = true
		}},
		{"table_without_rowid", func(r *schema.Realm) {
			r.Schemas[0].Tables[0].WithoutRowID = true
		}},
		{"table_comment", func(r *schema.Realm) {
			r.Schemas[0].Tables[0].Comment = "hi"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			to := &schema.Realm{
				Schemas: []*schema.Schema{{
					Name: "main",
					Tables: []*schema.Table{{
						Name:    "t",
						Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}},
					}},
				}},
			}
			tc.mut(to)
			_, err := eng.Compare(context.Background(), base, to, nil, plan.Capabilities{})
			if !errors.Is(err, provider.ErrUnhandledDifference) {
				t.Fatalf("case %s: expected ErrUnhandledDifference, got %v", tc.name, err)
			}
		})
	}
}

func TestG12_Audit_SchemaDropObjectsAndDestructiveKindGuard(t *testing.T) {
	eng := diff.NewEngine()
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name:          "app",
			Tables:        []*schema.Table{{Name: "t"}},
			CustomObjects: []schema.CustomObject{{Engine: "postgres", Kind: "domain", Name: "posint"}},
		}},
	}
	to := &schema.Realm{}
	_, err := eng.Compare(context.Background(), from, to, nil, plan.Capabilities{SupportsSchemas: true})
	if !errors.Is(err, provider.ErrUnhandledDifference) {
		t.Fatalf("expected ErrUnhandledDifference when dropping schema with enums, got %v", err)
	}

	_, err = eng.GeneratePlan(context.Background(), plan.PlanRequest{
		FromState: from,
		ToState:   to,
		Changes: []plan.Change{{
			Kind:        plan.ChangeDropTable,
			Schema:      "app",
			ObjectName:  "t",
			Destructive: false, // caller forgot Destructive flag
		}},
	}, nil, dummyRenderer{})
	if !errors.Is(err, provider.ErrDestructiveBlocked) {
		t.Fatalf("expected ErrDestructiveBlocked for ChangeDropTable even with Destructive=false, got %v", err)
	}
}

type dummyRenderer struct{}

func (dummyRenderer) RenderGroups(_ context.Context, _ plan.PlanRequest) ([]plan.PlanGroup, error) {
	return nil, nil
}
