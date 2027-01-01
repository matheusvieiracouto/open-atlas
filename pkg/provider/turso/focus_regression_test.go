package turso

import (
	"context"
	"strings"
	"testing"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

func TestTurso_SyncPush_ExecuteTypedOp_EnsureTable_And_LockerUnlock(t *testing.T) {
	const tok = "test-tok-sync-push"
	m := newMockTursoServer(t, tok)
	defer m.srv.Close()

	// Seed an AUTOINCREMENT table so sqlite_sequence exists for OpPreserveSequence restore.
	if _, err := m.db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT); INSERT INTO users (name) VALUES ('ada');`); err != nil {
		t.Fatalf("seed db: %v", err)
	}

	syncCli := &fakeSyncClient{connected: true}
	p := NewWithOptions(m.srv.Client(), nil, nil, 5*time.Second, syncCli)
	t.Setenv("TURSO_AUTH_TOKEN", tok)
	sess, err := p.Open(context.Background(), "turso://"+strings.TrimPrefix(m.srv.URL, "http://")+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	// 1. ExecuteTypedOp(tx=nil, OpRestoreSetting) must Push.
	state := &provider.RuntimeState{
		CapturedSettings: map[string]string{"foreign_keys": "1"},
		Sequences:        map[string]int64{"users": 42},
	}
	if err := sess.Executor().ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpRestoreSetting,
		Target: "foreign_keys",
	}, state); err != nil {
		t.Fatalf("OpRestoreSetting: %v", err)
	}
	if syncCli.pushes.Load() != 1 {
		t.Fatalf("expected 1 push after OpRestoreSetting(tx=nil), got %d", syncCli.pushes.Load())
	}

	// 2. ExecuteTypedOp(tx=nil, OpPreserveSequence phase=restore) must Push.
	if err := sess.Executor().ExecuteTypedOp(context.Background(), nil, plan.TypedOperation{
		Kind:   plan.OpPreserveSequence,
		Target: "users",
		Params: map[string]string{"phase": "restore"},
	}, state); err != nil {
		t.Fatalf("OpPreserveSequence restore: %v", err)
	}
	if syncCli.pushes.Load() != 2 {
		t.Fatalf("expected 2 pushes after OpPreserveSequence(restore, tx=nil), got %d", syncCli.pushes.Load())
	}

	// 3. RevisionStore.EnsureTable(tx=nil) must Push.
	if err := sess.RevisionStore().EnsureTable(context.Background(), nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	if syncCli.pushes.Load() != 3 {
		t.Fatalf("expected 3 pushes after EnsureTable(tx=nil), got %d", syncCli.pushes.Load())
	}

	// 4. Locker.Acquire + unlock must Push on both Acquire and Release.
	unlock, err := sess.Locker().Acquire(context.Background(), "stratum-test-lock", 2*time.Second)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if syncCli.pushes.Load() != 4 {
		t.Fatalf("expected 4 pushes after Acquire, got %d", syncCli.pushes.Load())
	}
	if err := unlock(context.Background()); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if syncCli.pushes.Load() != 5 {
		t.Fatalf("expected 5 pushes after unlock, got %d", syncCli.pushes.Load())
	}
}
