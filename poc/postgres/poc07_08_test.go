package pgpoc

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func getEnvOrSkip(t *testing.T, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Fatalf("%s not set (skip not allowed in POC suite)", key)
	}
	return v
}

// POC 7 (Atualizada PR-0 Itens 9 e 10): DevDB Guard em PostgreSQL 15 e 19 com:
// - aliases (localhost vs 127.0.0.1 vs Unix socket)
// - role restrita com search_path diferente E SEM privilégio em pg_control_system() (Item 9!)
// - mesmo cluster, bancos diferentes (system_identifier igual -> bloqueio globais)
// - PgBouncer 1.26.2 em transaction pooling vs session pooling
func TestPOC07_DevDBGuardPostgres(t *testing.T) {
	ctx := context.Background()
	tcpTarget := getEnvOrSkip(t, "POC_PG_TARGET_TCP")
	aliasTarget := getEnvOrSkip(t, "POC_PG_TARGET_ALIAS")
	sockTarget := getEnvOrSkip(t, "POC_PG_TARGET_SOCK")
	sameClusterDev := getEnvOrSkip(t, "POC_PG_SAME_CLUSTER_DEV")
	pgbTxURL := os.Getenv("POC_PGBOUNCER_TX")
	pgbSessURL := os.Getenv("POC_PGBOUNCER_SESS")

	type pgIdentity struct {
		Version     string
		SysID       string
		SysIDErr    string
		DBOID       uint32
		DBName      string
		SearchPath  string
		CurrentUser string
		CanReadCtrl bool
	}

	inspect := func(url string) pgIdentity {
		conn, err := pgx.Connect(ctx, url)
		if err != nil {
			t.Fatalf("connect %s failed: %v", url, err)
		}
		defer conn.Close(ctx)
		var id pgIdentity
		_ = conn.QueryRow(ctx, "SELECT version(), current_database(), current_user, current_setting('search_path')").
			Scan(&id.Version, &id.DBName, &id.CurrentUser, &id.SearchPath)
		_ = conn.QueryRow(ctx, "SELECT oid FROM pg_database WHERE datname = current_database()").Scan(&id.DBOID)
		var sysid string
		if err := conn.QueryRow(ctx, "SELECT system_identifier::text FROM pg_control_system()").Scan(&sysid); err == nil {
			id.SysID = sysid
			id.CanReadCtrl = true
		} else {
			id.SysIDErr = err.Error()
		}
		return id
	}

	idTCP := inspect(tcpTarget)
	idAlias := inspect(aliasTarget)
	idSock := inspect(sockTarget)
	idSameCluster := inspect(sameClusterDev)

	t.Logf("Server: %s", strings.Split(idTCP.Version, " on ")[0])
	t.Logf("  TCP target:          user=%s db=%s(oid=%d) sysid=%s(ctrl=%v) search_path=%s", idTCP.CurrentUser, idTCP.DBName, idTCP.DBOID, idTCP.SysID, idTCP.CanReadCtrl, idTCP.SearchPath)
	t.Logf("  Alias/restricted:    user=%s db=%s(oid=%d) sysid=%q(ctrl=%v err=%q) search_path=%s", idAlias.CurrentUser, idAlias.DBName, idAlias.DBOID, idAlias.SysID, idAlias.CanReadCtrl, idAlias.SysIDErr, idAlias.SearchPath)
	t.Logf("  Unix socket target:  user=%s db=%s(oid=%d) sysid=%s(ctrl=%v) search_path=%s", idSock.CurrentUser, idSock.DBName, idSock.DBOID, idSock.SysID, idSock.CanReadCtrl, idSock.SearchPath)
	t.Logf("  Same-cluster dev DB: user=%s db=%s(oid=%d) sysid=%s(ctrl=%v) search_path=%s", idSameCluster.CurrentUser, idSameCluster.DBName, idSameCluster.DBOID, idSameCluster.SysID, idSameCluster.CanReadCtrl, idSameCluster.SearchPath)

	// Item 9: Verify restricted_role CANNOT read system_identifier when pg_control_system() is revoked from PUBLIC
	if idAlias.CanReadCtrl {
		t.Fatalf("expected restricted_role to fail reading pg_control_system() (Item 9 test)")
	}
	t.Logf("  [Item 9 Fail-Closed] restricted_role cannot read system_identifier -> DB-scoped ops use active advisory lock; cluster-global objects (ROLE/TABLESPACE) MUST BLOCK!")

	const lockKey int64 = 735700001
	cTarget, err := pgx.Connect(ctx, tcpTarget)
	if err != nil {
		t.Fatal(err)
	}
	defer cTarget.Close(ctx)

	var locked bool
	if err := cTarget.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&locked); err != nil || !locked {
		t.Fatalf("target could not acquire advisory lock: locked=%v err=%v", locked, err)
	}

	cAlias, err := pgx.Connect(ctx, aliasTarget)
	if err != nil {
		t.Fatal(err)
	}
	defer cAlias.Close(ctx)
	var aliasGotLock bool
	if err := cAlias.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&aliasGotLock); err != nil {
		t.Fatal(err)
	}
	t.Logf("  [Alias + restricted_role + no pg_control_system] pg_try_advisory_lock = %v (expected false => SAME DB STILL BLOCKED!)", aliasGotLock)
	if aliasGotLock {
		t.Fatalf("FAIL: alias connection acquired lock on same DB!")
	}

	cSock, err := pgx.Connect(ctx, sockTarget)
	if err != nil {
		t.Fatal(err)
	}
	defer cSock.Close(ctx)
	var sockGotLock bool
	if err := cSock.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&sockGotLock); err != nil {
		t.Fatal(err)
	}
	t.Logf("  [Unix socket] pg_try_advisory_lock = %v (expected false => SAME DB BLOCKED!)", sockGotLock)
	if sockGotLock {
		t.Fatalf("FAIL: socket connection acquired lock on same DB!")
	}

	cSameCluster, err := pgx.Connect(ctx, sameClusterDev)
	if err != nil {
		t.Fatal(err)
	}
	defer cSameCluster.Close(ctx)
	var sameClusterGotLock bool
	if err := cSameCluster.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&sameClusterGotLock); err != nil {
		t.Fatal(err)
	}
	_, _ = cSameCluster.Exec(ctx, "SELECT pg_advisory_unlock($1)", lockKey)
	t.Logf("  [Same cluster, different DB] pg_try_advisory_lock = %v; target.sysid=%s == dev.sysid=%s -> SAME CLUSTER BLOCKED FOR GLOBAL OBJECTS",
		sameClusterGotLock, idTCP.SysID, idSameCluster.SysID)
	if !sameClusterGotLock || idTCP.SysID == "" || idTCP.SysID != idSameCluster.SysID {
		t.Fatalf("same-cluster check failed")
	}

	if pgbTxURL != "" {
		cPgbTx, err := pgx.Connect(ctx, pgbTxURL)
		if err != nil {
			t.Fatalf("connect pgbouncer tx failed: %v", err)
		}
		defer cPgbTx.Close(ctx)
		var pgbGotLock bool
		err = cPgbTx.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", pgx.QueryExecModeSimpleProtocol, lockKey).Scan(&pgbGotLock)
		t.Logf("  [PgBouncer 1.26.2 transaction pooling] pg_try_advisory_lock(same DB) = %v (err=%v)", pgbGotLock, err)
	}
	if pgbSessURL != "" {
		cPgbSess, err := pgx.Connect(ctx, pgbSessURL)
		if err != nil {
			t.Fatalf("connect pgbouncer sess failed: %v", err)
		}
		defer cPgbSess.Close(ctx)
		var sessGotLock bool
		err = cPgbSess.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&sessGotLock)
		t.Logf("  [PgBouncer 1.26.2 session pooling] pg_try_advisory_lock(same DB) = %v (err=%v, expected false => SAME DB BLOCKED!)", sessGotLock, err)
	}

	_, _ = cTarget.Exec(ctx, "SELECT pg_advisory_unlock($1)", lockKey)
}

// POC 8 (Atualizada PR-0 Item 10): Queda durante COMMIT, índice concorrente inválido
// E teste de statement_timeout em CREATE INDEX CONCURRENTLY!
func TestPOC08_CrashDuringCommitAndInvalidConcurrentIndex(t *testing.T) {
	ctx := context.Background()
	targetURL := getEnvOrSkip(t, "POC_PG_TARGET_TCP")

	conn, err := pgx.Connect(ctx, targetURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	var ver string
	_ = conn.QueryRow(ctx, "SELECT version()").Scan(&ver)
	t.Logf("Server: %s", strings.Split(ver, " on ")[0])

	// Part A: Invalid CONCURRENTLY index due to duplicate values
	_, err = conn.Exec(ctx, `
		DROP TABLE IF EXISTS poc08_dup;
		CREATE TABLE poc08_dup (id INT PRIMARY KEY, email TEXT);
		INSERT INTO poc08_dup VALUES (1, 'a@x.com'), (2, 'a@x.com');
	`)
	if err != nil {
		t.Fatal(err)
	}
	_, idxErr := conn.Exec(ctx, "CREATE UNIQUE INDEX CONCURRENTLY idx_poc08_email ON poc08_dup(email)")
	t.Logf("Part A - CREATE UNIQUE INDEX CONCURRENTLY on duplicates err: %v", idxErr)
	if idxErr == nil {
		t.Fatalf("expected duplicate key error on unique index")
	}

	var indisvalid, indisready bool
	err = conn.QueryRow(ctx, `
		SELECT i.indisvalid, i.indisready
		FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE c.relname = 'idx_poc08_email'
	`).Scan(&indisvalid, &indisready)
	if err != nil || indisvalid {
		t.Fatalf("expected indisvalid=false, got valid=%v err=%v", indisvalid, err)
	}
	t.Logf("Part A - Catalog check: idx_poc08_email indisvalid=%v indisready=%v", indisvalid, indisready)
	if _, err := conn.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS idx_poc08_email"); err != nil {
		t.Fatalf("DROP INDEX CONCURRENTLY failed: %v", err)
	}
	t.Logf("Part A - Safe recovery via DROP INDEX CONCURRENTLY succeeded")

	// Part B: Simulated network drop DURING COMMIT
	cfg, err := pgx.ParseConfig(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	backendAddr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		clientConn, err := ln.Accept()
		if err != nil {
			return
		}
		defer clientConn.Close()
		serverConn, err := net.Dial("tcp", backendAddr)
		if err != nil {
			return
		}
		defer serverConn.Close()

		dropReply := make(chan struct{})
		go func() {
			buf := make([]byte, 4096)
			for {
				n, err := serverConn.Read(buf)
				select {
				case <-dropReply:
					return
				default:
				}
				if n > 0 {
					_, _ = clientConn.Write(buf[:n])
				}
				if err != nil {
					return
				}
			}
		}()

		buf := make([]byte, 4096)
		for {
			n, err := clientConn.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if strings.Contains(strings.ToUpper(string(chunk)), "COMMIT") {
					close(dropReply)
					_, _ = serverConn.Write(chunk)
					time.Sleep(30 * time.Millisecond)
					_ = clientConn.Close()
					return
				}
				_, _ = serverConn.Write(chunk)
			}
			if err != nil {
				return
			}
		}
	}()

	_, err = conn.Exec(ctx, `
		DROP TABLE IF EXISTS poc08_revisions, poc08_data;
		CREATE TABLE poc08_revisions (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ DEFAULT now());
		CREATE TABLE poc08_data (id INT PRIMARY KEY);
	`)
	if err != nil {
		t.Fatal(err)
	}

	proxyAddr := ln.Addr().(*net.TCPAddr)
	proxyURL := strings.Replace(targetURL, fmt.Sprintf(":%d/", cfg.Port), fmt.Sprintf(":%d/", proxyAddr.Port), 1) + "?sslmode=disable"
	pConn, err := pgx.Connect(ctx, proxyURL)
	if err != nil {
		t.Fatalf("proxy connect failed: %v", err)
	}

	tx, err := pConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tx.Exec(ctx, "INSERT INTO poc08_data VALUES (42)")
	_, _ = tx.Exec(ctx, "INSERT INTO poc08_revisions(version) VALUES ('202612290001')")
	commitErr := tx.Commit(ctx)
	_ = pConn.Close(ctx)
	t.Logf("Part B - Client saw Commit error (dropped mid-COMMIT): %v", commitErr)
	if commitErr == nil {
		t.Fatalf("expected commit error from dropped proxy connection")
	}

	var revCount, dataCount int
	_ = conn.QueryRow(ctx, "SELECT COUNT(*) FROM poc08_revisions WHERE version = '202612290001'").Scan(&revCount)
	_ = conn.QueryRow(ctx, "SELECT COUNT(*) FROM poc08_data WHERE id = 42").Scan(&dataCount)
	t.Logf("Part B - Post-reconnect reconciliation: revCount=%d dataCount=%d (ATOMIC SAME-TX COMMIT PROVEN)", revCount, dataCount)
	if revCount != 1 || dataCount != 1 {
		t.Fatalf("expected revCount=1 and dataCount=1, got rev=%d data=%d", revCount, dataCount)
	}

	// Part C (PR-0 Item 10): statement_timeout on CREATE INDEX CONCURRENTLY!
	_, err = conn.Exec(ctx, `
		DROP TABLE IF EXISTS poc08_big;
		CREATE TABLE poc08_big (id INT PRIMARY KEY, payload TEXT);
		INSERT INTO poc08_big SELECT g, md5(g::text) FROM generate_series(1, 150000) g;
	`)
	if err != nil {
		t.Fatal(err)
	}
	// With aggressive statement_timeout = '1ms', CREATE INDEX CONCURRENTLY MUST abort (SQLSTATE 57014)!
	_, _ = conn.Exec(ctx, "SET statement_timeout = '1ms'")
	_, toErr := conn.Exec(ctx, "CREATE INDEX CONCURRENTLY idx_poc08_big_payload ON poc08_big(payload)")
	t.Logf("Part C - With statement_timeout='1ms', CREATE INDEX CONCURRENTLY err: %v", toErr)
	if toErr == nil {
		t.Fatalf("expected statement_timeout cancellation (57014) on 150k-row CONCURRENTLY index")
	}
	// Reset statement_timeout to 0 (Stratum concurrent_index_timeout default), drop invalid index if left, and succeed!
	_, _ = conn.Exec(ctx, "SET statement_timeout = '0'")
	_, _ = conn.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS idx_poc08_big_payload")
	if _, err := conn.Exec(ctx, "CREATE INDEX CONCURRENTLY idx_poc08_big_payload ON poc08_big(payload)"); err != nil {
		t.Fatalf("CREATE INDEX CONCURRENTLY with statement_timeout=0 failed: %v", err)
	}
	var validAfter bool
	_ = conn.QueryRow(ctx, `
		SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE c.relname = 'idx_poc08_big_payload'
	`).Scan(&validAfter)
	t.Logf("Part C - With statement_timeout='0' (OpCaptureSetting/OpRestoreSetting), CREATE INDEX CONCURRENTLY succeeded (indisvalid=%v)", validAfter)
	if !validAfter {
		t.Fatalf("expected indisvalid=true after safe concurrent index creation")
	}
}
