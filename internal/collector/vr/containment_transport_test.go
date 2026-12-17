package vr

import (
	"errors"
	"io"
	"strings"
	"testing"

	c "github.com/oguzhanf/fartex/internal/containment"
)

func TestM6EndpointClientRequiresLedgerNamespace(t *testing.T) {
	for _, bad := range []string{"C.0123456789abcdef", "prefixC_0123456789abcdef", "C_", "C_a.b", "C_a_b", "c_abc", "C_" + strings.Repeat("a", 41)} {
		if got := endpointClient(c.Identity{Endpoint: c.EndpointIdentity{ClientID: bad}}); got != "" {
			t.Errorf("mapped invalid ledger client %q to %q", bad, got)
		}
	}
	if got := endpointClient(c.Identity{Endpoint: c.EndpointIdentity{ClientID: "C_0123456789abcdef"}}); got != goodClient {
		t.Fatalf("mapped enrolled client to %q", got)
	}
}

func TestM6EndpointCollectorReadCatalogueOnly(t *testing.T) {
	const writer = "Fartex.Windows.EndpointContainment"
	const read = "Linux.Sys.Pslist"
	for _, name := range append([]string{
		writer, "Custom." + writer, strings.ToLower(writer), writer + "/Source", writer + ".Extra",
		"Fartex.Windows.Other", "Windows.Remediation.Quarantine", "Windows.Remediation.QuarantineMonitor",
		"Windows.System.Unknown", "Linux.Sys.Pslist ", "Generic.Custom", "Artifact." + read,
	}, hostile...) {
		for _, profile := range []Profile{
			{Artifacts: []string{name}},
			{Artifacts: []string{read, name}},
			{Artifacts: []string{read}, Parameters: map[string]map[string]string{name: {"Invitation": "opaque"}}},
		} {
			assertReadRefused(t, profile)
		}
	}
	assertReadRefused(t, Profile{Artifacts: []string{read}, Parameters: map[string]map[string]string{"Generic.Collectors.File": {"Root": "/"}}})
	r := &fakeRunner{handle: func(q string, _ map[string]string, w io.Writer) (string, error) {
		if q == qCollect {
			lines(w, `{"FlowId":"`+goodFlow+`"}`)
		}
		return "", nil
	}}
	for _, p := range []Profile{
		{Artifacts: []string{read, "Linux.Network.Netstat", "Linux.Sys.Crontab", "Generic.Collectors.File"},
			Parameters: map[string]map[string]string{"Generic.Collectors.File": {"Root": "/", "collectionSpec": "Glob\n/etc/hostname\n"}}},
		{Artifacts: []string{"Windows.System.Pslist", "Windows.Network.Netstat", "Windows.System.TaskScheduler", "Windows.Triage.Targets"},
			Parameters: map[string]map[string]string{"Windows.Triage.Targets": {"Targets": `["EventLogs"]`}}},
	} {
		if got, err := newTestClient(r).StartCollection(t.Context(), goodClient, p, Limits{}); err != nil || got != goodFlow {
			t.Fatalf("read catalogue rejected: %v %q", err, got)
		}
	}
}

func assertReadRefused(t *testing.T, profile Profile) {
	t.Helper()
	r := &fakeRunner{}
	id, err := newTestClient(r).StartCollection(t.Context(), goodClient, profile, Limits{})
	if !errors.Is(err, ErrInvalid) || id != "" || len(r.recorded()) != 0 {
		t.Errorf("collector must refuse %+v before invoking the runner, got %q %v", profile, id, err)
	}
}
