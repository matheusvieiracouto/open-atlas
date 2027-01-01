package hclschema_test

import (
	"testing"

	"stratum/pkg/hclschema"
	"stratum/pkg/schema"
)

func TestHCL_PostgresNonBTreeIndexRoundTrip(t *testing.T) {
	realm := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "public",
			Tables: []*schema.Table{{
				Schema: "public",
				Name:   "docs",
				Columns: []*schema.Column{
					{Name: "id", Type: "integer", Null: false},
					{Name: "meta", Type: "jsonb", Null: false},
				},
				PrimaryKey: &schema.PrimaryKey{Columns: []string{"id"}},
				Indexes: []*schema.Index{{
					Name:  "idx_docs_meta_gin",
					Type:  "GIN",
					Parts: []schema.IndexPart{{Column: "meta"}},
				}},
			}},
		}},
	}

	raw, err := hclschema.Marshal("postgres", realm)
	if err != nil {
		t.Fatalf("Marshal(postgres): %v", err)
	}
	got, err := hclschema.Unmarshal("postgres", []byte(raw), "docs.hcl")
	if err != nil {
		t.Fatalf("Unmarshal(postgres) failed for GIN index: %v\nHCL:\n%s", err, string(raw))
	}
	if len(got.Schemas) != 1 || len(got.Schemas[0].Tables) != 1 || len(got.Schemas[0].Tables[0].Indexes) != 1 {
		t.Fatalf("unexpected unmarshaled structure: %+v", got)
	}
	if got.Schemas[0].Tables[0].Indexes[0].Type != "GIN" {
		t.Fatalf("expected index type GIN, got %q", got.Schemas[0].Tables[0].Indexes[0].Type)
	}
}

func TestHCL_ViewDefaultSchemaMatchesTableDefaultSchema(t *testing.T) {
	hclSrc := `
schema "analytics" {}
schema "public" {}

table "items" {
  column "id" {
    type = integer
    null = false
  }
  primary_key {
    columns = [column.id]
  }
}

view "v_items" {
  as = "SELECT id FROM items"
}
`
	realm, err := hclschema.Unmarshal("postgres", []byte(hclSrc), "multi.hcl")
	if err != nil {
		t.Fatalf("Unmarshal(postgres): %v", err)
	}
	var pubSchema *schema.Schema
	for _, sc := range realm.Schemas {
		if sc.Name == "public" {
			pubSchema = sc
		}
	}
	if pubSchema == nil {
		t.Fatalf("expected public schema in realm")
	}
	if len(pubSchema.Views) != 1 || pubSchema.Views[0].Name != "v_items" {
		t.Fatalf("expected view v_items to default to schema public (matching table), got views=%+v", pubSchema.Views)
	}
}

func TestHCL_LiteralDefaultStartingWithSentinelNotUnwrapped(t *testing.T) {
	hclSrc := `
table "notes" {
  column "id" {
    type = integer
    null = false
  }
  column "tag" {
    type    = text
    null    = false
    default = "__SQL__:literal_value"
  }
  primary_key {
    columns = [column.id]
  }
}
`
	realm, err := hclschema.Unmarshal("sqlite", []byte(hclSrc), "notes.hcl")
	if err != nil {
		t.Fatalf("Unmarshal(sqlite): %v", err)
	}
	gotDef := realm.Schemas[0].Tables[0].Columns[1].Default
	if gotDef != "'__SQL__:literal_value'" {
		t.Fatalf("expected quoted literal default %q, got %q", "'__SQL__:literal_value'", gotDef)
	}
}
