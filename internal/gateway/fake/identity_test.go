package fake

import (
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// A fake has no identity until a test or the dev gateway gives it one: the
// binding of provider state and the qualification report read the identity, and a
// fake that always had one would change them.
func TestFakesHaveNoIdentityUntilOneIsSet(t *testing.T) {
	router := NewRouter()
	if _, ok := gateway.IdentityOf(router); ok {
		t.Error("a new router reports an identity")
	}
	provider, err := New(strings.NewReader(`[{"result":{"blocks":[{"kind":"text","text":"x"}],"stop_reason":"end"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := gateway.IdentityOf(provider); ok {
		t.Error("a new script fake reports an identity")
	}

	router.SetIdentity("family_x", "fake-model-1")
	provider.SetIdentity("family_x", "fake-model-1")
	for name, p := range map[string]gateway.Provider{"router": router, "script": provider} {
		identity, ok := gateway.IdentityOf(p)
		if !ok || identity.Family != "family_x" || identity.Model != "fake-model-1" || identity.Fingerprint == "" || identity.BaseURL != "" {
			t.Errorf("%s identity = %+v, %v", name, identity, ok)
		}
	}
}
