package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestG21_Item2_NothingDisappearsSilentlyAndSQLiteFeatures(t *testing.T) {
	tmp := t.TempDir()

	t.Run("unsupported_table_fails_with_object_and_reason_and_empty_stdout", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			ddl  string
			tbl  string
		}{
			{
				name: "FK_MATCH",
				ddl:  `CREATE TABLE parent (id INT PRIMARY KEY); CREATE TABLE child_match (id INT PRIMARY KEY, pid INT REFERENCES parent(id) MATCH FULL);`,
				tbl:  "child_match",
			},
			{
				name: "PK_ON_CONFLICT",
				ddl:  `CREATE TABLE ok_tbl (id INT PRIMARY KEY); CREATE TABLE conflict_pk (id INT PRIMARY KEY ON CONFLICT REPLACE, v TEXT);`,
				tbl:  "conflict_pk",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dbPath := filepath.Join(tmp, tc.name+".db")
				createSQLiteDB(t, dbPath, tc.ddl)

				code, stdout, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "sqlite://"+dbPath)
				if code == 0 {
					t.Fatalf("expected non-zero exit for unsupported table %s, got 0 (stdout=%q stderr=%q)", tc.tbl, stdout, stderr)
				}
				if strings.TrimSpace(stdout) != "" {
					t.Fatalf("expected EMPTY stdout when table is unsupported, got partial output:\n%s", stdout)
				}
				if !strings.Contains(stderr, tc.tbl) {
					t.Fatalf("stderr must mention unsupported table %q, got:\n%s", tc.tbl, stderr)
				}
			})
		}
	})

	t.Run("views_triggers_virtual_tables_warned_individually_on_stderr", func(t *testing.T) {
		dbPath := filepath.Join(tmp, "vtv.db")
		createSQLiteDB(t, dbPath,
			`CREATE TABLE docs (id INTEGER PRIMARY KEY, body TEXT);`,
			`CREATE VIEW v_docs AS SELECT id, body FROM docs;`,
			`CREATE TRIGGER tr_docs AFTER INSERT ON docs BEGIN SELECT 1; END;`,
			`CREATE VIRTUAL TABLE fts_docs USING fts5(body);`,
		)
		code, stdout, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "sqlite://"+dbPath)
		if code != 0 {
			t.Fatalf("expected exit 0 for DB with view/trigger/vtable, got %d (stderr=%s)", code, stderr)
		}
		if !strings.Contains(stdout, `table "docs"`) {
			t.Fatalf("stdout missing supported table docs:\n%s", stdout)
		}
		for _, want := range []string{`view "v_docs"`, `trigger "tr_docs"`} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("stdout must model %q, got:\n%s", want, stdout)
			}
		}
		if !strings.Contains(stderr, "fts_docs") {
			t.Fatalf("stderr must list unsupported virtual_table %q, got:\n%s", "fts_docs", stderr)
		}
	})

	t.Run("support_deferrable_hex_doublequote_multiline_default", func(t *testing.T) {
		dbPath := filepath.Join(tmp, "features.db")
		createSQLiteDB(t, dbPath,
			`CREATE TABLE auth_user (id INTEGER PRIMARY KEY);`,
			`CREATE TABLE django_model (
				id INTEGER PRIMARY KEY,
				user_id INTEGER NOT NULL REFERENCES auth_user(id) DEFERRABLE INITIALLY DEFERRED,
				hex_val INTEGER NOT NULL DEFAULT 0x10,
				dq_str TEXT NOT NULL DEFAULT "texto",
				ml_str TEXT NOT NULL DEFAULT 'linha1
linha2'
			);`,
		)
		code, stdout, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "sqlite://"+dbPath)
		if code != 0 {
			t.Fatalf("inspect failed (exit=%d): stderr=%s", code, stderr)
		}
		if !strings.Contains(stdout, `table "django_model"`) {
			t.Fatalf("django_model missing from HCL:\n%s", stdout)
		}
		if strings.Contains(stdout, `"x10"`) || strings.Contains(stdout, `sql("x10")`) {
			t.Fatalf("DEFAULT 0x10 was mangled into x10:\n%s", stdout)
		}
		// Write HCL and verify round-trip diff == 0 changes!
		hclPath := filepath.Join(tmp, "features.hcl")
		if err := os.WriteFile(hclPath, []byte(stdout), 0o600); err != nil {
			t.Fatal(err)
		}
		code, diffOut, diffErr := runStratum(t, tmp, "schema", "diff", "--from", "sqlite://"+dbPath, "--to", "file://"+hclPath)
		if code != 0 {
			t.Fatalf("diff failed (exit=%d): stderr=%s", code, diffErr)
		}
		if !strings.Contains(diffOut, "Schemas are synced") {
			t.Fatalf("expected 0 changes on round-trip, got:\n%s", diffOut)
		}
	})

	t.Run("fk_without_ref_columns_preserves_ref_table", func(t *testing.T) {
		dbPath := filepath.Join(tmp, "selfref_nocol.db")
		createSQLiteDB(t, dbPath, `CREATE TABLE p (id INTEGER PRIMARY KEY, p INT REFERENCES p);`)

		code, hclOut, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "sqlite://"+dbPath)
		if code != 0 {
			t.Fatalf("inspect failed (exit=%d): stderr=%s", code, stderr)
		}
		hclPath := filepath.Join(tmp, "p.hcl")
		if err := os.WriteFile(hclPath, []byte(hclOut), 0o600); err != nil {
			t.Fatal(err)
		}

		// Render SQL from the exported HCL: must NOT contain REFERENCES ""
		code, sqlOut, stderr := runStratum(t, tmp, "schema", "inspect", "-u", "file://"+hclPath, "--format", "sql")
		if code != 0 {
			t.Fatalf("inspect --format sql failed (exit=%d): stderr=%s", code, stderr)
		}
		if strings.Contains(sqlOut, `REFERENCES ""`) {
			t.Fatalf("HCL lost ref_table and generated REFERENCES \"\":\nHCL:\n%s\nSQL:\n%s", hclOut, sqlOut)
		}
		if !strings.Contains(sqlOut, `REFERENCES "p"`) {
			t.Fatalf("SQL missing REFERENCES \"p\":\n%s", sqlOut)
		}

		// Diff exported HCL back against DB: must be synced!
		code, diffOut, diffErr := runStratum(t, tmp, "schema", "diff", "--from", "sqlite://"+dbPath, "--to", "file://"+hclPath)
		if code != 0 {
			t.Fatalf("diff failed (exit=%d): stderr=%s", code, diffErr)
		}
		if !strings.Contains(diffOut, "Schemas are synced") {
			t.Fatalf("expected 0 changes for self-ref without ref_columns, got:\n%s\nHCL:\n%s", diffOut, hclOut)
		}
	})
}
