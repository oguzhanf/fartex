package agents_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// noteScript reads the findings and writes one cited note, then ends.
func noteScript(w *world) func(r *rig) {
	return func(r *rig) {
		r.router.AddFunc("one-note", scripted(
			turn(1000, 100, call("c1", "list_findings", map[string]any{"limit": 5})),
			turn(2000, 200, call("c2", "record_note", map[string]any{
				"text": "A command ran on the host.", "certainty": "observed", "citations": []map[string]string{{"kind": "finding", "id": w.A.Finding}}})),
			turn(3000, 300, say("A command ran. Nothing more is shown.")),
		))
	}
}

func TestTheGatewayClientReadsTheModelFromTheStatus(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	client := agents.NewGatewayClient(r.server.URL, r.key)

	status, err := client.Status(context.Background())
	if err != nil || !status.Configured || status.Family != "" || status.Model != "" {
		t.Fatalf("status of a provider with no identity = %+v, %v", status, err)
	}
	r.router.SetIdentity("anthropic", "claude-opus-5-5")
	if status, err = client.Status(context.Background()); err != nil || !status.Configured || status.Family != "anthropic" || status.Model != "claude-opus-5-5" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	r.registry.Set(nil)
	if status, err = client.Status(context.Background()); err != nil || status.Configured {
		t.Fatalf("status of an idle gateway = %+v, %v", status, err)
	}
	// A wrong key is an error with a code, and the code has no text of the gateway.
	_, err = agents.NewGatewayClient(r.server.URL, "not-the-key").Status(context.Background())
	var gerr *agents.GatewayError
	if !errors.As(err, &gerr) || gerr.Code != "unauthorized" {
		t.Fatalf("a wrong key gave %v", err)
	}
	// A gateway that is not there.
	r.server.Close()
	_, err = client.Status(context.Background())
	if !errors.As(err, &gerr) || gerr.Code != "gateway_down" || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("a closed gateway gave %v", err)
	}
}

func TestARunRecordsTheModelThatAnswersItAndItsNotesKeepIt(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	noteScript(w)(r)
	ctx := context.Background()

	r.router.SetIdentity("anthropic", "claude-opus-5-5")
	first, outcome := r.investigate(w.A, "one-note")
	if outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if first.ModelFamily == nil || *first.ModelFamily != "anthropic" || first.ModelID == nil || *first.ModelID != "claude-opus-5-5" {
		t.Fatalf("the first run records %v %v", first.ModelFamily, first.ModelID)
	}

	// The model changes. A new run records the new model. The old run and its note keep theirs.
	r.router.SetIdentity("openai_compatible", "other-model-7")
	second, outcome := r.investigate(w.A, "one-note")
	if outcome.Status != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if second.ModelFamily == nil || *second.ModelFamily != "openai_compatible" || second.ModelID == nil || *second.ModelID != "other-model-7" {
		t.Fatalf("the second run records %v %v", second.ModelFamily, second.ModelID)
	}
	reread, err := w.roles.API.GetAgentRun(ctx, first.ID)
	if err != nil || reread.ModelID == nil || *reread.ModelID != "claude-opus-5-5" {
		t.Fatalf("the first run after the change = %+v, %v", reread, err)
	}
	for runID, want := range map[string]string{first.ID: "claude-opus-5-5", second.ID: "other-model-7"} {
		notes, err := w.roles.API.AgentRunNotes(ctx, w.A.Case.ID, runID, 10)
		if err != nil || len(notes) != 1 || notes[0].ModelID == nil || *notes[0].ModelID != want {
			t.Errorf("notes of run %s = %+v, %v; want model %s", runID, notes, err, want)
		}
	}
	// The model is recorded before the first turn: the model turn is step 1 and the run had no turn yet.
	if n := countRows(t, w, `SELECT count(*) FROM case_events WHERE type = 'agent.run' AND payload->>'model_id' = 'claude-opus-5-5'`); n < 1 {
		t.Errorf("no agent.run event carries the model")
	}
}

// statusFails is a gateway whose status cannot be read.
type statusFails struct{ agents.Gateway }

func (statusFails) Status(context.Context) (agents.GatewayStatus, error) {
	return agents.GatewayStatus{}, &agents.GatewayError{Code: "gateway_down"}
}

func TestARunGoesOnWhenTheModelCannotBeRead(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	noteScript(w)(r)

	// 1. The status call fails.
	r.runner.Gateway = statusFails{r.runner.Gateway}
	run, outcome := r.investigate(w.A, "one-note")
	if outcome.Status != "done" || run.ModelFamily != nil || run.ModelID != nil {
		t.Fatalf("with a failing status: outcome %+v, model %v %v", outcome, run.ModelFamily, run.ModelID)
	}
	notes, err := w.roles.API.AgentRunNotes(context.Background(), w.A.Case.ID, run.ID, 10)
	if err != nil || len(notes) != 1 || notes[0].ModelFamily != nil || notes[0].ModelID != nil {
		t.Fatalf("notes with no model = %+v, %v", notes, err)
	}

	// 2. The gateway answers, but names no model (a provider that does not say which).
	r.runner.Gateway = agents.NewGatewayClient(r.server.URL, r.key)
	run, outcome = r.investigate(w.A, "one-note")
	if outcome.Status != "done" || run.ModelID != nil {
		t.Fatalf("with no identity: outcome %+v, model %v", outcome, run.ModelID)
	}

	// 3. A gateway object that cannot be asked at all (the test gateways of the other tests).
	r.runner.Gateway = turnOnly{r.runner.Gateway}
	run, outcome = r.investigate(w.A, "one-note")
	if outcome.Status != "done" || run.ModelID != nil {
		t.Fatalf("with a gateway that has no status: outcome %+v, model %v", outcome, run.ModelID)
	}
}

// turnOnly hides the Status method of the gateway client.
type turnOnly struct{ g agents.Gateway }

func (t turnOnly) Turn(ctx context.Context, req gateway.TurnRequest, timeout time.Duration) (gateway.TurnResult, error) {
	return t.g.Turn(ctx, req, timeout)
}

// ---- the heartbeat of the gateway ----

type recordedHealth struct{ service, state, detail string }

type healthLog struct {
	mu    sync.Mutex
	rows  []recordedHealth
	fails bool
}

func (h *healthLog) RecordServiceHealth(_ context.Context, service, state, detail string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fails {
		return errors.New("the ledger is down")
	}
	h.rows = append(h.rows, recordedHealth{service, state, detail})
	return nil
}

func (h *healthLog) snapshot() []recordedHealth {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]recordedHealth(nil), h.rows...)
}

type scriptedProbe struct {
	mu      sync.Mutex
	answers []error
	calls   int
}

func (p *scriptedProbe) Status(context.Context) (agents.GatewayStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := min(p.calls, len(p.answers)-1)
	p.calls++
	return agents.GatewayStatus{Configured: true}, p.answers[i]
}

func TestTheGatewayMonitorProbesAtOnceThenEveryIntervalAndWritesTheHeartbeat(t *testing.T) {
	probe := &scriptedProbe{answers: []error{
		nil,
		&agents.GatewayError{Code: "gateway_down"},
		errors.New(`Get "http://10.9.8.7:7790/v1/status": dial tcp 10.9.8.7:7790: connect: refused secret-text`),
		&agents.GatewayError{Code: "unauthorized", Status: 401},
		nil,
	}}
	log := &healthLog{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		agents.MonitorGateway(ctx, probe, log, 20*time.Millisecond, nil)
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for len(log.snapshot()) < 5 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the monitor did not stop when its context ended")
	}
	rows := log.snapshot()
	if len(rows) < 5 {
		t.Fatalf("the monitor wrote %d heartbeats", len(rows))
	}
	want := []recordedHealth{
		{"gateway", "reachable", ""},
		{"gateway", "unreachable", "gateway_down"},
		{"gateway", "unreachable", "gateway_down"},
		{"gateway", "unreachable", "unauthorized"},
		{"gateway", "reachable", ""},
	}
	for i, w := range want {
		if rows[i] != w {
			t.Errorf("heartbeat %d = %+v, want %+v", i, rows[i], w)
		}
	}
	for _, row := range rows {
		if strings.Contains(row.detail, "10.9.8.7") || strings.Contains(row.detail, "secret") {
			t.Errorf("the heartbeat holds text of an error: %q", row.detail)
		}
	}
}

func TestTheGatewayMonitorSurvivesALedgerThatFails(t *testing.T) {
	probe := &scriptedProbe{answers: []error{nil}}
	log := &healthLog{fails: true}
	var logged []string
	var mu sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		agents.MonitorGateway(ctx, probe, log, 10*time.Millisecond, func(format string, args ...any) {
			mu.Lock()
			logged = append(logged, format)
			mu.Unlock()
		})
		close(done)
	}()
	time.Sleep(120 * time.Millisecond)
	log.mu.Lock()
	log.fails = false
	log.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for len(log.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if len(log.snapshot()) == 0 {
		t.Fatal("the monitor did not write once the ledger was back")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logged) == 0 || len(logged) > 3 {
		t.Errorf("a failing ledger was logged %d times, want once (not on every probe)", len(logged))
	}
}

func TestTheGatewayMonitorWritesTheRealHeartbeatAndTheApiReadsIt(t *testing.T) {
	w := newWorld(t, "benign text")
	r := newRig(t, w)
	client := agents.NewGatewayClient(r.server.URL, r.key)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		agents.MonitorGateway(ctx, client, w.roles.Agents, 20*time.Millisecond, nil)
		close(done)
	}()
	waitFor := func(state string) ledger.GatewayHealthView {
		t.Helper()
		var health ledger.GatewayHealthView
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			var err error
			if health, err = w.roles.API.GatewayHealth(ctx); err == nil && health.State == state {
				return health
			}
		}
		t.Fatalf("the api never saw %q, last %+v", state, health)
		return health
	}
	waitFor(ledger.HealthReachable)
	r.server.Close()
	waitFor(ledger.HealthUnreachable)
	cancel()
	<-done
}
