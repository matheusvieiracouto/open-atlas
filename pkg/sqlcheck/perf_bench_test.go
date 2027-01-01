package sqlcheck

import "testing"

func BenchmarkValidateDefault_Expr(b *testing.B) {
	exprs := []string{
		"('hello'::text)",
		"(coalesce(lower('ABC'), 'default'))::text",
		"'active'::character varying(32)",
		"(now() + interval '1 day')",
		"CURRENT_TIMESTAMP",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, e := range exprs {
			if _, err := ValidateDefault("postgres", e); err != nil {
				b.Fatalf("ValidateDefault(%q) failed: %v", e, err)
			}
		}
	}
}

func BenchmarkValidateExpr_Check(b *testing.B) {
	expr := "status IN ('pending', 'active', 'archived') AND amount >= 0 AND (updated_at >= created_at)"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ValidateExpr("CHECK", expr); err != nil {
			b.Fatalf("ValidateExpr failed: %v", err)
		}
	}
}

func BenchmarkClassifyNonTxStatement(b *testing.B) {
	stmts := []string{
		"CREATE TABLE users (id BIGINT PRIMARY KEY, email TEXT NOT NULL, created_at TIMESTAMPTZ DEFAULT now())",
		"CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS public.idx_users_email ON public.users (email)",
		"ALTER TABLE orders ADD COLUMN total NUMERIC(12, 2) NOT NULL DEFAULT 0",
		"VACUUM ANALYZE users",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, s := range stmts {
			_ = ClassifyNonTxStatement("postgres", s)
		}
	}
}

func TestR3_ValidateDefaultAndClassifyNonTx_Regression(t *testing.T) {
	if got, err := ValidateDefault("postgres", "'ok'::character varying(16)"); err != nil || got != "'ok'::character varying(16)" {
		t.Fatalf("ValidateDefault valid cast failed: got=%q err=%v", got, err)
	}
	if _, err := ValidateDefault("postgres", "(DROP TABLE users)"); err == nil {
		t.Fatalf("expected forbidden keyword inside parenthesized DEFAULT to fail")
	}
	if got, err := ValidateDefault("sqlite", `"hello"`); err != nil || got != `"hello"` {
		t.Fatalf("ValidateDefault sqlite double-quoted failed: got=%q err=%v", got, err)
	}
	cls := ClassifyNonTxStatement("postgres", "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS public.idx_u ON public.users (email)")
	if !cls.NeedsNonTx || !cls.IsCreateIdxConc || cls.IndexSchema != "public" || cls.IndexName != "idx_u" {
		t.Fatalf("unexpected ClassifyNonTxStatement result: %+v", cls)
	}
}
