// Package provider defines the 4-axis provider contracts, sentinel errors, and
// runtime state types. It depends only on pkg/schema, pkg/plan, and stdlib.
package provider

import (
	"context"
	"errors"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/schema"
)

// Type aliases from pkg/plan for ergonomic usage without import cycles.
type (
	TargetIdentity  = plan.TargetIdentity
	Capabilities    = plan.Capabilities
	StrategyProfile = plan.StrategyProfile
)

// Atlas CE revision types (ariga/atlas sql/migrate: bitmask 1=baseline, 2=execute, 4=resolved, 6=execute|resolved).
const (
	RevisionTypeBaseline = 1
	RevisionTypeExecute  = 2
	RevisionTypeResolved = 4
)

// Sentinel errors mapped to exit codes under --detailed-exit-codes.
// Errors owned by pkg/plan are re-exported directly to avoid duplicate sentinels.
var (
	ErrLockUnsupported         = errors.New("stratum: lock strategy unsupported on this provider")
	ErrRebuildBlockedByCascade = errors.New("stratum: table rebuild blocked by FK ON DELETE CASCADE")
	ErrUnsupportedObject       = errors.New("stratum: unsupported database object")
	ErrUnhandledDifference     = errors.New("stratum: unhandled schema difference detected")
	ErrAmbiguousStep           = errors.New("stratum: ambiguous non-transactional step requires manual verification")
	ErrDefiniteDBReject        = errors.New("stratum: statement explicitly rejected by database")
	ErrDestructiveBlocked      = errors.New("stratum: destructive change blocked (use AllowDestructive)")
	ErrLossyCastBlocked        = errors.New("stratum: lossy type conversion blocked (use AllowLossyCast)")
	ErrDevGuardBlocked         = errors.New("stratum: dev database guard blocked operation")
	ErrPlanHashMismatch        = plan.ErrHashMismatch
	ErrManualTxForbidden       = errors.New("stratum: manual transaction statement forbidden")
	ErrApprovalInvalid         = plan.ErrApprovalInvalid
	ErrApprovalGitTracked      = plan.ErrApprovalGitTracked
	ErrSecretInCLIFlag         = errors.New("stratum: secret or auth token forbidden in CLI flag")
	ErrOutOfScopeCloud         = errors.New("stratum: cloud command or scheme is out of local-only scope")
	ErrSessionClosed           = errors.New("stratum: session is closed")
	ErrSettingNotCaptured      = errors.New("stratum: runtime setting was not captured before restore")
)

// OpenOptions configures how a Provider opens a Session.
type OpenOptions struct {
	ReadOnly          bool
	AllowAttach       bool          // opt-in --allow-attach (SQLite Conn1)
	LockTimeout       time.Duration // default 10s
	BusyTimeout       time.Duration // SQLite default 5s
	StatementTimeout  time.Duration // PG default 0 for CONCURRENTLY
	ConcurrentIdxTO   time.Duration // PG concurrent_index_timeout (default 0)
	RevisionStepsMode string        // "sidecar" (default) | "schema" (PG stratum_internal)
	RevisionsSchema   string        // PG revisions schema override (default: URL search_path or "atlas_schema_revisions")
}

// InspectOptions scopes database schema inspection.
type InspectOptions struct {
	Schemas       []string
	Exclude       []string
	IncludeSystem bool
}

// RowScanner abstracts sql.Row / pgx.Row scanning.
type RowScanner interface {
	Scan(dest ...any) error
}

// UnlockFunc releases an acquired lock.
type UnlockFunc func(ctx context.Context) error

// BackupManifest describes a verified backup artifact.
type BackupManifest struct {
	SchemaVersion string    `json:"schema_version"`
	PlanHash      string    `json:"plan_hash"`
	DBPath        string    `json:"db_path"`
	BackupPath    string    `json:"backup_path"`
	BackupSHA256  string    `json:"backup_sha256"`
	SizeBytes     int64     `json:"size_bytes"`
	JournalMode   string    `json:"journal_mode"`
	CreatedAt     time.Time `json:"created_at"`
}

// Revision mirrors the 12 native columns of atlas_schema_revisions (REQ-MIG-004).
type Revision struct {
	Version         string    `json:"version"`
	Description     string    `json:"description"`
	Type            int       `json:"type"` // 1=baseline, 2=execute (Atlas CE parity)
	Applied         int       `json:"applied"`
	Total           int       `json:"total"`
	ExecutedAt      time.Time `json:"executed_at"`
	ExecutionTimeNS int64     `json:"execution_time"`
	Error           string    `json:"error,omitempty"`
	ErrorStmt       string    `json:"error_stmt,omitempty"`
	Hash            string    `json:"hash"`
	PartialHashes   []string  `json:"partial_hashes,omitempty"`
	OperatorVersion string    `json:"operator_version"`
}

// RuntimeState holds dynamic execution-time values captured by TypedOperations.
type RuntimeState struct {
	CapturedSettings map[string]string
	Sequences        map[string]int64
	FKBeforeCount    int
}

// Provider opens sessions and exposes stateless dialect hooks and plan rendering.
type Provider interface {
	Name() string
	Dialect() string
	DiffHooks() DiffHooks
	PlanRenderer() PlanRenderer
	Open(ctx context.Context, dsn string, opts OpenOptions) (Session, error)
}

// Session exposes all operational capabilities and explicitly identifies the lock-owning connection.
type Session interface {
	Identity(ctx context.Context) (TargetIdentity, error)
	Inspector() Inspector
	Executor() Executor
	Locker() Locker
	BackupProvider() BackupProvider // nil when Strategy.Backup == "external" or "none"
	RevisionStore() RevisionStore
	LockOwnerConnID() string
	Close(ctx context.Context) error
}

// Inspector reads live database state into the neutral schema AST.
type Inspector interface {
	InspectRealm(ctx context.Context, opts InspectOptions) (*schema.Realm, error)
	InspectSchema(ctx context.Context, name string, opts InspectOptions) (*schema.Schema, error)
	IsEmptyForDev(ctx context.Context) (bool, error)
}

// Locker coordinates mutual exclusion and DevDB Guard active lock probing.
type Locker interface {
	// Acquire takes an exclusive lock. Contract: timeout < 0 returns an error;
	// timeout == 0 performs a single immediate non-blocking attempt (never waits forever);
	// timeout > 0 polls until timeout expires or ctx is canceled.
	Acquire(ctx context.Context, name string, timeout time.Duration) (UnlockFunc, error)
	ProbeActiveLock(ctx context.Context, key int64) (acquired bool, release UnlockFunc, err error)
}

// TxHandle represents an atomic execution unit (interactive transaction OR atomic batch).
type TxHandle interface {
	Exec(ctx context.Context, sql string, args ...any) error
	QueryRow(ctx context.Context, sql string, args ...any) RowScanner
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
	VerifySameTx(ctx context.Context) error
}

// Executor executes resolved SQL and typed runtime operations from an ExecutionPlan.
type Executor interface {
	BeginAtomic(ctx context.Context) (TxHandle, error)
	ExecNonTx(ctx context.Context, sql string, args ...any) error
	ExecuteTypedOp(ctx context.Context, tx TxHandle, op plan.TypedOperation, state *RuntimeState) error
	DiscardMigrationConn() error
}

// BackupProvider creates and restores consistent database backups.
type BackupProvider interface {
	PreflightDiskSpace(ctx context.Context, multiplier float64) error
	CreateBackup(ctx context.Context, destPath string, planHash string) (BackupManifest, error)
	Restore(ctx context.Context, manifestPath string) error
}

// RevisionStore manages the Atlas-compatible atlas_schema_revisions table,
// including DB-only checkpoints before and after non-transactional statements (REQ-MIG-004).
type RevisionStore interface {
	EnsureTable(ctx context.Context, tx TxHandle) error
	ListRevisions(ctx context.Context) ([]Revision, error)
	ListRevisionsTx(ctx context.Context, tx TxHandle) ([]Revision, error)
	RecordApplied(ctx context.Context, tx TxHandle, rev Revision) error
	RecordInProgress(ctx context.Context, rev Revision) error
	RecordStepApplied(ctx context.Context, version string, applied int, stmtHash string, elapsedNS int64) error
	RecordStepAppliedTx(ctx context.Context, tx TxHandle, rev Revision, stmtHash string) error
	RecordFailure(ctx context.Context, rev Revision) error
}

// DiffHooks provides dialect-specific normalization for the single pkg/diff engine.
type DiffHooks interface {
	NormalizeType(raw string) (string, error)
	NormalizeDefault(expr string) (string, error)
	NeedsTableRebuild(from, to *schema.Table, caps Capabilities) (bool, string)
}

// PlanRenderer translates structural changes into dialect-specific PlanGroups.
// It is invoked exclusively by pkg/diff.GeneratePlan (single owner).
type PlanRenderer interface {
	RenderGroups(ctx context.Context, req plan.PlanRequest) ([]plan.PlanGroup, error)
}
