package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"stratum/pkg/cli"
	"stratum/pkg/devdb"
	"stratum/pkg/diff"
	"stratum/pkg/hclschema"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
	"stratum/pkg/schema"
)

func replacePGDBName(rawDSN, dbName string) (string, error) {
	u, err := url.Parse(rawDSN)
	if err != nil {
		return "", err
	}
	u.Path = "/" + dbName
	return u.String(), nil
}

func createTempPGDB(t *testing.T, adminDSN, prefix string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("pg connect admin: %v", err)
	}
	dbName := fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano()%1_000_000_000)
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, dbName)); err != nil {
		_ = conn.Close(ctx)
		t.Fatalf("CREATE DATABASE %s: %v", dbName, err)
	}
	_ = conn.Close(ctx)
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), adminDSN)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		_, _ = c.Exec(context.Background(), fmt.Sprintf(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid()`, dbName))
		_, _ = c.Exec(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, dbName))
	})
	dsn, err := replacePGDBName(adminDSN, dbName)
	if err != nil {
		t.Fatalf("replace db name: %v", err)
	}
	return dsn
}

func TestPostgresCLI_InspectDiffMigrateAndGuards(t *testing.T) {
	adminDSN := os.Getenv("STRATUM_TEST_PG_URL")
	if adminDSN == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL to run live PostgreSQL CLI integration tests")
	}

	targetDSN := createTempPGDB(t, adminDSN, "stratum_cli_tgt")
	devDSN := createTempPGDB(t, adminDSN, "stratum_cli_dev")

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, targetDSN)
	if err != nil {
		t.Fatalf("connect target: %v", err)
	}
	_, err = conn.Exec(ctx, `
		CREATE TABLE public.users (
			id integer PRIMARY KEY,
			email text NOT NULL,
			age integer CHECK (age >= 0)
		);
		CREATE UNIQUE INDEX idx_users_email ON public.users (email) WHERE (email <> '');
		CREATE INDEX idx_users_age ON public.users (age);
		CREATE TABLE public.orders (
			id integer PRIMARY KEY,
			user_id integer NOT NULL REFERENCES public.users (id) ON DELETE CASCADE,
			total integer NOT NULL DEFAULT 0
		);
	`)
	_ = conn.Close(ctx)
	if err != nil {
		t.Fatalf("seed target PG DB: %v", err)
	}

	// 1. stratum schema inspect -u postgres://... (HCL + SQL)
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"schema", "inspect", "-u", targetDSN}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("schema inspect (HCL) failed (code=%d): %s", code, errBuf.String())
	}
	hclOut := out.String()
	for _, want := range []string{`schema "public"`, `table "users"`, `table "orders"`, `foreign_key`, `check`, `index "idx_users_email"`} {
		if !strings.Contains(hclOut, want) {
			t.Fatalf("expected %q in PG HCL output:\n%s", want, hclOut)
		}
	}

	// 2. PG-02 & PG-03 DevDB Guard checks
	if _, err := devdb.ValidatePGDevURL(ctx, targetDSN, targetDSN); err == nil {
		t.Fatal("PG-02: expected ValidatePGDevURL to reject same DB as target")
	}
	if _, err := devdb.ValidatePGDevURL(ctx, targetDSN); err == nil {
		t.Fatal("PG-02: expected ValidatePGDevURL to reject non-empty dev DB")
	}
	warns, err := devdb.ValidatePGDevURL(ctx, devDSN, targetDSN)
	if err != nil {
		t.Fatalf("ValidatePGDevURL on clean distinct dev DB failed: %v", err)
	}
	hasPG03 := false
	for _, w := range warns {
		if strings.Contains(w, "PG-03") {
			hasPG03 = true
		}
	}
	if !hasPG03 {
		t.Fatalf("expected PG-03 same-cluster warning, got: %v", warns)
	}

	// 3. stratum schema diff --from postgres://... --to file://desired.sql --dev-url postgres://...
	tmp := t.TempDir()
	desiredSQL := filepath.Join(tmp, "desired.sql")
	if err := os.WriteFile(desiredSQL, []byte(`
		CREATE TABLE public.users (
			id integer PRIMARY KEY,
			email text NOT NULL,
			age integer CHECK (age >= 0),
			bio text
		);
		CREATE UNIQUE INDEX idx_users_email ON public.users (email) WHERE (email <> '');
		CREATE INDEX idx_users_bio ON public.users (bio);
		CREATE TABLE public.orders (
			id integer PRIMARY KEY,
			user_id integer NOT NULL REFERENCES public.users (id) ON DELETE CASCADE,
			total bigint NOT NULL DEFAULT 0
		);
	`), 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"schema", "diff", "--from", targetDSN, "--to", "file://" + desiredSQL, "--dev-url", devDSN}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("schema diff failed (code=%d): %s", code, errBuf.String())
	}
	diffSQL := out.String()
	for _, want := range []string{`ADD COLUMN "bio"`, `CREATE INDEX "idx_users_bio"`, `ALTER COLUMN "total" TYPE bigint`} {
		if !strings.Contains(diffSQL, want) {
			t.Fatalf("expected %q in PG schema diff:\n%s", want, diffSQL)
		}
	}

	// 4. PG-05: diff.concurrent_index block in atlas.hcl emits CONCURRENTLY + statement_timeout = 0 + txmode none
	atlasHCL := filepath.Join(tmp, "atlas.hcl")
	if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
env "pg" {
  url = %q
  dev = %q
  src = "file://desired.sql"
  diff {
    concurrent_index {
      create = true
      drop = true
    }
  }
}
`, targetDSN, devDSN)), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"schema", "diff", "-c", atlasHCL, "--env", "pg"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("schema diff (concurrent_index) failed (code=%d): %s", code, errBuf.String())
	}
	diffConc := out.String()
	if !strings.Contains(diffConc, "CREATE INDEX CONCURRENTLY") || !strings.Contains(diffConc, "DROP INDEX CONCURRENTLY") || !strings.Contains(diffConc, "idx_users_age") || !strings.Contains(diffConc, "SET statement_timeout = 0;") || !strings.Contains(diffConc, "RESET statement_timeout;") {
		t.Fatalf("PG-05: expected CREATE/DROP INDEX CONCURRENTLY (idx_users_age), SET statement_timeout = 0, and RESET statement_timeout in diff:\n%s", diffConc)
	}

	// 5. stratum migrate diff + migrate validate for PostgreSQL
	migDir := filepath.Join(tmp, "migrations")
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "diff", "init_pg", "--dir", "file://" + migDir, "--to", "file://" + desiredSQL, "--dev-url", devDSN}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate diff (PG) failed (code=%d): %s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "validate", "--dir", "file://" + migDir, "--dev-url", devDSN}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate validate (PG) failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "atlas.sum OK") {
		t.Fatalf("expected atlas.sum OK, got: %s", out.String())
	}

	// Second migrate diff with identical desired schema must report synced
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "diff", "noop_pg", "--dir", "file://" + migDir, "--to", "file://" + desiredSQL, "--dev-url", devDSN}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate diff noop (PG) failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "synced") {
		t.Fatalf("expected synced message, got: %s", out.String())
	}

	// 6. PG-06: indisvalid=false detection via direct catalog simulation in a dedicated temp DB
	invalidDSN := createTempPGDB(t, adminDSN, "stratum_cli_inv")
	p := postgres.New()
	sess, err := p.Open(ctx, invalidDSN, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open invalid test DB: %v", err)
	}
	defer sess.Close(ctx)
	if err := sess.Executor().ExecNonTx(ctx, `
		CREATE TABLE public.dups (id integer);
		INSERT INTO public.dups VALUES (1), (1);
	`); err != nil {
		t.Fatalf("seed dups: %v", err)
	}
	// CREATE UNIQUE INDEX CONCURRENTLY on duplicate rows fails and leaves an indisvalid=false index in PG!
	_ = sess.Executor().ExecNonTx(ctx, `CREATE UNIQUE INDEX CONCURRENTLY idx_dups_bad ON public.dups (id);`)
	sc, err := sess.Inspector().InspectSchema(ctx, "public", provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema(invalid): %v", err)
	}
	foundPG06 := false
	for _, u := range sc.UnsupportedObjects {
		if u.Kind == "invalid_index" && u.Name == "idx_dups_bad" && strings.Contains(u.Reason, "DROP INDEX CONCURRENTLY") {
			foundPG06 = true
		}
	}
	if !foundPG06 {
		t.Fatalf("PG-06: expected invalid_index UnsupportedObject for idx_dups_bad, got: %+v", sc.UnsupportedObjects)
	}
}

func TestPostgresHCL_DefaultPublicSchemaRoundTrip(t *testing.T) {
	hclSrc := `
table "accounts" {
  column "id" {
    type = integer
    null = false
  }
  column "email" {
    type = text
    null = false
  }
  primary_key {
    columns = [column.id]
  }
}
`
	realm, err := hclschema.Unmarshal("postgres", []byte(hclSrc), "accounts.hcl")
	if err != nil {
		t.Fatalf("hclschema.Unmarshal(postgres): %v", err)
	}
	if len(realm.Schemas) != 1 || realm.Schemas[0].Name != "public" {
		t.Fatalf("expected default schema 'public', got: %+v", realm.Schemas)
	}
	if len(realm.Schemas[0].Tables) != 1 || realm.Schemas[0].Tables[0].Schema != "public" {
		t.Fatalf("expected table.Schema == 'public', got: %+v", realm.Schemas[0].Tables)
	}
	rendered, err := hclschema.Marshal("postgres", realm)
	if err != nil {
		t.Fatalf("hclschema.Marshal(postgres): %v", err)
	}
	if !strings.Contains(string(rendered), `schema "public"`) || !strings.Contains(string(rendered), `schema = schema.public`) {
		t.Fatalf("expected rendered HCL to reference schema.public:\n%s", string(rendered))
	}
}

func TestPostgres_AllowDestructiveGuards(t *testing.T) {
	ctx := context.Background()
	p := postgres.New()
	eng := diff.NewEngine()
	caps := plan.Capabilities{SupportsSchemas: true}
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "public",
			Tables: []*schema.Table{
				{
					Schema: "public",
					Name:   "parent",
					Columns: []*schema.Column{
						{Name: "id", Type: "integer", Null: false},
					},
					PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
				},
				{
					Schema: "public",
					Name:   "child",
					Columns: []*schema.Column{
						{Name: "id", Type: "integer", Null: false},
						{Name: "parent_id", Type: "integer", Null: false},
						{Name: "age", Type: "integer", Null: true},
					},
					PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
					ForeignKeys: []*schema.ForeignKey{{
						Name:       "fk_child_parent",
						Columns:    []string{"parent_id"},
						RefSchema:  "public",
						RefTable:   "parent",
						RefColumns: []string{"id"},
					}},
					Checks: []*schema.Check{{
						Name: "chk_age",
						Expr: "(age >= 0)",
					}},
					Indexes: []*schema.Index{{
						Name:  "idx_child_age",
						Parts: []schema.IndexPart{{Column: "age"}},
					}},
				},
			},
		}},
	}

	// 1. DROP TABLE blocked when AllowDestructive=false
	toDropTable := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name:   "public",
			Tables: []*schema.Table{from.Schemas[0].Tables[0]},
		}},
	}
	changes, err := eng.Compare(ctx, from, toDropTable, p.DiffHooks(), caps)
	if err != nil {
		t.Fatalf("eng.Compare drop table: %v", err)
	}
	if _, err := p.PlanRenderer().RenderGroups(ctx, plan.PlanRequest{
		FromState: from,
		ToState:   toDropTable,
		Changes:   changes,
		Options:   plan.PlanOptions{AllowDestructive: false},
	}); err == nil {
		t.Fatal("expected AllowDestructive=false to block PG DROP TABLE")
	}

	// 2. DROP INDEX / DROP FK / DROP CHECK blocked when AllowDestructive=false
	toDropConstraints := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "public",
			Tables: []*schema.Table{
				from.Schemas[0].Tables[0],
				{
					Schema:     "public",
					Name:       "child",
					Columns:    from.Schemas[0].Tables[1].Columns,
					PrimaryKey: from.Schemas[0].Tables[1].PrimaryKey,
				},
			},
		}},
	}
	changes2, err := eng.Compare(ctx, from, toDropConstraints, p.DiffHooks(), caps)
	if err != nil {
		t.Fatalf("eng.Compare drop constraints: %v", err)
	}
	if _, err := p.PlanRenderer().RenderGroups(ctx, plan.PlanRequest{
		FromState: from,
		ToState:   toDropConstraints,
		Changes:   changes2,
		Options:   plan.PlanOptions{AllowDestructive: false},
	}); err == nil {
		t.Fatal("expected AllowDestructive=false to block PG DROP INDEX / DROP FK / DROP CHECK")
	}
	if _, err := p.PlanRenderer().RenderGroups(ctx, plan.PlanRequest{
		FromState: from,
		ToState:   toDropConstraints,
		Changes:   changes2,
		Options:   plan.PlanOptions{AllowDestructive: true},
	}); err != nil {
		t.Fatalf("expected AllowDestructive=true to allow PG drops, got: %v", err)
	}
}

func TestPostgres_UniqueConstraintAndSessionPinning(t *testing.T) {
	adminDSN := os.Getenv("STRATUM_TEST_PG_URL")
	if adminDSN == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL to run live PostgreSQL tests")
	}
	ctx := context.Background()
	dbDSN := createTempPGDB(t, adminDSN, "stratum_cli_uniq")

	conn, err := pgx.Connect(ctx, dbDSN)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	// PG-04: direct connection must pass CheckSessionPinning
	if err := postgres.CheckSessionPinning(ctx, conn); err != nil {
		_ = conn.Close(ctx)
		t.Fatalf("CheckSessionPinning failed on direct connection: %v", err)
	}
	_, err = conn.Exec(ctx, `
		CREATE TABLE public.members (
			id integer PRIMARY KEY,
			code text NOT NULL UNIQUE
		);
	`)
	_ = conn.Close(ctx)
	if err != nil {
		t.Fatalf("create table with UNIQUE constraint: %v", err)
	}

	p := postgres.New()
	sess, err := p.Open(ctx, dbDSN, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)
	sc, err := sess.Inspector().InspectSchema(ctx, "public", provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema: %v", err)
	}
	if len(sc.UnsupportedObjects) != 0 {
		t.Fatalf("expected standard UNIQUE constraint to be modeled cleanly without UnsupportedObjects, got: %+v", sc.UnsupportedObjects)
	}
	if len(sc.Tables) != 1 || len(sc.Tables[0].Indexes) != 1 || !sc.Tables[0].Indexes[0].Unique {
		t.Fatalf("expected backing unique index on members.code, got tables=%+v", sc.Tables)
	}
}
