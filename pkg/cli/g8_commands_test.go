package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/executor"
	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
	"stratum/pkg/provider/sqlite"
)

func TestG8_CLI07_SchemaPlanGenerateSaveAndInspect(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "app.db")
	dbURL := "sqlite://" + dbPath
	if initSess, err := sqlite.New().Open(context.Background(), dbURL, provider.OpenOptions{}); err != nil {
		t.Fatal(err)
	} else {
		_ = initSess.Close(context.Background())
	}
	desiredPath := filepath.Join(tmp, "schema.sql")
	if err := os.WriteFile(desiredPath, []byte("CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(tmp, "plans", "v1.plan.json")

	// 1. Generate & save plan via schema plan
	var out, errBuf bytes.Buffer
	code := Run([]string{
		"schema", "plan",
		"--url", dbURL,
		"--to", "file://" + desiredPath,
		"--out", planPath,
		"--no-backup",
		"--format", "json",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("schema plan failed (code=%d): stderr=%s stdout=%s", code, errBuf.String(), out.String())
	}
	var rep schemaPlanReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode schema plan JSON: %v (raw=%s)", err, out.String())
	}
	if rep.PlanHash == "" || rep.OperationCount == 0 || rep.OutFile != planPath {
		t.Fatalf("unexpected schema plan report: %+v", rep)
	}

	// 2. Inspect saved plan via --plan
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"schema", "plan", "--plan", planPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("schema plan --plan failed (code=%d): stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), rep.PlanHash) || !strings.Contains(out.String(), "CREATE TABLE") {
		t.Fatalf("unexpected schema plan --plan output: %s", out.String())
	}

	// 3. Apply using the pre-approved --expect-plan-hash
	out.Reset()
	errBuf.Reset()
	code = Run([]string{
		"schema", "apply",
		"--url", dbURL,
		"--to", "file://" + desiredPath,
		"--expect-plan-hash", rep.PlanHash,
		"--auto-approve",
		"--no-backup",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("schema apply with plan_hash failed (code=%d): stderr=%s", code, errBuf.String())
	}

	// 4. Tampered saved plan MUST fail closed
	raw, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(raw), "users", "tampered_users", 1)
	if err := os.WriteFile(planPath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"schema", "plan", "--plan", planPath}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected tampered plan file to fail verification")
	}
}

func TestG8_CLI15_MigrateSetBaselineAndReset(t *testing.T) {
	tmp := t.TempDir()
	migDir := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"202612300001_init.sql":  "CREATE TABLE t1 (id INTEGER PRIMARY KEY);\n",
		"202612300002_posts.sql": "CREATE TABLE t2 (id INTEGER PRIMARY KEY);\n",
		"202612300003_tags.sql":  "CREATE TABLE t3 (id INTEGER PRIMARY KEY);\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(migDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out, errBuf bytes.Buffer
	if code := Run([]string{"migrate", "hash", "--dir", "file://" + migDir}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate hash failed: %s", errBuf.String())
	}

	dbURL := "sqlite://" + filepath.Join(tmp, "app.db")

	// 1. Unknown version must fail
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"migrate", "set", "999999999999", "--url", dbURL, "--dir", "file://" + migDir}, &out, &errBuf); code == 0 {
		t.Fatalf("expected error on unknown version in migrate set")
	}

	// 2. Set baseline to 202612300002
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"migrate", "set", "202612300002", "--url", dbURL, "--dir", "file://" + migDir, "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate set failed: %s", errBuf.String())
	}
	var setRep migrateSetReport
	if err := json.Unmarshal(out.Bytes(), &setRep); err != nil {
		t.Fatalf("decode migrate set JSON: %v", err)
	}
	if setRep.Mode != "baseline" || setRep.TargetVersion != "202612300002" {
		t.Fatalf("unexpected migrate set report: %+v", setRep)
	}

	// 3. migrate apply should apply ONLY 202612300003 (not t1 or t2!)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"migrate", "apply", "--url", dbURL, "--dir", "file://" + migDir, "--no-backup", "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate apply after set failed: %s", errBuf.String())
	}
	if !strings.Contains(out.String(), "202612300003") || strings.Contains(out.String(), `"202612300001"`) {
		t.Fatalf("expected only 202612300003 applied after migrate set, got: %s", out.String())
	}

	// 4. migrate set with no version clears all revisions
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"migrate", "set", "--url", dbURL, "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate set reset failed: %s", errBuf.String())
	}
	var resetRep migrateSetReport
	if err := json.Unmarshal(out.Bytes(), &resetRep); err != nil {
		t.Fatal(err)
	}
	if resetRep.Mode != "reset" || len(resetRep.Removed) != 2 {
		t.Fatalf("expected reset removing 2 revisions, got %+v", resetRep)
	}

	// 5. Also verify live on PostgreSQL if STRATUM_TEST_PG_URL is set
	if pgDSN := os.Getenv("STRATUM_TEST_PG_URL"); pgDSN != "" {
		revSchema := "g8_cli15_set_revs"
		p := postgres.New()
		ctx := context.Background()
		sess, err := p.Open(ctx, pgDSN, provider.OpenOptions{RevisionsSchema: revSchema})
		if err != nil {
			t.Fatalf("open pg: %v", err)
		}
		_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, revSchema))
		defer func() {
			_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, revSchema))
			_ = sess.Close(ctx)
		}()
		out.Reset()
		errBuf.Reset()
		if code := Run([]string{"migrate", "set", "202612300002", "--url", pgDSN, "--dir", "file://" + migDir, "--revisions-schema", revSchema}, &out, &errBuf); code != 0 {
			t.Fatalf("PG migrate set failed: %s", errBuf.String())
		}
		revs, err := sess.RevisionStore().ListRevisions(ctx)
		if err != nil || len(revs) != 1 || revs[0].Version != "202612300002" {
			t.Fatalf("unexpected PG revisions after migrate set: revs=%+v err=%v", revs, err)
		}
	}
}

func TestG8_CLI19B_MigrateImportAllFormats(t *testing.T) {
	tmp := t.TempDir()

	// 1. Flyway
	flySrc := filepath.Join(tmp, "flyway_src")
	flyDst := filepath.Join(tmp, "flyway_dst")
	_ = os.MkdirAll(flySrc, 0o755)
	_ = os.WriteFile(filepath.Join(flySrc, "V1__init_users.sql"), []byte("CREATE TABLE users (id INTEGER PRIMARY KEY);\n"), 0o644)
	_ = os.WriteFile(filepath.Join(flySrc, "V2.1__add_posts.sql"), []byte("CREATE TABLE posts (id INTEGER PRIMARY KEY, user_id INTEGER);\n"), 0o644)
	_ = os.WriteFile(filepath.Join(flySrc, "U1__undo_users.sql"), []byte("DROP TABLE users;\n"), 0o644)

	// 2. Goose
	gooseSrc := filepath.Join(tmp, "goose_src")
	gooseDst := filepath.Join(tmp, "goose_dst")
	_ = os.MkdirAll(gooseSrc, 0o755)
	gooseSQL := "-- +goose Up\n-- +goose StatementBegin\nCREATE TABLE items (id INTEGER PRIMARY KEY);\n-- +goose StatementEnd\n-- +goose Down\nDROP TABLE items;\n"
	_ = os.WriteFile(filepath.Join(gooseSrc, "202601010001_create_items.sql"), []byte(gooseSQL), 0o644)

	// 3. golang-migrate
	gmSrc := filepath.Join(tmp, "gm_src")
	gmDst := filepath.Join(tmp, "gm_dst")
	_ = os.MkdirAll(gmSrc, 0o755)
	_ = os.WriteFile(filepath.Join(gmSrc, "000001_init.up.sql"), []byte("CREATE TABLE orders (id INTEGER PRIMARY KEY);\n"), 0o644)
	_ = os.WriteFile(filepath.Join(gmSrc, "000001_init.down.sql"), []byte("DROP TABLE orders;\n"), 0o644)

	// 4. Prisma
	prismaSrc := filepath.Join(tmp, "prisma_src")
	prismaDst := filepath.Join(tmp, "prisma_dst")
	_ = os.MkdirAll(filepath.Join(prismaSrc, "20260102120000_init_prisma"), 0o755)
	_ = os.WriteFile(filepath.Join(prismaSrc, "20260102120000_init_prisma", "migration.sql"), []byte("CREATE TABLE profiles (id INTEGER PRIMARY KEY);\n"), 0o644)
	_ = os.WriteFile(filepath.Join(prismaSrc, "migration_lock.toml"), []byte("provider = \"sqlite\"\n"), 0o644)

	cases := []struct {
		format    string
		src       string
		dst       string
		wantCount int
		forbidSQL string
	}{
		{"flyway", flySrc, flyDst, 2, "DROP TABLE"},
		{"goose", gooseSrc, gooseDst, 1, "DROP TABLE"},
		{"golang-migrate", gmSrc, gmDst, 1, "DROP TABLE"},
		{"prisma", prismaSrc, prismaDst, 1, ""},
	}

	for _, tc := range cases {
		t.Run(tc.format, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := Run([]string{
				"migrate", "import",
				"--from", "file://" + tc.src,
				"--dir", "file://" + tc.dst,
				"--dir-format", tc.format,
				"--format", "json",
			}, &out, &errBuf)
			if code != 0 {
				t.Fatalf("migrate import (%s) failed: stderr=%s stdout=%s", tc.format, errBuf.String(), out.String())
			}
			var rep migrateImportReport
			if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
				t.Fatalf("decode import JSON: %v", err)
			}
			if len(rep.Imported) != tc.wantCount || rep.SumHash == "" {
				t.Fatalf("unexpected import report for %s: %+v", tc.format, rep)
			}
			if tc.forbidSQL != "" {
				for _, imp := range rep.Imported {
					body, err := os.ReadFile(filepath.Join(tc.dst, imp.TargetFile))
					if err != nil {
						t.Fatal(err)
					}
					if strings.Contains(string(body), tc.forbidSQL) {
						t.Fatalf("imported file %s should not contain %q: %s", imp.TargetFile, tc.forbidSQL, string(body))
					}
				}
			}

			// Validate imported dir & apply to fresh SQLite DB!
			out.Reset()
			errBuf.Reset()
			if code := Run([]string{"migrate", "validate", "--dir", "file://" + tc.dst}, &out, &errBuf); code != 0 {
				t.Fatalf("migrate validate after import (%s) failed: %s", tc.format, errBuf.String())
			}
			dbURL := "sqlite://" + filepath.Join(tmp, tc.format+".db")
			out.Reset()
			errBuf.Reset()
			if code := Run([]string{"migrate", "apply", "--url", dbURL, "--dir", "file://" + tc.dst, "--no-backup"}, &out, &errBuf); code != 0 {
				t.Fatalf("migrate apply after import (%s) failed: %s", tc.format, errBuf.String())
			}
		})
	}
}

func TestCodeReview_MigrateApplyCatalogProverResume(t *testing.T) {
	tmp := t.TempDir()
	migDir := filepath.Join(tmp, "migrations")
	_ = os.MkdirAll(migDir, 0o755)
	stmt1 := "CREATE TABLE resumed_tbl (id INTEGER PRIMARY KEY);"
	stmt2 := "CREATE TABLE next_tbl (id INTEGER PRIMARY KEY);"
	_ = os.WriteFile(filepath.Join(migDir, "202612300001_resume.sql"), []byte(stmt1+"\n"+stmt2+"\n"), 0o644)

	var out, errBuf bytes.Buffer
	if code := Run([]string{"migrate", "hash", "--dir", "file://" + migDir}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate hash: %s", errBuf.String())
	}

	dbPath := filepath.Join(tmp, "resume.db")
	dbURL := "sqlite://" + dbPath
	ctx := context.Background()
	sess, err := sqlite.New().Open(ctx, dbURL, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate crash after stmt1 succeeded on DB, leaving stratum:in_progress at applied=0
	if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, stmt1); err != nil {
		t.Fatal(err)
	}
	if err := sess.RevisionStore().RecordInProgress(ctx, provider.Revision{
		Version:         "202612300001",
		Description:     "resume",
		Type:            provider.RevisionTypeExecute,
		Applied:         0,
		Total:           2,
		Error:           executor.StateInProgress,
		ErrorStmt:       stmt1,
		OperatorVersion: "stratum-test",
	}); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close(ctx)

	// Retry via stratum migrate apply --tx-mode none: catalog prover proves resumed_tbl exists and advances to stmt2!
	out.Reset()
	errBuf.Reset()
	code := Run([]string{"migrate", "apply", "--url", dbURL, "--dir", "file://" + migDir, "--tx-mode", "none", "--no-backup"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("migrate apply resume with catalog prover failed (code=%d): stderr=%s stdout=%s", code, errBuf.String(), out.String())
	}
}

func TestG8_CodeReviewHardening(t *testing.T) {
	// ALTA-1: quotePGIdentStrict safely doubles quotes and rejects NUL bytes
	q, err := quotePGIdentStrict(`a"; DROP TABLE users;--`)
	if err != nil || q != `"a""; DROP TABLE users;--"` {
		t.Fatalf("unexpected quotePGIdentStrict result: q=%q err=%v", q, err)
	}
	if _, err := quotePGIdentStrict("bad\x00schema"); err == nil {
		t.Fatalf("expected error for NUL byte in PG identifier")
	}

	// MÉDIA-1: resolvePGRevisionsSchemaFromURL extracts search_path when explicit is empty
	if got := resolvePGRevisionsSchemaFromURL("postgres://u@127.0.0.1:5432/db?search_path=%24user,custom_revs", ""); got != "custom_revs" {
		t.Fatalf("expected custom_revs from search_path, got %q", got)
	}

	// MÉDIA-3: Flyway numeric zero-padding keeps V1 < V2 < V10 in lexicographic order
	v1 := sanitizeImportVersion("1")
	v2 := sanitizeImportVersion("2")
	v10 := sanitizeImportVersion("10")
	if !(v1 < v2 && v2 < v10) {
		t.Fatalf("expected v1 < v2 < v10, got %q %q %q", v1, v2, v10)
	}
	// Goose tolerant directive (-- +goose Up without space) and Down-only rejection
	up, err := extractGooseUpSQL("--+goose Up\nCREATE TABLE g1 (id INT);\n--+goose Down\nDROP TABLE g1;\n")
	if err != nil || !strings.Contains(up, "CREATE TABLE g1") || strings.Contains(up, "DROP TABLE") {
		t.Fatalf("unexpected extractGooseUpSQL: up=%q err=%v", up, err)
	}
	if _, err := extractGooseUpSQL("-- +goose Down\nDROP TABLE g1;\n"); err == nil {
		t.Fatalf("expected error for Goose file with Down but no Up")
	}

	// MÉDIA-4 + BAIXA-1 + BAIXA-2: incompatible flags with --plan, negative --lock-timeout, invalid --format
	tmp := t.TempDir()
	planPath := filepath.Join(tmp, "p.json")
	_ = os.WriteFile(planPath, []byte(`{"plan_hash":"sha256:abc"}`), 0o600)
	var out, errBuf bytes.Buffer
	if code := Run([]string{"schema", "plan", "--plan", planPath, "--out", filepath.Join(tmp, "x.json")}, &out, &errBuf); code == 0 {
		t.Fatalf("expected schema plan --plan --out to fail")
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"migrate", "set", "--url", "sqlite://" + filepath.Join(tmp, "a.db"), "--lock-timeout", "-5s"}, &out, &errBuf); code == 0 || strings.Contains(errBuf.String(), "%!w") {
		t.Fatalf("expected clean error without %%!w for negative --lock-timeout, got code=%d stderr=%s", code, errBuf.String())
	}
	for _, cmd := range [][]string{
		{"schema", "plan", "--plan", planPath, "--format", "yaml"},
		{"migrate", "set", "--url", "sqlite://" + filepath.Join(tmp, "a.db"), "--format", "yaml"},
		{"migrate", "import", "--from", tmp, "--dir", filepath.Join(tmp, "dst"), "--dir-format", "flyway", "--format", "yaml"},
	} {
		out.Reset()
		errBuf.Reset()
		if code := Run(cmd, &out, &errBuf); code == 0 {
			t.Fatalf("expected invalid --format yaml to fail for %v", cmd)
		}
	}

	// BAIXA-3: pre-existing atlas.sum blocks migrate import overwrite
	flySrc := filepath.Join(tmp, "fsrc")
	flyDst := filepath.Join(tmp, "fdst")
	_ = os.MkdirAll(flySrc, 0o755)
	_ = os.MkdirAll(flyDst, 0o755)
	_ = os.WriteFile(filepath.Join(flySrc, "V1__ok.sql"), []byte("CREATE TABLE ok (id INT);\n"), 0o644)
	_ = os.WriteFile(filepath.Join(flySrc, "V2__empty.sql"), []byte("   \n"), 0o644)
	_ = os.WriteFile(filepath.Join(flyDst, "atlas.sum"), []byte("h1:existing\n"), 0o644)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"migrate", "import", "--from", flySrc, "--dir", flyDst, "--dir-format", "flyway"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected migrate import to refuse overwriting existing atlas.sum")
	}

	// ALTA-2: buildCatalogProver handles TEMP (returns false), OR REPLACE VIEW, and quoted case-sensitivity
	dbPath := filepath.Join(tmp, "prover.db")
	ctx := context.Background()
	sess, err := sqlite.New().Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE "Users" (id INTEGER PRIMARY KEY); CREATE VIEW v_users AS SELECT id FROM "Users";`); err != nil {
		t.Fatal(err)
	}
	prover := buildCatalogProver("sqlite", sess)
	if ok, err := prover(ctx, `CREATE TEMP TABLE "Users" (id INT);`); err != nil || ok {
		t.Fatalf("TEMP table must return false, got ok=%v err=%v", ok, err)
	}
	if ok, err := prover(ctx, `CREATE OR REPLACE VIEW v_users AS SELECT 1;`); err != nil || !ok {
		t.Fatalf("CREATE OR REPLACE VIEW must match existing view, got ok=%v err=%v", ok, err)
	}
	if ok, err := prover(ctx, `CREATE TABLE "users" (id INT);`); err != nil || ok {
		t.Fatalf("quoted \"users\" must not falsely match \"Users\", got ok=%v err=%v", ok, err)
	}
	if ok, err := prover(ctx, `CREATE TABLE "Users" (id INT);`); err != nil || !ok {
		t.Fatalf("quoted \"Users\" must match \"Users\", got ok=%v err=%v", ok, err)
	}
}
