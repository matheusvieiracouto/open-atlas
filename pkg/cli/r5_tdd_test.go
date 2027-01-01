package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/migdir"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

func TestR5_MigrateSet_ConfigRelativeDirAndAtlasReject(t *testing.T) {
	projDir := t.TempDir()
	migPath := filepath.Join(projDir, "migs")
	d, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.WriteMigrationAndSum("202601010001_init.sql", []byte("CREATE TABLE t1 (id INTEGER PRIMARY KEY);\n")); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(projDir, "app.db")
	hcl := `env "local" {
  url = "sqlite://` + filepath.ToSlash(dbPath) + `"
  migration {
    dir = "file://migs"
  }
}
env "cloud" {
  url = "sqlite://` + filepath.ToSlash(dbPath) + `"
  migration {
    dir = "atlas://team/migrations"
  }
}
`
	cfgPath := filepath.Join(projDir, "atlas.hcl")
	if err := os.WriteFile(cfgPath, []byte(hcl), 0o644); err != nil {
		t.Fatal(err)
	}

	// Run from a different working directory so relative "file://migs" MUST resolve via proj.BaseDir.
	otherDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(otherDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	var out, errBuf bytes.Buffer
	code := Run([]string{"migrate", "set", "202601010001", "-c", cfgPath, "--env", "local", "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("BUG-CORE-03: migrate set with relative config dir failed (code=%d): stderr=%s stdout=%s", code, errBuf.String(), out.String())
	}

	// atlas:// in migration.dir must fail with out-of-scope cloud error (exit code 3).
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "set", "202601010001", "-c", cfgPath, "--env", "cloud"}, &out, &errBuf)
	if code == 0 || !strings.Contains(errBuf.String(), provider.ErrOutOfScopeCloud.Error()) {
		t.Fatalf("BUG-CORE-03: expected ErrOutOfScopeCloud for atlas:// in migrate set, got code=%d stderr=%s", code, errBuf.String())
	}
}

func TestR5_MigrateImport_ConfigRelativeDirAndAtlasReject(t *testing.T) {
	projDir := t.TempDir()
	srcDir := filepath.Join(projDir, "flyway_src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "V1__init.sql"), []byte("CREATE TABLE t1 (id INTEGER PRIMARY KEY);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hcl := `env "local" {
  migration {
    dir = "file://imported_migs"
  }
}
env "cloud" {
  migration {
    dir = "atlas://team/migrations"
  }
}
`
	cfgPath := filepath.Join(projDir, "atlas.hcl")
	if err := os.WriteFile(cfgPath, []byte(hcl), 0o644); err != nil {
		t.Fatal(err)
	}

	otherDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(otherDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	var out, errBuf bytes.Buffer
	code := Run([]string{"migrate", "import", "--from", "file://" + srcDir, "--dir-format", "flyway", "-c", cfgPath, "--env", "local"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("BUG-CORE-03: migrate import with relative config dir failed (code=%d): stderr=%s", code, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(projDir, "imported_migs", "atlas.sum")); err != nil {
		t.Fatalf("BUG-CORE-03: expected atlas.sum inside projDir/imported_migs, got err=%v", err)
	}

	out.Reset()
	errBuf.Reset()
	code = Run([]string{"migrate", "import", "--from", "file://" + srcDir, "--dir-format", "flyway", "-c", cfgPath, "--env", "cloud"}, &out, &errBuf)
	if code == 0 || !strings.Contains(errBuf.String(), provider.ErrOutOfScopeCloud.Error()) {
		t.Fatalf("BUG-CORE-03: expected ErrOutOfScopeCloud for atlas:// in migrate import, got code=%d stderr=%s", code, errBuf.String())
	}
}

func TestR5_AtlasCloudRejectInDownCheckpointAndSchemaPlan(t *testing.T) {
	projDir := t.TempDir()
	dbPath := filepath.Join(projDir, "app.db")
	migPath := filepath.Join(projDir, "migs")
	d, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.WriteMigrationAndSum("202601010001_init.sql", []byte("CREATE TABLE t1 (id INTEGER PRIMARY KEY);\n")); err != nil {
		t.Fatal(err)
	}
	hcl := `env "cloud_dev" {
  url = "sqlite://` + filepath.ToSlash(dbPath) + `"
  dev = "atlas://team/dev"
  src = "file://schema.sql"
  migration {
    dir = "file://migs"
  }
}
env "cloud_src" {
  url = "sqlite://` + filepath.ToSlash(dbPath) + `"
  src = "atlas://team/schema"
}
`
	cfgPath := filepath.Join(projDir, "atlas.hcl")
	if err := os.WriteFile(cfgPath, []byte(hcl), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args []string
	}{
		{"migrate down cloud dev", []string{"migrate", "down", "-c", cfgPath, "--env", "cloud_dev"}},
		{"migrate checkpoint cloud dev", []string{"migrate", "checkpoint", "-c", cfgPath, "--env", "cloud_dev"}},
		{"schema plan cloud dev", []string{"schema", "plan", "-c", cfgPath, "--env", "cloud_dev"}},
		{"schema plan cloud src", []string{"schema", "plan", "-c", cfgPath, "--env", "cloud_src"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := Run(tc.args, &out, &errBuf)
			if code == 0 || !strings.Contains(errBuf.String(), provider.ErrOutOfScopeCloud.Error()) {
				t.Fatalf("BUG-CORE-04: expected ErrOutOfScopeCloud for %s, got code=%d stderr=%s", tc.name, code, errBuf.String())
			}
		})
	}
}

func TestR5_FilterRealmStrict_PostgresCaseSensitiveFKCascade(t *testing.T) {
	mkRealm := func() *schema.Realm {
		return &schema.Realm{
			Schemas: []*schema.Schema{{
				Name: "public",
				Tables: []*schema.Table{
					{
						Name:    "Users",
						Columns: []*schema.Column{{Name: "id", Type: "integer"}},
					},
					{
						Name:    "users",
						Columns: []*schema.Column{{Name: "id", Type: "integer"}, {Name: "Status", Type: "text"}, {Name: "status", Type: "text"}},
					},
					{
						Name:    "orders",
						Columns: []*schema.Column{{Name: "id", Type: "integer"}, {Name: "user_id", Type: "integer"}, {Name: "status_ref", Type: "text"}},
						ForeignKeys: []*schema.ForeignKey{
							{Name: "fk_orders_lower_users", Columns: []string{"user_id"}, RefSchema: "public", RefTable: "users", RefColumns: []string{"id"}},
							{Name: "fk_orders_status", Columns: []string{"status_ref"}, RefSchema: "public", RefTable: "users", RefColumns: []string{"status"}},
						},
					},
				},
			}},
		}
	}

	// Postgres: excluding "Users" (capital U) must NOT drop FK referencing "users" (lowercase u).
	pgOut, err := filterRealmStrictForDialect(mkRealm(), "postgres", nil, []string{"public.Users", "public.users.Status[type=column]"}, nil)
	if err != nil {
		t.Fatalf("filterRealmStrictForDialect: %v", err)
	}
	var orders *schema.Table
	for _, tbl := range pgOut.Schemas[0].Tables {
		if tbl.Name == "orders" {
			orders = tbl
		}
	}
	if orders == nil {
		t.Fatalf("expected orders table")
	}
	if len(orders.ForeignKeys) != 2 {
		t.Fatalf("BUG-CORE-05: Postgres case-sensitive FK cascade wrongly dropped FKs: got %d (%+v), want 2", len(orders.ForeignKeys), orders.ForeignKeys)
	}

	// SQLite (case-insensitive): excluding "Users" SHOULD drop FK referencing "users".
	sqOut, err := filterRealmStrictForDialect(mkRealm(), "sqlite", nil, []string{"public.Users"}, nil)
	if err != nil {
		t.Fatalf("filterRealmStrictForDialect sqlite: %v", err)
	}
	for _, tbl := range sqOut.Schemas[0].Tables {
		if tbl.Name == "orders" && len(tbl.ForeignKeys) != 0 {
			t.Fatalf("expected SQLite case-insensitive FK cascade to drop FKs, got %d", len(tbl.ForeignKeys))
		}
	}
}

func TestR5_BuildCatalogProver_BacktickEscapedIdent(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "bt.db")
	p := sqlite.New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	stmt := "CREATE TABLE `a``b` (id INTEGER PRIMARY KEY)"
	if err := sess.Executor().ExecNonTx(ctx, stmt); err != nil {
		t.Fatalf("create table with backtick: %v", err)
	}

	prover := buildCatalogProver("sqlite", sess)
	ok, err := prover(ctx, stmt)
	if err != nil {
		t.Fatalf("prover err: %v", err)
	}
	if !ok {
		t.Fatalf("BUG-CORE-06: buildCatalogProver failed to match backtick-escaped table `a``b`")
	}

	// Sanity: non-existent table still returns false.
	ok2, err := prover(ctx, "CREATE TABLE `missing``tbl` (id INTEGER)")
	if err != nil {
		t.Fatalf("prover err2: %v", err)
	}
	if ok2 {
		t.Fatalf("expected false for missing table")
	}
}
