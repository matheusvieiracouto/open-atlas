package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	msqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"stratum/pkg/schema"
)

// EvalSQLSandboxed executes sqlChunks against a SQLite database (either :memory: or a
// validated empty dev file) inside a rolled-back transaction guarded by SQLite's native
// connection authorizer and SQLITE_LIMIT_ATTACHED=0.
//
// Engine-level guarantees:
//   - ATTACH, DETACH, load_extension, and transaction-control (COMMIT/ROLLBACK/END) are
//     denied by SQLite's authorizer callback.
//   - Because user SQL runs inside an open transaction it cannot commit or exit, VACUUM
//     and VACUUM INTO are rejected by SQLite itself ("cannot VACUUM from within a transaction").
//   - Schema inspection runs on the same connection inside the transaction, and the
//     transaction is always rolled back before closing so an existing empty dev database
//     ends with zero objects, exactly as it started.
//
// LabeledStmt pairs a SQL statement with its source migration filename and 1-based index.
type LabeledStmt struct {
	File   string
	Index  int
	SQL    string
	TxMode string // e.g. "none" when file declared -- atlas:txmode none
}

func EvalSQLSandboxed(ctx context.Context, dsn string, sqlChunks []string) (*schema.Realm, error) {
	stmts := make([]LabeledStmt, 0, len(sqlChunks))
	for i, chunk := range sqlChunks {
		stmts = append(stmts, LabeledStmt{Index: i + 1, SQL: chunk})
	}
	return EvalSQLStatementsSandboxed(ctx, dsn, stmts)
}

// EvalSQLStatementsSandboxed executes labeled SQL statements inside a single rolled-back
// SQLite transaction guarded by a connection-level authorizer, returning <file>:<stmt_index>
// errors on failure.
func EvalSQLStatementsSandboxed(ctx context.Context, dsn string, stmts []LabeledStmt) (*schema.Realm, error) {
	filePath, isMemory, err := parseSQLiteDSN(dsn)
	if err != nil {
		return nil, err
	}
	openDSN := filePath
	if isMemory {
		openDSN = fmt.Sprintf("file:stratum_sandbox_%d?mode=memory&cache=private", memCounter.Add(1))
	}

	db, err := sql.Open("sqlite", openDSN)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open sandbox dev db: %w", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("sqlite: acquire sandbox conn: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout = 5000"); err != nil {
		return nil, fmt.Errorf("sqlite: sandbox busy_timeout: %w", err)
	}
	if _, err := msqlite.Limit(conn, int(sqlite3.SQLITE_LIMIT_ATTACHED), 0); err != nil {
		return nil, fmt.Errorf("sqlite: sandbox SQLITE_LIMIT_ATTACHED: %w", err)
	}

	hasTxModeNone := false
	for _, st := range stmts {
		if strings.EqualFold(st.TxMode, "none") {
			hasTxModeNone = true
			break
		}
	}
	// On ephemeral :memory: DBs with -- atlas:txmode none migrations, run outside an outer
	// transaction so PRAGMA foreign_keys = OFF/ON and intentional manual tx blocks work faithfully
	// while still denying ATTACH, DETACH, load_extension, and writable_schema.
	// On file-backed dev DBs, always wrap in a rolled-back transaction and deny AuthTransaction.
	allowTxNone := hasTxModeNone && isMemory
	if !allowTxNone {
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return nil, fmt.Errorf("sqlite: sandbox begin transaction: %w", err)
		}
		defer func() {
			// Remove authorizer before issuing our own ROLLBACK so cleanup always succeeds.
			_ = conn.Raw(func(driverConn any) error {
				if reg, ok := driverConn.(msqlite.AuthorizerRegisterer); ok {
					return reg.RegisterAuthorizer(nil)
				}
				return nil
			})
			rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer rbCancel()
			_, _ = conn.ExecContext(rbCtx, "ROLLBACK")
		}()
	}

	err = conn.Raw(func(driverConn any) error {
		reg, ok := driverConn.(msqlite.AuthorizerRegisterer)
		if !ok {
			return fmt.Errorf("sqlite: driver connection does not support AuthorizerRegisterer")
		}
		return reg.RegisterAuthorizer(func(action msqlite.AuthorizerActionCode, arg1, arg2, databaseName, triggerOrView string) msqlite.AuthorizerReturnCode {
			switch action {
			case msqlite.AuthAttach, msqlite.AuthDetach:
				return msqlite.AuthorizerDeny
			case msqlite.AuthTransaction:
				if !allowTxNone {
					return msqlite.AuthorizerDeny
				}
			case msqlite.AuthFunction:
				if strings.EqualFold(arg2, "load_extension") || strings.EqualFold(arg1, "load_extension") {
					return msqlite.AuthorizerDeny
				}
			case msqlite.AuthPragma:
				if strings.EqualFold(arg1, "writable_schema") {
					return msqlite.AuthorizerDeny
				}
			}
			return msqlite.AuthorizerOK
		})
	})
	if err != nil {
		return nil, fmt.Errorf("sqlite: install sandbox authorizer: %w", err)
	}

	for _, st := range stmts {
		if strings.TrimSpace(st.SQL) == "" {
			continue
		}
		if _, err := conn.ExecContext(ctx, st.SQL); err != nil {
			if st.File != "" {
				return nil, fmt.Errorf("%s:%d: %w", st.File, st.Index, err)
			}
			return nil, fmt.Errorf("sqlite: sandbox exec: %w", err)
		}
	}

	sc, err := inspectSchemaOnConn(ctx, conn, "main")
	if err != nil {
		return nil, err
	}
	return &schema.Realm{
		Schemas:            []*schema.Schema{sc},
		UnsupportedObjects: sc.UnsupportedObjects,
	}, nil
}
