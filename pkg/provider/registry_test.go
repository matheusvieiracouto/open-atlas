package provider_test

import (
	"context"
	"errors"
	"testing"

	"stratum/pkg/provider"
	"stratum/pkg/provider/fake"
)

func TestRegistry_RegisterLookupAndRejectsAtlasScheme(t *testing.T) {
	reg := provider.NewRegistry()
	fp := fake.NewRestrictedBatchProvider()
	if err := reg.Register(fp, "fake-d1", "d1-test"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := reg.Get("fake-d1"); err != nil {
		t.Fatalf("Get(fake-d1): %v", err)
	}
	if got := reg.List(); len(got) != 2 || got[0] != "d1-test" || got[1] != "fake-d1" {
		t.Fatalf("unexpected List(): %v", got)
	}
	if _, err := reg.Get("atlas"); !errors.Is(err, provider.ErrOutOfScopeCloud) {
		t.Fatalf("expected ErrOutOfScopeCloud for atlas scheme, got %v", err)
	}
	if _, err := reg.Open(context.Background(), "atlas://org/app", provider.OpenOptions{}); !errors.Is(err, provider.ErrOutOfScopeCloud) {
		t.Fatalf("expected ErrOutOfScopeCloud for atlas:// URL, got %v", err)
	}
}
