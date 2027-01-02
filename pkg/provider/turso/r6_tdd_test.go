package turso

import (
	"os"
	"path/filepath"
	"testing"

	"stratum/pkg/provider/libsql"
)

func TestR6_Turso_NonLoopbackPlaintextTLSGuard(t *testing.T) {
	t.Setenv(libsql.EnvAllowInsecureHTTP, "")

	if _, err := ParseDSN("turso://127.0.0.1:8080?tls=0"); err != nil {
		t.Fatalf("expected loopback tls=0 allowed: %v", err)
	}
	if _, err := ParseDSN("turso://prod-org.turso.io?tls=0"); err == nil {
		t.Fatalf("expected non-loopback turso tls=0 rejected without override")
	}

	t.Setenv(libsql.EnvAllowInsecureHTTP, "1")
	if _, err := ParseDSN("turso://sqld.internal:8080?tls=0"); err != nil {
		t.Fatalf("expected override to allow non-loopback turso tls=0: %v", err)
	}
}

func TestR6_Turso_TokenEnvSymmetry(t *testing.T) {
	t.Setenv(EnvAuthTokenPrimary, "")
	t.Setenv(EnvAuthTokenTurso, "")
	t.Setenv(EnvAPIToken, "")
	t.Setenv(EnvAuthTokenFile, "")
	t.Setenv(EnvAuthTokenFileAlt, "")
	t.Setenv(libsql.EnvAuthTokenPrimary, "")
	t.Setenv(libsql.EnvAuthTokenFile, "")

	t.Setenv(libsql.EnvAuthTokenLibSQL, "tok-from-libsql-env")
	tok, err := ResolveToken(nil)
	if err != nil {
		t.Fatalf("ResolveToken LIBSQL_AUTH_TOKEN fallback: %v", err)
	}
	if tok != "tok-from-libsql-env" {
		t.Fatalf("expected tok-from-libsql-env, got %q", tok)
	}

	t.Setenv(libsql.EnvAuthTokenLibSQL, "")
	tokFile := filepath.Join(t.TempDir(), "libsql.tok")
	if err := os.WriteFile(tokFile, []byte("tok-from-libsql-file\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	t.Setenv(libsql.EnvAuthTokenFileAlt, tokFile)
	tok, err = ResolveToken(nil)
	if err != nil {
		t.Fatalf("ResolveToken LIBSQL_AUTH_TOKEN_FILE fallback: %v", err)
	}
	if tok != "tok-from-libsql-file" {
		t.Fatalf("expected tok-from-libsql-file, got %q", tok)
	}
}
