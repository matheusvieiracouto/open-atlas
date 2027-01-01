package postgres

import "testing"

func BenchmarkNormalizeType(b *testing.B) {
	types := []string{
		"CHARACTER VARYING(255)",
		"TIMESTAMP(6) WITH TIME ZONE",
		"DOUBLE PRECISION[]",
		"INTEGER[][]",
		`"My  Custom   Type"`,
		"NUMERIC(18, 4)",
		"BIGSERIAL",
	}
	var h hooks
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, t := range types {
			if _, err := h.NormalizeType(t); err != nil {
				b.Fatalf("NormalizeType(%q) failed: %v", t, err)
			}
		}
	}
}

func TestNormalizeType_PreservesQuotedSpacesAndParens(t *testing.T) {
	var h hooks
	cases := []struct {
		in   string
		want string
	}{
		{`"My  Custom   Type"`, `"My  Custom   Type"`},
		{`"weird(type)"`, `"weird(type)"`},
		{`"weird(type)"(10)`, `"weird(type)"(10)`},
		{`"My  Type"[]`, `"My  Type"[]`},
		{`CHARACTER   VARYING(255)`, `character varying(255)`},
		{`TIMESTAMP(6)   WITH   TIME   ZONE`, `timestamp(6) with time zone`},
		{`  DOUBLE   PRECISION[] `, `double precision[]`},
	}
	for _, tc := range cases {
		got, err := h.NormalizeType(tc.in)
		if err != nil {
			t.Fatalf("NormalizeType(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("NormalizeType(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
