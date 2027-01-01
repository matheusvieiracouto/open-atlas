package conformance_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/conformance"
	"stratum/pkg/schema"
)

type noopHooks struct{}

func (noopHooks) NormalizeType(r string) (string, error)    { return r, nil }
func (noopHooks) NormalizeDefault(e string) (string, error) { return e, nil }
func (noopHooks) NeedsTableRebuild(_, _ *schema.Table, _ plan.Capabilities) (bool, string) {
	return false, ""
}

type noopRenderer struct{}

func (noopRenderer) RenderGroups(_ context.Context, _ plan.PlanRequest) ([]plan.PlanGroup, error) {
	return nil, nil
}

type defectiveProvider struct {
	nilLockerExecutor bool
}

func (d defectiveProvider) Name() string                  { return "defective" }
func (d defectiveProvider) Dialect() string               { return "defective" }
func (d defectiveProvider) DiffHooks() provider.DiffHooks { return noopHooks{} }
func (d defectiveProvider) PlanRenderer() provider.PlanRenderer {
	return noopRenderer{}
}
func (d defectiveProvider) Open(_ context.Context, _ string, _ provider.OpenOptions) (provider.Session, error) {
	return defectiveSession{nilLockerExecutor: d.nilLockerExecutor}, nil
}

type defectiveSession struct {
	nilLockerExecutor bool
}

func (s defectiveSession) Identity(_ context.Context) (plan.TargetIdentity, error) {
	return plan.TargetIdentity{Dialect: "defective", Engine: "defective", DatabaseID: "def1"}, nil
}
func (s defectiveSession) Inspector() provider.Inspector           { return s }
func (s defectiveSession) Executor() provider.Executor             { return nil }
func (s defectiveSession) Locker() provider.Locker                 { return nil }
func (s defectiveSession) BackupProvider() provider.BackupProvider { return nil }
func (s defectiveSession) RevisionStore() provider.RevisionStore   { return s }
func (s defectiveSession) LockOwnerConnID() string                 { return "" }
func (s defectiveSession) Close(_ context.Context) error           { return nil }

func (s defectiveSession) InspectRealm(_ context.Context, _ provider.InspectOptions) (*schema.Realm, error) {
	return &schema.Realm{}, nil
}
func (s defectiveSession) InspectSchema(_ context.Context, name string, _ provider.InspectOptions) (*schema.Schema, error) {
	return &schema.Schema{Name: name}, nil
}
func (s defectiveSession) IsEmptyForDev(_ context.Context) (bool, error) { return true, nil }

func (s defectiveSession) EnsureTable(_ context.Context, _ provider.TxHandle) error { return nil }
func (s defectiveSession) ListRevisions(_ context.Context) ([]provider.Revision, error) {
	return nil, nil
}
func (s defectiveSession) ListRevisionsTx(_ context.Context, _ provider.TxHandle) ([]provider.Revision, error) {
	return nil, nil
}

func (s defectiveSession) RecordApplied(_ context.Context, _ provider.TxHandle, _ provider.Revision) error {
	return nil
}
func (s defectiveSession) RecordInProgress(_ context.Context, _ provider.Revision) error { return nil }
func (s defectiveSession) RecordStepApplied(_ context.Context, _ string, _ int, _ string, _ int64) error {
	return nil
}
func (s defectiveSession) RecordStepAppliedTx(_ context.Context, _ provider.TxHandle, _ provider.Revision, _ string) error {
	return nil
}

func (s defectiveSession) RecordFailure(_ context.Context, _ provider.Revision) error { return nil }

type noopExecLockerSession struct{ defectiveSession }

func (s noopExecLockerSession) Executor() provider.Executor { return noopExec{} }
func (s noopExecLockerSession) Locker() provider.Locker     { return noopLock{} }

type noopExec struct{}

func (noopExec) BeginAtomic(_ context.Context) (provider.TxHandle, error) { return nil, nil }
func (noopExec) ExecNonTx(_ context.Context, _ string, _ ...any) error    { return nil }
func (noopExec) ExecuteTypedOp(_ context.Context, _ provider.TxHandle, _ plan.TypedOperation, _ *provider.RuntimeState) error {
	return nil
}
func (noopExec) DiscardMigrationConn() error { return nil }

type rejectingExec struct{ noopExec }

func (rejectingExec) ExecuteTypedOp(_ context.Context, _ provider.TxHandle, op plan.TypedOperation, _ *provider.RuntimeState) error {
	return errors.New("unsupported op: " + string(op.Kind))
}

type noopLock struct{}

func (noopLock) Acquire(_ context.Context, _ string, _ time.Duration) (provider.UnlockFunc, error) {
	return func(context.Context) error { return nil }, nil
}
func (noopLock) ProbeActiveLock(_ context.Context, _ int64) (bool, provider.UnlockFunc, error) {
	return false, nil, provider.ErrLockUnsupported
}

type fakeLockSession struct{ noopExecLockerSession }

func (s fakeLockSession) Executor() provider.Executor { return rejectingExec{} }

type fakeLockProvider struct{ defectiveProvider }

func (fakeLockProvider) Open(_ context.Context, _ string, _ provider.OpenOptions) (provider.Session, error) {
	return fakeLockSession{}, nil
}

type hidingInspectorSession struct{ fakeLockSession }

func (hidingInspectorSession) InspectRealm(_ context.Context, _ provider.InspectOptions) (*schema.Realm, error) {
	return &schema.Realm{
		Schemas: []*schema.Schema{
			{Name: "main", Tables: []*schema.Table{{Name: "users"}}},
		},
	}, nil
}
func (hidingInspectorSession) IsEmptyForDev(_ context.Context) (bool, error) { return true, nil }

type hidingInspectorProvider struct{ defectiveProvider }

func (hidingInspectorProvider) Open(_ context.Context, _ string, _ provider.OpenOptions) (provider.Session, error) {
	return hidingInspectorSession{}, nil
}

type noopAllProvider struct{ defectiveProvider }

func (noopAllProvider) Open(_ context.Context, _ string, _ provider.OpenOptions) (provider.Session, error) {
	return noopExecLockerSession{}, nil
}

func TestConformance_RejectsNilLockerAndExecutor(t *testing.T) {
	if err := conformance.Check(defectiveProvider{nilLockerExecutor: true}, "", provider.OpenOptions{}); err == nil {
		t.Fatalf("expected conformance.Check to reject provider with nil Locker/Executor")
	}
}

func TestConformance_RejectsNoopExecuteTypedOp(t *testing.T) {
	if err := conformance.Check(noopAllProvider{}, "", provider.OpenOptions{}); err == nil {
		t.Fatalf("expected conformance.Check to reject provider with noop ExecuteTypedOp")
	}
}

func TestConformance_RejectsFakeLock(t *testing.T) {
	if err := conformance.Check(fakeLockProvider{}, "", provider.OpenOptions{}); err == nil {
		t.Fatalf("expected conformance.Check to reject provider with fake non-exclusive lock")
	}
}

func TestConformance_RejectsInconsistentIsEmptyForDev(t *testing.T) {
	if err := conformance.Check(hidingInspectorProvider{}, "", provider.OpenOptions{}); err == nil {
		t.Fatalf("expected conformance.Check to reject provider claiming empty while tables exist")
	}
}
