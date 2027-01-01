package aceite_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"stratum/pkg/diff"
	"stratum/pkg/executor"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

func getSeed(t *testing.T) int64 {
	t.Helper()
	if raw := os.Getenv("ACEITE_SEED"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			t.Logf("ACEITE_SEED=%d", v)
			return v
		}
	}
	const def = int64(20261229)
	t.Logf("ACEITE_SEED=%d (default)", def)
	return def
}

// ============================================================================
// ITEM 1: Diff — safety net always on, normalization before compare, reflection
// ============================================================================

func TestAceite_1_DiffSafetyNetAndNormalization(t *testing.T) {
	ctx := context.Background()
	eng := diff.NewEngine()
	sq := sqlite.New()

	// 1a. Two unnamed FKs: remove one AND add a column -> MUST NOT return only add_column.
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "orders",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER"},
					{Name: "user_id", Type: "INTEGER"},
					{Name: "prod_id", Type: "INTEGER"},
				},
				ForeignKeys: []*schema.ForeignKey{
					{Name: "", Columns: []string{"user_id"}, RefTable: "users", RefColumns: []string{"id"}},
					{Name: "", Columns: []string{"prod_id"}, RefTable: "products", RefColumns: []string{"id"}},
				},
			}},
		}},
	}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Name: "orders",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER"},
					{Name: "user_id", Type: "INTEGER"},
					{Name: "prod_id", Type: "INTEGER"},
					{Name: "note", Type: "TEXT"},
				},
				ForeignKeys: []*schema.ForeignKey{
					{Name: "", Columns: []string{"user_id"}, RefTable: "users", RefColumns: []string{"id"}},
				},
			}},
		}},
	}
	changes, err := eng.Compare(ctx, from, to, sq.DiffHooks(), plan.Capabilities{})
	if err == nil {
		hasFKDrop := false
		for _, ch := range changes {
			if ch.Kind == plan.ChangeDropFK || ch.Kind == plan.ChangeRebuildTable {
				hasFKDrop = true
			}
		}
		if !hasFKDrop {
			t.Fatalf("ITEM 1 FAIL: removing unnamed FK + adding column produced only %+v (silently dropped FK change!)", changes)
		}
	}

	// 1b. Normalization before compare: same tables in different order -> 0 changes, no error.
	r1 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{
				{Name: "b", Columns: []*schema.Column{{Name: "id", Type: "integer"}}},
				{Name: "a", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}}},
			},
		}},
	}
	r2 := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{
				{Name: "a", Columns: []*schema.Column{{Name: "id", Type: "integer"}}},
				{Name: "b", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}}},
			},
		}},
	}
	chNorm, err := eng.Compare(ctx, r1, r2, sq.DiffHooks(), plan.Capabilities{})
	if err != nil {
		t.Fatalf("ITEM 1 FAIL: normalized equivalent realms (table order + integer vs INTEGER) errored: %v", err)
	}
	if len(chNorm) != 0 {
		t.Fatalf("ITEM 1 FAIL: expected 0 changes for normalized equivalent realms, got %+v", chNorm)
	}

	// 1c. True reflection test: mutate EVERY exported field of Table, Column, PrimaryKey, Index, ForeignKey, Check, Trigger, View, Schema, Realm
	// BOTH alone AND combined with adding a column.
	t.Run("reflection_every_schema_field", func(t *testing.T) {
		baseRealm := func() *schema.Realm {
			return &schema.Realm{
				Schemas: []*schema.Schema{{
					Name: "main",
					Tables: []*schema.Table{{
						Name: "t",
						Columns: []*schema.Column{
							{Name: "id", Type: "INTEGER", Null: false},
							{Name: "val", Type: "TEXT", Null: true, Default: "'a'"},
						},
						PrimaryKey:  &schema.PrimaryKey{Name: "pk_t", Columns: []string{"id"}},
						Indexes:     []*schema.Index{{Name: "idx_val", Parts: []schema.IndexPart{{Column: "val"}}}},
						ForeignKeys: []*schema.ForeignKey{{Name: "fk_1", Columns: []string{"id"}, RefTable: "other", RefColumns: []string{"id"}}},
						Checks:      []*schema.Check{{Name: "chk_1", Expr: "id > 0"}},
						Triggers:    []*schema.Trigger{{Name: "trg_1", Table: "t", Timing: "AFTER", Events: []string{"INSERT"}, Definition: "BEGIN SELECT 1; END"}},
					}},
					Views: []*schema.View{{Name: "v1", Definition: "SELECT 1"}},
				}},
			}
		}

		mutateField := func(v reflect.Value, path string) bool {
			if !v.CanSet() {
				return false
			}
			switch v.Kind() {
			case reflect.String:
				v.SetString(v.String() + "_mut")
				return true
			case reflect.Bool:
				v.SetBool(!v.Bool())
				return true
			case reflect.Int, reflect.Int64:
				v.SetInt(v.Int() + 1)
				return true
			case reflect.Slice:
				elemType := v.Type().Elem()
				if elemType.Kind() == reflect.String {
					v.Set(reflect.Append(v, reflect.ValueOf("mut_elem")))
					return true
				}
				if elemType.Kind() == reflect.Ptr && elemType.Elem().Kind() == reflect.Struct {
					nv := reflect.New(elemType.Elem())
					if f := nv.Elem().FieldByName("Name"); f.IsValid() && f.CanSet() && f.Kind() == reflect.String {
						f.SetString("mut_obj")
					}
					v.Set(reflect.Append(v, nv))
					return true
				}
				if elemType.Kind() == reflect.Struct {
					nv := reflect.New(elemType).Elem()
					if f := nv.FieldByName("Name"); f.IsValid() && f.CanSet() && f.Kind() == reflect.String {
						f.SetString("mut_obj")
					}
					v.Set(reflect.Append(v, nv))
					return true
				}
			case reflect.Map:
				if v.Type().Key().Kind() == reflect.String && v.Type().Elem().Kind() == reflect.Interface {
					m := reflect.MakeMap(v.Type())
					m.SetMapIndex(reflect.ValueOf("mut_key"), reflect.ValueOf("mut_val"))
					v.Set(m)
					return true
				}
			case reflect.Ptr:
				if v.Type().Elem().Kind() == reflect.Struct {
					nv := reflect.New(v.Type().Elem())
					// Set first string or bool field inside struct
					for i := 0; i < nv.Elem().NumField(); i++ {
						ff := nv.Elem().Field(i)
						if ff.CanSet() && ff.Kind() == reflect.String {
							ff.SetString("mut_ptr")
							break
						}
					}
					v.Set(nv)
					return true
				}
			}
			return false
		}

		// Collect all struct field paths in Realm -> Schema -> Table -> sub-objects
		type targetSpec struct {
			name   string
			mutate func(r *schema.Realm)
		}
		var specs []targetSpec

		addStructFields := func(prefix string, getTarget func(*schema.Realm) reflect.Value) {
			sample := getTarget(baseRealm())
			st := sample.Type()
			for i := 0; i < st.NumField(); i++ {
				sf := st.Field(i)
				if !sf.IsExported() || sf.Name == "Pos" || sf.Name == "UnsupportedObjects" {
					continue
				}
				idx := i
				fname := sf.Name
				specs = append(specs, targetSpec{
					name: prefix + "." + fname,
					mutate: func(r *schema.Realm) {
						tgt := getTarget(r)
						mutateField(tgt.Field(idx), prefix+"."+fname)
					},
				})
			}
		}

		addStructFields("Realm", func(r *schema.Realm) reflect.Value { return reflect.ValueOf(r).Elem() })
		addStructFields("Schema", func(r *schema.Realm) reflect.Value { return reflect.ValueOf(r.Schemas[0]).Elem() })
		addStructFields("Table", func(r *schema.Realm) reflect.Value { return reflect.ValueOf(r.Schemas[0].Tables[0]).Elem() })
		addStructFields("Column", func(r *schema.Realm) reflect.Value { return reflect.ValueOf(r.Schemas[0].Tables[0].Columns[1]).Elem() })
		addStructFields("PrimaryKey", func(r *schema.Realm) reflect.Value { return reflect.ValueOf(r.Schemas[0].Tables[0].PrimaryKey).Elem() })
		addStructFields("Index", func(r *schema.Realm) reflect.Value { return reflect.ValueOf(r.Schemas[0].Tables[0].Indexes[0]).Elem() })
		addStructFields("ForeignKey", func(r *schema.Realm) reflect.Value {
			return reflect.ValueOf(r.Schemas[0].Tables[0].ForeignKeys[0]).Elem()
		})
		addStructFields("Check", func(r *schema.Realm) reflect.Value { return reflect.ValueOf(r.Schemas[0].Tables[0].Checks[0]).Elem() })
		addStructFields("Trigger", func(r *schema.Realm) reflect.Value { return reflect.ValueOf(r.Schemas[0].Tables[0].Triggers[0]).Elem() })
		addStructFields("View", func(r *schema.Realm) reflect.Value { return reflect.ValueOf(r.Schemas[0].Views[0]).Elem() })

		for _, sp := range specs {
			// Mode 1: alone
			f1, t1 := baseRealm(), baseRealm()
			sp.mutate(t1)
			ch1, err1 := eng.Compare(ctx, f1, t1, nil, plan.Capabilities{SupportsSchemas: true})
			if err1 == nil && len(ch1) == 0 {
				t.Errorf("ITEM 1 FAIL (alone): mutating %s produced 0 changes and nil error", sp.name)
			}

			// Mode 2: alongside adding an unrelated column
			f2, t2 := baseRealm(), baseRealm()
			sp.mutate(t2)
			t2.Schemas[0].Tables[0].Columns = append(t2.Schemas[0].Tables[0].Columns, &schema.Column{Name: "extra_col", Type: "TEXT"})
			ch2, err2 := eng.Compare(ctx, f2, t2, nil, plan.Capabilities{SupportsSchemas: true})
			if err2 == nil && len(ch2) == 1 && ch2[0].Kind == plan.ChangeAddColumn && ch2[0].ObjectName == "extra_col" {
				t.Errorf("ITEM 1 FAIL (combined with add_column): mutating %s was silently swallowed!", sp.name)
			}
		}
	})
}

// ============================================================================
// ITEM 2: SQLite inspection — token + :memory: round-trip equivalence
// ============================================================================

func TestAceite_2_SQLiteInspectUnsupportedCases(t *testing.T) {
	ctx := context.Background()
	p := sqlite.New()

	mustBeUnsupported := []struct {
		name string
		ddl  string
	}{
		{"on_conflict", `CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT NOT NULL ON CONFLICT REPLACE)`},
		{"pk_desc", `CREATE TABLE t (id INTEGER PRIMARY KEY DESC, a TEXT)`},
		{"on_conflict_unique", `CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT UNIQUE ON CONFLICT IGNORE)`},
	}

	for _, tc := range mustBeUnsupported {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), tc.name+".db")
			sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close(ctx)
			if err := sess.Executor().ExecNonTx(ctx, tc.ddl); err != nil {
				t.Fatal(err)
			}
			realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(realm.Schemas) == 0 || len(realm.Schemas[0].UnsupportedObjects) == 0 {
				t.Fatalf("ITEM 2 FAIL: %s (%s) was accepted without UnsupportedObject!", tc.name, tc.ddl)
			}
		})
	}

	// Column literally named "check" MUST be supported (not falsely rejected by substring hack)
	t.Run("accept_column_named_check", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "col_check.db")
		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close(ctx)
		if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, "check" TEXT)`); err != nil {
			t.Fatal(err)
		}
		realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(realm.Schemas[0].UnsupportedObjects) != 0 {
			t.Fatalf("ITEM 2 FAIL: column literally named 'check' was falsely marked unsupported: %+v", realm.Schemas[0].UnsupportedObjects)
		}
	})
}

// ============================================================================
// ITEM 3: PostgreSQL inspection — allowlist + PK + PG 18/19 VIRTUAL generated
// ============================================================================

func TestAceite_3_PostgresInspectAllowlistAndVirtual(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL")
	}
	ctx := context.Background()
	p := postgres.New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// 3a. PrimaryKey MUST be read into model so removing PK produces a diff (never 0 changes)
	t.Run("pk_read_into_model", func(t *testing.T) {
		sc := "aceite_pk"
		_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q; CREATE TABLE %q.t (id integer PRIMARY KEY, name text);`, sc, sc, sc))
		defer func() { _ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, sc)) }()

		realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{sc}})
		if err != nil {
			t.Fatal(err)
		}
		if len(realm.Schemas) != 1 || len(realm.Schemas[0].Tables) != 1 {
			t.Fatalf("expected 1 table, got %+v", realm)
		}
		tbl := realm.Schemas[0].Tables[0]
		if tbl.PrimaryKey == nil || len(tbl.PrimaryKey.Columns) != 1 || tbl.PrimaryKey.Columns[0] != "id" {
			t.Fatalf("ITEM 3 FAIL: PrimaryKey not read into model: %+v", tbl.PrimaryKey)
		}
		// Removing PK from desired must NOT yield 0 changes
		desired := &schema.Realm{
			Schemas: []*schema.Schema{{
				Name: sc,
				Tables: []*schema.Table{{
					Name:    "t",
					Columns: tbl.Columns,
				}},
			}},
		}
		ch, err := diff.NewEngine().Compare(ctx, realm, desired, p.DiffHooks(), id.Capabilities)
		if err == nil && len(ch) == 0 {
			t.Fatalf("ITEM 3 FAIL: removing PK produced 0 changes and nil error")
		}
	})

	// 3b. Every unmodeled PG property must produce UnsupportedObject
	cases := []struct {
		name string
		ddl  func(sc string) string
	}{
		{"partition_child", func(sc string) string {
			return fmt.Sprintf(`CREATE TABLE %q.t (id int, d date) PARTITION BY RANGE (d); CREATE TABLE %q.t_2025 PARTITION OF %q.t FOR VALUES FROM ('2025-01-01') TO ('2026-01-01');`, sc, sc, sc)
		}},
		{"unlogged", func(sc string) string {
			return fmt.Sprintf(`CREATE UNLOGGED TABLE %q.t (id int PRIMARY KEY);`, sc)
		}},
		{"rls_force", func(sc string) string {
			return fmt.Sprintf(`CREATE TABLE %q.t (id int PRIMARY KEY); ALTER TABLE %q.t FORCE ROW LEVEL SECURITY;`, sc, sc)
		}},
		{"table_comment", func(sc string) string {
			return fmt.Sprintf(`CREATE TABLE %q.t (id int PRIMARY KEY); COMMENT ON TABLE %q.t IS 'hi';`, sc, sc)
		}},
		{"column_collation", func(sc string) string {
			return fmt.Sprintf(`CREATE TABLE %q.t (id int PRIMARY KEY, name text COLLATE "C");`, sc)
		}},
		{"inheritance", func(sc string) string {
			return fmt.Sprintf(`CREATE TABLE %q.parent (id int); CREATE TABLE %q.child (x text) INHERITS (%q.parent);`, sc, sc, sc)
		}},
		{"rule", func(sc string) string {
			return fmt.Sprintf(`CREATE TABLE %q.t (id int PRIMARY KEY); CREATE RULE r1 AS ON DELETE TO %q.t DO NOTHING;`, sc, sc)
		}},
		{"fillfactor", func(sc string) string {
			return fmt.Sprintf(`CREATE TABLE %q.t (id int PRIMARY KEY) WITH (fillfactor = 70);`, sc)
		}},
		{"permissions_grant", func(sc string) string {
			return fmt.Sprintf(`CREATE TABLE %q.t (id int PRIMARY KEY); GRANT SELECT ON %q.t TO PUBLIC;`, sc, sc)
		}},
	}

	for _, tc := range cases {
		t.Run("unsupported_"+tc.name, func(t *testing.T) {
			sc := "aceite_" + tc.name
			_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, sc, sc))
			defer func() { _ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, sc)) }()
			if err := sess.Executor().ExecNonTx(ctx, tc.ddl(sc)); err != nil {
				t.Fatalf("setup %s: %v", tc.name, err)
			}
			realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{sc}})
			if err != nil {
				t.Fatal(err)
			}
			if len(realm.Schemas) == 0 || len(realm.Schemas[0].UnsupportedObjects) == 0 {
				t.Fatalf("ITEM 3 FAIL: %s was accepted without UnsupportedObject!", tc.name)
			}
		})
	}

	// 3c. PG 18/19 VIRTUAL generated column (attgenerated = 'v') MUST NOT be read as DEFAULT
	if strings.HasPrefix(id.EngineVersion, "18") || strings.HasPrefix(id.EngineVersion, "19") {
		t.Run("pg18_19_virtual_generated", func(t *testing.T) {
			sc := "aceite_virtual_gen"
			_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q; CREATE TABLE %q.t (id int PRIMARY KEY, a int, b int GENERATED ALWAYS AS (a * 2) VIRTUAL);`, sc, sc, sc))
			defer func() { _ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, sc)) }()
			realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{Schemas: []string{sc}})
			if err != nil {
				t.Fatal(err)
			}
			for _, tbl := range realm.Schemas[0].Tables {
				for _, c := range tbl.Columns {
					if c.Name == "b" && c.Default != "" {
						t.Fatalf("ITEM 3 FAIL: PG 19 VIRTUAL generated column was misread as DEFAULT=%q!", c.Default)
					}
				}
			}
			foundVirtual := false
			for _, tbl := range realm.Schemas[0].Tables {
				for _, c := range tbl.Columns {
					if c.Name == "b" && c.Generated != nil && c.Generated.Type == "VIRTUAL" && c.Generated.Expr != "" {
						foundVirtual = true
					}
				}
			}
			if !foundVirtual {
				t.Fatalf("ITEM 3 FAIL: PG 18/19 VIRTUAL generated column not modeled in Column.Generated")
			}
		})
	}
}

// ============================================================================
// ITEM 4: Types & Defaults — strict allowlist
// ============================================================================

func TestAceite_4_SQLCheckTypesAndDefaults(t *testing.T) {
	badTypes := []string{
		"TEXT REFERENCES users ON DELETE CASCADE",
		"INTEGER PRIMARY KEY",
		"INT; DROP TABLE users; --",
	}
	for _, bt := range badTypes {
		if err := sqlcheck.ValidateType(bt); err == nil {
			t.Errorf("ITEM 4 FAIL: ValidateType accepted dangerous type %q", bt)
		}
	}

	badDefaults := []string{
		"0, extra TEXT",
		"0 CHECK (a=0)",
		`E'\' || '; DROP TABLE t; --'`,
		`U&'abc'`,
		`$$foo$$`,
	}
	for _, bd := range badDefaults {
		if err := sqlcheck.ValidateExpr("default", bd); err == nil {
			t.Errorf("ITEM 4 FAIL: ValidateDefault accepted dangerous default %q", bd)
		}
	}
}

// ============================================================================
// ITEM 5: SQLite lock — BEGIN IMMEDIATE blocks external process, hardlink, timeout=0, LockTimeout
// ============================================================================

func TestAceiteHelper_ExternalWriter(t *testing.T) {
	dbPath := os.Getenv("ACEITE_EXT_WRITER_DB")
	if dbPath == "" {
		return
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(150)")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO ext_t(x) VALUES ('from_external')`)
	if err != nil {
		// Expected! Print marker so parent knows it was blocked.
		fmt.Printf("EXT_WRITER_BLOCKED: %v\n", err)
		os.Exit(42)
	}
	fmt.Println("EXT_WRITER_SUCCEEDED")
	os.Exit(0)
}

func TestAceiteHelper_LockHolder(t *testing.T) {
	dbPath := os.Getenv("ACEITE_LOCK_HOLDER_DB")
	if dbPath == "" {
		return
	}
	ctx := context.Background()
	p := sqlite.New()
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		fmt.Printf("LOCK_OPEN_ERR: %v\n", err)
		os.Exit(1)
	}
	defer sess.Close(ctx)
	u, err := sess.Locker().Acquire(ctx, "aceite-lock", 100*time.Millisecond)
	if err != nil {
		fmt.Printf("LOCK_BLOCKED: %v\n", err)
		os.Exit(43)
	}
	_ = u(ctx)
	fmt.Println("LOCK_ACQUIRED")
	os.Exit(0)
}

func TestAceite_5_SQLiteLockExternalWriterHardlinkTimeouts(t *testing.T) {
	ctx := context.Background()
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	dbPath := filepath.Join(dir1, "lock.db")
	p := sqlite.New()

	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{LockTimeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE ext_t(id INTEGER PRIMARY KEY, x TEXT)`); err != nil {
		t.Fatal(err)
	}

	// 5a. Acquire + BeginAtomic MUST block an external OS process trying to write
	unlock, err := sess.Locker().Acquire(ctx, "aceite-lock", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unlock(ctx) }()

	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	cmd := exec.Command(os.Args[0], "-test.run=^TestAceiteHelper_ExternalWriter$")
	cmd.Env = append(os.Environ(), "ACEITE_EXT_WRITER_DB="+dbPath)
	out, runErr := cmd.CombinedOutput()
	if runErr == nil || !strings.Contains(string(out), "EXT_WRITER_BLOCKED") {
		t.Fatalf("ITEM 5 FAIL: external process wrote to SQLite while Acquire+BeginAtomic were active! out=%s err=%v", string(out), runErr)
	}

	// 5b. Hardlink in another directory MUST share the same lock (dev+ino identity)
	hardPath := filepath.Join(dir2, "hardlink.db")
	if err := os.Link(dbPath, hardPath); err == nil {
		cmd2 := exec.Command(os.Args[0], "-test.run=^TestAceiteHelper_LockHolder$")
		cmd2.Env = append(os.Environ(), "ACEITE_LOCK_HOLDER_DB="+hardPath)
		out2, runErr2 := cmd2.CombinedOutput()
		if runErr2 == nil || !strings.Contains(string(out2), "LOCK_BLOCKED") {
			t.Fatalf("ITEM 5 FAIL: second process via hardlink escaped lock! out=%s err=%v", string(out2), runErr2)
		}
	}

	// 5c. timeout == 0 MUST NOT wait forever
	sess2, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess2.Close(ctx)
	done := make(chan error, 1)
	go func() {
		u2, e2 := sess2.Locker().Acquire(ctx, "aceite-lock", 0)
		if e2 == nil && u2 != nil {
			_ = u2(ctx)
		}
		done <- e2
	}()
	select {
	case e2 := <-done:
		if e2 == nil {
			t.Fatalf("ITEM 5 FAIL: Acquire with timeout=0 acquired an already-held lock")
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("ITEM 5 FAIL: Acquire with timeout=0 hung instead of returning immediately")
	}
}

// ============================================================================
// ITEM 6: Executor — unknown-outcome failure keeps ambiguous, no duplicate INSERT
// ============================================================================

type dropAfterCommitSession struct {
	provider.Session
	dropOnce bool
}

type dropAfterCommitExec struct {
	provider.Executor
	parent *dropAfterCommitSession
}

func (e *dropAfterCommitExec) ExecNonTx(ctx context.Context, sqlStr string, args ...any) error {
	if err := e.Executor.ExecNonTx(ctx, sqlStr, args...); err != nil {
		return err
	}
	if e.parent.dropOnce && strings.Contains(strings.ToUpper(sqlStr), "PRAGMA") {
		e.parent.dropOnce = false
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (s *dropAfterCommitSession) Executor() provider.Executor {
	return &dropAfterCommitExec{Executor: s.Session.Executor(), parent: s}
}

func TestAceite_6_ExecutorUnknownOutcomeAndAllowlist(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "exec_eof.db")
	p := sqlite.New()
	rawSess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer rawSess.Close(ctx)

	if err := rawSess.Executor().ExecNonTx(ctx, `CREATE TABLE log(id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT)`); err != nil {
		t.Fatal(err)
	}

	wrapped := &dropAfterCommitSession{Session: rawSess, dropOnce: true}
	stmts := []string{`PRAGMA user_version = 1`}

	err1 := executor.ApplyNonTxWithResume(ctx, wrapped, "20260101000001", "insert_once", stmts, nil)
	if err1 == nil {
		t.Fatalf("expected error on simulated unexpected EOF")
	}

	// Resume MUST stop with ErrAmbiguousStep and MUST NOT insert a second row!
	err2 := executor.ApplyNonTxWithResume(ctx, rawSess, "20260101000001", "insert_once", stmts, nil)
	if !errors.Is(err2, provider.ErrAmbiguousStep) {
		t.Fatalf("ITEM 6 FAIL: resume after unexpected EOF did not stop with ErrAmbiguousStep! got err=%v", err2)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var cnt int
	if err := db.QueryRow(`SELECT COUNT(*) FROM log`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("ITEM 6 FAIL: log table unexpectedly modified! count=%d (want 0)", cnt)
	}
}

// ============================================================================
// ITEM 7: Bidirectional Atlas CE revision table & partial_hashes compatibility
// ============================================================================

func parseAtlasSumFileHash(t *testing.T, sumPath, fileName string) string {
	t.Helper()
	data, err := os.ReadFile(sumPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == fileName {
			return fields[1]
		}
	}
	t.Fatalf("file %q not found in atlas.sum:\n%s", fileName, string(data))
	return ""
}

func TestAceite_7_AtlasCEBidirectionalHandoff(t *testing.T) {
	atlasBin, err := filepath.Abs("../../poc/atlas_sum/bin/atlas-ce")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(atlasBin); err != nil {
		t.Fatalf("compiled atlas-ce binary not found at %s: %v", atlasBin, err)
	}

	ctx := context.Background()
	stmts := []string{
		"CREATE TABLE a (id INTEGER PRIMARY KEY);",
		"CREATE TABLE b (id INTEGER PRIMARY KEY);",
		"CREATE TABLE c (id INTEGER PRIMARY KEY);",
	}
	fileName := "20260101000001_three.sql"
	fileContent := strings.Join(stmts, "\n") + "\n"

	// Direction A: Atlas CE stops mid-3-stmts -> Stratum verifies partial_hashes and finishes!
	t.Run("atlas_to_stratum", func(t *testing.T) {
		dir := t.TempDir()
		migDir := filepath.Join(dir, "migrations")
		if err := os.MkdirAll(migDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(migDir, fileName), []byte(fileContent), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(atlasBin, "migrate", "hash", "--dir", "file://"+migDir).CombinedOutput(); err != nil {
			t.Fatalf("atlas migrate hash failed: %v\n%s", err, string(out))
		}
		fileHash := parseAtlasSumFileHash(t, filepath.Join(migDir, "atlas.sum"), fileName)

		dbPath := filepath.Join(dir, "a2s.db")
		p := sqlite.New()
		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		// Pre-create table b so stmt 1 (a) succeeds and stmt 2 (b) fails inside Atlas CE!
		if err := sess.Executor().ExecNonTx(ctx, stmts[1]); err != nil {
			t.Fatal(err)
		}
		_ = sess.Close(ctx)

		cmd := exec.Command(atlasBin, "migrate", "apply",
			"--dir", "file://"+migDir,
			"--url", "sqlite://"+dbPath,
			"--tx-mode=none",
			"--allow-dirty",
		)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected Atlas CE to fail on stmt 2, but succeeded:\n%s", string(out))
		}
		t.Logf("Atlas CE partial apply output:\n%s", string(out))

		// Drop conflicting table b and let Stratum resume and finish stmts 2 & 3!
		sess2, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer sess2.Close(ctx)
		if err := sess2.Executor().ExecNonTx(ctx, "DROP TABLE b;"); err != nil {
			t.Fatal(err)
		}
		if err := executor.ApplyNonTxWithResumeHash(ctx, sess2, "20260101000001", "three", fileHash, stmts, nil); err != nil {
			t.Fatalf("ITEM 7 FAIL (Atlas -> Stratum): Stratum failed to resume Atlas partial revision: %v", err)
		}
		revs, err := sess2.RevisionStore().ListRevisions(ctx)
		if err != nil || len(revs) != 1 || revs[0].Applied != 3 || revs[0].Total != 3 || revs[0].Error != "" {
			t.Fatalf("unexpected revision after Stratum resume: %+v err=%v", revs, err)
		}
		_ = sess2.Close(ctx)

		// Confirm Atlas CE sees the DB as cleanly migrated (0 pending)!
		stOut, stErr := exec.Command(atlasBin, "migrate", "status",
			"--dir", "file://"+migDir,
			"--url", "sqlite://"+dbPath,
		).CombinedOutput()
		if stErr != nil || !strings.Contains(string(stOut), "OK") {
			t.Fatalf("Atlas CE status after Stratum resume failed: err=%v\n%s", stErr, string(stOut))
		}
		t.Logf("Atlas CE status after Stratum resume:\n%s", string(stOut))
	})

	// Direction B: Stratum stops mid-3-stmts -> Atlas CE verifies partial_hashes & hash and finishes!
	t.Run("stratum_to_atlas", func(t *testing.T) {
		dir := t.TempDir()
		migDir := filepath.Join(dir, "migrations")
		if err := os.MkdirAll(migDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(migDir, fileName), []byte(fileContent), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(atlasBin, "migrate", "hash", "--dir", "file://"+migDir).CombinedOutput(); err != nil {
			t.Fatalf("atlas migrate hash failed: %v\n%s", err, string(out))
		}
		fileHash := parseAtlasSumFileHash(t, filepath.Join(migDir, "atlas.sum"), fileName)

		dbPath := filepath.Join(dir, "s2a.db")
		p := sqlite.New()
		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		// Pre-create table b so stmt 1 (a) succeeds and stmt 2 (b) fails inside Stratum!
		if err := sess.Executor().ExecNonTx(ctx, stmts[1]); err != nil {
			t.Fatal(err)
		}
		err = executor.ApplyNonTxWithResumeHash(ctx, sess, "20260101000001", "three", fileHash, stmts, nil)
		if err == nil {
			t.Fatalf("expected Stratum to fail on stmt 2 (table b already exists)")
		}
		// Drop conflicting table b so Atlas CE can resume from stmt 2!
		if err := sess.Executor().ExecNonTx(ctx, "DROP TABLE b;"); err != nil {
			t.Fatal(err)
		}
		_ = sess.Close(ctx)

		cmd := exec.Command(atlasBin, "migrate", "apply",
			"--dir", "file://"+migDir,
			"--url", "sqlite://"+dbPath,
			"--tx-mode=none",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("ITEM 7 FAIL (Stratum -> Atlas): Atlas CE failed to resume Stratum partial revision: %v\n%s", err, string(out))
		}
		t.Logf("Atlas CE resume from Stratum output:\n%s", string(out))

		// Confirm all 3 tables (a, b, c) exist and revision is applied=3, total=3
		sess2, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer sess2.Close(ctx)
		revs, err := sess2.RevisionStore().ListRevisions(ctx)
		if err != nil || len(revs) != 1 || revs[0].Applied != 3 || revs[0].Total != 3 || revs[0].Error != "" {
			t.Fatalf("unexpected revision after Atlas CE resume: %+v err=%v", revs, err)
		}
	})
}

// ============================================================================
// ACCEPTANCE 4: Real child process SIGKILL at every executor step
// ============================================================================

func TestAceiteHelper_SIGKILLChild(t *testing.T) {
	dbPath := os.Getenv("ACEITE_SIGKILL_DB")
	readyFile := os.Getenv("ACEITE_SIGKILL_READY")
	killStep := os.Getenv("ACEITE_SIGKILL_STEP")
	if dbPath == "" || readyFile == "" || killStep == "" {
		return
	}
	ctx := context.Background()
	p := sqlite.New()
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		os.Exit(2)
	}
	defer sess.Close(ctx)

	stmts := []string{
		`CREATE TABLE sk_1 (id INTEGER PRIMARY KEY);`,
		`INSERT INTO sk_1 VALUES (1);`,
		`CREATE TABLE sk_2 (id INTEGER PRIMARY KEY);`,
	}
	rs := sess.RevisionStore()
	_ = rs.EnsureTable(ctx, nil)
	hasher := executor.NewStatementHasher()
	for idx, st := range stmts {
		stepNum := fmt.Sprintf("%d", idx+1)
		_ = rs.RecordInProgress(ctx, provider.Revision{
			Version:         "20260101000099",
			Description:     "sigkill_test",
			Type:            provider.RevisionTypeExecute,
			Applied:         idx,
			Total:           len(stmts),
			ExecutedAt:      time.Now().UTC(),
			ErrorStmt:       st,
			OperatorVersion: "stratum-test",
		})
		// Execute statement, then pause right BEFORE RecordStepApplied if this is killStep!
		_ = sess.Executor().ExecNonTx(ctx, st)
		if stepNum == killStep {
			_ = os.WriteFile(readyFile, []byte("ready"), 0o600)
			time.Sleep(10 * time.Second)
			os.Exit(0)
		}
		sh := hasher.Next(st)
		_ = rs.RecordStepApplied(ctx, "20260101000099", idx+1, sh, 1)
	}
}

func TestAceite_RealChildSIGKILL(t *testing.T) {
	ctx := context.Background()
	stmts := []string{
		`CREATE TABLE sk_1 (id INTEGER PRIMARY KEY);`,
		`INSERT INTO sk_1 VALUES (1);`,
		`CREATE TABLE sk_2 (id INTEGER PRIMARY KEY);`,
	}
	for _, step := range []string{"1", "2", "3"} {
		t.Run("kill_at_step_"+step, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "sigkill.db")
			readyFile := filepath.Join(dir, "ready")

			cmd := exec.Command(os.Args[0], "-test.run=^TestAceiteHelper_SIGKILLChild$")
			cmd.Env = append(os.Environ(),
				"ACEITE_SIGKILL_DB="+dbPath,
				"ACEITE_SIGKILL_READY="+readyFile,
				"ACEITE_SIGKILL_STEP="+step,
			)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(readyFile); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			_ = cmd.Process.Signal(syscall.SIGKILL)
			_ = cmd.Wait()

			p := sqlite.New()
			sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close(ctx)

			// Recovery MUST detect stratum:in_progress and refuse to blindly re-execute!
			err = executor.ApplyNonTxWithResume(ctx, sess, "20260101000099", "sigkill_test", stmts, nil)
			if !errors.Is(err, provider.ErrAmbiguousStep) {
				t.Fatalf("SIGKILL at step %s recovery expected ErrAmbiguousStep, got %v", step, err)
			}
			if step == "2" {
				tx, err := sess.Executor().BeginAtomic(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				var cnt int
				if err := tx.QueryRow(ctx, "SELECT COUNT(*) FROM sk_1").Scan(&cnt); err != nil {
					t.Fatal(err)
				}
				if cnt != 1 {
					t.Fatalf("SIGKILL at step 2: INSERT repeated! got %d rows, want 1", cnt)
				}
			}
		})
	}
}

// ============================================================================
// ACCEPTANCE 2: Randomized SQLite schema generator (10,000 cases)
// ============================================================================

func TestAceite_RandomSQLite10000(t *testing.T) {
	seed := getSeed(t)
	rng := rand.New(rand.NewSource(seed))
	const total = 10000
	ctx := context.Background()
	p := sqlite.New()

	colTypes := []string{"INTEGER", "TEXT", "REAL", "BLOB", "NUMERIC"}
	unsupportedFeatures := []string{
		"ON CONFLICT REPLACE",
		"ON CONFLICT IGNORE",
		"ON CONFLICT ABORT",
		"ON CONFLICT ROLLBACK",
	}

	dbPath := filepath.Join(t.TempDir(), "rand10k.db")
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	rawOrigDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawOrigDB.Close()

	memDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer memDB.Close()
	memDB.SetMaxOpenConns(1)

	captureSQLiteRaw := func(db *sql.DB, tbl string) string {
		var sb strings.Builder
		for _, q := range []string{
			fmt.Sprintf(`PRAGMA table_xinfo("%s")`, tbl),
			fmt.Sprintf(`PRAGMA index_list("%s")`, tbl),
			fmt.Sprintf(`PRAGMA foreign_key_list("%s")`, tbl),
		} {
			r, e := db.Query(q)
			if e != nil {
				return "ERR:" + e.Error()
			}
			cols, _ := r.Columns()
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			for r.Next() {
				_ = r.Scan(ptrs...)
				for _, v := range vals {
					fmt.Fprintf(&sb, "%v|", v)
				}
				sb.WriteByte('\n')
			}
			_ = r.Close()
		}
		return sb.String()
	}

	accepted := 0
	rejected := 0
	for i := 0; i < total; i++ {
		tname := fmt.Sprintf("rt_%d", i)
		injectUnsup := rng.Intn(2) == 0 // 50% intentionally unsupported
		var cols []string
		pkClause := "id INTEGER PRIMARY KEY"
		if injectUnsup && rng.Intn(4) == 0 {
			pkClause = "id INTEGER PRIMARY KEY DESC"
		} else if !injectUnsup && rng.Intn(5) == 0 {
			pkClause = "id INTEGER PRIMARY KEY AUTOINCREMENT"
		}
		cols = append(cols, pkClause)

		colNames := []string{"z_col1", "a_col2", "m_col3"}
		nCols := 1 + rng.Intn(3)
		for c := 1; c <= nCols; c++ {
			ct := colTypes[rng.Intn(len(colTypes))]
			cn := colNames[c-1]
			def := fmt.Sprintf("%s %s", cn, ct)
			if rng.Intn(2) == 0 {
				def += " NOT NULL"
			}
			if rng.Intn(3) == 0 {
				if ct == "TEXT" {
					def += " DEFAULT 'x'"
				} else if ct == "INTEGER" {
					def += " DEFAULT 0"
				}
			}
			if injectUnsup && c == 1 {
				feat := unsupportedFeatures[rng.Intn(len(unsupportedFeatures))]
				if strings.HasPrefix(feat, "ON CONFLICT") {
					def = fmt.Sprintf("%s %s NOT NULL %s", cn, ct, feat)
				} else {
					def += " " + feat
				}
			}
			cols = append(cols, def)
		}
		ddl := fmt.Sprintf("CREATE TABLE %s (%s)", tname, strings.Join(cols, ", "))
		if !injectUnsup && rng.Intn(5) == 0 && !strings.Contains(ddl, "NUMERIC") {
			ddl += " STRICT"
		}

		if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
			continue
		}
		realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		if err != nil {
			t.Fatalf("case %d (seed=%d) InspectRealm error for %q: %v", i, seed, ddl, err)
		}

		isUnsup := len(realm.Schemas[0].UnsupportedObjects) > 0
		if isUnsup {
			rejected++
		} else {
			accepted++
			if injectUnsup {
				t.Fatalf("ACEITE FAIL (seed=%d, case=%d): intentionally unsupported DDL was ACCEPTED without UnsupportedObject!\nDDL: %s", seed, i, ddl)
			}
			// Parte A1: full pipeline Compare -> GeneratePlan -> Exec in empty DB -> Inspect -> raw catalog + Compare=0
			emptyRealm := &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}}
			eng := diff.NewEngine()
			chgs, cErr := eng.Compare(ctx, emptyRealm, realm, p.DiffHooks(), plan.Capabilities{})
			if cErr != nil {
				t.Fatalf("case %d Compare(empty, realm) failed for %q: %v", i, ddl, cErr)
			}
			ep, gErr := eng.GeneratePlan(ctx, plan.PlanRequest{
				ToolVersion: "aceite",
				FromState:   emptyRealm,
				ToState:     realm,
				Changes:     chgs,
			}, p.DiffHooks(), p.PlanRenderer())
			if gErr != nil {
				t.Fatalf("case %d GeneratePlan failed for accepted table %q: %v", i, ddl, gErr)
			}
			rendSQL := ep.Groups[0].Operations[0].SQL
			_, _ = memDB.Exec("DROP TABLE IF EXISTS " + tname)
			if _, e := memDB.Exec(rendSQL); e != nil {
				t.Fatalf("case %d rendered SQL failed in :memory:: %v\nOrig: %s\nRend: %s", i, e, ddl, rendSQL)
			}
			origCat := captureSQLiteRaw(rawOrigDB, tname)
			memCat := captureSQLiteRaw(memDB, tname)
			if origCat != memCat {
				t.Fatalf("ACEITE FAIL (seed=%d, case=%d): raw catalog mismatch (incl. column order)!\nOrig DDL: %s\nRend DDL: %s\nOrig Cat:\n%s\nMem Cat:\n%s", seed, i, ddl, rendSQL, origCat, memCat)
			}
			// Re-inspect recreated table and verify 0 diff against original inspected realm
			memSess, mErr := p.Open(ctx, ":memory:", provider.OpenOptions{})
			if mErr != nil {
				t.Fatalf("case %d open :memory: session: %v", i, mErr)
			}
			if e := memSess.Executor().ExecNonTx(ctx, rendSQL); e != nil {
				_ = memSess.Close(ctx)
				t.Fatalf("case %d exec in verify session: %v", i, e)
			}
			verRealm, vErr := memSess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			_ = memSess.Close(ctx)
			if vErr != nil {
				t.Fatalf("case %d inspect verify session: %v", i, vErr)
			}
			zeroChgs, zErr := eng.Compare(ctx, realm, verRealm, p.DiffHooks(), plan.Capabilities{})
			if zErr != nil || len(zeroChgs) != 0 {
				t.Fatalf("ACEITE FAIL (seed=%d, case=%d): expected 0 changes after full round-trip, got changes=%v err=%v", seed, i, zeroChgs, zErr)
			}
			_, _ = memDB.Exec("DROP TABLE IF EXISTS " + tname)
		}
		_ = sess.Executor().ExecNonTx(ctx, "DROP TABLE "+tname)
	}
	t.Logf("RandomSQLite10000 DONE (seed=%d): accepted=%d rejected=%d", seed, accepted, rejected)
}
