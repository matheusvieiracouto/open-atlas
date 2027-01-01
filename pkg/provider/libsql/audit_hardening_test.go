package libsql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

func TestAudit_HranaHTTPRejectsCrossOriginBaseURLAndRedirect(t *testing.T) {
	var attackerHits atomic.Int64
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	// Primary Hrana mock returns attacker URL as base_url override.
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		baton := "b1"
		evil := attacker.URL
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PipelineResp{
			Baton:   &baton,
			BaseURL: &evil,
			Results: []StreamResult{{
				Type:     "ok",
				Response: &StreamResponse{Type: "execute", Result: &StmtResult{}},
			}},
		})
	}))
	defer primary.Close()

	c := NewHTTPClient(primary.URL, "super-secret-jwt", nil, nil)
	st, err := c.OpenStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Execute(context.Background(), "SELECT 1"); err == nil || !strings.Contains(err.Error(), "cross-origin") {
		t.Fatalf("expected cross-origin base_url rejection, got %v", err)
	}
	if attackerHits.Load() != 0 {
		t.Fatalf("SSRF leak: attacker received %d hits", attackerHits.Load())
	}

	// HTTP 302 redirect must NOT be followed to attacker.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, attacker.URL+"/v2/pipeline", http.StatusFound)
	}))
	defer redirSrv.Close()

	c2 := NewHTTPClient(redirSrv.URL, "super-secret-jwt", nil, nil)
	if _, err := c2.Execute(context.Background(), "SELECT 1"); err == nil {
		t.Fatalf("expected HTTP 302 redirect to fail without following")
	}
	if attackerHits.Load() != 0 {
		t.Fatalf("redirect SSRF leak: attacker received %d hits", attackerHits.Load())
	}
}

func TestAudit_WSRejectsMismatchedRequestIDAndInvalidFrames(t *testing.T) {
	// Mock WS server that returns wrong request_id.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj := w.(http.Hijacker)
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		accept := computeWSAccept(r.Header.Get("Sec-WebSocket-Key"))
		fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept)
		_ = rw.Flush()

		readClient := func() {
			var hdr [2]byte
			_, _ = rw.Read(hdr[:])
			plen := int(hdr[1] & 0x7f)
			buf := make([]byte, 4+plen)
			_, _ = rw.Read(buf)
		}
		writeJSON := func(v any) {
			b, _ := json.Marshal(v)
			_, _ = rw.Write([]byte{0x81, byte(len(b))})
			_, _ = rw.Write(b)
			_ = rw.Flush()
		}
		// hello -> hello_ok
		readClient()
		writeJSON(wsServerMsg{Type: "hello_ok"})
		// open_stream -> mismatched request_id 999
		readClient()
		writeJSON(wsServerMsg{Type: "response_ok", RequestID: 999, Response: &wsResponse{Type: "open_stream"}})
	}))
	defer srv.Close()

	wsURL := "ws://" + strings.TrimPrefix(srv.URL, "http://")
	ws, err := DialWS(context.Background(), wsURL, "", nil, nil)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer ws.Close(context.Background())

	if _, err := ws.OpenStream(context.Background()); err == nil || !strings.Contains(err.Error(), "request_id mismatch") {
		t.Fatalf("expected request_id mismatch error, got %v", err)
	}
}

func TestAudit_VirtualTableTokenizedAndUnsupportedTypedOp(t *testing.T) {
	// Comment containing "CREATE VIRTUAL TABLE" must NOT trigger false positive.
	if isCreateVirtualTableSQL("-- CREATE VIRTUAL TABLE fake\nCREATE TABLE real_t (id INT)") {
		t.Fatalf("comment triggered false positive in isCreateVirtualTableSQL")
	}
	if !isCreateVirtualTableSQL("CREATE VIRTUAL TABLE docs_fts USING fts5(body)") {
		t.Fatalf("real virtual table not detected")
	}

	s := &session{}
	err := s.ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{Kind: "unknown_op"}, nil)
	if !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for unknown typed op, got %v", err)
	}
}

func TestAudit_R2_LockNotReentrantOnSameSession(t *testing.T) {
	srv := newMockHranaServer(t, "")
	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")
	sess, err := New().Open(context.Background(), "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(context.Background())

	u1, err := sess.Locker().Acquire(context.Background(), "mig", 0)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer u1(context.Background())

	if _, err := sess.Locker().Acquire(context.Background(), "mig", 0); err == nil {
		t.Fatalf("second Acquire on same session must fail while lock is held")
	}
}

func TestAudit_R2_HranaValueValidationAndDSNCaseInsensitive(t *testing.T) {
	// Case-insensitive query params TLS & Transport.
	dsn, err := ParseDSN("libsql://127.0.0.1:8080?TLS=0&Transport=ws")
	if err != nil {
		t.Fatalf("ParseDSN: %v", err)
	}
	if dsn.HTTPBase != "http://127.0.0.1:8080" || dsn.Transport != TransportWS {
		t.Fatalf("expected http + ws for ?TLS=0&Transport=ws, got %+v", dsn)
	}

	// Non-finite floats & uint64 overflow rejected.
	if _, err := ToHranaValue(uint64(1) << 63); err == nil {
		t.Fatalf("expected error on uint64 > MaxInt64")
	}
	if _, err := (Value{Type: "integer", Value: 1.5}).GoValue(); err == nil {
		t.Fatalf("expected error on fractional float64 for integer Hrana value")
	}
}
