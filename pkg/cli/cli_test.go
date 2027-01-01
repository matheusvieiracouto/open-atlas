package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

func TestCLI_VersionCommand(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := Run([]string{"version"}, &out, &errBuf)
	if code != ExitOK {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "stratum version") {
		t.Fatalf("unexpected version output: %q", out.String())
	}
}

func TestCLI_OutOfScopeCloudCommandsAndSchemesRejected(t *testing.T) {
	cases := [][]string{
		{"login"},
		{"logout"},
		{"whoami"},
		{"registry"},
		{"schema", "push"},
		{"migrate", "push"},
		{"schema", "inspect", "--url", "atlas://org/app"},
		{"migrate", "apply", "-u=atlas://org/app"},
	}
	for _, tc := range cases {
		var out, errBuf bytes.Buffer
		code := Run(tc, &out, &errBuf)
		if code != ExitError {
			t.Errorf("Run(%v) exit=%d; want %d", tc, code, ExitError)
		}
		if !strings.Contains(errBuf.String(), "out of local-only scope") {
			t.Errorf("Run(%v) stderr=%q; want clear local-only error", tc, errBuf.String())
		}
	}

	// data "remote_dir" in config file
	tmp := t.TempDir()
	cfg := filepath.Join(tmp, "atlas.hcl")
	if err := os.WriteFile(cfg, []byte(`data "remote_dir" "prod" { name = "app" }`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	code := Run([]string{"migrate", "status", "--config", cfg}, &out, &errBuf)
	if code != ExitError || !strings.Contains(errBuf.String(), "remote_dir") {
		t.Fatalf("expected remote_dir rejection, code=%d stderr=%q", code, errBuf.String())
	}
}

func TestCLI_ExitCodesDefaultAndDetailed(t *testing.T) {
	// Default (Atlas parity): all non-nil errors map to 1
	for _, err := range []error{ErrDriftDetected, ErrLintFailed, provider.ErrDevGuardBlocked, plan.ErrHashMismatch} {
		if got := MapExitCode(err, false); got != ExitError {
			t.Errorf("MapExitCode(%v, detailed=false) = %d; want 1", err, got)
		}
	}

	// --detailed-exit-codes: 0/1/2/3/4
	if got := MapExitCode(nil, true); got != ExitOK {
		t.Errorf("nil -> %d; want 0", got)
	}
	if got := MapExitCode(errors.New("generic"), true); got != ExitError {
		t.Errorf("generic -> %d; want 1", got)
	}
	if got := MapExitCode(ErrDriftDetected, true); got != ExitDrift {
		t.Errorf("drift -> %d; want 2", got)
	}
	if got := MapExitCode(ErrLintFailed, true); got != ExitLintError {
		t.Errorf("lint -> %d; want 3", got)
	}
	if got := MapExitCode(provider.ErrDevGuardBlocked, true); got != ExitSafetyBlock {
		t.Errorf("safety -> %d; want 4", got)
	}

	// End-to-end: token in CLI flag returns 1 by default and 4 with --detailed-exit-codes
	var out, errBuf bytes.Buffer
	if code := Run([]string{"migrate", "apply", "--auth-token", "secret"}, &out, &errBuf); code != ExitError {
		t.Errorf("token flag default exit = %d; want 1", code)
	}
	if code := Run([]string{"migrate", "apply", "--auth-token", "secret", "--detailed-exit-codes"}, &out, &errBuf); code != ExitSafetyBlock {
		t.Errorf("token flag detailed exit = %d; want 4", code)
	}
}
