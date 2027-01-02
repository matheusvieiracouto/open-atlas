package hclschema

import (
	"strings"
	"testing"

	"stratum/pkg/schema"
)

func TestR8_HCLSchema_EnumRoundTrip(t *testing.T) {
	realm := &schema.Realm{
		Schemas: []*schema.Schema{
			{
				Name: "billing",
				Enums: []*schema.EnumType{
					{Name: "invoice_status", Schema: "billing", Values: []string{"draft", "open", "paid", "void"}},
				},
			},
		},
	}
	hclText, err := Marshal("postgres", realm)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(hclText, `enum "invoice_status"`) {
		t.Fatalf("expected enum block in HCL output, got:\n%s", hclText)
	}
	parsed, err := Unmarshal("postgres", []byte(hclText), "schema.hcl")
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(parsed.Schemas) != 1 || len(parsed.Schemas[0].Enums) != 1 {
		t.Fatalf("expected 1 schema with 1 enum, got %+v", parsed.Schemas)
	}
	got := parsed.Schemas[0].Enums[0]
	if got.Name != "invoice_status" || got.Schema != "billing" || len(got.Values) != 4 || got.Values[0] != "draft" || got.Values[3] != "void" {
		t.Fatalf("unexpected parsed enum: %+v", got)
	}
}
