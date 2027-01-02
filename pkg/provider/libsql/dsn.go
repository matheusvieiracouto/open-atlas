package libsql

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"runtime"
	"strings"
	"syscall"

	"stratum/pkg/provider"
	"stratum/pkg/secret"
)

const (
	EnvAuthTokenPrimary = "STRATUM_LIBSQL_AUTH_TOKEN"
	EnvAuthTokenLibSQL  = "LIBSQL_AUTH_TOKEN"
	EnvAuthTokenTurso   = "TURSO_AUTH_TOKEN"
	EnvAuthTokenFile         = "STRATUM_LIBSQL_AUTH_TOKEN_FILE"
	EnvAuthTokenFileAlt      = "LIBSQL_AUTH_TOKEN_FILE"
	EnvAuthTokenTursoFile    = "STRATUM_TURSO_AUTH_TOKEN_FILE"
	EnvAuthTokenTursoFileAlt = "TURSO_AUTH_TOKEN_FILE"
	EnvAllowInsecureHTTP     = "STRATUM_ALLOW_INSECURE_HTTP"
	maxTokenFileBytes        = 8192
)

// IsLoopbackHost reports whether hostport targets a loopback interface (localhost, 127.0.0.0/8, ::1).
func IsLoopbackHost(hostport string) bool {
	h := strings.TrimSpace(hostport)
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// AllowInsecureHTTP reports whether plaintext HTTP/WS is explicitly enabled for non-loopback hosts.
func AllowInsecureHTTP() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvAllowInsecureHTTP)))
	return v == "1" || v == "true" || v == "yes"
}

// TransportKind selects HTTP (/v2/pipeline) or RFC 6455 WebSocket (hrana-json).
type TransportKind string

const (
	TransportHTTP TransportKind = "hrana-http"
	TransportWS   TransportKind = "hrana-ws"
)

// DSN holds the parsed, secret-free libSQL connection target.
type DSN struct {
	Scheme    string
	Host      string
	Path      string
	Transport TransportKind
	HTTPBase  string // e.g. "https://db.turso.io" or "http://127.0.0.1:8080"
	WSURL     string // e.g. "wss://db.turso.io" or "ws://127.0.0.1:8080"
}

var forbiddenReplicaParams = []string{
	"sync_url",
	"syncurl",
	"embedded_replica",
	"local_replica",
	"go-libsql",
	"sync_interval",
}

var forbiddenSecretParams = []string{
	"authtoken",
	"auth_token",
	"token",
	"jwt",
	"password",
	"pass",
	"secret",
}

// ParseDSN validates and parses libsql://, http://, https://, ws://, wss:// DSNs.
// Rejects auth tokens in query params or userinfo (LIB-05) and rejects embedded
// replica parameters requiring CGO / go-libsql (LIB-90).
func ParseDSN(raw string) (DSN, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DSN{}, fmt.Errorf("libsql: empty DSN")
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "go-libsql") {
		return DSN{}, fmt.Errorf("%w: embedded replicas via go-libsql require CGO and are outside Stratum's pure-Go static binary scope (LIB-90)", provider.ErrUnsupportedObject)
	}
	u, err := url.Parse(s)
	if err != nil {
		return DSN{}, fmt.Errorf("libsql: invalid DSN format (check scheme and host)")
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass || u.User.Username() != "" {
			return DSN{}, fmt.Errorf("%w: credentials/userinfo are forbidden in libSQL URL; use env var or 0600 file", provider.ErrSecretInCLIFlag)
		}
	}
	q := u.Query()
	for k := range q {
		lk := strings.ToLower(strings.TrimSpace(k))
		for _, fp := range forbiddenReplicaParams {
			if lk == fp {
				return DSN{}, fmt.Errorf("%w: parameter %q (embedded/local replica) requires CGO/go-libsql and is unsupported in pure-Go Stratum (LIB-90)", provider.ErrUnsupportedObject, k)
			}
		}
		for _, sp := range forbiddenSecretParams {
			if lk == sp {
				return DSN{}, fmt.Errorf("%w: auth token parameter %q is forbidden in libSQL URL (LIB-05); use %s or %s", provider.ErrSecretInCLIFlag, k, EnvAuthTokenPrimary, EnvAuthTokenFile)
			}
		}
	}

	scheme := strings.ToLower(u.Scheme)
	if u.Host == "" {
		return DSN{}, fmt.Errorf("libsql: DSN host is required (got %q)", scheme+"://")
	}

	lowerQuery := make(map[string]string, len(q))
	for k, vals := range q {
		if len(vals) > 0 {
			lowerQuery[strings.ToLower(strings.TrimSpace(k))] = vals[len(vals)-1]
		}
	}
	transportOverride := strings.ToLower(strings.TrimSpace(lowerQuery["transport"]))
	basePath := strings.TrimRight(u.Path, "/")

	out := DSN{
		Scheme: scheme,
		Host:   u.Host,
		Path:   basePath,
	}

	checkInsecure := func() error {
		if !IsLoopbackHost(u.Host) && !AllowInsecureHTTP() {
			return fmt.Errorf("libsql: insecure plaintext HTTP/WS is forbidden for non-loopback host %q (set %s=1 to override)", u.Host, EnvAllowInsecureHTTP)
		}
		return nil
	}

	switch scheme {
	case "libsql":
		tlsMode := strings.ToLower(strings.TrimSpace(lowerQuery["tls"]))
		useInsecure := tlsMode == "0" || tlsMode == "false" || tlsMode == "off"
		if useInsecure {
			if err := checkInsecure(); err != nil {
				return DSN{}, err
			}
			out.HTTPBase = "http://" + u.Host + basePath
			out.WSURL = "ws://" + u.Host + basePath
		} else {
			out.HTTPBase = "https://" + u.Host + basePath
			out.WSURL = "wss://" + u.Host + basePath
		}
		if transportOverride == "ws" || transportOverride == "websocket" {
			out.Transport = TransportWS
		} else {
			out.Transport = TransportHTTP
		}
	case "https":
		out.HTTPBase = "https://" + u.Host + basePath
		out.WSURL = "wss://" + u.Host + basePath
		out.Transport = TransportHTTP
	case "http":
		if err := checkInsecure(); err != nil {
			return DSN{}, err
		}
		out.HTTPBase = "http://" + u.Host + basePath
		out.WSURL = "ws://" + u.Host + basePath
		out.Transport = TransportHTTP
	case "wss":
		out.HTTPBase = "https://" + u.Host + basePath
		out.WSURL = "wss://" + u.Host + basePath
		out.Transport = TransportWS
	case "ws":
		if err := checkInsecure(); err != nil {
			return DSN{}, err
		}
		out.HTTPBase = "http://" + u.Host + basePath
		out.WSURL = "ws://" + u.Host + basePath
		out.Transport = TransportWS
	default:
		return DSN{}, fmt.Errorf("libsql: unsupported URL scheme %q (expected libsql://, https://, http://, wss://, ws://)", scheme)
	}
	return out, nil
}

// ResolveToken loads the libSQL auth token from environment variables or a 0600 file
// (rejecting symlinks via O_NOFOLLOW on Unix and group/world permissions) and registers
// it in redactor so it is never emitted in logs or errors (LIB-05).
// Returns ("", nil) when no token is configured (e.g. local unauthenticated sqld/httptest).
func ResolveToken(redactor *secret.Redactor) (string, error) {
	for _, envKey := range []string{EnvAuthTokenPrimary, EnvAuthTokenLibSQL, EnvAuthTokenTurso} {
		if val, ok := os.LookupEnv(envKey); ok && strings.TrimSpace(val) != "" {
			tok := strings.TrimSpace(val)
			if redactor != nil {
				redactor.Register(tok)
			}
			return tok, nil
		}
	}
	for _, fileEnv := range []string{EnvAuthTokenFile, EnvAuthTokenFileAlt, EnvAuthTokenTursoFile, EnvAuthTokenTursoFileAlt} {
		if p, ok := os.LookupEnv(fileEnv); ok && strings.TrimSpace(p) != "" {
			return ReadTokenFile(strings.TrimSpace(p), redactor)
		}
	}
	return "", nil
}

// ReadTokenFile reads an auth token from a file, enforcing 0600 permissions on POSIX
// and rejecting symlinks (O_NOFOLLOW) to prevent TOCTOU file swaps.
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
		return "", fmt.Errorf("libsql: stat token file %q: %v", path, err)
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
		return "", fmt.Errorf("libsql: read token file %q: %v", path, err)
	}
	if len(raw) > maxTokenFileBytes {
		return "", fmt.Errorf("libsql: token file %q exceeds %d bytes", path, maxTokenFileBytes)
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

// PITRChecklist returns the documented Turso Point-In-Time Recovery checklist for
// libSQL databases before destructive or non-trivial migrations (LIB-06).
func PITRChecklist(dbName, timestampRFC3339 string) string {
	if strings.TrimSpace(dbName) == "" {
		dbName = "<db-name>"
	}
	if strings.TrimSpace(timestampRFC3339) == "" {
		timestampRFC3339 = "<YYYY-MM-DDTHH:MM:SSZ>"
	}
	return fmt.Sprintf(
		"Checklist Turso PITR (LIB-06 — libSQL não suporta VACUUM INTO local):\n"+
			"1. Registre o timestamp UTC antes da migração: %s\n"+
			"2. Verifique retenção PITR ativa no plano Turso para o banco %q\n"+
			"3. Para restaurar em novo banco (não destrutivo), execute:\n"+
			"   turso db create %s-recovery --from-db %s --timestamp %s\n"+
			"4. Valide o schema restaurado antes de apontar a aplicação.",
		timestampRFC3339, dbName, dbName, dbName, timestampRFC3339,
	)
}
