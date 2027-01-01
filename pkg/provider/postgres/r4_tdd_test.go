package postgres

import (
	"testing"

	"stratum/pkg/schema"
)

func TestR4_Postgres_AlterColumnPropagatesNormalizeTypeError(t *testing.T) {
	from := &schema.Column{Name: "c", Type: "integer"}
	to := &schema.Column{Name: "c", Type: ""} // empty type must fail NormalizeType
	if _, err := buildAlterColumnSQL("public", "t", from, to); err == nil {
		t.Fatal("expected error from alterColumnActions when NormalizeType returns an error")
	}
}
