package lint

import (
	"fmt"
	"strings"
	"testing"

	"stratum/pkg/migdir"
)

func BenchmarkLint_LargeMigration(b *testing.B) {
	var sb strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&sb, "-- atlas:pos public.tbl_%03d[type=table] schema.hcl:%d-%d\n", i, i*10+1, i*10+9)
	}
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&sb, `CREATE TABLE "tbl_%03d" ("id" BIGINT PRIMARY KEY, "payload" TEXT DEFAULT 'some long string literal payload value %d', "note" TEXT DEFAULT $$dollar quoted body %d$$);`+"\n", i, i, i)
		fmt.Fprintf(&sb, `ALTER TABLE "tbl_%03d" DROP COLUMN "legacy_%03d";`+"\n", i, i)
	}
	f := &migdir.File{Name: "20260101000000_large.sql", Bytes: []byte(sb.String())}
	opts := Options{Dialect: "postgres"}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rep, err := AnalyzeFiles([]*migdir.File{f}, opts)
		if err != nil {
			b.Fatalf("AnalyzeFiles failed: %v", err)
		}
		if len(rep.Files) != 1 {
			b.Fatalf("unexpected file count: %d", len(rep.Files))
		}
	}
}

func TestR3_LintQuotedEscapeAndPosLookup(t *testing.T) {
	sql := "-- atlas:pos public.users[type=table] schema.hcl:10-20\n" +
		`ALTER TABLE "users" DROP COLUMN "col""escaped";` + "\n"
	f := &migdir.File{Name: "20260101000000_test.sql", Bytes: []byte(sql)}
	rep, err := AnalyzeFiles([]*migdir.File{f}, Options{Dialect: "postgres"})
	if err != nil {
		t.Fatalf("AnalyzeFiles failed: %v", err)
	}
	if len(rep.Files) != 1 || len(rep.Files[0].Diagnostics) == 0 {
		t.Fatalf("expected diagnostic for DROP COLUMN, got %+v", rep)
	}
	d := rep.Files[0].Diagnostics[0]
	if d.SourcePos == nil || d.SourcePos.Line != 10 {
		t.Fatalf("expected SourcePos from atlas:pos at line 10, got %+v", d.SourcePos)
	}
	if !strings.Contains(d.Target, `col"escaped`) {
		t.Fatalf("expected unescaped quoted identifier in target, got %q", d.Target)
	}
}
