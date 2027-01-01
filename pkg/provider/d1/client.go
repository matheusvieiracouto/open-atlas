package d1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"stratum/pkg/provider"
	"stratum/pkg/secret"
)

const (
	DefaultAPIBase     = "https://api.cloudflare.com"
	EnvAPIToken        = "CLOUDFLARE_API_TOKEN"
	EnvAPITokenFile    = "CLOUDFLARE_API_TOKEN_FILE"
	EnvAPIBaseOverride = "STRATUM_D1_API_BASE"
	MaxRetryAttempts   = 3
	maxRespBytes       = 32 * 1024 * 1024
	maxTokenFileBytes  = 8192
)

// DSN holds the parsed, secret-free Cloudflare D1 target (d1://<account_id>/<database_id>).
type DSN struct {
	AccountID  string
	DatabaseID string
}

// ParseDSN parses d1://<account_id>/<database_id> and rejects userinfo, secret query params,
// empty account/database IDs, or extra path segments.
func ParseDSN(raw string) (DSN, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DSN{}, fmt.Errorf("d1: empty DSN")
	}
	u, err := url.Parse(s)
	if err != nil {
		return DSN{}, fmt.Errorf("d1: invalid DSN format (expected d1://<account_id>/<database_id>)")
	}
	if !strings.EqualFold(u.Scheme, "d1") {
		return DSN{}, fmt.Errorf("d1: unsupported URL scheme %q (expected d1://<account_id>/<database_id>)", u.Scheme)
	}
	if u.User != nil {
		return DSN{}, fmt.Errorf("%w: credentials/userinfo are forbidden in d1:// URL; use %s or %s", provider.ErrSecretInCLIFlag, EnvAPIToken, EnvAPITokenFile)
	}
	for k := range u.Query() {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "token" || lk == "api_token" || lk == "auth_token" || lk == "authtoken" || lk == "cloudflare_api_token" || lk == "secret" {
			return DSN{}, fmt.Errorf("%w: query parameter %q is forbidden in d1:// URL (D1-07); use %s or %s", provider.ErrSecretInCLIFlag, k, EnvAPIToken, EnvAPITokenFile)
		}
	}
	accountID := strings.TrimSpace(u.Host)
	if accountID == "" {
		return DSN{}, fmt.Errorf("d1: account_id is required in d1://<account_id>/<database_id>")
	}
	trimmedPath := strings.Trim(u.Path, "/")
	if trimmedPath == "" || strings.Contains(trimmedPath, "/") {
		return DSN{}, fmt.Errorf("d1: database_id must be a single path segment in d1://<account_id>/<database_id> (got %q)", u.Path)
	}
	if !isSafeID(accountID) || !isSafeID(trimmedPath) {
		return DSN{}, fmt.Errorf("d1: invalid characters in account_id or database_id")
	}
	return DSN{
		AccountID:  accountID,
		DatabaseID: trimmedPath,
	}, nil
}

func isSafeID(id string) bool {
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return len(id) > 0
}

// ResolveToken loads CLOUDFLARE_API_TOKEN from environment or CLOUDFLARE_API_TOKEN_FILE
// (enforcing POSIX 0600 permissions and rejecting symlinks via O_NOFOLLOW) and registers
// the token in redactor (D1-07).
func ResolveToken(redactor *secret.Redactor) (string, error) {
	if val, ok := os.LookupEnv(EnvAPIToken); ok && strings.TrimSpace(val) != "" {
		tok := strings.TrimSpace(val)
		if redactor != nil {
			redactor.Register(tok)
		}
		return tok, nil
	}
	if p, ok := os.LookupEnv(EnvAPITokenFile); ok && strings.TrimSpace(p) != "" {
		return ReadTokenFile(strings.TrimSpace(p), redactor)
	}
	return "", fmt.Errorf("%w: set %s or %s (0600 file)", secret.ErrSecretNotFound, EnvAPIToken, EnvAPITokenFile)
}

// ReadTokenFile reads a Cloudflare API token from a 0600 regular file, rejecting symlinks.
func ReadTokenFile(path string, redactor *secret.Redactor) (string, error) {
	flags := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flags |= syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return "", fmt.Errorf("%w: symlink not allowed for token file %q", secret.ErrInsecureFileMode, path)
		}
		return "", fmt.Errorf("%w: token file %q: %v", secret.ErrSecretNotFound, path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("d1: stat token file %q: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: token file %q must be a regular file", secret.ErrInsecureFileMode, path)
	}
	if runtime.GOOS != "windows" {
		if info.Mode().Perm()&0o077 != 0 {
			return "", fmt.Errorf("%w: %s has mode %04o (required 0600)", secret.ErrInsecureFileMode, path, info.Mode().Perm())
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxTokenFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("d1: read token file %q: %v", path, err)
	}
	if len(raw) > maxTokenFileBytes {
		return "", fmt.Errorf("d1: token file %q exceeds %d bytes", path, maxTokenFileBytes)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", fmt.Errorf("%w: token file %q is empty", secret.ErrSecretNotFound, path)
	}
	if redactor != nil {
		redactor.Register(tok)
	}
	return tok, nil
}

// Config configures the Cloudflare D1 HTTP REST v4 client.
type Config struct {
	AccountID  string
	DatabaseID string
	APIBase    string
	HTTPClient *http.Client
	Redactor   *secret.Redactor
	Token      string
}

type QueryRequest struct {
	SQL    string `json:"sql"`
	Params []any  `json:"params,omitempty"`
}

type APIMessage struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type QueryMeta struct {
	ChangedDB   bool    `json:"changed_db"`
	Changes     int64   `json:"changes"`
	Duration    float64 `json:"duration"`
	LastRowID   int64   `json:"last_row_id"`
	RowsRead    int64   `json:"rows_read"`
	RowsWritten int64   `json:"rows_written"`
	SizeAfter   int64   `json:"size_after"`
	Bookmark    string  `json:"bookmark,omitempty"`
}

type QueryResult struct {
	Results []map[string]any `json:"results"`
	Success bool             `json:"success"`
	Meta    QueryMeta        `json:"meta"`
}

type APIResponse struct {
	Success  bool          `json:"success"`
	Errors   []APIMessage  `json:"errors"`
	Messages []APIMessage  `json:"messages"`
	Result   []QueryResult `json:"result"`
}

type timeTravelAPIResp struct {
	Success bool         `json:"success"`
	Errors  []APIMessage `json:"errors"`
	Result  struct {
		Bookmark string `json:"bookmark"`
	} `json:"result"`
}

// Client speaks Cloudflare D1 REST API v4 (/client/v4/accounts/{acc}/d1/database/{db}/query).
type Client struct {
	cfg           Config
	queryURL      string
	timeTravelURL string
}

var defaultD1HTTPTransport = &http.Transport{
	MaxIdleConns:        64,
	MaxIdleConnsPerHost: 16,
	IdleConnTimeout:     90 * time.Second,
	TLSHandshakeTimeout: 10 * time.Second,
	ForceAttemptHTTP2:   true,
}

func NewClient(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.AccountID) == "" || strings.TrimSpace(cfg.DatabaseID) == "" {
		return nil, fmt.Errorf("d1: account_id and database_id are required")
	}
	if strings.TrimSpace(cfg.APIBase) == "" {
		if override := strings.TrimSpace(os.Getenv(EnvAPIBaseOverride)); override != "" {
			cfg.APIBase = override
		} else {
			cfg.APIBase = DefaultAPIBase
		}
	}
	if err := validateAPIBase(cfg.APIBase); err != nil {
		return nil, err
	}
	cfg.APIBase = strings.TrimRight(cfg.APIBase, "/")
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{
			Timeout:   MaxQueryTimeout,
			Transport: defaultD1HTTPTransport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if cfg.Redactor == nil {
		cfg.Redactor = secret.NewRedactor()
	}
	if cfg.Token != "" {
		cfg.Redactor.Register(cfg.Token)
	}
	acc := url.PathEscape(cfg.AccountID)
	db := url.PathEscape(cfg.DatabaseID)
	return &Client{
		cfg:           cfg,
		queryURL:      fmt.Sprintf("%s/client/v4/accounts/%s/d1/database/%s/query", cfg.APIBase, acc, db),
		timeTravelURL: fmt.Sprintf("%s/client/v4/accounts/%s/d1/database/%s/time_travel/bookmark", cfg.APIBase, acc, db),
	}, nil
}

func (c *Client) queryEndpoint() string {
	if c.queryURL != "" {
		return c.queryURL
	}
	return fmt.Sprintf("%s/client/v4/accounts/%s/d1/database/%s/query",
		c.cfg.APIBase, url.PathEscape(c.cfg.AccountID), url.PathEscape(c.cfg.DatabaseID))
}

func (c *Client) timeTravelEndpoint() string {
	if c.timeTravelURL != "" {
		return c.timeTravelURL
	}
	return fmt.Sprintf("%s/client/v4/accounts/%s/d1/database/%s/time_travel/bookmark",
		c.cfg.APIBase, url.PathEscape(c.cfg.AccountID), url.PathEscape(c.cfg.DatabaseID))
}

func (c *Client) redactErr(err error) error {
	if err == nil || c.cfg.Redactor == nil {
		return err
	}
	return c.cfg.Redactor.RedactError(err)
}

func (c *Client) doJSON(ctx context.Context, method, endpoint string, body []byte, idempotent bool) ([]byte, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, MaxQueryTimeout)
	defer cancel()

	var lastErr error
	for attempt := 0; attempt < MaxRetryAttempts; attempt++ {
		var bodyReader io.Reader
		if body != nil {
			bodyReader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(reqCtx, method, endpoint, bodyReader)
		if err != nil {
			return nil, 0, c.redactErr(fmt.Errorf("d1: build request: %w", err))
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.cfg.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
		}

		resp, err := c.cfg.HTTPClient.Do(req)
		if err != nil {
			if !idempotent {
				lastErr = c.redactErr(fmt.Errorf("%w: d1: http request failed: %v", provider.ErrAmbiguousStep, err))
			} else {
				lastErr = c.redactErr(fmt.Errorf("d1: http request failed: %w", err))
			}
			if !idempotent || reqCtx.Err() != nil || attempt+1 >= MaxRetryAttempts {
				return nil, 0, lastErr
			}
			wait := time.Duration(100*(1<<attempt)) * time.Millisecond
			timer := time.NewTimer(wait)
			select {
			case <-reqCtx.Done():
				timer.Stop()
				return nil, 0, reqCtx.Err()
			case <-timer.C:
			}
			continue
		}
		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			if !idempotent {
				return nil, resp.StatusCode, c.redactErr(fmt.Errorf("%w: d1: read response: %v", provider.ErrAmbiguousStep, readErr))
			}
			return nil, resp.StatusCode, c.redactErr(fmt.Errorf("d1: read response: %w", readErr))
		}
		if len(respBytes) > maxRespBytes {
			return nil, resp.StatusCode, fmt.Errorf("d1: response exceeds %d bytes limit", maxRespBytes)
		}

		shouldRetry := resp.StatusCode == http.StatusTooManyRequests || (idempotent && resp.StatusCode >= 500 && resp.StatusCode < 600)
		if shouldRetry {
			if resp.StatusCode == http.StatusTooManyRequests {
				lastErr = c.redactErr(fmt.Errorf("%w: d1: http status %d: %s", provider.ErrDefiniteDBReject, resp.StatusCode, truncateMsg(respBytes)))
			} else {
				lastErr = c.redactErr(fmt.Errorf("d1: http status %d: %s", resp.StatusCode, truncateMsg(respBytes)))
			}
			if attempt+1 >= MaxRetryAttempts {
				return respBytes, resp.StatusCode, lastErr
			}
			wait := time.Duration(100*(1<<attempt)) * time.Millisecond
			if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
				if secs, pErr := strconv.Atoi(ra); pErr == nil && secs >= 0 {
					wait = time.Duration(secs) * time.Second
					if wait > 5*time.Second {
						wait = 5 * time.Second
					}
				}
			}
			timer := time.NewTimer(wait)
			select {
			case <-reqCtx.Done():
				timer.Stop()
				return nil, resp.StatusCode, reqCtx.Err()
			case <-timer.C:
			}
			continue
		}
		if !idempotent && resp.StatusCode >= 500 && resp.StatusCode < 600 {
			return respBytes, resp.StatusCode, c.redactErr(fmt.Errorf("%w: d1: http status %d: %s", provider.ErrAmbiguousStep, resp.StatusCode, truncateMsg(respBytes)))
		}
		return respBytes, resp.StatusCode, nil
	}
	return nil, 0, lastErr
}

func validateAPIBase(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("d1: invalid API base URL")
	}
	if u.User != nil {
		return fmt.Errorf("d1: API base URL must not contain userinfo")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("d1: API base URL must not contain query or fragment")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	isLoopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLoopback) {
		return fmt.Errorf("d1: API base URL must use https (http allowed only for loopback)")
	}
	return nil
}

func truncateMsg(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 512 {
		return s[:512]
	}
	return s
}

func formatAPIErrors(errs []APIMessage) string {
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		parts = append(parts, fmt.Sprintf("[%d] %s", e.Code, e.Message))
	}
	return strings.Join(parts, "; ")
}

func (c *Client) decodeAPIResponse(respBytes []byte, status int, kind string) (APIResponse, error) {
	var env APIResponse
	dec := json.NewDecoder(bytes.NewReader(respBytes))
	dec.UseNumber()
	if err := dec.Decode(&env); err != nil {
		if status < 200 || status >= 300 {
			return APIResponse{}, c.redactErr(fmt.Errorf("d1: http status %d: %s", status, truncateMsg(respBytes)))
		}
		return APIResponse{}, c.redactErr(fmt.Errorf("%w: d1: decode %s response: %v", provider.ErrAmbiguousStep, kind, err))
	}
	if !env.Success || status < 200 || status >= 300 {
		msg := formatAPIErrors(env.Errors)
		if msg == "" {
			msg = fmt.Sprintf("http status %d", status)
		}
		return APIResponse{}, c.redactErr(fmt.Errorf("%w: d1 %s error: %s", provider.ErrDefiniteDBReject, kind, msg))
	}
	return env, nil
}

// Query executes a single SQL statement against Cloudflare D1 REST API v4 (D1-01A).
func (c *Client) Query(ctx context.Context, sqlStmt string, params ...any) (QueryResult, error) {
	if err := ValidateStatementLimits(sqlStmt, len(params)); err != nil {
		return QueryResult{}, err
	}
	payload, err := json.Marshal(QueryRequest{SQL: sqlStmt, Params: params})
	if err != nil {
		return QueryResult{}, fmt.Errorf("d1: marshal query: %w", err)
	}
	respBytes, status, err := c.doJSON(ctx, http.MethodPost, c.queryEndpoint(), payload, false)
	if err != nil {
		return QueryResult{}, err
	}
	env, err := c.decodeAPIResponse(respBytes, status, "api")
	if err != nil {
		return QueryResult{}, err
	}
	if len(env.Result) == 0 {
		return QueryResult{Success: true}, nil
	}
	qr := env.Result[0]
	if !qr.Success {
		return qr, c.redactErr(fmt.Errorf("%w: d1 query failed", provider.ErrDefiniteDBReject))
	}
	return qr, nil
}

func normalizeBatchSQLPart(sqlStmt string) string {
	return strings.TrimRight(strings.TrimSpace(sqlStmt), ";")
}

func combinedBatchSQLSize(parts []string) int {
	nParts := 0
	combinedLen := 0
	for _, raw := range parts {
		if part := normalizeBatchSQLPart(raw); part != "" {
			if nParts > 0 {
				combinedLen += 3 // "\n;\n"
			}
			combinedLen += len(part)
			nParts++
		}
	}
	if nParts > 1 {
		combinedLen += 2 // "\n;"
	}
	return combinedLen
}

// Batch executes multiple SQL statements atomically via Cloudflare D1 REST API v4 (D1-01B).
// Each statement is validated locally against D1-03 and D1-90 before any HTTP call.
// Because D1 /query concatenates parameterless multi-statement batches with ';',
// mixing bind parameters across multiple statements in one batch fails closed.
func (c *Client) Batch(ctx context.Context, stmts []QueryRequest) ([]QueryResult, error) {
	if len(stmts) == 0 {
		return nil, nil
	}
	if len(stmts) == 1 {
		qr, err := c.Query(ctx, stmts[0].SQL, stmts[0].Params...)
		if err != nil {
			return nil, err
		}
		return []QueryResult{qr}, nil
	}

	var parts []string
	for i, st := range stmts {
		trimmed := normalizeBatchSQLPart(st.SQL)
		if trimmed == "" {
			continue
		}
		if err := ValidateStatementLimits(trimmed, len(st.Params)); err != nil {
			return nil, fmt.Errorf("d1 batch step %d: %w", i, err)
		}
		if len(st.Params) > 0 {
			return nil, fmt.Errorf("d1 batch step %d: Cloudflare D1 multi-statement HTTP batch does not support bound parameters mixed across concatenated statements", i)
		}
		parts = append(parts, trimmed)
	}
	if len(parts) == 0 {
		return nil, nil
	}
	// Join with newline before semicolon so a trailing -- line comment never comments out the separator.
	combined := strings.Join(parts, "\n;\n") + "\n;"
	if len(combined) > MaxStatementBytes {
		return nil, fmt.Errorf("%w: combined D1 batch SQL size %d bytes exceeds %d bytes (100 KB)", ErrLimitExceeded, len(combined), MaxStatementBytes)
	}

	payload, err := json.Marshal(QueryRequest{SQL: combined})
	if err != nil {
		return nil, fmt.Errorf("d1: marshal batch: %w", err)
	}
	respBytes, status, err := c.doJSON(ctx, http.MethodPost, c.queryEndpoint(), payload, false)
	if err != nil {
		return nil, err
	}
	env, err := c.decodeAPIResponse(respBytes, status, "batch")
	if err != nil {
		return nil, err
	}
	for i, qr := range env.Result {
		if !qr.Success {
			return env.Result, c.redactErr(fmt.Errorf("%w: d1 batch result %d failed", provider.ErrDefiniteDBReject, i))
		}
	}
	return env.Result, nil
}

// GetTimeTravelBookmark fetches the current Time Travel bookmark from Cloudflare D1 (D1-06).
func (c *Client) GetTimeTravelBookmark(ctx context.Context) (TimeTravelBookmark, error) {
	respBytes, status, err := c.doJSON(ctx, http.MethodGet, c.timeTravelEndpoint(), nil, true)
	if err != nil {
		return TimeTravelBookmark{}, err
	}
	var env timeTravelAPIResp
	if err := json.Unmarshal(respBytes, &env); err != nil {
		return TimeTravelBookmark{}, c.redactErr(fmt.Errorf("d1: decode time travel bookmark: %w", err))
	}
	if !env.Success || status < 200 || status >= 300 {
		return TimeTravelBookmark{}, c.redactErr(fmt.Errorf("d1: time travel bookmark error: %s", formatAPIErrors(env.Errors)))
	}
	return TimeTravelBookmark{
		DatabaseID: c.cfg.DatabaseID,
		Bookmark:   env.Result.Bookmark,
		CapturedAt: time.Now().UTC(),
		Source:     "time_travel_endpoint",
		Warning:    TimeTravelWarning,
	}, nil
}
