//go:build fartex_fake

package main

import (
	"bytes"
	"os"
	"strings"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/fake"
)

// This file is the only place the gateway binary links the fake provider. Build
// with -tags fartex_fake for tests, the exit check, and development. The
// production image is built without the tag.
//
// The file that FARTEX_GATEWAY_FAKE_SCRIPT names is either a JSON list of steps
// (one script, played once, as fake.Load reads it) or a JSON object, a manifest
// that names built-in scripts for runs (see fake_router_dev.go).
func init() {
	loadFake = func(path string) (gateway.Provider, error) {
		if data, err := os.ReadFile(path); err == nil && bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
			return loadManifest(strings.NewReader(string(data)))
		}
		provider, err := fake.Load(path)
		if err != nil {
			return nil, err
		}
		return provider, nil
	}
}
