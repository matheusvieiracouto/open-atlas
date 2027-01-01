package turso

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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/libsql"
	"stratum/pkg/secret"
)

type mockTursoServer struct {
	db          *sql.DB
	expectedJWT string
	mu          sync.Mutex
	streams     map[string]*sql.Conn
	batonSeq    atomic.Int64
	hits        atomic.Int64
	srv         *httptest.Server
}

func newMockTursoServer(t *testing.T, expectedJWT string) *mockTursoServer {
	t.Helper()
	dsn := fmt.Sprintf("file:mock_turso_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(4)
	m := &mockTursoServer{
		db:          db,
		expectedJWT: expectedJWT,
		streams:     make(map[string]*sql.Conn),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/pipeline", m.handlePipeline)
	m.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		m.srv.Close()
		m.mu.Lock()
		for _, c := range m.streams {
			_ = c.Close()
		}
		m.mu.Unlock()
		_ = m.db.Close()
	})
	return m
}

func (m *mockTursoServer) execOnConn(ctx context.Context, conn *sql.Conn, st libsql.Stmt) (*libsql.StmtResult, *libsql.HranaError) {
	goArgs := make([]any, 0, len(st.Args))
	for _, a := range st.Args {
		v, err := a.GoValue()
		if err != nil {
			return nil, &libsql.HranaError{Code: "ARG_ERROR", Message: err.Error()}
		}
		goArgs = append(goArgs, v)
	}
	upper := strings.ToUpper(strings.TrimSpace(st.SQL))
	wantsRows := st.WantRows == nil || *st.WantRows
	if wantsRows && (strings.HasPrefix(upper, "SELECT") || strings.HasPrefix(upper, "PRAGMA")) {
		rows, err := conn.QueryContext(ctx, st.SQL, goArgs...)
		if err != nil {
			return nil, &libsql.HranaError{Code: "SQL_ERROR", Message: err.Error()}
		}
		defer rows.Close()
		colNames, err := rows.Columns()
		if err != nil {
			return nil, &libsql.HranaError{Code: "SQL_ERROR", Message: err.Error()}
		}
		cols := make([]libsql.Col, len(colNames))
		for i, cn := range colNames {
			name := cn
			cols[i] = libsql.Col{Name: &name}
		}
		var outRows [][]libsql.Value
		for rows.Next() {
			dest := make([]any, len(colNames))
			ptrs := make([]any, len(colNames))
			for i := range dest {
				ptrs[i] = &dest[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return nil, &libsql.HranaError{Code: "SCAN_ERROR", Message: err.Error()}
			}
			rv := make([]libsql.Value, len(colNames))
			for i, dv := range dest {
				hv, err := libsql.ToHranaValue(dv)
				if err != nil {
					return nil, &libsql.HranaError{Code: "ENCODE_ERROR", Message: err.Error()}
				}
				rv[i] = hv
			}
			outRows = append(outRows, rv)
		}
		return &libsql.StmtResult{Cols: cols, Rows: outRows}, nil
	}
	res, err := conn.ExecContext(ctx, st.SQL, goArgs...)
	if err != nil {
		return nil, &libsql.HranaError{Code: "SQL_ERROR", Message: err.Error()}
	}
	aff, _ := res.RowsAffected()
	return &libsql.StmtResult{AffectedRowCount: uint64(aff)}, nil
}

func (m *mockTursoServer) handlePipeline(w http.ResponseWriter, r *http.Request) {
	m.hits.Add(1)
	if m.expectedJWT != "" {
		want := "Bearer " + m.expectedJWT
		if r.Header.Get("Authorization") != want {
			http.Error(w, "unauthorized token "+r.Header.Get("Authorization"), http.StatusUnauthorized)
			return
		}
	}
	var req libsql.PipelineReq
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var conn *sql.Conn
	var baton string
	m.mu.Lock()
	if req.Baton != nil && *req.Baton != "" {
		c, ok := m.streams[*req.Baton]
		if !ok {
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(libsql.PipelineResp{
				Results: []libsql.StreamResult{{
					Type:  "error",
					Error: &libsql.HranaError{Code: "BATON_EXPIRED", Message: "expired"},
				}},
			})
			return
		}
		conn = c
		baton = *req.Baton
	} else {
		c, err := m.db.Conn(r.Context())
		if err != nil {
			m.mu.Unlock()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		conn = c
		baton = fmt.Sprintf("tbaton-%d", m.batonSeq.Add(1))
		m.streams[baton] = conn
	}
	m.mu.Unlock()

	closed := false
	results := make([]libsql.StreamResult, 0, len(req.Requests))
	for _, sr := range req.Requests {
		switch sr.Type {
		case "execute":
			res, herr := m.execOnConn(r.Context(), conn, *sr.Stmt)
			if herr != nil {
				results = append(results, libsql.StreamResult{Type: "error", Error: herr})
			} else {
				results = append(results, libsql.StreamResult{
					Type:     "ok",
					Response: &libsql.StreamResponse{Type: "execute", Result: res},
				})
			}
		case "batch":
			br := &libsql.BatchResult{
				StepResults: make([]*libsql.StmtResult, len(sr.Batch.Steps)),
				StepErrors:  make([]*libsql.HranaError, len(sr.Batch.Steps)),
			}
			failed := false
			for i, step := range sr.Batch.Steps {
				if failed && step.Condition != nil && step.Condition.Type == "ok" {
					continue
				}
				res, herr := m.execOnConn(r.Context(), conn, step.Stmt)
				if herr != nil {
					br.StepErrors[i] = herr
					failed = true
				} else {
					br.StepResults[i] = res
				}
			}
			results = append(results, libsql.StreamResult{
				Type:     "ok",
				Response: &libsql.StreamResponse{Type: "batch", Batch: br},
			})
		case "close":
			closed = true
			results = append(results, libsql.StreamResult{
				Type:     "ok",
				Response: &libsql.StreamResponse{Type: "close"},
			})
		}
	}

	var outBaton *string
	if closed {
		m.mu.Lock()
		delete(m.streams, baton)
		m.mu.Unlock()
		_ = conn.Close()
	} else {
		b := baton
		outBaton = &b
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(libsql.PipelineResp{Baton: outBaton, Results: results})
}

type fakeSyncClient struct {
	connected bool
	pullErr   error
	pushErr   error
	pulls     atomic.Int64
	pushes    atomic.Int64
}

func (f *fakeSyncClient) IsConnected(ctx context.Context) bool { return f.connected }
func (f *fakeSyncClient) Pull(ctx context.Context) error {
	f.pulls.Add(1)
	return f.pullErr
}
func (f *fakeSyncClient) Push(ctx context.Context) error {
	f.pushes.Add(1)
	return f.pushErr
}

func TestG11_TUR01_ProviderDistinctFromLibSQL(t *testing.T) {
	p := New()
	if p.Name() != "turso" || p.Dialect() != "sqlite" {
		t.Fatalf("unexpected provider name/dialect: %s / %s", p.Name(), p.Dialect())
	}
	// ParseDSN must accept turso:// and reject libsql:// and d1://
	if _, err := ParseDSN("libsql://db.turso.io"); err == nil {
		t.Fatalf("TRS-01: turso.ParseDSN must reject libsql://")
	}
	if _, err := ParseDSN("d1://acc/db"); err == nil {
		t.Fatalf("TRS-01: turso.ParseDSN must reject d1://")
	}
	mock := newMockTursoServer(t, "")
	host := strings.TrimPrefix(mock.srv.URL, "http://")
	sess, err := p.Open(context.Background(), "turso://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open turso: %v", err)
	}
	defer sess.Close(context.Background())

	id, err := sess.Identity(context.Background())
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	if id.Engine != EngineName || id.Engine == "libsql" || id.Transport != "turso-http" {
		t.Fatalf("TRS-01: expected Engine=%q Transport=turso-http, got %+v", EngineName, id)
	}
}

func TestG11_TUR02_ZeroCGOTransportAndRejectsGoLibSQL(t *testing.T) {
	for _, bad := range []string{
		"turso://db.turso.io?embedded_replica=true",
		"turso://db.turso.io?local_replica=/tmp/r.db",
		"go-libsql://local.db",
	} {
		if _, err := ParseDSN(bad); !errors.Is(err, provider.ErrUnsupportedObject) {
			t.Fatalf("TRS-02: ParseDSN(%q) expected ErrUnsupportedObject, got %v", bad, err)
		}
	}

	mock := newMockTursoServer(t, "turso-jwt-02")
	t.Setenv(EnvAuthTokenTurso, "turso-jwt-02")
	host := strings.TrimPrefix(mock.srv.URL, "http://")

	sess, err := New().Open(context.Background(), "turso://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(context.Background())

	tx, err := sess.Executor().BeginAtomic(context.Background())
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	if err := tx.Exec(context.Background(), `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec(context.Background(), `INSERT INTO t(id, v) VALUES (1, 'ok')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

func TestG11_TUR03_CapabilitiesInspectDiffAndApply(t *testing.T) {
	mock := newMockTursoServer(t, "")
	host := strings.TrimPrefix(mock.srv.URL, "http://")
	ctx := context.Background()

	p := New()
	sess, err := p.Open(ctx, "turso://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, `CREATE UNIQUE INDEX idx_users_email ON users(email)`); err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, `CREATE VIEW v_users AS SELECT id, email FROM users`); err != nil {
		t.Fatal(err)
	}

	realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm: %v", err)
	}
	if len(realm.Schemas) != 1 || len(realm.Schemas[0].Tables) != 1 || len(realm.Schemas[0].Views) != 1 {
		t.Fatalf("unexpected inspected schema: %+v", realm.Schemas)
	}

	// Self-diff produces zero operations.
	pl, err := diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   realm,
		ToState:     realm,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan: %v", err)
	}
	for _, g := range pl.Groups {
		if len(g.Operations) != 0 {
			t.Fatalf("expected 0 ops on self-diff, got %d", len(g.Operations))
		}
	}

	// Remote lease lock & RevisionStore work end-to-end.
	unlock, err := sess.Locker().Acquire(ctx, "turso_mig", 0)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := unlock(ctx); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
}

func TestG11_TUR04_SyncCDCPullMandatoryAndOfflineBlocked(t *testing.T) {
	mock := newMockTursoServer(t, "")
	host := strings.TrimPrefix(mock.srv.URL, "http://")
	ctx := context.Background()

	// 1. Offline replica must block BEFORE touching server.
	offlineSync := &fakeSyncClient{connected: false}
	pOff := NewWithOptions(nil, nil, nil, 0, offlineSync)
	sOff, err := pOff.Open(ctx, "turso://"+host+"?tls=0&sync=true", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sOff.Close(ctx)

	if _, err := sOff.Inspector().InspectSchema(ctx, "main", provider.InspectOptions{}); !errors.Is(err, provider.ErrDevGuardBlocked) || !errors.Is(err, ErrSyncOffline) {
		t.Fatalf("TRS-04 offline inspect expected ErrDevGuardBlocked+ErrSyncOffline, got %v", err)
	}
	if _, err := sOff.Executor().BeginAtomic(ctx); !errors.Is(err, provider.ErrDevGuardBlocked) {
		t.Fatalf("TRS-04 offline BeginAtomic expected ErrDevGuardBlocked, got %v", err)
	}
	if mock.hits.Load() != 0 {
		t.Fatalf("offline sync replica must not hit server; hits=%d", mock.hits.Load())
	}

	// 2. Failing Pull() must abort BEFORE touching server.
	failPull := &fakeSyncClient{connected: true, pullErr: errors.New("network pull timeout")}
	pFail := NewWithOptions(nil, nil, nil, 0, failPull)
	sFail, err := pFail.Open(ctx, "turso://"+host+"?tls=0&sync=true", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sFail.Close(ctx)
	if err := sFail.Executor().ExecNonTx(ctx, `CREATE TABLE x (id INT)`); !errors.Is(err, provider.ErrDevGuardBlocked) {
		t.Fatalf("TRS-04 failed pull expected ErrDevGuardBlocked, got %v", err)
	}
	if mock.hits.Load() != 0 {
		t.Fatalf("failed sync pull must not hit server; hits=%d", mock.hits.Load())
	}

	// 3. Connected healthy SyncClient runs Pull before inspect/tx and Push after commit.
	okSync := &fakeSyncClient{connected: true}
	pOK := NewWithOptions(nil, nil, nil, 0, okSync)
	sOK, err := pOK.Open(ctx, "turso://"+host+"?tls=0&sync=true", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sOK.Close(ctx)

	if _, err := sOK.Inspector().InspectSchema(ctx, "main", provider.InspectOptions{}); err != nil {
		t.Fatalf("InspectSchema synced: %v", err)
	}
	tx, err := sOK.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec(ctx, `CREATE TABLE synced_tbl (id INT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if okSync.pulls.Load() < 2 || okSync.pushes.Load() != 1 {
		t.Fatalf("expected >=2 pulls and 1 push, got pulls=%d pushes=%d", okSync.pulls.Load(), okSync.pushes.Load())
	}
}

func TestG11_TUR05_TokenEnvFile0600AndRedaction(t *testing.T) {
	for _, bad := range []string{
		"turso://db.turso.io?authToken=leak",
		"turso://db.turso.io?token=leak",
		"turso://user" + ":pass@db.turso.io",
	} {
		if _, err := ParseDSN(bad); !errors.Is(err, provider.ErrSecretInCLIFlag) {
			t.Fatalf("TRS-05 ParseDSN(%q) expected ErrSecretInCLIFlag, got %v", bad, err)
		}
	}

	dir := t.TempDir()
	insecure := filepath.Join(dir, "turso_644.tok")
	_ = os.WriteFile(insecure, []byte("tok-644\n"), 0o644)
	if _, err := ReadTokenFile(insecure, nil); !errors.Is(err, secret.ErrInsecureFileMode) {
		t.Fatalf("expected ErrInsecureFileMode for 0644 file, got %v", err)
	}

	secure := filepath.Join(dir, "turso_600.tok")
	_ = os.WriteFile(secure, []byte("my-turso-secret-600\n"), 0o600)
	t.Setenv(EnvAuthTokenPrimary, "")
	t.Setenv(EnvAuthTokenTurso, "")
	t.Setenv(EnvAPIToken, "")
	t.Setenv(EnvAuthTokenFile, secure)

	red := secret.NewRedactor()
	tok, err := ResolveToken(red)
	if err != nil || tok != "my-turso-secret-600" {
		t.Fatalf("ResolveToken from 0600 file: tok=%q err=%v", tok, err)
	}

	// Verify 401 error redacts token.
	mock := newMockTursoServer(t, "different-valid-jwt")
	host := strings.TrimPrefix(mock.srv.URL, "http://")
	p := NewWithOptions(nil, nil, red, 0, nil)
	sess, err := p.Open(context.Background(), "turso://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(context.Background())

	err = sess.Executor().ExecNonTx(context.Background(), "SELECT 1")
	if err == nil {
		t.Fatal("expected 401 error")
	}
	if strings.Contains(err.Error(), tok) {
		t.Fatalf("Turso token leaked in error: %s", err.Error())
	}
	if !strings.Contains(err.Error(), secret.RedactedPlaceholder) {
		t.Fatalf("expected <REDACTED> in error: %s", err.Error())
	}
}

func TestG11_TUR06_PITRChecklistAndNilBackupProvider(t *testing.T) {
	mock := newMockTursoServer(t, "")
	host := strings.TrimPrefix(mock.srv.URL, "http://")
	sess, err := New().Open(context.Background(), "turso://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(context.Background())

	if sess.BackupProvider() != nil {
		t.Fatalf("turso must return nil BackupProvider (uses external Turso PITR)")
	}
	cl := PITRChecklist("prod-turso", "2026-12-31T00:00:00Z")
	if !strings.Contains(cl, "--from-db prod-turso") || !strings.Contains(cl, "--timestamp 2026-12-31T00:00:00Z") {
		t.Fatalf("PITRChecklist missing required flags: %s", cl)
	}
	fallback := PITRChecklist("", "")
	if !strings.Contains(fallback, "<db-name>") || !strings.Contains(fallback, "<YYYY-MM-DDTHH:MM:SSZ>") {
		t.Fatalf("PITRChecklist fallback placeholders missing: %s", fallback)
	}
}
