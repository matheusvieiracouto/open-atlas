package hclschema

import (
	"testing"

	"github.com/zclconf/go-cty/cty"
)

func TestAuditHCLSchema_RejectsNonIntegerTypeParamAndSafeUnwrap(t *testing.T) {
	src := `
schema "public" {}
table "users" {
  schema = schema.public
  column "email" {
    type = varchar(10.5)
  }
}
`
	if _, err := Unmarshal("postgres", []byte(src), "schema.hcl"); err == nil {
		t.Fatalf("expected varchar(10.5) to fail instead of silently truncating to varchar(10)")
	}
	if got := unwrapSQLAttr(nil, cty.NullVal(cty.String)); got != "" {
		t.Fatalf("expected empty string for null cty value, got %q", got)
	}
	if got := unwrapSQLAttr(nil, cty.NumberIntVal(42)); got != "" {
		t.Fatalf("expected empty string for non-string cty value, got %q", got)
	}
}
