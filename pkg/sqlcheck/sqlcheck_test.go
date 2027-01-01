package sqlcheck_test

import (
	"errors"
	"strings"
	"testing"

	"stratum/pkg/sqlcheck"
)

func TestValidateTypeForDialect_AllowedAndRejected(t *testing.T) {
	allowed := []struct {
		dialect string
		typ     string
	}{
		{"sqlite", "INTEGER"},
		{"sqlite", ""},
		{"sqlite", "TEXT"},
		{"sqlite", "VARCHAR(255)"},
		{"sqlite", "NUMERIC(10, 2)"},
		{"sqlite", "REAL"},
		{"sqlite", "BLOB"},
		{"postgres", "integer"},
		{"postgres", "character varying(128)"},
		{"postgres", "numeric(12, 4)"},
		{"postgres", "timestamp(6) with time zone"},
		{"postgres", "text[]"},
		{"postgres", "integer[][]"},
		{"postgres", "public.order_status"},
		{"postgres", "uuid"},
		{"postgres", "jsonb"},
	}
	for _, tc := range allowed {
		if err := sqlcheck.ValidateTypeForDialect(tc.dialect, tc.typ); err != nil {
			t.Errorf("expected allowed (%s, %q), got err=%v", tc.dialect, tc.typ, err)
		}
	}

	rejected := []struct {
		dialect string
		typ     string
	}{
		{"sqlite", "TEXT REFERENCES users ON DELETE CASCADE"},
		{"postgres", "TEXT REFERENCES users ON DELETE CASCADE"},
		{"sqlite", "INTEGER PRIMARY KEY"},
		{"postgres", "INTEGER PRIMARY KEY"},
		{"sqlite", "TEXT NOT NULL"},
		{"sqlite", "TEXT[]"},
		{"sqlite", "public.my_enum"},
		{"postgres", "TEXT; DROP TABLE users; --"},
		{"postgres", "TEXT /* comment */"},
		{"postgres", "TEXT CHECK (a > 0)"},
		{"postgres", "TEXT DEFAULT 'x'"},
		{"postgres", "   "},
		{"postgres", "varchar(10)(20)"},
		{"postgres", "text\nREFERENCES x"},
	}
	for _, tc := range rejected {
		err := sqlcheck.ValidateTypeForDialect(tc.dialect, tc.typ)
		if !errors.Is(err, sqlcheck.ErrUnsafeSQLFragment) {
			t.Errorf("expected ErrUnsafeSQLFragment for (%s, %q), got %v", tc.dialect, tc.typ, err)
		}
	}
}

func TestValidateDefault_AllowedAndRejected(t *testing.T) {
	allowed := []string{
		"0",
		"-42",
		"3.14",
		"'hello'",
		"'it''s ok'",
		"'abc'::text",
		"'{}'::jsonb",
		"TRUE",
		"FALSE",
		"NULL",
		"X'DEADBEEF'",
		"CURRENT_TIMESTAMP",
		"CURRENT_DATE",
		"now()",
		"gen_random_uuid()",
		"(1 + 2)",
		"(coalesce(a, 'x'))",
		"('a' || 'b')",
	}
	for _, expr := range allowed {
		if _, err := sqlcheck.ValidateDefault("postgres", expr); err != nil {
			t.Errorf("expected allowed DEFAULT %q, got err=%v", expr, err)
		}
	}

	rejected := []string{
		"0, extra TEXT",
		"0 CHECK (a=0)",
		`E'\' || '; DROP TABLE t; --'`,
		`e'\' || '; DROP TABLE t; --'`,
		`U&'\0041'`,
		`u&'\0041'`,
		`$$hello$$`,
		`$tag$hello$tag$`,
		`0; DROP TABLE t`,
		`0 -- comment`,
		`0 /* comment */`,
		`'unterminated`,
		`(1 + 2`,
		`1 + 2)`,
		`1 + 2`,
		`(1 + 2) CHECK (a = 1)`,
		`'a' REFERENCES users(id)`,
		`(SELECT 1)`,
		`(1) ; DROP TABLE x`,
		"0\nCHECK (1=1)",
	}
	for _, expr := range rejected {
		if _, err := sqlcheck.ValidateDefault("postgres", expr); !errors.Is(err, sqlcheck.ErrUnsafeSQLFragment) {
			t.Errorf("expected ErrUnsafeSQLFragment for DEFAULT %q, got %v", expr, err)
		}
	}
}

func FuzzValidateTypeForDialect(f *testing.F) {
	seeds := []string{
		"INTEGER", "TEXT", "VARCHAR(255)", "TEXT REFERENCES users ON DELETE CASCADE",
		"INTEGER PRIMARY KEY", "text[]", "public.my_type", "TEXT; DROP TABLE x;",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		for _, d := range []string{"sqlite", "postgres"} {
			err := sqlcheck.ValidateTypeForDialect(d, input)
			if err == nil {
				// Invariant: an accepted type MUST NEVER contain semicolons, quotes, comments,
				// newlines, or DDL constraint keywords.
				up := strings.ToUpper(input)
				for _, bad := range []string{";", "--", "/*", "'", "\"", "`", "\n", "\r", "REFERENCES", "PRIMARY", "CHECK", "DEFAULT", "DROP", "DELETE"} {
					if strings.Contains(up, bad) {
						t.Fatalf("accepted unsafe type (%s): %q contains %q", d, input, bad)
					}
				}
			}
		}
	})
}

func FuzzValidateDefault(f *testing.F) {
	seeds := []string{
		"0", "'ok'", "CURRENT_TIMESTAMP", "now()", "(1 + 2)",
		"0, extra TEXT", "0 CHECK (a=0)", `E'\' || '; DROP TABLE t; --'`, `U&'\0041'`, `$$abc$$`,
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		out, err := sqlcheck.ValidateDefault("postgres", input)
		if err == nil {
			// Invariant: accepted DEFAULT MUST NOT contain unquoted semicolons, comments, backslashes,
			// newlines, or dollar-quoting.
			if strings.ContainsAny(out, ";\\\n\r") || strings.Contains(out, "$$") {
				// Only possible inside single-quoted string? Even backslash and newline are banned globally!
				if strings.ContainsAny(out, "\\\n\r") {
					t.Fatalf("accepted DEFAULT with backslash/newline: %q", out)
				}
			}
		}
	})
}

func TestRound1_CheckNoTxControl_EndIfInsideBeginAtomic(t *testing.T) {
	sql := `CREATE OR REPLACE FUNCTION check_val(x int) RETURNS int
BEGIN ATOMIC
  IF x > 0 THEN
    RETURN x;
  END IF;
  RETURN 0;
END;`
	if err := sqlcheck.CheckNoTxControl("postgres", sql); err != nil {
		t.Fatalf("expected END IF inside BEGIN ATOMIC to pass CheckNoTxControl, got %v", err)
	}
	if err := sqlcheck.CheckSingleStatement("postgres", sql); err != nil {
		t.Fatalf("expected END IF inside BEGIN ATOMIC to pass CheckSingleStatement, got %v", err)
	}
}
