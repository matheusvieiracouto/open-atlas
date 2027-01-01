package sqlite

import (
	"strings"
	"testing"

	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

func TestSQLiteViewsTriggers_ReviewRegressions(t *testing.T) {
	t.Run("buildCreateViewSQL rejects SQL injection", func(t *testing.T) {
		_, err := buildCreateViewSQL(&schema.View{
			Name:       "v_evil",
			Definition: "SELECT 1; DROP TABLE users",
		})
		if err == nil {
			t.Fatal("expected error for multi-statement view definition")
		}
		_, err = buildCreateViewSQL(&schema.View{
			Name:       "v_nul",
			Definition: "SELECT 1\x00",
		})
		if err == nil {
			t.Fatal("expected error for NUL byte in view definition")
		}
	})

	t.Run("buildCreateTriggerSQL rejects SQL injection and allows nested CASE", func(t *testing.T) {
		_, err := buildCreateTriggerSQL(&schema.Trigger{
			Name:       "t_evil",
			Table:      "users",
			Timing:     "AFTER",
			Events:     []string{"INSERT"},
			Definition: "BEGIN SELECT 1; END; DROP TABLE users",
		})
		if err == nil {
			t.Fatal("expected error for trailing statement after END")
		}
		_, err = buildCreateTriggerSQL(&schema.Trigger{
			Name:       "t_evil_ev",
			Table:      "users",
			Timing:     "AFTER",
			Events:     []string{"INSERT ON users BEGIN SELECT 1; END; DROP TABLE users; --"},
			Definition: "BEGIN SELECT 1; END",
		})
		if err == nil {
			t.Fatal("expected error for malicious trigger event")
		}
		_, err = buildCreateTriggerSQL(&schema.Trigger{
			Name:       "t_multi",
			Table:      "users",
			Timing:     "AFTER",
			Events:     []string{"INSERT", "UPDATE"},
			Definition: "BEGIN SELECT 1; END",
		})
		if err == nil {
			t.Fatal("expected error for multiple trigger events")
		}
		sqlStr, err := buildCreateTriggerSQL(&schema.Trigger{
			Name:       "t_ok",
			Table:      "users",
			Timing:     "AFTER",
			Events:     []string{"UPDATE OF email, name"},
			Definition: "FOR EACH ROW BEGIN UPDATE users SET flag = CASE WHEN NEW.email != '' THEN 1 ELSE 0 END WHERE id = NEW.id; END",
		})
		if err != nil {
			t.Fatalf("unexpected error for valid nested CASE trigger: %v", err)
		}
		if !strings.Contains(sqlStr, `UPDATE OF "email", "name"`) {
			t.Fatalf("expected quoted UPDATE OF columns, got: %s", sqlStr)
		}
	})

	t.Run("parseSQLiteCreateTrigger malformed UPDATE OF does not panic", func(t *testing.T) {
		_, err := parseSQLiteCreateTrigger("main", "t_bad", "users", "CREATE TRIGGER t_bad AFTER UPDATE OF email")
		if err == nil {
			t.Fatal("expected error for malformed UPDATE OF without ON")
		}
	})

	t.Run("parseSQLiteCreateTrigger allows trailing comment after END", func(t *testing.T) {
		trg, err := parseSQLiteCreateTrigger("main", "t_comment", "users",
			"CREATE TRIGGER t_comment AFTER INSERT ON users BEGIN SELECT 1; END -- trailing comment")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.HasSuffix(trg.Definition, "END") {
			t.Fatalf("expected Definition trimmed to END, got: %q", trg.Definition)
		}
	})

	t.Run("sortViewsTopo rejects single-view self-cycle", func(t *testing.T) {
		_, err := sortViewsTopo([]*schema.View{
			{Name: "v_self", Definition: "SELECT * FROM v_self"},
		})
		if err == nil {
			t.Fatal("expected self-cycle error")
		}
	})

	t.Run("extractViewDeps handles comma-joins and excludes CTEs", func(t *testing.T) {
		toks, err := sqlcheck.Tokenize("sqlite",
			"WITH cte1 AS (SELECT id FROM base_t) SELECT * FROM cte1, v_a AS a, main.v_b b WHERE a.id = b.id")
		if err != nil {
			t.Fatalf("tokenize: %v", err)
		}
		deps := extractViewDeps(toks)
		got := strings.Join(deps, ",")
		if got != "base_t,v_a,v_b" {
			t.Fatalf("expected base_t,v_a,v_b, got %q", got)
		}
	})

	t.Run("normalizeSQLiteBody matches quoted and unquoted identifiers case-insensitively", func(t *testing.T) {
		a := normalizeSQLiteBody(`SELECT "Email", ID FROM Users WHERE Active = 1`)
		b := normalizeSQLiteBody(`select email, id from "users" where active = 1;`)
		if a != b {
			t.Fatalf("expected normalized match, got %q vs %q", a, b)
		}
	})
}
