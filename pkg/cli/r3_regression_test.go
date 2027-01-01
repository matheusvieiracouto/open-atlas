package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestG13_R3_DuplicateConfigFlagRejected verifies that duplicate --config / -c flags
// are explicitly rejected instead of silently ignoring subsequent config files (Round 3 finding).
func TestG13_R3_DuplicateConfigFlagRejected(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.hcl")
	bad := filepath.Join(dir, "bad.hcl")
	if err := os.WriteFile(good, []byte(`env "local" {}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte(`data "remote_dir" "x" {}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := Run([]string{"--config", good, "--config", bad}, &out, &errBuf)
	if code == ExitOK {
		t.Fatalf("expected non-zero exit code for duplicate --config, got ExitOK")
	}

	out.Reset()
	errBuf.Reset()
	code = Run([]string{"--config", good, "-c", bad}, &out, &errBuf)
	if code == ExitOK {
		t.Fatalf("expected non-zero exit code for --config + -c alias duplicate, got ExitOK")
	}
}

// TestG13_R4_DuplicateURLAliasRejected verifies that --url and -u are treated as
// aliases of the same flag and rejected when both are provided (Round 4 finding).
func TestG13_R4_DuplicateURLAliasRejected(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := Run([]string{"--url", "sqlite:///a.db", "-u", "sqlite:///b.db", "version"}, &out, &errBuf)
	if code == ExitOK {
		t.Fatalf("expected non-zero exit code for --url + -u duplicate, got ExitOK")
	}
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"-u=sqlite:///a.db", "--url=sqlite:///b.db", "version"}, &out, &errBuf)
	if code == ExitOK {
		t.Fatalf("expected non-zero exit code for -u= + --url= duplicate, got ExitOK")
	}
}
