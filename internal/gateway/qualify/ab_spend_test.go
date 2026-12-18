package qualify

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

const (
	abCeilingMicros = 1_000_000
	abTokenMicros   = 5 // Assumed USD 5 per million for both input and output.
	abWireLimit     = 3213
	// Assume at most one input token per wire byte plus model framing.
	// The transport also bounds the encoded request before sending it.
	abInputLimit = abWireLimit + 1024
)

// One serial exercise. ChargedMicros includes any outstanding reservation.
type abMeter struct {
	Estimate                  ExerciseEstimate
	CeilingMicros             int64
	Repetitions               int
	Attempts, Probes          int
	ChargedMicros, LastMicros int64
	Usage, LastUsage          gateway.Usage
	Unresolved                bool
	remaining                 map[gateway.AgentRole]int
	pendingOutput             int
}

func newABMeter(routes map[gateway.AgentRole]abRoute, priceDate string) (*abMeter, error) {
	// Round 4 lead receipts, 24 calls including billed reasoning.
	// Round up each per-call mean after adding a 50% margin.
	mean := func(total int64) int64 { return (total*3 + 47) / 48 }
	expected := ExerciseBuckets{Input: mean(7653), Output: mean(19533)}
	const role = gateway.AgentRoleLead
	var lines []ExerciseSpendLine
	for rep := 1; rep <= 3; rep++ {
		// Eight synthetic turns, one attempt each. No count requests,
		// retries, fallback, fixed fees or cache savings.
		lines = append(lines, ExerciseSpendLine{
			Lane: fmt.Sprintf("repeat-%d", rep), Role: role, Route: routes[role].Fingerprint,
			Currency: "USD", PriceDate: priceDate, PlannedAttempts: 8, MaxAttempts: 8,
			Expected: expected,
			Maximum:  ExerciseBuckets{Input: abInputLimit, Output: int64(abOutputLimit(role))},
			Prices:   ExerciseBuckets{Input: abTokenMicros * 1_000_000, Output: abTokenMicros * 1_000_000},
		})
	}
	// Quote the unconstrained plan for visibility. Only one turn at a
	// time is authorized, against the remaining campaign balance.
	estimate, err := EstimateExercise(lines, math.MaxInt64)
	if err != nil {
		return nil, err
	}
	if estimate.ExpectedMicros > abCeilingMicros/2 {
		return nil, errors.New("expected spend exceeds planning allowance")
	}
	remaining := make(map[gateway.AgentRole]int)
	for _, line := range estimate.Assumptions {
		remaining[line.Role] += int(line.MaxAttempts)
	}
	return &abMeter{Estimate: estimate, CeilingMicros: abCeilingMicros, Repetitions: 3, remaining: remaining}, nil
}

// The adapter's single GET /models has no inference or fee.
func (m *abMeter) probe() error {
	if m.Probes != 0 || m.Estimate.MaxMicros <= 0 {
		return errors.New("missing estimate or repeated probe")
	}
	m.Probes++
	return nil
}

func (m *abMeter) reserve(role gateway.AgentRole, req gateway.TurnRequest) error {
	limit := abOutputLimit(role)
	reservation := int64((abInputLimit + limit) * abTokenMicros)
	if m.Probes != 1 || m.pendingOutput != 0 || m.Unresolved || m.remaining[role] == 0 ||
		m.ChargedMicros > m.CeilingMicros-reservation {
		return errors.New("generation outside spend plan")
	}
	raw, err := json.Marshal(req)
	if err != nil || len(raw) > abWireLimit || req.MaxOutputTokens != limit {
		return errors.New("request outside token allowance")
	}
	m.remaining[role]--
	m.Attempts++
	m.pendingOutput = limit
	m.LastUsage = gateway.Usage{}
	m.LastMicros = reservation
	m.ChargedMicros += reservation
	return nil
}

func (m *abMeter) settle(result gateway.TurnResult, err error) error {
	if m.pendingOutput == 0 {
		return errors.New("no outstanding generation")
	}
	limit, reservation := m.pendingOutput, m.LastMicros
	m.pendingOutput = 0
	u := result.Usage
	if billed, ok := gateway.UsageOf(err); ok {
		u = billed
	} else if u == (gateway.Usage{}) {
		// Only direct pre-inference rejections release the whole reserve.
		// NotRetryable wrappers can represent a billable response.
		switch err.(type) {
		case gateway.ErrAuth, gateway.ErrRateLimited, gateway.ErrBadRequest:
			m.ChargedMicros -= reservation
			m.LastMicros = 0
			return nil
		}
	}
	// The legacy adapter leaves UsageKnown unset and maps missing fields
	// to zero. Preserve partial observations but never refund on ambiguity.
	m.LastUsage = u
	if u.InputTokens < 0 || u.OutputTokens < 0 ||
		u.InputTokens > math.MaxInt-m.Usage.InputTokens || u.OutputTokens > math.MaxInt-m.Usage.OutputTokens ||
		int64(u.InputTokens) > (math.MaxInt64-m.ChargedMicros)/abTokenMicros-int64(u.OutputTokens) {
		m.Unresolved = true
		return errors.New("invalid provider token counts")
	}
	m.Usage.InputTokens += u.InputTokens
	m.Usage.OutputTokens += u.OutputTokens
	actual := (int64(u.InputTokens) + int64(u.OutputTokens)) * abTokenMicros
	if u.InputTokens == 0 || u.OutputTokens == 0 || u.InputTokens > abInputLimit || u.OutputTokens > limit {
		m.Unresolved = true
		m.LastMicros = max(actual, reservation)
		m.ChargedMicros += m.LastMicros - reservation
		return errors.New("usage missing or outside reservation, reconciliation required")
	}
	m.LastMicros = actual
	m.ChargedMicros += actual - reservation
	return nil
}

func TestM5ABSpend(t *testing.T) {
	const role = gateway.AgentRoleLead
	const reservation = (abInputLimit + 8192) * abTokenMicros
	routes := abRoutes(gateway.EffortLow)
	req := gateway.TurnRequest{MaxOutputTokens: 8192}
	start := func(t *testing.T) *abMeter {
		t.Helper()
		m, err := newABMeter(routes, "2026-12-18")
		if err != nil {
			t.Fatal(err)
		}
		if m.reserve(role, req) == nil || m.probe() != nil || m.probe() == nil {
			t.Fatal("expected exactly one probe before generation")
		}
		return m
	}
	t.Run("quote and full exercise", func(t *testing.T) {
		if _, err := newABMeter(routes, ""); err == nil {
			t.Fatal("accepted undated quote")
		}
		m := start(t)
		q := m.Estimate
		if m.CeilingMicros != 1_000_000 || m.Repetitions != 3 || q.Currency != "USD" ||
			q.ExpectedMicros != 204000 || q.MaxMicros != 1491480 || len(q.Assumptions) != 3 || len(q.Lanes) != 3 {
			t.Fatalf("incorrect quote %+v", q)
		}
		const previous = "8a1c7fe837ce2413efd32fb84646ca8273df15ab5ba114846bd75a9a248b41a7"
		for _, line := range q.Assumptions {
			if line.PlannedAttempts != 8 || line.MaxAttempts != 8 || line.PriceDate != "2026-12-18" ||
				line.Route != routes[line.Role].Fingerprint || line.Route == previous || line.Role != role ||
				line.Maximum.Output != int64(abOutputLimit(line.Role)) {
				t.Fatalf("incorrect assumptions %+v", line)
			}
			for range 8 {
				request := gateway.TurnRequest{MaxOutputTokens: int(line.Maximum.Output)}
				if err := m.reserve(line.Role, request); err != nil {
					t.Fatal(err)
				}
				usage := gateway.Usage{InputTokens: int(line.Expected.Input), OutputTokens: int(line.Expected.Output)}
				if err := m.settle(gateway.TurnResult{Usage: usage}, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
		if m.reserve(role, req) == nil || m.Attempts != 24 || m.Probes != 1 || m.ChargedMicros != q.ExpectedMicros {
			t.Fatal("exceeded plan or undercharged exercise")
		}
	})
	t.Run("lead only", func(t *testing.T) {
		m := start(t)
		if m.reserve(gateway.AgentRoleAnalysis, req) == nil ||
			m.reserve(gateway.AgentRoleBulkExtraction, gateway.TurnRequest{MaxOutputTokens: 4096}) == nil ||
			m.reserve(role, gateway.TurnRequest{MaxOutputTokens: 4096}) == nil {
			t.Fatal("accepted unplanned role or previous lead limit")
		}
	})
	t.Run("reserve before dispatch", func(t *testing.T) {
		m := start(t)
		if m.reserve(role, gateway.TurnRequest{MaxOutputTokens: 8193}) == nil ||
			m.reserve(role, gateway.TurnRequest{MaxOutputTokens: 512}) == nil ||
			m.reserve(role, gateway.TurnRequest{MaxOutputTokens: 8192, System: strings.Repeat("x", abWireLimit+1)}) == nil ||
			m.reserve("", req) == nil {
			t.Fatal("accepted unplanned request")
		}
		m.ChargedMicros = abCeilingMicros - reservation + 1
		if m.reserve(role, req) == nil || m.Attempts != 0 {
			t.Fatal("one micro over cap")
		}
		m.ChargedMicros--
		if m.reserve(role, req) != nil || m.ChargedMicros != abCeilingMicros {
			t.Fatal("exact cap not reserved")
		}
	})
	t.Run("failed turns", func(t *testing.T) {
		m := start(t)
		usage := gateway.Usage{InputTokens: 120, OutputTokens: 30}
		if m.reserve(role, req) != nil || m.reserve(role, req) == nil ||
			m.settle(gateway.TurnResult{}, gateway.NotRetryable(gateway.ErrBadResponse{}, &usage)) != nil ||
			m.ChargedMicros != 750 || m.Usage != usage || m.LastUsage != usage {
			t.Fatal("failed response accounting")
		}
		if m.reserve(role, req) != nil || m.settle(gateway.TurnResult{}, gateway.ErrRateLimited{}) != nil ||
			m.LastMicros != 0 || m.ChargedMicros != 750 || m.Attempts != 2 || m.settle(gateway.TurnResult{}, nil) == nil {
			t.Fatal("rejection accounting")
		}
	})
	for name, tc := range map[string]struct {
		usage gateway.Usage
		err   error
	}{
		"timeout":       {err: gateway.ErrTimeout{}},
		"ambiguous":     {err: gateway.NotRetryable(gateway.ErrBadRequest{}, nil)},
		"missing":       {},
		"partial":       {usage: gateway.Usage{InputTokens: 120}},
		"over limit":    {usage: gateway.Usage{InputTokens: abInputLimit + 1, OutputTokens: 1}},
		"over output":   {usage: gateway.Usage{InputTokens: 1, OutputTokens: 8193}},
		"invalid count": {usage: gateway.Usage{InputTokens: math.MaxInt, OutputTokens: math.MaxInt}},
	} {
		t.Run(name, func(t *testing.T) {
			m := start(t)
			if m.reserve(role, req) != nil || m.settle(gateway.TurnResult{Usage: tc.usage}, tc.err) == nil ||
				!m.Unresolved || m.ChargedMicros < reservation || m.reserve(role, req) == nil {
				t.Fatal("unresolved generation refunded or allowed further dispatch")
			}
		})
	}
}
