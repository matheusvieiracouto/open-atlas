package cli

import (
	"testing"

	"stratum/pkg/schema"
)

func TestReview7_BoolFlagsRespectExplicitFalse(t *testing.T) {
	args := []string{
		"--auto-approve=false",
		"--allow-destructive=false",
		"--allow-lossy-cast=false",
		"--dry-run=false",
		"--no-backup=false",
	}
	for _, flag := range []string{"--auto-approve", "--allow-destructive", "--allow-lossy-cast", "--dry-run", "--no-backup"} {
		if getBoolFlag(args, flag) {
			t.Fatalf("expected %s=false to evaluate to false, got true", flag)
		}
	}
	if !getBoolFlag([]string{"--auto-approve=true"}, "--auto-approve") {
		t.Fatalf("expected --auto-approve=true to evaluate to true")
	}
	if !getBoolFlag([]string{"--auto-approve"}, "--auto-approve") {
		t.Fatalf("expected bare --auto-approve to evaluate to true")
	}
}

func TestReview7_FilterRealmCascadesFKsChecksAndEmptyTables(t *testing.T) {
	r := &schema.Realm{
		Schemas: []*schema.Schema{
			{
				Name: "auth",
				Tables: []*schema.Table{
					{
						Schema: "auth",
						Name:   "users",
						Columns: []*schema.Column{
							{Name: "id", Type: "integer"},
							{Name: "email", Type: "text"},
						},
					},
				},
			},
			{
				Name: "app",
				Tables: []*schema.Table{
					{
						Schema: "app",
						Name:   "orders",
						Columns: []*schema.Column{
							{Name: "id", Type: "integer"},
							{Name: "user_id", Type: "integer"},
							{Name: "amount", Type: "integer"},
						},
						ForeignKeys: []*schema.ForeignKey{
							{
								Name:       "fk_orders_user",
								Columns:    []string{"user_id"},
								RefSchema:  "auth",
								RefTable:   "users",
								RefColumns: []string{"id"},
							},
						},
						Checks: []*schema.Check{
							{Name: "chk_amount", Expr: "amount > 0"},
						},
					},
				},
			},
		},
	}

	// 1. Excluding referenced table in another schema must cascade-remove the FK.
	filtered, err := filterRealmStrict(r, nil, []string{"auth.users"}, nil)
	if err != nil {
		t.Fatalf("FilterRealm exclude table: %v", err)
	}
	var orders *schema.Table
	for _, sc := range filtered.Schemas {
		for _, tbl := range sc.Tables {
			if tbl.Name == "orders" {
				orders = tbl
			}
		}
	}
	if orders == nil {
		t.Fatalf("expected orders table to remain")
	}
	if len(orders.ForeignKeys) != 0 {
		t.Fatalf("expected cross-schema FK to excluded table auth.users to be cascaded, got %d FKs", len(orders.ForeignKeys))
	}

	// 2. Excluding column referenced by CHECK must cascade-remove the CHECK.
	filtered2, err := filterRealmStrict(r, nil, []string{"orders.amount[type=column]"}, nil)
	if err != nil {
		t.Fatalf("FilterRealm exclude column: %v", err)
	}
	for _, sc := range filtered2.Schemas {
		for _, tbl := range sc.Tables {
			if tbl.Name == "orders" && len(tbl.Checks) != 0 {
				t.Fatalf("expected CHECK referencing excluded column amount to be cascaded, got %d checks", len(tbl.Checks))
			}
		}
	}

	// 3. Column-only include pattern must not leave 0-column empty tables.
	filtered3, err := filterRealmStrict(r, nil, nil, []string{"orders.id[type=column]"})
	if err != nil {
		t.Fatalf("FilterRealm include column: %v", err)
	}
	for _, sc := range filtered3.Schemas {
		for _, tbl := range sc.Tables {
			if len(tbl.Columns) == 0 {
				t.Fatalf("unexpected 0-column empty table %s.%s left by column include", sc.Name, tbl.Name)
			}
		}
	}
}
