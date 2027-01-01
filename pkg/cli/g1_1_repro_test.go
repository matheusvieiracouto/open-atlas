package cli_test

import (
	"bytes"
	"testing"

	"stratum/pkg/cli"
)

// Reproduces item 22 (Q-005): spec requires exit code 2=lint, 3=drift.
func TestRepro_ExitCodesMatchSpec(t *testing.T) {
	if got := cli.MapExitCode(cli.ErrLintFailed, true); got != 2 {
		t.Fatalf("ErrLintFailed exit code = %d, want 2", got)
	}
	if got := cli.MapExitCode(cli.ErrDriftDetected, true); got != 3 {
		t.Fatalf("ErrDriftDetected exit code = %d, want 3", got)
	}
}

// Reproduces item 23 (Q-006): unknown flag and missing --config without command must exit non-zero.
func TestRepro_UnknownFlagAndMissingConfigFail(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := cli.Run([]string{"--unknown-flag"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit code for --unknown-flag, got 0")
	}
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"--config", "/nonexistent/stratum.hcl"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit code for missing --config, got 0")
	}
}
