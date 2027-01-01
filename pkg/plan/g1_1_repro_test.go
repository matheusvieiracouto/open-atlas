package plan_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"stratum/pkg/plan"
)

// Reproduces item 14 (Q-010/T-08): Invalid UTF-8 in plan strings must not collide in ComputeHash.
func TestRepro_PlanHashRejectsInvalidUTF8(t *testing.T) {
	p1 := &plan.ExecutionPlan{
		SchemaVersion: plan.SchemaVersion,
		ToolVersion:   "test",
		Groups: []plan.PlanGroup{{
			ID:     "g1",
			TxMode: plan.TxModeAtomicTx,
			Operations: []plan.Operation{{
				ID:  "op1",
				SQL: "SELECT '\xfe'",
			}},
		}},
	}
	p2 := &plan.ExecutionPlan{
		SchemaVersion: plan.SchemaVersion,
		ToolVersion:   "test",
		Groups: []plan.PlanGroup{{
			ID:     "g1",
			TxMode: plan.TxModeAtomicTx,
			Operations: []plan.Operation{{
				ID:  "op1",
				SQL: "SELECT '\xff'",
			}},
		}},
	}
	h1, err1 := plan.ComputeHash(p1)
	h2, err2 := plan.ComputeHash(p2)
	if err1 == nil && err2 == nil && h1 == h2 {
		t.Fatalf("hash collision on invalid UTF-8: %s == %s", h1, h2)
	}
}

// Reproduces item 15 (Q-011/T-09): ApprovalStore must reject ttl<=0, insecure key mode, and tampering with approved_by.
func TestRepro_ApprovalHardening(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), "approval.key")
	store := &plan.ApprovalStore{
		ProjectDir: dir,
		KeyPath:    keyPath,
		MachineID:  "user@host",
		Now:        time.Now,
	}

	if _, err := store.Approve("sha256:aaa", "db1", "alice", "note", 0); err == nil {
		t.Fatalf("expected error for ttl <= 0, got nil")
	}

	rec, err := store.Approve("sha256:bbb", "db1", "alice", "note", time.Hour)
	if err != nil {
		t.Fatalf("Approve failed: %v", err)
	}
	_ = rec

	// Tamper with approved_by in approvals.json
	raw, err := os.ReadFile(store.ApprovalsPath())
	if err != nil {
		t.Fatalf("read approvals: %v", err)
	}
	tampered := string(raw)
	tampered = replaceFirst(tampered, `"alice"`, `"mallory"`)
	if err := os.WriteFile(store.ApprovalsPath(), []byte(tampered), 0o600); err != nil {
		t.Fatalf("write tampered approvals: %v", err)
	}
	if err := store.Verify("sha256:bbb", "db1"); err == nil {
		t.Fatalf("expected Verify to fail after tampering approved_by, got nil")
	}
}

func replaceFirst(s, old, new string) string {
	for i := 0; i+len(old) <= len(s); i++ {
		if s[i:i+len(old)] == old {
			return s[:i] + new + s[i+len(old):]
		}
	}
	return s
}
