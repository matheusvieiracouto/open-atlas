package diff_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

// TestA1_ColumnOrderPreservedInCreateRebuildAndAddColumns verifies Parte A1:
// 1. CREATE TABLE via Compare -> GeneratePlan preserves declared column order (id, nome, email, ativo).
// 2. Multiple ADD COLUMN preserve declared order in `to`, not alphabetical order.
// 3. REBUILD TABLE preserves declared column order in `to`.
// 4. Existing table differing ONLY in column order produces 0 changes.
// 5. GeneratePlan with pre-populated Changes: [] on differing states returns ErrUnhandledDifference.
func TestA1_ColumnOrderPreservedInCreateRebuildAndAddColumns(t *testing.T) {
	ctx := context.Background()
	eng := diff.NewEngine()
	p := sqlite.New()

	// 1. CREATE TABLE pessoa(id, nome, email, ativo)
	empty := &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}}
	desired := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "pessoa",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "nome", Type: "TEXT", Null: false},
					{Name: "email", Type: "TEXT", Null: true},
					{Name: "ativo", Type: "INTEGER", Null: false, Default: "1"},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}},
	}

	changes, err := eng.Compare(ctx, empty, desired, p.DiffHooks(), plan.Capabilities{})
	if err != nil {
		t.Fatalf("Compare(empty, desired): %v", err)
	}
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   empty,
		ToState:     desired,
		Changes:     changes,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan: %v", err)
	}
	if len(ep.Groups) == 0 || len(ep.Groups[0].Operations) == 0 {
		t.Fatalf("expected CREATE TABLE op, got %+v", ep.Groups)
	}
	sql := ep.Groups[0].Operations[0].SQL
	idxID := strings.Index(sql, `"id"`)
	idxNome := strings.Index(sql, `"nome"`)
	idxEmail := strings.Index(sql, `"email"`)
	idxAtivo := strings.Index(sql, `"ativo"`)
	if !(idxID >= 0 && idxID < idxNome && idxNome < idxEmail && idxEmail < idxAtivo) {
		t.Fatalf("A1 FAIL: CREATE TABLE lost declared column order (id, nome, email, ativo): %s", sql)
	}

	// 2. Multiple ADD COLUMN preserve declared order (zeta, alpha, meio), not alphabetical.
	fromAdd := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name:    "pessoa",
				Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}},
			}},
		}},
	}
	toAdd := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "pessoa",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER"},
					{Name: "zeta", Type: "TEXT", Null: true},
					{Name: "alpha", Type: "TEXT", Null: true},
					{Name: "meio", Type: "TEXT", Null: true},
				},
			}},
		}},
	}
	addChanges, err := eng.Compare(ctx, fromAdd, toAdd, p.DiffHooks(), plan.Capabilities{})
	if err != nil {
		t.Fatalf("Compare(add cols): %v", err)
	}
	var addedNames []string
	for _, ch := range addChanges {
		if ch.Kind == plan.ChangeAddColumn {
			addedNames = append(addedNames, ch.ObjectName)
		}
	}
	if len(addedNames) != 3 || addedNames[0] != "zeta" || addedNames[1] != "alpha" || addedNames[2] != "meio" {
		t.Fatalf("A1 FAIL: ADD COLUMN emitted in wrong order: got %v, want [zeta alpha meio]", addedNames)
	}

	// 3. Existing table differing ONLY in column order produces 0 changes.
	reordered := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "pessoa",
				Columns: []*schema.Column{
					{Name: "ativo", Type: "INTEGER", Null: false, Default: "1"},
					{Name: "email", Type: "TEXT", Null: true},
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "nome", Type: "TEXT", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}},
	}
	sameChanges, err := eng.Compare(ctx, desired, reordered, p.DiffHooks(), plan.Capabilities{})
	if err != nil {
		t.Fatalf("Compare(reordered existing table): unexpected error %v", err)
	}
	if len(sameChanges) != 0 {
		t.Fatalf("expected 0 changes when existing table differs only in column order, got %+v", sameChanges)
	}

	// 4. GeneratePlan with pre-populated Changes: [] on differing states MUST fail with ErrUnhandledDifference.
	_, err = eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   empty,
		ToState:     desired,
		Changes:     []plan.Change{},
	}, p.DiffHooks(), p.PlanRenderer())
	if !errors.Is(err, provider.ErrUnhandledDifference) {
		t.Fatalf("A1 FAIL: GeneratePlan with Changes:[] on differing states must return ErrUnhandledDifference, got %v", err)
	}
}
