package postgres_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/executor"
	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
)

func TestA5_BidirectionalAtlasCEPostgres(t *testing.T) {
	pgURL := os.Getenv("STRATUM_TEST_PG_URL")
	if pgURL == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: STRATUM_TEST_PG_URL not set")
	}
	atlasBin := filepath.Join("..", "..", "..", "poc", "atlas_sum", "bin", "atlas-ce")
	if _, err := os.Stat(atlasBin); err != nil {
		t.Skipf("SKIP-ATLAS-CE-MISSING: atlas-ce binary not found at %s: %v", atlasBin, err)
	}

	ctx := context.Background()
	tmp := t.TempDir()
	migDir := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}

	files := map[string]string{
		"20260101000001_base.sql":   "CREATE TABLE a5_t1 (id INT PRIMARY KEY);\n",
		"20260101000002_second.sql": "CREATE TABLE a5_t2 (id INT PRIMARY KEY);\n",
		"20260101000003_third.sql":  "CREATE TABLE a5_t3 (id INT PRIMARY KEY);\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(migDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runAtlas := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(atlasBin, args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("atlas-ce %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}
	runAtlas("migrate", "hash", "--dir", "file://"+migDir)

	// Clean any prior test artifacts in the target DB
	prov := postgres.New()
	cleanSess, err := prov.Open(ctx, pgURL, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open clean: %v", err)
	}
	_ = cleanSess.Executor().ExecNonTx(ctx, `DROP SCHEMA IF EXISTS atlas_schema_revisions CASCADE; DROP TABLE IF EXISTS public.a5_t1, public.a5_t2, public.a5_t3 CASCADE;`)
	_ = cleanSess.Close(ctx)
	t.Cleanup(func() {
		if cs, err := prov.Open(ctx, pgURL, provider.OpenOptions{}); err == nil {
			_ = cs.Executor().ExecNonTx(ctx, `DROP SCHEMA IF EXISTS atlas_schema_revisions CASCADE; DROP TABLE IF EXISTS public.a5_t1, public.a5_t2, public.a5_t3 CASCADE;`)
			_ = cs.Close(ctx)
		}
	})

	// 1. Atlas CE runs migrate set (creates atlas_schema_revisions.atlas_schema_revisions with type=4)
	runAtlas("migrate", "set", "20260101000001", "--dir", "file://"+migDir, "--url", pgURL)

	// 2. Stratum opens the SAME URL (no search_path -> defaults to atlas_schema_revisions schema):
	//    v1 must be treated as already satisfied (type=4), and Stratum applies v2 (type=2).
	sess, err := prov.Open(ctx, pgURL, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open stratum: %v", err)
	}
	if err := executor.ApplyAtomicWithCheckpoint(ctx, sess, "20260101000001", "base", "", []string{
		"CREATE TABLE a5_t1 (id INT PRIMARY KEY)",
	}); err != nil {
		_ = sess.Close(ctx)
		t.Fatalf("stratum on atlas migrate-set v1 failed: %v", err)
	}
	if err := executor.ApplyAtomicWithCheckpoint(ctx, sess, "20260101000002", "second", "", []string{
		"CREATE TABLE a5_t2 (id INT PRIMARY KEY)",
	}); err != nil {
		_ = sess.Close(ctx)
		t.Fatalf("stratum apply v2 failed: %v", err)
	}
	_ = sess.Close(ctx)

	// 3. Atlas CE checks migrate status: must see 20260101000002 applied and 20260101000003 pending!
	statusOut := runAtlas("migrate", "status", "--dir", "file://"+migDir, "--url", pgURL)
	if !strings.Contains(statusOut, "20260101000002") || !strings.Contains(statusOut, "20260101000003") {
		t.Fatalf("unexpected atlas-ce status on PG after stratum apply:\n%s", statusOut)
	}

	// 4. Atlas CE applies v3; Stratum must see v3 as already applied.
	runAtlas("migrate", "apply", "--dir", "file://"+migDir, "--url", pgURL)
	sess2, err := prov.Open(ctx, pgURL, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("reopen stratum: %v", err)
	}
	defer sess2.Close(ctx)
	if err := executor.ApplyAtomicWithCheckpoint(ctx, sess2, "20260101000003", "third", "", []string{
		"CREATE TABLE a5_t3 (id INT PRIMARY KEY)",
	}); err != nil {
		t.Fatalf("stratum on atlas-applied v3 failed: %v", err)
	}
}
