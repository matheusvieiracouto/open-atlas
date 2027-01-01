package secret_test

import (
	"testing"

	"stratum/pkg/secret"
)

// A12: Positional URL arguments (not just known flags) must be inspected for secrets and redacted.
func TestG12_A12_PositionalURLSecretsRejected(t *testing.T) {
	cases := [][]string{
		{"migrate", "apply", "libsql://host.example?authToken=SUPERSECRET"},
		{"schema", "inspect", "postgres://admin:SUPERSECRET@host/db"},
	}
	for _, args := range cases {
		if err := secret.ValidateCLIFlags(args); err == nil {
			t.Errorf("A12: expected error for positional secret args %v, got nil", args)
		}
	}
}
