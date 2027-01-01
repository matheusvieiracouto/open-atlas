package loader

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"stratum/pkg/config"
	"stratum/pkg/diff"
	"stratum/pkg/hclschema"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

func TestB3_Loader_SQLite_HCL_SQL_Dir_External(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := sqlite.New()
	eng := diff.NewEngine()

	ddl := `CREATE TABLE "users" ("id" INTEGER PRIMARY KEY AUTOINCREMENT, "email" TEXT NOT NULL UNIQUE);
CREATE INDEX "idx_users_email" ON "users" ("email");`

	// 1. Live sqlite:// DB
	dbPath := filepath.Join(dir, "live.db")
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close(ctx)

	rLive, err := LoadSQLite(ctx, "sqlite://"+dbPath, Options{})
	if err != nil {
		t.Fatalf("LoadSQLite(sqlite://): %v", err)
	}

	// 2. file://*.sql
	sqlPath := filepath.Join(dir, "schema.sql")
	if err := os.WriteFile(sqlPath, []byte(ddl), 0o644); err != nil {
		t.Fatal(err)
	}
	rSQL, err := LoadSQLite(ctx, "file://"+sqlPath, Options{DevURL: "sqlite://file?mode=memory"})
	if err != nil {
		t.Fatalf("LoadSQLite(file://*.sql): %v", err)
	}

	// 3. file://*.hcl
	hclStr, err := hclschema.MarshalSQLite(rLive)
	if err != nil {
		t.Fatal(err)
	}
	hclPath := filepath.Join(dir, "schema.hcl")
	if err := os.WriteFile(hclPath, []byte(hclStr), 0o644); err != nil {
		t.Fatal(err)
	}
	rHCL, err := LoadSQLite(ctx, "file://"+hclPath, Options{})
	if err != nil {
		t.Fatalf("LoadSQLite(file://*.hcl): %v", err)
	}

	// 4. file://<dir> with multiple .sql files
	sqlDir := filepath.Join(dir, "sqldir")
	if err := os.MkdirAll(sqlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sqlDir, "01_table.sql"), []byte(`CREATE TABLE "users" ("id" INTEGER PRIMARY KEY AUTOINCREMENT, "email" TEXT NOT NULL UNIQUE);`), 0o644)
	_ = os.WriteFile(filepath.Join(sqlDir, "02_index.sql"), []byte(`CREATE INDEX "idx_users_email" ON "users" ("email");`), 0o644)
	rDir, err := LoadSQLite(ctx, "file://"+sqlDir, Options{})
	if err != nil {
		t.Fatalf("LoadSQLite(dir): %v", err)
	}

	// 5. external:// via atlas.hcl
	proj, err := config.Parse([]byte(`
data "external_schema" "gen" {
  program = ["sh", "-c", "cat `+sqlPath+`"]
}
`), filepath.Join(dir, "atlas.hcl"), config.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rExt, err := LoadSQLite(ctx, "external://gen", Options{Project: proj})
	if err != nil {
		t.Fatalf("LoadSQLite(external://): %v", err)
	}

	// All 5 sources must produce 0 diff against rLive!
	for name, other := range map[string]*schema.Realm{"sql": rSQL, "hcl": rHCL, "dir": rDir, "external": rExt} {
		chgs, err := eng.Compare(ctx, rLive, other, p.DiffHooks(), plan.Capabilities{})
		if err != nil {
			t.Fatalf("Compare(live, %s): %v", name, err)
		}
		if len(chgs) != 0 {
			t.Fatalf("source %s diverged from live SQLite: %+v", name, chgs)
		}
	}
}
