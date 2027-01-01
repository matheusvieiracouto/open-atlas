package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"stratum/pkg/provider"
)

func TestSQLite_RebuildVerify_CollationChange_Lossless(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "collation.db")
	p := New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	s := sess.(*session)
	if _, err := s.migConn.ExecContext(ctx, `
		CREATE TABLE items (id INTEGER PRIMARY KEY, label TEXT COLLATE NOCASE);
		INSERT INTO items (id, label) VALUES (1, 'alpha'), (2, 'ALPHA'), (3, 'Beta');
		CREATE TABLE items_new (id INTEGER PRIMARY KEY, label TEXT COLLATE BINARY);
		INSERT INTO items_new (id, label) SELECT id, label FROM items;
	`); err != nil {
		t.Fatalf("setup tables: %v", err)
	}

	if err := verifyRebuildExpected(ctx, s.migConn, "items", "items_new", []string{"label", "id"}, false); err != nil {
		t.Fatalf("expected lossless collation change to pass verifyRebuildExpected, got: %v", err)
	}
}

func TestSQLite_BusyTimeout_ZeroViaNanosecond(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "busy0.db")
	p := New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{BusyTimeout: time.Nanosecond})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	s := sess.(*session)
	var bt int64
	if err := s.migConn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&bt); err != nil {
		t.Fatalf("PRAGMA busy_timeout: %v", err)
	}
	if bt != 0 {
		t.Fatalf("expected busy_timeout=0, got %d", bt)
	}
}
