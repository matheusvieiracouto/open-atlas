package turso

import (
	"context"
	"sync/atomic"
	"testing"

	"stratum/pkg/provider"
)

type countingIdentitySession struct {
	provider.Session
	identityCalls atomic.Int32
}

func (c *countingIdentitySession) Identity(ctx context.Context) (provider.TargetIdentity, error) {
	c.identityCalls.Add(1)
	return provider.TargetIdentity{
		Dialect:       "sqlite",
		Engine:        "libsql",
		EngineVersion: "libsql (sqlite 3.45.0)",
	}, nil
}

func TestR5_Turso_IdentityCached(t *testing.T) {
	base := &countingIdentitySession{}
	sess := &session{
		base:     base,
		readOnly: true,
	}
	ctx := context.Background()

	id1, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity 1: %v", err)
	}
	id2, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity 2: %v", err)
	}
	if got := base.identityCalls.Load(); got != 1 {
		t.Fatalf("expected Turso Identity() to cache after 1 probe, got %d calls", got)
	}
	if id1.EngineVersion != id2.EngineVersion {
		t.Fatalf("identity mismatch: %q vs %q", id1.EngineVersion, id2.EngineVersion)
	}
}
