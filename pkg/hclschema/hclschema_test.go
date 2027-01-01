package hclschema_test

import (
	"context"
	"path/filepath"
	"testing"

	"stratum/pkg/aceite"
	"stratum/pkg/diff"
	"stratum/pkg/hclschema"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

func TestB3_LosslessSQLiteHCLRoundTrip_All30Schemas(t *testing.T) {
	ctx := context.Background()
	p := sqlite.New()
	eng := diff.NewEngine()

	for _, tc := range aceite.RealSQLiteSchemas30() {
		t.Run(tc.Name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), tc.Name+".db")
			sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close(ctx)
			for _, ddl := range tc.DDLs {
				if err := sess.Executor().ExecNonTx(ctx, ddl); err != nil {
					t.Fatalf("seed DDL: %v", err)
				}
			}
			realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			if err != nil {
				t.Fatal(err)
			}
			hclText, err := hclschema.MarshalSQLite(realm)
			if err != nil {
				t.Fatalf("MarshalSQLite: %v", err)
			}
			parsed, err := hclschema.UnmarshalSQLite([]byte(hclText), tc.Name+".hcl")
			if err != nil {
				t.Fatalf("UnmarshalSQLite: %v\nHCL:\n%s", err, hclText)
			}
			chgs, err := eng.Compare(ctx, realm, parsed, p.DiffHooks(), plan.Capabilities{})
			if err != nil {
				t.Fatalf("Compare(orig, hcl_roundtrip): %v\nHCL:\n%s", err, hclText)
			}
			if len(chgs) != 0 {
				t.Fatalf("B3 FAIL: HCL round-trip lost schema details on %s: %+v\nHCL:\n%s", tc.Name, chgs, hclText)
			}
		})
	}
}

func TestB3_HCLRejectsUnknownBlocksAndAttributes(t *testing.T) {
	badCases := []struct {
		name string
		src  string
	}{
		{"unknown_top_block", `bogus "x" {}`},
		{"unknown_table_attr", `schema "main" {} table "t" { schema = schema.main unknown_opt = true }`},
		{"unknown_col_attr", `schema "main" {} table "t" { schema = schema.main column "id" { type = integer bogus = 1 } }`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := hclschema.UnmarshalSQLite([]byte(tc.src), tc.name+".hcl"); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
