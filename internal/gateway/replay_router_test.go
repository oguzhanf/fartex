package gateway_test

import (
	"context"
	"errors"
	"testing"
	"time"

	g "github.com/oguzhanf/fartex/internal/gateway"
)

const (
	replayCase = "00000000-0000-4000-8000-000000000001"
	replayRun  = "00000000-0000-4000-8000-000000000002"
)

type offlineRecord struct {
	sent, probes int
	drift        bool
}

func (*offlineRecord) Name() string                  { return "replay" }
func (*offlineRecord) ReplayOnly() bool              { return true }
func (*offlineRecord) ReplayScope() (string, string) { return replayCase, replayRun }
func (p *offlineRecord) VerifyReplay(req g.TurnRequest) error {
	if p.drift || g.ValidateProjectedTurn(req) != nil {
		return errors.New("recording drift")
	}
	return nil
}

func (p *offlineRecord) Probe(context.Context) error {
	p.probes++
	return nil
}

func (p *offlineRecord) GenerateTurn(_ context.Context, req g.TurnRequest) (g.TurnResult, error) {
	p.sent++
	return g.TurnResult{StopReason: g.StopEnd, UsageKnown: true, StructuredOutput: []byte(`{"ok":true}`)}, g.ValidateProjectedTurn(req)
}

type addressedRecord struct{ *offlineRecord }

func (addressedRecord) Identity() (g.ProviderIdentity, bool) {
	return g.NewProviderIdentity("replay", "https://invalid.example", "replay"), true
}

func TestM5ReplayRouterBindings(t *testing.T) {
	for _, fault := range []string{"valid", "case", "run", "role", "projection", "changed", "stop", "drift", "endpoint", "wrapped", "budget"} {
		t.Run(fault, func(t *testing.T) {
			b := g.RouteBinding{
				Run:  g.RunReference{ActorID: "fixture", RunID: replayRun, CaseID: replayCase, LeaseGeneration: 1},
				Role: g.AgentRoleLead, RouteID: "fixture", Deadline: time.Now().UTC().Add(time.Minute), RemainingOutput: 512,
				Page: g.ContextPage{Revision: 1, Role: g.AgentRoleLead, Read: "list_evidence", Coverage: "complete"},
			}
			record := &offlineRecord{drift: fault == "drift"}
			var p g.Provider = record
			switch fault {
			case "case":
				b.Run.CaseID = replayRun
			case "run":
				b.Run.RunID = replayCase
			case "role":
				b.Role, b.Page.Role = g.AgentRoleAnalysis, g.AgentRoleAnalysis
			case "endpoint":
				p = addressedRecord{record}
			case "wrapped":
				p = g.RetryProvider(record, g.RetryOptions{})
			case "budget":
				b.RemainingOutput--
			}
			s := &routeStore{b: b, fault: fault}
			r, err := g.NewReplayRouter(s, p)
			if fault == "endpoint" || fault == "wrapped" {
				if err == nil || r != nil {
					t.Fatal("accepted addressed or wrapped replay")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			in := g.RoutedTurn{Run: b.Run, Role: b.Role, TurnID: "fixture-turn", Projection: b.Page}
			if fault == "projection" {
				in.Projection.Coverage = "partial"
			}
			out, err := r.GenerateTurn(t.Context(), in)
			if record.probes != 0 || s.switches != 0 {
				t.Fatal("probed or switched route during replay")
			}
			if fault != "valid" {
				if err == nil || record.sent != 0 || len(s.consumed) != 0 || len(out.StructuredOutput) != 0 {
					t.Fatal("unauthorized recorded turn dispatched")
				}
				if fault == "drift" && len(s.attempts) != 0 {
					t.Fatal("drift reserved a permit")
				}
				return
			}
			req, _ := g.ProjectedTurn(b.Run.RunID, b.Page)
			digest, _ := g.ProjectionDigest(req)
			if err != nil || record.sent != 1 || out.ModelFamily != "replay" || out.ModelID != "replay" ||
				len(s.attempts) != 1 || s.attempts[0].Operation != "replay" || s.attempts[0].Digest != digest ||
				len(s.consumed) != 1 || len(s.receipts) != 1 || s.receipts[0].Disposition != "settled" || s.receipts[0].Provider != "replay" {
				t.Fatalf("unexpected replay admission: %v %+v", err, s)
			}
		})
	}
}
