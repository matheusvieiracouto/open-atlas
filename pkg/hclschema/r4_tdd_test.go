package hclschema

import "testing"

func TestR4_MultiSchemaSameTableNameCols(t *testing.T) {
	hcl := `
schema "public" {}
schema "auth" {}

table "users" {
  schema = schema.public
  column "public_id" {
    type = integer
  }
}

table "users" {
  schema = schema.auth
  column "auth_id" {
    type = integer
  }
}

table "orders" {
  schema = schema.public
  column "user_id" {
    type = integer
  }
  foreign_key "fk_orders_user" {
    columns     = [column.user_id]
    ref_columns = [table.users.column.public_id]
  }
}
`
	r, err := Unmarshal("postgres", []byte(hcl), "multi.hcl")
	if err != nil {
		t.Fatalf("Unmarshal failed when two schemas share table name 'users': %v", err)
	}
	if len(r.Schemas) != 2 {
		t.Fatalf("expected 2 schemas, got %d", len(r.Schemas))
	}
}
