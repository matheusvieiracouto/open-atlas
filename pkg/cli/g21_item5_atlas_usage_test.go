package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestG21_Item5_CommonAtlasUsageWorks(t *testing.T) {
	tmp := t.TempDir()

	dbDev := filepath.Join(tmp, "dev.db")
	createSQLiteDB(t, dbDev,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);`,
		`CREATE TABLE old_tmp (id INTEGER PRIMARY KEY);`,
	)
	dbStaging := filepath.Join(tmp, "staging.db")
	createSQLiteDB(t, dbStaging,
		`CREATE TABLE orders (id INTEGER PRIMARY KEY, total INT NOT NULL);`,
	)
	srcSQL := filepath.Join(tmp, "schema.sql")
	if err := os.WriteFile(srcSQL, []byte(`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("dev_url_named_memory_sqlite_dev_mode_memory", func(t *testing.T) {
		code, stdout, stderr := runStratum(t, tmp,
			"schema", "inspect",
			"-u", "file://"+srcSQL,
			"--dev-url", "sqlite://dev?mode=memory",
		)
		if code != 0 {
			t.Fatalf("--dev-url sqlite://dev?mode=memory failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, `table "users"`) {
			t.Fatalf("unexpected stdout:\n%s", stdout)
		}
	})

	t.Run("env_scheme_url_and_src_resolution", func(t *testing.T) {
		atlasHCL := filepath.Join(tmp, "atlas_env_scheme.hcl")
		if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
env "local" {
  url = "sqlite://%s"
  src = "file://%s"
  dev = "sqlite://dev?mode=memory"
}
`, dbDev, srcSQL)), 0o600); err != nil {
			t.Fatal(err)
		}

		// schema inspect -u env://url
		code, stdout, stderr := runStratum(t, tmp, "schema", "inspect", "--config", "file://"+atlasHCL, "--env", "local", "-u", "env://url")
		if code != 0 {
			t.Fatalf("inspect -u env://url failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, `table "old_tmp"`) {
			t.Fatalf("inspect env://url missing old_tmp:\n%s", stdout)
		}

		// schema inspect -u env://src
		code, stdout, stderr = runStratum(t, tmp, "schema", "inspect", "--config", "file://"+atlasHCL, "--env", "local", "-u", "env://src")
		if code != 0 {
			t.Fatalf("inspect -u env://src failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, `table "users"`) || strings.Contains(stdout, `table "old_tmp"`) {
			t.Fatalf("inspect env://src unexpected:\n%s", stdout)
		}

		// schema diff --from env://url --to env://src
		code, stdout, stderr = runStratum(t, tmp, "schema", "diff", "--config", "file://"+atlasHCL, "--env", "local", "--from", "env://url", "--to", "env://src")
		if code != 0 {
			t.Fatalf("diff --from env://url --to env://src failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, `DROP TABLE "old_tmp"`) {
			t.Fatalf("diff env://url -> env://src missing DROP TABLE old_tmp:\n%s", stdout)
		}
	})

	t.Run("for_each_toset_on_env_blocks", func(t *testing.T) {
		atlasHCL := filepath.Join(tmp, "atlas_foreach.hcl")
		if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
env {
  name     = each.value
  for_each = toset(["dev", "staging"])
  url      = "sqlite://%s/${each.value}.db"
}
`, tmp)), 0o600); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runStratum(t, tmp, "schema", "inspect", "--config", "file://"+atlasHCL, "--env", "dev")
		if code != 0 {
			t.Fatalf("inspect --env dev (for_each) failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, `table "users"`) {
			t.Fatalf("expected users in dev env:\n%s", stdout)
		}

		code, stdout, stderr = runStratum(t, tmp, "schema", "inspect", "--config", "file://"+atlasHCL, "--env", "staging")
		if code != 0 {
			t.Fatalf("inspect --env staging (for_each) failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, `table "orders"`) {
			t.Fatalf("expected orders in staging env:\n%s", stdout)
		}
	})

	t.Run("top_level_diff_and_lint_blocks", func(t *testing.T) {
		atlasHCL := filepath.Join(tmp, "atlas_toplevel.hcl")
		if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
lint {
  destructive {
    error = true
  }
}

diff {
  skip {
    drop_table = true
  }
}

env "local" {
  url = "sqlite://%s"
  src = "file://%s"
  dev = "sqlite://dev?mode=memory"
}
`, dbDev, srcSQL)), 0o600); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runStratum(t, tmp, "schema", "diff", "--config", "file://"+atlasHCL, "--env", "local")
		if code != 0 {
			t.Fatalf("diff with top-level diff+lint failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, "Schemas are synced") {
			t.Fatalf("top-level diff { skip { drop_table = true } } did not take effect:\n%s", stdout)
		}
	})
}
