package plan_test

import (
	"path/filepath"
	"testing"
	"time"

	"stratum/pkg/plan"
)

// A11: ApprovalStore must refuse unverified-cluster DatabaseIDs and instruct --expect-plan-hash.
func TestG12_A11_RejectUnverifiedClusterID(t *testing.T) {
	store := &plan.ApprovalStore{
		ProjectDir: t.TempDir(),
		KeyPath:    filepath.Join(t.TempDir(), "local.key"),
		MachineID:  "user@host",
		Now:        time.Now,
	}
	if _, err := store.Approve("sha256:abc", "pg:unverified-cluster:oid:16384", "alice", "note", time.Hour); err == nil {
		t.Fatalf("A11: Approve accepted unverified-cluster DatabaseID!")
	}
	if err := store.Verify("sha256:abc", "pg:unverified-cluster:oid:16384"); err == nil {
		t.Fatalf("A11: Verify accepted unverified-cluster DatabaseID!")
	}
}
