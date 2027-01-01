package hclschema

import (
	"fmt"
	"strings"
	"testing"
)

func buildBenchHCL(nTables int) []byte {
	var sb strings.Builder
	sb.WriteString("schema \"main\" {}\n\n")
	for i := 0; i < nTables; i++ {
		fmt.Fprintf(&sb, "table \"t_%03d\" {\n", i)
		sb.WriteString("  schema = schema.main\n")
		sb.WriteString("  column \"id\" {\n    type = integer\n    null = false\n  }\n")
		sb.WriteString("  column \"name\" {\n    type = text\n    null = false\n  }\n")
		sb.WriteString("  column \"email\" {\n    type = text\n    null = true\n  }\n")
		sb.WriteString("  column \"status\" {\n    type = integer\n    default = 0\n  }\n")
		sb.WriteString("  primary_key {\n    columns = [column.id]\n  }\n")
		fmt.Fprintf(&sb, "  index \"idx_t_%03d_email\" {\n    columns = [column.email]\n    unique = true\n  }\n", i)
		if i > 0 {
			fmt.Fprintf(&sb, "  column \"parent_id\" {\n    type = integer\n    null = true\n  }\n")
			fmt.Fprintf(&sb, "  foreign_key \"fk_t_%03d_parent\" {\n    columns = [column.parent_id]\n    ref_columns = [table.t_%03d.column.id]\n    on_delete = CASCADE\n  }\n", i, i-1)
		}
		sb.WriteString("}\n")
	}
	return []byte(sb.String())
}

func BenchmarkUnmarshalHCL_200Tables(b *testing.B) {
	data := buildBenchHCL(200)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, err := Unmarshal("sqlite", data, "bench.hcl")
		if err != nil {
			b.Fatal(err)
		}
		if len(r.Schemas) == 0 || len(r.Schemas[0].Tables) != 200 {
			b.Fatalf("unexpected tables: %d", len(r.Schemas))
		}
	}
}

func BenchmarkMarshalHCL_200Tables(b *testing.B) {
	data := buildBenchHCL(200)
	r, err := Unmarshal("sqlite", data, "bench.hcl")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := Marshal("sqlite", r)
		if err != nil {
			b.Fatal(err)
		}
		if len(out) == 0 {
			b.Fatal("empty marshal output")
		}
	}
}
