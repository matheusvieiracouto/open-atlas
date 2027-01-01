package turso

import (
	"context"
	"errors"
	"fmt"

	"stratum/pkg/provider"
)

// ErrSyncOffline is returned when Turso Sync CDC is configured but the replica is offline (TRS-04).
var ErrSyncOffline = errors.New("stratum: turso sync replica is offline; pull required before inspect or migrate")

// SyncClient abstracts Turso Sync CDC synchronization (Pull before inspect/migrate, Push after commit — TRS-04).
type SyncClient interface {
	Pull(ctx context.Context) error
	Push(ctx context.Context) error
	IsConnected(ctx context.Context) bool
}

// EnsureSyncedBeforeOp enforces TRS-04 (REQ-TRS-004): when Turso Sync CDC is active,
// blocks operations on offline/stale replicas and executes a mandatory Pull() before
// inspecting or migrating the database.
func EnsureSyncedBeforeOp(ctx context.Context, sc SyncClient, opName string) error {
	if sc == nil {
		return nil
	}
	if !sc.IsConnected(ctx) {
		return fmt.Errorf("%w: %w (operation %q blocked to prevent migrating stale replica — TRS-04)", provider.ErrDevGuardBlocked, ErrSyncOffline, opName)
	}
	if err := sc.Pull(ctx); err != nil {
		return fmt.Errorf("%w: turso sync pull failed before %q (TRS-04): %v", provider.ErrDevGuardBlocked, opName, err)
	}
	return nil
}
