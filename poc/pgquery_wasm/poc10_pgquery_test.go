package pgquerywasmpoc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	pg_query "github.com/wasilibs/go-pgquery"
)

func readProcMemMB() (vmRSS, vmHWM float64) {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		var kb float64
		if strings.HasPrefix(line, "VmRSS:") {
			_, _ = fmt.Sscanf(strings.TrimPrefix(line, "VmRSS:"), "%f", &kb)
			vmRSS = kb / 1024.0
		}
		if strings.HasPrefix(line, "VmHWM:") {
			_, _ = fmt.Sscanf(strings.TrimPrefix(line, "VmHWM:"), "%f", &kb)
			vmHWM = kb / 1024.0
		}
	}
	return vmRSS, vmHWM
}

// Helper subprocess to measure genuine cold-process startup & VmRSS/VmHWM with/without disk compilation cache.
func TestPOC10_SubprocessMeasure(t *testing.T) {
	mode := os.Getenv("POC10_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "default_wasilibs":
		t0 := time.Now()
		_, err := pg_query.Parse("CREATE UNIQUE INDEX CONCURRENTLY idx_u ON users(email);")
		dur := time.Since(t0)
		if err != nil {
			t.Fatal(err)
		}
		rss, hwm := readProcMemMB()
		fmt.Printf("RESULT mode=%s startup=%v VmRSS=%.2fMB VmHWM=%.2fMB\n", mode, dur, rss, hwm)

	case "wazero_disk_cache":
		cacheDir := os.Getenv("POC10_CACHE_DIR")
		wasmPath := os.Getenv("POC10_WASM_PATH")
		wasmBytes, err := os.ReadFile(wasmPath)
		if err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		ctx := context.Background()
		cache, err := wazero.NewCompilationCacheWithDir(cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		defer cache.Close(ctx)
		rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
			WithCompilationCache(cache).
			WithCoreFeatures(api.CoreFeaturesV2|experimental.CoreFeaturesThreads|experimental.CoreFeaturesExceptionHandling))
		defer rt.Close(ctx)
		wasi_snapshot_preview1.MustInstantiate(ctx, rt)
		_, err = rt.CompileModule(ctx, wasmBytes)
		dur := time.Since(t0)
		if err != nil {
			t.Fatal(err)
		}
		rss, hwm := readProcMemMB()
		fmt.Printf("RESULT mode=%s label=%s compile=%v VmRSS=%.2fMB VmHWM=%.2fMB\n",
			mode, os.Getenv("POC10_LABEL"), dur, rss, hwm)
	}
}

// POC 10 (Atualizada PR-0 Item 8): Memória total do processo (VmRSS/VmHWM) + cold start
// com e sem cache de compilação em disco + detecção de TransactionStmt.
func TestPOC10_PGQueryWASMBenchAndDiskCache(t *testing.T) {
	var mBefore, mAfterCold, mAfterBatch runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)

	tCold := time.Now()
	res, err := pg_query.Parse("CREATE UNIQUE INDEX CONCURRENTLY idx_users_email ON public.users (email) WHERE deleted_at IS NULL;")
	coldDur := time.Since(tCold)
	if err != nil {
		t.Fatalf("cold parse failed: %v", err)
	}
	runtime.ReadMemStats(&mAfterCold)

	idxStmt := res.Stmts[0].Stmt.GetIndexStmt()
	if idxStmt == nil || !idxStmt.Concurrent {
		t.Fatalf("expected IndexStmt.Concurrent=true")
	}
	t.Logf("In-process cold start parse: %v (Concurrent=%v)", coldDur, idxStmt.Concurrent)

	txTests := []struct {
		sql    string
		wantTx bool
	}{
		{"BEGIN;", true},
		{"COMMIT;", true},
		{"ROLLBACK;", true},
		{"SAVEPOINT sp1;", true},
		{"CREATE TABLE t (id INT PRIMARY KEY);", false},
		{"ALTER TYPE mood ADD VALUE 'happy';", false},
		{"CREATE ROLE app_user LOGIN PASSWORD 'SCRAM-SHA-256$4096:c2FsdA==$a2V5MQ==:a2V5Mg==';", false},
	}
	for _, tc := range txTests {
		p, err := pg_query.Parse(tc.sql)
		if err != nil {
			t.Fatalf("parse %q failed: %v", tc.sql, err)
		}
		if (p.Stmts[0].Stmt.GetTransactionStmt() != nil) != tc.wantTx {
			t.Fatalf("tx detection mismatch for %q", tc.sql)
		}
	}
	t.Logf("TransactionStmt detection + ADD VALUE + CREATE ROLE SCRAM: 7/7 OK")

	var bigSQL strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&bigSQL, "CREATE TABLE t_%03d (id BIGSERIAL PRIMARY KEY, org_id BIGINT NOT NULL, name TEXT NOT NULL, created_at TIMESTAMPTZ DEFAULT now());\n", i)
	}
	bigStr := bigSQL.String()
	tBatch := time.Now()
	const iters = 20
	for i := 0; i < iters; i++ {
		r, err := pg_query.Parse(bigStr)
		if err != nil || len(r.Stmts) != 100 {
			t.Fatalf("batch parse iter %d failed: %v", i, err)
		}
	}
	batchDur := time.Since(tBatch)
	runtime.ReadMemStats(&mAfterBatch)
	rss, hwm := readProcMemMB()
	t.Logf("20 parses of 100-stmt DDL: total=%v, avg/file=%v, avg/stmt=%v", batchDur, batchDur/iters, batchDur/(iters*100))
	t.Logf("Process Memory (in-process): Go Heap=%.2f MB, Sys=%.2f MB, OS VmRSS=%.2f MB, OS VmHWM=%.2f MB",
		float64(mAfterBatch.HeapAlloc)/(1024*1024), float64(mAfterBatch.Sys)/(1024*1024), rss, hwm)

	// Subprocess benchmark: without disk cache vs with disk cache (cold populate + warm hit)
	runSub := func(env ...string) string {
		cmd := exec.Command(os.Args[0], "-test.run=TestPOC10_SubprocessMeasure", "-test.v")
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("subprocess failed: %v\n%s", err, string(out))
		}
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, "RESULT ") {
				return l
			}
		}
		return string(out)
	}

	t.Logf("[Subprocess 1 - No disk cache]    %s", runSub("POC10_MODE=default_wasilibs"))

	// Locate libpg_query.so WASM module from go module cache for disk-cache measurement
	wasmPath := os.Getenv("POC10_WASM_PATH")
	if wasmPath != "" {
		cacheDir := t.TempDir()
		t.Logf("[Subprocess 2 - Disk cache COLD]  %s", runSub("POC10_MODE=wazero_disk_cache", "POC10_LABEL=cold_populate", "POC10_CACHE_DIR="+cacheDir, "POC10_WASM_PATH="+wasmPath))
		t.Logf("[Subprocess 3 - Disk cache WARM]  %s", runSub("POC10_MODE=wazero_disk_cache", "POC10_LABEL=warm_hit", "POC10_CACHE_DIR="+cacheDir, "POC10_WASM_PATH="+wasmPath))
	}
}
