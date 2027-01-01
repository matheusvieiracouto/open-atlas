package secret

import (
	"strings"
	"testing"
)

func TestReview7_LibpqSpacedPasswordBlockedAndRedacted(t *testing.T) {
	cases := []string{
		"host=localhost user=app password = SUPER_SECRET_PW dbname=test",
		"host=localhost user=app sslpassword = TLS_SECRET dbname=test",
		"host=localhost user=app passfile = /etc/pgpass dbname=test",
	}
	for _, dsn := range cases {
		red := NewRedactor()
		if err := ValidateCLIFlagsWithRedactor([]string{"--url", dsn}, red); err == nil {
			t.Fatalf("expected ValidateCLIFlagsWithRedactor to reject %q", dsn)
		}
		out := red.Redact("connection failed: " + dsn)
		if strings.Contains(out, "SUPER_SECRET_PW") || strings.Contains(out, "TLS_SECRET") || strings.Contains(out, "/etc/pgpass") {
			t.Fatalf("expected secret redacted from %q, got %q", dsn, out)
		}
	}
}
