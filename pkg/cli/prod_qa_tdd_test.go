package cli

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"stratum/pkg/schema"

	_ "modernc.org/sqlite"
)

func TestSchemaFmt_CheckFalseFormatsInPlace(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "schema.hcl")
	unformatted := "table \"t\" {\ncolumns = [column.a,  column.b]\n}\n"
	if err := os.WriteFile(f, []byte(unformatted), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Run([]string{"schema", "fmt", "--check=false", f}, &out, &errOut); code != 0 {
		t.Fatalf("schema fmt --check=false should format in place, got code=%d stderr=%s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"schema", "fmt", "--check", f}, &out, &errOut); code != 0 {
		t.Fatalf("schema fmt --check after formatting failed: code=%d stderr=%s", code, errOut.String())
	}
}

func TestSchemaInspect_PassesSchemaFmtCheck(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, org_id INTEGER NOT NULL, email TEXT NOT NULL);
		CREATE INDEX idx_users_org_email ON users (org_id, email);
	`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Run([]string{"schema", "inspect", "--url", "sqlite://" + dbPath}, &out, &errOut); code != 0 {
		t.Fatalf("schema inspect: code=%d stderr=%s", code, errOut.String())
	}
	hclFile := filepath.Join(dir, "inspected.hcl")
	if err := os.WriteFile(hclFile, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"schema", "fmt", "--check", hclFile}, &out, &errOut); code != 0 {
		t.Fatalf("schema inspect output failed schema fmt --check: code=%d stderr=%s", code, errOut.String())
	}
}

func TestMigrateDiffApply_PreservesSQLiteSequenceOnRebuild(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "prod.db")
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}

	v1 := filepath.Join(dir, "v1.sql")
	v2 := filepath.Join(dir, "v2.sql")
	if err := os.WriteFile(v1, []byte(`CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL);`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v2, []byte(`CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name VARCHAR(100) NOT NULL, code TEXT NOT NULL DEFAULT 'x');`), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Run([]string{"migrate", "diff", "init", "--dir", "file://" + migDir, "--to", "file://" + v1, "--dev-url", "sqlite://:memory:"}, &out, &errOut); code != 0 {
		t.Fatalf("migrate diff init: code=%d stderr=%s", code, errOut.String())
	}
	if code := Run([]string{"migrate", "apply", "--url", "sqlite://" + dbPath, "--dir", "file://" + migDir}, &out, &errOut); code != 0 {
		t.Fatalf("migrate apply init: code=%d stderr=%s", code, errOut.String())
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO items (name) VALUES ('a'), ('b'), ('c'); DELETE FROM items WHERE id = 3;`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	if code := Run([]string{"migrate", "diff", "rebuild", "--dir", "file://" + migDir, "--to", "file://" + v2, "--dev-url", "sqlite://:memory:"}, &out, &errOut); code != 0 {
		t.Fatalf("migrate diff rebuild: code=%d stderr=%s", code, errOut.String())
	}
	if code := Run([]string{"migrate", "apply", "--url", "sqlite://" + dbPath, "--dir", "file://" + migDir}, &out, &errOut); code != 0 {
		t.Fatalf("migrate apply rebuild: code=%d stderr=%s", code, errOut.String())
	}

	db, err = sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var seq int64
	if err := db.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'items'`).Scan(&seq); err != nil {
		t.Fatalf("read sqlite_sequence: %v", err)
	}
	if seq != 3 {
		t.Fatalf("expected sqlite_sequence=3 preserved after migrate apply rebuild, got %d", seq)
	}
}

func TestFilterRealmStrict_PreservesAdvancedPGObjects(t *testing.T) {
	in := &schema.Realm{
		Roles: []*schema.Role{{Name: "app_reader"}},
		Schemas: []*schema.Schema{{
			Name:              "public",
			Enums:             []*schema.EnumType{{Name: "order_status", Values: []string{"pending", "paid"}}},
			MaterializedViews: []*schema.MaterializedView{{Name: "mv_sales"}},
			Functions:         []*schema.Function{{Name: "f_add"}},
			Procedures:        []*schema.Procedure{{Name: "p_noop"}},
			Sequences:         []*schema.Sequence{{Name: "seq_inv"}},
			DBExtensions:      []*schema.DBExtension{{Name: "pg_trgm"}},
		}},
	}
	out, err := filterRealmStrict(in, nil, nil, nil)
	if err != nil {
		t.Fatalf("filterRealmStrict: %v", err)
	}
	if len(out.Roles) != 1 || len(out.Schemas) != 1 {
		t.Fatalf("expected Roles and Schemas preserved, got %+v", out)
	}
	sc := out.Schemas[0]
	if len(sc.Enums) != 1 || len(sc.MaterializedViews) != 1 || len(sc.Functions) != 1 ||
		len(sc.Procedures) != 1 || len(sc.Sequences) != 1 || len(sc.DBExtensions) != 1 {
		t.Fatalf("filterRealmStrict dropped advanced PG objects: %+v", sc)
	}
}

func TestMigrateDiffApply_EmptyAutoIncrementTableRebuild(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "empty_prod.db")
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	v1 := filepath.Join(dir, "v1.sql")
	v2 := filepath.Join(dir, "v2.sql")
	if err := os.WriteFile(v1, []byte(`CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL);`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v2, []byte(`CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name VARCHAR(100) NOT NULL, code TEXT NOT NULL DEFAULT 'x');`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Run([]string{"migrate", "diff", "init", "--dir", "file://" + migDir, "--to", "file://" + v1, "--dev-url", "sqlite://:memory:"}, &out, &errOut); code != 0 {
		t.Fatalf("migrate diff init: code=%d stderr=%s", code, errOut.String())
	}
	if code := Run([]string{"migrate", "apply", "--url", "sqlite://" + dbPath, "--dir", "file://" + migDir}, &out, &errOut); code != 0 {
		t.Fatalf("migrate apply init: code=%d stderr=%s", code, errOut.String())
	}
	// Notice: 0 rows ever inserted into items!
	if code := Run([]string{"migrate", "diff", "rebuild", "--dir", "file://" + migDir, "--to", "file://" + v2, "--dev-url", "sqlite://:memory:"}, &out, &errOut); code != 0 {
		t.Fatalf("migrate diff rebuild: code=%d stderr=%s", code, errOut.String())
	}
	if code := Run([]string{"migrate", "apply", "--url", "sqlite://" + dbPath, "--dir", "file://" + migDir}, &out, &errOut); code != 0 {
		t.Fatalf("migrate apply rebuild on empty AUTOINCREMENT table failed: code=%d stderr=%s", code, errOut.String())
	}
}
