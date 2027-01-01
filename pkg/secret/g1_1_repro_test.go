package secret_test

import (
	"testing"

	"stratum/pkg/secret"
)

// Reproduces item 16 (Q-012): ValidateCLIFlags must inspect --dev-url, --to, and URL userinfo passwords.
func TestRepro_ValidateCLIFlagsCoversAllDSNFlagsAndUserinfo(t *testing.T) {
	cases := [][]string{
		{"--dev-url", "postgres://user:s3cr3t@localhost:5432/db"},
		{"--to", "libsql://example.turso.io?authToken=abc"},
		{"--url=postgres://admin:hunter2@localhost:5432/db"},
	}
	for _, args := range cases {
		if err := secret.ValidateCLIFlags(args); err == nil {
			t.Errorf("expected error for args %v, got nil", args)
		}
	}
}
