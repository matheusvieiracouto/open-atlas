package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/cli"
	"stratum/pkg/lint"
	"stratum/pkg/migdir"
)

func TestMigrateLint_CLI12C_And_ConfigCFG15(t *testing.T) {
	tmp := t.TempDir()
	migPath := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteMigrationAndSum("20260101000001_init.sql", []byte("CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);\n")); err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteMigrationAndSum("20260101000002_destructive.sql", []byte("DROP TABLE users;\nALTER TABLE orders ADD COLUMN org_id INTEGER NOT NULL;\n")); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(tmp, "atlas.hcl")
	if err := os.WriteFile(cfgPath, []byte(`
lint {
  destructive {
    error = true
  }
  data_depend {
    error = true
  }
}

env "local" {
  url = "sqlite://app.db"
  migration {
    dir = "file://migrations"
  }
}

env "env_override" {
  url = "sqlite://app.db"
  lint {
    destructive {
      error = true
    }
  }
  migration {
    dir = "file://migrations"
  }
}
`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. migrate lint with --latest 1 and --detailed-exit-codes must return ExitLintError (2)
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "lint", "-c", cfgPath, "--env", "local", "--latest", "1", "--format", "json", "--detailed-exit-codes"}, &out, &errBuf)
	if code != cli.ExitLintError {
		t.Fatalf("expected ExitLintError (%d), got %d (stdout=%s stderr=%s)", cli.ExitLintError, code, out.String(), errBuf.String())
	}
	var rep lint.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal lint json: %v\n%s", err, out.String())
	}
	if rep.Passed || rep.ErrorCount != 2 {
		t.Fatalf("expected Passed=false and ErrorCount=2 (DS102+DD101), got %+v", rep)
	}

	// 2. Without --detailed-exit-codes, lint failure returns exit code 1
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "lint", "-c", cfgPath, "--env", "local", "--latest", "1"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1 without --detailed-exit-codes, got %d (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}

	// 3. env-scoped lint {} block works too
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "lint", "-c", cfgPath, "--env", "env_override", "--latest", "1", "--detailed-exit-codes"}, &out, &errBuf)
	if code != cli.ExitLintError {
		t.Fatalf("expected ExitLintError (%d) for env.lint block, got %d", cli.ExitLintError, code)
	}

	// 4. Clean migration with --atlas:nolint passes with exit code 0
	if err := dir.WriteMigrationAndSum("20260101000003_suppressed.sql", []byte("-- atlas:nolint DS102\nDROP TABLE scratch;\n")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = cli.Run([]string{"migrate", "lint", "-c", cfgPath, "--env", "local", "--latest", "1", "--detailed-exit-codes"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0 for suppressed migration, got %d (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Lint passed") {
		t.Fatalf("expected 'Lint passed' in output, got: %s", out.String())
	}

	// 5. Validation errors: --latest + --git-base conflict, atlas:// rejected, invalid --dev-url rejected, --git-base injection rejected
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "latest_and_git_base_conflict",
			args: []string{"migrate", "lint", "--dir", "file://" + migPath, "--latest", "1", "--git-base", "main"},
			want: "não podem ser usados juntos",
		},
		{
			name: "atlas_cloud_dir_rejected",
			args: []string{"migrate", "lint", "--dir", "atlas://my-org/migrations"},
			want: "local-only",
		},
		{
			name: "invalid_dev_url_rejected",
			args: []string{"migrate", "lint", "--dir", "file://" + migPath, "--dev-url", "://bad-url"},
			want: "unparseable DSN/URL",
		},
		{
			name: "git_base_flag_injection_rejected",
			args: []string{"migrate", "lint", "--dir", "file://" + migPath, "--git-base", "--output=/tmp/pwn"},
			want: "não pode começar com '-'",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var o, e bytes.Buffer
			c := cli.Run(tc.args, &o, &e)
			if c == 0 {
				t.Fatalf("expected non-zero exit for %s, got 0 (stdout=%s)", tc.name, o.String())
			}
			if !strings.Contains(e.String(), tc.want) {
				t.Fatalf("expected stderr to contain %q, got %q", tc.want, e.String())
			}
		})
	}
}

func TestMigrateLint_GitBaseAndGitDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git not found in PATH: %v", err)
	}

	tmp := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = tmp
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit("init", "-b", "main")
	migPath := filepath.Join(tmp, "migrations")
	if err := os.MkdirAll(migPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := migdir.Open("file://" + migPath)
	if err != nil {
		t.Fatal(err)
	}
	// Committed base migration with destructive DROP TABLE (should NOT be analyzed when diffing from main)
	if err := dir.WriteMigrationAndSum("20260101000001_base.sql", []byte("DROP TABLE legacy_on_main;\n")); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "base")

	// Feature branch adds a new migration with DD101
	runGit("checkout", "-b", "feat/lint-test")
	if err := dir.WriteMigrationAndSum("20260101000002_feat.sql", []byte("ALTER TABLE users ADD COLUMN role TEXT NOT NULL;\n")); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "add feat migration")

	// Also add an untracked migration with DS103 to verify untracked detection
	if err := dir.WriteMigrationAndSum("20260101000003_untracked.sql", []byte("ALTER TABLE users DROP COLUMN old_col;\n")); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(tmp, "atlas.hcl")
	if err := os.WriteFile(cfgPath, []byte(`
lint {
  destructive { error = true }
  data_depend { error = true }
}
env "local" {
  url = "sqlite://app.db"
  migration { dir = "file://migrations" }
}
`), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{
		"migrate", "lint",
		"-c", cfgPath, "--env", "local",
		"--git-dir", tmp, "--git-base", "main",
		"--format", "json", "--detailed-exit-codes",
	}, &out, &errBuf)
	if code != cli.ExitLintError {
		t.Fatalf("expected ExitLintError (%d), got %d (stdout=%s stderr=%s)", cli.ExitLintError, code, out.String(), errBuf.String())
	}
	var rep lint.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out.String())
	}
	if len(rep.Files) != 2 {
		t.Fatalf("expected only 2 new files (feat + untracked), got %d: %+v", len(rep.Files), rep.Files)
	}
	if rep.Files[0].Name != "20260101000002_feat.sql" || rep.Files[1].Name != "20260101000003_untracked.sql" {
		t.Fatalf("unexpected linted files: %+v", rep.Files)
	}
}
