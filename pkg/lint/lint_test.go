package lint

import (
	"testing"

	"stratum/pkg/migdir"
)

func TestLint_DestructiveAndDataDependent_G3(t *testing.T) {
	t.Run("detects_all_DS101_to_DS104_and_DD101_to_DD103", func(t *testing.T) {
		sql := `-- atlas:pos users[type=table] models/user.go:10
DROP SCHEMA analytics;
DROP TABLE users;
ALTER TABLE orders DROP COLUMN legacy_code;
DROP VIEW active_users;
DROP TRIGGER trg_audit;
ALTER TABLE accounts ADD COLUMN tenant_id INTEGER NOT NULL;
CREATE UNIQUE INDEX idx_accounts_email ON accounts (email);
ALTER TABLE accounts ALTER COLUMN balance TYPE INTEGER;
`
		f := &migdir.File{Name: "20260101000001_all_rules.sql", Version: "20260101000001", Bytes: []byte(sql)}
		rep, err := AnalyzeFiles([]*migdir.File{f}, Options{
			Dialect:          "postgres",
			DestructiveError: true,
			DataDependError:  true,
		})
		if err != nil {
			t.Fatalf("AnalyzeFiles failed: %v", err)
		}
		if rep.Passed {
			t.Fatalf("expected lint to fail when destructive/data_depend errors are enabled")
		}

		wantCodes := []string{"DS101", "DS102", "DS103", "DS104", "DS104", "DD101", "DD102", "DD103"}
		var diags []Diagnostic
		for _, d := range rep.Files[0].Diagnostics {
			if len(d.Code) >= 2 && (d.Code[:2] == "DS" || d.Code[:2] == "DD") {
				diags = append(diags, d)
			}
		}
		if len(diags) != len(wantCodes) {
			t.Fatalf("expected %d DS/DD diagnostics, got %d: %+v", len(wantCodes), len(diags), diags)
		}
		for i, want := range wantCodes {
			if diags[i].Code != want {
				t.Errorf("diag[%d]: got code %q, want %q (msg=%s)", i, diags[i].Code, want, diags[i].Message)
			}
			if diags[i].Severity != "error" {
				t.Errorf("diag[%d] (%s): expected severity=error, got %q", i, diags[i].Code, diags[i].Severity)
			}
		}
		// Verify atlas:pos propagation on DROP TABLE users (DS102)
		if diags[1].SourcePos == nil || diags[1].SourcePos.File != "models/user.go" || diags[1].SourcePos.Line != 10 {
			t.Fatalf("expected atlas:pos models/user.go:10 on DS102, got %+v", diags[1].SourcePos)
		}
	})

	t.Run("nolint_statement_and_file_level_MIG12", func(t *testing.T) {
		// Statement-level nolint suppresses only matching code on the next statement
		stmtSQL := `-- atlas:nolint DS102
DROP TABLE temp_staging;
ALTER TABLE orders DROP COLUMN old_col;
`
		f1 := &migdir.File{Name: "20260101000002_stmt_nolint.sql", Version: "20260101000002", Bytes: []byte(stmtSQL)}
		rep, err := AnalyzeFiles([]*migdir.File{f1}, Options{Dialect: "sqlite", DestructiveError: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Files[0].Diagnostics) != 1 || rep.Files[0].Diagnostics[0].Code != "DS103" {
			t.Fatalf("expected only DS103 after statement-level nolint DS102, got %+v", rep.Files[0].Diagnostics)
		}

		// File-level nolint (followed by blank line) suppresses across the whole file
		fileSQL := `-- atlas:nolint DS102 DS103

DROP TABLE a;
ALTER TABLE b DROP COLUMN c;
`
		f2 := &migdir.File{Name: "20260101000003_file_nolint.sql", Version: "20260101000003", Bytes: []byte(fileSQL)}
		rep2, err := AnalyzeFiles([]*migdir.File{f2}, Options{Dialect: "sqlite", DestructiveError: true})
		if err != nil {
			t.Fatal(err)
		}
		if !rep2.Passed || len(rep2.Files[0].Diagnostics) != 0 {
			t.Fatalf("expected 0 diagnostics with file-level nolint, got %+v", rep2.Files[0].Diagnostics)
		}

		// Non-directive comment (-- atlas:nolint-foo) must NOT suppress DS102
		badDirectiveSQL := `-- atlas:nolint-foo DS102
DROP TABLE still_flagged;
`
		f3 := &migdir.File{Name: "20260101000003b_bad_nolint.sql", Version: "20260101000003b", Bytes: []byte(badDirectiveSQL)}
		rep3, err := AnalyzeFiles([]*migdir.File{f3}, Options{Dialect: "sqlite", DestructiveError: true})
		if err != nil {
			t.Fatal(err)
		}
		if rep3.Passed || len(rep3.Files[0].Diagnostics) != 1 || rep3.Files[0].Diagnostics[0].Code != "DS102" {
			t.Fatalf("expected DS102 to remain active for -- atlas:nolint-foo, got %+v", rep3.Files[0].Diagnostics)
		}
	})

	t.Run("unique_index_on_newly_created_table_is_safe", func(t *testing.T) {
		sql := `CREATE TABLE public.brand_new (id INTEGER PRIMARY KEY, email TEXT NOT NULL);
CREATE UNIQUE INDEX idx_brand_new_email ON brand_new (email);
`
		f := &migdir.File{Name: "20260101000004_new_table.sql", Version: "20260101000004", Bytes: []byte(sql)}
		rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "postgres", DataDependError: true})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.Passed || len(rep.Files[0].Diagnostics) != 0 {
			t.Fatalf("expected no DD102 on table created in the same file (even with schema prefix), got %+v", rep.Files[0].Diagnostics)
		}
	})

	t.Run("multi_target_drop_inline_unique_and_safe_add_columns", func(t *testing.T) {
		sql := `SET lock_timeout = '2s';
DROP TABLE IF EXISTS t1, public.t2;
DROP VIEW v1, v2;
ALTER TABLE accounts ADD COLUMN code TEXT UNIQUE;
ALTER TABLE accounts ADD COLUMN status TEXT NOT NULL DEFAULT 'active';
ALTER TABLE accounts ADD COLUMN full_name TEXT GENERATED ALWAYS AS (first_name || ' ' || last_name) STORED NOT NULL;
`
		f := &migdir.File{Name: "20260101000006_edge_cases.sql", Version: "20260101000006", Bytes: []byte(sql)}
		rep, err := AnalyzeFiles([]*migdir.File{f}, Options{
			Dialect:          "postgres",
			DestructiveError: true,
			DataDependError:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		wantCodes := []string{"DS102", "DS102", "DS104", "DS104", "DD102"}
		diags := rep.Files[0].Diagnostics
		if len(diags) != len(wantCodes) {
			t.Fatalf("expected %d diagnostics (%v), got %d: %+v", len(wantCodes), wantCodes, len(diags), diags)
		}
		for i, want := range wantCodes {
			if diags[i].Code != want {
				t.Errorf("diag[%d]: got %q, want %q (msg=%s)", i, diags[i].Code, want, diags[i].Message)
			}
		}
	})

	t.Run("sqlite_12_step_rebuild_does_not_false_positive_DS102", func(t *testing.T) {
		sql := `PRAGMA foreign_keys = OFF;
CREATE TABLE __new_users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);
INSERT INTO __new_users (id, email) SELECT id, email FROM users;
DROP TABLE users;
ALTER TABLE __new_users RENAME TO users;
PRAGMA foreign_keys = ON;
`
		f := &migdir.File{Name: "20260101000007_sqlite_rebuild.sql", Version: "20260101000007", Bytes: []byte(sql)}
		rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "sqlite", DestructiveError: true})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.Passed || len(rep.Files[0].Diagnostics) != 0 {
			t.Fatalf("expected 0 diagnostics for SQLite 12-step table rebuild, got %+v", rep.Files[0].Diagnostics)
		}
	})

	t.Run("atlas_pos_matches_qualified_and_column_fallback", func(t *testing.T) {
		sql := `SET lock_timeout = '2s';
-- atlas:pos public.users[type=table] schema.hcl:42
ALTER TABLE public.users DROP COLUMN bio;
`
		f := &migdir.File{Name: "20260101000008_pos_qualified.sql", Version: "20260101000008", Bytes: []byte(sql)}
		rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "postgres", DestructiveError: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Files[0].Diagnostics) != 1 {
			t.Fatalf("expected 1 diagnostic, got %+v", rep.Files[0].Diagnostics)
		}
		sp := rep.Files[0].Diagnostics[0].SourcePos
		if sp == nil || sp.File != "schema.hcl" || sp.Line != 42 {
			t.Fatalf("expected SourcePos schema.hcl:42 via table fallback, got %+v", sp)
		}
	})

	t.Run("default_warning_mode_does_not_fail_when_error_flags_false", func(t *testing.T) {
		f := &migdir.File{Name: "20260101000005_warn.sql", Version: "20260101000005", Bytes: []byte("DROP TABLE old_cache;\n")}
		rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "sqlite"})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.Passed || rep.WarningCount != 1 || rep.ErrorCount != 0 {
			t.Fatalf("expected warning-only pass, got %+v", rep)
		}
	})
}
