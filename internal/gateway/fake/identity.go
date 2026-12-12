package fake

import "github.com/oguzhanf/fartex/internal/gateway"

// A fake provider has no identity until SetIdentity gives it one. The binding of
// provider state and the qualification report both read the identity, so a fake
// that always had one would change what they do. The dev gateway sets one, so that
// the status of the gateway names a family and a model.

// SetIdentity gives the provider a family and a model id (generic strings, as the
// provider configuration would hold them). It has no address and no credential.
func (p *Provider) SetIdentity(family, model string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	identity := gateway.NewProviderIdentity(family, "", model, "fake")
	p.identity = &identity
}

// Identity implements gateway.IdentityHolder.
func (p *Provider) Identity() (gateway.ProviderIdentity, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.identity == nil {
		return gateway.ProviderIdentity{}, false
	}
	return *p.identity, true
}

// SetIdentity gives the router a family and a model id. See Provider.SetIdentity.
func (r *Router) SetIdentity(family, model string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	identity := gateway.NewProviderIdentity(family, "", model, "fake")
	r.identity = &identity
}

// Identity implements gateway.IdentityHolder.
func (r *Router) Identity() (gateway.ProviderIdentity, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.identity == nil {
		return gateway.ProviderIdentity{}, false
	}
	return *r.identity, true
}

var (
	_ gateway.IdentityHolder = (*Provider)(nil)
	_ gateway.IdentityHolder = (*Router)(nil)
)
