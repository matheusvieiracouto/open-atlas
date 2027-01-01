// Package d1 implements the Cloudflare D1 provider over Cloudflare REST API v4
// with static limit validation, bidirectional FK cascade rebuild protection,
// Wrangler coexistence, and Time Travel bookmark auditing (Gate G10).
package d1

import (
	"errors"
	"fmt"
	"time"

	"stratum/pkg/provider"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

const (
	// Cloudflare D1 documented platform limits (D1-03).
	MaxStatementBytes = 100 * 1024 // 100 KB per SQL statement / batch payload
	MaxColumnsPerTbl  = 100        // 100 columns per table
	MaxBindParams     = 100        // 100 bound parameters per query
	MaxQueryTimeout   = 30 * time.Second
)

// ErrLimitExceeded is returned locally before any HTTP call when a D1 platform limit is exceeded (D1-03).
var ErrLimitExceeded = errors.New("stratum: d1 platform limit exceeded")

// CheckNoInteractiveTx rejects interactive SQL transaction control statements
// (BEGIN, COMMIT, END, ROLLBACK, SAVEPOINT, RELEASE) because Cloudflare D1 REST API
// does not support interactive SQL transactions (D1-90).
func CheckNoInteractiveTx(stmt string) error {
	if err := sqlcheck.CheckNoTxControl("sqlite", stmt); err != nil {
		return fmt.Errorf("%w: Cloudflare D1 não suporta transações interativas SQL (BEGIN/COMMIT/ROLLBACK/SAVEPOINT — D1-90); use batch atômico: %v", provider.ErrManualTxForbidden, err)
	}
	return nil
}

// ValidateStatementLimits checks D1-03 static limits (<= 100 KB SQL, <= 100 params)
// and D1-90 (no interactive transactions) BEFORE any HTTP call to Cloudflare.
func ValidateStatementLimits(sqlStmt string, paramCount int) error {
	if err := CheckNoInteractiveTx(sqlStmt); err != nil {
		return err
	}
	if len(sqlStmt) > MaxStatementBytes {
		return fmt.Errorf("%w: SQL statement size %d bytes exceeds Cloudflare D1 limit of %d bytes (100 KB)", ErrLimitExceeded, len(sqlStmt), MaxStatementBytes)
	}
	if paramCount > MaxBindParams {
		return fmt.Errorf("%w: bind parameter count %d exceeds Cloudflare D1 limit of %d", ErrLimitExceeded, paramCount, MaxBindParams)
	}
	return nil
}

// ValidateTimeout rejects an explicit query/statement timeout exceeding Cloudflare D1's 30s limit (D1-03).
func ValidateTimeout(d time.Duration) error {
	if d > MaxQueryTimeout {
		return fmt.Errorf("%w: statement timeout %s exceeds Cloudflare D1 limit of %s", ErrLimitExceeded, d, MaxQueryTimeout)
	}
	return nil
}

// ValidateTableLimits checks that a table does not exceed Cloudflare D1's 100-column limit (D1-03).
func ValidateTableLimits(t *schema.Table) error {
	if t == nil {
		return nil
	}
	if len(t.Columns) > MaxColumnsPerTbl {
		return fmt.Errorf("%w: table %q has %d columns, exceeding Cloudflare D1 limit of %d columns", ErrLimitExceeded, t.Name, len(t.Columns), MaxColumnsPerTbl)
	}
	return nil
}
