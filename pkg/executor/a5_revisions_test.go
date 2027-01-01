package executor_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stratum/pkg/executor"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

func TestA5_AtlasCERevisionTypesAndShortenedInProgressSQLite(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a5.db")
	prov := sqlite.New()
	sess, err := prov.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE side_effect (v TEXT)`); err != nil {
		t.Fatalf("setup: %v", err)
	}

	// Insert revisions with Atlas CE types 1 (baseline), 4 (resolved / migrate set), 6 (execute|resolved)
	// directly with Applied=0, Total=0 (exactly as Atlas CE writes them).
	for _, tc := range []struct {
		ver string
		typ int
	}{
		{"20260101000001", 1}, // RevisionTypeBaseline
		{"20260101000002", 4}, // RevisionTypeResolved
		{"20260101000003", 6}, // RevisionTypeExecute | RevisionTypeResolved
	} {
		tx, err := sess.Executor().BeginAtomic(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := rs.RecordApplied(ctx, tx, provider.Revision{
			Version:         tc.ver,
			Description:     "atlas_type",
			Type:            tc.typ,
			Applied:         0,
			Total:           0,
			ExecutedAt:      time.Now().UTC(),
			Hash:            "abc",
			OperatorVersion: "atlas-ce",
		}); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("record type %d: %v", tc.typ, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit type %d: %v", tc.typ, err)
		}

		// Both Atomic and NonTx must treat types 1, 4, 6 as already satisfied (no-op, no error)
		if err := executor.ApplyAtomicWithCheckpoint(ctx, sess, tc.ver, "atlas_type", "h1:abc", []string{
			`INSERT INTO side_effect VALUES ('should_not_run')`,
		}); err != nil {
			t.Errorf("ApplyAtomicWithCheckpoint on type=%d failed: %v", tc.typ, err)
		}
		if err := executor.ApplyNonTxWithResumeHash(ctx, sess, tc.ver, "atlas_type", "h1:abc", []string{
			`INSERT INTO side_effect VALUES ('should_not_run')`,
		}, nil); err != nil {
			t.Errorf("ApplyNonTxWithResumeHash on type=%d failed: %v", tc.typ, err)
		}
	}

	// Verify 0 rows in side_effect
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("begin check: %v", err)
	}
	var cnt int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM side_effect`).Scan(&cnt); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("count: %v", err)
	}
	_ = tx.Rollback(ctx)
	if cnt != 0 {
		t.Fatalf("expected 0 side_effect rows for baseline/resolved revisions, got %d", cnt)
	}

	// Shortened migration file with stratum:in_progress MUST NEVER be ignored!
	h := executor.NewStatementHasher()
	h1 := h.Next(`INSERT INTO side_effect VALUES ('s1')`)
	if err := rs.RecordInProgress(ctx, provider.Revision{
		Version:         "20260101000009",
		Description:     "shortened_in_progress",
		Type:            2,
		Applied:         1,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		ErrorStmt:       `VACUUM`,
		Hash:            "short",
		PartialHashes:   []string{h1},
		OperatorVersion: "stratum",
	}); err != nil {
		t.Fatalf("RecordInProgress: %v", err)
	}
	// Call with shortened file (only 1 statement, equal to r.Applied == 1)
	err = executor.ApplyNonTxWithResumeHash(ctx, sess, "20260101000009", "shortened_in_progress", "h1:short", []string{
		`INSERT INTO side_effect VALUES ('s1')`,
	}, nil)
	if !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("expected ErrAmbiguousStep when stratum:in_progress has shortened migration file, got: %v", err)
	}
}

func TestA5_BidirectionalAtlasCESQLite(t *testing.T) {
	atlasBin := filepath.Join("..", "..", "poc", "atlas_sum", "bin", "atlas-ce")
	if _, err := os.Stat(atlasBin); err != nil {
		t.Skipf("SKIP-ATLAS-CE-MISSING: atlas-ce binary not found at %s: %v", atlasBin, err)
	}

	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "bidi.db")
	migDir := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create 3 migration files
	files := map[string]string{
		"20260101000001_baseline.sql": "CREATE TABLE t1 (id INTEGER PRIMARY KEY);\n",
		"20260101000002_second.sql":   "CREATE TABLE t2 (id INTEGER PRIMARY KEY);\n",
		"20260101000003_third.sql":    "CREATE TABLE t3 (id INTEGER PRIMARY KEY);\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(migDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Hash directory with atlas-ce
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

	dbURL := "sqlite://" + dbPath

	// 1. Atlas CE sets baseline at 20260101000001 (type=4 via migrate set)
	runAtlas("migrate", "set", "20260101000001", "--dir", "file://"+migDir, "--url", dbURL)

	// 2. Stratum opens the same DB: v1 must be treated as already satisfied (type=4),
	// and Stratum applies v2 atomically (type=2).
	prov := sqlite.New()
	sess, err := prov.Open(ctx, dbURL, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := executor.ApplyAtomicWithCheckpoint(ctx, sess, "20260101000001", "baseline", "", []string{
		"CREATE TABLE t1 (id INTEGER PRIMARY KEY)",
	}); err != nil {
		_ = sess.Close(ctx)
		t.Fatalf("stratum on atlas migrate-set v1 failed: %v", err)
	}
	if err := executor.ApplyAtomicWithCheckpoint(ctx, sess, "20260101000002", "second", "", []string{
		"CREATE TABLE t2 (id INTEGER PRIMARY KEY)",
	}); err != nil {
		_ = sess.Close(ctx)
		t.Fatalf("stratum apply v2 failed: %v", err)
	}
	_ = sess.Close(ctx)

	// 3. Atlas CE checks migrate status: must see 20260101000002 as Current Version and only v3 pending!
	statusOut := runAtlas("migrate", "status", "--dir", "file://"+migDir, "--url", dbURL)
	if !strings.Contains(statusOut, "20260101000002") || !strings.Contains(statusOut, "20260101000003") {
		t.Fatalf("unexpected atlas-ce status after stratum apply:\n%s", statusOut)
	}

	// 4. Atlas CE applies v3; Stratum must see v3 as already applied (no-op).
	runAtlas("migrate", "apply", "--dir", "file://"+migDir, "--url", dbURL)
	sess2, err := prov.Open(ctx, dbURL, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer sess2.Close(ctx)
	if err := executor.ApplyAtomicWithCheckpoint(ctx, sess2, "20260101000003", "third", "", []string{
		"CREATE TABLE t3 (id INTEGER PRIMARY KEY)",
	}); err != nil {
		t.Fatalf("stratum on atlas-applied v3 failed: %v", err)
	}
}
