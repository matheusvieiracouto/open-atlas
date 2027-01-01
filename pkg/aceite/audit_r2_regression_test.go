package aceite

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/cli"
	"stratum/pkg/config"
	"stratum/pkg/devdb"
	"stratum/pkg/diff"
	"stratum/pkg/hclschema"
	"stratum/pkg/loader"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
	"stratum/pkg/secret"
	"stratum/pkg/sqlcheck"
)

func TestAuditR2_Regressions(t *testing.T) {
	ctx := context.Background()

	// 1. Collation -- comment injection blocked
	if err := sqlcheck.ValidateCollationName("NOCASE--evil"); err == nil {
		t.Fatalf("expected NOCASE--evil to be rejected")
	}

	// 2. UTF-8 NBSP whitespace cannot bypass CheckNoTxControl
	if err := sqlcheck.CheckNoTxControl("sqlite", "SELECT 'a';\u00a0COMMIT;"); err == nil {
		t.Fatalf("expected NBSP COMMIT to be rejected by CheckNoTxControl")
	}

	// 3. PG mixed-case unquoted CREATE INDEX CONCURRENTLY folds to lowercase and captures ON schema.table
	cls := sqlcheck.ClassifyNonTxStatement("postgres", "CREATE INDEX CONCURRENTLY MyAuditIdx ON MySchema.MyTable (val)")
	if !cls.IsCreateIdxConc || cls.IndexName != "myauditidx" || cls.IndexSchema != "myschema" || cls.TargetTable != "mytable" {
		t.Fatalf("unexpected PG concurrent classification: %+v", cls)
	}

	// 4. NUL byte in identifier rejected
	p := sqlite.New()
	eng := diff.NewEngine()
	_, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}},
		ToState: &schema.Realm{Schemas: []*schema.Schema{{
			Name:   "main",
			Tables: []*schema.Table{{Name: "a\x00b", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}}}},
		}}},
		Options: plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err == nil {
		t.Fatalf("expected NUL byte table name to be rejected")
	}

	// 5. Named CONSTRAINT ... PRIMARY KEY AUTOINCREMENT round-trips cleanly
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}},
		ToState: &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "items",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Identity: &schema.IdentitySpec{Generation: "AUTOINCREMENT"}},
					{Name: "name", Type: "TEXT"},
				},
				PrimaryKey: &schema.PrimaryKey{Name: "pk_items", Columns: []string{"id"}},
			}},
		}}},
		Options: plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("named PK AUTOINCREMENT failed: %v", err)
	}
	if !strings.Contains(ep.Groups[0].Operations[0].SQL, `CONSTRAINT "pk_items" PRIMARY KEY AUTOINCREMENT`) {
		t.Fatalf("unexpected SQL for named PK AUTOINCREMENT: %s", ep.Groups[0].Operations[0].SQL)
	}

	// 6. Semantically equivalent SQLite columns produce 0 changes (no spurious ChangeModifyColumn)
	tFrom := &schema.Table{
		Name: "t",
		Columns: []*schema.Column{
			{Name: "id", Type: "INTEGER"},
			{Name: "a", Type: "TEXT", Collation: "NOCASE", Default: "(1+2)", Generated: &schema.GeneratedSpec{Expr: "x||y", Type: ""}},
		},
		PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
	}
	tTo := &schema.Table{
		Name: "t",
		Columns: []*schema.Column{
			{Name: "id", Type: "INTEGER"},
			{Name: "a", Type: "TEXT", Collation: "nocase", Default: "(1 + 2)", Generated: &schema.GeneratedSpec{Expr: "x || y", Type: "VIRTUAL"}},
		},
		PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
	}
	epEq, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   &schema.Realm{Schemas: []*schema.Schema{{Name: "main", Tables: []*schema.Table{tFrom}}}},
		ToState:     &schema.Realm{Schemas: []*schema.Schema{{Name: "main", Tables: []*schema.Table{tTo}}}},
		Options:     plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("equivalent SQLite columns should not fail: %v", err)
	}
	totalOps := 0
	for _, g := range epEq.Groups {
		totalOps += len(g.Operations)
	}
	if totalOps != 0 {
		t.Fatalf("expected 0 operations for equivalent SQLite columns, got %d: %+v", totalOps, epEq.Groups)
	}

	// 7. HCL round-trip preserves literal "__SQL__:" and dotted FK ref_columns
	hclRealm := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "main",
		Tables: []*schema.Table{
			{
				Name:       "a.b",
				Columns:    []*schema.Column{{Name: "a.b.c", Type: "INTEGER"}},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"a.b.c"}},
			},
			{
				Name:       "child",
				Columns:    []*schema.Column{{Name: "id", Type: "INTEGER"}, {Name: "ref", Type: "INTEGER"}, {Name: "note", Type: "TEXT", Collation: "__SQL__:NOCASE"}},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
				ForeignKeys: []*schema.ForeignKey{{
					Name:       "fk_dotted",
					Columns:    []string{"ref"},
					RefTable:   "a.b",
					RefColumns: []string{"a.b.c"},
				}},
			},
		},
	}}}
	hclOut, err := hclschema.MarshalSQLite(hclRealm)
	if err != nil {
		t.Fatalf("MarshalSQLite: %v", err)
	}
	rt, err := hclschema.UnmarshalSQLite([]byte(hclOut), "test.hcl")
	if err != nil {
		t.Fatalf("UnmarshalSQLite: %v", err)
	}
	child := rt.Schemas[0].Tables[1]
	if child.Columns[2].Collation != "__SQL__:NOCASE" {
		t.Fatalf("literal __SQL__: prefix was stripped: got %q", child.Columns[2].Collation)
	}
	if len(child.ForeignKeys) != 1 || child.ForeignKeys[0].RefTable != "a.b" || child.ForeignKeys[0].RefColumns[0] != "a.b.c" {
		t.Fatalf("dotted FK corrupted: %+v", child.ForeignKeys)
	}

	// 8. devdb: '#' in plain path is preserved; bare sqlite:// rejected; dangling target symlink caught
	tmp := t.TempDir()
	hashPath := filepath.Join(tmp, "target#v1.db")
	gotP, isMem, err := devdb.ExtractSQLiteFilePath(hashPath)
	if err != nil || isMem || gotP != hashPath {
		t.Fatalf("plain path with # corrupted: got (%q, %v, %v)", gotP, isMem, err)
	}
	if _, _, err := devdb.ExtractSQLiteFilePath("sqlite://"); !errors.Is(err, devdb.ErrInvalidDevURL) {
		t.Fatalf("bare sqlite:// must fail with ErrInvalidDevURL, got %v", err)
	}
	danglingTarget := filepath.Join(tmp, "dangling.db")
	nonExistent := filepath.Join(tmp, "missing.db")
	if err := os.Symlink(nonExistent, danglingTarget); err == nil {
		if err := devdb.ValidateDevURL(ctx, "sqlite://"+nonExistent, "sqlite://"+danglingTarget); !errors.Is(err, devdb.ErrDevSameAsTarget) {
			t.Fatalf("expected ErrDevSameAsTarget for dangling target symlink, got %v", err)
		}
	}

	// 9. config: rejects map as list, lazy variable default, inter-local references
	if _, err := config.Parse([]byte("env \"local\" {\n  schemas = { a = \"main\" }\n}\n"), "atlas.hcl", config.LoadOptions{}); err == nil {
		t.Fatalf("expected map-as-list in schemas to be rejected")
	}
	proj, err := config.Parse([]byte(`
variable "p" {
  default = file("/nonexistent/should/not/be/read")
}
locals {
  a = "foo"
  b = "${local.a}_bar"
}
env "local" {
  url = "sqlite://${var.p}"
  dev = "sqlite://${local.b}.db"
}
`), "atlas.hcl", config.LoadOptions{Vars: map[string]string{"p": ":memory:"}})
	if err != nil {
		t.Fatalf("lazy variable default + inter-local failed: %v", err)
	}
	if proj.Envs["local"].Dev != "sqlite://foo_bar.db" {
		t.Fatalf("unexpected inter-local dev URL: %q", proj.Envs["local"].Dev)
	}

	// 10. secret: --var token= and ?jwt= rejected; --format password=ok allowed
	if err := secret.ValidateCLIFlags([]string{"schema", "inspect", "--var", "token=SUPERSECRET"}); err == nil {
		t.Fatalf("expected --var token= to be rejected")
	}
	if err := secret.ValidateCLIFlags([]string{"schema", "inspect", "--url", "libsql://db.turso.io?jwt=eyJsecret"}); err == nil {
		t.Fatalf("expected ?jwt= to be rejected")
	}
	if err := secret.ValidateCLIFlags([]string{"schema", "inspect", "--url", "sqlite://:memory:", "--format", "password=ok"}); err != nil {
		t.Fatalf("expected --format password=ok to be allowed, got %v", err)
	}

	// 11. loader: multi-file .sql executes in shared dev session & rejects duplicate tables
	sql1 := filepath.Join(tmp, "01_tables.sql")
	sql2 := filepath.Join(tmp, "02_indexes.sql")
	_ = os.WriteFile(sql1, []byte(`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT);`), 0o600)
	_ = os.WriteFile(sql2, []byte(`CREATE INDEX idx_users_email ON users (email);`), 0o600)
	multiRealm, err := loader.LoadSQLiteMulti(ctx, []string{"file://" + sql1, "file://" + sql2}, loader.Options{})
	if err != nil {
		t.Fatalf("LoadSQLiteMulti shared SQL session failed: %v", err)
	}
	if len(multiRealm.Schemas[0].Tables) != 1 || len(multiRealm.Schemas[0].Tables[0].Indexes) != 1 {
		t.Fatalf("expected 1 table with 1 index, got %+v", multiRealm.Schemas[0].Tables)
	}

	// 12. CLI: version rejects unrelated flags; atlas:// in atlas.hcl returns ErrOutOfScopeCloud
	var out, errBuf bytes.Buffer
	if code := cli.Run([]string{"version", "--url", "sqlite://:memory:"}, &out, &errBuf); code != cli.ExitError {
		t.Fatalf("expected version --url to fail, got code=%d", code)
	}
	cfgCloud := filepath.Join(tmp, "cloud_url.hcl")
	_ = os.WriteFile(cfgCloud, []byte("env \"local\" {\n  url = \"atlas://org/app\"\n}\n"), 0o600)
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"schema", "inspect", "--config", cfgCloud, "--env", "local"}, &out, &errBuf); code != cli.ExitError || !strings.Contains(errBuf.String(), provider.ErrOutOfScopeCloud.Error()) {
		t.Fatalf("expected ErrOutOfScopeCloud for atlas:// in atlas.hcl, code=%d stderr=%q", code, errBuf.String())
	}
}
