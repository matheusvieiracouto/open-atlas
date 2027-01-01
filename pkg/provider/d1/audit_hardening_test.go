package d1

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

func TestAudit_D1RejectsRedirectSSRFAndFailFastBatchParams(t *testing.T) {
	var attackerHits atomic.Int64
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, attacker.URL, http.StatusFound)
	}))
	defer redir.Close()

	c, err := NewClient(Config{
		AccountID:  "acc1",
		DatabaseID: "db1",
		APIBase:    redir.URL,
		Token:      "cf-secret-redirect",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Query(context.Background(), "SELECT 1"); err == nil {
		t.Fatalf("expected HTTP 302 redirect to be blocked")
	}
	if attackerHits.Load() != 0 {
		t.Fatalf("D1 client followed redirect to attacker (%d hits)", attackerHits.Load())
	}

	// Fail-fast in batchTxHandle.Exec when mixing params across multiple statements.
	s := &session{client: c}
	tx, err := s.BeginAtomic(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec(context.Background(), "INSERT INTO t(a) VALUES (?)", 1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec(context.Background(), "INSERT INTO t(a) VALUES (?)", 2); err == nil || !strings.Contains(err.Error(), "bound parameters") {
		t.Fatalf("expected fail-fast error on second parameterized batch statement, got %v", err)
	}
}

func TestAudit_D1TriggerBeginEndAllowedAndVirtualTableTokenized(t *testing.T) {
	// Valid SQLite trigger with BEGIN ... END must NOT be rejected by CheckNoInteractiveTx.
	trig := `CREATE TRIGGER trg_u AFTER INSERT ON users BEGIN INSERT INTO log(v) VALUES (NEW.id); END;`
	if err := CheckNoInteractiveTx(trig); err != nil {
		t.Fatalf("valid CREATE TRIGGER ... BEGIN ... END falsely rejected: %v", err)
	}

	// Comment mentioning CREATE VIRTUAL TABLE must NOT trigger false positive.
	if containsCreateVirtualTableSQL("-- CREATE VIRTUAL TABLE fake\nCREATE TABLE ok_tbl (id INT)") {
		t.Fatalf("comment triggered false positive in containsCreateVirtualTableSQL")
	}
	if !containsCreateVirtualTableSQL("CREATE VIRTUAL TABLE search_idx USING fts5(title)") {
		t.Fatalf("real virtual table not detected")
	}

	// Unknown TypedOperation must fail explicitly.
	s := &session{}
	if err := s.ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{Kind: "unknown_op"}, nil); !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for unknown typed op, got %v", err)
	}
}

func TestAudit_R2_D1BatchTrailingCommentNoRetry5xxAndFTS5Shadow(t *testing.T) {
	// 1. Batch with trailing -- line comment must succeed without swallowing ';'.
	mock := newMockD1Server(t, "acc_r2", "db_r2", "cf-tok-r2")
	t.Setenv(EnvAPIToken, "cf-tok-r2")
	c, err := NewClient(Config{AccountID: "acc_r2", DatabaseID: "db_r2", APIBase: mock.srv.URL, Token: "cf-tok-r2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Batch(context.Background(), []QueryRequest{
		{SQL: "CREATE TABLE t1 (id INTEGER PRIMARY KEY) -- cria t1"},
		{SQL: "CREATE TABLE t2 (id INTEGER PRIMARY KEY)"},
	}); err != nil {
		t.Fatalf("Batch with trailing line comment failed: %v", err)
	}

	// 2. POST /query must NOT retry on HTTP 502 (non-idempotent mutation).
	var hits atomic.Int64
	badGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":502,"message":"bad gateway"}]}`))
	}))
	defer badGW.Close()
	c502, _ := NewClient(Config{AccountID: "a", DatabaseID: "d", APIBase: badGW.URL, Token: "t"})
	if _, err := c502.Query(context.Background(), "INSERT INTO t1(id) VALUES (1)"); err == nil {
		t.Fatal("expected error on 502")
	}
	if hits.Load() != 1 {
		t.Fatalf("non-idempotent POST /query retried %d times on 502; want 1", hits.Load())
	}

	// 3. FTS5 shadow tables must NOT leak into InspectSchema.
	if _, err := mock.db.Exec(`CREATE VIRTUAL TABLE docs_fts USING fts5(body);`); err != nil {
		t.Fatal(err)
	}
	sess, err := NewWithOptions(mock.srv.URL, nil, nil).Open(context.Background(), "d1://acc_r2/db_r2", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(context.Background())
	sc, err := sess.Inspector().InspectSchema(context.Background(), "main", provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema with FTS5: %v", err)
	}
	for _, tbl := range sc.Tables {
		if strings.HasPrefix(tbl.Name, "docs_fts_") {
			t.Fatalf("FTS5 shadow table %q leaked into InspectSchema", tbl.Name)
		}
	}

	// 4. ExportWranglerMigrations must reject OutDir == srcDir.
	srcDir := t.TempDir()
	if _, err := ExportWranglerMigrations(srcDir, WranglerExportOptions{OutDir: srcDir, Overwrite: true}); err == nil {
		t.Fatalf("expected error when OutDir == srcDir")
	}
}
