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

func TestReview1_Secret_ResolveFileRejectsSymlinkAndOversize(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SKIP-WIN-POSIX-MODE: POSIX O_NOFOLLOW semantics")
	}
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.tok")
	if err := os.WriteFile(realFile, []byte("super-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(dir, "link.tok")
	if err := os.Symlink(realFile, linkFile); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(plan.SecretRef{Source: "file", Key: linkFile}, nil); err == nil {
		t.Fatal("expected Resolve to reject symlink file via O_NOFOLLOW")
	}

	bigFile := filepath.Join(dir, "big.tok")
	if err := os.WriteFile(bigFile, []byte(strings.Repeat("A", 9000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(plan.SecretRef{Source: "file", Key: bigFile}, nil); !errors.Is(err, ErrInsecureFileMode) {
		t.Fatalf("expected ErrInsecureFileMode for oversized secret file, got %v", err)
	}
}

func TestReview1_Secret_RemoteURLUserinfoAndCloudflareParam(t *testing.T) {
	cases := [][]string{
		{"--url", "libsql://mysecret@db.turso.io"},
		{"--url", "turso://mysecret@db.turso.io"},
		{"--url", "d1://acc/db?cloudflare_api_token=cf-secret"},
	}
	for _, args := range cases {
		if err := ValidateCLIFlags(args); !errors.Is(err, ErrTokenInCLIFlag) {
			t.Errorf("ValidateCLIFlags(%v) expected ErrTokenInCLIFlag, got %v", args, err)
		}
	}
	// PostgreSQL username-only without password remains valid.
	if err := ValidateCLIFlags([]string{"--url", "postgres://postgres@localhost:5432/app"}); err != nil {
		t.Fatalf("postgres username-only URL should remain allowed, got %v", err)
	}
}
