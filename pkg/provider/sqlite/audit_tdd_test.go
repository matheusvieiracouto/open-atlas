package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

func TestParseSQLiteDSN_FilePrefixURI(t *testing.T) {
	got, _, err := parseSQLiteDSN("sqlite://file:test.db?mode=ro")
	if err != nil {
		t.Fatalf("parseSQLiteDSN: %v", err)
	}
	if got != "file:test.db?mode=ro" {
		t.Fatalf("expected %q, got %q", "file:test.db?mode=ro", got)
	}
}

func TestBuildCreateViewSQL_TrailingLineCommentPreservesSemicolon(t *testing.T) {
	v := &schema.View{
		Schema:     "main",
		Name:       "v_commented",
		Definition: "SELECT id FROM users -- trailing comment",
	}
	sqlStr, err := buildCreateViewSQL(v)
	if err != nil {
		t.Fatalf("buildCreateViewSQL: %v", err)
	}
	if !strings.HasSuffix(sqlStr, "\n;") {
		t.Fatalf("expected trailing line comment to be followed by newline before semicolon, got: %q", sqlStr)
	}
}

func TestInspectSchema_UppercaseMainPreservesStrictAndWithoutRowID(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "case_main.db")
	p := New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT) WITHOUT ROWID, STRICT;`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	sc, err := sess.Inspector().InspectSchema(ctx, "MAIN", provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema(MAIN): %v", err)
	}
	if len(sc.Tables) != 1 || !sc.Tables[0].WithoutRowID || !sc.Tables[0].Strict {
		t.Fatalf("expected WithoutRowID=true and Strict=true when inspecting MAIN, got: %+v", sc.Tables)
	}
}

func TestNeedsTableRebuild_EquivalentTypesAndDefaultsDoNotRebuild(t *testing.T) {
	from := &schema.Table{
		Schema: "main",
		Name:   "products",
		Columns: []*schema.Column{
			{Name: "id", Type: "INTEGER", Null: false},
			{Name: "price", Type: "DECIMAL(10, 2)", Null: false, Default: "0"},
			{Name: "tag", Type: "TEXT", Null: false, Default: `"abc"`},
		},
		PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
	}
	to := &schema.Table{
		Schema: "main",
		Name:   "products",
		Columns: []*schema.Column{
			{Name: "id", Type: "INTEGER", Null: false},
			{Name: "price", Type: "DECIMAL(10,2)", Null: false, Default: "(0)"},
			{Name: "tag", Type: "TEXT", Null: false, Default: `'abc'`},
		},
		PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
	}
	var h hooks
	if need, _ := h.NeedsTableRebuild(from, to, plan.Capabilities{}); need {
		t.Fatal("expected equivalent SQLite types/defaults NOT to trigger 12-step rebuild")
	}
}
