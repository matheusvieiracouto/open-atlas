package turso

import (
	"context"
	"strings"

	"stratum/pkg/provider"
)

// EngineCapabilities summarizes the runtime capabilities detected on a Turso (turso-db) target (TRS-03).
type EngineCapabilities struct {
	EngineVersion string
	ForeignKeys   bool
	StandardIdx   bool
	Views         bool
	Triggers      bool
	MVCC          bool
}

// DetectCapabilities probes the connected Turso database without issuing write transactions
// (safe for ReadOnly sessions and offline sync replicas — TRS-01, TRS-03).
func DetectCapabilities(ctx context.Context, base provider.Session, readOnly bool, syncClient SyncClient) EngineCapabilities {
	caps := EngineCapabilities{
		EngineVersion: "turso-db-hrana-v2",
		ForeignKeys:   true,
		StandardIdx:   true,
		Views:         true,
		Triggers:      true,
		MVCC:          false,
	}
	if base == nil {
		return caps
	}
	// If Sync CDC is configured and offline, do not hit remote server from Identity().
	if syncClient != nil && !syncClient.IsConnected(ctx) {
		return caps
	}
	if id, err := base.Identity(ctx); err == nil && strings.TrimSpace(id.EngineVersion) != "" {
		ver := strings.Replace(id.EngineVersion, "libsql", EngineName, 1)
		caps.EngineVersion = ver
	}
	// Only probe journal_mode via BeginAtomic when not ReadOnly (avoids BEGIN IMMEDIATE on RO sessions).
	if !readOnly {
		if tx, err := base.Executor().BeginAtomic(ctx); err == nil {
			defer func() { _ = tx.Rollback(ctx) }()
			var jm string
			if err := tx.QueryRow(ctx, "PRAGMA journal_mode").Scan(&jm); err == nil {
				if strings.EqualFold(strings.TrimSpace(jm), "mvcc") {
					caps.MVCC = true
				}
			}
		}
	}
	return caps
}
