package replay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/replay"
)

type networkTripwire struct{ calls atomic.Int32 }

func (n *networkTripwire) Read([]byte) (int, error) {
	n.calls.Add(1)
	return 0, errors.New("active reader")
}

func (n *networkTripwire) RoundTrip(*http.Request) (*http.Response, error) {
	n.calls.Add(1)
	return nil, errors.New("network unavailable")
}

func TestM5ReplayScopeAndFormat(t *testing.T) {
	raw, err := os.ReadFile("testdata/readonly-run.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var trap networkTripwire
	transport, resolver := http.DefaultTransport, net.DefaultResolver
	t.Cleanup(func() { http.DefaultTransport, net.DefaultResolver = transport, resolver })
	http.DefaultTransport = &trap
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		trap.calls.Add(1)
		return nil, errors.New("unexpected lookup")
	}}
	policy := replay.OfflinePolicy()
	open := func() *replay.Provider {
		t.Helper()
		p, err := replay.Open(bytes.NewReader(raw), policy)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := open()
	if p.Name() != "replay" || p.Probe(t.Context()) != nil || p.Complete() == nil {
		t.Fatal("unexpected initial state")
	}
	for _, provider := range []gateway.Provider{p, gateway.RetryProvider(p, gateway.RetryOptions{})} {
		r := gateway.NewRegistry(provider)
		if r.Provider() != nil {
			t.Fatal("live constructor admitted replay")
		}
		r.Set(provider)
		if r.Provider() != nil {
			t.Fatal("live replacement admitted replay")
		}
	}
	for _, change := range []func(*replay.Policy){
		func(p *replay.Policy) { p.CaseID = "00000000-0000-4000-8000-000000000099" },
		func(p *replay.Policy) { p.Lane = "live" },
		func(p *replay.Policy) { p.Projection++ },
		func(p *replay.Policy) { p.PlaybookDigest = strings.Repeat("a", 64) },
		func(p *replay.Policy) { p.CaseRevision++ },
	} {
		altered := policy
		change(&altered)
		if _, err := replay.Open(bytes.NewReader(raw), altered); err == nil {
			t.Fatal("accepted other case, revision or policy")
		}
	}
	if _, err := replay.Open(&trap, policy); err == nil {
		t.Fatal("active reader admitted")
	}
	reject := func(data []byte) {
		t.Helper()
		if _, err := replay.Open(bytes.NewReader(data), policy); err == nil {
			t.Fatal("accepted drifted recording")
		}
	}
	for _, mutation := range [][2]string{
		{"synthetic-offline", "live"}, {`"lead"`, `"analysis"`},
		{`"request_digest": "`, `"request_digest": "!`},
		{"557cb549", "057cb549"}, {"04efdec9", "04efdec8"}, {"e3456bc1", "e3456bc2"},
		{`"input": 17`, `"input": 18`}, {"list_collections", "case_summary"},
		{`"outcome":`, `"provider_state": {}, "outcome":`},
		{`"lane":`, `"lane":"live","lane":`}, {`"turns":`, `"endpoint":"http://invalid","turns":`},
	} {
		data := bytes.Replace(raw, []byte(mutation[0]), []byte(mutation[1]), 1)
		if bytes.Equal(data, raw) {
			t.Fatal("fixture mutation did not apply")
		}
		reject(data)
	}
	reject(append(bytes.Clone(raw), []byte("{}")...))
	reject(append(bytes.Clone(raw), bytes.Repeat([]byte(" "), 65536)...))
	var corpus struct {
		Turns []struct {
			Page gateway.ContextPage `json:"projection"`
		} `json:"turns"`
	}
	if json.Unmarshal(raw, &corpus) != nil || len(corpus.Turns) != 2 {
		t.Fatal("invalid corpus")
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatal("invalid envelope")
	}
	var turns []json.RawMessage
	if json.Unmarshal(doc["turns"], &turns) != nil {
		t.Fatal("invalid attempts")
	}
	for _, seq := range [][]json.RawMessage{turns[:1], append(turns, turns[1]), {turns[1], turns[0]}} {
		doc["turns"], _ = json.Marshal(seq)
		data, _ := json.Marshal(doc)
		reject(data)
	}
	req := func(index int) gateway.TurnRequest {
		r, err := gateway.ProjectedTurn(policy.RunID, corpus.Turns[index].Page)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, change := range []func(*gateway.TurnRequest){
		func(r *gateway.TurnRequest) { r.System += " changed" },
		func(r *gateway.TurnRequest) { r.RunID = policy.CaseID },
		func(r *gateway.TurnRequest) { r.Messages[0].Blocks[0].State = json.RawMessage("{}") },
		func(r *gateway.TurnRequest) { *r = req(1) },
	} {
		bad := req(0)
		change(&bad)
		other := open()
		if _, err := other.GenerateTurn(t.Context(), bad); err == nil || other.VerifyReplay(req(0)) == nil {
			t.Fatal("request drift did not terminate replay")
		}
	}
	for i, stop := range []gateway.StopReason{gateway.StopEnd, gateway.StopRefused} {
		out, err := p.GenerateTurn(t.Context(), req(i))
		if err != nil || !out.UsageKnown || out.StopReason != stop || out.Usage.InputTokens != 17+i {
			t.Fatalf("turn %d: %+v %v", i, out, err)
		}
	}
	if p.Complete() != nil {
		t.Fatal("complete sequence rejected")
	}
	if _, err := p.GenerateTurn(t.Context(), req(0)); err == nil || p.Complete() == nil {
		t.Fatal("extra request did not invalidate replay")
	}
	if trap.calls.Load() != 0 {
		t.Fatal("replay invoked HTTP, DNS or an active reader")
	}
}
