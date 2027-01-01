package sqlcheck_test

import (
	"database/sql"
	"fmt"
	"testing"

	_ "modernc.org/sqlite"

	"stratum/pkg/sqlcheck"
)

// TestA7_BracketAndBacktickInjectionRejected verifies Parte A7:
// SQLite bracket [...] and backtick `...` identifiers cannot smuggle unbalanced parens,
// top-level commas, or extra columns into ValidateExpr / ValidateDefault.
func TestA7_BracketAndBacktickInjectionRejected(t *testing.T) {
	attacks := []string{
		`['] ) , evil TEXT, b TEXT AS ( [']`,
		"`'` ) , evil TEXT, b TEXT AS ( `'`",
		`[a] ) , evil TEXT, b TEXT AS ( [a]`,
		"`a` ) , evil TEXT, b TEXT AS ( `a`",
		`['] ) CHECK (1=1) , evil TEXT, b TEXT AS ( [']`,
	}

	for _, expr := range attacks {
		if err := sqlcheck.ValidateExpr("generated", expr); err == nil {
			t.Fatalf("A7 FAIL: ValidateExpr ACCEPTED bracket/backtick injection: %q", expr)
		}
		if _, err := sqlcheck.ValidateDefault("sqlite", expr); err == nil {
			t.Fatalf("A7 FAIL: ValidateDefault ACCEPTED bracket/backtick injection: %q", expr)
		}
	}
}

// FuzzA7_SQLiteExprColumnCountInvariant fuzzes ValidateExpr with brackets, backticks,
// double quotes, and single quotes; for every accepted expression, it creates a real
// SQLite table with 2 columns (col "'" + generated col "g") and asserts PRAGMA table_xinfo
// has strictly 2 columns (never 3+ via injection).
func FuzzA7_SQLiteExprColumnCountInvariant(f *testing.F) {
	seeds := []string{
		`['] ) , evil TEXT, b TEXT AS ( [']`,
		"`'` ) , evil TEXT, b TEXT AS ( `'`",
		`"'" || 'x'`,
		`['] || 'x'`,
		"`'` || 'x'",
		`1 + 2`,
		`lower("'")`,
	}
	for _, s := range seeds {
		f.Add(s)
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		f.Fatalf("open sqlite: %v", err)
	}
	f.Cleanup(func() { _ = db.Close() })

	f.Fuzz(func(t *testing.T, expr string) {
		if err := sqlcheck.ValidateExpr("generated", expr); err != nil {
			return
		}
		ddl := fmt.Sprintf(`CREATE TABLE t ("'" TEXT, g TEXT GENERATED ALWAYS AS (%s) VIRTUAL);`, expr)
		_, _ = db.Exec(`DROP TABLE IF EXISTS t;`)
		if _, err := db.Exec(ddl); err != nil {
			// Syntax/semantic error in SQLite is fine; we only care that if it succeeds, column count == 2.
			return
		}
		rows, err := db.Query(`PRAGMA table_xinfo(t);`)
		if err != nil {
			t.Fatalf("table_xinfo: %v", err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			count++
		}
		if count != 2 {
			t.Fatalf("A7 FUZZ FAIL: accepted expr %q created %d columns instead of 2! DDL: %s", expr, count, ddl)
		}
	})
}
