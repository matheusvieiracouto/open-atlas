package secret

import (
	"errors"
	"strings"
	"testing"
)

func TestR5_Secret_FormatFlagURLAndExtractedSecretRedaction(t *testing.T) {
	// BUG-CORE-07 (1): --format with a URL containing credentials must NOT bypass checkRemoteURLSecret.
	r1 := NewRedactor()
	err := ValidateCLIFlagsWithRedactor([]string{"--format", "postgres://admin:" + "super_secret_pw" + "@db.example.com/app"}, r1)
	if !errors.Is(err, ErrTokenInCLIFlag) {
		t.Fatalf("expected ErrTokenInCLIFlag for --format with credential URL, got %v", err)
	}
	// BUG-CORE-07 (2): Extracted password must be registered separately so standalone mentions are redacted.
	msg := r1.Redact("auth failed for secret super_secret_pw on host")
	if strings.Contains(msg, "super_secret_pw") {
		t.Fatalf("expected standalone extracted password to be redacted, got %q", msg)
	}

	// Normal Go template --format without :// must still pass.
	r2 := NewRedactor()
	if err := ValidateCLIFlagsWithRedactor([]string{"--format", "{{ json . }}"}, r2); err != nil {
		t.Fatalf("expected normal --format template to pass, got %v", err)
	}
}
