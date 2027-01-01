// Package registry provides lightweight URL-scheme dialect detection and provider
// resolution for Stratum (SQLite, PostgreSQL, libSQL, Cloudflare D1, and reserved
// extension slots such as Turso).
package registry

import (
	"fmt"
	"net/url"
	"strings"

	"stratum/pkg/provider"
	"stratum/pkg/provider/d1"
	"stratum/pkg/provider/libsql"
	"stratum/pkg/provider/postgres"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/provider/turso"
)

// DialectSpec describes a registered database dialect or reserved extension slot.
type DialectSpec struct {
	Dialect           string
	Schemes           []string
	SupportsDirectDev bool
	New               func() provider.Provider
	UnavailableMsg    string
}

var specs = []DialectSpec{
	{
		Dialect:           "sqlite",
		Schemes:           []string{"sqlite", "sqlite3"},
		SupportsDirectDev: true,
		New:               func() provider.Provider { return sqlite.New() },
	},
	{
		Dialect:           "postgres",
		Schemes:           []string{"postgres", "postgresql"},
		SupportsDirectDev: true,
		New:               func() provider.Provider { return postgres.New() },
	},
	{
		Dialect:           "libsql",
		Schemes:           []string{"libsql"},
		SupportsDirectDev: false,
		New:               func() provider.Provider { return libsql.New() },
	},
	{
		Dialect:           "d1",
		Schemes:           []string{"d1"},
		SupportsDirectDev: false,
		New:               func() provider.Provider { return d1.New() },
	},
	{
		Dialect:           "turso",
		Schemes:           []string{"turso"},
		SupportsDirectDev: false,
		New:               func() provider.Provider { return turso.New() },
	},
}

// Specs returns a copy of all registered dialect specifications (active + extension slots).
func Specs() []DialectSpec {
	out := make([]DialectSpec, len(specs))
	copy(out, specs)
	return out
}

// Spec looks up a dialect specification by canonical dialect name (case-insensitive).
func Spec(dialect string) (DialectSpec, bool) {
	d := strings.ToLower(strings.TrimSpace(dialect))
	for _, s := range specs {
		if s.Dialect == d {
			return s, true
		}
	}
	return DialectSpec{}, false
}

// OpenProvider instantiates the provider for a canonical dialect name.
func OpenProvider(dialect string) (provider.Provider, error) {
	sp, ok := Spec(dialect)
	if !ok {
		return nil, fmt.Errorf("registry: dialeto desconhecido %q (suportados: sqlite, postgres, libsql, d1, turso)", dialect)
	}
	if sp.New == nil {
		return nil, fmt.Errorf("%w: %s", provider.ErrUnsupportedObject, sp.UnavailableMsg)
	}
	return sp.New(), nil
}

// SchemeOf extracts the lowercase URI scheme (before "://"), or "" if absent.
func SchemeOf(rawURI string) string {
	s := strings.TrimSpace(rawURI)
	idx := strings.Index(s, "://")
	if idx <= 0 {
		return ""
	}
	return strings.ToLower(s[:idx])
}

// DialectForURI returns the canonical dialect for a live DB URI scheme, or "" for
// dialect-agnostic URIs (file://, external://, plain paths, empty).
// Returns an error for atlas:// (local-only policy) or reserved extension slots.
func DialectForURI(rawURI string) (string, error) {
	s := strings.TrimSpace(rawURI)
	if s == "" {
		return "", nil
	}
	scheme := SchemeOf(s)
	if scheme == "" {
		if strings.EqualFold(s, ":memory:") {
			return "sqlite", nil
		}
		return "", nil
	}
	if scheme == "atlas" {
		return "", fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
	}
	if scheme == "file" || scheme == "external" || scheme == "env" {
		return "", nil
	}
	if scheme == "docker" {
		u, uErr := url.Parse(s)
		if uErr != nil {
			return "", fmt.Errorf("registry: URL docker:// inválida: %v", uErr)
		}
		engine := strings.ToLower(u.Hostname())
		if engine == "postgres" || engine == "postgresql" {
			return "postgres", nil
		}
		return "", fmt.Errorf("registry: docker:// suporta apenas postgres (recebido %q)", engine)
	}
	for _, sp := range specs {
		for _, sc := range sp.Schemes {
			if sc == scheme {
				if sp.New == nil {
					safeURI := scheme + "://..."
					if u, uErr := url.Parse(rawURI); uErr == nil && u.Host != "" {
						safeURI = scheme + "://" + u.Host
					}
					return "", fmt.Errorf("%w: %s (destino %q)", provider.ErrUnsupportedObject, sp.UnavailableMsg, safeURI)
				}
				return sp.Dialect, nil
			}
		}
	}
	return "", fmt.Errorf("registry: esquema de URL não suportado %q (suportados: sqlite://, sqlite3://, postgres://, postgresql://, libsql://, d1://, turso://, docker://, file://, external://)", scheme+"://")
}

// IsLiveDBScheme returns true if rawURI targets a live database (sqlite://, postgres://, libsql://, d1://, etc.).
func IsLiveDBScheme(rawURI string) bool {
	if SchemeOf(rawURI) == "docker" {
		return false
	}
	d, err := DialectForURI(rawURI)
	return err == nil && d != ""
}

// DetectDialect resolves the single canonical dialect across a set of CLI URIs
// (--url, --from, --to, --dev-url). Allows pairing a SQLite-compatible remote
// provider (libsql or d1) with a local sqlite:// dev DB; fails closed on any
// incompatible mix (e.g., sqlite + postgres, or libsql + d1).
func DetectDialect(uris ...string) (string, error) {
	detected := ""
	for _, u := range uris {
		d, err := DialectForURI(u)
		if err != nil {
			return "", err
		}
		if d == "" {
			continue
		}
		if detected != "" && detected != d {
			// Remote SQLite-compatible providers (libsql, d1) may use sqlite:// as local --dev-url.
			if detected == "sqlite" && (d == "libsql" || d == "d1" || d == "turso") {
				detected = d
				continue
			}
			if (detected == "libsql" || detected == "d1" || detected == "turso") && d == "sqlite" {
				continue
			}
			return "", fmt.Errorf("registry: mistura de dialetos incompatíveis (%s vs %s) nas URLs informadas", detected, d)
		}
		detected = d
	}
	if detected == "" {
		return "sqlite", nil
	}
	return detected, nil
}
