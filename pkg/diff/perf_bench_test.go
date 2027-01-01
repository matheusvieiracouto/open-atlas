package diff

import (
	"context"
	"fmt"
	"testing"

	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

func buildLargeBenchmarkRealm(numTables int) *schema.Realm {
	tables := make([]*schema.Table, 0, numTables)
	for i := 0; i < numTables; i++ {
		tname := fmt.Sprintf("tbl_%04d", i)
		cols := []*schema.Column{
			{Name: "id", Type: "INTEGER", Null: false},
			{Name: "name", Type: "TEXT", Null: false, Default: "''"},
			{Name: "email", Type: "TEXT", Null: true},
			{Name: "status", Type: "TEXT", Null: false, Default: "'active'"},
			{Name: "score", Type: "INTEGER", Null: false, Default: "0"},
			{Name: "created_at", Type: "TEXT", Null: false, Default: "CURRENT_TIMESTAMP"},
		}
		idxs := []*schema.Index{
			{Name: fmt.Sprintf("idx_%s_email", tname), Unique: true, Parts: []schema.IndexPart{{Column: "email"}}},
			{Name: fmt.Sprintf("idx_%s_status_score", tname), Parts: []schema.IndexPart{{Column: "status"}, {Column: "score", Desc: true}}},
		}
		var fks []*schema.ForeignKey
		if i > 0 {
			cols = append(cols, &schema.Column{Name: "parent_id", Type: "INTEGER", Null: true})
			fks = append(fks, &schema.ForeignKey{
				Name:       fmt.Sprintf("fk_%s_parent", tname),
				Columns:    []string{"parent_id"},
				RefTable:   fmt.Sprintf("tbl_%04d", i-1),
				RefColumns: []string{"id"},
				OnDelete:   "CASCADE",
			})
		}
		tables = append(tables, &schema.Table{
			Schema:      "main",
			Name:        tname,
			Columns:     cols,
			PrimaryKey:  &schema.PrimaryKey{Columns: []string{"id"}},
			Indexes:     idxs,
			ForeignKeys: fks,
			Checks:      []*schema.Check{{Name: fmt.Sprintf("chk_%s_score", tname), Expr: "score >= 0"}},
		})
	}
	return &schema.Realm{Schemas: []*schema.Schema{{Name: "main", Tables: tables}}}
}

func BenchmarkDiff_200Tables_NoChange(b *testing.B) {
	eng := NewEngine()
	from := buildLargeBenchmarkRealm(200)
	to := buildLargeBenchmarkRealm(200)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ch, err := eng.Compare(ctx, from, to, nil, provider.Capabilities{})
		if err != nil {
			b.Fatal(err)
		}
		if len(ch) != 0 {
			b.Fatalf("expected 0 changes, got %d", len(ch))
		}
	}
}

func BenchmarkDiff_200Tables_AddAll(b *testing.B) {
	eng := NewEngine()
	empty := &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}}
	to := buildLargeBenchmarkRealm(200)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ch, err := eng.Compare(ctx, empty, to, nil, provider.Capabilities{})
		if err != nil {
			b.Fatal(err)
		}
		if len(ch) != 200 {
			b.Fatalf("expected 200 changes, got %d", len(ch))
		}
	}
}
