package main

import (
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/fake"
)

// enableFake lets one test use fake scripts. The production binary has no such
// loader: loadFake is nil unless the build has the fartex_fake tag.
func enableFake(t *testing.T) {
	t.Helper()
	previous := loadFake
	loadFake = func(path string) (gateway.Provider, error) {
		provider, err := fake.Load(path)
		if err != nil {
			return nil, err
		}
		return provider, nil
	}
	t.Cleanup(func() { loadFake = previous })
}
