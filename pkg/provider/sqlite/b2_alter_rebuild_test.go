package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

func TestB2_NativeAlterTableVs12StepRebuild(t *testing.T) {
	ctx := context.Background()
	p := sqlite.New()
	eng := diff.NewEngine()

	// 1. Safe ADD COLUMN (nullable or NOT NULL with constant DEFAULT) -> native ALTER TABLE, NO rebuild.
	t.Run("native_add_column", func(t *testing.T) {
		from := &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "name", Type: "TEXT", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}}}
		to := &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "name", Type: "TEXT", Null: false},
					{Name: "bio", Type: "TEXT", Null: true},
					{Name: "active", Type: "INTEGER", Null: false, Default: "1"},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}}}
		chgs, err := eng.Compare(ctx, from, to, p.DiffHooks(), plan.Capabilities{})
		if err != nil {
			t.Fatalf("Compare: %v", err)
		}
		for _, ch := range chgs {
			if ch.Kind == plan.ChangeRebuildTable {
				t.Fatalf("expected native ADD COLUMN, got table rebuild: %s", ch.Reason)
			}
		}
		ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
			ToolVersion: "b2",
			FromState:   from,
			ToState:     to,
			Changes:     chgs,
		}, p.DiffHooks(), p.PlanRenderer())
		if err != nil {
			t.Fatalf("GeneratePlan: %v", err)
		}
		var sqls []string
		for _, g := range ep.Groups {
			for _, op := range g.Operations {
				sqls = append(sqls, op.SQL)
			}
		}
		joined := strings.Join(sqls, "\n")
		if !strings.Contains(joined, `ALTER TABLE "users" ADD COLUMN "bio" TEXT`) ||
			!strings.Contains(joined, `ALTER TABLE "users" ADD COLUMN "active" INTEGER NOT NULL DEFAULT 1`) {
			t.Fatalf("unexpected native ADD COLUMN SQL:\n%s", joined)
		}
	})

	// 2. Safe DROP COLUMN (unindexed, non-PK, non-FK, non-CHECK) -> native ALTER TABLE DROP COLUMN.
	t.Run("native_drop_column", func(t *testing.T) {
		from := &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "name", Type: "TEXT", Null: false},
					{Name: "legacy_note", Type: "TEXT", Null: true},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}}}
		to := &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "name", Type: "TEXT", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}}}
		chgs, err := eng.Compare(ctx, from, to, p.DiffHooks(), plan.Capabilities{})
		if err != nil {
			t.Fatalf("Compare: %v", err)
		}
		if len(chgs) != 1 || chgs[0].Kind != plan.ChangeDropColumn {
			t.Fatalf("expected single ChangeDropColumn, got %+v", chgs)
		}
		ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
			ToolVersion: "b2",
			FromState:   from,
			ToState:     to,
			Changes:     chgs,
			Options:     plan.PlanOptions{AllowDestructive: true},
		}, p.DiffHooks(), p.PlanRenderer())
		if err != nil {
			t.Fatalf("GeneratePlan: %v", err)
		}
		if !strings.Contains(ep.Groups[0].Operations[0].SQL, `ALTER TABLE "users" DROP COLUMN "legacy_note"`) {
			t.Fatalf("unexpected DROP COLUMN SQL: %s", ep.Groups[0].Operations[0].SQL)
		}
	})

	// 3. Unsafe ADD COLUMN (NOT NULL without DEFAULT) -> 12-step rebuild SQL.
	t.Run("unsafe_add_not_null_no_default_rebuilds", func(t *testing.T) {
		from := &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}}}
		to := &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "required_code", Type: "TEXT", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}}}
		chgs, err := eng.Compare(ctx, from, to, p.DiffHooks(), plan.Capabilities{})
		if err != nil {
			t.Fatalf("Compare: %v", err)
		}
		if len(chgs) != 1 || chgs[0].Kind != plan.ChangeRebuildTable {
			t.Fatalf("expected ChangeRebuildTable for NOT NULL col without DEFAULT, got %+v", chgs)
		}
	})

	// 4. Full 12-step rebuild execution preserves data and produces 0 diff afterward.
	t.Run("rebuild_12_step_preserves_data_and_zero_diff", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "rebuild.db")
		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close(ctx)

		if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE "items" ("id" INTEGER PRIMARY KEY, "price" INTEGER NOT NULL, "sku" TEXT NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		if err := sess.Executor().ExecNonTx(ctx, `CREATE INDEX "idx_items_sku" ON "items" ("sku")`); err != nil {
			t.Fatal(err)
		}
		if err := sess.Executor().ExecNonTx(ctx, `INSERT INTO "items" ("id", "price", "sku") VALUES (1, 100, 'A1'), (2, 250, 'B2')`); err != nil {
			t.Fatal(err)
		}

		from, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		if err != nil {
			t.Fatal(err)
		}

		// Change "price" type from INTEGER to REAL (forces 12-step rebuild)
		to := &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Schema: "main",
				Name:   "items",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "price", Type: "REAL", Null: false},
					{Name: "sku", Type: "TEXT", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
				Indexes: []*schema.Index{{
					Name:  "idx_items_sku",
					Parts: []schema.IndexPart{{Column: "sku"}},
				}},
			}},
		}}}

		ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
			ToolVersion: "b2",
			FromState:   from,
			ToState:     to,
		}, p.DiffHooks(), p.PlanRenderer())
		if err != nil {
			t.Fatalf("GeneratePlan: %v", err)
		}

		var allSQL []string
		for _, g := range ep.Groups {
			for _, op := range g.Operations {
				if strings.TrimSpace(op.SQL) != "" {
					allSQL = append(allSQL, op.SQL)
				}
			}
		}
		joined := strings.Join(allSQL, "\n")
		for _, mustHave := range []string{
			"PRAGMA foreign_keys = off",
			`CREATE TABLE "__new_items"`,
			`INSERT INTO "__new_items"`,
			`DROP TABLE "items"`,
			`ALTER TABLE "__new_items" RENAME TO "items"`,
			`CREATE INDEX "idx_items_sku"`,
			"PRAGMA foreign_key_check",
			"PRAGMA foreign_keys = on",
		} {
			if !strings.Contains(joined, mustHave) {
				t.Fatalf("12-step rebuild SQL missing %q:\n%s", mustHave, joined)
			}
		}

		// Execute the 12-step SQL and verify zero diff afterward.
		for _, stmt := range allSQL {
			if err := sess.Executor().ExecNonTx(ctx, stmt); err != nil {
				t.Fatalf("executing rebuild step %q failed: %v", stmt, err)
			}
		}
		after, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		rem, err := eng.Compare(ctx, after, to, p.DiffHooks(), plan.Capabilities{})
		if err != nil {
			t.Fatalf("Compare after rebuild: %v", err)
		}
		if len(rem) != 0 {
			t.Fatalf("expected 0 diff after rebuild, got %+v", rem)
		}
	})

	// 5. Never guess renames — emit warning when drop+add looks like a rename.
	t.Run("never_guess_renames_emit_warning", func(t *testing.T) {
		from := &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "old_email", Type: "TEXT", Null: true},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}}}
		to := &schema.Realm{Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "users",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "email", Type: "TEXT", Null: true},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			}},
		}}}
		ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
			ToolVersion: "b2",
			FromState:   from,
			ToState:     to,
			Options:     plan.PlanOptions{AllowDestructive: true},
		}, p.DiffHooks(), p.PlanRenderer())
		if err != nil {
			t.Fatalf("GeneratePlan: %v", err)
		}
		for _, g := range ep.Groups {
			for _, op := range g.Operations {
				if strings.Contains(strings.ToUpper(op.SQL), "RENAME COLUMN") {
					t.Fatalf("B2 FAIL: Stratum must never guess RENAME COLUMN, got %s", op.SQL)
				}
			}
		}
		foundWarn := false
		for _, g := range ep.Groups {
			for _, w := range g.Warnings {
				if strings.Contains(w, "old_email") && strings.Contains(w, "email") {
					foundWarn = true
				}
			}
		}
		if !foundWarn {
			t.Fatalf("B2 FAIL: expected possible-rename warning in PlanGroup.Warnings, got %+v", ep.Groups)
		}
	})
}

// TestSQLite_Rebuild12Step_PreservesOnDeleteCascadeChildRows verifies SQL-03B:
// rebuilding a parent table referenced by child rows with ON DELETE CASCADE
// must not delete child rows during DROP TABLE, because foreign_keys are disabled
// outside the transaction and verified with PRAGMA foreign_key_check afterward.
func TestSQLite_Rebuild12Step_PreservesOnDeleteCascadeChildRows(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "cascade.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.ExecContext(ctx, `
		PRAGMA foreign_keys = ON;
		CREATE TABLE parents (
			id INTEGER PRIMARY KEY,
			code TEXT NOT NULL,
			legacy TEXT
		);
		CREATE TABLE children (
			id INTEGER PRIMARY KEY,
			parent_id INTEGER NOT NULL REFERENCES parents(id) ON DELETE CASCADE,
			label TEXT NOT NULL
		);
		INSERT INTO parents (id, code, legacy) VALUES (1, 'A', 'old1'), (2, 'B', 'old2');
		INSERT INTO children (id, parent_id, label) VALUES (10, 1, 'c1'), (11, 1, 'c2'), (12, 2, 'c3');
	`)
	if err != nil {
		t.Fatalf("seed cascade db: %v", err)
	}

	p := sqlite.New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	defer sess.Close(ctx)
	from, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("inspect from: %v", err)
	}

	// Desired state: change column type on parents.code (TEXT -> INTEGER) to force 12-step rebuild
	// while keeping parents.id and children ON DELETE CASCADE intact.
	to := &schema.Realm{Schemas: []*schema.Schema{{
		Name: "main",
		Tables: []*schema.Table{
			{
				Name: "parents",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "code", Type: "VARCHAR(64)", Null: false},
					{Name: "legacy", Type: "TEXT", Null: true},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
			},
			{
				Name: "children",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "parent_id", Type: "INTEGER", Null: false},
					{Name: "label", Type: "TEXT", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
				ForeignKeys: []*schema.ForeignKey{{
					Name:       "fk_children_parent",
					Columns:    []string{"parent_id"},
					RefTable:   "parents",
					RefColumns: []string{"id"},
					OnDelete:   "CASCADE",
				}},
			},
		},
	}}}

	eng := diff.NewEngine()
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion: "sql-03b",
		FromState:   from,
		ToState:     to,
		Options:     plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		t.Fatalf("GeneratePlan: %v", err)
	}

	// Critical for SQL-03B: enable PRAGMA foreign_keys = ON on the SAME session that executes
	// the rebuild so DROP TABLE parents would cascade-delete children if the plan did not
	// properly disable foreign_keys outside the transaction first.
	if err := sess.Executor().ExecNonTx(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		t.Fatalf("enable foreign_keys on sess: %v", err)
	}

	hasFKOff := false
	hasFKCheck := false
	hasDropOld := false
	for _, g := range ep.Groups {
		for _, op := range g.Operations {
			upper := strings.ToUpper(op.SQL)
			if strings.Contains(upper, "PRAGMA FOREIGN_KEYS = OFF") {
				hasFKOff = true
			}
			if strings.Contains(upper, "PRAGMA FOREIGN_KEY_CHECK") {
				hasFKCheck = true
			}
			if strings.Contains(upper, "DROP TABLE") && strings.Contains(op.SQL, "parents") {
				hasDropOld = true
			}
			if strings.TrimSpace(op.SQL) == "" {
				continue
			}
			if err := sess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
				t.Fatalf("exec rebuild stmt %q: %v", op.SQL, err)
			}
		}
	}
	if !hasFKOff || !hasFKCheck || !hasDropOld {
		t.Fatalf("SQL-03B: expected 12-step rebuild with PRAGMA foreign_keys = OFF, DROP TABLE parents, PRAGMA foreign_key_check (got fkOff=%v fkCheck=%v dropOld=%v)", hasFKOff, hasFKCheck, hasDropOld)
	}

	// Verify 0 child rows were deleted by ON DELETE CASCADE during parent rebuild!
	var childCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM children`).Scan(&childCount); err != nil {
		t.Fatalf("count children: %v", err)
	}
	if childCount != 3 {
		t.Fatalf("SQL-03B FAIL: expected 3 child rows preserved after parent 12-step rebuild, got %d", childCount)
	}
	var parentCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM parents`).Scan(&parentCount); err != nil {
		t.Fatalf("count parents: %v", err)
	}
	if parentCount != 2 {
		t.Fatalf("SQL-03B FAIL: expected 2 parent rows preserved, got %d", parentCount)
	}
}
