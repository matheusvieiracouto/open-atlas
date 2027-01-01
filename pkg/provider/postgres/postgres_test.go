package postgres

import (
	"context"
	"os"
	"testing"
	"time"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/conformance"
	"stratum/pkg/schema"
)

func TestPostgresProvider_G1MinimalRealFlow(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL to run real PostgreSQL integration test")
	}

	p := New()
	conformance.RunSuite(t, p, dsn, provider.OpenOptions{})

	ctx := context.Background()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	// Clean disposable test table before starting
	_ = sess.Executor().ExecNonTx(ctx, `DROP TABLE IF EXISTS "public"."g1_accounts";`)

	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	if !id.Capabilities.TransactionalDDL || !id.Capabilities.SupportsConcurrentIdx || !id.Capabilities.ClusterGlobalObjects {
		t.Fatalf("unexpected PostgreSQL capabilities: %+v", id.Capabilities)
	}
	if sess.LockOwnerConnID() != "aux-conn" {
		t.Fatalf("expected LockOwnerConnID=aux-conn, got %q", sess.LockOwnerConnID())
	}
	t.Logf("PostgreSQL engine=%s version=%s dbID=%s clusterID=%s", id.Engine, id.EngineVersion, id.DatabaseID, id.ClusterID)

	from, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{"public"}})
	if err != nil {
		t.Fatalf("InspectRealm(before): %v", err)
	}

	desired := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "public",
			Tables: []*schema.Table{{
				Name: "g1_accounts",
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{Name: "email", Type: "text", Null: false},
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

	after, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{"public"}})
	if err != nil {
		t.Fatalf("InspectRealm(after): %v", err)
	}
	found := false
	for _, tbl := range after.Schemas[0].Tables {
		if tbl.Name == "g1_accounts" && len(tbl.Columns) == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("g1_accounts table not found after apply: %+v", after.Schemas[0].Tables)
	}

	// Clean up disposable table
	_ = sess.Executor().ExecNonTx(ctx, `DROP TABLE IF EXISTS "public"."g1_accounts";`)
}

func TestG12_PG_IsEmptyForDevWithDomainAndCompositeType(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL")
	}
	ctx := context.Background()
	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	_ = sess.Executor().ExecNonTx(ctx, `DROP SCHEMA IF EXISTS "atlas_schema_revisions" CASCADE; DROP TABLE IF EXISTS "public"."atlas_schema_revisions"; DROP DOMAIN IF EXISTS "public"."g12_pos_int"; DROP TYPE IF EXISTS "public"."g12_addr";`)
	empty0, err := sess.Inspector().IsEmptyForDev(ctx)
	if err != nil {
		t.Fatalf("IsEmptyForDev(clean): %v", err)
	}
	if !empty0 {
		t.Fatalf("expected IsEmptyForDev(clean)=true, got false")
	}

	if err := sess.Executor().ExecNonTx(ctx, `CREATE DOMAIN "public"."g12_pos_int" AS integer CHECK (VALUE > 0);`); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Executor().ExecNonTx(ctx, `DROP DOMAIN IF EXISTS "public"."g12_pos_int";`) }()
	empty1, err := sess.Inspector().IsEmptyForDev(ctx)
	if err != nil {
		t.Fatalf("IsEmptyForDev(with domain): %v", err)
	}
	if empty1 {
		t.Fatalf("IsEmptyForDev returned true when DOMAIN exists")
	}
	_ = sess.Executor().ExecNonTx(ctx, `DROP DOMAIN IF EXISTS "public"."g12_pos_int";`)

	if err := sess.Executor().ExecNonTx(ctx, `CREATE TYPE "public"."g12_addr" AS (city text, zip text);`); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Executor().ExecNonTx(ctx, `DROP TYPE IF EXISTS "public"."g12_addr";`) }()
	empty2, err := sess.Inspector().IsEmptyForDev(ctx)
	if err != nil {
		t.Fatalf("IsEmptyForDev(with composite type): %v", err)
	}
	if empty2 {
		t.Fatalf("IsEmptyForDev returned true when composite TYPE exists")
	}
}

func TestG12_PG_AllSchemaAndGeneratedIdentityInspect(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL")
	}
	ctx := context.Background()
	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	_ = sess.Executor().ExecNonTx(ctx, `DROP SCHEMA IF EXISTS "g12_extra" CASCADE; DROP TABLE IF EXISTS "public"."g12_gen_id";`)
	if err := sess.Executor().ExecNonTx(ctx, `
		CREATE SCHEMA "g12_extra";
		CREATE TABLE "g12_extra"."items" (id integer PRIMARY KEY, name text);
		CREATE TABLE "public"."g12_gen_id" (
			id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			a integer NOT NULL,
			b integer GENERATED ALWAYS AS (a * 2) STORED
		);
	`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = sess.Executor().ExecNonTx(ctx, `DROP SCHEMA IF EXISTS "g12_extra" CASCADE; DROP TABLE IF EXISTS "public"."g12_gen_id";`)
	}()

	realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm(all): %v", err)
	}
	foundExtra := false
	foundGen := false
	foundIdent := false
	for _, sc := range realm.Schemas {
		if sc.Name == "g12_extra" && len(sc.Tables) == 1 && sc.Tables[0].Name == "items" {
			foundExtra = true
		}
		if sc.Name == "public" {
			for _, tbl := range sc.Tables {
				if tbl.Name == "g12_gen_id" {
					for _, c := range tbl.Columns {
						if c.Name == "id" && c.Identity != nil {
							foundIdent = true
						}
						if c.Name == "b" && c.Generated != nil {
							foundGen = true
						}
					}
				}
			}
		}
	}
	if !foundExtra {
		t.Fatalf("InspectRealm(all) did not discover schema g12_extra.items")
	}
	if !foundIdent {
		t.Fatalf("InspectRealm did not detect attidentity column id as AutoInc")
	}
	if !foundGen {
		t.Fatalf("InspectRealm did not detect attgenerated column b")
	}
}

func TestG12_PG_AcquireTimeoutAndReadOnly(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL")
	}
	ctx := context.Background()
	p := New()

	roSess, err := p.Open(ctx, dsn, provider.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer roSess.Close(ctx)
	if unlock, err := roSess.Locker().Acquire(ctx, "g12-ro-lock", 200*time.Millisecond); err == nil {
		_ = unlock(ctx)
		t.Fatalf("expected ReadOnly session to refuse Acquire")
	}

	s1, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close(ctx)
	s2, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close(ctx)

	u1, err := s1.Locker().Acquire(ctx, "g12-timeout-lock", 1*time.Second)
	if err != nil {
		t.Fatalf("s1 Acquire: %v", err)
	}
	defer func() { _ = u1(ctx) }()

	start := time.Now()
	if u2, err := s2.Locker().Acquire(ctx, "g12-timeout-lock", 300*time.Millisecond); err == nil {
		_ = u2(ctx)
		t.Fatalf("expected s2 Acquire to fail while s1 holds advisory lock")
	} else {
		t.Logf("s2 Acquire blocked/timed out in %v: %v", time.Since(start), err)
	}
}

func TestG12_PG_RecordFailureZeroRows(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL")
	}
	ctx := context.Background()
	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := rs.RecordFailure(ctx, provider.Revision{Version: "nonexistent_g12_ver", Error: "boom"}); err == nil {
		t.Fatalf("expected RecordFailure on nonexistent version to return error")
	}
	if err := rs.RecordStepApplied(ctx, "nonexistent_g12_ver", 1, "h1:x", 10); err == nil {
		t.Fatalf("expected RecordStepApplied on nonexistent version to return error")
	}
}

func TestG12_PG_RejectSQLInjectionInType(t *testing.T) {
	p := New()
	_, err := p.PlanRenderer().RenderGroups(context.Background(), plan.PlanRequest{
		Changes: []plan.Change{{
			Kind:       plan.ChangeAddColumn,
			Schema:     "public",
			ParentName: "t",
			ObjectName: "x",
			Payload:    &schema.Column{Name: "x", Type: "integer; DROP TABLE users; --"},
		}},
	})
	if err == nil {
		t.Fatalf("expected RenderGroups to reject SQL injection in Column.Type")
	}
}
