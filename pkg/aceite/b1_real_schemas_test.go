package aceite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"

	_ "modernc.org/sqlite"
)

func TestAceite_B1_30RealSQLiteSchemas(t *testing.T) {
	cases := RealSQLiteSchemas30()
	if len(cases) != 30 {
		t.Fatalf("expected exactly 30 real SQLite schemas, got %d", len(cases))
	}

	ctx := context.Background()
	p := sqlite.New()
	eng := diff.NewEngine()

	accepted := 0
	var rejectedReasons []string

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), tc.Name+".db")
			sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
			if err != nil {
				t.Fatalf("Open(%s): %v", tc.Name, err)
			}
			defer sess.Close(ctx)

			for _, ddl := range tc.DDLs {
				if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
					t.Fatalf("seed DDL failed for %s: %v\nSQL: %s", tc.Name, err, ddl)
				}
			}

			realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			if err != nil {
				t.Fatalf("InspectRealm(%s): %v", tc.Name, err)
			}
			if len(realm.Schemas) == 0 {
				t.Fatalf("InspectRealm(%s) returned 0 schemas", tc.Name)
			}
			if len(realm.Schemas[0].UnsupportedObjects) > 0 {
				for _, u := range realm.Schemas[0].UnsupportedObjects {
					rejectedReasons = append(rejectedReasons, fmt.Sprintf("%s: %s %s (%s)", tc.Name, u.Kind, u.Name, u.Reason))
				}
				t.Fatalf("B1 FAIL: real-world schema %s (%s) was rejected as unsupported: %+v", tc.Name, tc.Origin, realm.Schemas[0].UnsupportedObjects)
			}

			// Full round-trip pipeline: Compare(empty, realm) -> GeneratePlan -> Exec in fresh DB -> Inspect -> Compare == 0
			emptyRealm := &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}}
			chgs, err := eng.Compare(ctx, emptyRealm, realm, p.DiffHooks(), plan.Capabilities{})
			if err != nil {
				t.Fatalf("Compare(empty, %s): %v", tc.Name, err)
			}
			ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
				ToolVersion: "b1-test",
				FromState:   emptyRealm,
				ToState:     realm,
				Changes:     chgs,
			}, p.DiffHooks(), p.PlanRenderer())
			if err != nil {
				t.Fatalf("GeneratePlan(%s): %v", tc.Name, err)
			}

			rebuiltPath := filepath.Join(t.TempDir(), tc.Name+"_rebuilt.db")
			rebuiltSess, err := p.Open(ctx, rebuiltPath, provider.OpenOptions{})
			if err != nil {
				t.Fatalf("Open(rebuilt %s): %v", tc.Name, err)
			}
			defer rebuiltSess.Close(ctx)

			for _, g := range ep.Groups {
				for _, op := range g.Operations {
					if strings.TrimSpace(op.SQL) == "" {
						continue
					}
					if err := rebuiltSess.Executor().ExecNonTx(ctx, op.SQL); err != nil {
						t.Fatalf("rebuilt Exec failed for %s: %v\nSQL: %s", tc.Name, err, op.SQL)
					}
				}
			}

			reRealm, err := rebuiltSess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			if err != nil {
				t.Fatalf("InspectRealm(rebuilt %s): %v", tc.Name, err)
			}
			if len(reRealm.Schemas[0].UnsupportedObjects) > 0 {
				t.Fatalf("rebuilt %s has UnsupportedObjects: %+v", tc.Name, reRealm.Schemas[0].UnsupportedObjects)
			}

			diffAfter, err := eng.Compare(ctx, realm, reRealm, p.DiffHooks(), plan.Capabilities{})
			if err != nil {
				t.Fatalf("Compare(orig, rebuilt) for %s: %v", tc.Name, err)
			}
			if len(diffAfter) != 0 {
				t.Fatalf("B1 FAIL: round-trip diff not empty for %s: %+v", tc.Name, diffAfter)
			}

			// Verify PRAGMA table_xinfo / foreign_key_list equivalence on every table
			origRaw, _ := sql.Open("sqlite", dbPath)
			reRaw, _ := sql.Open("sqlite", rebuiltPath)
			defer origRaw.Close()
			defer reRaw.Close()
			for _, tbl := range realm.Schemas[0].Tables {
				if gotOrig, gotRe := dumpPragma(origRaw, tbl.Name), dumpPragma(reRaw, tbl.Name); gotOrig != gotRe {
					t.Fatalf("B1 FAIL: PRAGMA mismatch on %s.%s\nORIG:\n%s\nREBUILT:\n%s", tc.Name, tbl.Name, gotOrig, gotRe)
				}
			}

			accepted++
		})
	}

	t.Logf("ACEITE_B1_REAL_SCHEMAS: accepted=%d/%d rejected=%d reasons=%v", accepted, len(cases), len(rejectedReasons), rejectedReasons)
}

func dumpPragma(db *sql.DB, tbl string) string {
	var sb strings.Builder
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA table_xinfo("%s")`, tbl),
		fmt.Sprintf(`PRAGMA foreign_key_list("%s")`, tbl),
	} {
		rows, err := db.Query(q)
		if err != nil {
			sb.WriteString("ERR:" + err.Error() + "\n")
			continue
		}
		cols, _ := rows.Columns()
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			_ = rows.Scan(ptrs...)
			for _, v := range vals {
				fmt.Fprintf(&sb, "%v|", v)
			}
			sb.WriteByte('\n')
		}
		_ = rows.Close()
	}
	return sb.String()
}

// TestAceite_B1_ViewsTriggersVirtualTablesRemainUnsupported confirms views, triggers,
// and virtual tables stay fail-closed as UnsupportedObject until G3.
func TestAceite_B1_ViewsTriggersVirtualTablesRemainUnsupported(t *testing.T) {
	ctx := context.Background()
	p := sqlite.New()

	cases := []struct {
		name string
		ddls []string
		kind string
	}{
		{
			name: "view",
			ddls: []string{
				`CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)`,
				`CREATE VIEW v_t AS SELECT id, name FROM t`,
			},
			kind: "view",
		},
		{
			name: "trigger",
			ddls: []string{
				`CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)`,
				`CREATE TRIGGER tr_t AFTER INSERT ON t BEGIN SELECT 1; END`,
			},
			kind: "trigger",
		},
		{
			name: "virtual_table_fts5",
			ddls: []string{
				`CREATE VIRTUAL TABLE docs_fts USING fts5(title, body)`,
			},
			kind: "virtual_table",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), tc.name+".db")
			sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close(ctx)
			for _, ddl := range tc.ddls {
				if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
					t.Fatal(err)
				}
			}
			realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			if err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "view":
				if len(realm.Schemas[0].Views) == 0 {
					t.Fatalf("expected view to be modeled in Schema.Views")
				}
			case "trigger":
				if len(realm.Schemas[0].Tables) == 0 || len(realm.Schemas[0].Tables[0].Triggers) == 0 {
					t.Fatalf("expected trigger to be modeled in Table.Triggers")
				}
			default:
				if len(realm.Schemas[0].UnsupportedObjects) == 0 {
					t.Fatalf("expected %s to be marked UnsupportedObject", tc.name)
				}
			}
		})
	}
}
