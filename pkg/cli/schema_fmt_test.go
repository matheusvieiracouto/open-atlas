package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/cli"
)

func TestSchemaFmt_FormatsHCLFilesInPlaceAndRejectsInvalidHCL(t *testing.T) {
	dir := t.TempDir()
	messy := filepath.Join(dir, "schema.hcl")
	rawMessy := `schema "main" {}
table "users" {
schema = schema.main
column "id" {
type=integer
null=false
}
primary_key {
columns=[column.id]
}
}
`
	if err := os.WriteFile(messy, []byte(rawMessy), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"schema", "fmt", messy}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("schema fmt failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), messy) {
		t.Fatalf("expected formatted filename in stdout, got: %q", out.String())
	}

	gotBytes, err := os.ReadFile(messy)
	if err != nil {
		t.Fatal(err)
	}
	got := string(gotBytes)
	if !strings.Contains(got, "  schema = schema.main\n") || !strings.Contains(got, "    type = integer\n") {
		t.Fatalf("expected canonically indented HCL, got:\n%s", got)
	}

	// Second run must be a no-op (prints nothing)
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"schema", "fmt", messy}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("second schema fmt failed (code=%d): %s", code, errBuf.String())
	}
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("expected empty stdout on already-formatted file, got: %q", out.String())
	}

	// Invalid HCL must fail without corrupting the file
	bad := filepath.Join(dir, "bad.hcl")
	badContent := "table \"broken\" {\n  column \"id\" {\n"
	_ = os.WriteFile(bad, []byte(badContent), 0o600)
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"schema", "fmt", bad}, &out, &errBuf)
	if code == cli.ExitOK {
		t.Fatal("expected non-zero exit code for invalid HCL syntax")
	}
	afterBad, _ := os.ReadFile(bad)
	if string(afterBad) != badContent {
		t.Fatalf("invalid HCL file should not be modified on error")
	}
}

func TestSchemaFmt_CheckFlag(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bad.hcl")
	orig := "schema \"main\" {\n}\ntable \"u\" {\ncolumn \"id\" { type = integer }\n}\n"
	if err := os.WriteFile(p, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := cli.Run([]string{"schema", "fmt", "--check", p}, &out, &errBuf); code == 0 {
		t.Fatal("expected non-zero exit code from schema fmt --check on unformatted file")
	}
	after, _ := os.ReadFile(p)
	if string(after) != orig {
		t.Fatal("schema fmt --check modified file on disk")
	}
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"schema", "fmt", p}, &out, &errBuf); code != 0 {
		t.Fatalf("schema fmt failed (code=%d): %s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := cli.Run([]string{"schema", "fmt", "--check", p}, &out, &errBuf); code != 0 {
		t.Fatalf("expected schema fmt --check to pass after formatting (code=%d): %s", code, errBuf.String())
	}
}
