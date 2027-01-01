package registry

import (
	"errors"
	"strings"
	"testing"

	"stratum/pkg/provider"
)

func TestDetectDialect(t *testing.T) {
	cases := []struct {
		name    string
		uris    []string
		want    string
		wantErr error
	}{
		{"default file only", []string{"file://schema.hcl"}, "sqlite", nil},
		{"sqlite url", []string{"sqlite://app.db", "file://schema.hcl"}, "sqlite", nil},
		{"sqlite3 url", []string{"sqlite3://app.db"}, "sqlite", nil},
		{"postgres url", []string{"postgres://localhost:5432/db", "file://schema.sql"}, "postgres", nil},
		{"postgresql url", []string{"postgresql://localhost/db?sslmode=disable"}, "postgres", nil},
		{"libsql url", []string{"libsql://db.turso.io"}, "libsql", nil},
		{"libsql with sqlite dev url", []string{"libsql://db.turso.io", "sqlite://file?mode=memory"}, "libsql", nil},
		{"d1 url", []string{"d1://account/db"}, "d1", nil},
		{"d1 with sqlite dev url", []string{"d1://account/db", "sqlite://file?mode=memory"}, "d1", nil},
		{"mixed sqlite and postgres", []string{"sqlite://a.db", "postgres://localhost/b"}, "", errors.New("mistura")},
		{"mixed libsql and d1", []string{"libsql://a", "d1://acc/db"}, "", errors.New("mistura")},
		{"atlas cloud rejected", []string{"atlas://org/repo"}, "", provider.ErrOutOfScopeCloud},
		{"turso url", []string{"turso://db.turso.io"}, "turso", nil},
		{"turso with sqlite dev url", []string{"turso://db.turso.io", "sqlite://file?mode=memory"}, "turso", nil},
		{"mixed turso and libsql", []string{"turso://a", "libsql://b"}, "", errors.New("mistura")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DetectDialect(tc.uris...)
			if tc.wantErr != nil {
				if err == nil {
					t.Fatalf("expected error, got dialect=%q", got)
				}
				if errors.Is(tc.wantErr, provider.ErrOutOfScopeCloud) && !errors.Is(err, provider.ErrOutOfScopeCloud) {
					t.Fatalf("expected ErrOutOfScopeCloud, got %v", err)
				}
				if errors.Is(tc.wantErr, provider.ErrUnsupportedObject) && !errors.Is(err, provider.ErrUnsupportedObject) {
					t.Fatalf("expected ErrUnsupportedObject, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOpenProviderAndExtensionSlots(t *testing.T) {
	active := map[string]string{
		"sqlite":   "sqlite",
		"postgres": "postgres",
		"libsql":   "sqlite",
		"d1":       "sqlite",
		"turso":    "sqlite",
	}
	for name, wantDialect := range active {
		p, err := OpenProvider(name)
		if err != nil {
			t.Fatalf("OpenProvider(%q): %v", name, err)
		}
		if p.Dialect() != wantDialect {
			t.Fatalf("OpenProvider(%q) dialect = %q, want %q", name, p.Dialect(), wantDialect)
		}
		if p.Name() != name {
			t.Fatalf("OpenProvider(%q) name = %q", name, p.Name())
		}
	}
	for _, remote := range []string{"libsql", "d1", "turso"} {
		sp, ok := Spec(remote)
		if !ok {
			t.Fatalf("expected Spec(%q) to exist", remote)
		}
		if sp.SupportsDirectDev {
			t.Fatalf("expected %q SupportsDirectDev=false", remote)
		}
	}
}

func TestDialectForURI_UnknownSchemeDoesNotLeakSecret(t *testing.T) {
	uri := "unknown://my-db.example?authToken=" + "SECRET_TOKEN_XYZ"
	_, err := DialectForURI(uri)
	if err == nil {
		t.Fatal("expected error for unknown://")
	}
	if strings.Contains(err.Error(), "SECRET_TOKEN_XYZ") {
		t.Fatalf("authToken leaked in DialectForURI error: %v", err)
	}
}
