package libsql

import (
	"context"
	"errors"
	"strings"
	"testing"

	"stratum/pkg/provider"
)

func TestR2_TxHandle_RespectsSessionCloseWithoutDeadlock(t *testing.T) {
	srv := newMockHranaServer(t, "tok-r2")
	t.Setenv(EnvAuthTokenPrimary, "tok-r2")

	host := strings.TrimPrefix(srv.httpSrv.URL, "http://")
	p := New()
	sess, err := p.Open(context.Background(), "libsql://"+host+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	tx, err := sess.Executor().BeginAtomic(context.Background())
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	// Closing session while a tx handle is open must not deadlock.
	if err := sess.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Subsequent operations on tx must return ErrSessionClosed cleanly.
	if err := tx.Exec(context.Background(), "SELECT 1"); !errors.Is(err, provider.ErrSessionClosed) {
		t.Fatalf("expected ErrSessionClosed on Exec after Close, got %v", err)
	}
	if err := tx.Commit(context.Background()); !errors.Is(err, provider.ErrSessionClosed) {
		t.Fatalf("expected ErrSessionClosed on Commit after Close, got %v", err)
	}
}
