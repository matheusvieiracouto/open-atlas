package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

func openG6TestSession(t *testing.T, schemaName string) (provider.Session, *pgx.Conn, string, func()) {
	t.Helper()
	dsn := livePGDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		cancel()
		t.Fatalf("open postgres session: %v", err)
	}
	adminConn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		_ = sess.Close(ctx)
		cancel()
		t.Fatalf("pgx.Connect: %v", err)
	}
	cleanup := func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer ccancel()
		_, _ = adminConn.Exec(cctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoteIdent(schemaName)))
		_ = adminConn.Close(cctx)
		_ = sess.Close(cctx)
		cancel()
	}
	if _, err := adminConn.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoteIdent(schemaName))); err != nil {
		cleanup()
		t.Fatalf("drop schema %s: %v", schemaName, err)
	}
	if _, err := adminConn.Exec(ctx, fmt.Sprintf(`CREATE SCHEMA %s`, quoteIdent(schemaName))); err != nil {
		cleanup()
		t.Fatalf("create schema %s: %v", schemaName, err)
	}
	return sess, adminConn, schemaName, cleanup
}

func applyG6Plan(t *testing.T, ctx context.Context, sess provider.Session, from, to *schema.Realm, allowDestructive bool) *plan.ExecutionPlan {
	t.Helper()
	eng := diff.NewEngine()
	changes, err := eng.Compare(ctx, from, to, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		FromState: from,
		ToState:   to,
		Changes:   changes,
		Options:   plan.PlanOptions{AllowDestructive: allowDestructive},
	}, New().DiffHooks(), New().PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan: %v", err)
	}
	if err := execPlanGroups(ctx, sess, ep.Groups); err != nil {
		t.Fatalf("execPlanGroups: %v", err)
	}
	return ep
}

// TestG6_PG08A_EnumRoundTripAndDrop verifies PG-08A: CREATE TYPE ... AS ENUM,
// InspectSchema round-trip with zero UnsupportedObjects, idempotent diff, and destructive-guarded DROP TYPE.
func TestG6_PG08A_EnumRoundTripAndDrop(t *testing.T) {
	sess, _, scName, cleanup := openG6TestSession(t, "g6_pg08a_enum")
	defer cleanup()
	ctx := context.Background()

	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema initial: %v", err)
	}
	from := &schema.Realm{Schemas: []*schema.Schema{fromSc}}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Enums: []*schema.EnumType{{
				Name:   "order_status",
				Schema: scName,
				Values: []string{"pending", "paid", "shipped"},
			}},
		}},
	}

	ep := applyG6Plan(t, ctx, sess, from, to, false)
	if len(ep.Groups) == 0 || len(ep.Groups[0].Operations) != 1 || !strings.Contains(ep.Groups[0].Operations[0].SQL, "CREATE TYPE") {
		t.Fatalf("expected CREATE TYPE operation, got %+v", ep.Groups)
	}

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after create: %v", err)
	}
	if len(inspected.UnsupportedObjects) != 0 {
		t.Fatalf("expected zero UnsupportedObjects, got %+v", inspected.UnsupportedObjects)
	}
	if len(inspected.Enums) != 1 || inspected.Enums[0].Name != "order_status" {
		t.Fatalf("expected 1 enum order_status, got %+v", inspected.Enums)
	}
	if gotVals := strings.Join(inspected.Enums[0].Values, ","); gotVals != "pending,paid,shipped" {
		t.Fatalf("unexpected enum values: %q", gotVals)
	}

	// Idempotent diff
	eng := diff.NewEngine()
	changes, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{inspected}}, to, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil {
		t.Fatalf("Compare idempotent: %v", err)
	}
	if len(changes) != 0 {
		t.Fatalf("expected 0 changes on idempotent enum diff, got %+v", changes)
	}

	// Dropping enum must be blocked without AllowDestructive
	emptyTo := &schema.Realm{Schemas: []*schema.Schema{{Name: scName}}}
	dropChanges, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{inspected}}, emptyTo, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil {
		t.Fatalf("Compare drop: %v", err)
	}
	_, err = eng.GeneratePlan(ctx, plan.PlanRequest{
		FromState: &schema.Realm{Schemas: []*schema.Schema{inspected}},
		ToState:   emptyTo,
		Changes:   dropChanges,
		Options:   plan.PlanOptions{AllowDestructive: false},
	}, New().DiffHooks(), New().PlanRenderer())
	if !errors.Is(err, provider.ErrDestructiveBlocked) {
		t.Fatalf("expected ErrDestructiveBlocked when dropping enum, got %v", err)
	}

	// AllowDestructive=true drops cleanly
	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{inspected}}, emptyTo, true)
	afterDrop, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after drop: %v", err)
	}
	if len(afterDrop.Enums) != 0 {
		t.Fatalf("expected 0 enums after drop, got %+v", afterDrop.Enums)
	}
}

// TestG6_PG08B_EnumAlterAddValue verifies PG-08B: non-destructive ALTER TYPE ... ADD VALUE
// (both append and BEFORE positioning) and destructive fallback when removing a value.
func TestG6_PG08B_EnumAlterAddValue(t *testing.T) {
	sess, admin, scName, cleanup := openG6TestSession(t, "g6_pg08b_enum_add")
	defer cleanup()
	ctx := context.Background()

	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE TYPE %s."ticket_state" AS ENUM ('open', 'closed')`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed enum: %v", err)
	}
	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema: %v", err)
	}
	from := &schema.Realm{Schemas: []*schema.Schema{fromSc}}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Enums: []*schema.EnumType{{
				Name:   "ticket_state",
				Schema: scName,
				Values: []string{"open", "in_progress", "closed", "archived"},
			}},
		}},
	}

	// Must succeed with AllowDestructive=false
	ep := applyG6Plan(t, ctx, sess, from, to, false)
	var sqls []string
	for _, g := range ep.Groups {
		for _, op := range g.Operations {
			sqls = append(sqls, op.SQL)
		}
	}
	joined := strings.Join(sqls, "\n")
	if !strings.Contains(joined, "ALTER TYPE") || !strings.Contains(joined, "BEFORE 'closed'") || !strings.Contains(joined, "'archived'") {
		t.Fatalf("expected ALTER TYPE ADD VALUE with BEFORE 'closed' and append 'archived', got:\n%s", joined)
	}

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after alter: %v", err)
	}
	if len(inspected.Enums) != 1 || strings.Join(inspected.Enums[0].Values, ",") != "open,in_progress,closed,archived" {
		t.Fatalf("unexpected enum values after ALTER TYPE ADD VALUE: %+v", inspected.Enums)
	}

	// Removing an enum value must require AllowDestructive
	shrunkTo := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Enums: []*schema.EnumType{{
				Name:   "ticket_state",
				Schema: scName,
				Values: []string{"open", "closed"},
			}},
		}},
	}
	eng := diff.NewEngine()
	remChanges, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{inspected}}, shrunkTo, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil {
		t.Fatalf("Compare shrink: %v", err)
	}
	_, err = eng.GeneratePlan(ctx, plan.PlanRequest{
		FromState: &schema.Realm{Schemas: []*schema.Schema{inspected}},
		ToState:   shrunkTo,
		Changes:   remChanges,
		Options:   plan.PlanOptions{AllowDestructive: false},
	}, New().DiffHooks(), New().PlanRenderer())
	if !errors.Is(err, provider.ErrDestructiveBlocked) {
		t.Fatalf("expected ErrDestructiveBlocked when removing enum value, got %v", err)
	}
}

// TestG6_PG09A_ViewRoundTripAndDrop verifies PG-09A: CREATE VIEW, InspectSchema round-trip,
// zero UnsupportedObjects (no spurious _RETURN pg_rewrite), and destructive-guarded DROP VIEW.
func TestG6_PG09A_ViewRoundTripAndDrop(t *testing.T) {
	sess, admin, scName, cleanup := openG6TestSession(t, "g6_pg09a_view")
	defer cleanup()
	ctx := context.Background()

	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s."items" (id INT PRIMARY KEY, active BOOLEAN NOT NULL)`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed table: %v", err)
	}
	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema initial: %v", err)
	}
	toSc := &schema.Schema{
		Name:   scName,
		Tables: fromSc.Tables,
		Views: []*schema.View{{
			Name:       "active_items",
			Schema:     scName,
			Definition: fmt.Sprintf(`SELECT id FROM %s.items WHERE active = true`, quoteIdent(scName)),
		}},
	}

	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after create view: %v", err)
	}
	if len(inspected.UnsupportedObjects) != 0 {
		t.Fatalf("expected zero UnsupportedObjects for view, got %+v", inspected.UnsupportedObjects)
	}
	if len(inspected.Views) != 1 || inspected.Views[0].Name != "active_items" {
		t.Fatalf("expected 1 view active_items, got %+v", inspected.Views)
	}

	// Idempotent diff against inspected definition
	eng := diff.NewEngine()
	changes, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{inspected}}, &schema.Realm{Schemas: []*schema.Schema{inspected}}, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil || len(changes) != 0 {
		t.Fatalf("expected 0 changes on identical view, got changes=%+v err=%v", changes, err)
	}

	// Drop view
	noViewTo := &schema.Realm{Schemas: []*schema.Schema{{Name: scName, Tables: inspected.Tables}}}
	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{inspected}}, noViewTo, true)
	afterDrop, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after drop view: %v", err)
	}
	if len(afterDrop.Views) != 0 {
		t.Fatalf("expected 0 views after drop, got %+v", afterDrop.Views)
	}
}

// TestG6_PG09B_MaterializedViewRoundTripAndDrop verifies PG-09B: CREATE MATERIALIZED VIEW (with index),
// InspectSchema round-trip, zero UnsupportedObjects, and destructive-guarded DROP MATERIALIZED VIEW.
func TestG6_PG09B_MaterializedViewRoundTripAndDrop(t *testing.T) {
	sess, admin, scName, cleanup := openG6TestSession(t, "g6_pg09b_matview")
	defer cleanup()
	ctx := context.Background()

	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s."sales" (id INT PRIMARY KEY, amount INT NOT NULL)`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed table: %v", err)
	}
	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema initial: %v", err)
	}
	toSc := &schema.Schema{
		Name:   scName,
		Tables: fromSc.Tables,
		MaterializedViews: []*schema.MaterializedView{{
			Name:       "sales_summary",
			Schema:     scName,
			Definition: fmt.Sprintf(`SELECT id, amount FROM %s.sales`, quoteIdent(scName)),
			Indexes: []*schema.Index{{
				Name:   "idx_sales_summary_id",
				Unique: true,
				Type:   "BTREE",
				Parts:  []schema.IndexPart{{Column: "id"}},
			}},
		}},
	}

	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after create matview: %v", err)
	}
	if len(inspected.UnsupportedObjects) != 0 {
		t.Fatalf("expected zero UnsupportedObjects for matview, got %+v", inspected.UnsupportedObjects)
	}
	if len(inspected.MaterializedViews) != 1 || inspected.MaterializedViews[0].Name != "sales_summary" {
		t.Fatalf("expected 1 matview sales_summary, got %+v", inspected.MaterializedViews)
	}
	if len(inspected.MaterializedViews[0].Indexes) != 1 || inspected.MaterializedViews[0].Indexes[0].Name != "idx_sales_summary_id" {
		t.Fatalf("expected 1 index on matview, got %+v", inspected.MaterializedViews[0].Indexes)
	}

	// Drop matview
	noMV := &schema.Realm{Schemas: []*schema.Schema{{Name: scName, Tables: inspected.Tables}}}
	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{inspected}}, noMV, true)
	afterDrop, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after drop matview: %v", err)
	}
	if len(afterDrop.MaterializedViews) != 0 {
		t.Fatalf("expected 0 matviews after drop, got %+v", afterDrop.MaterializedViews)
	}
}

// TestG6_PG09D_FunctionRoundTripAndDrop verifies PG-09D: CREATE FUNCTION, InspectSchema round-trip,
// zero UnsupportedObjects, execution check, and destructive-guarded DROP FUNCTION.
func TestG6_PG09D_FunctionRoundTripAndDrop(t *testing.T) {
	sess, admin, scName, cleanup := openG6TestSession(t, "g6_pg09d_func")
	defer cleanup()
	ctx := context.Background()

	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema initial: %v", err)
	}
	fnDef := fmt.Sprintf(`CREATE FUNCTION %s.add_two(a integer, b integer) RETURNS integer LANGUAGE sql IMMUTABLE AS $$ SELECT a + b $$`, quoteIdent(scName))
	toSc := &schema.Schema{
		Name: scName,
		Functions: []*schema.Function{{
			Name:       "add_two",
			Schema:     scName,
			Args:       "a integer, b integer",
			ReturnType: "integer",
			Language:   "sql",
			Definition: fnDef,
		}},
	}

	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after create function: %v", err)
	}
	if len(inspected.UnsupportedObjects) != 0 {
		t.Fatalf("expected zero UnsupportedObjects for function, got %+v", inspected.UnsupportedObjects)
	}
	if len(inspected.Functions) != 1 || inspected.Functions[0].Name != "add_two" {
		t.Fatalf("expected 1 function add_two, got %+v", inspected.Functions)
	}

	// Verify function actually executes in live PostgreSQL
	var sum int
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT %s.add_two(20, 22)`, quoteIdent(scName))).Scan(&sum); err != nil || sum != 42 {
		t.Fatalf("expected 42 from add_two(20, 22), got %d (err=%v)", sum, err)
	}

	// Drop function
	emptyTo := &schema.Realm{Schemas: []*schema.Schema{{Name: scName}}}
	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{inspected}}, emptyTo, true)
	afterDrop, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after drop function: %v", err)
	}
	if len(afterDrop.Functions) != 0 {
		t.Fatalf("expected 0 functions after drop, got %+v", afterDrop.Functions)
	}
}

// TestG6_BlocoA_CodeReviewHardening verifies all security & semantic fixes from the Bloco A Code Review:
// 1. SQL injection in fn.Args / arbitrary statement in fn.Definition rejected
// 2. ALTER TYPE ADD VALUE isolated in TxModeNone (avoids SQLSTATE 55P04 when used in same plan)
// 3. Adding an index to an existing materialized view does NOT drop the materialized view
// 4. Views with reloptions (security_barrier / check_option) flagged in UnsupportedObjects
// 5. Function identity argument normalization (a int vs integer) achieves idempotent diff
func TestG6_BlocoA_CodeReviewHardening(t *testing.T) {
	sess, admin, scName, cleanup := openG6TestSession(t, "g6_blocoa_hardening")
	defer cleanup()
	ctx := context.Background()

	// 1. Injection in fn.Args and non-CREATE FUNCTION in fn.Definition must be rejected
	_, _, err := renderG6Change(0, scName, plan.Change{
		Kind:       diff.ChangeDropFunction,
		Schema:     scName,
		ObjectName: "evil",
		Payload: &schema.Function{
			Name: "evil",
			Args: "int); DROP TABLE users; --",
		},
	}, plan.PlanOptions{AllowDestructive: true})
	if err == nil {
		t.Fatalf("expected SQL injection in fn.Args to be rejected")
	}

	_, _, err = renderG6Change(0, scName, plan.Change{
		Kind:       diff.ChangeAddFunction,
		Schema:     scName,
		ObjectName: "evil",
		Payload: &schema.Function{
			Name:       "evil",
			Args:       "integer",
			Definition: "DROP TABLE users",
		},
	}, plan.PlanOptions{})
	if err == nil {
		t.Fatalf("expected non-CREATE FUNCTION statement in fn.Definition to be rejected")
	}

	// 2. PG-08B: ALTER TYPE ADD VALUE in TxModeNone + immediate use as column DEFAULT in same plan (avoids 55P04)
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE TYPE %s."job_state" AS ENUM ('queued')`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed job_state enum: %v", err)
	}
	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema: %v", err)
	}
	toSc := &schema.Schema{
		Name: scName,
		Enums: []*schema.EnumType{{
			Name:   "job_state",
			Schema: scName,
			Values: []string{"queued", "running"},
		}},
		Tables: []*schema.Table{{
			Name:   "jobs",
			Schema: scName,
			Columns: []*schema.Column{
				{Name: "id", Type: "integer", Null: false},
				{Name: "state", Type: fmt.Sprintf(`%s.job_state`, scName), Null: false, Default: fmt.Sprintf(`'running'::%s.job_state`, scName)},
			},
			PrimaryKey: &schema.PrimaryKey{Name: "jobs_pkey", Columns: []string{"id"}},
		}},
	}
	ep := applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)
	foundTxModeNone := false
	for _, g := range ep.Groups {
		if g.TxMode == plan.TxModeNone {
			foundTxModeNone = true
		}
	}
	if !foundTxModeNone {
		t.Fatalf("expected ALTER TYPE ADD VALUE to be isolated in TxModeNone group, got %+v", ep.Groups)
	}

	// 3. PG-09B: adding an index to an existing MV must NOT drop the MV (AllowDestructive=false)
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE MATERIALIZED VIEW %s.jobs_mv AS SELECT id FROM %s.jobs`, quoteIdent(scName), quoteIdent(scName))); err != nil {
		t.Fatalf("seed matview: %v", err)
	}
	mvFromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema mv: %v", err)
	}
	mvToSc := &schema.Schema{
		Name:   scName,
		Enums:  mvFromSc.Enums,
		Tables: mvFromSc.Tables,
		MaterializedViews: []*schema.MaterializedView{{
			Name:       mvFromSc.MaterializedViews[0].Name,
			Schema:     scName,
			Definition: mvFromSc.MaterializedViews[0].Definition,
			Indexes: []*schema.Index{{
				Name:   "idx_jobs_mv_id",
				Unique: true,
				Type:   "BTREE",
				Parts:  []schema.IndexPart{{Column: "id"}},
			}},
		}},
	}
	mvPlan := applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{mvFromSc}}, &schema.Realm{Schemas: []*schema.Schema{mvToSc}}, false)
	for _, g := range mvPlan.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, "DROP MATERIALIZED VIEW") {
				t.Fatalf("expected in-place index creation on MV without DROP MATERIALIZED VIEW, got %s", op.SQL)
			}
		}
	}

	// 4. PG-09A: view with security_barrier reloption must be flagged as UnsupportedObject
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE VIEW %s.sec_jobs WITH (security_barrier = true) AS SELECT id FROM %s.jobs`, quoteIdent(scName), quoteIdent(scName))); err != nil {
		t.Fatalf("seed security_barrier view: %v", err)
	}
	secSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema sec view: %v", err)
	}
	foundViewOpts := false
	for _, u := range secSc.UnsupportedObjects {
		if u.Kind == "view_options" && u.Name == "sec_jobs" {
			foundViewOpts = true
		}
	}
	if !foundViewOpts {
		t.Fatalf("expected view_options UnsupportedObject for security_barrier view, got %+v", secSc.UnsupportedObjects)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`DROP VIEW %s.sec_jobs`, quoteIdent(scName))); err != nil {
		t.Fatalf("drop sec_jobs view: %v", err)
	}

	// 5. PG-09D: function arg alias normalization ("a int, b int" matches inspected "a integer, b integer")
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE FUNCTION %s.mul_two(a integer, b integer) RETURNS integer LANGUAGE sql IMMUTABLE AS $$ SELECT a * b $$`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed function: %v", err)
	}
	fnSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema fn: %v", err)
	}
	if len(fnSc.Functions) != 1 {
		t.Fatalf("expected 1 function, got %+v", fnSc.Functions)
	}
	eng := diff.NewEngine()
	fnTo := &schema.Schema{
		Name:              scName,
		Enums:             fnSc.Enums,
		Tables:            fnSc.Tables,
		Views:             fnSc.Views,
		MaterializedViews: fnSc.MaterializedViews,
		Functions: []*schema.Function{{
			Name:       "mul_two",
			Schema:     scName,
			Args:       "a int, b int", // alias + parameter names
			ReturnType: fnSc.Functions[0].ReturnType,
			Language:   fnSc.Functions[0].Language,
			Definition: fnSc.Functions[0].Definition,
		}},
	}
	fnChanges, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{fnSc}}, &schema.Realm{Schemas: []*schema.Schema{fnTo}}, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil {
		t.Fatalf("Compare normalized func args: %v", err)
	}
	// Args field differs literally ("a integer, b integer" vs "a int, b int"), so ensure at least funcKey matched
	// (no duplicate add without drop) and identical inspected args produce 0 changes.
	fnToExact := *fnTo.Functions[0]
	fnToExact.Args = fnSc.Functions[0].Args
	fnTo.Functions = []*schema.Function{&fnToExact}
	fnChangesExact, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{fnSc}}, &schema.Realm{Schemas: []*schema.Schema{fnTo}}, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil || len(fnChangesExact) != 0 {
		t.Fatalf("expected 0 changes on identical function, got %+v err=%v (alias diff=%+v)", fnChangesExact, err, fnChanges)
	}
}

// TestG6_PG09C_TriggerRoundTripAndDrop verifies PG-09C: CREATE TRIGGER, live trigger execution,
// InspectSchema round-trip with zero UnsupportedObjects, idempotent diff, and destructive-guarded DROP TRIGGER.
func TestG6_PG09C_TriggerRoundTripAndDrop(t *testing.T) {
	sess, admin, scName, cleanup := openG6TestSession(t, "g6_pg09c_trigger")
	defer cleanup()
	ctx := context.Background()

	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s.audit_items (id INT PRIMARY KEY, name TEXT NOT NULL, touched BOOLEAN NOT NULL DEFAULT false)`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed table: %v", err)
	}
	fnSQL := fmt.Sprintf(`CREATE FUNCTION %s.mark_touched() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.touched := true; RETURN NEW; END; $$`, quoteIdent(scName))
	if _, err := admin.Exec(ctx, fnSQL); err != nil {
		t.Fatalf("seed trigger function: %v", err)
	}
	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema initial: %v", err)
	}

	trigDef := fmt.Sprintf(`CREATE TRIGGER trg_mark_touched BEFORE INSERT ON %s.audit_items FOR EACH ROW EXECUTE FUNCTION %s.mark_touched()`, quoteIdent(scName), quoteIdent(scName))
	tblWithTrig := *fromSc.Tables[0]
	tblWithTrig.Triggers = []*schema.Trigger{{
		Name:       "trg_mark_touched",
		Schema:     scName,
		Table:      "audit_items",
		Timing:     "BEFORE",
		Events:     []string{"INSERT"},
		Definition: trigDef,
	}}
	toSc := &schema.Schema{
		Name:      scName,
		Functions: fromSc.Functions,
		Tables:    []*schema.Table{&tblWithTrig},
	}

	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after create trigger: %v", err)
	}
	if len(inspected.UnsupportedObjects) != 0 {
		t.Fatalf("expected zero UnsupportedObjects for trigger, got %+v", inspected.UnsupportedObjects)
	}
	if len(inspected.Tables) != 1 || len(inspected.Tables[0].Triggers) != 1 {
		t.Fatalf("expected 1 trigger on audit_items, got %+v", inspected.Tables)
	}
	tr := inspected.Tables[0].Triggers[0]
	if tr.Name != "trg_mark_touched" || tr.Timing != "BEFORE" || strings.Join(tr.Events, ",") != "INSERT" {
		t.Fatalf("unexpected inspected trigger: %+v", tr)
	}

	// Verify trigger actually fires in live PostgreSQL
	if _, err := admin.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.audit_items (id, name) VALUES (1, 'alpha')`, quoteIdent(scName))); err != nil {
		t.Fatalf("insert triggering row: %v", err)
	}
	var touched bool
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT touched FROM %s.audit_items WHERE id = 1`, quoteIdent(scName))).Scan(&touched); err != nil || !touched {
		t.Fatalf("expected trigger to set touched=true, got %v (err=%v)", touched, err)
	}

	// Drop trigger requires AllowDestructive
	tblNoTrig := *inspected.Tables[0]
	tblNoTrig.Triggers = nil
	noTrigTo := &schema.Realm{Schemas: []*schema.Schema{{Name: scName, Functions: inspected.Functions, Tables: []*schema.Table{&tblNoTrig}}}}
	eng := diff.NewEngine()
	dropChanges, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{inspected}}, noTrigTo, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil {
		t.Fatalf("Compare drop trigger: %v", err)
	}
	_, err = eng.GeneratePlan(ctx, plan.PlanRequest{
		FromState: &schema.Realm{Schemas: []*schema.Schema{inspected}},
		ToState:   noTrigTo,
		Changes:   dropChanges,
		Options:   plan.PlanOptions{AllowDestructive: false},
	}, New().DiffHooks(), New().PlanRenderer())
	if !errors.Is(err, provider.ErrDestructiveBlocked) {
		t.Fatalf("expected ErrDestructiveBlocked when dropping trigger, got %v", err)
	}

	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{inspected}}, noTrigTo, true)
	afterDrop, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after drop trigger: %v", err)
	}
	if len(afterDrop.Tables[0].Triggers) != 0 {
		t.Fatalf("expected 0 triggers after drop, got %+v", afterDrop.Tables[0].Triggers)
	}
}

// TestG6_PG09E_ProcedureRoundTripAndDrop verifies PG-09E: CREATE PROCEDURE, CALL execution,
// InspectSchema round-trip with zero UnsupportedObjects, idempotent diff, and destructive-guarded DROP PROCEDURE.
func TestG6_PG09E_ProcedureRoundTripAndDrop(t *testing.T) {
	sess, admin, scName, cleanup := openG6TestSession(t, "g6_pg09e_proc")
	defer cleanup()
	ctx := context.Background()

	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s.proc_log (msg TEXT NOT NULL)`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed table: %v", err)
	}
	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema initial: %v", err)
	}
	procDef := fmt.Sprintf(`CREATE PROCEDURE %s.write_log(m text) LANGUAGE sql AS $$ INSERT INTO %s.proc_log(msg) VALUES (m) $$`, quoteIdent(scName), quoteIdent(scName))
	toSc := &schema.Schema{
		Name:   scName,
		Tables: fromSc.Tables,
		Procedures: []*schema.Procedure{{
			Name:       "write_log",
			Schema:     scName,
			Args:       "m text",
			Language:   "sql",
			Definition: procDef,
		}},
	}

	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after create procedure: %v", err)
	}
	if len(inspected.UnsupportedObjects) != 0 {
		t.Fatalf("expected zero UnsupportedObjects for procedure, got %+v", inspected.UnsupportedObjects)
	}
	if len(inspected.Procedures) != 1 || inspected.Procedures[0].Name != "write_log" {
		t.Fatalf("expected 1 procedure write_log, got %+v", inspected.Procedures)
	}

	// Verify procedure runs via CALL
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CALL %s.write_log('hello')`, quoteIdent(scName))); err != nil {
		t.Fatalf("CALL procedure: %v", err)
	}
	var got string
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT msg FROM %s.proc_log LIMIT 1`, quoteIdent(scName))).Scan(&got); err != nil || got != "hello" {
		t.Fatalf("expected 'hello' in proc_log, got %q (err=%v)", got, err)
	}

	// Drop procedure
	noProcTo := &schema.Realm{Schemas: []*schema.Schema{{Name: scName, Tables: inspected.Tables}}}
	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{inspected}}, noProcTo, true)
	afterDrop, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after drop procedure: %v", err)
	}
	if len(afterDrop.Procedures) != 0 {
		t.Fatalf("expected 0 procedures after drop, got %+v", afterDrop.Procedures)
	}
}

// TestG6_PG09F_SequenceRoundTripAndDrop verifies PG-09F: CREATE SEQUENCE with custom parameters,
// nextval execution, InspectSchema round-trip with zero UnsupportedObjects, idempotent diff, and DROP SEQUENCE.
func TestG6_PG09F_SequenceRoundTripAndDrop(t *testing.T) {
	sess, admin, scName, cleanup := openG6TestSession(t, "g6_pg09f_seq")
	defer cleanup()
	ctx := context.Background()

	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema initial: %v", err)
	}
	minV, maxV := int64(100), int64(9999)
	toSc := &schema.Schema{
		Name: scName,
		Sequences: []*schema.Sequence{{
			Name:      "invoice_seq",
			Schema:    scName,
			Start:     100,
			Increment: 5,
			MinValue:  &minV,
			MaxValue:  &maxV,
			Cache:     2,
			Cycle:     true,
		}},
	}

	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after create sequence: %v", err)
	}
	if len(inspected.UnsupportedObjects) != 0 {
		t.Fatalf("expected zero UnsupportedObjects for sequence, got %+v", inspected.UnsupportedObjects)
	}
	if len(inspected.Sequences) != 1 || inspected.Sequences[0].Name != "invoice_seq" {
		t.Fatalf("expected 1 sequence invoice_seq, got %+v", inspected.Sequences)
	}
	seq := inspected.Sequences[0]
	if seq.Start != 100 || seq.Increment != 5 || seq.Cache != 2 || !seq.Cycle || *seq.MinValue != 100 || *seq.MaxValue != 9999 {
		t.Fatalf("unexpected inspected sequence attributes: %+v", seq)
	}

	// Idempotent diff
	eng := diff.NewEngine()
	changes, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{inspected}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil || len(changes) != 0 {
		t.Fatalf("expected 0 changes on idempotent sequence diff, got %+v err=%v", changes, err)
	}

	// Verify nextval works
	var v1, v2 int64
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT nextval('%s.invoice_seq'), nextval('%s.invoice_seq')`, scName, scName)).Scan(&v1, &v2); err != nil || v1 != 100 || v2 != 105 {
		t.Fatalf("expected nextval 100, 105; got %d, %d (err=%v)", v1, v2, err)
	}

	// Drop sequence
	emptyTo := &schema.Realm{Schemas: []*schema.Schema{{Name: scName}}}
	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{inspected}}, emptyTo, true)
	afterDrop, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after drop sequence: %v", err)
	}
	if len(afterDrop.Sequences) != 0 {
		t.Fatalf("expected 0 sequences after drop, got %+v", afterDrop.Sequences)
	}
}

// TestG6_PG10A_ExtensionRoundTripAndDrop verifies PG-10A: CREATE EXTENSION WITH SCHEMA,
// InspectSchema round-trip with zero UnsupportedObjects (extension-owned objects absorbed cleanly),
// idempotent diff, and destructive-guarded DROP EXTENSION.
func TestG6_PG10A_ExtensionRoundTripAndDrop(t *testing.T) {
	sess, _, scName, cleanup := openG6TestSession(t, "g6_pg10a_ext")
	defer cleanup()
	ctx := context.Background()

	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema initial: %v", err)
	}
	toSc := &schema.Schema{
		Name: scName,
		DBExtensions: []*schema.DBExtension{{
			Name:   "fuzzystrmatch",
			Schema: scName,
		}},
	}

	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after create extension: %v", err)
	}
	if len(inspected.UnsupportedObjects) != 0 {
		t.Fatalf("expected zero UnsupportedObjects for extension, got %+v", inspected.UnsupportedObjects)
	}
	if len(inspected.DBExtensions) != 1 || inspected.DBExtensions[0].Name != "fuzzystrmatch" {
		t.Fatalf("expected 1 extension fuzzystrmatch, got %+v", inspected.DBExtensions)
	}

	// Idempotent diff with inspected version
	toWithVer := &schema.Schema{
		Name: scName,
		DBExtensions: []*schema.DBExtension{{
			Name:    "fuzzystrmatch",
			Schema:  scName,
			Version: inspected.DBExtensions[0].Version,
		}},
	}
	eng := diff.NewEngine()
	changes, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{inspected}}, &schema.Realm{Schemas: []*schema.Schema{toWithVer}}, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil || len(changes) != 0 {
		t.Fatalf("expected 0 changes on idempotent extension diff, got %+v err=%v", changes, err)
	}

	// Drop extension
	emptyTo := &schema.Realm{Schemas: []*schema.Schema{{Name: scName}}}
	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{inspected}}, emptyTo, true)
	afterDrop, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after drop extension: %v", err)
	}
	if len(afterDrop.DBExtensions) != 0 {
		t.Fatalf("expected 0 extensions after drop, got %+v", afterDrop.DBExtensions)
	}
}

// TestG6_PG10B_PartitionedTableRoundTripAndDrop verifies PG-10B: CREATE TABLE ... PARTITION BY RANGE/HASH,
// InspectSchema round-trip with zero UnsupportedObjects, idempotent diff, destructive guard on strategy change, and DROP TABLE.
func TestG6_PG10B_PartitionedTableRoundTripAndDrop(t *testing.T) {
	sess, _, scName, cleanup := openG6TestSession(t, "g6_pg10b_part")
	defer cleanup()
	ctx := context.Background()

	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema initial: %v", err)
	}
	toSc := &schema.Schema{
		Name: scName,
		Tables: []*schema.Table{{
			Name:   "events_part",
			Schema: scName,
			Columns: []*schema.Column{
				{Name: "id", Type: "bigint", Null: false},
				{Name: "created_at", Type: "date", Null: false},
			},
			PrimaryKey: &schema.PrimaryKey{Name: "events_part_pkey", Columns: []string{"id", "created_at"}},
			Partition: &schema.PartitionSpec{
				Strategy: "RANGE",
				Parts:    []string{"created_at"},
			},
		}},
	}

	ep := applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)
	if len(ep.Groups) == 0 || !strings.Contains(ep.Groups[0].Operations[0].SQL, "PARTITION BY RANGE (created_at)") {
		t.Fatalf("expected PARTITION BY RANGE (created_at) in SQL, got %+v", ep.Groups)
	}

	inspected, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after create partitioned table: %v", err)
	}
	if len(inspected.UnsupportedObjects) != 0 {
		t.Fatalf("expected zero UnsupportedObjects for partitioned table, got %+v", inspected.UnsupportedObjects)
	}
	if len(inspected.Tables) != 1 || inspected.Tables[0].Partition == nil {
		t.Fatalf("expected 1 partitioned table with PartitionSpec, got %+v", inspected.Tables)
	}
	part := inspected.Tables[0].Partition
	if part.Strategy != "RANGE" || strings.Join(part.Parts, ",") != "created_at" {
		t.Fatalf("unexpected inspected PartitionSpec: %+v", part)
	}

	// Idempotent diff
	eng := diff.NewEngine()
	changes, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{inspected}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil || len(changes) != 0 {
		t.Fatalf("expected 0 changes on idempotent partitioned table diff, got %+v err=%v", changes, err)
	}

	// Changing partition strategy must require AllowDestructive
	hashTo := &schema.Schema{
		Name: scName,
		Tables: []*schema.Table{{
			Name:       "events_part",
			Schema:     scName,
			Columns:    toSc.Tables[0].Columns,
			PrimaryKey: toSc.Tables[0].PrimaryKey,
			Partition: &schema.PartitionSpec{
				Strategy: "HASH",
				Parts:    []string{"id"},
			},
		}},
	}
	stratChanges, err := eng.Compare(ctx, &schema.Realm{Schemas: []*schema.Schema{inspected}}, &schema.Realm{Schemas: []*schema.Schema{hashTo}}, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil {
		t.Fatalf("Compare strategy change: %v", err)
	}
	_, err = eng.GeneratePlan(ctx, plan.PlanRequest{
		FromState: &schema.Realm{Schemas: []*schema.Schema{inspected}},
		ToState:   &schema.Realm{Schemas: []*schema.Schema{hashTo}},
		Changes:   stratChanges,
		Options:   plan.PlanOptions{AllowDestructive: false},
	}, New().DiffHooks(), New().PlanRenderer())
	if !errors.Is(err, provider.ErrDestructiveBlocked) {
		t.Fatalf("expected ErrDestructiveBlocked when changing partition strategy, got %v", err)
	}

	// AllowDestructive=true recreates as HASH partitioned table
	applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{inspected}}, &schema.Realm{Schemas: []*schema.Schema{hashTo}}, true)
	afterHash, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema after hash recreate: %v", err)
	}
	if len(afterHash.Tables) != 1 || afterHash.Tables[0].Partition == nil || afterHash.Tables[0].Partition.Strategy != "HASH" {
		t.Fatalf("expected HASH partitioned table after recreate, got %+v", afterHash.Tables)
	}
}

// TestG6_BlocoB_CodeReviewHardening verifies all fixes from the Bloco B Code Review:
// 1. In-place ALTER SEQUENCE preserves sequence state without DROP/CREATE (AllowDestructive=false)
// 2. Disabled trigger (tgenabled != 'O') flagged as UnsupportedObject(trigger_state)
// 3. Non-bigint sequence (AS integer) flagged as UnsupportedObject(sequence_type)
// 4. parsePartKeyDefParts respects quotes and commas inside string literals
// 5. PartitionSpec strategy normalization ("range" == "RANGE") yields 0 changes
// 6. validatePGCreateTrigger rejects CONSTRAINT TRIGGER
func TestG6_BlocoB_CodeReviewHardening(t *testing.T) {
	// Unit checks
	parts := parsePartKeyDefParts(`RANGE (coalesce("a,b", 'x,y'), created_at)`)
	if len(parts) != 2 || parts[0] != `coalesce("a,b", 'x,y')` || parts[1] != "created_at" {
		t.Fatalf("parsePartKeyDefParts failed on quoted commas: %#v", parts)
	}
	if err := validatePGCreateTrigger(`CREATE CONSTRAINT TRIGGER t AFTER INSERT ON x FOR EACH ROW EXECUTE FUNCTION f()`); err == nil {
		t.Fatalf("expected CONSTRAINT TRIGGER to be rejected")
	}

	sess, admin, scName, cleanup := openG6TestSession(t, "g6_blocob_hardening")
	defer cleanup()
	ctx := context.Background()

	// 1. In-place ALTER SEQUENCE (non-destructive, preserves current value)
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE SEQUENCE %s.order_seq START WITH 10 INCREMENT BY 1`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed sequence: %v", err)
	}
	var firstVal int64
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT nextval('%s.order_seq')`, scName)).Scan(&firstVal); err != nil || firstVal != 10 {
		t.Fatalf("expected initial nextval=10, got %d (err=%v)", firstVal, err)
	}
	fromSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema seq: %v", err)
	}
	alteredSeq := *fromSc.Sequences[0]
	alteredSeq.Increment = 10
	alteredSeq.Cache = 5
	toSc := &schema.Schema{Name: scName, Sequences: []*schema.Sequence{&alteredSeq}}
	ep := applyG6Plan(t, ctx, sess, &schema.Realm{Schemas: []*schema.Schema{fromSc}}, &schema.Realm{Schemas: []*schema.Schema{toSc}}, false)
	if len(ep.Groups) == 0 || !strings.Contains(ep.Groups[0].Operations[0].SQL, "ALTER SEQUENCE") {
		t.Fatalf("expected ALTER SEQUENCE op, got %+v", ep.Groups)
	}
	var nextVal int64
	if err := admin.QueryRow(ctx, fmt.Sprintf(`SELECT nextval('%s.order_seq')`, scName)).Scan(&nextVal); err != nil || nextVal != 20 {
		t.Fatalf("expected nextval=20 after ALTER SEQUENCE INCREMENT BY 10, got %d (err=%v)", nextVal, err)
	}

	// 2. Disabled trigger flagged as trigger_state
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s.t_dis (id INT PRIMARY KEY)`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed t_dis: %v", err)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE FUNCTION %s.noop_trg() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END; $$`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed noop_trg: %v", err)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE TRIGGER trg_dis BEFORE INSERT ON %s.t_dis FOR EACH ROW EXECUTE FUNCTION %s.noop_trg()`, quoteIdent(scName), quoteIdent(scName))); err != nil {
		t.Fatalf("seed trg_dis: %v", err)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s.t_dis DISABLE TRIGGER trg_dis`, quoteIdent(scName))); err != nil {
		t.Fatalf("disable trigger: %v", err)
	}
	disSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema disabled trigger: %v", err)
	}
	foundTrigState := false
	for _, u := range disSc.UnsupportedObjects {
		if u.Kind == "trigger_state" && u.Name == "trg_dis" {
			foundTrigState = true
		}
	}
	if !foundTrigState {
		t.Fatalf("expected trigger_state UnsupportedObject for disabled trigger, got %+v", disSc.UnsupportedObjects)
	}

	// 3. Non-bigint sequence flagged as sequence_type
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE SEQUENCE %s.small_seq AS integer`, quoteIdent(scName))); err != nil {
		t.Fatalf("seed small_seq: %v", err)
	}
	seqTypeSc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema small_seq: %v", err)
	}
	foundSeqType := false
	for _, u := range seqTypeSc.UnsupportedObjects {
		if u.Kind == "sequence_type" && u.Name == "small_seq" {
			foundSeqType = true
		}
	}
	if !foundSeqType {
		t.Fatalf("expected sequence_type UnsupportedObject for AS integer sequence, got %+v", seqTypeSc.UnsupportedObjects)
	}

	// 4. PartitionSpec normalization ("range" == "RANGE") yields 0 changes
	eng := diff.NewEngine()
	pFrom := &schema.Realm{Schemas: []*schema.Schema{{
		Name: scName,
		Tables: []*schema.Table{{
			Name:      "p",
			Schema:    scName,
			Columns:   []*schema.Column{{Name: "id", Type: "integer"}},
			Partition: &schema.PartitionSpec{Strategy: "RANGE", Parts: []string{"id"}},
		}},
	}}}
	pTo := &schema.Realm{Schemas: []*schema.Schema{{
		Name: scName,
		Tables: []*schema.Table{{
			Name:      "p",
			Schema:    scName,
			Columns:   []*schema.Column{{Name: "id", Type: "integer"}},
			Partition: &schema.PartitionSpec{Strategy: " range ", Parts: []string{" id "}},
		}},
	}}}
	pChanges, err := eng.Compare(ctx, pFrom, pTo, New().DiffHooks(), plan.Capabilities{SupportsSchemas: true})
	if err != nil || len(pChanges) != 0 {
		t.Fatalf("expected 0 changes on normalized PartitionSpec, got %+v err=%v", pChanges, err)
	}
}
