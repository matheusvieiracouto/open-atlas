package clispec_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/cli"
	"stratum/pkg/clispec"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

// TestB7_GeneratedDocsUpToDate fails CI/test if any generated file (docs/reference,
// llms.txt, skills/stratum/SKILL.md, docs/compat/compat-matrix.md) is stale relative
// to pkg/clispec.DefaultSpec().
func TestB7_GeneratedDocsUpToDate(t *testing.T) {
	root := repoRoot(t)
	spec := clispec.DefaultSpec()

	if len(spec.PlannedFlags) != 6 {
		t.Fatalf("B7 requires exactly 6 remaining missing CE flags documented with ac90f89c origins, got %d", len(spec.PlannedFlags))
	}
	for _, pf := range spec.PlannedFlags {
		if !strings.Contains(pf.AtlasOrigin, ":") {
			t.Fatalf("planned flag %s missing file:line Atlas CE origin: %q", pf.Flag, pf.AtlasOrigin)
		}
	}

	refJSON, err := spec.RenderReferenceJSON()
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string][]byte{
		"docs/reference/cli.md":         []byte(spec.RenderReferenceMarkdown()),
		"docs/reference/reference.json": refJSON,
		"llms.txt":                      []byte(spec.RenderLLMsTxt()),
		"skills/stratum/SKILL.md":       []byte(spec.RenderSkillMD()),
		"docs/compat/compat-matrix.md":  []byte(spec.RenderCompatMatrixMD()),
	}

	for rel, want := range expected {
		got, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("B7 STALE: missing generated file %s (run `go run ./cmd/gen-docs`): %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("B7 STALE: %s is out of date with pkg/clispec (run `go run ./cmd/gen-docs`)", rel)
		}
	}

	// Verify PostgreSQL 15-19 and dynamic PlannedFlags count are reflected in generated docs
	if !strings.Contains(string(expected["docs/reference/cli.md"]), "postgres://") {
		t.Fatal("docs/reference/cli.md must document postgres:// support")
	}
	if !strings.Contains(string(expected["docs/compat/compat-matrix.md"]), "As 6 Flags") {
		t.Fatal("docs/compat/compat-matrix.md heading must match len(spec.PlannedFlags)=6")
	}

	// Verify Vindo do Atlas guide exists and is non-empty
	guidePath := filepath.Join(root, "docs", "guides", "vindo-do-atlas.md")
	b, err := os.ReadFile(guidePath)
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		t.Fatalf("B7 FAIL: docs/guides/vindo-do-atlas.md missing or empty")
	}
}

// TestB7_DocExamplesExecute runs every documented CLI example against real SQLite files.
func TestB7_DocExamplesExecute(t *testing.T) {
	dir := t.TempDir()
	s1 := filepath.Join(dir, "v1.sql")
	s2 := filepath.Join(dir, "v2.sql")
	cfg := filepath.Join(dir, "atlas.hcl")

	_ = os.WriteFile(s1, []byte(`CREATE TABLE "users" ("id" INTEGER PRIMARY KEY, "email" TEXT NOT NULL UNIQUE);`), 0o644)
	_ = os.WriteFile(s2, []byte(`CREATE TABLE "users" ("id" INTEGER PRIMARY KEY, "email" TEXT NOT NULL UNIQUE, "bio" TEXT);`), 0o644)
	_ = os.WriteFile(cfg, []byte(`
variable "src_file" {
  default = "`+s2+`"
}
env "local" {
  url = "file://`+s1+`"
  src = "file://${var.src_file}"
  dev = "sqlite://file?mode=memory"
}
`), 0o644)

	examples := []struct {
		name     string
		args     []string
		wantExit int
		wantSub  string
	}{
		{"help_root", []string{"--help"}, 0, "schema inspect"},
		{"help_inspect", []string{"schema", "inspect", "--help"}, 0, "--dev-url"},
		{"help_diff", []string{"schema", "diff", "--help"}, 0, "--from"},
		{"version", []string{"version"}, 0, "stratum version"},
		{"inspect_hcl", []string{"schema", "inspect", "-u", "file://" + s1}, 0, `table "users"`},
		{"inspect_sql", []string{"schema", "inspect", "-u", "file://" + s1, "--format", "{{ sql . }}"}, 0, `CREATE TABLE "users"`},
		{"inspect_json", []string{"schema", "inspect", "-u", "file://" + s1, "--format", "json"}, 0, `"email"`},
		{"diff_sql", []string{"schema", "diff", "--from", "file://" + s1, "--to", "file://" + s2, "--dev-url", "sqlite://file?mode=memory"}, 0, `ALTER TABLE "users" ADD COLUMN "bio" TEXT`},
		{"diff_via_atlas_hcl", []string{"schema", "diff", "--config", "file://" + cfg, "--env", "local"}, 0, `ALTER TABLE "users" ADD COLUMN "bio" TEXT`},
	}

	for _, ex := range examples {
		t.Run(ex.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := cli.Run(ex.args, &out, &errBuf)
			if code != ex.wantExit {
				t.Fatalf("example %s exit=%d want=%d stderr=%s", ex.name, code, ex.wantExit, errBuf.String())
			}
			if ex.wantSub != "" && !strings.Contains(out.String(), ex.wantSub) {
				t.Fatalf("example %s output missing %q:\n%s", ex.name, ex.wantSub, out.String())
			}
		})
	}
}
