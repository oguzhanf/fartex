//go:build fartex_fake

package main

import (
	"os"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

type offlineLedger struct{ gateway.RouteLedger }

func TestM5ReplayDevIsolation(t *testing.T) {
	raw, err := os.ReadFile("../../internal/gateway/replay/testdata/readonly-run.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	router, recording, err := openReplayFixture(offlineLedger{}, raw)
	if err != nil || router == nil || recording == nil || gateway.NewRegistry(recording).Provider() != nil {
		t.Fatalf("development replay was not isolated: %v", err)
	}
	if _, _, err := openReplayFixture(offlineLedger{}, []byte("{}")); err == nil {
		t.Fatal("invalid replay admitted")
	}
	if _, err := loadFake("../../internal/gateway/replay/testdata/readonly-run.v1.json"); err == nil {
		t.Fatal("file-based live loader accepted a recording")
	}
}
