package cli_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"stratum/pkg/cli"
	"stratum/pkg/migdir"
)

func createSQLiteDBFile(t *testing.T, path string, initSQL string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	if strings.TrimSpace(initSQL) != "" {
		if _, err := db.Exec(initSQL); err != nil {
			t.Fatalf("exec init sql: %v", err)
		}
	} else {
		// Force file creation with a minimal pragma/noop transaction.
		if _, err := db.Exec("PRAGMA user_version = 0;"); err != nil {
			t.Fatalf("init sqlite file: %v", err)
		}
	}
}

func tableExistsSQLite(t *testing.T, dbPath, table string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	var name string
	err = db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name)
	return err == nil && name == table
}

func writeTestMigDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "migrations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ld, err := migdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := ld.Files()
	if err != nil {
		t.Fatal(err)
	}
	hf, err := migdir.NewHashFile(fs)
	if err != nil {
		t.Fatal(err)
	}
	if err := ld.WriteSumFile(hf); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestMigrateStatusAndApply_SQLite_EndToEnd(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "app.db")
	createSQLiteDBFile(t, dbPath, "")

	migPath := writeTestMigDir(t, map[string]string{
		"20260101000001_init.sql": "CREATE TABLE \"users\" (\"id\" INTEGER PRIMARY KEY, \"email\" TEXT NOT NULL);\n",
		"20260101000002_rebuild_bio.sql": "-- atlas:txmode none\n" +
			"PRAGMA foreign_keys = off;\n" +
			"CREATE TABLE \"new_users\" (\"id\" INTEGER PRIMARY KEY, \"email\" TEXT NOT NULL, \"bio\" TEXT);\n" +
			"INSERT INTO \"new_users\" (\"id\", \"email\") SELECT \"id\", \"email\" FROM \"users\";\n" +
			"DROP TABLE \"users\";\n" +
			"ALTER TABLE \"new_users\" RENAME TO \"users\";\n" +
			"PRAGMA foreign_keys = on;\n",
	})

	dbURL := "sqlite://" + dbPath
	dirURL := "file://" + migPath

	// 1. migrate status on fresh DB must be read-only (must NOT create atlas_schema_revisions).
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "status", "--url", dbURL, "--dir", dirURL, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate status fresh failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if tableExistsSQLite(t, dbPath, "atlas_schema_revisions") {
		t.Fatal("migrate status MUST NOT create atlas_schema_revisions table (must be strictly read-only)")
	}
	var st struct {
		Status  string   `json:"status"`
		Current string   `json:"current"`
		Next    string   `json:"next"`
		Applied []string `json:"applied"`
		Pending []string `json:"pending"`
	}
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("decode status json: %v\nraw=%s", err, out.String())
	}
	if st.Status != "PENDING" || len(st.Applied) != 0 || len(st.Pending) != 2 || st.Next != "20260101000001" {
		t.Fatalf("unexpected fresh status: %+v", st)
	}

	// 2. migrate apply --dry-run must NOT mutate DB or create atlas_schema_revisions.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL, "--dry-run"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate apply --dry-run failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if tableExistsSQLite(t, dbPath, "users") || tableExistsSQLite(t, dbPath, "atlas_schema_revisions") {
		t.Fatal("migrate apply --dry-run mutated the database")
	}
	if !strings.Contains(out.String(), "20260101000001") || !strings.Contains(out.String(), "20260101000002") {
		t.Fatalf("expected dry-run output to list pending versions, got:\n%s", out.String())
	}

	// 3. migrate apply 1 applies only the first migration.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "apply", "1", "--url", dbURL, "--dir", dirURL}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate apply 1 failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if !tableExistsSQLite(t, dbPath, "users") || !tableExistsSQLite(t, dbPath, "atlas_schema_revisions") {
		t.Fatal("expected users and atlas_schema_revisions after migrate apply 1")
	}

	// 4. migrate status shows 1 applied, 1 pending.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "status", "--url", dbURL, "--dir", dirURL, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate status after 1 failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("decode status json: %v", err)
	}
	if st.Status != "PENDING" || len(st.Applied) != 1 || len(st.Pending) != 1 || st.Current != "20260101000001" || st.Next != "20260101000002" {
		t.Fatalf("unexpected mid status: %+v", st)
	}

	// 5. migrate apply applies the remaining non-tx rebuild migration.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate apply remaining failed: exit=%d stderr=%s", code, errBuf.String())
	}

	// 6. migrate status now reports OK with 0 pending.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "status", "--url", dbURL, "--dir", dirURL, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate status final failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("decode final status json: %v", err)
	}
	if st.Status != "OK" || len(st.Applied) != 2 || len(st.Pending) != 0 || st.Current != "20260101000002" {
		t.Fatalf("unexpected final status: %+v", st)
	}

	// 7. Re-running migrate apply is an idempotent no-op.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate apply idempotent failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(strings.ToLower(out.String()), "no migration") {
		t.Fatalf("expected no-op message, got: %s", out.String())
	}
}

func TestMigrateApply_SQLite_DirtyDBAndBaseline(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "dirty.db")
	createSQLiteDBFile(t, dbPath, `CREATE TABLE "legacy" ("id" INTEGER PRIMARY KEY);`)

	migPath := writeTestMigDir(t, map[string]string{
		"20260101000001_legacy.sql": `CREATE TABLE "legacy" ("id" INTEGER PRIMARY KEY);` + "\n",
		"20260101000002_posts.sql":  `CREATE TABLE "posts" ("id" INTEGER PRIMARY KEY, "title" TEXT);` + "\n",
	})
	dbURL := "sqlite://" + dbPath
	dirURL := "file://" + migPath

	// Without --allow-dirty or --baseline, apply must fail on non-empty DB.
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL}, &out, &errBuf)
	if code == 0 {
		t.Fatal("expected migrate apply to fail on dirty DB without --allow-dirty or --baseline")
	}
	if !strings.Contains(strings.ToLower(errBuf.String()), "not clean") && !strings.Contains(strings.ToLower(errBuf.String()), "dirty") {
		t.Fatalf("expected dirty DB error, got: %s", errBuf.String())
	}

	// With --baseline 20260101000001, it records baseline and applies only 20260101000002.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL, "--baseline", "20260101000001"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate apply --baseline failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if !tableExistsSQLite(t, dbPath, "posts") {
		t.Fatal("expected posts table to be created after baseline apply")
	}

	// Status should now be OK with 0 pending.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "status", "--url", dbURL, "--dir", dirURL, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate status after baseline failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"status": "OK"`) {
		t.Fatalf("expected status OK after baseline, got: %s", out.String())
	}

	// Also verify --allow-dirty works on a dirty DB when migration creates a new table.
	dbPath2 := filepath.Join(t.TempDir(), "dirty2.db")
	createSQLiteDBFile(t, dbPath2, `CREATE TABLE "existing" ("id" INTEGER PRIMARY KEY);`)
	migPath2 := writeTestMigDir(t, map[string]string{
		"20260101000001_extra.sql": `CREATE TABLE "extra" ("id" INTEGER PRIMARY KEY);` + "\n",
	})
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "apply", "--url", "sqlite://" + dbPath2, "--dir", "file://" + migPath2, "--allow-dirty"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate apply --allow-dirty failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if !tableExistsSQLite(t, dbPath2, "extra") {
		t.Fatal("expected extra table after --allow-dirty")
	}
}

func TestMigrateApply_SQLite_ExecOrder(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "order.db")
	createSQLiteDBFile(t, dbPath, "")

	migPath := writeTestMigDir(t, map[string]string{
		"20260101000001_a.sql": `CREATE TABLE "a" ("id" INTEGER PRIMARY KEY);` + "\n",
		"20260101000003_c.sql": `CREATE TABLE "c" ("id" INTEGER PRIMARY KEY);` + "\n",
	})
	dbURL := "sqlite://" + dbPath
	dirURL := "file://" + migPath

	var out, errBuf bytes.Buffer
	if code := cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL}, &out, &errBuf); code != 0 {
		t.Fatalf("initial apply failed: %s", errBuf.String())
	}

	// Insert out-of-order migration 20260101000002_b.sql and re-hash atlas.sum.
	if err := os.WriteFile(filepath.Join(migPath, "20260101000002_b.sql"), []byte(`CREATE TABLE "b" ("id" INTEGER PRIMARY KEY);`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "hash", "--dir", dirURL}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate hash failed: %s", errBuf.String())
	}

	// Default (--exec-order linear) must reject out-of-order migration.
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL}, &out, &errBuf); code == 0 {
		t.Fatal("expected --exec-order linear to reject out-of-order migration 20260101000002")
	}

	// --exec-order linear-skip succeeds without applying 20260101000002.
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL, "--exec-order", "linear-skip"}, &out, &errBuf); code != 0 {
		t.Fatalf("expected linear-skip to succeed, stderr=%s", errBuf.String())
	}
	if tableExistsSQLite(t, dbPath, "b") {
		t.Fatal("linear-skip must NOT apply out-of-order migration b")
	}

	// --exec-order non-linear applies 20260101000002.
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL, "--exec-order", "non-linear"}, &out, &errBuf); code != 0 {
		t.Fatalf("expected non-linear to apply b, stderr=%s", errBuf.String())
	}
	if !tableExistsSQLite(t, dbPath, "b") {
		t.Fatal("expected table b to exist after --exec-order non-linear")
	}
}

func TestMigrateApply_ValidationErrors(t *testing.T) {
	migPath := writeTestMigDir(t, map[string]string{
		"20260101000001_a.sql": `CREATE TABLE "a" ("id" INTEGER PRIMARY KEY);` + "\n",
	})
	dbPath := filepath.Join(t.TempDir(), "val.db")
	createSQLiteDBFile(t, dbPath, "")

	cases := []struct {
		name string
		args []string
	}{
		{"missing_url_status", []string{"migrate", "status", "--dir", "file://" + migPath}},
		{"missing_url_apply", []string{"migrate", "apply", "--dir", "file://" + migPath}},
		{"invalid_count_zero", []string{"migrate", "apply", "0", "--url", "sqlite://" + dbPath, "--dir", "file://" + migPath}},
		{"invalid_count_alpha", []string{"migrate", "apply", "abc", "--url", "sqlite://" + dbPath, "--dir", "file://" + migPath}},
		{"invalid_tx_mode", []string{"migrate", "apply", "--url", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--tx-mode", "bogus"}},
		{"invalid_exec_order", []string{"migrate", "apply", "--url", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--exec-order", "random"}},
		{"invalid_lock_timeout", []string{"migrate", "apply", "--url", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--lock-timeout", "-5s"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			if code := cli.Run(tc.args, &out, &errBuf); code == 0 {
				t.Fatalf("expected non-zero exit for %s", tc.name)
			}
		})
	}
}

func TestMigrateStatusAndApply_Postgres_Live(t *testing.T) {
	adminDSN := strings.TrimSpace(os.Getenv("STRATUM_TEST_PG_URL"))
	if adminDSN == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: STRATUM_TEST_PG_URL not set")
	}
	dbURL := createTempPGDB(t, adminDSN, "stratum_migapply")

	migPath := writeTestMigDir(t, map[string]string{
		"20260101000001_users.sql": `CREATE TABLE "public"."users" ("id" bigint PRIMARY KEY, "email" text NOT NULL);` + "\n",
		"20260101000002_idx.sql": "-- atlas:txmode none\n" +
			`CREATE UNIQUE INDEX CONCURRENTLY "idx_users_email" ON "public"."users" ("email");` + "\n",
	})
	dirURL := "file://" + migPath

	// 1. status on clean PG DB (read-only) -> PENDING, 2 pending.
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "status", "--url", dbURL, "--dir", dirURL, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("pg migrate status fresh failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"status": "PENDING"`) || !strings.Contains(out.String(), `"20260101000001"`) {
		t.Fatalf("unexpected pg fresh status: %s", out.String())
	}

	// 2. apply all (atomic + CONCURRENTLY non-tx with PG-06 validation).
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL, "--lock-timeout", "5s"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("pg migrate apply failed: exit=%d stderr=%s", code, errBuf.String())
	}

	// 3. status now reports OK.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "status", "--url", dbURL, "--dir", dirURL, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("pg migrate status final failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"status": "OK"`) {
		t.Fatalf("expected pg status OK, got: %s", out.String())
	}

	// 4. Verify live schema via schema inspect on PG DB.
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"schema", "inspect", "--url", dbURL}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("pg schema inspect failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `table "users"`) || !strings.Contains(out.String(), `idx_users_email`) {
		t.Fatalf("expected users table and idx_users_email in inspect output, got:\n%s", out.String())
	}
}

func TestMigrateApply_ReviewFixes_TDD(t *testing.T) {
	// 1. Non-existent SQLite DB file in migrate status and migrate apply --dry-run
	// must NOT fail and must NOT create the file on disk (MEDIUM #6).
	missingDB := filepath.Join(t.TempDir(), "does_not_exist.db")
	migPath := writeTestMigDir(t, map[string]string{
		"20260101000001_empty_nontx.sql": "-- atlas:txmode none\n-- comment-only migration\n",
		"20260101000003_users.sql":       `CREATE TABLE "users" ("id" INTEGER PRIMARY KEY);` + "\n",
	})
	dbURL := "sqlite://" + missingDB
	dirURL := "file://" + migPath

	var out, errBuf bytes.Buffer
	if code := cli.Run([]string{"migrate", "status", "--url", dbURL, "--dir", dirURL, "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate status on missing sqlite file failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if _, err := os.Stat(missingDB); !os.IsNotExist(err) {
		t.Fatalf("migrate status created missing sqlite file on disk")
	}
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL, "--dry-run"}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate apply --dry-run on missing sqlite file failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if _, err := os.Stat(missingDB); !os.IsNotExist(err) {
		t.Fatalf("migrate apply --dry-run created missing sqlite file on disk")
	}

	// 2. Comment-only -- atlas:txmode none file MUST be recorded in atlas_schema_revisions (HIGH #1).
	createSQLiteDBFile(t, missingDB, "")
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate apply with comment-only nontx failed: exit=%d stderr=%s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "status", "--url", dbURL, "--dir", dirURL, "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate status after comment-only nontx failed: exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"status": "OK"`) {
		t.Fatalf("expected status OK after comment-only nontx apply, got: %s", out.String())
	}

	// 3. --exec-order non-linear applying an older migration must keep Current at highest version (MEDIUM #5).
	if err := os.WriteFile(filepath.Join(migPath, "20260101000002_mid.sql"), []byte(`CREATE TABLE "mid" ("id" INTEGER PRIMARY KEY);`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "hash", "--dir", dirURL}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate hash failed: %s", errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"migrate", "apply", "--url", dbURL, "--dir", dirURL, "--exec-order", "non-linear", "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("non-linear apply failed: %s", errBuf.String())
	}
	var applyRep struct {
		Current string   `json:"current"`
		Applied []string `json:"applied"`
	}
	if err := json.Unmarshal(out.Bytes(), &applyRep); err != nil {
		t.Fatalf("decode apply json: %v\nraw=%s", err, out.String())
	}
	if applyRep.Current != "20260101000003" {
		t.Fatalf("expected Current to stay 20260101000003 after non-linear apply of 000002, got %q", applyRep.Current)
	}
}

func TestMigrateApply_ExpectPlanHash_CLI20J(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "plan_hash.db")
	createSQLiteDBFile(t, dbPath, "")

	migPath := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteMigrationAndSum("20260101000001_init.sql", []byte("CREATE TABLE widgets (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\n")); err != nil {
		t.Fatal(err)
	}

	// 1. Obtain deterministic plan_hash via --dry-run --format json
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "apply", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--dry-run", "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("dry-run failed (code=%d): %s", code, errBuf.String())
	}
	var dryRep struct {
		DryRun   bool     `json:"dry_run"`
		PlanHash string   `json:"plan_hash"`
		Applied  []string `json:"applied"`
	}
	if err := json.Unmarshal(out.Bytes(), &dryRep); err != nil {
		t.Fatalf("unmarshal dry-run json: %v\n%s", err, out.String())
	}
	if dryRep.PlanHash == "" || !strings.HasPrefix(dryRep.PlanHash, "sha256:") {
		t.Fatalf("expected sha256: plan_hash in dry-run json, got %q", dryRep.PlanHash)
	}

	// 2. Mismatched --expect-plan-hash must abort with ExitSafetyBlock (4) and leave DB untouched
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "apply",
		"-u", "sqlite://" + dbPath,
		"--dir", "file://" + migPath,
		"--expect-plan-hash", "sha256:0000000000000000000000000000000000000000000000000000000000000000",
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock (%d) on plan hash mismatch, got %d (stderr=%s)", cli.ExitSafetyBlock, code, errBuf.String())
	}
	if tableExistsSQLite(t, dbPath, "widgets") || tableExistsSQLite(t, dbPath, "atlas_schema_revisions") {
		t.Fatalf("plan hash mismatch must abort before creating any table or revisions table")
	}

	// 3. Matching --expect-plan-hash (without "sha256:" prefix) succeeds and applies migration
	bareHash := strings.TrimPrefix(dryRep.PlanHash, "sha256:")
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "apply",
		"-u", "sqlite://" + dbPath,
		"--dir", "file://" + migPath,
		"--expect-plan-hash", bareHash,
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected migrate apply with matching plan hash to succeed, got code=%d (stderr=%s)", code, errBuf.String())
	}
	if !tableExistsSQLite(t, dbPath, "widgets") {
		t.Fatalf("expected widgets table to be created after matching --expect-plan-hash")
	}

	// 4. 0-pending apply emits deterministic plan_hash in JSON and honors --expect-plan-hash
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "apply", "-u", "sqlite://" + dbPath, "--dir", "file://" + migPath, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("0-pending migrate apply failed (code=%d): %s", code, errBuf.String())
	}
	var noopRep struct {
		PlanHash string   `json:"plan_hash"`
		Applied  []string `json:"applied"`
	}
	if err := json.Unmarshal(out.Bytes(), &noopRep); err != nil {
		t.Fatalf("unmarshal 0-pending json: %v", err)
	}
	if noopRep.PlanHash == "" || len(noopRep.Applied) != 0 {
		t.Fatalf("expected non-empty plan_hash and 0 applied on noop, got %+v", noopRep)
	}

	// 5. Missing SQLite file + --dry-run + --expect-plan-hash must fail closed with ExitSafetyBlock
	missingDB := filepath.Join(tmp, "does_not_exist.db")
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{
		"migrate", "apply",
		"-u", "sqlite://" + missingDB,
		"--dir", "file://" + migPath,
		"--dry-run",
		"--expect-plan-hash", dryRep.PlanHash,
		"--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitSafetyBlock {
		t.Fatalf("expected ExitSafetyBlock (%d) for --expect-plan-hash on non-existent SQLite in --dry-run, got %d", cli.ExitSafetyBlock, code)
	}
	if _, err := os.Stat(missingDB); !os.IsNotExist(err) {
		t.Fatalf("missing SQLite file must not be created during --dry-run")
	}
}
