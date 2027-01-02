package libsql

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"stratum/pkg/schema"
	"stratum/pkg/secret"
)

// mockHranaServer emulates a real libSQL/sqld Hrana v2 server (both HTTP /v2/pipeline
// and RFC 6455 WebSocket) backed by an in-memory modernc.org/sqlite database.
type mockHranaServer struct {
	t           *testing.T
	db          *sql.DB
	expectedJWT string
	mu          sync.Mutex
	streams     map[string]*sql.Conn
	wsStreams   map[int32]*sql.Conn
	batonSeq    atomic.Int64
	httpSrv     *httptest.Server
}

func newMockHranaServer(t *testing.T, expectedJWT string) *mockHranaServer {
	t.Helper()
	dsn := fmt.Sprintf("file:mock_libsql_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(4)
	m := &mockHranaServer{
		t:           t,
		db:          db,
		expectedJWT: expectedJWT,
		streams:     make(map[string]*sql.Conn),
		wsStreams:   make(map[int32]*sql.Conn),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/pipeline", m.handleHTTPPipeline)
	mux.HandleFunc("/", m.handleWS)
	m.httpSrv = httptest.NewServer(mux)
	t.Cleanup(func() {
		m.httpSrv.Close()
		m.mu.Lock()
		for _, c := range m.streams {
			_ = c.Close()
		}
		for _, c := range m.wsStreams {
			_ = c.Close()
		}
		m.mu.Unlock()
		_ = m.db.Close()
	})
	return m
}

func (m *mockHranaServer) execOnConn(ctx context.Context, conn *sql.Conn, st Stmt) (*StmtResult, *HranaError) {
	goArgs := make([]any, 0, len(st.Args))
	for _, a := range st.Args {
		v, err := a.GoValue()
		if err != nil {
			return nil, &HranaError{Code: "ARG_ERROR", Message: err.Error()}
		}
		goArgs = append(goArgs, v)
	}

	upper := strings.ToUpper(strings.TrimSpace(st.SQL))
	wantsRows := st.WantRows == nil || *st.WantRows
	if wantsRows && (strings.HasPrefix(upper, "SELECT") || strings.HasPrefix(upper, "PRAGMA") || strings.Contains(upper, "RETURNING")) {
		rows, err := conn.QueryContext(ctx, st.SQL, goArgs...)
		if err != nil {
			return nil, &HranaError{Code: "SQL_ERROR", Message: err.Error()}
		}
		defer rows.Close()
		colNames, err := rows.Columns()
		if err != nil {
			return nil, &HranaError{Code: "SQL_ERROR", Message: err.Error()}
		}
		cols := make([]Col, len(colNames))
		for i, cn := range colNames {
			name := cn
			cols[i] = Col{Name: &name}
		}
		var outRows [][]Value
		for rows.Next() {
			dest := make([]any, len(colNames))
			ptrs := make([]any, len(colNames))
			for i := range dest {
				ptrs[i] = &dest[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return nil, &HranaError{Code: "SCAN_ERROR", Message: err.Error()}
			}
			rowVals := make([]Value, len(colNames))
			for i, dv := range dest {
				hv, err := ToHranaValue(dv)
				if err != nil {
					return nil, &HranaError{Code: "ENCODE_ERROR", Message: err.Error()}
				}
				rowVals[i] = hv
			}
			outRows = append(outRows, rowVals)
		}
		if err := rows.Err(); err != nil {
			return nil, &HranaError{Code: "SQL_ERROR", Message: err.Error()}
		}
		return &StmtResult{Cols: cols, Rows: outRows}, nil
	}

	res, err := conn.ExecContext(ctx, st.SQL, goArgs...)
	if err != nil {
		return nil, &HranaError{Code: "SQL_ERROR", Message: err.Error()}
	}
	aff, _ := res.RowsAffected()
	lid, _ := res.LastInsertId()
	lidStr := fmt.Sprintf("%d", lid)
	return &StmtResult{
		AffectedRowCount: uint64(aff),
		LastInsertRowID:  &lidStr,
	}, nil
}

func (m *mockHranaServer) execBatchOnConn(ctx context.Context, conn *sql.Conn, b Batch) *BatchResult {
	br := &BatchResult{
		StepResults: make([]*StmtResult, len(b.Steps)),
		StepErrors:  make([]*HranaError, len(b.Steps)),
	}
	var evalCond func(c *BatchCond, cur int) bool
	evalCond = func(c *BatchCond, cur int) bool {
		if c == nil {
			return true
		}
		switch c.Type {
		case "ok":
			if c.Step == nil {
				return false
			}
			idx := int(*c.Step)
			return idx >= 0 && idx < cur && br.StepResults[idx] != nil && br.StepErrors[idx] == nil
		case "not":
			return !evalCond(c.Cond, cur)
		case "and":
			for i := range c.Conds {
				if !evalCond(&c.Conds[i], cur) {
					return false
				}
			}
			return true
		case "or":
			for i := range c.Conds {
				if evalCond(&c.Conds[i], cur) {
					return true
				}
			}
			return false
		default:
			return true
		}
	}
	for i, step := range b.Steps {
		if !evalCond(step.Condition, i) {
			continue
		}
		sr, herr := m.execOnConn(ctx, conn, step.Stmt)
		br.StepResults[i] = sr
		br.StepErrors[i] = herr
	}
	return br
}

func (m *mockHranaServer) handleHTTPPipeline(w http.ResponseWriter, r *http.Request) {
	if m.expectedJWT != "" {
		want := "Bearer " + m.expectedJWT
		if r.Header.Get("Authorization") != want {
			http.Error(w, "unauthorized: invalid token "+r.Header.Get("Authorization"), http.StatusUnauthorized)
			return
		}
	}
	var req PipelineReq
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
			_ = json.NewEncoder(w).Encode(PipelineResp{
				Results: []StreamResult{{
					Type:  "error",
					Error: &HranaError{Code: "BATON_EXPIRED", Message: "stream baton expired"},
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
		baton = fmt.Sprintf("baton-%d", m.batonSeq.Add(1))
		m.streams[baton] = conn
	}
	m.mu.Unlock()

	closed := false
	results := make([]StreamResult, 0, len(req.Requests))
	for _, sr := range req.Requests {
		switch sr.Type {
		case "execute":
			res, herr := m.execOnConn(r.Context(), conn, *sr.Stmt)
			if herr != nil {
				results = append(results, StreamResult{Type: "error", Error: herr})
			} else {
				results = append(results, StreamResult{
					Type:     "ok",
					Response: &StreamResponse{Type: "execute", Result: res},
				})
			}
		case "batch":
			br := m.execBatchOnConn(r.Context(), conn, *sr.Batch)
			results = append(results, StreamResult{
				Type:     "ok",
				Response: &StreamResponse{Type: "batch", Batch: br},
			})
		case "close":
			closed = true
			results = append(results, StreamResult{
				Type:     "ok",
				Response: &StreamResponse{Type: "close"},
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
	_ = json.NewEncoder(w).Encode(PipelineResp{
		Baton:   outBaton,
		Results: results,
	})
}

func (m *mockHranaServer) handleWS(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.NotFound(w, r)
		return
	}
	wsKey := r.Header.Get("Sec-WebSocket-Key")
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()

	accept := computeWSAccept(wsKey)
	fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\nSec-WebSocket-Protocol: hrana2\r\n\r\n", accept)
	_ = rw.Flush()

	readClientFrame := func() (byte, []byte, error) {
		var hdr [2]byte
		if _, err := io.ReadFull(rw.Reader, hdr[:]); err != nil {
			return 0, nil, err
		}
		opcode := hdr[0] & 0x0f
		masked := hdr[1]&0x80 != 0
		if !masked {
			return 0, nil, fmt.Errorf("RFC 6455 violation: client frame must be masked")
		}
		plen := uint64(hdr[1] & 0x7f)
		if plen == 126 {
			var ext [2]byte
			if _, err := io.ReadFull(rw.Reader, ext[:]); err != nil {
				return 0, nil, err
			}
			plen = uint64(binary.BigEndian.Uint16(ext[:]))
		} else if plen == 127 {
			var ext [8]byte
			if _, err := io.ReadFull(rw.Reader, ext[:]); err != nil {
				return 0, nil, err
			}
			plen = binary.BigEndian.Uint64(ext[:])
		}
		var maskKey [4]byte
		if _, err := io.ReadFull(rw.Reader, maskKey[:]); err != nil {
			return 0, nil, err
		}
		payload := make([]byte, plen)
		if _, err := io.ReadFull(rw.Reader, payload); err != nil {
			return 0, nil, err
		}
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
		return opcode, payload, nil
	}

	writeServerJSON := func(v any) error {
		b, _ := json.Marshal(v)
		var hdr [10]byte
		hdr[0] = 0x81 // FIN + text
		idx := 2
		n := len(b)
		if n <= 125 {
			hdr[1] = byte(n)
		} else if n <= 65535 {
			hdr[1] = 126
			binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
			idx = 4
		} else {
			hdr[1] = 127
			binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
			idx = 10
		}
		if _, err := rw.Write(hdr[:idx]); err != nil {
			return err
		}
		if _, err := rw.Write(b); err != nil {
			return err
		}
		return rw.Flush()
	}

	_ = bufio.NewReader(rw.Reader) // keep import clear if needed
	for {
		op, payload, err := readClientFrame()
		if err != nil || op == 0x8 {
			return
		}
		if op == 0x9 { // Ping
			_, _ = rw.Write([]byte{0x8A, byte(len(payload))})
			_, _ = rw.Write(payload)
			_ = rw.Flush()
			continue
		}
		var msg wsClientMsg
		dec := json.NewDecoder(strings.NewReader(string(payload)))
		dec.UseNumber()
		if err := dec.Decode(&msg); err != nil {
			return
		}
		switch msg.Type {
		case "hello":
			if m.expectedJWT != "" {
				if msg.JWT == nil || *msg.JWT != m.expectedJWT {
					_ = writeServerJSON(wsServerMsg{
						Type:  "hello_error",
						Error: &HranaError{Code: "UNAUTHORIZED", Message: "bad jwt"},
					})
					return
				}
			}
			_ = writeServerJSON(wsServerMsg{Type: "hello_ok"})
		case "request":
			req := msg.Request
			switch req.Type {
			case "open_stream":
				c, cErr := m.db.Conn(context.Background())
				if cErr != nil {
					_ = writeServerJSON(wsServerMsg{Type: "response_error", RequestID: msg.RequestID, Error: &HranaError{Message: cErr.Error()}})
					continue
				}
				m.mu.Lock()
				m.wsStreams[req.StreamID] = c
				m.mu.Unlock()
				_ = writeServerJSON(wsServerMsg{Type: "response_ok", RequestID: msg.RequestID, Response: &wsResponse{Type: "open_stream"}})
			case "close_stream":
				m.mu.Lock()
				if c, ok := m.wsStreams[req.StreamID]; ok {
					_ = c.Close()
					delete(m.wsStreams, req.StreamID)
				}
				m.mu.Unlock()
				_ = writeServerJSON(wsServerMsg{Type: "response_ok", RequestID: msg.RequestID, Response: &wsResponse{Type: "close_stream"}})
			case "execute":
				m.mu.Lock()
				c := m.wsStreams[req.StreamID]
				m.mu.Unlock()
				res, herr := m.execOnConn(context.Background(), c, *req.Stmt)
				if herr != nil {
					_ = writeServerJSON(wsServerMsg{Type: "response_error", RequestID: msg.RequestID, Error: herr})
				} else {
					_ = writeServerJSON(wsServerMsg{Type: "response_ok", RequestID: msg.RequestID, Response: &wsResponse{Type: "execute", Result: res}})
				}
			case "batch":
				m.mu.Lock()
				c := m.wsStreams[req.StreamID]
				m.mu.Unlock()
				br := m.execBatchOnConn(context.Background(), c, *req.Batch)
				_ = writeServerJSON(wsServerMsg{Type: "response_ok", RequestID: msg.RequestID, Response: &wsResponse{Type: "batch", BatchResult: br}})
			}
		}
	}
}

func TestG9_LIB01_HTTPAndWSTransportZeroCGO(t *testing.T) {
	srv := newMockHranaServer(t, "libsql-jwt-secret-01")
	t.Setenv(EnvAuthTokenPrimary, "libsql-jwt-secret-01")

	ctx := context.Background()
	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")

	// 1. Hrana HTTP transport via libsql://host?tls=0
	p := New()
	sessHTTP, err := p.Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open HTTP: %v", err)
	}
	defer sessHTTP.Close(ctx)

	id, err := sessHTTP.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity HTTP: %v", err)
	}
	if id.Engine != "libsql" || id.Dialect != "sqlite" || id.Transport != string(TransportHTTP) {
		t.Fatalf("unexpected HTTP identity: %+v", id)
	}
	// Verify 64-bit integer precision (> 2^53) over Hrana decimal string encoding.
	bigInt := int64(9007199254740993)
	if err := sessHTTP.Executor().ExecNonTx(ctx, "CREATE TABLE nums (v INTEGER PRIMARY KEY)"); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := sessHTTP.Executor().ExecNonTx(ctx, "INSERT INTO nums (v) VALUES (?)", bigInt); err != nil {
		t.Fatalf("insert bigint: %v", err)
	}

	// 2. Pure-Go RFC 6455 WebSocket transport via libsql://host?tls=0&transport=ws
	sessWS, err := p.Open(ctx, "libsql://"+host+"?tls=0&transport=ws", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open WS: %v", err)
	}
	defer sessWS.Close(ctx)

	idWS, err := sessWS.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity WS: %v", err)
	}
	if idWS.Transport != string(TransportWS) || !idWS.Capabilities.PersistentConnection {
		t.Fatalf("unexpected WS identity: %+v", idWS)
	}
	tx, err := sessWS.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic WS: %v", err)
	}
	var got int64
	if err := tx.QueryRow(ctx, "SELECT v FROM nums LIMIT 1").Scan(&got); err != nil {
		t.Fatalf("QueryRow WS: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit WS: %v", err)
	}
	if got != bigInt {
		t.Fatalf("int64 precision lost over Hrana: got %d want %d", got, bigInt)
	}
}

func TestG9_LIB02ABCD_InspectAndDiffTablesIndexesViewsTriggers(t *testing.T) {
	srv := newMockHranaServer(t, "")
	ctx := context.Background()
	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")

	p := New()
	sess, err := p.Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	// Populate tables (LIB-02A), indexes (LIB-02B), views (LIB-02C), triggers (LIB-02D),
	// plus internal tables that must be filtered out.
	ddls := []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL, active INTEGER DEFAULT 1)`,
		`CREATE UNIQUE INDEX idx_users_email ON users(email)`,
		`CREATE VIEW active_users AS SELECT id, email FROM users WHERE active = 1`,
		`CREATE TABLE audit_log (id INTEGER PRIMARY KEY, msg TEXT NOT NULL)`,
		`CREATE TRIGGER trg_users_insert AFTER INSERT ON users BEGIN INSERT INTO audit_log(msg) VALUES (NEW.email); END`,
	}
	for _, ddl := range ddls {
		if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
			t.Fatalf("exec ddl %q: %v", ddl, err)
		}
	}
	// Ensure internal revision + lock tables exist and are filtered out of inspection.
	if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	unlock, err := sess.Locker().Acquire(ctx, "inspect_test", 0)
	if err != nil {
		t.Fatalf("Acquire lock: %v", err)
	}
	defer unlock(ctx)

	realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectRealm: %v", err)
	}
	if len(realm.Schemas) != 1 {
		t.Fatalf("expected 1 schema, got %d", len(realm.Schemas))
	}
	sc := realm.Schemas[0]
	if len(sc.Tables) != 2 {
		t.Fatalf("expected 2 user tables (users, audit_log), got %d", len(sc.Tables))
	}
	var usersTbl *schema.Table
	for _, tbl := range sc.Tables {
		if tbl.Name == "users" {
			usersTbl = tbl
		}
		if tbl.Name == LockTableName || tbl.Name == "atlas_schema_revisions" {
			t.Fatalf("internal table %q leaked into InspectSchema", tbl.Name)
		}
	}
	if usersTbl == nil || len(usersTbl.Indexes) != 1 || usersTbl.Indexes[0].Name != "idx_users_email" {
		t.Fatalf("LIB-02B: expected idx_users_email on users, got %+v", usersTbl)
	}
	if len(sc.Views) != 1 || sc.Views[0].Name != "active_users" {
		t.Fatalf("LIB-02C: expected active_users view, got %+v", sc.Views)
	}
	if len(usersTbl.Triggers) != 1 || usersTbl.Triggers[0].Name != "trg_users_insert" {
		t.Fatalf("LIB-02D: expected trg_users_insert trigger, got %+v", usersTbl.Triggers)
	}

	// Self-diff must produce zero changes (idempotent).
	eng := diff.NewEngine()
	pl, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   realm,
		ToState:     realm,
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan self-diff: %v", err)
	}
	totalOps := 0
	for _, g := range pl.Groups {
		totalOps += len(g.Operations)
	}
	if totalOps != 0 {
		t.Fatalf("expected 0 operations on self-diff, got %d", totalOps)
	}
}

func TestG9_LIB03_InteractiveTxAndAtomicBatch(t *testing.T) {
	srv := newMockHranaServer(t, "")
	ctx := context.Background()
	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")

	p := New()
	sess, err := p.Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE accounts (id INTEGER PRIMARY KEY, bal INTEGER NOT NULL CHECK(bal >= 0))`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	// Interactive tx rollback must not persist changes.
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	if err := tx.Exec(ctx, `INSERT INTO accounts(id, bal) VALUES (1, 100)`); err != nil {
		t.Fatalf("tx exec: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("tx rollback: %v", err)
	}

	// Verify count is 0.
	tx2, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic 2: %v", err)
	}
	var cnt int
	if err := tx2.QueryRow(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&cnt); err != nil {
		t.Fatalf("query count: %v", err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("commit 2: %v", err)
	}
	if cnt != 0 {
		t.Fatalf("expected 0 rows after rollback, got %d", cnt)
	}

	// Atomic batch execution (LIB-03).
	ls := sess.(*session)
	if _, err := ls.ExecBatchAtomic(ctx, []string{
		`INSERT INTO accounts(id, bal) VALUES (1, 100)`,
		`INSERT INTO accounts(id, bal) VALUES (2, 200)`,
	}); err != nil {
		t.Fatalf("ExecBatchAtomic: %v", err)
	}

	// Failing batch step must stop subsequent steps via condition {"type":"ok","step":i-1}.
	_, err = ls.ExecBatchAtomic(ctx, []string{
		`INSERT INTO accounts(id, bal) VALUES (3, -5)`, // CHECK constraint fails
		`INSERT INTO accounts(id, bal) VALUES (4, 400)`,
	})
	if !errors.Is(err, provider.ErrDefiniteDBReject) {
		t.Fatalf("expected ErrDefiniteDBReject on failing batch step, got %v", err)
	}
}

func TestG9_LIB04_RemoteLeaseLockTTLAndContention(t *testing.T) {
	srv := newMockHranaServer(t, "")
	ctx := context.Background()
	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")

	// Short lease TTL to test automatic expiration takeover.
	p1 := NewWithOptions(nil, nil, nil, 150*time.Millisecond)
	p2 := NewWithOptions(nil, nil, nil, 150*time.Millisecond)

	s1, err := p1.Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open s1: %v", err)
	}
	defer s1.Close(ctx)
	s2, err := p2.Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open s2: %v", err)
	}
	defer s2.Close(ctx)

	// Negative timeout must error per provider contract.
	if _, err := s1.Locker().Acquire(ctx, "mig", -1*time.Second); err == nil {
		t.Fatalf("expected error on negative lock timeout")
	}

	ctx1, cancel1 := context.WithCancel(ctx)
	defer cancel1()
	unlock1, err := s1.Locker().Acquire(ctx1, "mig", 0)
	if err != nil {
		t.Fatalf("s1 acquire: %v", err)
	}

	// While lease is active, heartbeat renews it past the initial 150ms TTL so s2 cannot steal it.
	time.Sleep(220 * time.Millisecond)
	if _, err := s2.Locker().Acquire(ctx, "mig", 0); err == nil {
		t.Fatalf("expected s2 immediate acquire to fail while s1 heartbeat keeps lease alive")
	}

	// Simulate s1 crashing/aborting (stops heartbeat without calling unlock), then wait for TTL to expire.
	cancel1()
	time.Sleep(220 * time.Millisecond)
	unlock2, err := s2.Locker().Acquire(ctx, "mig", 0)
	if err != nil {
		t.Fatalf("s2 acquire after TTL expiry failed: %v", err)
	}
	// s1 unlocking after losing lease must NOT delete s2's lock (owner_id check).
	if err := unlock1(ctx); err != nil {
		t.Fatalf("s1 stale unlock: %v", err)
	}
	// Confirm s2 still holds lock (s1 cannot acquire immediately).
	if _, err := s1.Locker().Acquire(ctx, "mig", 0); err == nil {
		t.Fatalf("s1 stale unlock improperly released s2's active lease")
	}
	if err := unlock2(ctx); err != nil {
		t.Fatalf("s2 unlock: %v", err)
	}
}

func TestG9_LIB05_TokenSecurity0600AndRedaction(t *testing.T) {
	// 1. URL with ?authToken= or ?jwt= must be rejected.
	for _, bad := range []string{
		"libsql://db.turso.io?authToken=topsecret",
		"libsql://db.turso.io?jwt=topsecret",
		"libsql://user" + ":pass@db.turso.io",
	} {
		if _, err := ParseDSN(bad); !errors.Is(err, provider.ErrSecretInCLIFlag) {
			t.Fatalf("ParseDSN(%q) expected ErrSecretInCLIFlag, got %v", bad, err)
		}
	}

	// 2. File with 0644 permissions must be rejected with secret.ErrInsecureFileMode.
	dir := t.TempDir()
	insecurePath := filepath.Join(dir, "insecure.tok")
	if err := os.WriteFile(insecurePath, []byte("my-file-token\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTokenFile(insecurePath, nil); !errors.Is(err, secret.ErrInsecureFileMode) {
		t.Fatalf("expected ErrInsecureFileMode for 0644 file, got %v", err)
	}

	// 3. Symlink to 0600 file must be rejected via O_NOFOLLOW.
	securePath := filepath.Join(dir, "secure.tok")
	if err := os.WriteFile(securePath, []byte("my-secure-libsql-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	symPath := filepath.Join(dir, "sym.tok")
	if err := os.Symlink(securePath, symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTokenFile(symPath, nil); !errors.Is(err, secret.ErrInsecureFileMode) {
		t.Fatalf("expected ErrInsecureFileMode for symlink token file, got %v", err)
	}

	// 4. Valid 0600 file resolves and redacts token in HTTP errors.
	red := secret.NewRedactor()
	tok, err := ReadTokenFile(securePath, red)
	if err != nil || tok != "my-secure-libsql-token" {
		t.Fatalf("ReadTokenFile valid: tok=%q err=%v", tok, err)
	}

	srv := newMockHranaServer(t, "different-expected-token")
	hc := NewHTTPClient(srv.httpSrv.URL, tok, nil, red)
	_, err = hc.Execute(context.Background(), "SELECT 1")
	if err == nil {
		t.Fatalf("expected 401 error")
	}
	if strings.Contains(err.Error(), tok) {
		t.Fatalf("token leaked in error message: %s", err.Error())
	}
	if !strings.Contains(err.Error(), secret.RedactedPlaceholder) {
		t.Fatalf("expected redacted placeholder in error: %s", err.Error())
	}
}

func TestG9_LIB06_PITRChecklistAndNoLocalBackup(t *testing.T) {
	srv := newMockHranaServer(t, "")
	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")
	sess, err := New().Open(context.Background(), "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(context.Background())

	if sess.BackupProvider() != nil {
		t.Fatalf("libSQL must return nil BackupProvider (uses external Turso PITR)")
	}
	cl := PITRChecklist("prod-db", "2026-12-30T18:00:00Z")
	if !strings.Contains(cl, "--from-db prod-db") || !strings.Contains(cl, "--timestamp 2026-12-30T18:00:00Z") {
		t.Fatalf("PITRChecklist missing required flags: %s", cl)
	}
}

func TestG9_LIB90_RejectsEmbeddedReplicasAndGoLibSQL(t *testing.T) {
	for _, raw := range []string{
		"libsql://db.turso.io?sync_url=file:local.db",
		"libsql://db.turso.io?embedded_replica=true",
		"libsql://db.turso.io?local_replica=/tmp/r.db",
		"go-libsql://local.db",
	} {
		_, err := ParseDSN(raw)
		if !errors.Is(err, provider.ErrUnsupportedObject) {
			t.Fatalf("LIB-90: ParseDSN(%q) expected ErrUnsupportedObject, got %v", raw, err)
		}
	}
}

func TestG9_RevisionStoreLifecycle(t *testing.T) {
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
	rev := provider.Revision{
		Version:         "20261230180000",
		Description:     "init",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           1,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 4200,
		Hash:            "h1",
		PartialHashes:   []string{"p1"},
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
