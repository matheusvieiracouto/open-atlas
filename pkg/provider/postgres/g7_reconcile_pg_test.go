package postgres

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"stratum/pkg/executor"
	"stratum/pkg/provider"
)

// startCommitDropProxy starts a local TCP proxy in front of backendAddr.
// When dropAfterForward is true, it intercepts the client's COMMIT packet, forwards it
// to PostgreSQL (so PG commits atomically), waits briefly, and closes the client socket
// before PostgreSQL's CommandComplete reply reaches the client (simulating a mid-COMMIT crash).
// When dropAfterForward is false, it drops the connection BEFORE forwarding COMMIT
// (simulating a pre-COMMIT crash where PG rolls back).
func startCommitDropProxy(t *testing.T, backendAddr string, dropAfterForward bool) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			clientConn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(cc net.Conn) {
				defer wg.Done()
				defer cc.Close()
				sc, err := net.Dial("tcp", backendAddr)
				if err != nil {
					return
				}
				defer sc.Close()

				dropReply := make(chan struct{})
				var once sync.Once
				closeDrop := func() { once.Do(func() { close(dropReply) }) }

				go func() {
					buf := make([]byte, 4096)
					for {
						n, rerr := sc.Read(buf)
						select {
						case <-dropReply:
							return
						default:
						}
						if n > 0 {
							if _, werr := cc.Write(buf[:n]); werr != nil {
								return
							}
						}
						if rerr != nil {
							return
						}
					}
				}()

				buf := make([]byte, 4096)
				for {
					n, rerr := cc.Read(buf)
					if n > 0 {
						chunk := buf[:n]
						upper := strings.ToUpper(string(chunk))
						if strings.Contains(upper, "COMMIT") {
							closeDrop()
							if dropAfterForward {
								_, _ = sc.Write(chunk)
								time.Sleep(40 * time.Millisecond)
							}
							_ = cc.Close()
							_ = sc.Close()
							return
						}
						if _, werr := sc.Write(chunk); werr != nil {
							return
						}
					}
					if rerr != nil {
						return
					}
				}
			}(clientConn)
		}
	}()
	cleanup := func() {
		_ = ln.Close()
		wg.Wait()
	}
	return ln.Addr().String(), cleanup
}

// TestG7_PG07_PostCrashReconciliationDuringAndAfterCommit verifies PG-07 live on PostgreSQL:
//  1. Mid-COMMIT network drop (PG commits DDL + atlas_schema_revisions atomically, client sees drop):
//     ApplyAtomicWithCheckpoint returns ErrAmbiguousStep, discards migConn, and retry reconciles
//     transparently as a 0-op idempotent no-op with zero drift.
//  2. Pre-COMMIT network drop (PG rolls back both DDL and revision):
//     ApplyAtomicWithCheckpoint returns ErrAmbiguousStep, and retry applies cleanly from scratch.
func TestG7_PG07_PostCrashReconciliationDuringAndAfterCommit(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgx.ParseConfig: %v", err)
	}
	backendAddr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)

	adminConn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	defer adminConn.Close(ctx)

	scName := "g7_pg07_reconcile"
	revSchema := "g7_pg07_revs"
	cleanupSchemas := func() {
		_, _ = adminConn.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE; DROP SCHEMA IF EXISTS %s CASCADE;`, quoteIdent(scName), quoteIdent(revSchema)))
	}
	cleanupSchemas()
	defer cleanupSchemas()
	if _, err := adminConn.Exec(ctx, fmt.Sprintf(`CREATE SCHEMA %s;`, quoteIdent(scName))); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	p := New()

	// --- Scenario A: Network drop DURING COMMIT (server commits atomically, client never sees CommandComplete) ---
	proxyAddrA, stopProxyA := startCommitDropProxy(t, backendAddr, true)
	proxyDSNA := strings.Replace(dsn, fmt.Sprintf(":%d/", cfg.Port), ":"+strings.Split(proxyAddrA, ":")[1]+"/", 1)
	if proxyDSNA == dsn {
		stopProxyA()
		t.Fatalf("failed to rewrite proxy DSN A from %q", dsn)
	}

	sessProxyA, err := p.Open(ctx, proxyDSNA, provider.OpenOptions{RevisionsSchema: revSchema})
	if err != nil {
		stopProxyA()
		t.Fatalf("open proxy session A: %v", err)
	}

	stmtsA := []string{
		fmt.Sprintf(`CREATE TABLE %s.accounts (id integer PRIMARY KEY, name text NOT NULL);`, quoteIdent(scName)),
		fmt.Sprintf(`INSERT INTO %s.accounts (id, name) VALUES (1, 'applied_before_drop');`, quoteIdent(scName)),
	}
	errA := executor.ApplyAtomicWithCheckpoint(ctx, sessProxyA, "202612300001", "create_accounts", "h1:hash_v1", stmtsA)
	_ = sessProxyA.Close(ctx)
	stopProxyA()

	if !errors.Is(errA, provider.ErrAmbiguousStep) {
		t.Fatalf("Scenario A: expected ErrAmbiguousStep on mid-COMMIT drop, got %v", errA)
	}

	// Post-crash reconnect directly to PG and retry the exact same migration:
	// MUST reconcile transparently over atlas_schema_revisions as a 0-op idempotent no-op!
	sessDirect, err := p.Open(ctx, dsn, provider.OpenOptions{RevisionsSchema: revSchema})
	if err != nil {
		t.Fatalf("open direct session: %v", err)
	}
	defer sessDirect.Close(ctx)

	if err := executor.ApplyAtomicWithCheckpoint(ctx, sessDirect, "202612300001", "create_accounts", "h1:hash_v1", stmtsA); err != nil {
		t.Fatalf("Scenario A: post-crash retry failed to reconcile transparently: %v", err)
	}

	// Verify DB state: table has exactly 1 row and revisions has exactly 1 clean row
	var rowCount int
	if err := adminConn.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s.accounts`, quoteIdent(scName))).Scan(&rowCount); err != nil || rowCount != 1 {
		t.Fatalf("Scenario A: expected 1 row in accounts, got count=%d err=%v", rowCount, err)
	}
	revsA, err := sessDirect.RevisionStore().ListRevisions(ctx)
	if err != nil || len(revsA) != 1 || revsA[0].Version != "202612300001" || revsA[0].Error != "" || revsA[0].Applied != 2 {
		t.Fatalf("Scenario A: unexpected revisions after reconciliation: revs=%+v err=%v", revsA, err)
	}

	// --- Scenario B: Network drop BEFORE COMMIT reaches PG (server rolls back both DDL and revision) ---
	proxyAddrB, stopProxyB := startCommitDropProxy(t, backendAddr, false)
	proxyDSNB := strings.Replace(dsn, fmt.Sprintf(":%d/", cfg.Port), ":"+strings.Split(proxyAddrB, ":")[1]+"/", 1)
	if proxyDSNB == dsn {
		stopProxyB()
		t.Fatalf("failed to rewrite proxy DSN B from %q", dsn)
	}

	sessProxyB, err := p.Open(ctx, proxyDSNB, provider.OpenOptions{RevisionsSchema: revSchema})
	if err != nil {
		stopProxyB()
		t.Fatalf("open proxy session B: %v", err)
	}
	stmtsB := []string{
		fmt.Sprintf(`CREATE TABLE %s.ledger (id integer PRIMARY KEY, amount integer NOT NULL);`, quoteIdent(scName)),
	}
	errB := executor.ApplyAtomicWithCheckpoint(ctx, sessProxyB, "202612300002", "create_ledger", "h1:hash_v2", stmtsB)
	_ = sessProxyB.Close(ctx)
	stopProxyB()

	if !errors.Is(errB, provider.ErrAmbiguousStep) {
		t.Fatalf("Scenario B: expected ErrAmbiguousStep on pre-COMMIT drop, got %v", errB)
	}

	// Verify table was rolled back (does not exist yet)
	var exists bool
	if err := adminConn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, scName+".ledger").Scan(&exists); err != nil || exists {
		t.Fatalf("Scenario B: expected ledger table to be rolled back before retry, exists=%v err=%v", exists, err)
	}

	// Post-crash retry applies cleanly from scratch!
	if err := executor.ApplyAtomicWithCheckpoint(ctx, sessDirect, "202612300002", "create_ledger", "h1:hash_v2", stmtsB); err != nil {
		t.Fatalf("Scenario B: post-crash retry failed to apply rolled-back migration: %v", err)
	}
	if err := adminConn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, scName+".ledger").Scan(&exists); err != nil || !exists {
		t.Fatalf("Scenario B: expected ledger table to exist after retry, exists=%v err=%v", exists, err)
	}
	revsB, err := sessDirect.RevisionStore().ListRevisions(ctx)
	if err != nil || len(revsB) != 2 || revsB[1].Version != "202612300002" || revsB[1].Error != "" {
		t.Fatalf("Scenario B: unexpected revisions after retry: revs=%+v err=%v", revsB, err)
	}
}
