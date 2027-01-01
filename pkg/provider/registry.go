package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Registry maps URL schemes (e.g. "sqlite", "postgres", "postgresql") to Providers.
type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
}

// NewRegistry creates an empty provider registry.
func NewRegistry() *Registry {
	return &Registry{
		providers: make(map[string]Provider),
	}
}

// Register binds one or more URL schemes to a Provider.
func (r *Registry) Register(p Provider, schemes ...string) error {
	if p == nil {
		return fmt.Errorf("provider: cannot register nil provider")
	}
	if len(schemes) == 0 {
		schemes = []string{p.Name()}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range schemes {
		key := strings.ToLower(strings.TrimSpace(s))
		if key == "" {
			return fmt.Errorf("provider: empty scheme name")
		}
		if key == "atlas" {
			return fmt.Errorf("%w: cannot register atlas:// scheme", ErrOutOfScopeCloud)
		}
		if _, exists := r.providers[key]; exists {
			return fmt.Errorf("provider: scheme %q already registered", key)
		}
		r.providers[key] = p
	}
	return nil
}

// Get returns the Provider registered for the given scheme.
func (r *Registry) Get(scheme string) (Provider, error) {
	key := strings.ToLower(strings.TrimSpace(scheme))
	if key == "atlas" {
		return nil, fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", ErrOutOfScopeCloud)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[key]
	if !ok {
		return nil, fmt.Errorf("provider: no provider registered for scheme %q", scheme)
	}
	return p, nil
}

// List returns all registered schemes in sorted order.
func (r *Registry) List() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.providers))
	for k := range r.providers {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Open resolves the scheme from dsn and opens a Session.
func (r *Registry) Open(ctx context.Context, dsn string, opts OpenOptions) (Session, error) {
	idx := strings.Index(dsn, "://")
	if idx <= 0 {
		return nil, fmt.Errorf("provider: invalid URL (missing scheme://)")
	}
	scheme := dsn[:idx]
	p, err := r.Get(scheme)
	if err != nil {
		return nil, err
	}
	return p.Open(ctx, dsn, opts)
}
