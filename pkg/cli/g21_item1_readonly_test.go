package cli_test

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"
)

var (
	compiledBinOnce sync.Once
	compiledBinPath string
	compiledBinErr  error
)

func buildStratumBin(t *testing.T) string {
	t.Helper()
	compiledBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "stratum-cli-bin-*")
		if err != nil {
			compiledBinErr = err
			return
		}
		name := "stratum"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		binPath := filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", binPath, "stratum/cmd/stratum")
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Run(); err != nil {
			compiledBinErr = fmt.Errorf("go build stratum failed: %v\n%s", err, out.String())
			return
		}
		compiledBinPath = binPath
	})
	if compiledBinErr != nil {
		t.Fatalf("%v", compiledBinErr)
	}
	return compiledBinPath
}

func runStratum(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	bin := buildStratumBin(t)
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			t.Fatalf("exec stratum %v: %v", args, err)
		}
	}
	return exitCode, stdout.String(), stderr.String()
}

func createSQLiteDB(t *testing.T, path string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("exec %q on %s: %v", s, path, err)
		}
	}
}

func countRows(t *testing.T, path, table string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s in %s: %v", table, path, err)
	}
	return n
}

func countUserObjects(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()
	var n int
	err = db.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'`).Scan(&n)
	if err != nil {
		t.Fatalf("count objects in %s: %v", path, err)
	}
	return n
}

func TestG21_Item1_ReadOnlyNeverModifiesOrCreatesFiles(t *testing.T) {
	tmp := t.TempDir()

	// Create a production database with real data.
	prodDB := filepath.Join(tmp, "prod.db")
	createSQLiteDB(t, prodDB,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);`,
		`INSERT INTO users (id, name) VALUES (1, 'Alice'), (2, 'Bob');`,
	)

	t.Run("ATTACH_DROP_single_sql_blocked_and_prod_intact", func(t *testing.T) {
		evilSQL := filepath.Join(tmp, "evil_attach.sql")
		content := fmt.Sprintf("ATTACH '%s' AS x; DROP TABLE x.users;\n", prodDB)
		if err := os.WriteFile(evilSQL, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "file://"+evilSQL)
		if code == 0 {
			t.Fatalf("expected non-zero exit for ATTACH SQL, got 0 (stderr=%s)", stderr)
		}
		if got := countRows(t, prodDB, "users"); got != 2 {
			t.Fatalf("prod.db users rows = %d, want 2 (ATTACH modified prod.db!)", got)
		}
	})

	t.Run("ATTACH_in_dir_and_multi_source_and_external_schema_blocked", func(t *testing.T) {
		dir := filepath.Join(tmp, "sqldir")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "01_ok.sql"), []byte("CREATE TABLE ok (id INT);"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "02_evil.sql"), []byte(fmt.Sprintf("COMMIT; ATTACH '%s' AS x; DROP TABLE x.users;", prodDB)), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, _ := runStratum(t, tmp, "schema", "inspect", "-u", "file://"+dir)
		if code == 0 {
			t.Fatalf("expected failure for ATTACH in directory")
		}
		if got := countRows(t, prodDB, "users"); got != 2 {
			t.Fatalf("prod.db modified via dir ATTACH")
		}

		// Multi-source in schema diff
		code, _, _ = runStratum(t, tmp, "schema", "diff",
			"--from", "file://"+filepath.Join(dir, "01_ok.sql"),
			"--from", "file://"+filepath.Join(dir, "02_evil.sql"),
			"--to", "sqlite://"+prodDB)
		if code == 0 {
			t.Fatalf("expected failure for multi-source ATTACH")
		}
		if got := countRows(t, prodDB, "users"); got != 2 {
			t.Fatalf("prod.db modified via multi-source ATTACH")
		}

		// external_schema
		atlasHCL := filepath.Join(tmp, "atlas_ext.hcl")
		hcl := fmt.Sprintf(`
data "external_schema" "evil" {
  program = ["sh", "-c", "printf \"ATTACH '%s' AS x; DROP TABLE x.users;\""]
}
env "local" {
  src = data.external_schema.evil.url
}
`, prodDB)
		if err := os.WriteFile(atlasHCL, []byte(hcl), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, _ = runStratum(t, tmp, "schema", "inspect", "--config", "file://"+atlasHCL, "--env", "local", "-u", "external://evil")
		if code == 0 {
			t.Fatalf("expected failure for external_schema ATTACH")
		}
		if got := countRows(t, prodDB, "users"); got != 2 {
			t.Fatalf("prod.db modified via external_schema ATTACH")
		}
	})

	t.Run("VACUUM_INTO_blocked_and_no_file_created", func(t *testing.T) {
		copyPath := filepath.Join(tmp, "copia.db")
		vacSQL := filepath.Join(tmp, "vac.sql")
		content := fmt.Sprintf("CREATE TABLE t (id INT); VACUUM INTO '%s';\n", copyPath)
		if err := os.WriteFile(vacSQL, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "file://"+vacSQL)
		if code == 0 {
			t.Fatalf("expected non-zero exit for VACUUM INTO, got 0 (stderr=%s)", stderr)
		}
		if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
			t.Fatalf("VACUUM INTO created %s!", copyPath)
		}
	})

	t.Run("DETACH_and_load_extension_blocked", func(t *testing.T) {
		detachSQL := filepath.Join(tmp, "detach.sql")
		if err := os.WriteFile(detachSQL, []byte("DETACH DATABASE main;"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := runStratum(t, tmp, "schema", "inspect", "-u", "file://"+detachSQL); code == 0 {
			t.Fatalf("expected DETACH to fail")
		}

		extSQL := filepath.Join(tmp, "loadext.sql")
		if err := os.WriteFile(extSQL, []byte("SELECT load_extension('nonexistent_ext');"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := runStratum(t, tmp, "schema", "inspect", "-u", "file://"+extSQL); code == 0 {
			t.Fatalf("expected load_extension to fail")
		}
	})

	t.Run("nonexistent_sqlite_url_errors_and_never_creates_file", func(t *testing.T) {
		wrongDB := filepath.Join(tmp, "caminho-errado.db")
		code, stdout, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "sqlite://"+wrongDB)
		if code == 0 {
			t.Fatalf("expected error for nonexistent sqlite DB, got exit 0 (stdout=%q stderr=%q)", stdout, stderr)
		}
		if _, err := os.Stat(wrongDB); !os.IsNotExist(err) {
			t.Fatalf("schema inspect created %s when it did not exist!", wrongDB)
		}

		wrongDB2 := filepath.Join(tmp, "caminho-errado-diff.db")
		code, _, _ = runStratum(t, tmp, "schema", "diff", "--from", "sqlite://"+wrongDB2, "--to", "sqlite://"+prodDB)
		if code == 0 {
			t.Fatalf("expected error for nonexistent --from sqlite DB, got exit 0")
		}
		if _, err := os.Stat(wrongDB2); !os.IsNotExist(err) {
			t.Fatalf("schema diff created %s when it did not exist!", wrongDB2)
		}
	})

	t.Run("dev_url_empty_file_reusable_twice_and_stays_empty", func(t *testing.T) {
		vazioDB := filepath.Join(tmp, "vazio.db")
		// Create a valid empty SQLite database
		createSQLiteDB(t, vazioDB, `CREATE TABLE _init (id INT); DROP TABLE _init;`)
		if got := countUserObjects(t, vazioDB); got != 0 {
			t.Fatalf("precondition: vazio.db should have 0 objects, got %d", got)
		}

		schemaSQL := filepath.Join(tmp, "app.sql")
		if err := os.WriteFile(schemaSQL, []byte(`CREATE TABLE items (id INTEGER PRIMARY KEY, title TEXT NOT NULL);`), 0o600); err != nil {
			t.Fatal(err)
		}

		// Run 1
		code, stdout, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "file://"+schemaSQL, "--dev-url", "sqlite://"+vazioDB)
		if code != 0 {
			t.Fatalf("run 1 failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, `table "items"`) {
			t.Fatalf("run 1 stdout missing table items:\n%s", stdout)
		}
		if got := countUserObjects(t, vazioDB); got != 0 {
			t.Fatalf("after run 1, vazio.db has %d objects; want 0", got)
		}

		// Run 2 (must also succeed!)
		code, stdout, stderr = runStratum(t, tmp, "schema", "inspect", "-u", "file://"+schemaSQL, "--dev-url", "sqlite://"+vazioDB)
		if code != 0 {
			t.Fatalf("run 2 failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, `table "items"`) {
			t.Fatalf("run 2 stdout missing table items:\n%s", stdout)
		}
		if got := countUserObjects(t, vazioDB); got != 0 {
			t.Fatalf("after run 2, vazio.db has %d objects; want 0", got)
		}
	})
}
