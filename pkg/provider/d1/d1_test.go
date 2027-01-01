package d1

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
	"stratum/pkg/secret"
)

// mockD1Server emulates Cloudflare D1 REST API v4 (/client/v4/accounts/{acc}/d1/database/{db}/query
// and /time_travel/bookmark) backed by an in-memory modernc.org/sqlite database.
type mockD1Server struct {
	t             *testing.T
	db            *sql.DB
	accountID     string
	databaseID    string
	expectedToken string
	hitCount      atomic.Int64
	retry429Left  atomic.Int32
	bookmarkSeq   atomic.Int64
	srv           *httptest.Server
}

func newMockD1Server(t *testing.T, accountID, databaseID, expectedToken string) *mockD1Server {
	t.Helper()
	dsn := fmt.Sprintf("file:mock_d1_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	m := &mockD1Server{
		t:             t,
		db:            db,
		accountID:     accountID,
		databaseID:    databaseID,
		expectedToken: expectedToken,
	}
	mux := http.NewServeMux()
	base := fmt.Sprintf("/client/v4/accounts/%s/d1/database/%s", accountID, databaseID)
	mux.HandleFunc(base+"/query", m.handleQuery)
	mux.HandleFunc(base+"/time_travel/bookmark", m.handleTimeTravel)
	m.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		m.srv.Close()
		_ = m.db.Close()
	})
	return m
}

func (m *mockD1Server) handleTimeTravel(w http.ResponseWriter, r *http.Request) {
	m.hitCount.Add(1)
	if !m.checkAuth(w, r) {
		return
	}
	bm := fmt.Sprintf("00000001-00000000-%08d", m.bookmarkSeq.Add(1))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"errors":  []any{},
		"result":  map[string]any{"bookmark": bm},
	})
}

func (m *mockD1Server) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	if m.expectedToken == "" {
		return true
	}
	want := "Bearer " + m.expectedToken
	if r.Header.Get("Authorization") != want {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(APIResponse{
			Success: false,
			Errors:  []APIMessage{{Code: 10000, Message: "Authentication error for " + r.Header.Get("Authorization")}},
		})
		return false
	}
	return true
}

func (m *mockD1Server) handleQuery(w http.ResponseWriter, r *http.Request) {
	m.hitCount.Add(1)
	if !m.checkAuth(w, r) {
		return
	}
	if m.retry429Left.Add(-1) >= 0 {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":429,"message":"rate limited"}]}`))
		return
	}

	var req QueryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	stmts := splitSimpleSQL(req.SQL)
	if len(stmts) == 0 {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(APIResponse{Success: true})
		return
	}

	// Execute all statements atomically inside a SQLite transaction (D1 Durable Object semantics).
	tx, err := m.db.BeginTx(r.Context(), nil)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var results []QueryResult
	for _, st := range stmts {
		upper := strings.ToUpper(strings.TrimSpace(st))
		bm := fmt.Sprintf("00000001-00000000-%08d", m.bookmarkSeq.Add(1))
		if strings.HasPrefix(upper, "SELECT") || strings.HasPrefix(upper, "PRAGMA") {
			rows, qErr := tx.QueryContext(r.Context(), st, req.Params...)
			if qErr != nil {
				_ = tx.Rollback()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(APIResponse{
					Success: false,
					Errors:  []APIMessage{{Code: 7500, Message: qErr.Error()}},
				})
				return
			}
			cols, _ := rows.Columns()
			var out []map[string]any
			for rows.Next() {
				dest := make([]any, len(cols))
				ptrs := make([]any, len(cols))
				for i := range dest {
					ptrs[i] = &dest[i]
				}
				_ = rows.Scan(ptrs...)
				rowMap := make(map[string]any, len(cols))
				for i, c := range cols {
					if b, ok := dest[i].([]byte); ok {
						rowMap[c] = string(b)
					} else {
						rowMap[c] = dest[i]
					}
				}
				out = append(out, rowMap)
			}
			_ = rows.Close()
			results = append(results, QueryResult{
				Success: true,
				Results: out,
				Meta:    QueryMeta{Bookmark: bm, RowsRead: int64(len(out))},
			})
		} else {
			res, eErr := tx.ExecContext(r.Context(), st, req.Params...)
			if eErr != nil {
				_ = tx.Rollback()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(APIResponse{
					Success: false,
					Errors:  []APIMessage{{Code: 7500, Message: eErr.Error()}},
				})
				return
			}
			aff, _ := res.RowsAffected()
			lid, _ := res.LastInsertId()
			results = append(results, QueryResult{
				Success: true,
				Meta:    QueryMeta{ChangedDB: true, Changes: aff, LastRowID: lid, Bookmark: bm},
			})
		}
	}
	if err := tx.Commit(); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(APIResponse{
		Success: true,
		Result:  results,
	})
}

func splitSimpleSQL(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ";") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func TestG10_D101A_ParseDSNAndQueryEnvelopeRetry429(t *testing.T) {
	// DSN validation
	dsn, err := ParseDSN("d1://acc_123/db-456")
	if err != nil || dsn.AccountID != "acc_123" || dsn.DatabaseID != "db-456" {
		t.Fatalf("ParseDSN valid: %+v err=%v", dsn, err)
	}
	for _, bad := range []string{
		"",
		"https://acc/db",
		"d1:///db",
		"d1://acc/",
		"d1://acc/db/extra",
		"d1://user" + ":pass@acc/db",
		"d1://acc/db?token=leak",
	} {
		if _, err := ParseDSN(bad); err == nil {
			t.Fatalf("ParseDSN(%q) expected error, got nil", bad)
		}
	}

	// REST API v4 + HTTP 429 retry + meta parsing
	mock := newMockD1Server(t, "acc_123", "db-456", "cf-token-valid-01")
	mock.retry429Left.Store(1)
	t.Setenv(EnvAPIToken, "cf-token-valid-01")

	ctx := context.Background()
	p := NewWithOptions(mock.srv.URL, nil, nil)
	sess, err := p.Open(ctx, "d1://acc_123/db-456", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`); err != nil {
		t.Fatalf("ExecNonTx (with 429 retry): %v", err)
	}
	if mock.hitCount.Load() < 2 {
		t.Fatalf("expected retry after 429, hits=%d", mock.hitCount.Load())
	}
	id, err := sess.Identity(ctx)
	if err != nil || id.Engine != "cloudflare-d1" || id.Transport != "d1-http-rest" || !id.Capabilities.AtomicBatch || id.Capabilities.InteractiveTx {
		t.Fatalf("unexpected D1 identity: %+v err=%v", id, err)
	}
}

func TestG10_D101B_BatchAtomicAndRollback(t *testing.T) {
	mock := newMockD1Server(t, "acc_1", "db_1", "cf-tok")
	t.Setenv(EnvAPIToken, "cf-tok")
	ctx := context.Background()

	p := NewWithOptions(mock.srv.URL, nil, nil)
	sess, err := p.Open(ctx, "d1://acc_1/db_1", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	// Atomic batch succeeds
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	if err := tx.Exec(ctx, `CREATE TABLE ledger (id INTEGER PRIMARY KEY, amt INTEGER NOT NULL CHECK(amt > 0))`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec(ctx, `INSERT INTO ledger (id, amt) VALUES (1, 50)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit batch: %v", err)
	}

	// Failing second statement rolls back entire batch atomically
	tx2, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = tx2.Exec(ctx, `INSERT INTO ledger (id, amt) VALUES (2, 100)`)
	_ = tx2.Exec(ctx, `INSERT INTO ledger (id, amt) VALUES (3, -10)`) // violates CHECK
	err = tx2.Commit(ctx)
	if !errors.Is(err, provider.ErrDefiniteDBReject) {
		t.Fatalf("expected ErrDefiniteDBReject on failing batch, got %v", err)
	}

	// Confirm row 2 was rolled back
	var cnt int
	if err := mock.db.QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatalf("expected atomic rollback leaving 1 row, got %d", cnt)
	}
}

func TestG10_D102_RebuildBlockedOnCascadeIncomingAndOutgoing(t *testing.T) {
	ctx := context.Background()
	p := New()

	// Case 1: Incoming FK ON DELETE CASCADE (child -> parent), parent rebuilt
	fromIncoming := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{
				{Name: "users", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}, {Name: "name", Type: "TEXT"}}},
				{Name: "posts", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}, {Name: "user_id", Type: "INTEGER"}},
					ForeignKeys: []*schema.ForeignKey{{Name: "fk_posts_user", Columns: []string{"user_id"}, RefTable: "users", RefColumns: []string{"id"}, OnDelete: "CASCADE"}}},
			},
		}},
	}
	toIncoming := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{
				{Name: "users", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}, {Name: "name", Type: "TEXT", Null: false}}},
				fromIncoming.Schemas[0].Tables[1],
			},
		}},
	}
	_, err := p.PlanRenderer().RenderGroups(ctx, plan.PlanRequest{
		FromState: fromIncoming,
		ToState:   toIncoming,
		Changes:   []plan.Change{{Kind: plan.ChangeRebuildTable, Schema: "main", ObjectName: "users"}},
	})
	if !errors.Is(err, provider.ErrRebuildBlockedByCascade) {
		t.Fatalf("D1-02 incoming cascade: expected ErrRebuildBlockedByCascade, got %v", err)
	}

	// Case 2: Outgoing FK ON DELETE SET NULL on the table being rebuilt
	fromOutgoing := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{
				{Name: "orgs", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}}},
				{Name: "members", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}, {Name: "org_id", Type: "INTEGER"}},
					ForeignKeys: []*schema.ForeignKey{{Name: "fk_mem_org", Columns: []string{"org_id"}, RefTable: "orgs", RefColumns: []string{"id"}, OnDelete: "SET NULL"}}},
			},
		}},
	}
	if err := CheckRebuildSafe(fromOutgoing, fromOutgoing, "members"); !errors.Is(err, provider.ErrRebuildBlockedByCascade) {
		t.Fatalf("D1-02 outgoing SET NULL: expected ErrRebuildBlockedByCascade, got %v", err)
	}
}

func TestG10_D103_StaticLimitsBlockedBeforeAPI(t *testing.T) {
	mock := newMockD1Server(t, "acc_lim", "db_lim", "cf-tok-lim")
	t.Setenv(EnvAPIToken, "cf-tok-lim")
	ctx := context.Background()

	p := NewWithOptions(mock.srv.URL, nil, nil)

	// 1. Timeout > 30s blocked before Open/HTTP
	if _, err := p.Open(ctx, "d1://acc_lim/db_lim", provider.OpenOptions{StatementTimeout: 31 * time.Second}); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("expected ErrLimitExceeded for 31s timeout, got %v", err)
	}

	sess, err := p.Open(ctx, "d1://acc_lim/db_lim", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	// 2. Statement > 100 KB blocked locally
	hugeSQL := "SELECT '" + strings.Repeat("a", MaxStatementBytes+10) + "'"
	if err := sess.Executor().ExecNonTx(ctx, hugeSQL); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("expected ErrLimitExceeded for >100KB SQL, got %v", err)
	}

	// 3. > 100 bind params blocked locally
	params := make([]any, MaxBindParams+1)
	if err := sess.Executor().ExecNonTx(ctx, "SELECT 1", params...); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("expected ErrLimitExceeded for >100 params, got %v", err)
	}

	// 4. Table with 101 columns blocked locally in PlanRenderer
	cols := make([]*schema.Column, MaxColumnsPerTbl+1)
	for i := range cols {
		cols[i] = &schema.Column{Name: fmt.Sprintf("c%d", i), Type: "TEXT"}
	}
	wideRealm := &schema.Realm{Schemas: []*schema.Schema{{Name: "main", Tables: []*schema.Table{{Name: "wide", Columns: cols}}}}}
	if _, err := p.PlanRenderer().RenderGroups(ctx, plan.PlanRequest{
		ToState: wideRealm,
		Changes: []plan.Change{{Kind: plan.ChangeAddTable, Schema: "main", ObjectName: "wide"}},
	}); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("expected ErrLimitExceeded for 101-column table, got %v", err)
	}

	if hits := mock.hitCount.Load(); hits != 0 {
		t.Fatalf("D1-03 static limit violation must never call Cloudflare API; got %d HTTP hits", hits)
	}
}

func TestG10_D104AB_ExcludesInternalCfKVAndD1Migrations(t *testing.T) {
	mock := newMockD1Server(t, "acc_int", "db_int", "cf-tok-int")
	t.Setenv(EnvAPIToken, "cf-tok-int")
	ctx := context.Background()

	// Seed internal Cloudflare D1 tables + app table directly in mock SQLite.
	for _, ddl := range []string{
		`CREATE TABLE _cf_KV (key TEXT PRIMARY KEY, value BLOB) WITHOUT ROWID`,
		`CREATE TABLE d1_migrations (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE, applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL)`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL)`,
	} {
		if _, err := mock.db.Exec(ddl); err != nil {
			t.Fatalf("seed %q: %v", ddl, err)
		}
	}

	p := NewWithOptions(mock.srv.URL, nil, nil)
	sess, err := p.Open(ctx, "d1://acc_int/db_int", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm: %v", err)
	}
	if len(realm.Schemas) != 1 || len(realm.Schemas[0].Tables) != 1 || realm.Schemas[0].Tables[0].Name != "users" {
		t.Fatalf("expected only 'users' table (excluding _cf_KV and d1_migrations), got %+v", realm.Schemas[0].Tables)
	}

	// Diff against desired schema containing only 'users' must NOT emit DROP TABLE _cf_KV or d1_migrations.
	eng := diff.NewEngine()
	pl, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   realm,
		ToState:     realm,
		Options:     plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan: %v", err)
	}
	for _, g := range pl.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, "_cf_KV") || strings.Contains(op.SQL, "d1_migrations") {
				t.Fatalf("internal D1 table leaked into diff SQL: %s", op.SQL)
			}
		}
	}
}

func TestG10_D105_ExportWranglerMigrations(t *testing.T) {
	srcDir := t.TempDir()
	outDir := filepath.Join(t.TempDir(), "migrations")

	if err := os.WriteFile(filepath.Join(srcDir, "20261230010000_create_users.sql"), []byte("CREATE TABLE users (id INTEGER PRIMARY KEY);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "20261230020000_add_fts.sql"), []byte("CREATE VIRTUAL TABLE docs_fts USING fts5(body);\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := ExportWranglerMigrations(srcDir, WranglerExportOptions{OutDir: outDir, Overwrite: true})
	if err != nil {
		t.Fatalf("ExportWranglerMigrations: %v", err)
	}
	if len(res.Files) != 2 {
		t.Fatalf("expected 2 exported wrangler files, got %d", len(res.Files))
	}
	if filepath.Base(res.Files[0]) != "0001_create_users.sql" || filepath.Base(res.Files[1]) != "0002_add_fts.sql" {
		t.Fatalf("unexpected wrangler filenames: %v", res.Files)
	}
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "CREATE VIRTUAL TABLE") {
		t.Fatalf("expected FTS5/virtual table warning, got %v", res.Warnings)
	}

	// Interactive tx in migration must be rejected on wrangler export too.
	badSrc := t.TempDir()
	_ = os.WriteFile(filepath.Join(badSrc, "20261230030000_bad_tx.sql"), []byte("BEGIN;\nCREATE TABLE x (id INT);\nCOMMIT;\n"), 0o644)
	if _, err := ExportWranglerMigrations(badSrc, WranglerExportOptions{OutDir: filepath.Join(t.TempDir(), "m"), Overwrite: true}); !errors.Is(err, provider.ErrManualTxForbidden) {
		t.Fatalf("expected ErrManualTxForbidden for interactive tx in wrangler export, got %v", err)
	}
}

func TestG10_D106_TimeTravelBookmarkAuditAndWarning(t *testing.T) {
	mock := newMockD1Server(t, "acc_tt", "db_tt", "cf-tok-tt")
	t.Setenv(EnvAPIToken, "cf-tok-tt")
	ctx := context.Background()

	p := NewWithOptions(mock.srv.URL, nil, nil)
	sess, err := p.Open(ctx, "d1://acc_tt/db_tt", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	ds := sess.(*session)
	bm, err := ds.CaptureTimeTravelBookmark(ctx)
	if err != nil {
		t.Fatalf("CaptureTimeTravelBookmark: %v", err)
	}
	if bm.Bookmark == "" || !strings.Contains(bm.Warning, "7d Free") || !strings.Contains(bm.Warning, "30d Paid") || !strings.Contains(bm.Warning, "10 restores") {
		t.Fatalf("unexpected Time Travel bookmark or warning: %+v", bm)
	}

	baseDir := t.TempDir()
	path, err := WriteAuditBookmark(baseDir, bm)
	if err != nil {
		t.Fatalf("WriteAuditBookmark: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions on bookmark audit file, got %04o", fi.Mode().Perm())
	}

	// Mutations also update LastBookmark from meta.bookmark.
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE notes (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if lb := ds.LastBookmark(); lb == nil || lb.Source != "meta.bookmark" || lb.Bookmark == "" {
		t.Fatalf("expected meta.bookmark captured after mutation, got %+v", lb)
	}
}

func TestG10_D107_TokenSecurity0600AndRedaction(t *testing.T) {
	dir := t.TempDir()
	insecure := filepath.Join(dir, "cf_insecure.tok")
	_ = os.WriteFile(insecure, []byte("secret-cf-token\n"), 0o644)
	if _, err := ReadTokenFile(insecure, nil); !errors.Is(err, secret.ErrInsecureFileMode) {
		t.Fatalf("expected ErrInsecureFileMode for 0644 file, got %v", err)
	}

	secure := filepath.Join(dir, "cf_secure.tok")
	_ = os.WriteFile(secure, []byte("secret-cf-token-xyz\n"), 0o600)
	sym := filepath.Join(dir, "cf_sym.tok")
	_ = os.Symlink(secure, sym)
	if _, err := ReadTokenFile(sym, nil); !errors.Is(err, secret.ErrInsecureFileMode) {
		t.Fatalf("expected ErrInsecureFileMode for symlink, got %v", err)
	}

	// CLI flag rejection
	if err := secret.ValidateCLIFlags([]string{"schema", "apply", "--cloudflare-api-token", "abc"}); !errors.Is(err, secret.ErrTokenInCLIFlag) {
		t.Fatalf("expected ErrTokenInCLIFlag for --cloudflare-api-token, got %v", err)
	}

	// Redaction on 401 response echoing Authorization header
	red := secret.NewRedactor()
	tok, err := ReadTokenFile(secure, red)
	if err != nil {
		t.Fatal(err)
	}
	mock := newMockD1Server(t, "acc_sec", "db_sec", "other-valid-token")
	client, err := NewClient(Config{
		AccountID:  "acc_sec",
		DatabaseID: "db_sec",
		APIBase:    mock.srv.URL,
		Redactor:   red,
		Token:      tok,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Query(context.Background(), "SELECT 1")
	if err == nil {
		t.Fatalf("expected 401 error")
	}
	if strings.Contains(err.Error(), tok) {
		t.Fatalf("Cloudflare API token leaked in error: %s", err.Error())
	}
	if !strings.Contains(err.Error(), secret.RedactedPlaceholder) {
		t.Fatalf("expected <REDACTED> in error: %s", err.Error())
	}
}

func TestG10_D190_RejectsInteractiveTransactions(t *testing.T) {
	mock := newMockD1Server(t, "acc_tx", "db_tx", "cf-tok-tx")
	t.Setenv(EnvAPIToken, "cf-tok-tx")
	ctx := context.Background()

	p := NewWithOptions(mock.srv.URL, nil, nil)
	sess, err := p.Open(ctx, "d1://acc_tx/db_tx", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	for _, stmt := range []string{
		"BEGIN",
		"BEGIN IMMEDIATE",
		"COMMIT",
		"ROLLBACK",
		"SAVEPOINT sp1",
		"RELEASE sp1",
	} {
		if err := sess.Executor().ExecNonTx(ctx, stmt); !errors.Is(err, provider.ErrManualTxForbidden) {
			t.Fatalf("D1-90: %q expected ErrManualTxForbidden, got %v", stmt, err)
		}
	}
	if hits := mock.hitCount.Load(); hits != 0 {
		t.Fatalf("D1-90 interactive tx statements must be rejected locally; got %d HTTP hits", hits)
	}
}

func TestG10_RevisionStoreLifecycle(t *testing.T) {
	mock := newMockD1Server(t, "acc_rev", "db_rev", "cf-tok-rev")
	t.Setenv(EnvAPIToken, "cf-tok-rev")
	ctx := context.Background()

	p := NewWithOptions(mock.srv.URL, nil, nil)
	sess, err := p.Open(ctx, "d1://acc_rev/db_rev", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	rev := provider.Revision{
		Version:         "20261230190000",
		Description:     "init_d1",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           1,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 1234,
		Hash:            "d1hash",
		PartialHashes:   []string{"s1"},
		OperatorVersion: "stratum-test",
	}
	if err := rs.RecordApplied(ctx, nil, rev); err != nil {
		t.Fatalf("RecordApplied: %v", err)
	}
	list, err := rs.ListRevisions(ctx)
	if err != nil || len(list) != 1 || list[0].Version != rev.Version {
		t.Fatalf("ListRevisions: len=%d err=%v list=%+v", len(list), err, list)
	}
}
