package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/conformance"
	"stratum/pkg/schema"
)

func TestSQLiteProvider_G1MinimalRealFlow(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "g1_test.db")
	dsn := "sqlite://" + dbPath
	p := New()

	// 1. Conformance suite
	conformance.RunSuite(t, p, dsn, provider.OpenOptions{})

	// 2. Open, detect capabilities, inspect empty DB, plan 1 table, execute atomically, re-inspect & verify
	ctx := context.Background()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	if !id.Capabilities.TransactionalDDL || !id.Capabilities.LocalFile || !id.Capabilities.SupportsForeignKeyOff {
		t.Fatalf("unexpected SQLite capabilities: %+v", id.Capabilities)
	}
	t.Logf("SQLite engine=%s version=%s dbID=%s", id.Engine, id.EngineVersion, id.DatabaseID)

	from, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm(before): %v", err)
	}

	desired := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name:   "accounts",
				Schema: "main",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "email", Type: "TEXT", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}},
	}

	eng := diff.NewEngine()
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    "0.1.0-g1",
		TargetIdentity: id,
		FromState:      from,
		ToState:        desired,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan: %v", err)
	}
	if ep.PlanHash == "" || len(ep.Groups) != 1 || len(ep.Groups[0].Operations) != 1 {
		t.Fatalf("unexpected plan: %+v", ep)
	}

	// Execute atomically
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	for _, op := range ep.Groups[0].Operations {
		if err := tx.Exec(ctx, op.SQL); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("Exec(%s): %v", op.SQL, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Re-inspect and verify the table exists with exact columns
	after, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm(after): %v", err)
	}
	if len(after.Schemas) != 1 || len(after.Schemas[0].Tables) != 1 {
		t.Fatalf("expected 1 table after apply, got %+v", after.Schemas)
	}
	tbl := after.Schemas[0].Tables[0]
	if tbl.Name != "accounts" || len(tbl.Columns) != 2 {
		t.Fatalf("unexpected inspected table: %+v", tbl)
	}

	// Verify second diff produces 0 changes
	changes, err := eng.Compare(ctx, after, desired, p.DiffHooks(), id.Capabilities)
	if err != nil {
		t.Fatalf("Compare(after, desired): %v", err)
	}
	if len(changes) != 0 {
		t.Fatalf("expected 0 drift changes after apply, got %+v", changes)
	}
}
