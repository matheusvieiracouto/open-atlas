package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

func livePGDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: STRATUM_TEST_PG_URL not set")
	}
	return dsn
}

func execPlanGroups(ctx context.Context, sess provider.Session, groups []plan.PlanGroup) error {
	for _, g := range groups {
		if len(g.Operations) == 0 {
			continue
		}
		if g.TxMode == plan.TxModeNone {
			for _, op := range g.Operations {
				if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
					return fmt.Errorf("op %s (%s): %w", op.ID, op.SQL, err)
				}
			}
			continue
		}
		tx, err := sess.Executor().BeginAtomic(ctx)
		if err != nil {
			return err
		}
		for _, op := range g.Operations {
			if err := tx.Exec(ctx, op.SQL); err != nil {
				_ = tx.Rollback(ctx)
				return fmt.Errorf("op %s (%s): %w", op.ID, op.SQL, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

func countPlanOps(ep *plan.ExecutionPlan) int {
	n := 0
	for _, g := range ep.Groups {
		n += len(g.Operations)
	}
	return n
}

func TestG5_PG01A_SchemasCreateAndDrop(t *testing.T) {
	dsn := livePGDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}

	const testSchema = "g5_analytics_schema"
	_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoteIdent(testSchema)))
	defer func() {
		_ = sess.Executor().ExecNonTx(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoteIdent(testSchema)))
	}()

	// 1. Inspect current realm and build target realm adding the new schema + a table inside it.
	fromRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm(before): %v", err)
	}
	for _, sc := range fromRealm.Schemas {
		if sc.Name == testSchema {
			t.Fatalf("schema %q should not exist before test", testSchema)
		}
	}

	toRealm := &schema.Realm{
		Schemas: append([]*schema.Schema{}, fromRealm.Schemas...),
	}
	toRealm.Schemas = append(toRealm.Schemas, &schema.Schema{
		Name: testSchema,
		Tables: []*schema.Table{
			{
				Schema: testSchema,
				Name:   "events",
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{Name: "kind", Type: "text", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Name: "events_pkey", Columns: []string{"id"}},
			},
		},
	})

	eng := diff.NewEngine()
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    "0.1.0-g5",
		TargetIdentity: id,
		FromState:      fromRealm,
		ToState:        toRealm,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan(create schema): %v", err)
	}
	hasCreateSchema := false
	for _, g := range ep.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, fmt.Sprintf(`CREATE SCHEMA %s`, quoteIdent(testSchema))) {
				hasCreateSchema = true
			}
		}
	}
	if !hasCreateSchema {
		t.Fatalf("expected CREATE SCHEMA %q in generated plan, got: %+v", testSchema, ep.Groups)
	}
	if err := execPlanGroups(ctx, sess, ep.Groups); err != nil {
		t.Fatalf("execPlanGroups(create schema): %v", err)
	}

	// 2. Re-inspect live PG 19.0: schema & table must exist and diff must be empty.
	afterCreate, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm(after create): %v", err)
	}
	foundSchema := false
	for _, sc := range afterCreate.Schemas {
		if sc.Name == testSchema {
			foundSchema = true
			if len(sc.Tables) != 1 || sc.Tables[0].Name != "events" {
				t.Fatalf("expected 1 table 'events' in %q, got %+v", testSchema, sc.Tables)
			}
		}
	}
	if !foundSchema {
		t.Fatalf("expected schema %q in live PostgreSQL after CREATE SCHEMA", testSchema)
	}

	noopPlan, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    "0.1.0-g5",
		TargetIdentity: id,
		FromState:      afterCreate,
		ToState:        toRealm,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan(idempotent): %v", err)
	}
	if countPlanOps(noopPlan) != 0 {
		t.Fatalf("expected 0 ops after CREATE SCHEMA round-trip, got: %+v", noopPlan.Groups)
	}

	// 3. Drop schema: blocked when AllowDestructive=false, executed when AllowDestructive=true.
	if _, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    "0.1.0-g5",
		TargetIdentity: id,
		FromState:      afterCreate,
		ToState:        fromRealm,
		Options:        plan.PlanOptions{AllowDestructive: false},
	}, p.DiffHooks(), p.PlanRenderer()); !errors.Is(err, provider.ErrDestructiveBlocked) {
		t.Fatalf("expected ErrDestructiveBlocked when AllowDestructive=false, got: %v", err)
	}

	dropPlan, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    "0.1.0-g5",
		TargetIdentity: id,
		FromState:      afterCreate,
		ToState:        fromRealm,
		Options:        plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan(drop schema): %v", err)
	}
	hasDropSchema := false
	for _, g := range dropPlan.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, fmt.Sprintf(`DROP SCHEMA %s`, quoteIdent(testSchema))) {
				hasDropSchema = true
			}
		}
	}
	if !hasDropSchema {
		t.Fatalf("expected DROP SCHEMA %q in drop plan, got: %+v", testSchema, dropPlan.Groups)
	}
	if err := execPlanGroups(ctx, sess, dropPlan.Groups); err != nil {
		t.Fatalf("execPlanGroups(drop schema): %v", err)
	}

	afterDrop, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm(after drop): %v", err)
	}
	for _, sc := range afterDrop.Schemas {
		if sc.Name == testSchema {
			t.Fatalf("schema %q should have been dropped", testSchema)
		}
	}
}

func TestG5_PG01F_AdvancedIndexesInspectAndDiff(t *testing.T) {
	dsn := livePGDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}

	const testSchema = "g5_indexes_schema"
	_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoteIdent(testSchema)))
	defer func() {
		_ = sess.Executor().ExecNonTx(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoteIdent(testSchema)))
	}()

	setupSQL := []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, quoteIdent(testSchema)),
		fmt.Sprintf(`CREATE TABLE %s.items (
			id integer PRIMARY KEY,
			email text NOT NULL,
			tags text[] NOT NULL,
			meta jsonb NOT NULL,
			bounds box NOT NULL,
			active boolean NOT NULL DEFAULT true
		)`, quoteIdent(testSchema)),
		fmt.Sprintf(`CREATE INDEX idx_items_email_desc ON %s.items (email DESC)`, quoteIdent(testSchema)),
		fmt.Sprintf(`CREATE INDEX idx_items_tags_gin ON %s.items USING gin (tags)`, quoteIdent(testSchema)),
		fmt.Sprintf(`CREATE INDEX idx_items_bounds_gist ON %s.items USING gist (bounds)`, quoteIdent(testSchema)),
		fmt.Sprintf(`CREATE INDEX idx_items_active_partial ON %s.items (email) WHERE (active = true)`, quoteIdent(testSchema)),
		fmt.Sprintf(`CREATE INDEX idx_items_lower_email ON %s.items ((lower(email)))`, quoteIdent(testSchema)),
	}
	for _, q := range setupSQL {
		if err := sess.Executor().ExecNonTx(ctx, q); err != nil {
			t.Fatalf("setup %q: %v", q, err)
		}
	}

	// 1. Inspect schema and verify all 5 index types are accurately modeled.
	sc, err := sess.Inspector().InspectSchema(ctx, testSchema, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema: %v", err)
	}
	if len(sc.Tables) != 1 {
		t.Fatalf("expected 1 table, got %d", len(sc.Tables))
	}
	ixByName := make(map[string]*schema.Index)
	for _, ix := range sc.Tables[0].Indexes {
		ixByName[ix.Name] = ix
	}
	if len(ixByName) != 5 {
		t.Fatalf("expected 5 indexes, got %d: %+v", len(ixByName), sc.Tables[0].Indexes)
	}
	if ix := ixByName["idx_items_email_desc"]; ix == nil || ix.Type != "BTREE" || len(ix.Parts) != 1 || ix.Parts[0].Column != "email" || !ix.Parts[0].Desc {
		t.Fatalf("unexpected btree DESC index: %+v", ix)
	}
	if ix := ixByName["idx_items_tags_gin"]; ix == nil || ix.Type != "GIN" || len(ix.Parts) != 1 || ix.Parts[0].Column != "tags" {
		t.Fatalf("unexpected GIN index: %+v", ix)
	}
	if ix := ixByName["idx_items_bounds_gist"]; ix == nil || ix.Type != "GIST" || len(ix.Parts) != 1 || ix.Parts[0].Column != "bounds" {
		t.Fatalf("unexpected GiST index: %+v", ix)
	}
	if ix := ixByName["idx_items_active_partial"]; ix == nil || ix.Type != "BTREE" || !strings.Contains(ix.Where, "active") {
		t.Fatalf("unexpected partial index: %+v", ix)
	}
	if ix := ixByName["idx_items_lower_email"]; ix == nil || len(ix.Parts) != 1 || ix.Parts[0].Column != "" || !strings.Contains(strings.ToLower(ix.Parts[0].Expr), "lower(email)") {
		t.Fatalf("unexpected expression index: %+v", ix)
	}

	// 2. Round-trip: recreate all 5 indexes on a fresh schema via PlanRenderer & verify zero drift.
	const cloneSchema = "g5_indexes_clone"
	_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoteIdent(cloneSchema)))
	defer func() {
		_ = sess.Executor().ExecNonTx(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, quoteIdent(cloneSchema)))
	}()

	clonedTbl := *sc.Tables[0]
	clonedTbl.Schema = cloneSchema
	cloneTarget := &schema.Realm{
		Schemas: []*schema.Schema{
			{
				Name:   cloneSchema,
				Tables: []*schema.Table{&clonedTbl},
			},
		},
	}
	eng := diff.NewEngine()
	createPlan, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    "0.1.0-g5",
		TargetIdentity: id,
		FromState:      &schema.Realm{},
		ToState:        cloneTarget,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan(clone): %v", err)
	}
	if err := execPlanGroups(ctx, sess, createPlan.Groups); err != nil {
		t.Fatalf("execPlanGroups(clone): %v", err)
	}

	inspectedClone, err := sess.Inspector().InspectSchema(ctx, cloneSchema, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema(clone): %v", err)
	}
	noopPlan, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    "0.1.0-g5",
		TargetIdentity: id,
		FromState:      &schema.Realm{Schemas: []*schema.Schema{inspectedClone}},
		ToState:        cloneTarget,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan(noop): %v", err)
	}
	if countPlanOps(noopPlan) != 0 {
		t.Fatalf("expected 0 diff ops after recreating B-Tree/GIN/GiST/partial/expression indexes, got: %+v", noopPlan.Groups)
	}

	// 3. Modify partial index predicate + add GIN index on meta jsonb -> verify diff emits Drop+Add and Add.
	modifiedTbl := *inspectedClone.Tables[0]
	modifiedTbl.Indexes = make([]*schema.Index, 0, len(inspectedClone.Tables[0].Indexes)+1)
	for _, ix := range inspectedClone.Tables[0].Indexes {
		cp := *ix
		if cp.Name == "idx_items_active_partial" {
			cp.Where = "(active = false)"
		}
		modifiedTbl.Indexes = append(modifiedTbl.Indexes, &cp)
	}
	modifiedTbl.Indexes = append(modifiedTbl.Indexes, &schema.Index{
		Name:  "idx_items_meta_gin",
		Type:  "GIN",
		Parts: []schema.IndexPart{{Column: "meta"}},
	})

	modPlan, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    "0.1.0-g5",
		TargetIdentity: id,
		FromState:      &schema.Realm{Schemas: []*schema.Schema{inspectedClone}},
		ToState:        &schema.Realm{Schemas: []*schema.Schema{{Name: cloneSchema, Tables: []*schema.Table{&modifiedTbl}}}},
		Options:        plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan(modify index): %v", err)
	}
	var sawDropPartial, sawAddPartial, sawAddMetaGIN bool
	for _, g := range modPlan.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, `DROP INDEX`) && strings.Contains(op.SQL, `"idx_items_active_partial"`) {
				sawDropPartial = true
			}
			if strings.Contains(op.SQL, `CREATE INDEX`) && strings.Contains(op.SQL, `"idx_items_active_partial"`) && strings.Contains(op.SQL, `active = false`) {
				sawAddPartial = true
			}
			if strings.Contains(op.SQL, `CREATE INDEX`) && strings.Contains(op.SQL, `"idx_items_meta_gin"`) && strings.Contains(op.SQL, `USING gin`) {
				sawAddMetaGIN = true
			}
		}
	}
	if !sawDropPartial || !sawAddPartial || !sawAddMetaGIN {
		t.Fatalf("expected Drop+Add on partial index and Add on meta GIN index, got: %+v", modPlan.Groups)
	}
	if err := execPlanGroups(ctx, sess, modPlan.Groups); err != nil {
		t.Fatalf("execPlanGroups(modify index): %v", err)
	}

	// Re-inspect cloneSchema to verify final catalog state matches modified partial predicate + new GIN index.
	finalClone, err := sess.Inspector().InspectSchema(ctx, cloneSchema, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema(final clone): %v", err)
	}
	finalIdx := make(map[string]*schema.Index)
	for _, ix := range finalClone.Tables[0].Indexes {
		finalIdx[ix.Name] = ix
	}
	if ix := finalIdx["idx_items_active_partial"]; ix == nil || !strings.Contains(ix.Where, "false") {
		t.Fatalf("expected updated partial index WHERE false, got: %+v", ix)
	}
	if ix := finalIdx["idx_items_meta_gin"]; ix == nil || ix.Type != "GIN" {
		t.Fatalf("expected new GIN index idx_items_meta_gin, got: %+v", ix)
	}
}

type fakePGRow struct {
	vals []any
	err  error
}

func (r fakePGRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.vals) {
		return fmt.Errorf("fakePGRow: got %d dest, have %d vals", len(dest), len(r.vals))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *int32:
			*d = r.vals[i].(int32)
		case *string:
			*d = r.vals[i].(string)
		default:
			return fmt.Errorf("unsupported dest type %T", dest[i])
		}
	}
	return nil
}

type mockPgBouncerConn struct {
	mode      string // "pid_drift" | "lost_guc"
	querySeq  int
	execStmts []string
}

func (m *mockPgBouncerConn) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	m.querySeq++
	if m.querySeq == 1 {
		return fakePGRow{vals: []any{int32(1001), "stratum_client"}}
	}
	switch m.mode {
	case "pid_drift":
		return fakePGRow{vals: []any{int32(2002), "stratum_pg04_probe", ""}}
	case "lost_guc":
		return fakePGRow{vals: []any{int32(1001), "stratum_pg04_probe", ""}}
	default:
		return fakePGRow{err: fmt.Errorf("unexpected mock mode %q", m.mode)}
	}
}

func (m *mockPgBouncerConn) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	m.execStmts = append(m.execStmts, sql)
	return pgconn.CommandTag{}, nil
}

func TestG5_PG04_BlockPgBouncerTransactionPoolingOnSessionLock(t *testing.T) {
	ctx := context.Background()

	// 1. Unit simulation: backend PID change between queries -> ErrPgBouncerTransactionPooling.
	mPID := &mockPgBouncerConn{mode: "pid_drift"}
	if err := checkSessionPinning(ctx, mPID); !errors.Is(err, ErrPgBouncerTransactionPooling) {
		t.Fatalf("expected ErrPgBouncerTransactionPooling on backend PID drift, got: %v", err)
	}

	// Verify defer cleanup executed RESET stratum.pg04_pin and restored application_name.
	var sawReset, sawRestore bool
	for _, st := range mPID.execStmts {
		if strings.Contains(st, "RESET stratum.pg04_pin") {
			sawReset = true
		}
		if strings.Contains(st, "set_config('application_name'") {
			sawRestore = true
		}
	}
	if !sawReset || !sawRestore {
		t.Fatalf("expected RESET stratum.pg04_pin and application_name restore in defer, got: %v", mPID.execStmts)
	}

	// 2. Unit simulation: PgBouncer >= 1.21 tracks application_name, but untracked custom GUC is lost -> ErrPgBouncerTransactionPooling.
	mGUC := &mockPgBouncerConn{mode: "lost_guc"}
	if err := checkSessionPinning(ctx, mGUC); !errors.Is(err, ErrPgBouncerTransactionPooling) {
		t.Fatalf("expected ErrPgBouncerTransactionPooling on lost custom GUC, got: %v", err)
	}

	// 3. Live PostgreSQL 19.0: session.Acquire() runs CheckSessionPinning before acquiring advisory lock,
	// preserves application_name, cleans up stratum.pg04_pin, and unlocks cleanly.
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	p := New()
	sess, err := p.Open(lctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(lctx)

	unlock, err := sess.Locker().Acquire(lctx, "g5-pg04-lock-test", 2*time.Second)
	if err != nil {
		t.Fatalf("Acquire on direct PG 19.0 session failed: %v", err)
	}
	if err := unlock(lctx); err != nil {
		t.Fatalf("Unlock failed: %v", err)
	}
}
