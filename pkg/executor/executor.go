// Package executor implements safe, DB-only resumable migration execution
// with Atlas CE compatible h1: cumulative partial hashes (G1.3 Items 6 & 7).
package executor

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"stratum/pkg/provider"
	"stratum/pkg/sqlcheck"
)

const (
	// StateInProgress marks a non-transactional statement currently executing.
	// On crash recovery or unknown-outcome failure it MUST NEVER be cleared or
	// blindly re-executed without strict catalog proof.
	StateInProgress = "stratum:in_progress"
)

// ProveAppliedFunc inspects the live database catalog and returns true ONLY if
// it can prove that stmt already took effect with its full definition.
// It is ONLY called for statements allowed by CanProveStatement.
type ProveAppliedFunc func(ctx context.Context, stmt string) (bool, error)

// StatementHasher computes Atlas CE compatible cumulative partial_hashes using a single
// running sha256.New() over consecutive statement texts (G1.3 Item 7).
type StatementHasher struct {
	h hash.Hash
}

// NewStatementHasher creates a new running SHA-256 hasher matching ariga/atlas sql/migrate.
func NewStatementHasher() *StatementHasher {
	return &StatementHasher{h: sha256.New()}
}

// Next feeds stmt into the running SHA-256 state and returns "h1:" + base64(sum).
// sha256.Sum(nil) does not alter the underlying hash state.
func (s *StatementHasher) Next(stmt string) string {
	_, _ = s.h.Write([]byte(stmt))
	return "h1:" + base64.StdEncoding.EncodeToString(s.h.Sum(nil))
}

// HashStatements returns the full slice of Atlas CE cumulative partial_hashes for stmts.
func HashStatements(stmts []string) []string {
	sh := NewStatementHasher()
	out := make([]string, len(stmts))
	for i, st := range stmts {
		out[i] = sh.Next(st)
	}
	return out
}

// HashStatement computes the h1:<base64> SHA-256 digest of a single statement (when prev=="").
func HashStatement(prev, stmt string) string {
	h := sha256.New()
	if prev != "" {
		_, _ = h.Write([]byte(prev))
	}
	_, _ = h.Write([]byte(stmt))
	return "h1:" + base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// isDefiniteDBReject returns true ONLY when the database server/engine explicitly
// reported a SQL-level rejection confirming the statement did NOT commit.
// Network drops (io.ErrUnexpectedEOF), timeouts, cancellations, and unknown errors
// return false so stratum:in_progress stays intact (G1.3 Item 6).
func isDefiniteDBReject(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, provider.ErrDefiniteDBReject) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return true
	}
	// modernc.org/sqlite *sqlite.Error implements Code() int.
	// Accept ONLY definite SQL-level rejection primary result codes.
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		primary := coded.Code() & 0xff
		switch primary {
		case 1, // SQLITE_ERROR (syntax/no such table/etc.)
			8,  // SQLITE_READONLY
			19, // SQLITE_CONSTRAINT
			20, // SQLITE_MISMATCH
			21, // SQLITE_MISUSE
			23, // SQLITE_AUTH
			25: // SQLITE_RANGE
			return true
		}
	}
	return false
}

// scanStatementShape extracts non-comment, non-string uppercase SQL words and flags
// whether the input contains more than one statement (an unquoted ';' followed by more tokens)
// using the single canonical tokenizer in pkg/sqlcheck (Parte A7).
func scanStatementShape(stmt string) (words []string, multiStmt bool) {
	toks, err := sqlcheck.Tokenize("", stmt)
	if err != nil {
		// Unparseable / unclosed token: treat conservatively as multi-statement / unprovable.
		return nil, true
	}
	seenSemi := false
	for _, tok := range toks {
		if seenSemi {
			return words, true
		}
		if tok.Kind == sqlcheck.TokPunct && tok.Val == ";" {
			seenSemi = true
			continue
		}
		if tok.Kind == sqlcheck.TokString && tok.IsDollarStr {
			// Conservative: treat any dollar-quoted block as non-provable.
			return []string{"DOLLAR_QUOTE"}, false
		}
		if tok.Kind == sqlcheck.TokWord {
			words = append(words, strings.ToUpper(tok.Val))
		}
	}
	return words, false
}

// CanProveStatement implements a strict allowlist (G1.3 Item 6) of single DDL statements
// whose effect can be verified from the database catalog after an ambiguous crash:
//   - CREATE [TEMP|TEMPORARY] TABLE ... (WITHOUT AS SELECT / CTAS)
//   - CREATE [UNIQUE] INDEX ...
//   - CREATE [TEMP|TEMPORARY] VIEW ... (without modifying CTE)
//
// Everything else (multi-statement batches, INSERT/UPDATE/DELETE/MERGE/REPLACE, WITH,
// CREATE TABLE AS, CALL, DO, COPY, TRUNCATE, SELECT/setval, ALTER, DROP, GRANT, etc.)
// returns false and ALWAYS stops with ErrAmbiguousStep.
func CanProveStatement(stmt string) bool {
	words, multi := scanStatementShape(stmt)
	if multi || len(words) < 3 {
		return false
	}
	if words[0] != "CREATE" {
		return false
	}
	idx := 1
	if words[idx] == "TEMP" || words[idx] == "TEMPORARY" {
		idx++
		if idx >= len(words) {
			return false
		}
	}
	switch words[idx] {
	case "TABLE":
		// Reject CREATE TABLE ... AS SELECT / CTAS (has data side effects)
		for _, w := range words[idx+1:] {
			if w == "SELECT" || w == "WITH" || w == "VALUES" || w == "CALL" || w == "DO" {
				return false
			}
		}
		return true
	case "UNIQUE":
		if !(idx+1 < len(words) && words[idx+1] == "INDEX") {
			return false
		}
		for _, w := range words[idx+2:] {
			if w == "CONCURRENTLY" {
				return false
			}
		}
		return true
	case "INDEX":
		for _, w := range words[idx+1:] {
			if w == "CONCURRENTLY" {
				return false
			}
		}
		return true
	case "VIEW":
		for _, w := range words[idx+1:] {
			switch w {
			case "INSERT", "UPDATE", "DELETE", "MERGE", "CALL", "DO", "COPY", "TRUNCATE":
				return false
			}
		}
		return true
	default:
		return false
	}
}

// IsDML returns true when stmt is NOT in the strict catalog-provable DDL allowlist.
func IsDML(stmt string) bool {
	return !CanProveStatement(stmt)
}

// ApplyAtomicWithCheckpoint executes all statements AND records the revision checkpoint
// inside a single atomic transaction (default for transactional DDL — G1.3 Item 6).
func ApplyAtomicWithCheckpoint(
	ctx context.Context,
	sess provider.Session,
	version, desc, fileHash string,
	stmts []string,
) error {
	// Parte A3 (Layer 1): reject any transaction-control statement BEFORE executing anything.
	dialect := ""
	if id, err := sess.Identity(ctx); err == nil {
		dialect = id.Dialect
	}
	for i, stmt := range stmts {
		if err := sqlcheck.CheckNoTxControl(dialect, stmt); err != nil {
			return fmt.Errorf("atomic migration %s statement %d rejected: %w", version, i+1, err)
		}
	}

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		return err
	}
	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		return err
	}
	if done, err := checkAtomicRevisionState(revs, version, len(stmts), fileHash); err != nil {
		return err
	} else if done {
		return nil
	}

	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	// Revisions table was already ensured above (EnsureTable(ctx, nil)); no redundant DDL inside tx.
	// Parte A6: re-read revisions INSIDE the transaction (with write lock held) so
	// concurrent writers cannot execute the same version twice.
	txRevs, err := rs.ListRevisionsTx(ctx, tx)
	if err != nil {
		return err
	}
	if done, err := checkAtomicRevisionState(txRevs, version, len(stmts), fileHash); err != nil {
		return err
	} else if done {
		return nil
	}
	t0 := time.Now()
	for _, stmt := range stmts {
		if err := tx.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	// Parte A3 (Layer 2): confirm we are still inside the exact same transaction before recording the revision.
	if err := tx.VerifySameTx(ctx); err != nil {
		committed = true // prevent rollback of an unknown/foreign tx state; discard conn instead
		_ = sess.Executor().DiscardMigrationConn()
		return err
	}
	if err := rs.RecordApplied(ctx, tx, provider.Revision{
		Version:         version,
		Description:     desc,
		Type:            provider.RevisionTypeExecute,
		Applied:         len(stmts),
		Total:           len(stmts),
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: time.Since(t0).Nanoseconds(),
		Hash:            strings.TrimPrefix(fileHash, "h1:"),
		OperatorVersion: "stratum-g1.3",
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		if errors.Is(err, provider.ErrAmbiguousStep) {
			committed = true
			_ = sess.Executor().DiscardMigrationConn()
			return err
		}
		if !isDefiniteDBReject(err) {
			committed = true
			_ = sess.Executor().DiscardMigrationConn()
			return fmt.Errorf("%w: commit outcome unknown: %v", provider.ErrAmbiguousStep, err)
		}
		return err
	}
	committed = true
	return nil
}

// ApplyNonTxWithResume executes non-transactional statements sequentially,
// recording DB-only checkpoints before and after every statement.
// Rules (G1.3 Item 6):
//   - For truly non-transactional statements (NeedsNonTx=true), keeps stratum:in_progress intact on any ExecNonTx error (fail-closed) and returns ErrAmbiguousStep.
//   - Never ignores RecordFailure errors (returns errors.Join).
//   - On recovery of stratum:in_progress, ONLY allows catalog proof for statements in CanProveStatement.
func ApplyNonTxWithResume(
	ctx context.Context,
	sess provider.Session,
	version, desc string,
	stmts []string,
	prove ProveAppliedFunc,
) error {
	return ApplyNonTxWithResumeHash(ctx, sess, version, desc, "", stmts, prove)
}

// NonTxQueryRower is an optional capability on provider.Executor for read-only
// non-transactional queries (avoids BeginAtomic + QueryRow + Rollback = 3 RTTs).
type NonTxQueryRower interface {
	QueryRowNonTx(ctx context.Context, query string, args ...any) provider.RowScanner
}

// RevisionGetterTx is an optional capability on provider.RevisionStore for single-version
// transactional lookups instead of scanning all revisions on every step.
type RevisionGetterTx interface {
	GetRevisionTx(ctx context.Context, tx provider.TxHandle, version string) (*provider.Revision, error)
}

func queryRowReadOnly(ctx context.Context, sess provider.Session, q string, args ...any) (provider.RowScanner, func(), error) {
	if qr, ok := sess.Executor().(NonTxQueryRower); ok {
		return qr.QueryRowNonTx(ctx, q, args...), func() {}, nil
	}
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		return nil, nil, err
	}
	return tx.QueryRow(ctx, q, args...), func() { _ = tx.Rollback(ctx) }, nil
}

// verifyPGConcurrentIndex checks pg_index.indisvalid after CREATE [UNIQUE] INDEX CONCURRENTLY (Parte A4).
func verifyPGConcurrentIndex(ctx context.Context, sess provider.Session, idxSchema, idxName string) (exists bool, valid bool, def string, err error) {
	q := `
		SELECT i.indisvalid, pg_get_indexdef(i.indexrelid)
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = $1 AND ($2 = '' OR n.nspname = $2)
		ORDER BY (n.nspname = current_schema()) DESC
		LIMIT 1`
	row, done, err := queryRowReadOnly(ctx, sess, q, idxName, idxSchema)
	if err != nil {
		return false, false, "", err
	}
	defer done()
	scanErr := row.Scan(&valid, &def)
	if scanErr != nil {
		if strings.Contains(strings.ToLower(scanErr.Error()), "no rows") {
			return false, false, "", nil
		}
		return false, false, "", scanErr
	}
	return true, valid, def, nil
}

// verifyPGInvalidIndexOnTable finds any INVALID index on a table when CREATE INDEX CONCURRENTLY omitted an index name.
func verifyPGInvalidIndexOnTable(ctx context.Context, sess provider.Session, tblSchema, tblName string) (found bool, idxName string, def string, err error) {
	q := `
		SELECT c.relname, pg_get_indexdef(i.indexrelid)
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_class t ON t.oid = i.indrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE NOT i.indisvalid
		  AND t.relname = $1
		  AND ($2 = '' OR n.nspname = $2)
		ORDER BY (n.nspname = current_schema()) DESC, c.oid DESC
		LIMIT 1`
	row, done, err := queryRowReadOnly(ctx, sess, q, tblName, tblSchema)
	if err != nil {
		return false, "", "", err
	}
	defer done()
	scanErr := row.Scan(&idxName, &def)
	if scanErr != nil {
		if strings.Contains(strings.ToLower(scanErr.Error()), "no rows") {
			return false, "", "", nil
		}
		return false, "", "", scanErr
	}
	return true, idxName, def, nil
}

// ApplyNonTxWithResumeHash is like ApplyNonTxWithResume and also records the migration file hash.
func ApplyNonTxWithResumeHash(
	ctx context.Context,
	sess provider.Session,
	version, desc, fileHash string,
	stmts []string,
	prove ProveAppliedFunc,
) error {
	// Parte A4: classify and validate all statements BEFORE executing anything.
	dialect := ""
	if id, err := sess.Identity(ctx); err == nil {
		dialect = id.Dialect
	}
	classes := make([]sqlcheck.NonTxClassification, len(stmts))
	for i, stmt := range stmts {
		if err := sqlcheck.CheckSingleStatement(dialect, stmt); err != nil {
			return fmt.Errorf("migration %s statement %d rejected: %w", version, i+1, err)
		}
		cls := sqlcheck.ClassifyNonTxStatement(dialect, stmt)
		classes[i] = cls
		if !cls.NeedsNonTx {
			if err := sqlcheck.CheckNoTxControl(dialect, stmt); err != nil {
				return fmt.Errorf("migration %s statement %d rejected: %w", version, i+1, err)
			}
		}
	}

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		return err
	}
	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		return err
	}

	normFileHash := strings.TrimPrefix(fileHash, "h1:")
	startIdx := 0
	hasher := NewStatementHasher()
	// Parte A5: Atlas CE Pending semantics — a baseline revision covers all versions <= baseline.
	for _, r := range revs {
		if r.Type == provider.RevisionTypeBaseline && r.Version >= version {
			if r.Error != "" {
				return fmt.Errorf("%w: baseline version %s has unresolved error %q; verify manually before continuing",
					provider.ErrAmbiguousStep, r.Version, r.Error)
			}
			return nil
		}
	}
	for _, r := range revs {
		if r.Version != version {
			continue
		}
		// Types 4 (Resolved) and 6 (Execute|Resolved) via `atlas migrate set` are complete.
		if (r.Type & provider.RevisionTypeResolved) != 0 {
			return nil
		}
		// Parte A5 + Audit: NEVER ignore unresolved error (including stratum:in_progress) when applied >= len(stmts)!
		if r.Error != "" && r.Applied >= len(stmts) {
			return fmt.Errorf("%w: version %s has unresolved error %q (applied=%d, stmts=%d); verify manually before continuing",
				provider.ErrAmbiguousStep, version, r.Error, r.Applied, len(stmts))
		}
		if r.Applied == len(stmts) && r.Error == "" {
			if r.Total != len(stmts) {
				return fmt.Errorf("%w: version %s completed with total=%d, want %d",
					provider.ErrAmbiguousStep, version, r.Total, len(stmts))
			}
			if normFileHash != "" && r.Hash != "" && strings.TrimPrefix(r.Hash, "h1:") != normFileHash {
				return fmt.Errorf("%w: version %s final hash mismatch (got %s, want %s)",
					provider.ErrAmbiguousStep, version, r.Hash, normFileHash)
			}
			return nil
		}
		if r.Applied > len(stmts) || len(r.PartialHashes) != r.Applied {
			return fmt.Errorf("%w: corrupt revision state for version %s (applied=%d, partial_hashes=%d, total=%d)",
				provider.ErrAmbiguousStep, version, r.Applied, len(r.PartialHashes), len(stmts))
		}
		// Verify Atlas CE running SHA-256 partial_hashes prefix integrity.
		for i := 0; i < r.Applied; i++ {
			want := hasher.Next(stmts[i])
			if r.PartialHashes[i] != want {
				return fmt.Errorf("%w: version %s statement %d hash mismatch (got %s, want %s)",
					provider.ErrAmbiguousStep, version, i+1, r.PartialHashes[i], want)
			}
		}
		startIdx = r.Applied

		// If previous run crashed or lost connection with stratum:in_progress, NEVER re-execute blindly!
		if r.Error == StateInProgress {
			pendingStmt := stmts[startIdx]
			if !CanProveStatement(pendingStmt) {
				return fmt.Errorf("%w: version=%s step=%d stmt=%q (statement is not in the catalog-provable DDL allowlist; verify manually before continuing)",
					provider.ErrAmbiguousStep, version, startIdx+1, pendingStmt)
			}
			if prove == nil {
				return fmt.Errorf("%w: version=%s step=%d stmt=%q (no catalog proof available; verify manually before continuing)",
					provider.ErrAmbiguousStep, version, startIdx+1, pendingStmt)
			}
			ok, perr := prove(ctx, pendingStmt)
			if perr != nil {
				return fmt.Errorf("%w: version=%s step=%d catalog proof failed: %v", provider.ErrAmbiguousStep, version, startIdx+1, perr)
			}
			if !ok {
				return fmt.Errorf("%w: version=%s step=%d stmt=%q (effect not proven in catalog; verify manually before continuing)",
					provider.ErrAmbiguousStep, version, startIdx+1, pendingStmt)
			}
			// Effect proven in catalog: advance checkpoint without re-executing!
			stepHash := hasher.Next(pendingStmt)
			if err := rs.RecordStepApplied(ctx, version, startIdx+1, stepHash, 0); err != nil {
				return err
			}
			startIdx++
		}
		break
	}

	for i := startIdx; i < len(stmts); i++ {
		stmt := stmts[i]
		cls := classes[i]
		t0 := time.Now()

		// Parte A4: any statement that accepts transactions runs in its own atomic tx
		// together with its checkpoint, so failures roll back all partial writes cleanly.
		if !cls.NeedsNonTx {
			tx, err := sess.Executor().BeginAtomic(ctx)
			if err != nil {
				return err
			}
			// Re-verify revision state inside the atomic transaction to prevent TOCTOU double-apply.
			alreadyApplied := false
			alreadyComplete := false
			if getter, ok := rs.(RevisionGetterTx); ok {
				r, getErr := getter.GetRevisionTx(ctx, tx, version)
				if getErr != nil {
					_ = tx.Rollback(ctx)
					return fmt.Errorf("executor: verify revision in tx before step %d: %w", i+1, getErr)
				}
				if r != nil {
					if r.Applied >= len(stmts) && r.Error == "" {
						alreadyComplete = true
					} else if r.Applied > i {
						alreadyApplied = true
					}
				}
			} else {
				txRevs, listErr := rs.ListRevisionsTx(ctx, tx)
				if listErr != nil {
					_ = tx.Rollback(ctx)
					return fmt.Errorf("executor: verify revisions in tx before step %d: %w", i+1, listErr)
				}
				for _, r := range txRevs {
					if r.Version != version {
						continue
					}
					if r.Applied >= len(stmts) && r.Error == "" {
						alreadyComplete = true
					} else if r.Applied > i {
						alreadyApplied = true
					}
					break
				}
			}
			if alreadyComplete {
				_ = tx.Rollback(ctx)
				return nil
			}
			if alreadyApplied {
				_ = tx.Rollback(ctx)
				_ = hasher.Next(stmt)
				continue
			}
			if err := tx.Exec(ctx, stmt); err != nil {
				_ = tx.Rollback(ctx)
				if i > 0 {
					if recErr := rs.RecordFailure(ctx, provider.Revision{
						Version:         version,
						Error:           err.Error(),
						ErrorStmt:       stmt,
						ExecutionTimeNS: time.Since(t0).Nanoseconds(),
					}); recErr != nil {
						return fmt.Errorf("executor: step %d failed (%v) and RecordFailure failed: %w", i+1, err, recErr)
					}
				}
				return err
			}
			if err := tx.VerifySameTx(ctx); err != nil {
				_ = sess.Executor().DiscardMigrationConn()
				return err
			}
			stepHash := hasher.Next(stmt)
			if err := rs.RecordStepAppliedTx(ctx, tx, provider.Revision{
				Version:         version,
				Description:     desc,
				Type:            provider.RevisionTypeExecute,
				Applied:         i + 1,
				Total:           len(stmts),
				ExecutedAt:      time.Now().UTC(),
				ExecutionTimeNS: time.Since(t0).Nanoseconds(),
				Hash:            normFileHash,
				OperatorVersion: "stratum-g1.3",
			}, stepHash); err != nil {
				_ = tx.Rollback(ctx)
				return err
			}
			if err := tx.Commit(ctx); err != nil {
				if errors.Is(err, provider.ErrAmbiguousStep) {
					_ = sess.Executor().DiscardMigrationConn()
					return err
				}
				if !isDefiniteDBReject(err) {
					_ = sess.Executor().DiscardMigrationConn()
					return fmt.Errorf("%w: commit outcome unknown at version=%s step=%d: %v",
						provider.ErrAmbiguousStep, version, i+1, err)
				}
				_ = tx.Rollback(ctx)
				return err
			}
			continue
		}

		// Truly non-transactional statement (CONCURRENTLY, VACUUM, CALL, DO, PRAGMA, etc.):
		// record stratum:in_progress before executing and NEVER clear it on errors that
		// could have left partial effects (such as INVALID concurrent index or CALL/DO commits).
		if err := rs.RecordInProgress(ctx, provider.Revision{
			Version:         version,
			Description:     desc,
			Type:            provider.RevisionTypeExecute,
			Applied:         i,
			Total:           len(stmts),
			ExecutedAt:      time.Now().UTC(),
			ErrorStmt:       stmt,
			Hash:            normFileHash,
			OperatorVersion: "stratum-g1.3",
		}); err != nil {
			return err
		}
		if err := sess.Executor().ExecNonTx(ctx, stmt); err != nil {
			if cls.IsCreateIdxConc && dialect == "postgres" {
				if cls.IndexName != "" {
					exists, valid, idxDef, qErr := verifyPGConcurrentIndex(ctx, sess, cls.IndexSchema, cls.IndexName)
					if qErr == nil && exists && !valid {
						qualName := cls.IndexName
						if cls.IndexSchema != "" {
							qualName = cls.IndexSchema + "." + cls.IndexName
						}
						return fmt.Errorf("%w: version=%s step=%d concurrent index %q was left INVALID (%s) after error (%v); fix by running: DROP INDEX CONCURRENTLY %s; then retry",
							provider.ErrAmbiguousStep, version, i+1, qualName, idxDef, err, qualName)
					}
				} else if cls.TargetTable != "" {
					found, invName, idxDef, qErr := verifyPGInvalidIndexOnTable(ctx, sess, cls.IndexSchema, cls.TargetTable)
					if qErr == nil && found {
						qualName := invName
						if cls.IndexSchema != "" {
							qualName = cls.IndexSchema + "." + invName
						}
						return fmt.Errorf("%w: version=%s step=%d unnamed concurrent index %q was left INVALID (%s) after error (%v); fix by running: DROP INDEX CONCURRENTLY %s; then retry",
							provider.ErrAmbiguousStep, version, i+1, qualName, idxDef, err, qualName)
					}
				}
			}
			return fmt.Errorf("%w: version=%s step=%d non-transactional statement failed and may have left partial effects (keeping %s): %v",
				provider.ErrAmbiguousStep, version, i+1, StateInProgress, err)
		}
		// Parte A4: after every CREATE INDEX CONCURRENTLY, verify indisvalid + definition in pg_index.
		if cls.IsCreateIdxConc && dialect == "postgres" && cls.IndexName != "" {
			exists, valid, idxDef, qErr := verifyPGConcurrentIndex(ctx, sess, cls.IndexSchema, cls.IndexName)
			if qErr != nil {
				return fmt.Errorf("%w: version=%s step=%d failed to verify concurrent index %q validity: %v",
					provider.ErrAmbiguousStep, version, i+1, cls.IndexName, qErr)
			}
			if !exists || !valid {
				qualName := cls.IndexName
				if cls.IndexSchema != "" {
					qualName = cls.IndexSchema + "." + cls.IndexName
				}
				return fmt.Errorf("%w: version=%s step=%d concurrent index %q is invalid or missing (exists=%v valid=%v def=%s); fix by running: DROP INDEX CONCURRENTLY %s; then retry",
					provider.ErrAmbiguousStep, version, i+1, qualName, exists, valid, idxDef, qualName)
			}
		} else if cls.IsCreateIdxConc && dialect == "postgres" && cls.TargetTable != "" {
			found, invName, idxDef, qErr := verifyPGInvalidIndexOnTable(ctx, sess, cls.IndexSchema, cls.TargetTable)
			if qErr != nil {
				return fmt.Errorf("%w: version=%s step=%d failed to verify unnamed concurrent index on %q: %v",
					provider.ErrAmbiguousStep, version, i+1, cls.TargetTable, qErr)
			}
			if found {
				qualName := invName
				if cls.IndexSchema != "" {
					qualName = cls.IndexSchema + "." + invName
				}
				return fmt.Errorf("%w: version=%s step=%d unnamed concurrent index %q is invalid (def=%s); fix by running: DROP INDEX CONCURRENTLY %s; then retry",
					provider.ErrAmbiguousStep, version, i+1, qualName, idxDef, qualName)
			}
		}
		stepHash := hasher.Next(stmt)
		if err := rs.RecordStepApplied(ctx, version, i+1, stepHash, time.Since(t0).Nanoseconds()); err != nil {
			return err
		}
	}
	return nil
}

// checkAtomicRevisionState checks whether version is already cleanly applied/baselined/resolved,
// or fails closed on stuck/partial/mismatched state.
func checkAtomicRevisionState(revs []provider.Revision, version string, stmtCount int, fileHash string) (bool, error) {
	// Parte A5: Atlas CE Pending semantics — a baseline revision covers all versions <= baseline.
	for _, r := range revs {
		if r.Type == provider.RevisionTypeBaseline && r.Version >= version {
			if r.Error != "" {
				return false, fmt.Errorf("%w: baseline version %s has unresolved error %q; verify manually before continuing",
					provider.ErrAmbiguousStep, r.Version, r.Error)
			}
			return true, nil
		}
	}
	for _, r := range revs {
		if r.Version != version {
			continue
		}
		if (r.Type & provider.RevisionTypeResolved) != 0 {
			return true, nil
		}
		if r.Error == StateInProgress {
			return false, fmt.Errorf("%w: version %s is stuck in %s (applied=%d); verify manually before continuing",
				provider.ErrAmbiguousStep, version, StateInProgress, r.Applied)
		}
		if r.Applied == stmtCount && r.Error == "" {
			if r.Total != stmtCount {
				return false, fmt.Errorf("%w: version %s completed with total=%d, want %d",
					provider.ErrAmbiguousStep, version, r.Total, stmtCount)
			}
			normFileHash := strings.TrimPrefix(fileHash, "h1:")
			if normFileHash != "" && r.Hash != "" && strings.TrimPrefix(r.Hash, "h1:") != normFileHash {
				return false, fmt.Errorf("%w: version %s hash mismatch (got %s, want %s)",
					provider.ErrAmbiguousStep, version, r.Hash, fileHash)
			}
			return true, nil
		}
		return false, fmt.Errorf("%w: version %s has non-clean state (type=%d, applied=%d, error=%q); cannot apply atomically",
			provider.ErrAmbiguousStep, version, r.Type, r.Applied, r.Error)
	}
	return false, nil
}
