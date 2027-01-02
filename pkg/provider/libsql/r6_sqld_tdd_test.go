package libsql

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stratum/pkg/provider"
)

func TestR6_LibSQL_ShortenedTxModeNoneResumeUpdatesTotalAndClearsInProgress(t *testing.T) {
	srv := newMockHranaServer(t, "")
	ctx := context.Background()
	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")

	sess, err := New().Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}

	// Step 1 of 3 succeeds -> recorded as in_progress with total=3.
	if err := rs.RecordStepAppliedTx(ctx, nil, provider.Revision{
		Version:     "20270101000001",
		Description: "nontx",
		Applied:     1,
		Total:       3,
		Hash:        "hash-v1-3stmts",
	}, "s1"); err != nil {
		t.Fatalf("step 1: %v", err)
	}

	// Step 2 fails -> RecordFailure preserves applied=1, total=3.
	if err := rs.RecordFailure(ctx, provider.Revision{
		Version:       "20270101000001",
		Description:   "nontx",
		Applied:       1,
		Total:         3,
		Error:         "syntax error",
		ErrorStmt:     "BAD SQL",
		Hash:          "hash-v1-3stmts",
		PartialHashes: []string{"s1"},
	}); err != nil {
		t.Fatalf("RecordFailure: %v", err)
	}

	// User edits migration down to 2 statements, rehashes, and resumes step 2 of 2.
	if err := rs.RecordStepAppliedTx(ctx, nil, provider.Revision{
		Version:     "20270101000001",
		Description: "nontx",
		Applied:     2,
		Total:       2,
		Hash:        "hash-v2-2stmts",
	}, "s2"); err != nil {
		t.Fatalf("step 2 of 2: %v", err)
	}

	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(revs) != 1 {
		t.Fatalf("expected 1 revision, got %d", len(revs))
	}
	r := revs[0]
	if r.Applied != 2 || r.Total != 2 {
		t.Fatalf("expected applied=2 total=2, got applied=%d total=%d", r.Applied, r.Total)
	}
	if r.Error != "" {
		t.Fatalf("expected empty error after completion, got %q", r.Error)
	}
	if r.Hash != "hash-v2-2stmts" {
		t.Fatalf("expected updated hash hash-v2-2stmts, got %q", r.Hash)
	}
	if len(r.PartialHashes) != 0 {
		t.Fatalf("expected cleared partial_hashes, got %v", r.PartialHashes)
	}
}

func TestR6_LibSQL_FTS5ShadowTablesFiltered(t *testing.T) {
	srv := newMockHranaServer(t, "")
	ctx := context.Background()
	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")

	sess, err := New().Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE articles (id INTEGER PRIMARY KEY, title TEXT NOT NULL)`); err != nil {
		t.Fatalf("create articles: %v", err)
	}
	// Simulate FTS5 virtual table + SQLite's single-quoted shadow tables in sqlite_schema.
	if err := sess.Executor().ExecNonTx(ctx, `CREATE VIRTUAL TABLE articles_fts USING fts5(title)`); err != nil {
		t.Fatalf("create fts5: %v", err)
	}

	sc, err := sess.Inspector().InspectSchema(ctx, "main", provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema with FTS5 failed: %v", err)
	}
	if len(sc.Tables) != 1 || sc.Tables[0].Name != "articles" {
		t.Fatalf("expected only [articles], got %+v", sc.Tables)
	}
	foundVT := false
	for _, u := range sc.UnsupportedObjects {
		if u.Kind == "virtual_table" && u.Name == "articles_fts" {
			foundVT = true
		}
	}
	if !foundVT {
		t.Fatalf("expected articles_fts in UnsupportedObjects, got %+v", sc.UnsupportedObjects)
	}
}

func TestR6_LibSQL_NonLoopbackPlaintextTLSGuard(t *testing.T) {
	t.Setenv(EnvAllowInsecureHTTP, "")

	// Loopback plaintext is allowed.
	for _, okDSN := range []string{
		"libsql://127.0.0.1:8080?tls=0",
		"libsql://localhost:8080?tls=0",
		"libsql://[::1]:8080?tls=0",
		"http://127.0.0.1:8080",
		"ws://localhost:8080",
		"libsql://prod.turso.io",
		"https://prod.turso.io",
		"wss://prod.turso.io",
	} {
		if _, err := ParseDSN(okDSN); err != nil {
			t.Fatalf("expected %q to be allowed, got: %v", okDSN, err)
		}
	}

	// Non-loopback plaintext must be rejected without override.
	for _, badDSN := range []string{
		"libsql://prod.turso.io?tls=0",
		"libsql://10.0.0.5:8080?tls=false",
		"http://prod.turso.io",
		"ws://prod.turso.io",
	} {
		if _, err := ParseDSN(badDSN); err == nil {
			t.Fatalf("expected non-loopback plaintext %q to be rejected", badDSN)
		}
	}

	// Explicit override allows non-loopback plaintext (e.g. private VPC/Docker bridge).
	t.Setenv(EnvAllowInsecureHTTP, "1")
	if _, err := ParseDSN("libsql://sqld.internal:8080?tls=0"); err != nil {
		t.Fatalf("expected override to allow non-loopback plaintext, got: %v", err)
	}
}

func TestR6_LibSQL_TokenEnvSymmetry(t *testing.T) {
	t.Setenv(EnvAuthTokenPrimary, "")
	t.Setenv(EnvAuthTokenLibSQL, "")
	t.Setenv(EnvAuthTokenTurso, "")
	t.Setenv(EnvAuthTokenFile, "")
	t.Setenv(EnvAuthTokenFileAlt, "")
	t.Setenv(EnvAuthTokenTursoFile, "")

	tokFile := filepath.Join(t.TempDir(), "turso.tok")
	if err := os.WriteFile(tokFile, []byte("secret-from-turso-file\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	t.Setenv(EnvAuthTokenTursoFileAlt, tokFile)

	tok, err := ResolveToken(nil)
	if err != nil {
		t.Fatalf("ResolveToken fallback to TURSO_AUTH_TOKEN_FILE: %v", err)
	}
	if tok != "secret-from-turso-file" {
		t.Fatalf("expected secret-from-turso-file, got %q", tok)
	}
}

func TestR6_LibSQL_LeaseLockHeartbeatIdempotentUnlock(t *testing.T) {
	srv := newMockHranaServer(t, "")
	ctx := context.Background()
	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")

	p := NewWithOptions(nil, nil, nil, 150*time.Millisecond)
	sess, err := p.Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	unlock, err := sess.Locker().Acquire(ctx, "hb_test", 0)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	time.Sleep(220 * time.Millisecond)
	// Calling unlock twice must be idempotent and race-free.
	if err := unlock(ctx); err != nil {
		t.Fatalf("unlock 1: %v", err)
	}
	if err := unlock(ctx); err != nil {
		t.Fatalf("unlock 2: %v", err)
	}
}
