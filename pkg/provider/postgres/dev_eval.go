package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"stratum/pkg/provider"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

// ErrPgBouncerTransactionPooling is returned when a PostgreSQL dev or migration
// connection appears to be routed through PgBouncer in transaction/statement pooling
// mode (PG-04), where session-scoped advisory locks and transactions are unsafe.
var ErrPgBouncerTransactionPooling = errors.New("stratum: conexão PostgreSQL aparenta usar PgBouncer em transaction/statement pooling (PG-04); use conexão direta de sessão para --dev-url e migrations")

// LabeledStmt represents a SQL statement with source file and index metadata
// for diagnostic reporting during PostgreSQL dev-DB replay.
type LabeledStmt struct {
	File   string
	Index  int
	SQL    string
	TxMode string
}

type pgSessionConn interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// CheckSessionPinning verifies PG-04: ensures the PostgreSQL connection is pinned
// to a single backend session (rejecting PgBouncer transaction/statement pooling)
// by checking pg_backend_pid() stability, session-level application_name, and an
// untracked custom GUC (stratum.pg04_pin) across independent queries.
func CheckSessionPinning(ctx context.Context, conn *pgx.Conn) error {
	if conn == nil {
		return provider.ErrSessionClosed
	}
	return checkSessionPinning(ctx, conn)
}

func checkSessionPinning(ctx context.Context, conn pgSessionConn) error {
	var pid1 int32
	var prevAppName string
	if err := conn.QueryRow(ctx, "SELECT pg_backend_pid(), current_setting('application_name')").Scan(&pid1, &prevAppName); err != nil {
		return fmt.Errorf("postgres: check backend pid (1): %w", err)
	}
	var nonceBytes [8]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return fmt.Errorf("postgres: generate PG-04 probe nonce: %w", err)
	}
	pinNonce := "pin_" + hex.EncodeToString(nonceBytes[:])
	const probeVal = "stratum_pg04_probe"
	if _, err := conn.Exec(ctx, "SET application_name = '"+probeVal+"'"); err != nil {
		return fmt.Errorf("postgres: set session probe: %w", err)
	}
	if _, err := conn.Exec(ctx, "SET stratum.pg04_pin = '"+pinNonce+"'"); err != nil {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_, _ = conn.Exec(cleanCtx, "SELECT set_config('application_name', $1, false)", prevAppName)
		cancel()
		return fmt.Errorf("postgres: set custom session probe: %w", err)
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(cleanCtx, "RESET stratum.pg04_pin")
		_, _ = conn.Exec(cleanCtx, "SELECT set_config('application_name', $1, false)", prevAppName)
	}()
	var pid2 int32
	var appName string
	var gotPin string
	if err := conn.QueryRow(ctx, "SELECT pg_backend_pid(), current_setting('application_name'), COALESCE(current_setting('stratum.pg04_pin', true), '')").Scan(&pid2, &appName, &gotPin); err != nil {
		return fmt.Errorf("postgres: check backend pid (2): %w", err)
	}
	if pid1 != pid2 || appName != probeVal || gotPin != pinNonce {
		return fmt.Errorf("%w (pid1=%d, pid2=%d, application_name=%q, pin_match=%v)", ErrPgBouncerTransactionPooling, pid1, pid2, appName, gotPin == pinNonce)
	}
	return nil
}

// stripConcurrentlyForDevReplay rewrites CREATE [UNIQUE] INDEX CONCURRENTLY and
// DROP INDEX CONCURRENTLY to non-concurrent equivalents strictly for rolled-back
// dev-DB evaluation, because PostgreSQL forbids CONCURRENTLY inside a transaction
// block and dev replay must ALWAYS roll back without mutating the dev DB.
func stripConcurrentlyForDevReplay(rawSQL string) string {
	toks, err := sqlcheck.Tokenize("postgres", rawSQL)
	if err != nil {
		return rawSQL
	}
	// Defensively skip any leading comment tokens.
	for len(toks) > 0 && toks[0].Kind == sqlcheck.TokComment {
		toks = toks[1:]
	}
	if len(toks) < 3 {
		return rawSQL
	}
	var cutStart, cutEnd int
	found := false
	// CREATE [UNIQUE] INDEX CONCURRENTLY ...
	if toks[0].Kind == sqlcheck.TokWord && strings.EqualFold(toks[0].Val, "CREATE") {
		idx := 1
		if idx < len(toks) && toks[idx].Kind == sqlcheck.TokWord && strings.EqualFold(toks[idx].Val, "UNIQUE") {
			idx++
		}
		if idx+1 < len(toks) && toks[idx].Kind == sqlcheck.TokWord && strings.EqualFold(toks[idx].Val, "INDEX") &&
			toks[idx+1].Kind == sqlcheck.TokWord && strings.EqualFold(toks[idx+1].Val, "CONCURRENTLY") {
			cutStart = toks[idx+1].Start
			cutEnd = toks[idx+1].End
			found = true
		}
	}
	// DROP INDEX CONCURRENTLY ...
	if !found && toks[0].Kind == sqlcheck.TokWord && strings.EqualFold(toks[0].Val, "DROP") &&
		toks[1].Kind == sqlcheck.TokWord && strings.EqualFold(toks[1].Val, "INDEX") &&
		toks[2].Kind == sqlcheck.TokWord && strings.EqualFold(toks[2].Val, "CONCURRENTLY") {
		cutStart = toks[2].Start
		cutEnd = toks[2].End
		found = true
	}
	if !found {
		return rawSQL
	}
	return rawSQL[:cutStart] + rawSQL[cutEnd:]
}

// EvalSQLStatementsDev connects to a validated empty PostgreSQL dev database,
// enforces PG-04 session pinning, acquires a session advisory lock, verifies
// IsEmptyForDev, executes all statements inside a single transaction, inspects
// the resulting Realm on that same transaction connection, and ALWAYS rolls back
// so the dev database remains 100% empty.
func EvalSQLStatementsDev(ctx context.Context, dsn string, stmts []LabeledStmt) (*schema.Realm, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres dev: connect: %w", err)
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(cleanCtx)
	}()

	// PG-04: reject PgBouncer transaction/statement pooling
	if err := CheckSessionPinning(ctx, conn); err != nil {
		return nil, err
	}
	return EvalSQLStatementsDevOnConn(ctx, conn, dsn, stmts, false)
}

// EvalSQLStatementsDevOnConn evaluates SQL statements on an already-connected, session-pinned
// *pgx.Conn, avoiding extra TCP handshakes and duplicate pinning/emptiness checks (PQ-PROV-06).
func EvalSQLStatementsDevOnConn(ctx context.Context, conn *pgx.Conn, dsn string, stmts []LabeledStmt, alreadyCheckedEmpty bool) (*schema.Realm, error) {
	// Acquire session advisory lock on dev DB to serialize concurrent dev evaluations
	h := fnv.New64a()
	_, _ = h.Write([]byte("stratum:pg-dev-eval"))
	lockKey := int64(h.Sum64())
	var locked bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&locked); err != nil {
		return nil, fmt.Errorf("postgres dev: acquire advisory lock: %w", err)
	}
	if !locked {
		return nil, fmt.Errorf("postgres dev: outro processo está utilizando este --dev-url no momento (advisory lock ocupado)")
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(cleanCtx, "SELECT pg_advisory_unlock($1)", lockKey)
	}()

	// Verify dev DB is empty BEFORE starting evaluation
	devVerStr, _ := pgServerVersionFromConn(ctx, conn)
	tempSess := &session{
		revSchema:   resolvePGRevisionsSchema(dsn, ""),
		serverMajor: parsePGMajorVersion(devVerStr),
		migConn:     conn,
		auxConn:     conn,
	}
	if !alreadyCheckedEmpty {
		empty, err := tempSess.IsEmptyForDev(ctx)
		if err != nil {
			return nil, fmt.Errorf("postgres dev: inspect emptiness: %w", err)
		}
		if !empty {
			return nil, fmt.Errorf("postgres dev: banco --dev-url não está vazio; Stratum recusa executar DDL em banco com objetos existentes")
		}
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres dev: begin tx: %w", err)
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanCtx)
	}()

	for _, st := range stmts {
		s := strings.TrimSpace(st.SQL)
		if s == "" {
			continue
		}
		execSQL := stripConcurrentlyForDevReplay(s)
		loc := fmt.Sprintf("statement #%d", st.Index)
		if st.File != "" {
			loc = fmt.Sprintf("%s (statement #%d)", st.File, st.Index)
		}
		if err := sqlcheck.CheckNoTxControl("postgres", execSQL); err != nil {
			return nil, fmt.Errorf("postgres dev: %s: %w", loc, err)
		}
		if _, err := tx.Exec(ctx, execSQL); err != nil {
			return nil, fmt.Errorf("postgres dev: %s: %w", loc, err)
		}
		if txSt := conn.PgConn().TxStatus(); txSt != 'T' {
			return nil, fmt.Errorf("postgres dev: %s: unexpected transaction status %q after statement; aborting to protect dev DB", loc, string(txSt))
		}
	}

	// Inspect the uncommitted transaction state on the SAME connection (conn == auxConn).
	realm, err := tempSess.InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		return nil, fmt.Errorf("postgres dev: inspect evaluated schema: %w", err)
	}
	return realm, nil
}
