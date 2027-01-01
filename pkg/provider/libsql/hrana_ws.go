package libsql

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"stratum/pkg/provider"
	"stratum/pkg/secret"
)

const (
	wsMagicGUID     = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsSubprotocol   = "hrana2"
	wsMaxFrameBytes = 16 * 1024 * 1024
)

// WSClient implements a pure-Go, zero-dependency RFC 6455 WebSocket client
// speaking the Hrana v2 JSON protocol (LIB-01).
type WSClient struct {
	mu           sync.Mutex
	conn         net.Conn
	br           *bufio.Reader
	redactor     *secret.Redactor
	nextReq      atomic.Int32
	nextStr      atomic.Int32
	closed       bool
	sharedMu     sync.Mutex
	sharedStream *wsStream
}

// DialWS performs an RFC 6455 WebSocket upgrade and Hrana "hello" handshake.
func DialWS(ctx context.Context, rawWSURL, token string, tlsCfg *tls.Config, redactor *secret.Redactor) (*WSClient, error) {
	u, err := url.Parse(rawWSURL)
	if err != nil {
		return nil, fmt.Errorf("libsql ws: invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "ws" && scheme != "wss" {
		return nil, fmt.Errorf("libsql ws: unsupported scheme %q", scheme)
	}
	port := u.Port()
	if port == "" {
		if scheme == "wss" {
			port = "443"
		} else {
			port = "80"
		}
	}
	host := net.JoinHostPort(u.Hostname(), port)
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if scheme == "wss" {
		cfg := tlsCfg
		if cfg == nil {
			cfg = &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
		}
		td := &tls.Dialer{NetDialer: dialer, Config: cfg}
		conn, err = td.DialContext(ctx, "tcp", host)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", host)
	}
	if err != nil {
		return nil, fmt.Errorf("libsql ws: dial failed: %w", err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	var keyBytes [16]byte
	if _, err := io.ReadFull(rand.Reader, keyBytes[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("libsql ws: generate Sec-WebSocket-Key: %w", err)
	}
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	reqPath := u.RequestURI()
	if reqPath == "" {
		reqPath = "/"
	}
	var reqBuf bytes.Buffer
	fmt.Fprintf(&reqBuf, "GET %s HTTP/1.1\r\n", reqPath)
	fmt.Fprintf(&reqBuf, "Host: %s\r\n", u.Host)
	reqBuf.WriteString("Upgrade: websocket\r\n")
	reqBuf.WriteString("Connection: Upgrade\r\n")
	fmt.Fprintf(&reqBuf, "Sec-WebSocket-Key: %s\r\n", wsKey)
	reqBuf.WriteString("Sec-WebSocket-Version: 13\r\n")
	fmt.Fprintf(&reqBuf, "Sec-WebSocket-Protocol: %s\r\n", wsSubprotocol)
	reqBuf.WriteString("\r\n")

	if _, err := conn.Write(reqBuf.Bytes()); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("libsql ws: write upgrade request: %w", err)
	}

	br := bufio.NewReader(conn)
	httpResp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("libsql ws: read upgrade response: %w", err)
	}
	if httpResp.StatusCode != http.StatusSwitchingProtocols {
		if httpResp.Body != nil {
			_ = httpResp.Body.Close()
		}
		_ = conn.Close()
		return nil, fmt.Errorf("libsql ws: upgrade rejected with HTTP %d", httpResp.StatusCode)
	}
	if !strings.EqualFold(strings.TrimSpace(httpResp.Header.Get("Upgrade")), "websocket") {
		_ = conn.Close()
		return nil, fmt.Errorf("libsql ws: missing or invalid Upgrade header")
	}
	hasUpgradeToken := false
	for _, tok := range strings.Split(httpResp.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
			hasUpgradeToken = true
			break
		}
	}
	if !hasUpgradeToken {
		_ = conn.Close()
		return nil, fmt.Errorf("libsql ws: missing Upgrade token in Connection header")
	}
	if gotProto := strings.TrimSpace(httpResp.Header.Get("Sec-WebSocket-Protocol")); gotProto != "" && gotProto != wsSubprotocol {
		_ = conn.Close()
		return nil, fmt.Errorf("libsql ws: unexpected Sec-WebSocket-Protocol %q", gotProto)
	}
	expectedAccept := computeWSAccept(wsKey)
	if got := strings.TrimSpace(httpResp.Header.Get("Sec-WebSocket-Accept")); got != expectedAccept {
		_ = conn.Close()
		return nil, fmt.Errorf("libsql ws: invalid Sec-WebSocket-Accept header")
	}
	_ = conn.SetDeadline(time.Time{})

	if redactor != nil && token != "" {
		redactor.Register(token)
	}
	c := &WSClient{
		conn:     conn,
		br:       br,
		redactor: redactor,
	}

	// Send Hrana "hello" frame.
	var jwtPtr *string
	if token != "" {
		t := token
		jwtPtr = &t
	}
	if err := c.writeJSONLocked(ctx, wsClientMsg{Type: "hello", JWT: jwtPtr}); err != nil {
		_ = conn.Close()
		return nil, c.redactErr(fmt.Errorf("libsql ws: hello send failed: %w", err))
	}
	helloResp, err := c.readJSONLocked(ctx)
	if err != nil {
		_ = conn.Close()
		return nil, c.redactErr(fmt.Errorf("libsql ws: hello read failed: %w", err))
	}
	if helloResp.Type != "hello_ok" {
		_ = conn.Close()
		if helloResp.Error != nil {
			return nil, c.redactErr(fmt.Errorf("libsql ws: hello error: %s", helloResp.Error.Error()))
		}
		return nil, fmt.Errorf("libsql ws: unexpected hello response %q", helloResp.Type)
	}
	return c, nil
}

func computeWSAccept(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, key+wsMagicGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func (c *WSClient) redactErr(err error) error {
	if err == nil || c.redactor == nil {
		return err
	}
	return c.redactor.RedactError(err)
}

func (c *WSClient) writeFrameLocked(ctx context.Context, opcode byte, payload []byte) error {
	if dl, ok := ctx.Deadline(); ok {
		_ = c.conn.SetWriteDeadline(dl)
		defer func() { _ = c.conn.SetWriteDeadline(time.Time{}) }()
	}
	var maskKey [4]byte
	if _, err := io.ReadFull(rand.Reader, maskKey[:]); err != nil {
		return fmt.Errorf("libsql ws: generate mask key: %w", err)
	}

	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0f) // FIN=1
	n := len(payload)
	idx := 2
	switch {
	case n <= 125:
		hdr[1] = 0x80 | byte(n) // MASK=1
	case n <= 65535:
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}
	copy(hdr[idx:idx+4], maskKey[:])
	idx += 4

	frame := make([]byte, idx+n)
	copy(frame[:idx], hdr[:idx])
	for i := 0; i < n; i++ {
		frame[idx+i] = payload[i] ^ maskKey[i&3]
	}
	_, err := c.conn.Write(frame)
	return err
}

func (c *WSClient) readMessageLocked(ctx context.Context) ([]byte, error) {
	if dl, ok := ctx.Deadline(); ok {
		_ = c.conn.SetReadDeadline(dl)
		defer func() { _ = c.conn.SetReadDeadline(time.Time{}) }()
	}
	var out bytes.Buffer
	inFragment := false
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
			return nil, err
		}
		if hdr[0]&0x70 != 0 {
			return nil, fmt.Errorf("libsql ws: non-zero RSV bits 0x%x rejected", hdr[0]&0x70)
		}
		fin := hdr[0]&0x80 != 0
		opcode := hdr[0] & 0x0f
		masked := hdr[1]&0x80 != 0
		plen := uint64(hdr[1] & 0x7f)
		isControl := opcode >= 0x8
		if isControl && (!fin || plen > 125) {
			return nil, fmt.Errorf("libsql ws: invalid control frame (opcode=0x%x fin=%v len=%d)", opcode, fin, plen)
		}

		switch plen {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return nil, err
			}
			plen = uint64(binary.BigEndian.Uint16(ext[:]))
			if plen < 126 {
				return nil, fmt.Errorf("libsql ws: RFC 6455 non-minimal 16-bit payload length %d", plen)
			}
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return nil, err
			}
			plen = binary.BigEndian.Uint64(ext[:])
			if plen < 65536 {
				return nil, fmt.Errorf("libsql ws: RFC 6455 non-minimal 64-bit payload length %d", plen)
			}
		}
		if plen > wsMaxFrameBytes || uint64(out.Len())+plen > wsMaxFrameBytes {
			return nil, fmt.Errorf("libsql ws: frame size %d exceeds limit", plen)
		}

		if masked {
			return nil, fmt.Errorf("libsql ws: RFC 6455 violation: server sent masked frame")
		}
		payload := make([]byte, plen)
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return nil, err
		}

		switch opcode {
		case 0x8: // Close
			_ = c.writeFrameLocked(context.WithoutCancel(ctx), 0x8, nil)
			return nil, io.EOF
		case 0x9: // Ping -> reply Pong
			if err := c.writeFrameLocked(ctx, 0xA, payload); err != nil {
				return nil, err
			}
			continue
		case 0xA: // Pong -> ignore
			continue
		case 0x0: // Continuation
			if !inFragment {
				return nil, fmt.Errorf("libsql ws: unexpected continuation frame without initial data frame")
			}
			out.Write(payload)
			if fin {
				return out.Bytes(), nil
			}
		case 0x1, 0x2: // Text, Binary
			if inFragment {
				return nil, fmt.Errorf("libsql ws: unexpected new data frame (0x%x) while fragmented message is in progress", opcode)
			}
			if fin {
				return payload, nil
			}
			out.Write(payload)
			inFragment = true
		default:
			return nil, fmt.Errorf("libsql ws: unsupported opcode 0x%x", opcode)
		}
	}
}

func (c *WSClient) writeJSONLocked(ctx context.Context, msg wsClientMsg) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return c.writeFrameLocked(ctx, 0x1, b)
}

func (c *WSClient) readJSONLocked(ctx context.Context) (*wsServerMsg, error) {
	b, err := c.readMessageLocked(ctx)
	if err != nil {
		return nil, err
	}
	var msg wsServerMsg
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&msg); err != nil {
		return nil, fmt.Errorf("libsql ws: decode message: %w", err)
	}
	return &msg, nil
}

func (c *WSClient) roundTrip(ctx context.Context, req wsRequest) (*wsResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, provider.ErrSessionClosed
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = c.conn.SetDeadline(time.Now())
	})
	defer func() {
		if !stopCancel() {
			// Context fired: close connection so stream cannot desynchronize.
			c.closed = true
			_ = c.conn.Close()
		}
	}()
	reqID := c.nextReq.Add(1)
	if err := c.writeJSONLocked(ctx, wsClientMsg{
		Type:      "request",
		RequestID: reqID,
		Request:   &req,
	}); err != nil {
		c.closed = true
		_ = c.conn.Close()
		return nil, c.redactErr(fmt.Errorf("libsql ws: send request: %w", err))
	}
	resp, err := c.readJSONLocked(ctx)
	if err != nil {
		c.closed = true
		_ = c.conn.Close()
		return nil, c.redactErr(fmt.Errorf("libsql ws: read response: %w", err))
	}
	if resp.RequestID != reqID {
		c.closed = true
		_ = c.conn.Close()
		return nil, fmt.Errorf("libsql ws: response request_id mismatch (got %d, want %d)", resp.RequestID, reqID)
	}
	if resp.Type == "response_error" || resp.Error != nil {
		return nil, c.redactErr(fmt.Errorf("%w: %s", provider.ErrDefiniteDBReject, hranaErrMsg(resp.Error)))
	}
	if resp.Type != "response_ok" || resp.Response == nil {
		return nil, fmt.Errorf("libsql ws: unexpected response type %q", resp.Type)
	}
	return resp.Response, nil
}

func (c *WSClient) OpenStream(ctx context.Context) (hranaStream, error) {
	sid := c.nextStr.Add(1)
	if _, err := c.roundTrip(ctx, wsRequest{Type: "open_stream", StreamID: sid}); err != nil {
		return nil, err
	}
	return &wsStream{client: c, streamID: sid}, nil
}

func (c *WSClient) getOrOpenSharedStreamLocked(ctx context.Context) (*wsStream, error) {
	if c.sharedStream != nil && !c.sharedStream.closed {
		return c.sharedStream, nil
	}
	st, err := c.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	c.sharedStream = st.(*wsStream)
	return c.sharedStream, nil
}

func (c *WSClient) resetSharedStreamLocked(ctx context.Context) {
	if c.sharedStream != nil {
		_ = c.sharedStream.Close(context.WithoutCancel(ctx))
		c.sharedStream = nil
	}
}

func (c *WSClient) Execute(ctx context.Context, sqlStmt string, args ...any) (*StmtResult, error) {
	c.sharedMu.Lock()
	defer c.sharedMu.Unlock()
	st, err := c.getOrOpenSharedStreamLocked(ctx)
	if err != nil {
		return nil, err
	}
	res, err := st.Execute(ctx, sqlStmt, args...)
	if err != nil && !errors.Is(err, provider.ErrDefiniteDBReject) {
		c.resetSharedStreamLocked(ctx)
	}
	return res, err
}

func (c *WSClient) ExecuteBatch(ctx context.Context, stmts []Stmt) (*BatchResult, error) {
	c.sharedMu.Lock()
	defer c.sharedMu.Unlock()
	st, err := c.getOrOpenSharedStreamLocked(ctx)
	if err != nil {
		return nil, err
	}
	res, err := st.ExecuteBatch(ctx, stmts)
	if err != nil && !errors.Is(err, provider.ErrDefiniteDBReject) {
		c.resetSharedStreamLocked(ctx)
	}
	return res, err
}

func (c *WSClient) Close(ctx context.Context) error {
	c.sharedMu.Lock()
	c.sharedStream = nil
	c.sharedMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_ = c.writeFrameLocked(closeCtx, 0x8, nil)
	return c.conn.Close()
}

type wsStream struct {
	mu       sync.Mutex
	client   *WSClient
	streamID int32
	closed   bool
}

func (s *wsStream) Execute(ctx context.Context, sqlStmt string, args ...any) (*StmtResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, provider.ErrSessionClosed
	}
	st, err := buildStmt(sqlStmt, args...)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.roundTrip(ctx, wsRequest{
		Type:     "execute",
		StreamID: s.streamID,
		Stmt:     &st,
	})
	if err != nil {
		if isCommitStmt(sqlStmt) && !errors.Is(err, provider.ErrDefiniteDBReject) {
			return nil, fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, err)
		}
		return nil, err
	}
	if resp.Result == nil {
		return &StmtResult{}, nil
	}
	return resp.Result, nil
}

func (c *WSClient) checkBatchStepErrors(br *BatchResult) (*BatchResult, error) {
	if br == nil {
		return &BatchResult{}, nil
	}
	for i, stepErr := range br.StepErrors {
		if stepErr != nil {
			return br, c.redactErr(fmt.Errorf("%w: batch step %d: %s", provider.ErrDefiniteDBReject, i, stepErr.Error()))
		}
	}
	return br, nil
}

func (c *WSClient) ExecuteRawBatch(ctx context.Context, b Batch) (*BatchResult, error) {
	c.sharedMu.Lock()
	defer c.sharedMu.Unlock()
	wst, err := c.getOrOpenSharedStreamLocked(ctx)
	if err != nil {
		return nil, err
	}
	wst.mu.Lock()
	if wst.closed {
		wst.mu.Unlock()
		return nil, provider.ErrSessionClosed
	}
	resp, err := wst.client.roundTrip(ctx, wsRequest{
		Type:     "batch",
		StreamID: wst.streamID,
		Batch:    &b,
	})
	wst.mu.Unlock()
	if err != nil {
		if !errors.Is(err, provider.ErrDefiniteDBReject) {
			c.resetSharedStreamLocked(ctx)
			return nil, fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, err)
		}
		return nil, err
	}
	return c.checkBatchStepErrors(resp.BatchResult)
}

func (s *wsStream) ExecuteBatch(ctx context.Context, stmts []Stmt) (*BatchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, provider.ErrSessionClosed
	}
	b := buildAtomicBatch(stmts)
	resp, err := s.client.roundTrip(ctx, wsRequest{
		Type:     "batch",
		StreamID: s.streamID,
		Batch:    &b,
	})
	if err != nil {
		if !errors.Is(err, provider.ErrDefiniteDBReject) {
			return nil, fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, err)
		}
		return nil, err
	}
	if resp.BatchResult == nil {
		return &BatchResult{}, nil
	}
	for i, stepErr := range resp.BatchResult.StepErrors {
		if stepErr != nil {
			return resp.BatchResult, s.client.redactErr(fmt.Errorf("%w: batch step %d: %s", provider.ErrDefiniteDBReject, i, stepErr.Error()))
		}
	}
	return resp.BatchResult, nil
}

func (s *wsStream) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := s.client.roundTrip(closeCtx, wsRequest{
		Type:     "close_stream",
		StreamID: s.streamID,
	})
	return err
}
