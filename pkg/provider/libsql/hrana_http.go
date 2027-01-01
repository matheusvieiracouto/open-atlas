package libsql

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"stratum/pkg/provider"
	"stratum/pkg/secret"
)

const (
	defaultHTTPTimeout = 30 * time.Second
	maxRespBytes       = 32 * 1024 * 1024 // 32 MiB cap for Hrana JSON responses
)

// hranaTransport abstracts HTTP (/v2/pipeline) and WebSocket (hrana-json) transports.
type hranaTransport interface {
	Execute(ctx context.Context, sqlStmt string, args ...any) (*StmtResult, error)
	ExecuteBatch(ctx context.Context, stmts []Stmt) (*BatchResult, error)
	OpenStream(ctx context.Context) (hranaStream, error)
	Close(ctx context.Context) error
}

// hranaStream represents a stateful Hrana stream (HTTP baton or WS stream_id)
// used for interactive remote transactions (LIB-03).
type hranaStream interface {
	Execute(ctx context.Context, sqlStmt string, args ...any) (*StmtResult, error)
	ExecuteBatch(ctx context.Context, stmts []Stmt) (*BatchResult, error)
	Close(ctx context.Context) error
}

// HTTPClient implements hranaTransport over Hrana v2 HTTP (/v2/pipeline).
type HTTPClient struct {
	baseURL  string
	token    string
	client   *http.Client
	redactor *secret.Redactor
}

var defaultHranaHTTPTransport = &http.Transport{
	MaxIdleConns:        64,
	MaxIdleConnsPerHost: 16,
	IdleConnTimeout:     90 * time.Second,
	TLSHandshakeTimeout: 10 * time.Second,
	ForceAttemptHTTP2:   true,
}

func NewHTTPClient(baseURL, token string, hc *http.Client, redactor *secret.Redactor) *HTTPClient {
	if hc == nil {
		hc = &http.Client{
			Timeout:   defaultHTTPTimeout,
			Transport: defaultHranaHTTPTransport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if redactor != nil && token != "" {
		redactor.Register(token)
	}
	return &HTTPClient{
		baseURL:  strings.TrimRight(baseURL, "/"),
		token:    token,
		client:   hc,
		redactor: redactor,
	}
}

func (c *HTTPClient) pipeline(ctx context.Context, baseOverride string, req PipelineReq) (*PipelineResp, error) {
	base := c.baseURL
	if baseOverride != "" {
		base = strings.TrimRight(baseOverride, "/")
	}
	endpoint := base + "/v2/pipeline"
	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("libsql: marshal pipeline request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, c.redactErr(fmt.Errorf("libsql: create http request: %w", err))
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.client.Do(httpReq)
	if err != nil {
		return nil, c.redactErr(fmt.Errorf("libsql: http pipeline request failed: %w", err))
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes+1))
	if err != nil {
		return nil, c.redactErr(fmt.Errorf("libsql: read pipeline response: %w", err))
	}
	if len(respBytes) > maxRespBytes {
		return nil, fmt.Errorf("libsql: pipeline response exceeds %d bytes limit", maxRespBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(respBytes))
		if len(msg) > 512 {
			msg = msg[:512]
		}
		return nil, c.redactErr(fmt.Errorf("libsql: hrana http status %d: %s", resp.StatusCode, msg))
	}

	var out PipelineResp
	dec := json.NewDecoder(bytes.NewReader(respBytes))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, c.redactErr(fmt.Errorf("libsql: decode pipeline response: %w", err))
	}
	return &out, nil
}

func (c *HTTPClient) redactErr(err error) error {
	if err == nil || c.redactor == nil {
		return err
	}
	return c.redactor.RedactError(err)
}

func buildStmt(sqlStmt string, args ...any) (Stmt, error) {
	vals := make([]Value, 0, len(args))
	for _, a := range args {
		v, err := ToHranaValue(a)
		if err != nil {
			return Stmt{}, err
		}
		vals = append(vals, v)
	}
	return Stmt{
		SQL:      sqlStmt,
		Args:     vals,
		WantRows: boolPtr(true),
	}, nil
}

func buildAtomicBatch(stmts []Stmt) Batch {
	steps := make([]BatchStep, 0, len(stmts))
	for i, st := range stmts {
		step := BatchStep{Stmt: st}
		if i > 0 {
			prev := uint32(i - 1)
			step.Condition = &BatchCond{Type: "ok", Step: &prev}
		}
		steps = append(steps, step)
	}
	return Batch{Steps: steps}
}

func (c *HTTPClient) Execute(ctx context.Context, sqlStmt string, args ...any) (*StmtResult, error) {
	st, err := buildStmt(sqlStmt, args...)
	if err != nil {
		return nil, err
	}
	resp, err := c.pipeline(ctx, "", PipelineReq{
		Requests: []StreamRequest{
			{Type: "execute", Stmt: &st},
			{Type: "close"},
		},
	})
	if err != nil {
		return nil, err
	}
	if len(resp.Results) == 0 {
		return nil, fmt.Errorf("libsql: empty pipeline response")
	}
	res := resp.Results[0]
	if res.Type == "error" || res.Error != nil {
		return nil, c.redactErr(fmt.Errorf("%w: %s", provider.ErrDefiniteDBReject, hranaErrMsg(res.Error)))
	}
	if res.Response == nil || res.Response.Result == nil {
		return &StmtResult{}, nil
	}
	return res.Response.Result, nil
}

func batchMayMutate(stmts []Stmt) bool {
	for _, st := range stmts {
		u := strings.ToUpper(strings.TrimSpace(st.SQL))
		if u == "" {
			continue
		}
		if strings.HasPrefix(u, "SELECT") || strings.HasPrefix(u, "EXPLAIN") {
			continue
		}
		return true
	}
	return false
}

func (c *HTTPClient) ExecuteBatch(ctx context.Context, stmts []Stmt) (*BatchResult, error) {
	b := buildAtomicBatch(stmts)
	resp, err := c.pipeline(ctx, "", PipelineReq{
		Requests: []StreamRequest{
			{Type: "batch", Batch: &b},
			{Type: "close"},
		},
	})
	if err != nil {
		if batchMayMutate(stmts) && !errors.Is(err, provider.ErrDefiniteDBReject) && !errors.Is(err, provider.ErrAmbiguousStep) {
			return nil, fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, err)
		}
		return nil, err
	}
	if len(resp.Results) == 0 {
		return nil, fmt.Errorf("libsql: empty batch pipeline response")
	}
	res := resp.Results[0]
	if res.Type == "error" || res.Error != nil {
		return nil, c.redactErr(fmt.Errorf("%w: %s", provider.ErrDefiniteDBReject, hranaErrMsg(res.Error)))
	}
	if res.Response == nil || res.Response.Batch == nil {
		return &BatchResult{}, nil
	}
	br := res.Response.Batch
	for i, stepErr := range br.StepErrors {
		if stepErr != nil {
			return br, c.redactErr(fmt.Errorf("%w: batch step %d: %s", provider.ErrDefiniteDBReject, i, stepErr.Error()))
		}
	}
	return br, nil
}

func (c *HTTPClient) OpenStream(ctx context.Context) (hranaStream, error) {
	return &httpStream{client: c}, nil
}

func (c *HTTPClient) Close(ctx context.Context) error {
	return nil
}

// httpStream maintains a stateful Hrana v2 baton across sequential HTTP requests.
type httpStream struct {
	mu      sync.Mutex
	client  *HTTPClient
	baton   *string
	baseURL string
	closed  bool
}

func (s *httpStream) Execute(ctx context.Context, sqlStmt string, args ...any) (*StmtResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, provider.ErrSessionClosed
	}
	st, err := buildStmt(sqlStmt, args...)
	if err != nil {
		return nil, err
	}
	hadBaton := s.baton != nil && *s.baton != ""
	resp, err := s.client.pipeline(ctx, s.baseURL, PipelineReq{
		Baton:    s.baton,
		Requests: []StreamRequest{{Type: "execute", Stmt: &st}},
	})
	if err != nil {
		// If we had an active baton and the network call failed on COMMIT/END, outcome is ambiguous.
		if hadBaton && isCommitStmt(sqlStmt) {
			s.baton = nil
			return nil, s.client.redactErr(fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, err))
		}
		return nil, err
	}
	if resp.BaseURL != nil && *resp.BaseURL != "" {
		validBase, bErr := validateBaseURLOverride(s.client.baseURL, *resp.BaseURL)
		if bErr != nil {
			if hadBaton {
				s.baton = nil
				return nil, s.client.redactErr(fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, bErr))
			}
			return nil, bErr
		}
		s.baseURL = validBase
	}
	s.setBaton(resp.Baton)
	if len(resp.Results) == 0 {
		return nil, fmt.Errorf("libsql: empty stream response")
	}
	res := resp.Results[0]
	if res.Type == "error" || res.Error != nil {
		if res.Error != nil && strings.Contains(strings.ToLower(res.Error.Code), "baton") {
			s.baton = nil
			return nil, s.client.redactErr(fmt.Errorf("%w: %s", provider.ErrAmbiguousStep, hranaErrMsg(res.Error)))
		}
		return nil, s.client.redactErr(fmt.Errorf("%w: %s", provider.ErrDefiniteDBReject, hranaErrMsg(res.Error)))
	}
	if res.Response == nil || res.Response.Result == nil {
		return &StmtResult{}, nil
	}
	return res.Response.Result, nil
}

// ExecuteAndClose executes a single statement and closes the Hrana stream in one HTTP pipeline RTT.
func (s *httpStream) ExecuteAndClose(ctx context.Context, sqlStmt string, args ...any) (*StmtResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, provider.ErrSessionClosed
	}
	st, err := buildStmt(sqlStmt, args...)
	if err != nil {
		return nil, err
	}
	hadBaton := s.baton != nil && *s.baton != ""
	baton := s.baton
	s.closed = true
	s.baton = nil
	resp, err := s.client.pipeline(ctx, s.baseURL, PipelineReq{
		Baton: baton,
		Requests: []StreamRequest{
			{Type: "execute", Stmt: &st},
			{Type: "close"},
		},
	})
	if err != nil {
		if hadBaton {
			return nil, fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, err)
		}
		return nil, err
	}
	if len(resp.Results) == 0 {
		return nil, fmt.Errorf("libsql: empty stream execute+close response")
	}
	res := resp.Results[0]
	if res.Type == "error" || res.Error != nil {
		if res.Error != nil && strings.Contains(strings.ToLower(res.Error.Code), "baton") {
			return nil, s.client.redactErr(fmt.Errorf("%w: %s", provider.ErrAmbiguousStep, hranaErrMsg(res.Error)))
		}
		return nil, s.client.redactErr(fmt.Errorf("%w: %s", provider.ErrDefiniteDBReject, hranaErrMsg(res.Error)))
	}
	if res.Response == nil || res.Response.Result == nil {
		return &StmtResult{}, nil
	}
	return res.Response.Result, nil
}

func (s *httpStream) ExecuteBatch(ctx context.Context, stmts []Stmt) (*BatchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, provider.ErrSessionClosed
	}
	b := buildAtomicBatch(stmts)
	resp, err := s.client.pipeline(ctx, s.baseURL, PipelineReq{
		Baton:    s.baton,
		Requests: []StreamRequest{{Type: "batch", Batch: &b}},
	})
	if err != nil {
		s.baton = nil
		if !errors.Is(err, provider.ErrDefiniteDBReject) {
			return nil, fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, err)
		}
		return nil, err
	}
	if resp.BaseURL != nil && *resp.BaseURL != "" {
		validBase, bErr := validateBaseURLOverride(s.client.baseURL, *resp.BaseURL)
		if bErr != nil {
			s.baton = nil
			return nil, s.client.redactErr(fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, bErr))
		}
		s.baseURL = validBase
	}
	s.setBaton(resp.Baton)
	if len(resp.Results) == 0 {
		return nil, fmt.Errorf("libsql: empty stream batch response")
	}
	res := resp.Results[0]
	if res.Type == "error" || res.Error != nil {
		if res.Error != nil && strings.Contains(strings.ToLower(res.Error.Code), "baton") {
			s.baton = nil
			return nil, s.client.redactErr(fmt.Errorf("%w: %s", provider.ErrAmbiguousStep, hranaErrMsg(res.Error)))
		}
		return nil, s.client.redactErr(fmt.Errorf("%w: %s", provider.ErrDefiniteDBReject, hranaErrMsg(res.Error)))
	}
	if res.Response == nil || res.Response.Batch == nil {
		return &BatchResult{}, nil
	}
	br := res.Response.Batch
	for i, stepErr := range br.StepErrors {
		if stepErr != nil {
			return br, s.client.redactErr(fmt.Errorf("%w: batch step %d: %s", provider.ErrDefiniteDBReject, i, stepErr.Error()))
		}
	}
	return br, nil
}

func (s *httpStream) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.baton == nil || *s.baton == "" {
		s.baton = nil
		return nil
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := s.client.pipeline(closeCtx, s.baseURL, PipelineReq{
		Baton:    s.baton,
		Requests: []StreamRequest{{Type: "close"}},
	})
	s.baton = nil
	return err
}

func validateBaseURLOverride(origBase, candidate string) (string, error) {
	c := strings.TrimSpace(candidate)
	if c == "" {
		return "", nil
	}
	origU, err := url.Parse(origBase)
	if err != nil {
		return "", fmt.Errorf("libsql: invalid original base URL")
	}
	candU, err := url.Parse(c)
	if err != nil {
		return "", fmt.Errorf("libsql: invalid Hrana base_url override")
	}
	if candU.User != nil {
		return "", fmt.Errorf("libsql: Hrana base_url override must not contain userinfo")
	}
	if candU.RawQuery != "" || candU.Fragment != "" {
		return "", fmt.Errorf("libsql: Hrana base_url override must not contain query or fragment")
	}
	if !strings.EqualFold(origU.Scheme, candU.Scheme) {
		return "", fmt.Errorf("libsql: Hrana base_url scheme mismatch (%s -> %s) rejected", origU.Scheme, candU.Scheme)
	}
	if !strings.EqualFold(origU.Hostname(), candU.Hostname()) || origU.Port() != candU.Port() {
		return "", fmt.Errorf("libsql: cross-origin Hrana base_url %q rejected", candU.Host)
	}
	return strings.TrimRight(candU.String(), "/"), nil
}

func hranaErrMsg(e *HranaError) string {
	if e == nil {
		return "unknown hrana error"
	}
	return e.Error()
}

func (s *httpStream) setBaton(b *string) {
	if b == nil || *b == "" {
		s.baton = nil
		return
	}
	cp := *b
	s.baton = &cp
}

func isCommitStmt(sqlStmt string) bool {
	u := strings.ToUpper(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(sqlStmt), ";")))
	u = strings.Join(strings.Fields(u), " ")
	return u == "COMMIT" || u == "COMMIT TRANSACTION" || u == "END" || u == "END TRANSACTION"
}
