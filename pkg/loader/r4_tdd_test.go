package loader

import "testing"

func TestR4_PGDialectAlias(t *testing.T) {
	if !isPGDialect("pg") {
		t.Fatal("expected isPGDialect(\"pg\") to be true")
	}
	if got := defaultSchemaForDialect("pg"); got != "public" {
		t.Fatalf("expected defaultSchemaForDialect(\"pg\") == \"public\", got %q", got)
	}
}
