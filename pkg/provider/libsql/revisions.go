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
		vals := make([]any, 12)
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
			if parsed, pErr := time.Parse(time.RFC3339Nano, ts); pErr == nil {
				rev.ExecutedAt = parsed
			} else if parsed, pErr := time.Parse(time.RFC3339, ts); pErr == nil {
				rev.ExecutedAt = parsed
			}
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
	phJSON, mErr := json.Marshal(rev.PartialHashes)
	if mErr != nil {
		return fmt.Errorf("libsql: encode partial_hashes for version %q: %w", rev.Version, mErr)
	}
	q := `
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET
			description=excluded.description,
			type=excluded.type,
			applied=excluded.applied,
			total=excluded.total,
			executed_at=excluded.executed_at,
			execution_time=excluded.execution_time,
			error=NULL,
			error_stmt=NULL,
			hash=excluded.hash,
			partial_hashes=excluded.partial_hashes,
			operator_version=excluded.operator_version`
	args := []any{
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS,
		rev.Hash, string(phJSON), rev.OperatorVersion,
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
	st, err := s.transport.OpenStream(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(ctx) }()

	if _, err := st.Execute(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	rollback := func() {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_, _ = st.Execute(rbCtx, "ROLLBACK")
	}

	res, err := st.Execute(ctx, `SELECT COALESCE(partial_hashes, '[]') FROM atlas_schema_revisions WHERE version = ?`, version)
	if err != nil {
		rollback()
		return err
	}
	var hashes []string
	if res != nil && len(res.Rows) > 0 && len(res.Rows[0]) > 0 {
		v, gErr := res.Rows[0][0].GoValue()
		if gErr != nil {
			rollback()
			return gErr
		}
		if raw, ok := v.(string); ok && raw != "" {
			if uErr := json.Unmarshal([]byte(raw), &hashes); uErr != nil {
				rollback()
				return fmt.Errorf("libsql: invalid partial_hashes JSON for version %q: %w", version, uErr)
			}
		}
	}
	if stmtHash != "" {
		hashes = append(hashes, stmtHash)
	}
	phJSON, err := json.Marshal(hashes)
	if err != nil {
		rollback()
		return err
	}
	if _, err := st.Execute(ctx, `
		UPDATE atlas_schema_revisions
		SET applied = ?, execution_time = ?, partial_hashes = ?, error = NULL, error_stmt = NULL
		WHERE version = ?`,
		applied, elapsedNS, string(phJSON), version,
	); err != nil {
		rollback()
		return err
	}
	if _, err := st.Execute(ctx, "COMMIT"); err != nil {
		rollback()
		return err
	}
	return nil
}

func (s *session) RecordStepAppliedTx(ctx context.Context, tx provider.TxHandle, rev provider.Revision, stmtHash string) error {
	if stmtHash != "" {
		rev.PartialHashes = append(append([]string{}, rev.PartialHashes...), stmtHash)
	}
	return s.RecordApplied(ctx, tx, rev)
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
			applied=excluded.applied,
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
