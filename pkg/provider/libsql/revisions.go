package libsql

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"stratum/pkg/provider"
)

const createRevisionsSQL = `
CREATE TABLE IF NOT EXISTS atlas_schema_revisions (
	version TEXT NOT NULL PRIMARY KEY,
	description TEXT NOT NULL,
	type INTEGER NOT NULL DEFAULT 2,
	applied INTEGER NOT NULL DEFAULT 0,
	total INTEGER NOT NULL DEFAULT 0,
	executed_at DATETIME NOT NULL,
	execution_time INTEGER NOT NULL,
	error TEXT NULL,
	error_stmt TEXT NULL,
	hash TEXT NOT NULL,
	partial_hashes JSON NULL,
	operator_version TEXT NOT NULL
);`

func (s *session) EnsureTable(ctx context.Context, tx provider.TxHandle) error {
	if err := s.beginWriteOp(); err != nil {
		return err
	}
	defer s.endOp()
	if tx != nil {
		return tx.Exec(ctx, createRevisionsSQL)
	}
	_, err := s.transport.Execute(ctx, createRevisionsSQL)
	return err
}

func (s *session) ListRevisions(ctx context.Context) ([]provider.Revision, error) {
	if err := s.beginOp(); err != nil {
		return nil, err
	}
	defer s.endOp()
	res, err := s.transport.Execute(ctx, `
		SELECT version, description, type, applied, total, executed_at, execution_time,
		       COALESCE(error, ''), COALESCE(error_stmt, ''), hash, COALESCE(partial_hashes, '[]'), operator_version
		FROM atlas_schema_revisions
		ORDER BY version ASC`)
	if err != nil {
		return nil, err
	}
	return decodeRevisions(res)
}

func (s *session) ListRevisionsTx(ctx context.Context, tx provider.TxHandle) ([]provider.Revision, error) {
	if ltx, ok := tx.(*libsqlTxHandle); ok && ltx.stream != nil {
		if err := s.beginOp(); err != nil {
			return nil, err
		}
		defer s.endOp()
		res, err := ltx.stream.Execute(ctx, `
			SELECT version, description, type, applied, total, executed_at, execution_time,
			       COALESCE(error, ''), COALESCE(error_stmt, ''), hash, COALESCE(partial_hashes, '[]'), operator_version
			FROM atlas_schema_revisions
			ORDER BY version ASC`)
		if err != nil {
			return nil, err
		}
		return decodeRevisions(res)
	}
	return s.ListRevisions(ctx)
}

func decodeRevisions(res *StmtResult) ([]provider.Revision, error) {
	if res == nil {
		return nil, nil
	}
	out := make([]provider.Revision, 0, len(res.Rows))
	for _, row := range res.Rows {
		if len(row) < 12 {
			return nil, fmt.Errorf("libsql: unexpected revision row width %d", len(row))
		}
		var vals [12]any
		for i := 0; i < 12; i++ {
			v, err := row[i].GoValue()
			if err != nil {
				return nil, err
			}
			vals[i] = v
		}
		var rev provider.Revision
		rev.Version, _ = vals[0].(string)
		rev.Description, _ = vals[1].(string)
		rev.Type = int(asInt64(vals[2]))
		rev.Applied = int(asInt64(vals[3]))
		rev.Total = int(asInt64(vals[4]))
		if ts, ok := vals[5].(string); ok && ts != "" {
			parsed, pErr := parseRevisionTime(ts)
			if pErr != nil {
				return nil, fmt.Errorf("libsql: parse executed_at %q for version %q: %w", ts, rev.Version, pErr)
			}
			rev.ExecutedAt = parsed
		}
		rev.ExecutionTimeNS = asInt64(vals[6])
		rev.Error, _ = vals[7].(string)
		rev.ErrorStmt, _ = vals[8].(string)
		rev.Hash, _ = vals[9].(string)
		if ph, ok := vals[10].(string); ok && ph != "" {
			if err := json.Unmarshal([]byte(ph), &rev.PartialHashes); err != nil {
				return nil, fmt.Errorf("libsql: decode partial_hashes for version %q: %w", rev.Version, err)
			}
		}
		rev.OperatorVersion, _ = vals[11].(string)
		out = append(out, rev)
	}
	return out, nil
}

func asInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	default:
		return 0
	}
}

func (s *session) RecordApplied(ctx context.Context, tx provider.TxHandle, rev provider.Revision) error {
	if rev.Type == 0 {
		rev.Type = provider.RevisionTypeExecute
	}
	if rev.ExecutedAt.IsZero() {
		rev.ExecutedAt = time.Now().UTC()
	}
	var phArg any
	if len(rev.PartialHashes) > 0 && rev.Applied < rev.Total {
		phJSON, mErr := json.Marshal(rev.PartialHashes)
		if mErr != nil {
			return fmt.Errorf("libsql: encode partial_hashes for version %q: %w", rev.Version, mErr)
		}
		phArg = string(phJSON)
	}
	q := `
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?)`
	args := []any{
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS,
		rev.Hash, phArg, rev.OperatorVersion,
	}
	if err := s.beginWriteOp(); err != nil {
		return err
	}
	defer s.endOp()
	if tx != nil {
		return tx.Exec(ctx, q, args...)
	}
	_, err := s.transport.Execute(ctx, q, args...)
	return err
}

func (s *session) RecordInProgress(ctx context.Context, rev provider.Revision) error {
	if err := s.beginWriteOp(); err != nil {
		return err
	}
	defer s.endOp()
	if rev.Type == 0 {
		rev.Type = provider.RevisionTypeExecute
	}
	if rev.ExecutedAt.IsZero() {
		rev.ExecutedAt = time.Now().UTC()
	}
	phJSON, mErr := json.Marshal(rev.PartialHashes)
	if mErr != nil {
		return fmt.Errorf("libsql: encode partial_hashes for version %q: %w", rev.Version, mErr)
	}
	_, err := s.transport.Execute(ctx, `
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET
			applied=excluded.applied,
			total=excluded.total,
			executed_at=excluded.executed_at,
			execution_time=excluded.execution_time,
			error=excluded.error,
			error_stmt=excluded.error_stmt,
			partial_hashes=excluded.partial_hashes`,
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS,
		rev.Error, rev.ErrorStmt, rev.Hash, string(phJSON), rev.OperatorVersion,
	)
	return err
}

func (s *session) RecordStepApplied(ctx context.Context, version string, applied int, stmtHash string, elapsedNS int64) error {
	if err := s.beginWriteOp(); err != nil {
		return err
	}
	defer s.endOp()
	res, err := s.transport.Execute(ctx, `
		UPDATE atlas_schema_revisions
		SET applied = ?,
		    execution_time = execution_time + ?,
		    partial_hashes = CASE
		        WHEN ? >= total THEN NULL
		        WHEN ? != '' THEN json_insert(CASE WHEN partial_hashes IS NOT NULL AND json_valid(partial_hashes) AND json_type(partial_hashes) = 'array' THEN partial_hashes ELSE '[]' END, '$[#]', ?)
		        ELSE partial_hashes
		    END,
		    error = CASE WHEN ? >= total THEN NULL ELSE 'stratum:in_progress' END,
		    error_stmt = NULL
		WHERE version = ?`,
		applied, elapsedNS, applied, stmtHash, stmtHash, applied, version,
	)
	if err != nil {
		return err
	}
	if res == nil || res.AffectedRowCount == 0 {
		return fmt.Errorf("libsql: RecordStepApplied updated 0 rows for version %q", version)
	}
	return nil
}

func (s *session) RecordStepAppliedTx(ctx context.Context, tx provider.TxHandle, rev provider.Revision, stmtHash string) error {
	if err := s.beginWriteOp(); err != nil {
		return err
	}
	defer s.endOp()
	if rev.Type == 0 {
		rev.Type = provider.RevisionTypeExecute
	}
	if rev.ExecutedAt.IsZero() {
		rev.ExecutedAt = time.Now().UTC()
	}
	var phVal any
	var errVal any
	if rev.Applied < rev.Total {
		errVal = "stratum:in_progress"
		if stmtHash != "" {
			b, mErr := json.Marshal([]string{stmtHash})
			if mErr != nil {
				return fmt.Errorf("libsql: encode partial_hashes for version %q: %w", rev.Version, mErr)
			}
			phVal = string(b)
		}
	}
	q := `
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET
			applied = excluded.applied,
			total = excluded.total,
			hash = CASE WHEN excluded.hash != '' THEN excluded.hash ELSE atlas_schema_revisions.hash END,
			execution_time = atlas_schema_revisions.execution_time + excluded.execution_time,
			partial_hashes = CASE
				WHEN excluded.applied >= excluded.total THEN NULL
				WHEN ? != '' THEN json_insert(CASE WHEN atlas_schema_revisions.partial_hashes IS NOT NULL AND json_valid(atlas_schema_revisions.partial_hashes) AND json_type(atlas_schema_revisions.partial_hashes) = 'array' THEN atlas_schema_revisions.partial_hashes ELSE '[]' END, '$[#]', ?)
				ELSE atlas_schema_revisions.partial_hashes
			END,
			error = CASE WHEN excluded.applied >= excluded.total THEN NULL ELSE 'stratum:in_progress' END,
			error_stmt = NULL`
	args := []any{
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS, errVal,
		rev.Hash, phVal, rev.OperatorVersion,
		stmtHash, stmtHash,
	}
	if tx != nil {
		return tx.Exec(ctx, q, args...)
	}
	_, err := s.transport.Execute(ctx, q, args...)
	return err
}

func (s *session) RecordFailure(ctx context.Context, rev provider.Revision) error {
	if err := s.beginWriteOp(); err != nil {
		return err
	}
	defer s.endOp()
	if rev.Type == 0 {
		rev.Type = provider.RevisionTypeExecute
	}
	if rev.ExecutedAt.IsZero() {
		rev.ExecutedAt = time.Now().UTC()
	}
	phJSON, mErr := json.Marshal(rev.PartialHashes)
	if mErr != nil {
		return fmt.Errorf("libsql: encode partial_hashes for version %q: %w", rev.Version, mErr)
	}
	_, err := s.transport.Execute(ctx, `
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET
			applied=CASE WHEN excluded.applied > 0 THEN excluded.applied ELSE atlas_schema_revisions.applied END,
			execution_time=atlas_schema_revisions.execution_time + excluded.execution_time,
			error=excluded.error,
			error_stmt=excluded.error_stmt,
			partial_hashes=CASE WHEN excluded.partial_hashes IS NOT NULL AND excluded.partial_hashes != 'null' AND excluded.partial_hashes != '[]' THEN excluded.partial_hashes ELSE atlas_schema_revisions.partial_hashes END`,
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS,
		rev.Error, rev.ErrorStmt, rev.Hash, string(phJSON), rev.OperatorVersion,
	)
	return err
}

func parseRevisionTime(ts string) (time.Time, error) {
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05 -0700 MST",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05",
	}
	var lastErr error
	for _, layout := range layouts {
		if t, err := time.Parse(layout, ts); err == nil {
			return t, nil
		} else {
			lastErr = err
		}
	}
	return time.Time{}, lastErr
}
