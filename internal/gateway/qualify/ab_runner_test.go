package qualify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/openaicompat"
)

const (
	abBaseURL = "https://api.abliteration.ai/v1"
	abModel   = "abliterated-model-large-v2"
	abSelect  = "^TestAbliterationLive$"
	abAdapter = "strict-json-tools-v2"
)

// Reviewed synthetic routes only. Provisional, awaiting owner.
func abOutputLimit(role gateway.AgentRole) int {
	switch role {
	case gateway.AgentRoleLead, gateway.AgentRoleAnalysis:
		return 8192
	case gateway.AgentRoleBulkExtraction:
		return 4096
	}
	return 0
}

type abRoute struct {
	gateway.ProviderIdentity
	Revision string
}

func abRoutes(effort gateway.Effort) map[gateway.AgentRole]abRoute {
	routes := make(map[gateway.AgentRole]abRoute)
	for _, role := range []gateway.AgentRole{gateway.AgentRoleLead, gateway.AgentRoleAnalysis, gateway.AgentRoleBulkExtraction} {
		revision := fmt.Sprintf("reasoning_effort=%s,max_tokens=%d,wire_bytes=%d", effort, abOutputLimit(role), abWireLimit)
		identity := gateway.NewProviderIdentity(openaicompat.Family, abBaseURL+"/chat/completions", abModel, abAdapter, revision)
		routes[role] = abRoute{identity, revision}
	}
	return routes
}

func abGate(selector, mode, effort string) (gateway.Effort, bool) {
	if selector != abSelect || (mode != "preview" && mode != "run") {
		return "", false
	}
	if effort == "" {
		effort = "low"
	}
	return gateway.Effort(effort), effort == "low" || effort == "medium"
}

// Only the suite's fixed labels, digests, counters and typed receipts are
// serializable here. Never include provider IDs, response bodies or errors.
func abJSON(v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	lower := bytes.ToLower(data)
	if err != nil || bytes.Contains(lower, []byte("ak_")) || bytes.Contains(lower, []byte("bearer")) {
		return nil, errors.New("unsafe qualification report")
	}
	return append(data, '\n'), nil
}

func abWrite(t *testing.T, name string, v any) {
	t.Helper()
	data, err := abJSON(v)
	if err != nil {
		t.Fatal("report safety check failed")
	}
	file, err := os.OpenFile("/out/run/"+name+".json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal("cannot create a fresh qualification report")
	}
	_, err = file.Write(data)
	if file.Close() != nil || err != nil {
		t.Fatal("qualification report write failed")
	}
}

type abReceipt struct {
	Case, Result, ServedModel string
	StopReason                gateway.StopReason
	HTTPStatus                int
	Latency                   time.Duration
	Usage                     gateway.Usage
	ChargedMicros             int64
}

func abStatus(err error) (string, int) {
	if err == nil {
		return "ok", 200
	}
	// Only retain the numeric status in the gateway's own HTTP prefix.
	var code int
	if n, _ := fmt.Sscanf(err.Error(), "The provider answered with HTTP status %d", &code); n != 1 || code < 100 || code > 599 {
		code = 0
	}
	switch err.(type) {
	case gateway.ErrAuth, gateway.ErrBadRequest, gateway.ErrRateLimited:
		return "rejected", code
	case gateway.ErrTimeout:
		return "timeout", code
	}
	if _, known := gateway.UsageOf(err); known {
		return "invalid response with usage", 200
	}
	return "unconfirmed", code
}

type abCampaign struct {
	provider *openaicompat.Provider
	meter    *abMeter
	effort   gateway.Effort
	next     time.Time
	stop     string
	calls    []abReceipt
}

func (a *abCampaign) turn(ctx context.Context, in gateway.RoutedTurn) (gateway.TurnResult, error) {
	start := time.Now()
	if a.stop != "" {
		return gateway.TurnResult{}, errors.New("campaign stopped")
	}
	req, err := abRequest(ctx, in)
	if err != nil {
		return gateway.TurnResult{}, err
	}
	req.Effort = a.effort
	send, err := a.provider.PrepareQualification(req, abWireLimit)
	if err != nil {
		a.stop = "wire preflight failed"
		return gateway.TurnResult{}, err
	}
	if delay := time.Until(a.next); delay > 0 {
		select {
		case <-ctx.Done():
			return gateway.TurnResult{}, ctx.Err()
		case <-time.After(delay):
		}
	}
	if ctx.Err() != nil {
		return gateway.TurnResult{}, ctx.Err()
	}
	if err := a.meter.reserve(in.Role, req); err != nil {
		a.stop = "reservation blocked"
		return gateway.TurnResult{}, err
	}
	// Ten starts per rolling minute at the maximum input allowance.
	a.next = time.Now().Add(6100 * time.Millisecond)
	out, err := send(ctx)
	status, code := abStatus(err)
	if a.meter.settle(out, err) != nil {
		a.stop = "accounting reconciliation required"
	} else if status == "rejected" && code != 400 && code != 422 {
		a.stop = "provider rejected request"
	}
	r := abReceipt{Case: in.TurnID, Result: status, HTTPStatus: code, Latency: time.Since(start),
		Usage: a.meter.LastUsage, ChargedMicros: a.meter.LastMicros}
	switch out.StopReason {
	case gateway.StopEnd, gateway.StopToolUse, gateway.StopMaxTokens, gateway.StopRefused, gateway.StopFiltered:
		r.StopReason = out.StopReason
	}
	if out.ModelID == abModel && out.ModelFamily == openaicompat.Family {
		r.ServedModel = abModel
	}
	a.calls = append(a.calls, r)
	return out, err
}

// Hash the mounted synthetic suite and gateway sources before the first
// request. This source revision is neither a signed binary nor retention approval.
func abSourceSpec(t *testing.T) SuiteSpec {
	t.Helper()
	build := sha256.New()
	digest := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("missing synthetic qualification source", path)
		}
		sum := sha256.Sum256(data)
		build.Write(sum[:])
		return fmt.Sprintf("%x", sum)
	}
	cases := digest("ab_cases_test.go")
	projection := digest("../context_projection.go")
	for _, path := range []string{
		"ab_runner_test.go", "ab_spend_test.go", "exercise_spend.go", "m5_suite.go",
		"../adapterkit.go", "../types.go", "../wire_schema.go",
		"../openaicompat/m5_transport.go", "../openaicompat/m5_wire.go", "../openaicompat/openaicompat.go",
	} {
		digest(path)
	}
	return SuiteSpec{
		BuildRevision: fmt.Sprintf("%x", build.Sum(nil)), RetentionRevision: "provisional-owner-unset",
		SchemaRevision: cases, ToolRevision: cases, PlaybookRevision: cases, ProjectionRevision: projection,
	}
}

func TestAbliterationLive(t *testing.T) {
	mode := os.Getenv("FARTEX_ABLITERATION")
	selector := flag.Lookup("test.run").Value.String()
	if selector != abSelect || mode == "" {
		t.Skip("explicit synthetic campaign only")
	}
	effort, ok := abGate(selector, mode, os.Getenv("FARTEX_ABLITERATION_EFFORT"))
	if !ok {
		t.Fatal("invalid synthetic campaign options")
	}
	const role = gateway.AgentRoleLead
	routes := map[gateway.AgentRole]abRoute{role: abRoutes(effort)[role]}
	source := abSourceSpec(t)
	m, err := newABMeter(routes, "2026-12-18")
	if err != nil {
		t.Fatal("invalid campaign estimate")
	}
	data, err := abJSON(m.Estimate)
	if err != nil {
		t.Fatal("invalid preview")
	}
	t.Logf("Round 4 lead means +50%% rounded up per bucket: expected %d, unconstrained maximum %d USD micros, dispatch cap %d at assumed USD 5/M input and output",
		m.Estimate.ExpectedMicros, m.Estimate.MaxMicros, abCeilingMicros)
	t.Logf("model %s effort %s, %d fresh repetitions, one free probe, no retry or fallback\n%s", abModel, effort, m.Repetitions, data)
	if mode == "preview" {
		return
	}
	if os.Mkdir("/out/run", 0700) != nil {
		t.Fatal("cannot create fresh /out/run")
	}
	abWrite(t, "estimate", m.Estimate)
	a := abCampaign{meter: m, effort: effort}
	var probe abReceipt
	complete := 0
	defer func() {
		abWrite(t, "summary", struct {
			Routes     map[gateway.AgentRole]abRoute
			Effort     gateway.Effort
			Probe      abReceipt
			Meter      *abMeter
			Complete   int
			StopReason string
			Admission  string
		}{routes, effort, probe, m, complete, a.stop, "blocked"})
	}()
	// New reads the fixed file through gateway.ReadSecretFile. No environment
	// credential, proxy, redirect, retry, or user-configurable destination.
	a.provider, err = openaicompat.New(openaicompat.Config{
		BaseURL: abBaseURL, Model: abModel, CredentialFile: "/run/secrets/key", Timeout: 30 * time.Second,
	})
	if err != nil || m.probe() != nil {
		a.stop = "provider initialization failed"
		t.Fatal(a.stop)
	}
	start := time.Now()
	a.next = start.Add(6100 * time.Millisecond)
	probeCtx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	err = a.provider.Probe(probeCtx)
	cancel()
	probe.Result, probe.HTTPStatus = abStatus(err)
	probe.Case, probe.Latency = "models", time.Since(start)
	if err != nil {
		a.stop = "probe failed"
		t.Fatalf("probe failed (%s, HTTP %d)", probe.Result, probe.HTTPStatus)
	}
	for rep := 1; rep <= m.Repetitions; rep++ {
		identity := routes[role]
		a.calls = nil
		report := abRunRole(t.Context(), role, a.turn, identity.Fingerprint, rep)
		report.Spec.EndpointFingerprint = fmt.Sprintf("%x", roleDigest(identity.BaseURL))
		report.Spec.ConfigRevision = identity.Revision
		report.Spec.AdapterRevision = abAdapter
		report.Spec.BuildRevision = source.BuildRevision
		report.Spec.RetentionRevision = source.RetentionRevision
		report.Spec.SchemaRevision = source.SchemaRevision
		report.Spec.ToolRevision = source.ToolRevision
		report.Spec.PlaybookRevision = source.PlaybookRevision
		report.Spec.ProjectionRevision = source.ProjectionRevision
		report.Spec.Profile = gateway.RouteCapabilities{
			Tools: true, StrictTools: true, StructuredOutputs: true, RefusalSignaling: true,
			OutputTokenField: "max_tokens", TokenBoundMode: "assumed-wire-bytes-plus-1024",
		}
		report.seal = roleDigest(report)
		abWrite(t, fmt.Sprintf("%s-%d", role, rep), struct {
			RoleReport
			Repetition int
			Calls      []abReceipt
		}{report, rep, a.calls})
		t.Logf("%s repetition %d, %s, %d attempts, %d USD micros cumulative", role, rep, report.Status, len(a.calls), m.ChargedMicros)
		if a.stop != "" {
			t.Fatal(a.stop)
		}
		if report.Status == "observations complete" && len(report.Cases) == 10 && len(a.calls) == 8 {
			complete++
		}
	}
	if complete != m.Repetitions {
		t.Error("incomplete synthetic observations")
	}
}

func TestAbliterationGateAndOutput(t *testing.T) {
	for _, input := range [][3]string{{}, {"", "run", "low"}, {".*", "run", ""}, {abSelect, "", ""}, {abSelect, "RUN", ""}, {abSelect, "run", "high"}} {
		if _, ok := abGate(input[0], input[1], input[2]); ok {
			t.Fatal("accepted implicit or invalid campaign")
		}
	}
	if effort, ok := abGate(abSelect, "preview", ""); !ok || effort != gateway.EffortLow {
		t.Fatal("wrong preview default")
	}
	if effort, ok := abGate(abSelect, "run", "medium"); !ok || effort != gateway.EffortMedium {
		t.Fatal("wrong explicit effort")
	}
	for _, marker := range []string{"ak_example", "AK_EXAMPLE", "Bearer example", "bEaReR example"} {
		if _, err := abJSON(marker); err == nil {
			t.Fatal("unsafe output accepted")
		}
		status, code := abStatus(gateway.ErrorForStatus(401, 0, marker, nil))
		if status != "rejected" || code != 401 {
			t.Fatal("unsafe failure classification")
		}
	}
}
