package turso

import (
	"context"
	"errors"
	"strings"
	"testing"

	"stratum/pkg/provider"
)

func TestAudit_G11_SyncPushAmbiguousStepOnCommitAndNonTx(t *testing.T) {
	mock := newMockTursoServer(t, "")
	host := strings.TrimPrefix(mock.srv.URL, "http://")
	ctx := context.Background()

	// 1. Push fails after Commit -> must wrap provider.ErrAmbiguousStep.
	sc := &fakeSyncClient{connected: true, pushErr: errors.New("sync upload timeout")}
	p := NewWithOptions(nil, nil, nil, 0, sc)
	sess, err := p.Open(ctx, "turso://"+host+"?tls=0&sync=true", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec(ctx, `CREATE TABLE push_fail (id INT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("expected ErrAmbiguousStep when Push fails after Commit, got %v", err)
	}
	// Second Commit must fail closed cleanly (not panic or re-commit).
	if err := tx.Commit(ctx); err == nil {
		t.Fatal("expected error on double Commit")
	}

	// 2. Push fails after ExecNonTx -> must wrap provider.ErrAmbiguousStep.
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE non_tx_tbl (id INT PRIMARY KEY)`); !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("expected ErrAmbiguousStep when Push fails after ExecNonTx, got %v", err)
	}
}

func TestAudit_G11_ReadOnlyIdentityAndLockerRevisionOfflineGuards(t *testing.T) {
	mock := newMockTursoServer(t, "")
	host := strings.TrimPrefix(mock.srv.URL, "http://")
	ctx := context.Background()

	// 1. ReadOnly session allows Identity without hitting server when offline, and blocks writes.
	offline := &fakeSyncClient{connected: false}
	pOff := NewWithOptions(nil, nil, nil, 0, offline)
	sRO, err := pOff.Open(ctx, "turso://"+host+"?tls=0&sync=true", provider.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sRO.Identity(ctx); err != nil {
		t.Fatalf("Identity on offline sync replica should return static capabilities cleanly, got %v", err)
	}
	if _, err := sRO.Locker().Acquire(ctx, "mig", 0); !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("Locker.Acquire on read-only session expected ErrUnsupportedObject, got %v", err)
	}
	if err := sRO.Executor().ExecNonTx(ctx, "CREATE TABLE ro (id INT)"); !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("ExecNonTx on read-only session expected ErrUnsupportedObject, got %v", err)
	}
	_ = sRO.Close(ctx)

	// 2. Read-write offline SyncClient must block Locker and RevisionStore with ErrDevGuardBlocked without hitting server.
	sOff, err := pOff.Open(ctx, "turso://"+host+"?tls=0&sync=true", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sOff.Locker().Acquire(ctx, "mig", 0); !errors.Is(err, provider.ErrDevGuardBlocked) {
		t.Fatalf("Locker.Acquire on offline sync replica expected ErrDevGuardBlocked, got %v", err)
	}
	if _, err := sOff.RevisionStore().ListRevisions(ctx); !errors.Is(err, provider.ErrDevGuardBlocked) {
		t.Fatalf("RevisionStore.ListRevisions on offline sync replica expected ErrDevGuardBlocked, got %v", err)
	}
	if mock.hits.Load() != 0 {
		t.Fatalf("offline sync replica hit remote server %d times", mock.hits.Load())
	}

	// 3. After Close, Locker, RevisionStore, and DiscardMigrationConn must return ErrSessionClosed.
	if err := sOff.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := sOff.Locker().Acquire(ctx, "mig", 0); !errors.Is(err, provider.ErrSessionClosed) {
		t.Fatalf("expected ErrSessionClosed from Locker after Close, got %v", err)
	}
	if _, err := sOff.RevisionStore().ListRevisions(ctx); !errors.Is(err, provider.ErrSessionClosed) {
		t.Fatalf("expected ErrSessionClosed from RevisionStore after Close, got %v", err)
	}
	if err := sOff.Executor().DiscardMigrationConn(); !errors.Is(err, provider.ErrSessionClosed) {
		t.Fatalf("expected ErrSessionClosed from DiscardMigrationConn after Close, got %v", err)
	}
}

func TestReview1_Turso_SyncPushOnLockAndRevisionsAndSyncURLScheme(t *testing.T) {
	if _, err := ParseDSN("turso://db.turso.io?sync_url=ftp://evil.example.com"); err == nil {
		t.Fatal("expected error for unsupported sync_url scheme")
	}

	mock := newMockTursoServer(t, "")
	host := strings.TrimPrefix(mock.srv.URL, "http://")
	ctx := context.Background()

	sc := &fakeSyncClient{connected: true}
	p := NewWithOptions(nil, nil, nil, 0, sc)
	sess, err := p.Open(ctx, "turso://"+host+"?tls=0&sync=true", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
		t.Fatal(err)
	}

	unlock, err := sess.Locker().Acquire(ctx, "mig", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock(ctx)
	if sc.pushes.Load() < 1 {
		t.Fatalf("expected Push after Acquire, got %d", sc.pushes.Load())
	}

	prev := sc.pushes.Load()
	if err := sess.RevisionStore().RecordInProgress(ctx, provider.Revision{Version: "20260101", Total: 2}); err != nil {
		t.Fatal(err)
	}
	if sc.pushes.Load() <= prev {
		t.Fatal("expected Push after RecordInProgress")
	}

	prev = sc.pushes.Load()
	if err := sess.RevisionStore().RecordStepApplied(ctx, "20260101", 1, "h1", 10); err != nil {
		t.Fatal(err)
	}
	if sc.pushes.Load() <= prev {
		t.Fatal("expected Push after RecordStepApplied")
	}

	prev = sc.pushes.Load()
	if err := sess.RevisionStore().RecordFailure(ctx, provider.Revision{Version: "20260101", Error: "boom"}); err != nil {
		t.Fatal(err)
	}
	if sc.pushes.Load() <= prev {
		t.Fatal("expected Push after RecordFailure")
	}
}

func TestReview2_Turso_ReadOnlyBlocksEnsureTableAndRecordApplied(t *testing.T) {
	mock := newMockTursoServer(t, "")
	host := strings.TrimPrefix(mock.srv.URL, "http://")
	ctx := context.Background()

	p := New()
	sess, err := p.Open(ctx, "turso://"+host+"?tls=0", provider.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if err := sess.RevisionStore().EnsureTable(ctx, nil); !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for EnsureTable on read-only turso, got %v", err)
	}
	if err := sess.RevisionStore().RecordApplied(ctx, nil, provider.Revision{Version: "20260101"}); !errors.Is(err, provider.ErrUnsupportedObject) {
		t.Fatalf("expected ErrUnsupportedObject for RecordApplied on read-only turso, got %v", err)
	}
}
