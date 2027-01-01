package secret

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"stratum/pkg/plan"
)

func TestSecret_ResolveEnvAndFile0600(t *testing.T) {
	t.Setenv("STRATUM_TEST_SECRET", "super-secret-value-123")
	red := NewRedactor()

	val, err := Resolve(plan.SecretRef{Source: "env", Key: "STRATUM_TEST_SECRET"}, red)
	if err != nil {
		t.Fatalf("Resolve env: %v", err)
	}
	if val != "super-secret-value-123" {
		t.Fatalf("unexpected value: %q", val)
	}

	tmp := t.TempDir()
	secFile := filepath.Join(tmp, "token.txt")
	if err := os.WriteFile(secFile, []byte("file-secret-xyz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fval, err := Resolve(plan.SecretRef{Source: "file", Key: secFile}, red)
	if err != nil {
		t.Fatalf("Resolve file 0600: %v", err)
	}
	if fval != "file-secret-xyz" {
		t.Fatalf("unexpected file value: %q", fval)
	}

	// Test redaction in DisplaySQL / ReverseSQL / logs
	displaySQL := "ALTER ROLE app PASSWORD 'super-secret-value-123'; -- token file-secret-xyz"
	redacted := red.Redact(displaySQL)
	if strings.Contains(redacted, "super-secret-value-123") || strings.Contains(redacted, "file-secret-xyz") {
		t.Fatalf("redaction leaked secret: %s", redacted)
	}
	if !strings.Contains(redacted, RedactedPlaceholder) {
		t.Fatalf("expected %s placeholder, got %s", RedactedPlaceholder, redacted)
	}
}

func TestSecret_RejectsWorldReadableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SKIP-WIN-POSIX-MODE: POSIX file mode bits not applicable on Windows")
	}
	tmp := t.TempDir()
	badFile := filepath.Join(tmp, "bad.txt")
	if err := os.WriteFile(badFile, []byte("leak"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(plan.SecretRef{Source: "file", Key: badFile}, nil); !errors.Is(err, ErrInsecureFileMode) {
		t.Fatalf("expected ErrInsecureFileMode, got %v", err)
	}
}

func TestSecret_RejectsRemoteTokenInCLIFlag(t *testing.T) {
	cases := [][]string{
		{"migrate", "apply", "--auth-token", "abc123"},
		{"migrate", "apply", "--token=abc123"},
		{"migrate", "apply", "--cloudflare-api-token=xyz"},
		{"migrate", "apply", "--url", "libsql://db.turso.io?authToken=eyJ123"},
		{"migrate", "apply", "-u=turso://db.turso.io?token=eyJ123"},
	}
	for _, tc := range cases {
		if err := ValidateCLIFlags(tc); !errors.Is(err, ErrTokenInCLIFlag) {
			t.Errorf("ValidateCLIFlags(%v) = %v; want ErrTokenInCLIFlag", tc, err)
		}
	}

	safe := []string{"migrate", "apply", "--url", "sqlite://app.db", "--expect-plan-hash", "sha256:abc"}
	if err := ValidateCLIFlags(safe); err != nil {
		t.Errorf("ValidateCLIFlags(safe) unexpectedly failed: %v", err)
	}
}
