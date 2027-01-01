package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestG21_Item3_UserProtectionsApplyOrError(t *testing.T) {
	tmp := t.TempDir()

	// Base DB with two tables, multiple columns, index, and FK.
	baseDB := filepath.Join(tmp, "base.db")
	createSQLiteDB(t, baseDB,
		`CREATE TABLE parents (id INTEGER PRIMARY KEY, name TEXT);`,
		`CREATE TABLE users (
			id INTEGER PRIMARY KEY,
			email TEXT NOT NULL,
			secret TEXT,
			secret_salt TEXT,
			parent_id INTEGER REFERENCES parents(id)
		);`,
		`CREATE INDEX idx_users_email ON users(email);`,
		`CREATE TABLE legacy_logs (id INTEGER PRIMARY KEY, msg TEXT);`,
	)

	t.Run("diff_skip_drop_table_and_drop_column_multiline", func(t *testing.T) {
		desiredHCL := filepath.Join(tmp, "desired_skip.hcl")
		if err := os.WriteFile(desiredHCL, []byte(`
schema "main" {}
table "parents" {
  schema = schema.main
  column "id" {
    null = true
    type = integer
  }
  column "name" {
    null = true
    type = text
  }
  primary_key {
    columns = [column.id]
  }
}
table "users" {
  schema = schema.main
  column "id" {
    null = true
    type = integer
  }
  column "email" {
    null = false
    type = text
  }
  column "parent_id" {
    null = true
    type = integer
  }
  primary_key {
    columns = [column.id]
  }
  index "idx_users_email" {
    columns = [column.email]
  }
  foreign_key "" {
    columns     = [column.parent_id]
    ref_columns = [table.parents.column.id]
  }
}
`), 0o600); err != nil {
			t.Fatal(err)
		}

		atlasHCL := filepath.Join(tmp, "atlas_skip.hcl")
		if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
env "local" {
  url = "sqlite://%s"
  src = "file://%s"
  diff {
    skip {
      drop_table  = true
      drop_column = true
    }
  }
}
`, baseDB, desiredHCL)), 0o600); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runStratum(t, tmp, "schema", "diff", "--config", "file://"+atlasHCL, "--env", "local")
		if code != 0 {
			t.Fatalf("schema diff failed (exit=%d): stderr=%s", code, stderr)
		}
		if strings.Contains(stdout, "DROP TABLE") || strings.Contains(stdout, "DROP COLUMN") {
			t.Fatalf("diff.skip did NOT suppress drops:\n%s", stdout)
		}
		if !strings.Contains(stdout, "Schemas are synced") {
			t.Fatalf("expected Schemas are synced when drops are skipped, got:\n%s", stdout)
		}
	})

	t.Run("diff_skip_drop_index_and_drop_foreign_key", func(t *testing.T) {
		desiredHCL := filepath.Join(tmp, "desired_skip_idx_fk.hcl")
		if err := os.WriteFile(desiredHCL, []byte(`
schema "main" {}
table "parents" {
  schema = schema.main
  column "id" {
    null = true
    type = integer
  }
  column "name" {
    null = true
    type = text
  }
  primary_key {
    columns = [column.id]
  }
}
table "users" {
  schema = schema.main
  column "id" {
    null = true
    type = integer
  }
  column "email" {
    null = false
    type = text
  }
  column "secret" {
    null = true
    type = text
  }
  column "secret_salt" {
    null = true
    type = text
  }
  column "parent_id" {
    null = true
    type = integer
  }
  primary_key {
    columns = [column.id]
  }
}
table "legacy_logs" {
  schema = schema.main
  column "id" {
    null = true
    type = integer
  }
  column "msg" {
    null = true
    type = text
  }
  primary_key {
    columns = [column.id]
  }
}
`), 0o600); err != nil {
			t.Fatal(err)
		}

		atlasHCL := filepath.Join(tmp, "atlas_skip_idxfk.hcl")
		if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
env "local" {
  url = "sqlite://%s"
  src = "file://%s"
  diff {
    skip {
      drop_index       = true
      drop_foreign_key = true
    }
  }
}
`, baseDB, desiredHCL)), 0o600); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runStratum(t, tmp, "schema", "diff", "--config", "file://"+atlasHCL, "--env", "local")
		if code != 0 {
			t.Fatalf("schema diff failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, "Schemas are synced") {
			t.Fatalf("expected skip drop_index & drop_foreign_key to suppress changes, got:\n%s", stdout)
		}
	})

	t.Run("diff_concurrent_index_errors_on_sqlite", func(t *testing.T) {
		atlasHCL := filepath.Join(tmp, "atlas_concurrent.hcl")
		if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
env "local" {
  url = "sqlite://%s"
  src = "sqlite://%s"
  diff {
    concurrent_index {
      create = true
    }
  }
}
`, baseDB, baseDB)), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runStratum(t, tmp, "schema", "diff", "--config", "file://"+atlasHCL, "--env", "local")
		if code == 0 {
			t.Fatalf("expected error for concurrent_index on SQLite, got exit 0 (stderr=%s)", stderr)
		}
	})

	t.Run("exclude_columns_wildcards_and_type_selectors", func(t *testing.T) {
		// Desired schema omits secret and secret_salt columns and idx_users_email index
		desiredSQL := filepath.Join(tmp, "desired_no_secret.sql")
		if err := os.WriteFile(desiredSQL, []byte(`
CREATE TABLE parents (id INTEGER PRIMARY KEY, name TEXT);
CREATE TABLE users (
	id INTEGER PRIMARY KEY,
	email TEXT NOT NULL,
	parent_id INTEGER REFERENCES parents(id)
);
CREATE TABLE legacy_logs (id INTEGER PRIMARY KEY, msg TEXT);
`), 0o600); err != nil {
			t.Fatal(err)
		}

		// --exclude users.secret --exclude users.secret_salt --exclude users.idx_users_email[type=index]
		code, stdout, stderr := runStratum(t, tmp, "schema", "diff",
			"--from", "sqlite://"+baseDB,
			"--to", "file://"+desiredSQL,
			"--exclude", "users.secret",
			"--exclude", "users.secret_salt",
			"--exclude", "users.idx_users_email[type=index]",
		)
		if code != 0 {
			t.Fatalf("diff with --exclude failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, "Schemas are synced") {
			t.Fatalf("expected --exclude column/index to suppress drops, got:\n%s", stdout)
		}

		// Wildcard: users.s* and *.idx_*[type=index]
		code, stdout, stderr = runStratum(t, tmp, "schema", "diff",
			"--from", "sqlite://"+baseDB,
			"--to", "file://"+desiredSQL,
			"--exclude", "users.s*",
			"--exclude", "*.idx_*[type=index]",
		)
		if code != 0 {
			t.Fatalf("diff with wildcard --exclude failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, "Schemas are synced") {
			t.Fatalf("expected wildcard --exclude to suppress drops, got:\n%s", stdout)
		}

		// Wildcard: *.secret* on inspect omits secret and secret_salt from HCL
		code, hclOut, stderr := runStratum(t, tmp, "schema", "inspect",
			"-u", "sqlite://"+baseDB,
			"--exclude", "*.secret*",
		)
		if code != 0 {
			t.Fatalf("inspect --exclude *.secret* failed: %s", stderr)
		}
		if strings.Contains(hclOut, `column "secret"`) || strings.Contains(hclOut, `column "secret_salt"`) {
			t.Fatalf("inspect --exclude *.secret* still emitted secret columns:\n%s", hclOut)
		}
	})

	t.Run("nonexistent_schema_filter_errors", func(t *testing.T) {
		code, stdout, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "sqlite://"+baseDB, "--schema", "mian")
		if code == 0 {
			t.Fatalf("expected error for --schema mian, got exit 0 (stdout=%q stderr=%q)", stdout, stderr)
		}

		code, stdout, stderr = runStratum(t, tmp, "schema", "diff", "--from", "sqlite://"+baseDB, "--to", "sqlite://"+baseDB, "--schema", "mian")
		if code == 0 {
			t.Fatalf("expected error for diff --schema mian, got exit 0 (stdout=%q stderr=%q)", stdout, stderr)
		}

		atlasHCL := filepath.Join(tmp, "atlas_bad_schema.hcl")
		if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
env "local" {
  url     = "sqlite://%s"
  src     = "sqlite://%s"
  schemas = ["outro"]
}
`, baseDB, baseDB)), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr = runStratum(t, tmp, "schema", "diff", "--config", "file://"+atlasHCL, "--env", "local")
		if code == 0 {
			t.Fatalf("expected error for env schemas=[\"outro\"], got exit 0 (stdout=%q stderr=%q)", stdout, stderr)
		}
	})

	t.Run("config_fields_effect_matrix", func(t *testing.T) {
		// Prove format.schema.inspect, format.schema.diff, exclude, schemas, dev, url, src all take effect.
		srcSQL := filepath.Join(tmp, "cfg_src.sql")
		if err := os.WriteFile(srcSQL, []byte(`CREATE TABLE t1 (id INTEGER PRIMARY KEY);`), 0o600); err != nil {
			t.Fatal(err)
		}
		atlasHCL := filepath.Join(tmp, "atlas_full.hcl")
		if err := os.WriteFile(atlasHCL, []byte(fmt.Sprintf(`
env "local" {
  url     = "sqlite://%s"
  src     = "file://%s"
  dev     = "sqlite://:memory:"
  schemas = ["main"]
  exclude = ["legacy_logs", "parents", "users"]
  format {
    schema {
      inspect = "json"
      diff    = "json"
    }
  }
}
`, baseDB, srcSQL)), 0o600); err != nil {
			t.Fatal(err)
		}

		code, inspectOut, stderr := runStratum(t, tmp, "schema", "inspect", "--config", "file://"+atlasHCL, "--env", "local")
		if code != 0 {
			t.Fatalf("inspect with full config failed: %s", stderr)
		}
		if !strings.HasPrefix(strings.TrimSpace(inspectOut), "{") {
			t.Fatalf("format.schema.inspect=json had no effect:\n%s", inspectOut)
		}
		if strings.Contains(inspectOut, `"legacy_logs"`) {
			t.Fatalf("env.exclude had no effect on inspect:\n%s", inspectOut)
		}

		code, diffOut, stderr := runStratum(t, tmp, "schema", "diff", "--config", "file://"+atlasHCL, "--env", "local")
		if code != 0 {
			t.Fatalf("diff with full config failed: %s", stderr)
		}
		if !strings.HasPrefix(strings.TrimSpace(diffOut), "{") {
			t.Fatalf("format.schema.diff=json had no effect:\n%s", diffOut)
		}
	})
}
