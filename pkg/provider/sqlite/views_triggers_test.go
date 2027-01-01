package sqlite_test

import (
	"context"
	"strings"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/hclschema"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

func TestSQLite_ViewsAndTriggers_InspectDiffHCLAndRebuild(t *testing.T) {
	ctx := context.Background()
	p := sqlite.New()

	// 1. Inspect SQLite DB with chained views (including CTE), and trigger
	ddl := []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL, active INTEGER NOT NULL DEFAULT 1);`,
		`CREATE TABLE audit_log (id INTEGER PRIMARY KEY AUTOINCREMENT, msg TEXT NOT NULL);`,
		`CREATE VIEW active_users AS WITH cte AS (SELECT id, email FROM users WHERE active = 1) SELECT id, email FROM cte;`,
		`CREATE VIEW active_emails AS SELECT email FROM active_users;`,
		`CREATE TRIGGER trg_users_insert AFTER INSERT ON users BEGIN INSERT INTO audit_log(msg) VALUES (NEW.email); END;`,
	}
	realm, err := sqlite.EvalSQLSandboxed(ctx, ":memory:", ddl)
	if err != nil {
		t.Fatalf("EvalSQLSandboxed: %v", err)
	}
	if len(realm.UnsupportedObjects) != 0 {
		t.Fatalf("expected 0 unsupported objects, got: %+v", realm.UnsupportedObjects)
	}
	sc := realm.Schemas[0]
	if len(sc.Views) != 2 {
		t.Fatalf("expected 2 views, got %d", len(sc.Views))
	}
	// Verify CTE name 'cte' is NOT in active_users.Deps
	for _, v := range sc.Views {
		if v.Name == "active_users" {
			for _, d := range v.Deps {
				if strings.EqualFold(d, "cte") {
					t.Fatalf("CTE 'cte' leaked into view Deps: %v", v.Deps)
				}
			}
		}
	}
	// Verify trigger attached to users
	var usersTbl *schema.Table
	for _, tbl := range sc.Tables {
		if tbl.Name == "users" {
			usersTbl = tbl
		}
	}
	if usersTbl == nil || len(usersTbl.Triggers) != 1 || usersTbl.Triggers[0].Name != "trg_users_insert" {
		t.Fatalf("expected trigger trg_users_insert on users, got: %+v", usersTbl)
	}

	// 2. HCL Marshal -> Unmarshal -> Diff == 0 changes
	hclOut, err := hclschema.MarshalSQLite(realm)
	if err != nil {
		t.Fatalf("MarshalSQLite: %v", err)
	}
	if !strings.Contains(hclOut, `view "active_users"`) || !strings.Contains(hclOut, `trigger "trg_users_insert"`) {
		t.Fatalf("HCL missing view or trigger blocks:\n%s", hclOut)
	}
	rtRealm, err := hclschema.UnmarshalSQLite([]byte(hclOut), "schema.hcl")
	if err != nil {
		t.Fatalf("UnmarshalSQLite: %v", err)
	}
	eng := diff.NewEngine()
	ep0, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   realm,
		ToState:     rtRealm,
		Options:     plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("roundtrip diff: %v", err)
	}
	for _, g := range ep0.Groups {
		if len(g.Operations) != 0 {
			t.Fatalf("expected 0 ops after HCL roundtrip, got: %+v", g.Operations)
		}
	}

	// 3. Diff from empty -> realm must emit active_users BEFORE active_emails (Kahn topo sort)
	empty := &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}}
	epAdd, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   empty,
		ToState:     realm,
		Options:     plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("empty->realm plan: %v", err)
	}
	var sqls []string
	idxActiveUsers, idxActiveEmails := -1, -1
	for _, g := range epAdd.Groups {
		for _, op := range g.Operations {
			sqls = append(sqls, op.SQL)
			if strings.Contains(op.SQL, `CREATE VIEW "active_users"`) {
				idxActiveUsers = len(sqls) - 1
			}
			if strings.Contains(op.SQL, `CREATE VIEW "active_emails"`) {
				idxActiveEmails = len(sqls) - 1
			}
		}
	}
	if idxActiveUsers < 0 || idxActiveEmails < 0 || idxActiveUsers >= idxActiveEmails {
		t.Fatalf("expected active_users before active_emails, got order: %v", sqls)
	}
	// Execute generated plan on fresh SQLite DB and verify it converges!
	replayed, err := sqlite.EvalSQLSandboxed(ctx, ":memory:", sqls)
	if err != nil {
		t.Fatalf("replay generated view/trigger DDL failed: %v\nSQL:\n%s", err, strings.Join(sqls, "\n"))
	}
	if len(replayed.Schemas[0].Views) != 2 {
		t.Fatalf("replayed views count mismatch: %d", len(replayed.Schemas[0].Views))
	}

	// 4. 12-step table rebuild on users MUST recreate trg_users_insert!
	targetRealm, err := sqlite.EvalSQLSandboxed(ctx, ":memory:", []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT, active INTEGER NOT NULL DEFAULT 1);`,
		`CREATE TABLE audit_log (id INTEGER PRIMARY KEY AUTOINCREMENT, msg TEXT NOT NULL);`,
		`CREATE VIEW active_users AS WITH cte AS (SELECT id, email FROM users WHERE active = 1) SELECT id, email FROM cte;`,
		`CREATE VIEW active_emails AS SELECT email FROM active_users;`,
		`CREATE TRIGGER trg_users_insert AFTER INSERT ON users BEGIN INSERT INTO audit_log(msg) VALUES (NEW.email); END;`,
	})
	if err != nil {
		t.Fatalf("target EvalSQLSandboxed: %v", err)
	}
	epRebuild, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   realm,
		ToState:     targetRealm,
		Options:     plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("rebuild plan: %v", err)
	}
	foundRecreateTrigger := false
	for _, g := range epRebuild.Groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, `CREATE TRIGGER "trg_users_insert"`) {
				foundRecreateTrigger = true
			}
		}
	}
	if !foundRecreateTrigger {
		t.Fatalf("12-step rebuild did not recreate trigger trg_users_insert! plan: %+v", epRebuild.Groups)
	}

	// 5. Cyclic view dependency must be rejected fail-closed
	cyclic := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "main",
		Views: []*schema.View{
			{Name: "v1", Schema: "main", Definition: "SELECT * FROM v2", Deps: []string{"v2"}},
			{Name: "v2", Schema: "main", Definition: "SELECT * FROM v1", Deps: []string{"v1"}},
		},
	}}}
	_, err = eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "test",
		FromState:   empty,
		ToState:     cyclic,
		Options:     plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err == nil || !strings.Contains(err.Error(), "ciclo") {
		t.Fatalf("expected cyclic view error, got: %v", err)
	}

	// 6. Virtual table stays reported as UnsupportedObject (SQL-12)
	sess, err := p.Open(ctx, ":memory:", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)
	_, err = sqlite.EvalSQLSandboxed(ctx, ":memory:", []string{`CREATE VIRTUAL TABLE docs USING fts5(content);`})
	if err == nil {
		rVT, _ := sqlite.EvalSQLSandboxed(ctx, ":memory:", []string{`CREATE VIRTUAL TABLE docs USING fts5(content);`})
		foundVT := false
		for _, u := range rVT.UnsupportedObjects {
			if u.Kind == "virtual_table" {
				foundVT = true
			}
		}
		if !foundVT {
			t.Fatalf("expected virtual_table in UnsupportedObjects, got %+v", rVT.UnsupportedObjects)
		}
	}
}
