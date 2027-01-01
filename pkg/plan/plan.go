// Package plan defines the immutable ExecutionPlan, TargetIdentity, Capabilities,
// typed runtime operations, PlanRequest, and anti-clone ApprovalFile contracts.
// It depends only on pkg/schema and stdlib.
package plan

import (
	"time"

	"stratum/pkg/schema"
)

// SchemaVersion is the current wire/hash format version of ExecutionPlan.
const SchemaVersion = "1"

// TargetIdentity uniquely identifies the target engine, version, database, cluster, and capabilities.
type TargetIdentity struct {
	Dialect       string            `json:"dialect"`
	Engine        string            `json:"engine"`
	EngineVersion string            `json:"engine_version"`
	Transport     string            `json:"transport"`
	ClusterID     string            `json:"cluster_id,omitempty"`
	DatabaseID    string            `json:"database_id"`
	Capabilities  Capabilities      `json:"capabilities"`
	Strategy      StrategyProfile   `json:"strategy"`
	Metadata      map[string]string `json:"metadata,omitempty"`
}

// Capabilities explicitly declares what a provider supports without implicit assumptions.
type Capabilities struct {
	TransactionalDDL        bool `json:"transactional_ddl"`
	AutoCommitDDL           bool `json:"auto_commit_ddl"`
	InteractiveTx           bool `json:"interactive_tx"`
	AtomicBatch             bool `json:"atomic_batch"`
	LocalFile               bool `json:"local_file"`
	SupportsSchemas         bool `json:"supports_schemas"`
	SupportsForeignKeys     bool `json:"supports_foreign_keys"`
	SupportsStandardIndexes bool `json:"supports_standard_indexes"`
	PersistentConnection    bool `json:"persistent_connection"`
	SupportsVacuumInto      bool `json:"supports_vacuum_into"`
	SupportsLockFile        bool `json:"supports_lock_file"`
	SupportsForeignKeyOff   bool `json:"supports_foreign_key_off"`
	SupportsConcurrentIdx   bool `json:"supports_concurrent_idx"`
	ClusterGlobalObjects    bool `json:"cluster_global_objects"`
}

// StrategyProfile captures the 4th axis: operational strategies for tx, lock, backup, rebuild, recovery.
type StrategyProfile struct {
	Tx       string `json:"tx"`
	Lock     string `json:"lock"`
	Backup   string `json:"backup"`
	Rebuild  string `json:"rebuild"`
	Recovery string `json:"recovery"`
}

// TxMode defines how a PlanGroup executes relative to transactions.
type TxMode string

const (
	TxModeAtomicTx      TxMode = "atomic_tx"
	TxModeBatchAtomic   TxMode = "batch_atomic"
	TxModeNone          TxMode = "none"
	TxModeAutoCommitDDL TxMode = "auto_commit_ddl"
)

// TypedOpKind enumerates runtime-resolved operations covered by PlanHash (REQ-PLN-004).
type TypedOpKind string

const (
	OpCaptureSetting        TypedOpKind = "capture_setting"
	OpRestoreSetting        TypedOpKind = "restore_setting"
	OpPreserveSequence      TypedOpKind = "preserve_sequence"
	OpVerifyRebuildExpected TypedOpKind = "verify_rebuild_expected"
	OpVerifyFKDelta         TypedOpKind = "verify_fk_delta"
)

// TypedOperation declares a runtime-resolved action whose target and parameters are hashed in PlanHash.
type TypedOperation struct {
	Kind   TypedOpKind       `json:"kind"`
	Target string            `json:"target"`
	Params map[string]string `json:"params,omitempty"`
}

// SecretRef references an external secret without embedding plaintext values in plans or logs.
type SecretRef struct {
	Source string `json:"source"` // "env" | "file"
	Key    string `json:"key"`
}

// Operation is a single atomic step inside a PlanGroup.
type Operation struct {
	ID          string          `json:"id"`
	Description string          `json:"description"`
	SQL         string          `json:"sql,omitempty"`
	DisplaySQL  string          `json:"display_sql,omitempty"`
	ReverseSQL  string          `json:"reverse_sql,omitempty"`
	TypedOp     *TypedOperation `json:"typed_op,omitempty"`
	SecretRefs  []SecretRef     `json:"secret_refs,omitempty"`
	Destructive bool            `json:"destructive,omitempty"`
}

// PlanGroup groups operations that share a transaction boundary and execution mode.
type PlanGroup struct {
	ID         string      `json:"id"`
	TxMode     TxMode      `json:"tx_mode"`
	Warnings   []string    `json:"warnings,omitempty"`
	Operations []Operation `json:"operations"`
}

// DesiredStateRef identifies the source of truth for the desired schema.
type DesiredStateRef struct {
	Kind string `json:"kind"` // "hcl" | "sql" | "dir" | "external_schema"
	URI  string `json:"uri"`
	Hash string `json:"hash,omitempty"`
}

// PlanOptions controls planning behavior and safety flags.
type PlanOptions struct {
	AllowDestructive bool `json:"allow_destructive,omitempty"`
	AllowLossyCast   bool `json:"allow_lossy_cast,omitempty"`
	NoBackup         bool `json:"no_backup,omitempty"`
	AllowAttach      bool `json:"allow_attach,omitempty"`
	RequireTx        bool `json:"require_tx,omitempty"`
}

// BackupSpec records backup requirements determined during planning.
type BackupSpec struct {
	Required           bool    `json:"required"`
	Strategy           string  `json:"strategy"`
	MinSpaceMultiplier float64 `json:"min_space_multiplier,omitempty"`
	EstimatedLockSecs  float64 `json:"estimated_lock_secs,omitempty"`
}

// LintDiagnostic represents a single static analysis finding attached to a plan.
type LintDiagnostic struct {
	Code     string `json:"code"`
	Severity string `json:"severity"` // "error" | "warning" | "info"
	Message  string `json:"message"`
	Target   string `json:"target,omitempty"`
}

// LintReport aggregates lint findings evaluated during planning.
type LintReport struct {
	Passed      bool             `json:"passed"`
	Diagnostics []LintDiagnostic `json:"diagnostics,omitempty"`
}

// ExecutionPlan is the immutable, hashed contract between planning and execution (REQ-PLN-001).
type ExecutionPlan struct {
	SchemaVersion   string          `json:"schema_version"`
	ToolVersion     string          `json:"tool_version"`
	TargetIdentity  TargetIdentity  `json:"target_identity"`
	FromStateHash   string          `json:"from_state_hash"`
	ToStateHash     string          `json:"to_state_hash"`
	DesiredStateRef DesiredStateRef `json:"desired_state_ref"`
	Options         PlanOptions     `json:"options"`
	BackupSpec      BackupSpec      `json:"backup_spec"`
	LintReport      LintReport      `json:"lint_report"`
	Groups          []PlanGroup     `json:"groups"`
	PlanHash        string          `json:"plan_hash,omitempty"`
}

// ChangeKind classifies a structural diff change.
type ChangeKind string

const (
	ChangeAddSchema     ChangeKind = "add_schema"
	ChangeDropSchema    ChangeKind = "drop_schema"
	ChangeAddTable      ChangeKind = "add_table"
	ChangeDropTable     ChangeKind = "drop_table"
	ChangeModifyTable   ChangeKind = "modify_table"
	ChangeRebuildTable  ChangeKind = "rebuild_table"
	ChangeAddColumn     ChangeKind = "add_column"
	ChangeDropColumn    ChangeKind = "drop_column"
	ChangeModifyColumn  ChangeKind = "modify_column"
	ChangeAddIndex      ChangeKind = "add_index"
	ChangeDropIndex     ChangeKind = "drop_index"
	ChangeAddForeignKey ChangeKind = "add_foreign_key"
	ChangeDropFK        ChangeKind = "drop_foreign_key"
	ChangeAddView       ChangeKind = "add_view"
	ChangeDropView      ChangeKind = "drop_view"
	ChangeAddTrigger    ChangeKind = "add_trigger"
	ChangeDropTrigger   ChangeKind = "drop_trigger"
)

// Change represents a single structural difference between FromState and ToState.
type Change struct {
	Kind        ChangeKind `json:"kind"`
	Schema      string     `json:"schema,omitempty"`
	ObjectName  string     `json:"object_name"`
	ParentName  string     `json:"parent_name,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	Destructive bool       `json:"destructive,omitempty"`
	Payload     any        `json:"payload,omitempty"`
}

// PlanRequest carries the full context required by pkg/diff.GeneratePlan and provider.PlanRenderer (REQ-DIF-002).
type PlanRequest struct {
	ToolVersion     string
	TargetIdentity  TargetIdentity
	FromState       *schema.Realm
	ToState         *schema.Realm
	Changes         []Change
	DesiredStateRef DesiredStateRef
	Options         PlanOptions
	BackupSpec      BackupSpec
	LintReport      LintReport
}

// ApprovalRecord stores a single locally signed approval inside .stratum/approvals.json.
type ApprovalRecord struct {
	PlanHash   string    `json:"plan_hash"`
	DatabaseID string    `json:"database_id"`
	MachineID  string    `json:"machine_id"`
	ApprovedBy string    `json:"approved_by"`
	ApprovedAt time.Time `json:"approved_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Note       string    `json:"note,omitempty"`
	Signature  string    `json:"signature"`
}

// ApprovalFile is the JSON envelope for .stratum/approvals.json (REQ-PLN-006).
type ApprovalFile struct {
	SchemaVersion string           `json:"schema_version"`
	Approvals     []ApprovalRecord `json:"approvals"`
}
