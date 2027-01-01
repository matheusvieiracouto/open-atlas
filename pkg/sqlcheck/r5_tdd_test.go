package sqlcheck

import (
	"testing"
)

func TestR5_SQLCheck_RejectsParamsOnQualifiedPGType(t *testing.T) {
	// BUG-CORE-09: public.my_enum(10) is invalid in PostgreSQL (enums don't accept precision).
	if err := ValidateTypeForDialect("postgres", "public.my_enum(10)"); err == nil {
		t.Fatal("expected ValidateTypeForDialect to reject public.my_enum(10)")
	}
	// Valid qualified enum without params must still pass.
	if err := ValidateTypeForDialect("postgres", "public.my_enum"); err != nil {
		t.Fatalf("expected public.my_enum to pass, got %v", err)
	}
	// Valid built-in parameterized PG type must still pass.
	if err := ValidateTypeForDialect("postgres", "numeric(10, 2)"); err != nil {
		t.Fatalf("expected numeric(10, 2) to pass, got %v", err)
	}
}
