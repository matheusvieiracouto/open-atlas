package sqlite_test

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

func seedNTables(tb testing.TB, n int) (string, provider.Session) {
	tb.Helper()
	ctx := context.Background()
	p := sqlite.New()
	dbPath := filepath.Join(tb.TempDir(), fmt.Sprintf("perf_%d.db", n))
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		tb.Fatalf("Open: %v", err)
	}
	var sb strings.Builder
	sb.WriteString("BEGIN;\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb,
			`CREATE TABLE "tbl_%04d" ("id" INTEGER PRIMARY KEY AUTOINCREMENT, "name" TEXT NOT NULL, "code" TEXT UNIQUE, "score" INTEGER NOT NULL DEFAULT 0 CHECK ("score" >= 0));`+"\n"+
				`CREATE INDEX "idx_tbl_%04d_name" ON "tbl_%04d" ("name" COLLATE NOCASE);`+"\n",
			i, i, i,
		)
	}
	sb.WriteString("COMMIT;\n")
	if err := sess.Executor().ExecNonTx(ctx, sb.String()); err != nil {
		_ = sess.Close(ctx)
		tb.Fatalf("seed %d tables: %v", n, err)
	}
	return dbPath, sess
}

func TestB6_InspectPerformanceAndLinearScaling(t *testing.T) {
	// Runs full 2000-table perf benchmark (no unapproved t.Skip).
	ctx := context.Background()

	_, sess1k := seedNTables(t, 1000)
	defer sess1k.Close(ctx)
	_, sess2k := seedNTables(t, 2000)
	defer sess2k.Close(ctx)

	// Warm up both DBs to avoid cold-cache / initial GC skew
	if _, err := sess1k.Inspector().InspectRealm(ctx, provider.InspectOptions{}); err != nil {
		t.Fatalf("warmup 1000 tables: %v", err)
	}
	if _, err := sess2k.Inspector().InspectRealm(ctx, provider.InspectOptions{}); err != nil {
		t.Fatalf("warmup 2000 tables: %v", err)
	}

	measure := func(s provider.Session, expectedTables int) time.Duration {
		var runs [3]time.Duration
		for i := 0; i < 3; i++ {
			runtime.GC()
			start := time.Now()
			r, err := s.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			runs[i] = time.Since(start)
			if err != nil {
				t.Fatalf("InspectRealm(%d): %v", expectedTables, err)
			}
			if len(r.Schemas[0].Tables) != expectedTables || len(r.Schemas[0].UnsupportedObjects) != 0 {
				t.Fatalf("%d-table inspect unexpected: tables=%d unsup=%d", expectedTables, len(r.Schemas[0].Tables), len(r.Schemas[0].UnsupportedObjects))
			}
		}
		// Median of 3 runs
		if runs[0] > runs[1] {
			runs[0], runs[1] = runs[1], runs[0]
		}
		if runs[1] > runs[2] {
			runs[1], runs[2] = runs[2], runs[1]
		}
		if runs[0] > runs[1] {
			runs[0], runs[1] = runs[1], runs[0]
		}
		return runs[1]
	}
	d1k := measure(sess1k, 1000)
	d2k := measure(sess2k, 2000)

	ratio := float64(d2k) / float64(d1k)
	t.Logf("B6_PERF: os=%s arch=%s cpus=%d go=%s | 1000_tables=%v | 2000_tables=%v | ratio=%.2fx",
		runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.Version(), d1k, d2k, ratio)

	// Note: under -race detector, Go runs ~3-5x slower; enforce strict <=1s without -race,
	// and <=2.5x linear scaling ratio always.
	if d2k > 1*time.Second && !raceEnabled {
		t.Fatalf("B6 FAIL: 2000-table inspection took %v (target <= 1s)", d2k)
	}
	if ratio > 2.5 {
		t.Fatalf("B6 FAIL: 2000/1000 table ratio is %.2fx (target <= 2.5x, non-linear scaling detected)", ratio)
	}
}

func BenchmarkB6_InspectSQLite_1000Tables(b *testing.B) {
	ctx := context.Background()
	_, sess := seedNTables(b, 1000)
	defer sess.Close(ctx)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkB6_InspectSQLite_2000Tables(b *testing.B) {
	ctx := context.Background()
	_, sess := seedNTables(b, 2000)
	defer sess.Close(ctx)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{}); err != nil {
			b.Fatal(err)
		}
	}
}
