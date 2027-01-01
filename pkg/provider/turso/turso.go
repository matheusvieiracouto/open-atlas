package turso

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/libsql"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
	"stratum/pkg/secret"
)

// Provider implements provider.Provider for Turso (turso://, engine turso-db, zero CGO).
type Provider struct {
	sqliteBase provider.Provider
	httpClient *http.Client
	tlsConfig  *tls.Config
	redactor   *secret.Redactor
	leaseTTL   time.Duration
	syncClient SyncClient
}

// New returns a new pure-Go Turso provider.
func New() *Provider {
	return &Provider{
		sqliteBase: sqlite.New(),
		redactor:   secret.NewRedactor(),
	}
}

// NewWithOptions creates a Turso provider with custom HTTP/TLS/redactor/lease/sync settings.
func NewWithOptions(hc *http.Client, tlsCfg *tls.Config, redactor *secret.Redactor, leaseTTL time.Duration, syncClient SyncClient) *Provider {
	if redactor == nil {
		redactor = secret.NewRedactor()
	}
	return &Provider{
		sqliteBase: sqlite.New(),
		httpClient: hc,
		tlsConfig:  tlsCfg,
		redactor:   redactor,
		leaseTTL:   leaseTTL,
		syncClient: syncClient,
	}
}

func (p *Provider) Name() string                        { return "turso" }
func (p *Provider) Dialect() string                     { return "sqlite" }
func (p *Provider) DiffHooks() provider.DiffHooks       { return p.sqliteBase.DiffHooks() }
func (p *Provider) PlanRenderer() provider.PlanRenderer { return p.sqliteBase.PlanRenderer() }

func (p *Provider) Open(ctx context.Context, rawDSN string, opts provider.OpenOptions) (provider.Session, error) {
	dsn, err := ParseDSN(rawDSN)
	if err != nil {
		return nil, err
	}
	if dsn.SyncMode && p.syncClient == nil {
		return nil, fmt.Errorf("%w: turso sync mode requires a configured SyncClient (TRS-04)", provider.ErrUnsupportedObject)
	}
	token, err := ResolveToken(p.redactor)
	if err != nil {
		return nil, err
	}

	baseProvider := libsql.NewWithOptions(p.httpClient, p.tlsConfig, p.redactor, p.leaseTTL)
	baseSess, err := baseProvider.OpenWithDSN(ctx, dsn.ToLibSQLDSN(), token, opts)
	if err != nil {
		return nil, err
	}
	return &session{
		dsn:        dsn,
		base:       baseSess,
		syncClient: p.syncClient,
		readOnly:   opts.ReadOnly,
	}, nil
}

type session struct {
	mu             sync.RWMutex
	opWG           sync.WaitGroup
	dsn            DSN
	base           provider.Session
	syncClient     SyncClient
	cachedIdentity *provider.TargetIdentity
	readOnly       bool
	closed         bool
}

func (s *session) beginOp() error {
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return provider.ErrSessionClosed
	}
	s.opWG.Add(1)
	s.mu.RUnlock()
	return nil
}

func (s *session) endOp() {
	s.opWG.Done()
}

func (s *session) beginWriteOp() error {
	if err := s.beginOp(); err != nil {
		return err
	}
	if s.readOnly {
		s.endOp()
		return fmt.Errorf("%w: turso session is read-only", provider.ErrUnsupportedObject)
	}
	return nil
}

func (s *session) ensureOpen() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return provider.ErrSessionClosed
	}
	return nil
}

func (s *session) Identity(ctx context.Context) (provider.TargetIdentity, error) {
	if err := s.beginOp(); err != nil {
		return provider.TargetIdentity{}, err
	}
	defer s.endOp()
	offline := s.syncClient != nil && !s.syncClient.IsConnected(ctx)
	if !offline {
		s.mu.RLock()
		if s.cachedIdentity != nil {
			cp := *s.cachedIdentity
			s.mu.RUnlock()
			return cp, nil
		}
		s.mu.RUnlock()
	}
	caps := DetectCapabilities(ctx, s.base, s.readOnly, s.syncClient)
	transportName := "turso-http"
	if s.dsn.Transport == libsql.TransportWS {
		transportName = "turso-ws"
	}
	id := provider.TargetIdentity{
		Dialect:       "sqlite",
		Engine:        EngineName,
		EngineVersion: caps.EngineVersion,
		Transport:     transportName,
		DatabaseID:    s.dsn.Host + s.dsn.Path,
		Capabilities: provider.Capabilities{
			TransactionalDDL:        true,
			AutoCommitDDL:           false,
			InteractiveTx:           true,
			AtomicBatch:             true,
			LocalFile:               false,
			SupportsSchemas:         false,
			SupportsForeignKeys:     caps.ForeignKeys,
			SupportsStandardIndexes: caps.StandardIdx,
			PersistentConnection:    s.dsn.Transport == libsql.TransportWS,
			SupportsVacuumInto:      false,
			SupportsLockFile:        false,
			SupportsForeignKeyOff:   true,
			SupportsConcurrentIdx:   false,
			ClusterGlobalObjects:    false,
		},
		Strategy: provider.StrategyProfile{
			Tx:       "interactive-tx",
			Lock:     "remote-lease",
			Backup:   "external",
			Rebuild:  "sqlite-12-step",
			Recovery: "pitr-manual",
		},
	}
	if !offline {
		s.mu.Lock()
		cp := id
		s.cachedIdentity = &cp
		s.mu.Unlock()
	}
	return id, nil
}

func (s *session) Inspector() provider.Inspector           { return s }
func (s *session) Executor() provider.Executor             { return s }
func (s *session) Locker() provider.Locker                 { return &tursoLocker{session: s} }
func (s *session) BackupProvider() provider.BackupProvider { return nil } // TRS-06: Turso PITR external
func (s *session) RevisionStore() provider.RevisionStore   { return &tursoRevisionStore{session: s} }
func (s *session) LockOwnerConnID() string                 { return s.base.LockOwnerConnID() }

func (s *session) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	base := s.base
	s.mu.Unlock()
	s.opWG.Wait()
	if base != nil {
		return base.Close(ctx)
	}
	return nil
}

// Inspector (TRS-03 + TRS-04 mandatory Sync Pull).
func (s *session) InspectRealm(ctx context.Context, opts provider.InspectOptions) (*schema.Realm, error) {
	if err := s.beginOp(); err != nil {
		return nil, err
	}
	defer s.endOp()
	if err := EnsureSyncedBeforeOp(ctx, s.syncClient, "inspect_realm"); err != nil {
		return nil, err
	}
	return s.base.Inspector().InspectRealm(ctx, opts)
}

func (s *session) InspectSchema(ctx context.Context, name string, opts provider.InspectOptions) (*schema.Schema, error) {
	if err := s.beginOp(); err != nil {
		return nil, err
	}
	defer s.endOp()
	if err := EnsureSyncedBeforeOp(ctx, s.syncClient, "inspect_schema"); err != nil {
		return nil, err
	}
	return s.base.Inspector().InspectSchema(ctx, name, opts)
}

func (s *session) IsEmptyForDev(ctx context.Context) (bool, error) {
	if err := s.beginOp(); err != nil {
		return false, err
	}
	defer s.endOp()
	if err := EnsureSyncedBeforeOp(ctx, s.syncClient, "is_empty_for_dev"); err != nil {
		return false, err
	}
	return s.base.Inspector().IsEmptyForDev(ctx)
}

// Executor (TRS-03 + TRS-04 mandatory Sync Pull before write & Push after commit).
func (s *session) BeginAtomic(ctx context.Context) (provider.TxHandle, error) {
	if err := s.beginWriteOp(); err != nil {
		return nil, err
	}
	defer s.endOp()
	if err := EnsureSyncedBeforeOp(ctx, s.syncClient, "begin_atomic"); err != nil {
		return nil, err
	}
	tx, err := s.base.Executor().BeginAtomic(ctx)
	if err != nil {
		return nil, err
	}
	if s.syncClient == nil {
		return tx, nil
	}
	return &syncTxHandle{inner: tx, syncClient: s.syncClient}, nil
}

func (s *session) ExecNonTx(ctx context.Context, sqlStmt string, args ...any) error {
	if err := s.beginWriteOp(); err != nil {
		return err
	}
	defer s.endOp()
	if err := EnsureSyncedBeforeOp(ctx, s.syncClient, "exec_non_tx"); err != nil {
		return err
	}
	if err := s.base.Executor().ExecNonTx(ctx, sqlStmt, args...); err != nil {
		return err
	}
	if s.syncClient != nil {
		if err := s.syncClient.Push(ctx); err != nil {
			return fmt.Errorf("%w: turso sync push failed after ExecNonTx (TRS-04): %v", provider.ErrAmbiguousStep, err)
		}
	}
	return nil
}

func (s *session) ExecuteTypedOp(ctx context.Context, tx provider.TxHandle, op plan.TypedOperation, state *provider.RuntimeState) error {
	isMutating := op.Kind == plan.OpRestoreSetting || (op.Kind == plan.OpPreserveSequence && strings.EqualFold(op.Params["phase"], "restore"))
	if isMutating {
		if err := s.beginWriteOp(); err != nil {
			return err
		}
	} else {
		if err := s.beginOp(); err != nil {
			return err
		}
	}
	defer s.endOp()
	if tx == nil && s.syncClient != nil {
		if err := EnsureSyncedBeforeOp(ctx, s.syncClient, "execute_typed_op"); err != nil {
			return err
		}
	}
	innerTx := tx
	if stx, ok := tx.(*syncTxHandle); ok {
		innerTx = stx.inner
	}
	if err := s.base.Executor().ExecuteTypedOp(ctx, innerTx, op, state); err != nil {
		return err
	}
	if tx == nil && isMutating && s.syncClient != nil {
		if err := s.syncClient.Push(ctx); err != nil {
			return fmt.Errorf("%w: turso sync push failed after ExecuteTypedOp(%s) (TRS-04): %v", provider.ErrAmbiguousStep, op.Kind, err)
		}
	}
	return nil
}

func (s *session) DiscardMigrationConn() error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	return s.base.Executor().DiscardMigrationConn()
}

type syncTxHandle struct {
	mu         sync.Mutex
	inner      provider.TxHandle
	syncClient SyncClient
	done       bool
}

func (t *syncTxHandle) Exec(ctx context.Context, sql string, args ...any) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return provider.ErrSessionClosed
	}
	return t.inner.Exec(ctx, sql, args...)
}

func (t *syncTxHandle) QueryRow(ctx context.Context, sql string, args ...any) provider.RowScanner {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return &errRowScanner{err: provider.ErrSessionClosed}
	}
	return t.inner.QueryRow(ctx, sql, args...)
}

func (t *syncTxHandle) Commit(ctx context.Context) error {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return provider.ErrSessionClosed
	}
	t.done = true
	t.mu.Unlock()

	if err := t.inner.Commit(ctx); err != nil {
		return err
	}
	if t.syncClient != nil {
		if err := t.syncClient.Push(ctx); err != nil {
			return fmt.Errorf("%w: turso sync push failed after commit (TRS-04): %v", provider.ErrAmbiguousStep, err)
		}
	}
	return nil
}

func (t *syncTxHandle) Rollback(ctx context.Context) error {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return nil
	}
	t.done = true
	t.mu.Unlock()
	return t.inner.Rollback(ctx)
}

func (t *syncTxHandle) VerifySameTx(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return provider.ErrSessionClosed
	}
	return t.inner.VerifySameTx(ctx)
}

type errRowScanner struct{ err error }

func (e *errRowScanner) Scan(dest ...any) error { return e.err }

// tursoLocker enforces session lifecycle and Sync CDC Pull before remote lock operations.
type tursoLocker struct {
	session *session
}

func (l *tursoLocker) Acquire(ctx context.Context, name string, timeout time.Duration) (provider.UnlockFunc, error) {
	if err := l.session.beginWriteOp(); err != nil {
		return nil, err
	}
	defer l.session.endOp()
	if err := EnsureSyncedBeforeOp(ctx, l.session.syncClient, "lock_acquire"); err != nil {
		return nil, err
	}
	unlock, err := l.session.base.Locker().Acquire(ctx, name, timeout)
	if err != nil {
		return nil, err
	}
	if l.session.syncClient != nil {
		if pErr := l.session.syncClient.Push(ctx); pErr != nil {
			_ = unlock(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("%w: turso sync push failed after lock Acquire (TRS-04): %v", provider.ErrAmbiguousStep, pErr)
		}
		return func(uCtx context.Context) error {
			uErr := unlock(uCtx)
			if pErr := l.session.syncClient.Push(context.WithoutCancel(uCtx)); pErr != nil {
				if uErr != nil {
					return uErr
				}
				return fmt.Errorf("%w: turso sync push failed after lock Release (TRS-04): %v", provider.ErrAmbiguousStep, pErr)
			}
			return uErr
		}, nil
	}
	return unlock, nil
}

func (l *tursoLocker) ProbeActiveLock(ctx context.Context, key int64) (bool, provider.UnlockFunc, error) {
	if err := l.session.beginOp(); err != nil {
		return false, nil, err
	}
	defer l.session.endOp()
	if err := EnsureSyncedBeforeOp(ctx, l.session.syncClient, "lock_probe"); err != nil {
		return false, nil, err
	}
	acquired, unlock, err := l.session.base.Locker().ProbeActiveLock(ctx, key)
	if err != nil || !acquired || unlock == nil {
		return acquired, unlock, err
	}
	if l.session.syncClient != nil {
		if pErr := l.session.syncClient.Push(ctx); pErr != nil {
			_ = unlock(context.WithoutCancel(ctx))
			return false, nil, fmt.Errorf("turso: sync push failed after lock ProbeActiveLock (TRS-04): %w", pErr)
		}
		return true, func(uCtx context.Context) error {
			uErr := unlock(uCtx)
			if pErr := l.session.syncClient.Push(context.WithoutCancel(uCtx)); pErr != nil {
				if uErr != nil {
					return uErr
				}
				return fmt.Errorf("%w: turso sync push failed after probe lock Release (TRS-04): %v", provider.ErrAmbiguousStep, pErr)
			}
			return uErr
		}, nil
	}
	return acquired, unlock, nil
}

// tursoRevisionStore enforces session lifecycle and Sync CDC Pull/Push around revision operations.
type tursoRevisionStore struct {
	session *session
}

func unwrapTx(tx provider.TxHandle) provider.TxHandle {
	if stx, ok := tx.(*syncTxHandle); ok {
		return stx.inner
	}
	return tx
}

func (r *tursoRevisionStore) EnsureTable(ctx context.Context, tx provider.TxHandle) error {
	if err := r.session.beginWriteOp(); err != nil {
		return err
	}
	defer r.session.endOp()
	if tx == nil {
		if err := EnsureSyncedBeforeOp(ctx, r.session.syncClient, "revisions_ensure"); err != nil {
			return err
		}
	}
	if err := r.session.base.RevisionStore().EnsureTable(ctx, unwrapTx(tx)); err != nil {
		return err
	}
	if tx == nil && r.session.syncClient != nil {
		if err := r.session.syncClient.Push(ctx); err != nil {
			return fmt.Errorf("%w: turso sync push failed after EnsureTable (TRS-04): %v", provider.ErrAmbiguousStep, err)
		}
	}
	return nil
}

func (r *tursoRevisionStore) ListRevisions(ctx context.Context) ([]provider.Revision, error) {
	if err := r.session.beginOp(); err != nil {
		return nil, err
	}
	defer r.session.endOp()
	if err := EnsureSyncedBeforeOp(ctx, r.session.syncClient, "revisions_list"); err != nil {
		return nil, err
	}
	return r.session.base.RevisionStore().ListRevisions(ctx)
}

func (r *tursoRevisionStore) ListRevisionsTx(ctx context.Context, tx provider.TxHandle) ([]provider.Revision, error) {
	if err := r.session.beginOp(); err != nil {
		return nil, err
	}
	defer r.session.endOp()
	return r.session.base.RevisionStore().ListRevisionsTx(ctx, unwrapTx(tx))
}

func (r *tursoRevisionStore) RecordApplied(ctx context.Context, tx provider.TxHandle, rev provider.Revision) error {
	if err := r.session.beginWriteOp(); err != nil {
		return err
	}
	defer r.session.endOp()
	if tx == nil {
		if err := EnsureSyncedBeforeOp(ctx, r.session.syncClient, "revisions_record_applied"); err != nil {
			return err
		}
	}
	if err := r.session.base.RevisionStore().RecordApplied(ctx, unwrapTx(tx), rev); err != nil {
		return err
	}
	if tx == nil && r.session.syncClient != nil {
		if err := r.session.syncClient.Push(ctx); err != nil {
			return fmt.Errorf("%w: turso sync push failed after RecordApplied (TRS-04): %v", provider.ErrAmbiguousStep, err)
		}
	}
	return nil
}

func (r *tursoRevisionStore) RecordInProgress(ctx context.Context, rev provider.Revision) error {
	if err := r.session.beginWriteOp(); err != nil {
		return err
	}
	defer r.session.endOp()
	if err := EnsureSyncedBeforeOp(ctx, r.session.syncClient, "revisions_record_in_progress"); err != nil {
		return err
	}
	if err := r.session.base.RevisionStore().RecordInProgress(ctx, rev); err != nil {
		return err
	}
	if r.session.syncClient != nil {
		if err := r.session.syncClient.Push(ctx); err != nil {
			return fmt.Errorf("%w: turso sync push failed after RecordInProgress (TRS-04): %v", provider.ErrAmbiguousStep, err)
		}
	}
	return nil
}

func (r *tursoRevisionStore) RecordStepApplied(ctx context.Context, version string, applied int, stmtHash string, elapsedNS int64) error {
	if err := r.session.beginWriteOp(); err != nil {
		return err
	}
	defer r.session.endOp()
	if err := EnsureSyncedBeforeOp(ctx, r.session.syncClient, "revisions_record_step"); err != nil {
		return err
	}
	if err := r.session.base.RevisionStore().RecordStepApplied(ctx, version, applied, stmtHash, elapsedNS); err != nil {
		return err
	}
	if r.session.syncClient != nil {
		if err := r.session.syncClient.Push(ctx); err != nil {
			return fmt.Errorf("%w: turso sync push failed after RecordStepApplied (TRS-04): %v", provider.ErrAmbiguousStep, err)
		}
	}
	return nil
}

func (r *tursoRevisionStore) RecordStepAppliedTx(ctx context.Context, tx provider.TxHandle, rev provider.Revision, stmtHash string) error {
	if err := r.session.beginWriteOp(); err != nil {
		return err
	}
	defer r.session.endOp()
	return r.session.base.RevisionStore().RecordStepAppliedTx(ctx, unwrapTx(tx), rev, stmtHash)
}

func (r *tursoRevisionStore) RecordFailure(ctx context.Context, rev provider.Revision) error {
	if err := r.session.beginWriteOp(); err != nil {
		return err
	}
	defer r.session.endOp()
	if err := EnsureSyncedBeforeOp(ctx, r.session.syncClient, "revisions_record_failure"); err != nil {
		return err
	}
	if err := r.session.base.RevisionStore().RecordFailure(ctx, rev); err != nil {
		return err
	}
	if r.session.syncClient != nil {
		if err := r.session.syncClient.Push(ctx); err != nil {
			return fmt.Errorf("%w: turso sync push failed after RecordFailure (TRS-04): %v", provider.ErrAmbiguousStep, err)
		}
	}
	return nil
}
