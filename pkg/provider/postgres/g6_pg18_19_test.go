package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

func TestG6_PG10C_RLSAndPoliciesRoundTripAndDrop(t *testing.T) {
	sess, _, scName, cleanup := openG6TestSession(t, "g6_pg10c_rls")
	defer cleanup()
	ctx := context.Background()
	p := New()
	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}

	cur0, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(0): %v", err)
	}

	// 1. CREATE TABLE with RLSEnabled + 2 policies (PERMISSIVE SELECT + RESTRICTIVE INSERT)
	desired1 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{{
				Name: "docs", Schema: scName,
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{Name: "owner", Type: "text", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Name: "docs_pkey", Columns: []string{"id"}},
				RLSEnabled: true,
				RLSPolicies: []*schema.RLSPolicy{
					{
						Name:       "docs_select_own",
						Command:    "SELECT",
						Roles:      []string{"PUBLIC"},
						Using:      "(owner = CURRENT_USER)",
						Permissive: true,
					},
					{
						Name:       "docs_insert_restrict",
						Command:    "INSERT",
						Roles:      []string{"PUBLIC"},
						WithCheck:  "(owner <> ''::text)",
						Permissive: false,
					},
				},
			}},
		}},
	}

	ep1 := applyG6Plan(t, ctx, sess, cur0, desired1, false)
	if len(ep1.Groups) == 0 {
		t.Fatalf("expected non-empty plan")
	}

	cur1, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(1): %v", err)
	}
	if len(cur1.UnsupportedObjects) != 0 {
		t.Fatalf("unexpected unsupported objects: %+v", cur1.UnsupportedObjects)
	}
	if len(cur1.Schemas[0].Tables) != 1 || !cur1.Schemas[0].Tables[0].RLSEnabled {
		t.Fatalf("expected RLSEnabled=true, got %+v", cur1.Schemas[0].Tables)
	}
	if len(cur1.Schemas[0].Tables[0].RLSPolicies) != 2 {
		t.Fatalf("expected 2 RLS policies, got %+v", cur1.Schemas[0].Tables[0].RLSPolicies)
	}

	// Zero drift check
	ch, err := diff.NewEngine().Compare(ctx, cur1, desired1, p.DiffHooks(), id.Capabilities)
	if err != nil {
		t.Fatalf("Compare(zero drift): %v", err)
	}
	if len(ch) != 0 {
		t.Fatalf("expected 0 drift changes, got %+v", ch)
	}

	// 2. Drop policies and disable RLS — must block without AllowDestructive
	desired2 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{{
				Name: "docs", Schema: scName,
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{Name: "owner", Type: "text", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Name: "docs_pkey", Columns: []string{"id"}},
				RLSEnabled: false,
			}},
		}},
	}
	_, err = diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		TargetIdentity: id,
		FromState:      cur1,
		ToState:        desired2,
		Options:        plan.PlanOptions{AllowDestructive: false},
	}, p.DiffHooks(), p.PlanRenderer())
	if !errors.Is(err, provider.ErrDestructiveBlocked) {
		t.Fatalf("expected ErrDestructiveBlocked when disabling RLS / dropping policies, got %v", err)
	}

	applyG6Plan(t, ctx, sess, cur1, desired2, true)
	cur2, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(2): %v", err)
	}
	if cur2.Schemas[0].Tables[0].RLSEnabled || len(cur2.Schemas[0].Tables[0].RLSPolicies) != 0 {
		t.Fatalf("expected RLS disabled and 0 policies, got enabled=%v policies=%+v",
			cur2.Schemas[0].Tables[0].RLSEnabled, cur2.Schemas[0].Tables[0].RLSPolicies)
	}

	// 3. SQL injection guard on USING/WITH CHECK
	_, err = buildCreateRLSPolicySQL(scName, "docs", &schema.RLSPolicy{
		Name:       "bad_pol",
		Command:    "SELECT",
		Using:      "true); DROP TABLE docs; --",
		Permissive: true,
	})
	if !errors.Is(err, sqlcheck.ErrUnsafeSQLFragment) {
		t.Fatalf("expected ErrUnsafeSQLFragment for malicious RLS USING, got %v", err)
	}
}

func TestG6_PG11_RoleSCRAMSHA256VerifierAndLiveAuth(t *testing.T) {
	// 1. Unit tests for RFC 5803 SCRAM-SHA-256 verifier generation & validation
	salt := []byte("0123456789abcdef")
	v1, err := BuildSCRAMSHA256VerifierWithSalt("s3cr3t-pass!", salt, DefaultSCRAMIterations)
	if err != nil {
		t.Fatalf("BuildSCRAMSHA256VerifierWithSalt: %v", err)
	}
	if !IsSCRAMSHA256Verifier(v1) {
		t.Fatalf("expected valid SCRAM-SHA-256 verifier, got %q", v1)
	}
	if strings.Contains(v1, "s3cr3t-pass!") {
		t.Fatalf("verifier must never contain plaintext password")
	}
	v2, err := BuildSCRAMSHA256VerifierWithSalt("s3cr3t-pass!", salt, DefaultSCRAMIterations)
	if err != nil || v1 != v2 {
		t.Fatalf("expected deterministic SCRAM verifier with fixed salt")
	}
	if _, err := BuildSCRAMSHA256Verifier(""); err == nil {
		t.Fatalf("expected error on empty password")
	}
	if _, err := BuildSCRAMSHA256VerifierWithSalt("abc", salt, 100); err == nil {
		t.Fatalf("expected error on iterations < 4096")
	}

	// SecretRef resolution (env & file)
	t.Setenv("STRATUM_TEST_PG11_PW", "env-secret-42")
	envVer, err := ResolveSecretRefToSCRAM(plan.SecretRef{Source: "env", Key: "STRATUM_TEST_PG11_PW"})
	if err != nil || !IsSCRAMSHA256Verifier(envVer) {
		t.Fatalf("ResolveSecretRefToSCRAM(env): %v %q", err, envVer)
	}
	pwFile := filepath.Join(t.TempDir(), "pw.txt")
	if err := os.WriteFile(pwFile, []byte("file-secret-99\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileVer, err := ResolveSecretRefToSCRAM(plan.SecretRef{Source: "file", Key: pwFile})
	if err != nil || !IsSCRAMSHA256Verifier(fileVer) {
		t.Fatalf("ResolveSecretRefToSCRAM(file): %v %q", err, fileVer)
	}

	// 2. Live PostgreSQL 19.0 test: CREATE ROLE + SCRAM verifier + live auth + ALTER ROLE + diff/drop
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
	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}

	roleName := "stratum_g6_scram_user"
	pw1 := "StratumSCRAM#2026!"
	pw2 := "StratumSCRAM#Rotated2026!"
	_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP ROLE IF EXISTS %s;`, quoteIdent(roleName)))
	defer func() {
		_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP ROLE IF EXISTS %s;`, quoteIdent(roleName)))
	}()

	roleSpec := &schema.Role{Name: roleName, Login: true, Inherit: true}
	createOp, err := BuildCreateRoleWithSCRAM(roleSpec, pw1, plan.SecretRef{Source: "env", Key: "ROLE_PW"})
	if err != nil {
		t.Fatalf("BuildCreateRoleWithSCRAM: %v", err)
	}
	if strings.Contains(createOp.SQL, pw1) || strings.Contains(createOp.DisplaySQL, pw1) {
		t.Fatalf("plaintext password leaked into SQL or DisplaySQL!")
	}
	if !strings.Contains(createOp.SQL, "SCRAM-SHA-256$") {
		t.Fatalf("expected SCRAM-SHA-256 verifier in SQL, got %q", createOp.SQL)
	}
	if !strings.Contains(createOp.DisplaySQL, "<SCRAM-SHA-256-REDACTED>") {
		t.Fatalf("expected redacted DisplaySQL, got %q", createOp.DisplaySQL)
	}
	if err := sess.Executor().ExecNonTx(ctx, createOp.SQL); err != nil {
		t.Fatalf("exec CREATE ROLE with SCRAM verifier: %v", err)
	}

	// Verify stored verifier in pg_authid starts with SCRAM-SHA-256$
	pgSess := sess.(*session)
	var storedHash string
	if err := pgSess.auxConn.QueryRow(ctx, `SELECT rolpassword FROM pg_catalog.pg_authid WHERE rolname = $1`, roleName).Scan(&storedHash); err != nil {
		t.Fatalf("query pg_authid: %v", err)
	}
	if !IsSCRAMSHA256Verifier(storedHash) {
		t.Fatalf("expected valid SCRAM-SHA-256 stored hash in pg_authid, got %q", storedHash)
	}

	// Authenticate live against PostgreSQL using pgx with the newly created role + pw1
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgx.ParseConfig: %v", err)
	}
	cfg.User = roleName
	cfg.Password = pw1
	roleConn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("live auth with SCRAM-SHA-256 role failed: %v", err)
	}
	var whoami string
	if err := roleConn.QueryRow(ctx, "SELECT current_user").Scan(&whoami); err != nil || whoami != roleName {
		_ = roleConn.Close(ctx)
		t.Fatalf("expected current_user=%q, got %q err=%v", roleName, whoami, err)
	}
	_ = roleConn.Close(ctx)

	// Rotate password via BuildAlterRolePasswordWithSCRAM and re-authenticate
	altOp, err := BuildAlterRolePasswordWithSCRAM(roleName, pw2)
	if err != nil {
		t.Fatalf("BuildAlterRolePasswordWithSCRAM: %v", err)
	}
	if strings.Contains(altOp.SQL, pw2) || strings.Contains(altOp.DisplaySQL, pw2) {
		t.Fatalf("plaintext rotated password leaked!")
	}
	if err := sess.Executor().ExecNonTx(ctx, altOp.SQL); err != nil {
		t.Fatalf("exec ALTER ROLE PASSWORD: %v", err)
	}
	cfg.Password = pw2
	roleConn2, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("live auth after SCRAM password rotation failed: %v", err)
	}
	_ = roleConn2.Close(ctx)

	// InspectRoles + diff engine round-trip (AlterRole + DropRole)
	roles, err := pgSess.InspectRoles(ctx)
	if err != nil {
		t.Fatalf("InspectRoles: %v", err)
	}
	var foundRole *schema.Role
	for _, r := range roles {
		if r.Name == roleName {
			foundRole = r
			break
		}
	}
	if foundRole == nil || !foundRole.Login || !foundRole.Inherit || foundRole.CreateDB {
		t.Fatalf("unexpected inspected role: %+v", foundRole)
	}

	fromRealm := &schema.Realm{Roles: []*schema.Role{foundRole}}
	toRealm := &schema.Realm{Roles: []*schema.Role{{Name: roleName, Login: true, Inherit: true, CreateDB: true}}}
	epAlt, err := diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		TargetIdentity: id,
		FromState:      fromRealm,
		ToState:        toRealm,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan(AlterRole): %v", err)
	}
	for _, g := range epAlt.Groups {
		for _, op := range g.Operations {
			if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
				t.Fatalf("exec AlterRole %s: %v", op.SQL, err)
			}
		}
	}

	epDrop, err := diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		TargetIdentity: id,
		FromState:      toRealm,
		ToState:        &schema.Realm{},
		Options:        plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan(DropRole): %v", err)
	}
	for _, g := range epDrop.Groups {
		for _, op := range g.Operations {
			if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
				t.Fatalf("exec DropRole %s: %v", op.SQL, err)
			}
		}
	}
}

func TestG6_PG12A_GeneratedVirtualAndStoredRoundTrip(t *testing.T) {
	sess, adminConn, scName, cleanup := openG6TestSession(t, "g6_pg12a_gen")
	defer cleanup()
	ctx := context.Background()
	p := New()
	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(id.EngineVersion, "18.") && !strings.HasPrefix(id.EngineVersion, "19.") {
		t.Skip("SKIP-PG-UNAVAILABLE: PG 18+ required for VIRTUAL generated columns")
	}

	cur0, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(0): %v", err)
	}

	desired1 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{{
				Name: "calc", Schema: scName,
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{Name: "a", Type: "integer", Null: false},
					{Name: "b_virt", Type: "integer", Null: true, Generated: &schema.GeneratedSpec{Expr: "(a * 2)", Type: "VIRTUAL"}},
					{Name: "c_stor", Type: "integer", Null: true, Generated: &schema.GeneratedSpec{Expr: "(a + 10)", Type: "STORED"}},
				},
				PrimaryKey: &schema.PrimaryKey{Name: "calc_pkey", Columns: []string{"id"}},
			}},
		}},
	}

	applyG6Plan(t, ctx, sess, cur0, desired1, false)

	// Verify live runtime evaluation in PG 19
	if _, err := adminConn.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.calc (id, a) VALUES (1, 7);`, quoteIdent(scName))); err != nil {
		t.Fatalf("insert into generated table: %v", err)
	}
	var bVirt, cStor int
	if err := adminConn.QueryRow(ctx, fmt.Sprintf(`SELECT b_virt, c_stor FROM %s.calc WHERE id = 1`, quoteIdent(scName))).Scan(&bVirt, &cStor); err != nil {
		t.Fatalf("select generated cols: %v", err)
	}
	if bVirt != 14 || cStor != 17 {
		t.Fatalf("expected b_virt=14 c_stor=17, got %d %d", bVirt, cStor)
	}

	// Inspect & verify zero drift + zero unsupported objects + Default==""
	cur1, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(1): %v", err)
	}
	if len(cur1.UnsupportedObjects) != 0 {
		t.Fatalf("unexpected unsupported objects: %+v", cur1.UnsupportedObjects)
	}
	for _, c := range cur1.Schemas[0].Tables[0].Columns {
		if (c.Name == "b_virt" || c.Name == "c_stor") && c.Default != "" {
			t.Fatalf("generated column %q must not populate Default=%q", c.Name, c.Default)
		}
	}
	ch, err := diff.NewEngine().Compare(ctx, cur1, desired1, p.DiffHooks(), id.Capabilities)
	if err != nil || len(ch) != 0 {
		t.Fatalf("expected 0 drift changes, got ch=%+v err=%v", ch, err)
	}

	// Alter VIRTUAL expression via SET EXPRESSION AS + DROP EXPRESSION on STORED
	desired2 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{{
				Name: "calc", Schema: scName,
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{Name: "a", Type: "integer", Null: false},
					{Name: "b_virt", Type: "integer", Null: true, Generated: &schema.GeneratedSpec{Expr: "(a * 3)", Type: "VIRTUAL"}},
					{Name: "c_stor", Type: "integer", Null: true},
				},
				PrimaryKey: &schema.PrimaryKey{Name: "calc_pkey", Columns: []string{"id"}},
			}},
		}},
	}
	applyG6Plan(t, ctx, sess, cur1, desired2, false)

	if err := adminConn.QueryRow(ctx, fmt.Sprintf(`SELECT b_virt FROM %s.calc WHERE id = 1`, quoteIdent(scName))).Scan(&bVirt); err != nil {
		t.Fatalf("select altered virtual col: %v", err)
	}
	if bVirt != 21 {
		t.Fatalf("expected b_virt=21 after SET EXPRESSION, got %d", bVirt)
	}

	// Fail closed when attempting DROP EXPRESSION on a VIRTUAL column
	_, err = buildAlterColumnSQL(scName, "calc",
		&schema.Column{Name: "b_virt", Type: "integer", Null: true, Generated: &schema.GeneratedSpec{Expr: "(a * 3)", Type: "VIRTUAL"}},
		&schema.Column{Name: "b_virt", Type: "integer", Null: true},
	)
	if !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for DROP EXPRESSION on VIRTUAL column, got %v", err)
	}
}

func TestG6_PG12B_NamedNotNullConstraintRoundTrip(t *testing.T) {
	sess, _, scName, cleanup := openG6TestSession(t, "g6_pg12b_nn")
	defer cleanup()
	ctx := context.Background()
	p := New()
	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(id.EngineVersion, "18.") && !strings.HasPrefix(id.EngineVersion, "19.") {
		t.Skip("SKIP-PG-UNAVAILABLE: PG 18+ required for named NOT NULL constraints")
	}

	cur0, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(0): %v", err)
	}

	desired1 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{{
				Name: "accounts", Schema: scName,
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{
						Name:       "email",
						Type:       "text",
						Null:       false,
						Extensions: map[string]any{"pg_not_null_name": "accounts_email_req_nn"},
					},
				},
				PrimaryKey: &schema.PrimaryKey{Name: "accounts_pkey", Columns: []string{"id"}},
			}},
		}},
	}

	applyG6Plan(t, ctx, sess, cur0, desired1, false)

	cur1, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(1): %v", err)
	}
	if len(cur1.UnsupportedObjects) != 0 {
		t.Fatalf("unexpected unsupported objects: %+v", cur1.UnsupportedObjects)
	}
	ch, err := diff.NewEngine().Compare(ctx, cur1, desired1, p.DiffHooks(), id.Capabilities)
	if err != nil || len(ch) != 0 {
		t.Fatalf("expected 0 drift changes, got ch=%+v err=%v", ch, err)
	}

	// Rename named NOT NULL constraint
	desired2 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{{
				Name: "accounts", Schema: scName,
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{
						Name:       "email",
						Type:       "text",
						Null:       false,
						Extensions: map[string]any{"pg_not_null_name": "accounts_email_v2_nn"},
					},
				},
				PrimaryKey: &schema.PrimaryKey{Name: "accounts_pkey", Columns: []string{"id"}},
			}},
		}},
	}
	applyG6Plan(t, ctx, sess, cur1, desired2, false)
	cur2, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(2): %v", err)
	}
	ch2, err := diff.NewEngine().Compare(ctx, cur2, desired2, p.DiffHooks(), id.Capabilities)
	if err != nil || len(ch2) != 0 {
		t.Fatalf("expected 0 drift after rename, got ch=%+v err=%v", ch2, err)
	}

	// Drop named NOT NULL constraint (make column nullable)
	desired3 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{{
				Name: "accounts", Schema: scName,
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{Name: "email", Type: "text", Null: true},
				},
				PrimaryKey: &schema.PrimaryKey{Name: "accounts_pkey", Columns: []string{"id"}},
			}},
		}},
	}
	applyG6Plan(t, ctx, sess, cur2, desired3, false)
	cur3, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(3): %v", err)
	}
	ch3, err := diff.NewEngine().Compare(ctx, cur3, desired3, p.DiffHooks(), id.Capabilities)
	if err != nil || len(ch3) != 0 {
		t.Fatalf("expected 0 drift after drop named NOT NULL, got ch=%+v err=%v", ch3, err)
	}
}

func TestG6_Passo7_BlocoA_CodeReviewHardening(t *testing.T) {
	// 1. Multiline expressions in RLS USING/WITH CHECK and GENERATED VIRTUAL/STORED
	multilineUsing := "(\n  owner = CURRENT_USER\n  AND id > 0\n)"
	polSQL, err := buildCreateRLSPolicySQL("public", "docs", &schema.RLSPolicy{
		Name:       "multiline_pol",
		Command:    "SELECT",
		Roles:      []string{"PUBLIC"},
		Using:      multilineUsing,
		Permissive: true,
	})
	if err != nil || !strings.Contains(polSQL, "USING (") {
		t.Fatalf("expected multiline RLS USING to succeed, got sql=%q err=%v", polSQL, err)
	}

	multilineGen := "CASE\n  WHEN a > 0 THEN a * 2\n  ELSE 0\nEND"
	colDef, err := formatColDef(&schema.Column{
		Name:      "b_virt",
		Type:      "integer",
		Null:      true,
		Generated: &schema.GeneratedSpec{Expr: multilineGen, Type: "VIRTUAL"},
	})
	if err != nil || !strings.Contains(colDef, "GENERATED ALWAYS AS (") {
		t.Fatalf("expected multiline GENERATED VIRTUAL to succeed, got def=%q err=%v", colDef, err)
	}

	// 2. PG version guards (PG 16 target must reject PG 18 VIRTUAL, PG 18 named NOT NULL, and PG 17 SET EXPRESSION)
	p := New()
	pg16ID := plan.TargetIdentity{
		Dialect:       "postgres",
		Engine:        "postgres",
		EngineVersion: "16.4",
		Capabilities:  plan.Capabilities{SupportsSchemas: true},
	}
	ctx := context.Background()
	_, err = diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		TargetIdentity: pg16ID,
		FromState:      &schema.Realm{Schemas: []*schema.Schema{{Name: "public"}}},
		ToState: &schema.Realm{Schemas: []*schema.Schema{{
			Name: "public",
			Tables: []*schema.Table{{
				Name: "t", Schema: "public",
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{Name: "v", Type: "integer", Null: true, Generated: &schema.GeneratedSpec{Expr: "id * 2", Type: "VIRTUAL"}},
				},
			}},
		}}},
	}, p.DiffHooks(), p.PlanRenderer())
	if !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for VIRTUAL on PG 16, got %v", err)
	}

	_, err = diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		TargetIdentity: pg16ID,
		FromState:      &schema.Realm{Schemas: []*schema.Schema{{Name: "public"}}},
		ToState: &schema.Realm{Schemas: []*schema.Schema{{
			Name: "public",
			Tables: []*schema.Table{{
				Name: "t", Schema: "public",
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false, Extensions: map[string]any{"pg_not_null_name": "id_nn"}},
				},
			}},
		}}},
	}, p.DiffHooks(), p.PlanRenderer())
	if !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for named NOT NULL on PG 16, got %v", err)
	}

	// 3. SCRAM-SHA-256 hardening: reject CR/LF in base64, iterations > MaxSCRAMIterations, non-ASCII passwords
	validVer, err := BuildSCRAMSHA256Verifier("AsciiPass#1")
	if err != nil {
		t.Fatal(err)
	}
	if IsSCRAMSHA256Verifier(validVer[:20] + "\n" + validVer[20:]) {
		t.Fatalf("IsSCRAMSHA256Verifier must reject embedded newline")
	}
	if _, err := BuildSCRAMSHA256VerifierWithSalt("AsciiPass#1", []byte("0123456789abcdef"), MaxSCRAMIterations+1); err == nil {
		t.Fatalf("expected error for iterations > MaxSCRAMIterations")
	}
	if _, err := BuildSCRAMSHA256Verifier("sênha-não-ascii"); err == nil {
		t.Fatalf("expected error for non-ASCII password without SASLprep")
	}

	// 4. Unnamed NOT NULL -> named NOT NULL transition SQL
	stmts, err := buildAlterColumnSQL("public", "accounts",
		&schema.Column{Name: "email", Type: "text", Null: false},
		&schema.Column{Name: "email", Type: "text", Null: false, Extensions: map[string]any{"pg_not_null_name": "email_nn"}},
	)
	if err != nil || len(stmts) != 1 || !strings.Contains(stmts[0], `ALTER COLUMN "email" DROP NOT NULL, ADD CONSTRAINT "email_nn" NOT NULL "email"`) {
		t.Fatalf("unexpected unnamed->named NOT NULL SQL: stmts=%+v err=%v", stmts, err)
	}

	// 5. In-place RLS policy modification (Drop + Add)
	fromPol := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "public",
		Tables: []*schema.Table{{
			Name: "docs", Schema: "public",
			Columns:    []*schema.Column{{Name: "id", Type: "integer"}},
			RLSEnabled: true,
			RLSPolicies: []*schema.RLSPolicy{{
				Name: "p1", Command: "SELECT", Roles: []string{"PUBLIC"}, Using: "id > 0", Permissive: true,
			}},
		}},
	}}}
	toPol := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "public",
		Tables: []*schema.Table{{
			Name: "docs", Schema: "public",
			Columns:    []*schema.Column{{Name: "id", Type: "integer"}},
			RLSEnabled: true,
			RLSPolicies: []*schema.RLSPolicy{{
				Name: "p1", Command: "SELECT", Roles: []string{"PUBLIC"}, Using: "id > 10", Permissive: true,
			}},
		}},
	}}}
	epPol, err := diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		TargetIdentity: plan.TargetIdentity{Dialect: "postgres", Engine: "postgres", EngineVersion: "19.0", Capabilities: plan.Capabilities{SupportsSchemas: true}},
		FromState:      fromPol,
		ToState:        toPol,
		Options:        plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil || len(epPol.Groups) == 0 || len(epPol.Groups[0].Operations) != 2 {
		t.Fatalf("expected Drop+Add ops for modified RLS policy, got ep=%+v err=%v", epPol, err)
	}
}

func TestG6_PG12C_SCRAMPassthroughDetectionAndSupport(t *testing.T) {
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
	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if parsePGMajorVersion(id.EngineVersion) < 18 {
		t.Skip("SKIP-PG-UNAVAILABLE: PG 18+ required for use_scram_passthrough")
	}
	if id.Metadata["scram_passthrough_supported"] != "true" {
		t.Fatalf("expected scram_passthrough_supported=true, got %+v", id.Metadata)
	}
	if id.Metadata["password_encryption"] != "scram-sha-256" {
		t.Fatalf("expected password_encryption=scram-sha-256, got %q", id.Metadata["password_encryption"])
	}

	// Guard: PG 17 must fail closed
	if _, err := BuildForeignServerSCRAMPassthroughSQL("srv1", true, false, 17); !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for PG 17 use_scram_passthrough, got %v", err)
	}

	srvName := "stratum_g6_scram_srv"
	_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SERVER IF EXISTS %s CASCADE;`, quoteIdent(srvName)))
	if err := sess.Executor().ExecNonTx(ctx, `CREATE EXTENSION IF NOT EXISTS postgres_fdw;`); err != nil {
		t.Fatalf("CREATE EXTENSION postgres_fdw: %v", err)
	}
	if err := sess.Executor().ExecNonTx(ctx, fmt.Sprintf(
		`CREATE SERVER %s FOREIGN DATA WRAPPER postgres_fdw OPTIONS (host '127.0.0.1', dbname 'stratum_test', use_scram_passthrough 'true');`,
		quoteIdent(srvName),
	)); err != nil {
		t.Fatalf("CREATE SERVER with use_scram_passthrough: %v", err)
	}
	defer func() {
		_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SERVER IF EXISTS %s CASCADE;`, quoteIdent(srvName)))
		_ = sess.Executor().ExecNonTx(ctx, `DROP EXTENSION IF EXISTS postgres_fdw CASCADE;`)
	}()

	pgSess := sess.(*session)
	list1, err := pgSess.InspectSCRAMPassthrough(ctx)
	if err != nil {
		t.Fatalf("InspectSCRAMPassthrough(1): %v", err)
	}
	found := false
	for _, st := range list1 {
		if st.ServerName == srvName {
			found = true
			if !st.HasSCRAMPassthroughOption || !st.UseSCRAMPassthrough || !st.Supported || st.FDWName != "postgres_fdw" {
				t.Fatalf("unexpected SCRAM passthrough status: %+v", st)
			}
		}
	}
	if !found {
		t.Fatalf("server %q not found in InspectSCRAMPassthrough: %+v", srvName, list1)
	}

	// Toggle use_scram_passthrough off via builder and re-inspect
	alterSQL, err := BuildForeignServerSCRAMPassthroughSQL(srvName, false, true, 19)
	if err != nil {
		t.Fatalf("BuildForeignServerSCRAMPassthroughSQL: %v", err)
	}
	if err := sess.Executor().ExecNonTx(ctx, alterSQL); err != nil {
		t.Fatalf("exec %s: %v", alterSQL, err)
	}
	list2, err := pgSess.InspectSCRAMPassthrough(ctx)
	if err != nil {
		t.Fatalf("InspectSCRAMPassthrough(2): %v", err)
	}
	for _, st := range list2 {
		if st.ServerName == srvName && st.UseSCRAMPassthrough {
			t.Fatalf("expected UseSCRAMPassthrough=false after toggle, got true")
		}
	}
}

func TestG6_PG13A_RepackConcurrentlyLivePG19(t *testing.T) {
	sess, adminConn, scName, cleanup := openG6TestSession(t, "g6_pg13a_repack")
	defer cleanup()
	ctx := context.Background()
	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if parsePGMajorVersion(id.EngineVersion) < 19 {
		t.Skip("SKIP-PG-UNAVAILABLE: PG 19+ required for REPACK CONCURRENTLY")
	}
	if id.Metadata["repack_concurrently_supported"] != "true" {
		t.Fatalf("expected repack_concurrently_supported=true, got %+v", id.Metadata)
	}

	// Guard: PG 18 must fail closed
	if _, err := BuildRepackPlanGroup(RepackOptions{Schema: scName, Table: "items", Concurrently: true}, 18); !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for REPACK on PG 18, got %v", err)
	}

	if _, err := adminConn.Exec(ctx, fmt.Sprintf(`
		CREATE TABLE %s.items (id integer PRIMARY KEY, payload text);
		CREATE INDEX items_payload_idx ON %s.items (payload);
		INSERT INTO %s.items SELECT g, 'val_' || g FROM generate_series(1, 50) g;
		DELETE FROM %s.items WHERE id %% 2 = 0;
	`, quoteIdent(scName), quoteIdent(scName), quoteIdent(scName), quoteIdent(scName))); err != nil {
		t.Fatalf("setup repack table: %v", err)
	}

	// 1. REPACK (CONCURRENTLY) table
	grp, err := BuildRepackPlanGroup(RepackOptions{Schema: scName, Table: "items", Concurrently: true}, 19)
	if err != nil {
		t.Fatalf("BuildRepackPlanGroup: %v", err)
	}
	if grp.TxMode != plan.TxModeNone {
		t.Fatalf("expected TxModeNone for REPACK CONCURRENTLY, got %q", grp.TxMode)
	}
	if len(grp.Operations) != 3 || !strings.Contains(grp.Operations[1].SQL, "REPACK (CONCURRENTLY)") {
		t.Fatalf("unexpected REPACK operations: %+v", grp.Operations)
	}
	for _, op := range grp.Operations {
		if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
			t.Fatalf("exec REPACK op %q: %v", op.SQL, err)
		}
	}

	// 2. REPACK (CONCURRENTLY) table USING INDEX
	grpIdx, err := BuildRepackPlanGroup(RepackOptions{Schema: scName, Table: "items", UsingIndex: "items_pkey", Concurrently: true}, 19)
	if err != nil {
		t.Fatalf("BuildRepackPlanGroup(USING INDEX): %v", err)
	}
	for _, op := range grpIdx.Operations {
		if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
			t.Fatalf("exec REPACK USING INDEX op %q: %v", op.SQL, err)
		}
	}
}

func TestG6_PG13B_AlterConstraintEnforcedAndNotEnforced(t *testing.T) {
	sess, _, scName, cleanup := openG6TestSession(t, "g6_pg13b_enforced")
	defer cleanup()
	ctx := context.Background()
	p := New()
	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if parsePGMajorVersion(id.EngineVersion) < 18 {
		t.Skip("SKIP-PG-UNAVAILABLE: PG 18+/19 required for NOT ENFORCED / ALTER CONSTRAINT ENFORCED")
	}

	cur0, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Create parent & child with NOT ENFORCED FK and NOT ENFORCED CHECK
	desired1 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{
				{
					Name: "parents", Schema: scName,
					Columns:    []*schema.Column{{Name: "id", Type: "integer", Null: false}},
					PrimaryKey: &schema.PrimaryKey{Name: "parents_pkey", Columns: []string{"id"}},
				},
				{
					Name: "children", Schema: scName,
					Columns: []*schema.Column{
						{Name: "id", Type: "integer", Null: false},
						{Name: "parent_id", Type: "integer", Null: true},
					},
					PrimaryKey: &schema.PrimaryKey{Name: "children_pkey", Columns: []string{"id"}},
					ForeignKeys: []*schema.ForeignKey{{
						Name:       "fk_children_parent",
						Columns:    []string{"parent_id"},
						RefSchema:  scName,
						RefTable:   "parents",
						RefColumns: []string{"id"},
						OnDelete:   "NO ACTION",
						OnUpdate:   "NO ACTION",
						NotEnforce: true,
					}},
					Checks: []*schema.Check{{
						Name:       "chk_children_id_pos",
						Expr:       "id > 0",
						NotEnforce: true,
					}},
				},
			},
		}},
	}

	applyG6Plan(t, ctx, sess, cur0, desired1, false)
	cur1, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(1): %v", err)
	}
	if len(cur1.UnsupportedObjects) != 0 {
		t.Fatalf("unexpected unsupported objects: %+v", cur1.UnsupportedObjects)
	}
	ch1, err := diff.NewEngine().Compare(ctx, cur1, desired1, p.DiffHooks(), id.Capabilities)
	if err != nil || len(ch1) != 0 {
		t.Fatalf("expected 0 drift after NOT ENFORCED create, got ch=%+v err=%v", ch1, err)
	}

	// 2. Toggle BOTH constraints to ENFORCED in-place via ALTER CONSTRAINT ... ENFORCED (non-destructive!)
	desired2 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{
				desired1.Schemas[0].Tables[0],
				{
					Name: "children", Schema: scName,
					Columns:    desired1.Schemas[0].Tables[1].Columns,
					PrimaryKey: desired1.Schemas[0].Tables[1].PrimaryKey,
					ForeignKeys: []*schema.ForeignKey{{
						Name:       "fk_children_parent",
						Columns:    []string{"parent_id"},
						RefSchema:  scName,
						RefTable:   "parents",
						RefColumns: []string{"id"},
						OnDelete:   "NO ACTION",
						OnUpdate:   "NO ACTION",
						NotEnforce: false,
					}},
					Checks: []*schema.Check{{
						Name:       "chk_children_id_pos",
						Expr:       "id > 0",
						NotEnforce: false,
					}},
				},
			},
		}},
	}
	ep2 := applyG6Plan(t, ctx, sess, cur1, desired2, false)
	foundAlterEnf := 0
	for _, g := range ep2.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, "ALTER CONSTRAINT") && strings.Contains(op.SQL, " ENFORCED;") {
				foundAlterEnf++
			}
		}
	}
	if foundAlterEnf != 2 {
		t.Fatalf("expected 2 ALTER CONSTRAINT ... ENFORCED ops, got %d in %+v", foundAlterEnf, ep2.Groups)
	}

	cur2, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(2): %v", err)
	}
	ch2, err := diff.NewEngine().Compare(ctx, cur2, desired2, p.DiffHooks(), id.Capabilities)
	if err != nil || len(ch2) != 0 {
		t.Fatalf("expected 0 drift after ENFORCED toggle, got ch=%+v err=%v", ch2, err)
	}

	// 3. Toggle BOTH back to NOT ENFORCED
	ep3 := applyG6Plan(t, ctx, sess, cur2, desired1, false)
	foundAlterNotEnf := 0
	for _, g := range ep3.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, "ALTER CONSTRAINT") && strings.Contains(op.SQL, " NOT ENFORCED;") {
				foundAlterNotEnf++
			}
		}
	}
	if foundAlterNotEnf != 2 {
		t.Fatalf("expected 2 ALTER CONSTRAINT ... NOT ENFORCED ops, got %d", foundAlterNotEnf)
	}

	// 4. Version guard: PG 17 target must reject NOT ENFORCED
	pg17ID := plan.TargetIdentity{
		Dialect:       "postgres",
		Engine:        "postgres",
		EngineVersion: "17.2",
		Capabilities:  plan.Capabilities{SupportsSchemas: true},
	}
	_, err = diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		TargetIdentity: pg17ID,
		FromState:      cur2,
		ToState:        desired1,
	}, p.DiffHooks(), p.PlanRenderer())
	if !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for ALTER CONSTRAINT NOT ENFORCED on PG 17, got %v", err)
	}
}

func TestG6_PG13C_ForwardForeignKeysLivePG19(t *testing.T) {
	sess, _, scName, cleanup := openG6TestSession(t, "g6_pg13c_fwd_fk")
	defer cleanup()
	ctx := context.Background()
	p := New()
	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}

	cur0, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Forward FK (a_orders -> z_users) + cyclic mutual FKs (a_nodes <-> b_nodes) in a single plan
	desired1 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{
				{
					Name: "a_orders", Schema: scName,
					Columns: []*schema.Column{
						{Name: "id", Type: "integer", Null: false},
						{Name: "user_id", Type: "integer", Null: false},
					},
					PrimaryKey: &schema.PrimaryKey{Name: "a_orders_pkey", Columns: []string{"id"}},
					ForeignKeys: []*schema.ForeignKey{{
						Name:       "fk_orders_user",
						Columns:    []string{"user_id"},
						RefSchema:  scName,
						RefTable:   "z_users",
						RefColumns: []string{"id"},
						OnDelete:   "NO ACTION",
						OnUpdate:   "NO ACTION",
					}},
				},
				{
					Name: "a_nodes", Schema: scName,
					Columns: []*schema.Column{
						{Name: "id", Type: "integer", Null: false},
						{Name: "b_id", Type: "integer", Null: true},
					},
					PrimaryKey: &schema.PrimaryKey{Name: "a_nodes_pkey", Columns: []string{"id"}},
					ForeignKeys: []*schema.ForeignKey{{
						Name:       "fk_a_to_b",
						Columns:    []string{"b_id"},
						RefSchema:  scName,
						RefTable:   "b_nodes",
						RefColumns: []string{"id"},
						OnDelete:   "NO ACTION",
						OnUpdate:   "NO ACTION",
					}},
				},
				{
					Name: "b_nodes", Schema: scName,
					Columns: []*schema.Column{
						{Name: "id", Type: "integer", Null: false},
						{Name: "a_id", Type: "integer", Null: true},
					},
					PrimaryKey: &schema.PrimaryKey{Name: "b_nodes_pkey", Columns: []string{"id"}},
					ForeignKeys: []*schema.ForeignKey{{
						Name:       "fk_b_to_a",
						Columns:    []string{"a_id"},
						RefSchema:  scName,
						RefTable:   "a_nodes",
						RefColumns: []string{"id"},
						OnDelete:   "NO ACTION",
						OnUpdate:   "NO ACTION",
					}},
				},
				{
					Name: "z_users", Schema: scName,
					Columns:    []*schema.Column{{Name: "id", Type: "integer", Null: false}},
					PrimaryKey: &schema.PrimaryKey{Name: "z_users_pkey", Columns: []string{"id"}},
				},
			},
		}},
	}

	applyG6Plan(t, ctx, sess, cur0, desired1, false)
	cur1, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(1): %v", err)
	}
	if len(cur1.UnsupportedObjects) != 0 {
		t.Fatalf("unexpected unsupported objects: %+v", cur1.UnsupportedObjects)
	}
	ch1, err := diff.NewEngine().Compare(ctx, cur1, desired1, p.DiffHooks(), id.Capabilities)
	if err != nil || len(ch1) != 0 {
		t.Fatalf("expected 0 drift after forward/cyclic FK create, got ch=%+v err=%v", ch1, err)
	}

	// 2. Existing table a_orders gains a NEW forward FK referencing a brand-new table z_tenants created in the SAME plan!
	desired2 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: scName,
			Tables: []*schema.Table{
				{
					Name: "a_orders", Schema: scName,
					Columns: []*schema.Column{
						{Name: "id", Type: "integer", Null: false},
						{Name: "user_id", Type: "integer", Null: false},
						{Name: "tenant_id", Type: "integer", Null: true},
					},
					PrimaryKey: &schema.PrimaryKey{Name: "a_orders_pkey", Columns: []string{"id"}},
					ForeignKeys: []*schema.ForeignKey{
						desired1.Schemas[0].Tables[0].ForeignKeys[0],
						{
							Name:       "fk_orders_tenant",
							Columns:    []string{"tenant_id"},
							RefSchema:  scName,
							RefTable:   "z_tenants",
							RefColumns: []string{"id"},
							OnDelete:   "NO ACTION",
							OnUpdate:   "NO ACTION",
						},
					},
				},
				desired1.Schemas[0].Tables[1],
				desired1.Schemas[0].Tables[2],
				desired1.Schemas[0].Tables[3],
				{
					Name: "z_tenants", Schema: scName,
					Columns:    []*schema.Column{{Name: "id", Type: "integer", Null: false}},
					PrimaryKey: &schema.PrimaryKey{Name: "z_tenants_pkey", Columns: []string{"id"}},
				},
			},
		}},
	}
	applyG6Plan(t, ctx, sess, cur1, desired2, false)
	cur2, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scName}})
	if err != nil {
		t.Fatalf("InspectRealm(2): %v", err)
	}
	ch2, err := diff.NewEngine().Compare(ctx, cur2, desired2, p.DiffHooks(), id.Capabilities)
	if err != nil || len(ch2) != 0 {
		t.Fatalf("expected 0 drift after existing->new forward FK, got ch=%+v err=%v", ch2, err)
	}
}

func TestG6_Passo7_BlocoB_CodeReviewHardening(t *testing.T) {
	// 1. BuildRepackOperation error message with Concurrently: false on PG 18
	_, _, err := BuildRepackOperation(RepackOptions{Schema: "public", Table: "items", Concurrently: false}, 18)
	if !errors.Is(err, provider.ErrUnsupportedObject) || strings.Contains(err.Error(), "REPACK CONCURRENTLY") {
		t.Fatalf("expected REPACK (not REPACK CONCURRENTLY) version error on PG 18, got %v", err)
	}

	// 2. BuildForeignServerSCRAMPassthroughSQL emits ADD when optionExists=false and SET when optionExists=true
	addSQL, err := BuildForeignServerSCRAMPassthroughSQL("srv_no_opt", true, false, 19)
	if err != nil || !strings.Contains(addSQL, "OPTIONS (ADD use_scram_passthrough 'true')") {
		t.Fatalf("expected ADD option SQL, got sql=%q err=%v", addSQL, err)
	}
	setSQL, err := BuildForeignServerSCRAMPassthroughSQL("srv_with_opt", false, true, 19)
	if err != nil || !strings.Contains(setSQL, "OPTIONS (SET use_scram_passthrough 'false')") {
		t.Fatalf("expected SET option SQL, got sql=%q err=%v", setSQL, err)
	}

	// 3. Deferred FKs populate ReverseSQL + operational warnings on ALTER CONSTRAINT ENFORCED + deferred FKs after TxModeNone
	p := New()
	ctx := context.Background()
	pg19ID := plan.TargetIdentity{
		Dialect:       "postgres",
		Engine:        "postgres",
		EngineVersion: "19.0",
		Capabilities:  plan.Capabilities{SupportsSchemas: true},
	}
	epFK, err := diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		TargetIdentity: pg19ID,
		FromState:      &schema.Realm{Schemas: []*schema.Schema{{Name: "public"}}},
		ToState: &schema.Realm{Schemas: []*schema.Schema{{
			Name: "public",
			Tables: []*schema.Table{
				{
					Name: "a_child", Schema: "public",
					Columns: []*schema.Column{
						{Name: "id", Type: "integer", Null: false},
						{Name: "p_id", Type: "integer", Null: true},
					},
					PrimaryKey: &schema.PrimaryKey{Name: "a_child_pkey", Columns: []string{"id"}},
					ForeignKeys: []*schema.ForeignKey{{
						Name: "fk_child_p", Columns: []string{"p_id"},
						RefSchema: "public", RefTable: "z_parent", RefColumns: []string{"id"},
					}},
				},
				{
					Name: "z_parent", Schema: "public",
					Columns:    []*schema.Column{{Name: "id", Type: "integer", Null: false}},
					PrimaryKey: &schema.PrimaryKey{Name: "z_parent_pkey", Columns: []string{"id"}},
				},
			},
		}}},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan(deferred FK): %v", err)
	}
	foundRev := false
	for _, g := range epFK.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, "fk_child_p") && strings.Contains(op.ReverseSQL, "DROP CONSTRAINT IF EXISTS") {
				foundRev = true
			}
		}
	}
	if !foundRev {
		t.Fatalf("expected ReverseSQL on deferred FK op, got %+v", epFK.Groups)
	}

	// Operational warning on ALTER CONSTRAINT ENFORCED and NOT ENFORCED
	fromChk := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "public",
		Tables: []*schema.Table{{
			Name: "t", Schema: "public",
			Columns: []*schema.Column{{Name: "id", Type: "integer", Null: false}},
			Checks:  []*schema.Check{{Name: "chk_pos", Expr: "id > 0", NotEnforce: true}},
		}},
	}}}
	toChk := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "public",
		Tables: []*schema.Table{{
			Name: "t", Schema: "public",
			Columns: []*schema.Column{{Name: "id", Type: "integer", Null: false}},
			Checks:  []*schema.Check{{Name: "chk_pos", Expr: "id > 0", NotEnforce: false}},
		}},
	}}}
	epEnf, err := diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		TargetIdentity: pg19ID,
		FromState:      fromChk,
		ToState:        toChk,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil || len(epEnf.Groups) == 0 || len(epEnf.Groups[0].Warnings) == 0 || !strings.Contains(epEnf.Groups[0].Warnings[0], "PG-13B") {
		t.Fatalf("expected PG-13B warning on ALTER CONSTRAINT ENFORCED, got ep=%+v err=%v", epEnf, err)
	}

	// 4. Live PG 19.0 test: ADD use_scram_passthrough on a foreign server created WITHOUT the option, then SET
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL")
	}
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if parsePGMajorVersion(id.EngineVersion) < 18 {
		t.Skip("SKIP-PG-UNAVAILABLE: PG 18+ required for use_scram_passthrough ADD/SET test")
	}

	srvName := "stratum_g6_scram_add_srv"
	_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SERVER IF EXISTS %s CASCADE;`, quoteIdent(srvName)))
	if err := sess.Executor().ExecNonTx(ctx, `CREATE EXTENSION IF NOT EXISTS postgres_fdw;`); err != nil {
		t.Fatalf("CREATE EXTENSION postgres_fdw: %v", err)
	}
	if err := sess.Executor().ExecNonTx(ctx, fmt.Sprintf(
		`CREATE SERVER %s FOREIGN DATA WRAPPER postgres_fdw OPTIONS (host '127.0.0.1', dbname 'stratum_test');`,
		quoteIdent(srvName),
	)); err != nil {
		t.Fatalf("CREATE SERVER without use_scram_passthrough: %v", err)
	}
	defer func() {
		_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SERVER IF EXISTS %s CASCADE;`, quoteIdent(srvName)))
		_ = sess.Executor().ExecNonTx(ctx, `DROP EXTENSION IF EXISTS postgres_fdw CASCADE;`)
	}()

	pgSess := sess.(*session)
	list0, err := pgSess.InspectSCRAMPassthrough(ctx)
	if err != nil {
		t.Fatalf("InspectSCRAMPassthrough(0): %v", err)
	}
	var st0 *SCRAMPassthroughStatus
	for i := range list0 {
		if list0[i].ServerName == srvName {
			st0 = &list0[i]
			break
		}
	}
	if st0 == nil || st0.HasSCRAMPassthroughOption || st0.UseSCRAMPassthrough {
		t.Fatalf("expected server without option initially, got %+v", st0)
	}

	// ADD option live
	stmtAdd, err := BuildForeignServerSCRAMPassthroughSQL(srvName, true, st0.HasSCRAMPassthroughOption, 19)
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, stmtAdd); err != nil {
		t.Fatalf("exec ADD %s: %v", stmtAdd, err)
	}
	list1, err := pgSess.InspectSCRAMPassthrough(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var st1 *SCRAMPassthroughStatus
	for i := range list1 {
		if list1[i].ServerName == srvName {
			st1 = &list1[i]
			break
		}
	}
	if st1 == nil || !st1.HasSCRAMPassthroughOption || !st1.UseSCRAMPassthrough {
		t.Fatalf("expected HasSCRAMPassthroughOption=true and UseSCRAMPassthrough=true after ADD, got %+v", st1)
	}

	// SET option live
	stmtSet, err := BuildForeignServerSCRAMPassthroughSQL(srvName, false, st1.HasSCRAMPassthroughOption, 19)
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, stmtSet); err != nil {
		t.Fatalf("exec SET %s: %v", stmtSet, err)
	}
}

func TestCodeReview_DeferredFKDrainsBeforeNonTxAndAuxMuRace(t *testing.T) {
	// 1. Deferred FK whose target already exists MUST drain BEFORE a TxModeNone group (ALTA #3)
	p := New()
	ctx := context.Background()
	pg19ID := plan.TargetIdentity{
		Dialect:       "postgres",
		Engine:        "postgres",
		EngineVersion: "19.0",
		Capabilities:  plan.Capabilities{SupportsSchemas: true},
	}
	req := plan.PlanRequest{
		TargetIdentity: pg19ID,
		Changes: []plan.Change{
			{
				Kind:       plan.ChangeAddTable,
				Schema:     "public",
				ObjectName: "parents",
				Payload: &schema.Table{
					Name: "parents", Schema: "public",
					Columns:    []*schema.Column{{Name: "id", Type: "integer", Null: false}},
					PrimaryKey: &schema.PrimaryKey{Name: "parents_pkey", Columns: []string{"id"}},
				},
			},
			{
				Kind:       plan.ChangeAddTable,
				Schema:     "public",
				ObjectName: "children",
				Payload: &schema.Table{
					Name: "children", Schema: "public",
					Columns: []*schema.Column{
						{Name: "id", Type: "integer", Null: false},
						{Name: "parent_id", Type: "integer", Null: true},
					},
					PrimaryKey: &schema.PrimaryKey{Name: "children_pkey", Columns: []string{"id"}},
					ForeignKeys: []*schema.ForeignKey{{
						Name: "fk_child_parent", Columns: []string{"parent_id"},
						RefSchema: "public", RefTable: "parents", RefColumns: []string{"id"},
					}},
				},
			},
			{
				Kind:       plan.ChangeAddIndex,
				Schema:     "public",
				ParentName: "children",
				ObjectName: "idx_children_parent",
				Payload:    &schema.Index{Name: "idx_children_parent", Parts: []schema.IndexPart{{Column: "parent_id"}}},
			},
		},
	}
	groups, err := renderGroupsExpanded(ctx, req, true)
	if err != nil {
		t.Fatalf("renderGroupsExpanded: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("expected 2 groups (atomic with FK + concurrent index), got %d: %+v", len(groups), groups)
	}
	foundFKInFirst := false
	for _, op := range groups[0].Operations {
		if strings.Contains(op.SQL, "fk_child_parent") {
			foundFKInFirst = true
		}
	}
	if !foundFKInFirst {
		t.Fatalf("expected ready FK to drain into atomic group 0 BEFORE TxModeNone group, got groups=%+v", groups)
	}

	// 2. Concurrent ListRevisions + Acquire/unlock on the same session under -race (MÉDIA #4)
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL")
	}
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 10)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				if _, err := sess.RevisionStore().ListRevisions(ctx); err != nil {
					errCh <- err
				}
			} else {
				unlock, err := sess.Locker().Acquire(ctx, fmt.Sprintf("stratum_race_test_%d", idx), 2*time.Second)
				if err != nil {
					errCh <- err
					return
				}
				if err := unlock(ctx); err != nil {
					errCh <- err
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent auxConn access failed: %v", err)
	}
}
