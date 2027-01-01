package aceite_test

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

// TestAceite_RandomPostgres1000 generates 1,000 random PostgreSQL schemas with a recorded seed,
// including intentionally unsupported features, and verifies that EVERY case is either:
// (a) rejected with UnsupportedObject, OR
// (b) recreated identically in a scratch schema and verified against raw pg_catalog.
func TestAceite_RandomPostgres1000(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL")
	}
	seed := getSeed(t)
	rng := rand.New(rand.NewSource(seed + 1))
	const total = 1000

	ctx := context.Background()
	p := postgres.New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	sc := "aceite_rand_pg"
	scVerify := "aceite_rand_pg_verify"
	_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q; DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, sc, sc, scVerify, scVerify))
	defer func() {
		_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; DROP SCHEMA IF EXISTS %q CASCADE;`, sc, scVerify))
	}()

	rawConn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close(ctx)

	capturePGRaw := func(schemaName, tblName string) (string, error) {
		var sb strings.Builder
		r, err := rawConn.Query(ctx, `
			SELECT a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull,
			       COALESCE(pg_get_expr(ad.adbin, ad.adrelid), ''), a.attgenerated::text, a.attidentity::text,
			       c.relpersistence::text, c.relrowsecurity, c.reloptions IS NOT NULL, c.relacl IS NOT NULL
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
			LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = c.oid AND ad.adnum = a.attnum
			WHERE n.nspname = $1 AND c.relname = $2
			ORDER BY a.attnum`, schemaName, tblName)
		if err != nil {
			return "", err
		}
		for r.Next() {
			var an, tp, df, ag, ai, rp string
			var nn, rls, ro, ra bool
			if err := r.Scan(&an, &tp, &nn, &df, &ag, &ai, &rp, &rls, &ro, &ra); err != nil {
				r.Close()
				return "", err
			}
			fmt.Fprintf(&sb, "COL:%s|%s|%v|%s|%s|%s|%s|%v|%v|%v\n", an, tp, nn, df, ag, ai, rp, rls, ro, ra)
		}
		r.Close()
		var pkDef string
		_ = rawConn.QueryRow(ctx, `
			SELECT COALESCE(pg_get_constraintdef(con.oid), '')
			FROM pg_catalog.pg_constraint con
			JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relname = $2 AND con.contype = 'p'`, schemaName, tblName).Scan(&pkDef)
		fmt.Fprintf(&sb, "PK:%s\n", pkDef)
		return sb.String(), nil
	}

	colTypes := []string{"integer", "text", "boolean", "bigint"}
	accepted := 0
	rejected := 0

	for i := 0; i < total; i++ {
		tname := fmt.Sprintf("pgt_%d", i)
		injectUnsup := rng.Intn(2) == 0
		var extraSQL string
		unlogged := ""
		withClause := ""
		colExtra := ""
		if injectUnsup {
			switch rng.Intn(7) {
			case 0:
				unlogged = "UNLOGGED "
			case 1:
				withClause = " WITH (fillfactor = 75)"
			case 2:
				extraSQL = fmt.Sprintf(`ALTER TABLE %q.%q FORCE ROW LEVEL SECURITY;`, sc, tname)
			case 3:
				extraSQL = fmt.Sprintf(`COMMENT ON TABLE %q.%q IS 'c';`, sc, tname)
			case 4:
				colExtra = " UNIQUE DEFERRABLE INITIALLY DEFERRED"
			case 5:
				extraSQL = fmt.Sprintf(`GRANT SELECT ON %q.%q TO PUBLIC;`, sc, tname)
			case 6:
				extraSQL = fmt.Sprintf(`ALTER TABLE %q.%q ADD CONSTRAINT chk_notvalid CHECK (z_col IS NOT NULL) NOT VALID;`, sc, tname)
			}
		}

		ct := colTypes[rng.Intn(len(colTypes))]
		notNull := ""
		if rng.Intn(2) == 0 {
			notNull = " NOT NULL"
		}
		ddl := fmt.Sprintf(`CREATE %sTABLE %q.%q (id integer PRIMARY KEY, z_col %s%s%s, a_col text)%s;`,
			unlogged, sc, tname, ct, notNull, colExtra, withClause)
		if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
			t.Fatalf("case %d setup failed: %v\nDDL: %s", i, err, ddl)
		}
		if extraSQL != "" {
			if err := sess.Executor().ExecNonTx(ctx, extraSQL); err != nil {
				t.Fatalf("case %d extra setup failed: %v\nSQL: %s", i, err, extraSQL)
			}
		}

		realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{sc}})
		if err != nil {
			t.Fatalf("case %d InspectRealm failed: %v", i, err)
		}
		isUnsup := len(realm.Schemas) > 0 && len(realm.Schemas[0].UnsupportedObjects) > 0
		if isUnsup {
			rejected++
		} else {
			accepted++
			if injectUnsup {
				t.Fatalf("ACEITE PG FAIL (seed=%d, case=%d): intentionally unsupported PG DDL was ACCEPTED!\nDDL: %s\nExtra: %s",
					seed, i, ddl, extraSQL)
			}
			// Parte A1: full pipeline Compare -> GeneratePlan -> Exec in verify schema -> Inspect -> raw pg_catalog + Compare=0
			eng := diff.NewEngine()
			emptyVerify := &schema.Realm{Schemas: []*schema.Schema{{Name: scVerify}}}
			verifyTables := make([]*schema.Table, len(realm.Schemas[0].Tables))
			for ti, tb := range realm.Schemas[0].Tables {
				cp := *tb
				cp.Schema = scVerify
				verifyTables[ti] = &cp
			}
			desiredVerify := &schema.Realm{Schemas: []*schema.Schema{{
				Name:   scVerify,
				Tables: verifyTables,
			}}}
			chgs, cErr := eng.Compare(ctx, emptyVerify, desiredVerify, p.DiffHooks(), plan.Capabilities{SupportsSchemas: true})
			if cErr != nil {
				t.Fatalf("case %d PG Compare(empty, desired) failed: %v", i, cErr)
			}
			ep, gErr := eng.GeneratePlan(ctx, plan.PlanRequest{
				ToolVersion: "aceite",
				FromState:   emptyVerify,
				ToState:     desiredVerify,
				Changes:     chgs,
			}, p.DiffHooks(), p.PlanRenderer())
			if gErr != nil {
				t.Fatalf("case %d PG GeneratePlan failed for accepted PG table: %v", i, gErr)
			}
			rendSQL := ep.Groups[0].Operations[0].SQL
			if err := sess.Executor().ExecNonTx(ctx, rendSQL); err != nil {
				t.Fatalf("case %d rendered PG SQL failed in verify schema: %v\nSQL: %s", i, err, rendSQL)
			}
			origCat, err1 := capturePGRaw(sc, tname)
			verCat, err2 := capturePGRaw(scVerify, tname)
			if err1 != nil || err2 != nil || origCat != verCat {
				t.Fatalf("ACEITE PG FAIL (seed=%d, case=%d): raw pg_catalog mismatch (incl. column order)!\nerr1=%v err2=%v\nOrig:\n%s\nVerify:\n%s",
					seed, i, err1, err2, origCat, verCat)
			}
			verRealm, vErr := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{scVerify}})
			if vErr != nil {
				t.Fatalf("case %d PG InspectRealm(verify) failed: %v", i, vErr)
			}
			zeroChgs, zErr := eng.Compare(ctx, desiredVerify, verRealm, p.DiffHooks(), plan.Capabilities{SupportsSchemas: true})
			if zErr != nil || len(zeroChgs) != 0 {
				t.Fatalf("ACEITE PG FAIL (seed=%d, case=%d): expected 0 changes after full round-trip, got changes=%v err=%v", seed, i, zeroChgs, zErr)
			}
			_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %q.%q CASCADE;`, scVerify, tname))
		}
		_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %q.%q CASCADE;`, sc, tname))
	}
	t.Logf("RandomPostgres1000 DONE (seed=%d): accepted=%d rejected=%d", seed, accepted, rejected)
}

// TestAceite_SingleAttributeMutation verifies Acceptance #3:
// mutating a single attribute at a time on inspected schemas MUST produce a change or error, NEVER silence.
func TestAceite_SingleAttributeMutation(t *testing.T) {
	ctx := context.Background()
	eng := diff.NewEngine()
	p := sqlite.New()
	dbPath := filepath.Join(t.TempDir(), "mut.db")
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE items (id INTEGER PRIMARY KEY, title TEXT NOT NULL DEFAULT 'a', qty INTEGER)`); err != nil {
		t.Fatal(err)
	}
	orig, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatal(err)
	}

	cloneRealm := func(src *schema.Realm) *schema.Realm {
		t0 := src.Schemas[0].Tables[0]
		cols := make([]*schema.Column, len(t0.Columns))
		for i, c := range t0.Columns {
			cc := *c
			cols[i] = &cc
		}
		var pk *schema.PrimaryKey
		if t0.PrimaryKey != nil {
			pkc := *t0.PrimaryKey
			pkc.Columns = append([]string(nil), t0.PrimaryKey.Columns...)
			pk = &pkc
		}
		return &schema.Realm{
			Schemas: []*schema.Schema{{
				Name: src.Schemas[0].Name,
				Tables: []*schema.Table{{
					Name:       t0.Name,
					Columns:    cols,
					PrimaryKey: pk,
				}},
			}},
		}
	}

	mutations := []struct {
		name string
		fn   func(*schema.Realm)
	}{
		{"flip_null", func(r *schema.Realm) {
			r.Schemas[0].Tables[0].Columns[1].Null = !r.Schemas[0].Tables[0].Columns[1].Null
		}},
		{"change_default", func(r *schema.Realm) { r.Schemas[0].Tables[0].Columns[1].Default = "'b'" }},
		{"change_type", func(r *schema.Realm) { r.Schemas[0].Tables[0].Columns[2].Type = "REAL" }},
		{"drop_pk", func(r *schema.Realm) { r.Schemas[0].Tables[0].PrimaryKey = nil }},
		{"drop_col", func(r *schema.Realm) { r.Schemas[0].Tables[0].Columns = r.Schemas[0].Tables[0].Columns[:2] }},
		{"add_col", func(r *schema.Realm) {
			r.Schemas[0].Tables[0].Columns = append(r.Schemas[0].Tables[0].Columns, &schema.Column{Name: "extra", Type: "TEXT"})
		}},
		{"set_strict", func(r *schema.Realm) { r.Schemas[0].Tables[0].Strict = true }},
		{"set_without_rowid", func(r *schema.Realm) { r.Schemas[0].Tables[0].WithoutRowID = true }},
	}

	for _, m := range mutations {
		t.Run(m.name, func(t *testing.T) {
			mut := cloneRealm(orig)
			m.fn(mut)
			ch, err := eng.Compare(ctx, orig, mut, p.DiffHooks(), plan.Capabilities{})
			if err == nil && len(ch) == 0 {
				t.Fatalf("ACCEPTANCE 3 FAIL: single-attribute mutation %q produced 0 changes and nil error!", m.name)
			}
		})
	}
	_ = strings.TrimSpace("")
}
