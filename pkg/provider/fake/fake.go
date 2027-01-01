// Package fake implements two restrictive fake providers required by Gate 1 (REQ-PRV-002):
//  1. RestrictedBatchProvider (D1-like): no interactive tx, no local file, no lockfile, no PRAGMA foreign_keys=OFF.
//  2. AutoCommitDDLProvider (MySQL-like): every DDL auto-commits immediately; proves mid-migration failure and
//     deterministic DB-only resumption across sessions without any local state file.
package fake

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

// ============================================================================
// 1. RestrictedBatchProvider (Cloudflare D1-like: no interactive tx, no local file)
// ============================================================================

type RestrictedBatchProvider struct {
	mu           sync.Mutex
	appliedBatch [][]string
	revisions    []provider.Revision
	tables       []*schema.Table
}

func NewRestrictedBatchProvider() *RestrictedBatchProvider {
	return &RestrictedBatchProvider{}
}

func (p *RestrictedBatchProvider) Name() string    { return "fake-d1-batch" }
func (p *RestrictedBatchProvider) Dialect() string { return "sqlite" }
func (p *RestrictedBatchProvider) DiffHooks() provider.DiffHooks {
	return restrictedHooks{}
}
func (p *RestrictedBatchProvider) PlanRenderer() provider.PlanRenderer {
	return restrictedRenderer{}
}

func (p *RestrictedBatchProvider) Open(_ context.Context, _ string, _ provider.OpenOptions) (provider.Session, error) {
	return &restrictedSession{p: p}, nil
}

func (p *RestrictedBatchProvider) AppliedBatches() [][]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	cp := make([][]string, len(p.appliedBatch))
	copy(cp, p.appliedBatch)
	return cp
}

type restrictedHooks struct{}

func (restrictedHooks) NormalizeType(raw string) (string, error) {
	return strings.ToUpper(strings.TrimSpace(raw)), nil
}
func (restrictedHooks) NormalizeDefault(expr string) (string, error) {
	return strings.TrimSpace(expr), nil
}
func (restrictedHooks) NeedsTableRebuild(from, to *schema.Table, _ plan.Capabilities) (bool, string) {
	if len(from.Columns) != len(to.Columns) {
		return true, "column layout changed"
	}
	return false, ""
}

type restrictedRenderer struct{}

func (restrictedRenderer) RenderGroups(_ context.Context, req plan.PlanRequest) ([]plan.PlanGroup, error) {
	var ops []plan.Operation
	for _, ch := range req.Changes {
		if ch.Kind == plan.ChangeRebuildTable && !req.TargetIdentity.Capabilities.SupportsForeignKeyOff {
			// Check if any table in FromState has ON DELETE CASCADE referencing this table
			if hasCascadeRef(req.FromState, ch.ObjectName) {
				return nil, fmt.Errorf("%w: table %q referenced by ON DELETE CASCADE", provider.ErrRebuildBlockedByCascade, ch.ObjectName)
			}
		}
		ops = append(ops, plan.Operation{
			ID:          "op_" + ch.ObjectName,
			Description: string(ch.Kind) + " " + ch.ObjectName,
			SQL:         fmt.Sprintf("-- %s %s", ch.Kind, ch.ObjectName),
			DisplaySQL:  fmt.Sprintf("-- %s %s", ch.Kind, ch.ObjectName),
		})
	}
	return []plan.PlanGroup{{ID: "batch-1", TxMode: plan.TxModeBatchAtomic, Operations: ops}}, nil
}

func hasCascadeRef(r *schema.Realm, targetTable string) bool {
	if r == nil {
		return false
	}
	for _, s := range r.Schemas {
		for _, t := range s.Tables {
			for _, fk := range t.ForeignKeys {
				if fk.RefTable == targetTable && strings.EqualFold(fk.OnDelete, "CASCADE") {
					return true
				}
			}
		}
	}
	return false
}

type restrictedSession struct{ p *RestrictedBatchProvider }

func (s *restrictedSession) Identity(_ context.Context) (plan.TargetIdentity, error) {
	return plan.TargetIdentity{
		Dialect:       "sqlite",
		Engine:        "fake-d1",
		EngineVersion: "1.0",
		Transport:     "http-rest",
		DatabaseID:    "fake-d1-uuid-001",
		Capabilities: plan.Capabilities{
			TransactionalDDL:        false,
			AutoCommitDDL:           false,
			InteractiveTx:           false,
			AtomicBatch:             true,
			LocalFile:               false,
			SupportsSchemas:         false,
			SupportsForeignKeys:     true,
			SupportsStandardIndexes: true,
			PersistentConnection:    false,
			SupportsVacuumInto:      false,
			SupportsLockFile:        false,
			SupportsForeignKeyOff:   false,
			SupportsConcurrentIdx:   false,
			ClusterGlobalObjects:    false,
		},
		Strategy: plan.StrategyProfile{
			Tx:       "batch-atomic",
			Lock:     "none",
			Backup:   "external",
			Rebuild:  "blocked-if-fk-cascade",
			Recovery: "pitr-manual",
		},
	}, nil
}

func (s *restrictedSession) Inspector() provider.Inspector           { return s }
func (s *restrictedSession) Executor() provider.Executor             { return s }
func (s *restrictedSession) Locker() provider.Locker                 { return s }
func (s *restrictedSession) BackupProvider() provider.BackupProvider { return nil }
func (s *restrictedSession) RevisionStore() provider.RevisionStore   { return s }
func (s *restrictedSession) LockOwnerConnID() string                 { return "" }
func (s *restrictedSession) Close(_ context.Context) error           { return nil }

func (s *restrictedSession) InspectRealm(_ context.Context, _ provider.InspectOptions) (*schema.Realm, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	return &schema.Realm{Schemas: []*schema.Schema{{Name: "main", Tables: s.p.tables}}}, nil
}

func (s *restrictedSession) InspectSchema(ctx context.Context, name string, opts provider.InspectOptions) (*schema.Schema, error) {
	r, err := s.InspectRealm(ctx, opts)
	if err != nil {
		return nil, err
	}
	return r.Schemas[0], nil
}

func (s *restrictedSession) IsEmptyForDev(_ context.Context) (bool, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	return len(s.p.tables) == 0, nil
}

func (s *restrictedSession) Acquire(_ context.Context, _ string, _ time.Duration) (provider.UnlockFunc, error) {
	return nil, provider.ErrLockUnsupported
}

func (s *restrictedSession) ProbeActiveLock(_ context.Context, _ int64) (bool, provider.UnlockFunc, error) {
	return false, nil, provider.ErrLockUnsupported
}

func (s *restrictedSession) BeginAtomic(_ context.Context) (provider.TxHandle, error) {
	return &batchTxHandle{p: s.p}, nil
}

func (s *restrictedSession) ExecNonTx(_ context.Context, sql string, _ ...any) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if strings.HasPrefix(sql, "DELETE FROM atlas_schema_revisions WHERE version = 'conformance_") {
		ver := strings.TrimSuffix(strings.TrimPrefix(sql, "DELETE FROM atlas_schema_revisions WHERE version = '"), "'")
		filtered := s.p.revisions[:0]
		for _, r := range s.p.revisions {
			if r.Version != ver {
				filtered = append(filtered, r)
			}
		}
		s.p.revisions = filtered
		return nil
	}
	s.p.appliedBatch = append(s.p.appliedBatch, []string{sql})
	return nil
}

func (s *restrictedSession) ExecuteTypedOp(_ context.Context, _ provider.TxHandle, op plan.TypedOperation, _ *provider.RuntimeState) error {
	return fmt.Errorf("fake-d1: unsupported typed operation %q", op.Kind)
}

func (s *restrictedSession) DiscardMigrationConn() error { return nil }

func (s *restrictedSession) EnsureTable(_ context.Context, _ provider.TxHandle) error { return nil }
func (s *restrictedSession) ListRevisions(_ context.Context) ([]provider.Revision, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	out := make([]provider.Revision, len(s.p.revisions))
	copy(out, s.p.revisions)
	return out, nil
}
func (s *restrictedSession) ListRevisionsTx(ctx context.Context, _ provider.TxHandle) ([]provider.Revision, error) {
	return s.ListRevisions(ctx)
}

func (s *restrictedSession) RecordApplied(_ context.Context, _ provider.TxHandle, rev provider.Revision) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	rev.Error = ""
	rev.PartialHashes = nil
	for i := range s.p.revisions {
		if s.p.revisions[i].Version == rev.Version {
			return fmt.Errorf("fake: duplicate revision version %q", rev.Version)
		}
	}
	s.p.revisions = append(s.p.revisions, rev)
	return nil
}
func (s *restrictedSession) RecordInProgress(_ context.Context, rev provider.Revision) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	for i := range s.p.revisions {
		if s.p.revisions[i].Version == rev.Version {
			s.p.revisions[i] = rev
			return nil
		}
	}
	s.p.revisions = append(s.p.revisions, rev)
	return nil
}
func (s *restrictedSession) RecordStepApplied(_ context.Context, version string, applied int, stepHash string, execNS int64) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	for i := range s.p.revisions {
		if s.p.revisions[i].Version == version {
			s.p.revisions[i].Applied = applied
			s.p.revisions[i].PartialHashes = append(s.p.revisions[i].PartialHashes, stepHash)
			s.p.revisions[i].Error = ""
			s.p.revisions[i].ErrorStmt = ""
			s.p.revisions[i].ExecutionTimeNS += execNS
			return nil
		}
	}
	return fmt.Errorf("fake-d1: revision %q not found", version)
}
func (s *restrictedSession) RecordStepAppliedTx(ctx context.Context, _ provider.TxHandle, rev provider.Revision, stmtHash string) error {
	_ = s.RecordInProgress(ctx, rev)
	return s.RecordStepApplied(ctx, rev.Version, rev.Applied, stmtHash, rev.ExecutionTimeNS)
}

func (s *restrictedSession) RecordFailure(_ context.Context, rev provider.Revision) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	for i := range s.p.revisions {
		if s.p.revisions[i].Version == rev.Version {
			s.p.revisions[i].Error = rev.Error
			s.p.revisions[i].Applied = rev.Applied
			if rev.Total > 0 {
				s.p.revisions[i].Total = rev.Total
			}
			return nil
		}
	}
	return fmt.Errorf("fake-d1: revision %q not found", rev.Version)
}

type batchTxHandle struct {
	p     *RestrictedBatchProvider
	stmts []string
}

func (b *batchTxHandle) Exec(_ context.Context, sql string, _ ...any) error {
	b.stmts = append(b.stmts, sql)
	return nil
}
func (b *batchTxHandle) QueryRow(_ context.Context, _ string, _ ...any) provider.RowScanner {
	return errRowScanner{err: fmt.Errorf("batch tx does not support interactive QueryRow")}
}
func (b *batchTxHandle) Commit(_ context.Context) error {
	b.p.mu.Lock()
	defer b.p.mu.Unlock()
	cp := make([]string, len(b.stmts))
	copy(cp, b.stmts)
	b.p.appliedBatch = append(b.p.appliedBatch, cp)
	b.stmts = nil
	return nil
}
func (b *batchTxHandle) Rollback(_ context.Context) error {
	b.stmts = nil
	return nil
}
func (b *batchTxHandle) VerifySameTx(_ context.Context) error { return nil }

type errRowScanner struct{ err error }

func (e errRowScanner) Scan(_ ...any) error { return e.err }

// ============================================================================
// 2. AutoCommitDDLProvider (MySQL-like: every DDL commits immediately)
// ============================================================================

// AutoCommitDDLProvider simulates a database engine where every DDL statement
// commits implicitly and immediately (cannot be rolled back), proving DB-only
// checkpointing and resumption across separate sessions without local files.
type AutoCommitDDLProvider struct {
	mu              sync.Mutex
	locked          bool
	executedDDL     []string
	revisions       map[string]*provider.Revision
	revOrder        []string
	failOnStatement string // optional fault injection: fails when SQL contains this substring
	failOnce        bool
}

func NewAutoCommitDDLProvider() *AutoCommitDDLProvider {
	return &AutoCommitDDLProvider{
		revisions: make(map[string]*provider.Revision),
	}
}

// InjectFaultOnce causes ExecNonTx / Tx.Exec to fail once when sql contains substr.
func (p *AutoCommitDDLProvider) InjectFaultOnce(substr string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failOnStatement = substr
	p.failOnce = true
}

func (p *AutoCommitDDLProvider) ExecutedDDL() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.executedDDL))
	copy(out, p.executedDDL)
	return out
}

func (p *AutoCommitDDLProvider) Name() string    { return "fake-autocommit-ddl" }
func (p *AutoCommitDDLProvider) Dialect() string { return "mysql-like" }
func (p *AutoCommitDDLProvider) DiffHooks() provider.DiffHooks {
	return restrictedHooks{}
}
func (p *AutoCommitDDLProvider) PlanRenderer() provider.PlanRenderer {
	return autoCommitRenderer{}
}
func (p *AutoCommitDDLProvider) Open(_ context.Context, _ string, _ provider.OpenOptions) (provider.Session, error) {
	return &autoCommitSession{p: p}, nil
}

type autoCommitRenderer struct{}

func (autoCommitRenderer) RenderGroups(_ context.Context, req plan.PlanRequest) ([]plan.PlanGroup, error) {
	var ops []plan.Operation
	for _, ch := range req.Changes {
		sqlStmt := fmt.Sprintf("CREATE TABLE %s (id INT PRIMARY KEY);", ch.ObjectName)
		ops = append(ops, plan.Operation{
			ID:          "op_" + ch.ObjectName,
			Description: string(ch.Kind) + " " + ch.ObjectName,
			SQL:         sqlStmt,
			DisplaySQL:  sqlStmt,
		})
	}
	return []plan.PlanGroup{{ID: "autocommit-1", TxMode: plan.TxModeAutoCommitDDL, Operations: ops}}, nil
}

type autoCommitSession struct{ p *AutoCommitDDLProvider }

func (s *autoCommitSession) Identity(_ context.Context) (plan.TargetIdentity, error) {
	return plan.TargetIdentity{
		Dialect:       "mysql-like",
		Engine:        "fake-autocommit-ddl",
		EngineVersion: "8.4.0",
		Transport:     "tcp",
		DatabaseID:    "fake-mysql-db-001",
		Capabilities: plan.Capabilities{
			TransactionalDDL:        false,
			AutoCommitDDL:           true,
			InteractiveTx:           true,
			AtomicBatch:             false,
			LocalFile:               false,
			SupportsSchemas:         true,
			SupportsForeignKeys:     true,
			SupportsStandardIndexes: true,
			PersistentConnection:    true,
			SupportsVacuumInto:      false,
			SupportsLockFile:        false,
			SupportsForeignKeyOff:   false,
			SupportsConcurrentIdx:   false,
			ClusterGlobalObjects:    false,
		},
		Strategy: plan.StrategyProfile{
			Tx:       "auto-commit-ddl",
			Lock:     "remote-lease",
			Backup:   "external",
			Rebuild:  "native-alter",
			Recovery: "db-only-resume",
		},
	}, nil
}

func (s *autoCommitSession) Inspector() provider.Inspector           { return s }
func (s *autoCommitSession) Executor() provider.Executor             { return s }
func (s *autoCommitSession) Locker() provider.Locker                 { return s }
func (s *autoCommitSession) BackupProvider() provider.BackupProvider { return nil }
func (s *autoCommitSession) RevisionStore() provider.RevisionStore   { return s }
func (s *autoCommitSession) LockOwnerConnID() string                 { return "aux-conn" }
func (s *autoCommitSession) Close(_ context.Context) error           { return nil }

func (s *autoCommitSession) InspectRealm(_ context.Context, _ provider.InspectOptions) (*schema.Realm, error) {
	return &schema.Realm{Schemas: []*schema.Schema{{Name: "app"}}}, nil
}
func (s *autoCommitSession) InspectSchema(ctx context.Context, _ string, opts provider.InspectOptions) (*schema.Schema, error) {
	r, _ := s.InspectRealm(ctx, opts)
	return r.Schemas[0], nil
}
func (s *autoCommitSession) IsEmptyForDev(_ context.Context) (bool, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	return len(s.p.executedDDL) == 0, nil
}
func (s *autoCommitSession) Acquire(_ context.Context, _ string, _ time.Duration) (provider.UnlockFunc, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if s.p.locked {
		return nil, fmt.Errorf("fake-autocommit: lock already held")
	}
	s.p.locked = true
	return func(context.Context) error {
		s.p.mu.Lock()
		defer s.p.mu.Unlock()
		s.p.locked = false
		return nil
	}, nil
}
func (s *autoCommitSession) ProbeActiveLock(_ context.Context, _ int64) (bool, provider.UnlockFunc, error) {
	return true, func(context.Context) error { return nil }, nil
}
func (s *autoCommitSession) BeginAtomic(_ context.Context) (provider.TxHandle, error) {
	return &autoCommitTx{p: s.p}, nil
}
func (s *autoCommitSession) ExecNonTx(_ context.Context, sql string, _ ...any) error {
	return s.p.execDDL(sql)
}
func (s *autoCommitSession) ExecuteTypedOp(_ context.Context, _ provider.TxHandle, op plan.TypedOperation, _ *provider.RuntimeState) error {
	return fmt.Errorf("fake-autocommit: unsupported typed operation %q", op.Kind)
}
func (s *autoCommitSession) DiscardMigrationConn() error { return nil }

func (p *AutoCommitDDLProvider) execDDL(sql string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failOnStatement != "" && strings.Contains(sql, p.failOnStatement) {
		if p.failOnce {
			p.failOnStatement = ""
			p.failOnce = false
		}
		return fmt.Errorf("%w: simulated mid-migration DDL failure on: %s", provider.ErrDefiniteDBReject, sql)
	}
	// Implicit immediate commit — cannot be rolled back!
	p.executedDDL = append(p.executedDDL, sql)
	return nil
}

type autoCommitTx struct{ p *AutoCommitDDLProvider }

func (t *autoCommitTx) Exec(_ context.Context, sql string, _ ...any) error {
	return t.p.execDDL(sql)
}
func (t *autoCommitTx) QueryRow(_ context.Context, _ string, _ ...any) provider.RowScanner {
	return errRowScanner{err: fmt.Errorf("not implemented in fake")}
}
func (t *autoCommitTx) Commit(_ context.Context) error   { return nil }
func (t *autoCommitTx) Rollback(_ context.Context) error { return nil } // DDL already committed!

// RevisionStore DB-only checkpointing implementation (REQ-MIG-004).
func (s *autoCommitSession) EnsureTable(_ context.Context, _ provider.TxHandle) error { return nil }

func (s *autoCommitSession) ListRevisions(_ context.Context) ([]provider.Revision, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	out := make([]provider.Revision, 0, len(s.p.revOrder))
	for _, v := range s.p.revOrder {
		cp := *s.p.revisions[v]
		cp.PartialHashes = append([]string(nil), cp.PartialHashes...)
		out = append(out, cp)
	}
	return out, nil
}
func (s *autoCommitSession) ListRevisionsTx(ctx context.Context, _ provider.TxHandle) ([]provider.Revision, error) {
	return s.ListRevisions(ctx)
}

func (t *autoCommitTx) VerifySameTx(_ context.Context) error { return nil }

func (s *autoCommitSession) RecordApplied(_ context.Context, _ provider.TxHandle, rev provider.Revision) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if _, ok := s.p.revisions[rev.Version]; ok {
		return fmt.Errorf("fake: duplicate revision version %q", rev.Version)
	}
	s.p.revOrder = append(s.p.revOrder, rev.Version)
	cp := rev
	cp.PartialHashes = append([]string(nil), rev.PartialHashes...)
	s.p.revisions[rev.Version] = &cp
	return nil
}

func (s *autoCommitSession) RecordInProgress(_ context.Context, rev provider.Revision) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	existing, ok := s.p.revisions[rev.Version]
	if !ok {
		s.p.revOrder = append(s.p.revOrder, rev.Version)
		cp := rev
		cp.Error = "stratum:in_progress"
		cp.PartialHashes = append([]string(nil), rev.PartialHashes...)
		s.p.revisions[rev.Version] = &cp
		return nil
	}
	existing.Error = "stratum:in_progress"
	existing.ErrorStmt = rev.ErrorStmt
	return nil
}

func (s *autoCommitSession) RecordStepApplied(_ context.Context, version string, applied int, stmtHash string, elapsedNS int64) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	rev, ok := s.p.revisions[version]
	if !ok {
		return fmt.Errorf("revision %q not found", version)
	}
	rev.Applied = applied
	rev.PartialHashes = append(rev.PartialHashes, stmtHash)
	rev.ExecutionTimeNS += elapsedNS
	if rev.Applied >= rev.Total {
		rev.Error = ""
		rev.ErrorStmt = ""
	}
	return nil
}
func (s *autoCommitSession) RecordStepAppliedTx(ctx context.Context, _ provider.TxHandle, rev provider.Revision, stmtHash string) error {
	_ = s.RecordInProgress(ctx, rev)
	return s.RecordStepApplied(ctx, rev.Version, rev.Applied, stmtHash, rev.ExecutionTimeNS)
}

func (s *autoCommitSession) RecordFailure(_ context.Context, rev provider.Revision) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	existing, ok := s.p.revisions[rev.Version]
	if !ok {
		s.p.revOrder = append(s.p.revOrder, rev.Version)
		cp := rev
		s.p.revisions[rev.Version] = &cp
		return nil
	}
	existing.Error = rev.Error
	existing.ErrorStmt = rev.ErrorStmt
	existing.ExecutionTimeNS += rev.ExecutionTimeNS
	return nil
}
