// Package turso implements the pure-Go, zero-CGO Turso (turso://, engine Rust turso-db)
// provider for Stratum (Gate G11), reusing the Hrana v2 transport, remote lease lock,
// and Atlas-compatible revision store from pkg/provider/libsql.
package turso

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"stratum/pkg/provider"
	"stratum/pkg/provider/libsql"
	"stratum/pkg/secret"
)

const (
	EngineName          = "turso-db"
	EnvAuthTokenPrimary = "STRATUM_TURSO_AUTH_TOKEN"
	EnvAuthTokenTurso   = "TURSO_AUTH_TOKEN"
	EnvAPIToken         = "TURSO_API_TOKEN"
	EnvAuthTokenFile    = "STRATUM_TURSO_AUTH_TOKEN_FILE"
	EnvAuthTokenFileAlt = "TURSO_AUTH_TOKEN_FILE"
)

// DSN holds the parsed, secret-free Turso connection target (turso://...).
type DSN struct {
	Host      string
	Path      string
	Transport libsql.TransportKind
	HTTPBase  string
	WSURL     string
	SyncMode  bool
}

var forbiddenSecretParams = []string{
	"authtoken",
	"auth_token",
	"token",
	"api_token",
	"jwt",
	"password",
	"pass",
	"secret",
}

var forbiddenCGOParams = []string{
	"embedded_replica",
	"local_replica",
	"go-libsql",
}

// ParseDSN parses a turso:// URL (strictly distinct from libsql:// and d1:// — TRS-01),
// rejects secrets in URL/userinfo (TRS-05), and rejects CGO/go-libsql parameters (TRS-02).
func ParseDSN(raw string) (DSN, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DSN{}, fmt.Errorf("turso: empty DSN")
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "go-libsql") {
		return DSN{}, fmt.Errorf("%w: go-libsql requires CGO and is unsupported in pure-Go Stratum (TRS-02)", provider.ErrUnsupportedObject)
	}
	u, err := url.Parse(s)
	if err != nil {
		return DSN{}, fmt.Errorf("turso: invalid DSN format (expected turso://<host>)")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "turso" {
		return DSN{}, fmt.Errorf("turso: unsupported URL scheme %q (expected turso://; use libsql:// with the libsql provider — TRS-01)", scheme)
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass || u.User.Username() != "" {
			return DSN{}, fmt.Errorf("%w: credentials/userinfo are forbidden in turso:// URL (TRS-05); use %s or %s", provider.ErrSecretInCLIFlag, EnvAuthTokenTurso, EnvAuthTokenFile)
		}
	}
	if u.Host == "" {
		return DSN{}, fmt.Errorf("turso: DSN host is required (expected turso://<host>)")
	}

	q := u.Query()
	lowerQuery := make(map[string]string, len(q))
	for k, vals := range q {
		lk := strings.ToLower(strings.TrimSpace(k))
		for _, fp := range forbiddenCGOParams {
			if lk == fp {
				return DSN{}, fmt.Errorf("%w: parameter %q requires CGO and is unsupported in pure-Go Stratum (TRS-02)", provider.ErrUnsupportedObject, k)
			}
		}
		for _, sp := range forbiddenSecretParams {
			if lk == sp {
				return DSN{}, fmt.Errorf("%w: auth token parameter %q is forbidden in turso:// URL (TRS-05); use %s or %s", provider.ErrSecretInCLIFlag, k, EnvAuthTokenTurso, EnvAuthTokenFile)
			}
		}
		if len(vals) > 0 {
			lowerQuery[lk] = vals[len(vals)-1]
		}
	}

	basePath := strings.TrimRight(u.Path, "/")
	tlsMode := strings.ToLower(strings.TrimSpace(lowerQuery["tls"]))
	useInsecure := tlsMode == "0" || tlsMode == "false" || tlsMode == "off"

	out := DSN{
		Host:      u.Host,
		Path:      basePath,
		Transport: libsql.TransportHTTP,
	}
	if useInsecure {
		if !libsql.IsLoopbackHost(u.Host) && !libsql.AllowInsecureHTTP() {
			return DSN{}, fmt.Errorf("turso: insecure plaintext HTTP/WS is forbidden for non-loopback host %q (set %s=1 to override)", u.Host, libsql.EnvAllowInsecureHTTP)
		}
		out.HTTPBase = "http://" + u.Host + basePath
		out.WSURL = "ws://" + u.Host + basePath
	} else {
		out.HTTPBase = "https://" + u.Host + basePath
		out.WSURL = "wss://" + u.Host + basePath
	}
	tr := strings.ToLower(strings.TrimSpace(lowerQuery["transport"]))
	if tr == "ws" || tr == "websocket" {
		out.Transport = libsql.TransportWS
	}
	syncVal := strings.ToLower(strings.TrimSpace(lowerQuery["sync"]))
	syncURLRaw := strings.TrimSpace(lowerQuery["sync_url"])
	if syncURLRaw != "" {
		su, sErr := url.Parse(syncURLRaw)
		if sErr != nil {
			return DSN{}, fmt.Errorf("turso: invalid sync_url format")
		}
		syncScheme := strings.ToLower(strings.TrimSpace(su.Scheme))
		if syncScheme != "libsql" && syncScheme != "turso" && syncScheme != "https" && syncScheme != "http" && syncScheme != "wss" && syncScheme != "ws" {
			return DSN{}, fmt.Errorf("turso: unsupported sync_url scheme %q", su.Scheme)
		}
		if su.User != nil {
			return DSN{}, fmt.Errorf("%w: credentials/userinfo are forbidden in sync_url (TRS-05)", provider.ErrSecretInCLIFlag)
		}
		for sk := range su.Query() {
			lsk := strings.ToLower(strings.TrimSpace(sk))
			for _, sp := range forbiddenSecretParams {
				if lsk == sp {
					return DSN{}, fmt.Errorf("%w: auth token parameter %q is forbidden in sync_url (TRS-05)", provider.ErrSecretInCLIFlag, sk)
				}
			}
		}
		out.SyncMode = true
	} else if syncVal == "1" || syncVal == "true" {
		out.SyncMode = true
	}
	return out, nil
}

// ToLibSQLDSN converts a validated Turso DSN into the underlying Hrana v2 transport DSN.
func (d DSN) ToLibSQLDSN() libsql.DSN {
	return libsql.DSN{
		Scheme:    "turso",
		Host:      d.Host,
		Path:      d.Path,
		Transport: d.Transport,
		HTTPBase:  d.HTTPBase,
		WSURL:     d.WSURL,
	}
}

// ResolveToken resolves the Turso auth token from environment variables or a 0600 regular file
// (reusing libsql.ReadTokenFile with O_NOFOLLOW + O_NONBLOCK) and registers it in redactor (TRS-05).
func ResolveToken(redactor *secret.Redactor) (string, error) {
	for _, envKey := range []string{EnvAuthTokenPrimary, EnvAuthTokenTurso, EnvAPIToken, libsql.EnvAuthTokenPrimary, libsql.EnvAuthTokenLibSQL} {
		if val, ok := os.LookupEnv(envKey); ok && strings.TrimSpace(val) != "" {
			tok := strings.TrimSpace(val)
			if redactor != nil {
				redactor.Register(tok)
			}
			return tok, nil
		}
	}
	for _, fileEnv := range []string{EnvAuthTokenFile, EnvAuthTokenFileAlt, libsql.EnvAuthTokenFile, libsql.EnvAuthTokenFileAlt} {
		if p, ok := os.LookupEnv(fileEnv); ok && strings.TrimSpace(p) != "" {
			return libsql.ReadTokenFile(strings.TrimSpace(p), redactor)
		}
	}
	return "", nil
}

// ReadTokenFile reads a Turso auth token from a 0600 regular file (rejecting symlinks and FIFOs).
func ReadTokenFile(path string, redactor *secret.Redactor) (string, error) {
	return libsql.ReadTokenFile(path, redactor)
}

// PITRChecklist returns the documented Turso Point-In-Time Recovery checklist (--from-db --timestamp, TRS-06).
func PITRChecklist(dbName, timestampRFC3339 string) string {
	if strings.TrimSpace(dbName) == "" {
		dbName = "<db-name>"
	}
	if strings.TrimSpace(timestampRFC3339) == "" {
		timestampRFC3339 = "<YYYY-MM-DDTHH:MM:SSZ>"
	}
	return fmt.Sprintf(
		"Checklist Turso PITR (TRS-06 — turso:// não suporta VACUUM INTO local):\n"+
			"1. Registre o timestamp UTC antes da migração: %s\n"+
			"2. Confirme retenção PITR ativa no plano Turso para o banco %q\n"+
			"3. Para restaurar em novo banco (não destrutivo), execute:\n"+
			"   turso db create %s-recovery --from-db %s --timestamp %s\n"+
			"4. Valide o schema restaurado antes de redirecionar tráfego.",
		timestampRFC3339, dbName, dbName, dbName, timestampRFC3339,
	)
}
