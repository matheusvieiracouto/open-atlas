package hclschema

import (
	"strings"
	"testing"

	"stratum/pkg/schema"
)

func TestReview7_HCLTypeMismatchReturnsErrorNoPanic(t *testing.T) {
	badInputs := []string{
		`schema "main" {} table "t" { schema = schema.main column "id" { null = "yes" type = integer } }`,
		`schema "main" {} table "t" { schema = schema.main strict = "true" column "id" { type = integer } }`,
		`schema "main" { unknown_attr = 1 }`,
		`schema "main" {} table "t" { schema = schema.main column "id" { type = integer } } table "t" { schema = schema.main column "id" { type = integer } }`,
	}
	for i, src := range badInputs {
		if _, err := Unmarshal("sqlite", []byte(src), "test.hcl"); err == nil {
			t.Fatalf("case %d: expected error for invalid HCL, got nil", i)
		}
	}
}

func TestReview7_SQLiteDefaultExprPreservesOuterParens(t *testing.T) {
	r := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{{
				Schema: "main",
				Name:   "items",
				Columns: []*schema.Column{
					{Name: "id", Type: "INTEGER", Null: false},
					{Name: "code", Type: "TEXT", Null: false, Default: "(lower('ABC'))"},
					{Name: "n", Type: "INTEGER", Null: false, Default: "(0)"},
				},
			}},
		}},
	}
	hclText, err := MarshalSQLite(r)
	if err != nil {
		t.Fatalf("MarshalSQLite: %v", err)
	}
	if !strings.Contains(hclText, `sql("(lower('ABC'))")`) {
		t.Fatalf("expected SQLite non-literal default expression to preserve outer parens, got:\n%s", hclText)
	}
	if !strings.Contains(hclText, `sql("0")`) {
		t.Fatalf("expected simple numeric literal default to stay normalized as 0, got:\n%s", hclText)
	}
}
