package gateway

import "sync"

// Registry publishes one provider at a time. Calls already in progress keep
// using the provider they acquired before a replacement.
type Registry struct {
	mu       sync.RWMutex
	provider Provider
}

func NewRegistry(provider Provider) *Registry {
	return &Registry{provider: provider}
}

func (r *Registry) Provider() Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.provider
}

func (r *Registry) Set(provider Provider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.provider = provider
}
