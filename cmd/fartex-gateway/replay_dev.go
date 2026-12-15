//go:build fartex_fake

package main

import (
	"bytes"
	"errors"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/replay"
)

// Reuse the development build's injection boundary without registering a
// script, environment variable or endpoint. Only an in-process fixture with
// a separate ledger can supply recorded bytes.
func openReplayFixture(db gateway.RouteLedger, raw []byte) (*gateway.Router, *replay.Provider, error) {
	if loadFake == nil {
		return nil, nil, errors.New("development fixture unavailable")
	}
	p, err := replay.Open(bytes.NewReader(raw), replay.OfflinePolicy())
	if err != nil {
		return nil, nil, err
	}
	r, err := gateway.NewReplayRouter(db, p)
	if err != nil {
		return nil, nil, err
	}
	return r, p, nil
}
