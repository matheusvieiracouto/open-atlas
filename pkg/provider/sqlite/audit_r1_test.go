package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

func TestAuditR1_CollationSQLiAndDefaultDialectAndTempTableCollision(t *testing.T) {
	// 1. Collation SQL injection blocked
	if err := sqlcheck.ValidateCollationName(`NOCASE; DROP TABLE users; --`); err == nil {
		t.Fatalf("expected collation SQLi to be rejected")
	}
	if err := sqlcheck.ValidateCollationName(`NOCASE`); err != nil {
		t.Fatalf("expected NOCASE collation to be accepted: %v", err)
	}

	// 2. PG cast default rejected in SQLite dialect
	if _, err := sqlcheck.ValidateDefault("sqlite", "'abc'::text"); err == nil {
		t.Fatalf("expected PG :: cast to be rejected in sqlite ValidateDefault")
	}
	if _, err := sqlcheck.ValidateDefault("postgres", "'abc'::text"); err != nil {
		t.Fatalf("expected PG :: cast to be accepted in postgres ValidateDefault: %v", err)
	}

	// 3. Temp table collision during rebuild is avoided
	p := New()
	eng := diff.NewEngine()
	from := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "main",
		Tables: []*schema.Table{
			{
				Name: "items",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER"},
					{Name: "val", Type: "TEXT"},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			},
			{
				Name: "__stratum_new_items",
				Columns: []*schema.Column{
					{Name: "x", Type: "INTEGER"},
				},
			},
		},
	}}}
	to := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "main",
		Tables: []*schema.Table{
			{
				Name: "items",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER"},
					{Name: "val", Type: "INTEGER"}, // type change triggers 12-step rebuild
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			},
			{
				Name: "__stratum_new_items",
				Columns: []*schema.Column{
					{Name: "x", Type: "INTEGER"},
				},
			},
		},
	}}}
	ep, err := eng.GeneratePlan(context.Background(), plan.PlanRequest{
		ToolVersion: "test",
		FromState:   from,
		ToState:     to,
		Options:     plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan: %v", err)
	}
	for _, g := range ep.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, `CREATE TABLE "__stratum_new_items"`) {
				t.Fatalf("rebuild collided with existing __stratum_new_items table: %s", op.SQL)
			}
		}
	}

	// 4. Hardlink check decodes file://localhost and %20
	tmp := t.TempDir()
	spaced := filepath.Join(tmp, "my db.sqlite")
	if err := os.WriteFile(spaced, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	hard := filepath.Join(tmp, "hard.sqlite")
	if err := os.Link(spaced, hard); err != nil {
		t.Skipf("SKIP-WIN-SYMLINK-PRIV: hardlinks not supported: %v", err)
	}
	gotPath, err := decodeSQLiteFileURIPath("file://localhost" + strings.ReplaceAll(spaced, " ", "%20") + "?mode=rwc#frag")
	if err != nil {
		t.Fatalf("decodeSQLiteFileURIPath error: %v", err)
	}
	if gotPath != spaced {
		t.Fatalf("decodeSQLiteFileURIPath got %q, want %q", gotPath, spaced)
	}
}
