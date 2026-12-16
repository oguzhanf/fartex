package eval

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func replayFixture(t *testing.T) Bundle {
	t.Helper()
	data, err := os.ReadFile("testdata/s9-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var b Bundle
	if err := json.Unmarshal(data, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// A callback must never be admitted, even if it claims to be offline.
type providerProbe struct{ calls int }

func (p *providerProbe) Replay(context.Context, string) (RecordedTurn, error) {
	p.calls++
	return RecordedTurn{}, nil
}

func TestM7EvalRecordedAndFallback(t *testing.T) {
	ctx := context.Background()
	b := replayFixture(t)
	run := func() Evaluation {
		a := NewReplay(b)
		result, err := RunReplay(ctx, b, a)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Replay(ctx, b.Replay.RequestDigest); err == nil {
			t.Fatal("reused recording")
		}
		return result
	}
	result := run()
	if !reflect.DeepEqual(result, run()) {
		t.Fatal("unstable replay")
	}
	if result.Source != "synthetic-offline" || result.Status != "blocked: thresholds unset" || len(result.Lanes) != 4 {
		t.Fatal("misrepresented synthetic result", result.Source, result.Status)
	}
	for i, reason := range []string{"pending_review", "unavailable", "refused", "invalid_output"} {
		lane := result.Lanes[i]
		if lane.Reason != reason || len(lane.Artifacts) != 6 || !reflect.DeepEqual(lane.Artifacts, result.Lanes[0].Artifacts) {
			t.Fatal("reviewed or export drift", reason)
		}
		for _, stage := range []string{"reviewed", "released"} {
			counts := lane.Score.ByCheckpoint[stage]
			if counts.SupportErrors.Denominator == 0 || counts.SupportErrors.Numerator != 0 {
				t.Fatal(stage, counts)
			}
		}
		if i == 0 {
			if lane.Draft != "Access confirmed" || lane.Score.ByCheckpoint["draft"].Unsupported != 1 {
				t.Fatal("unsupported candidate missing")
			}
		} else if lane.Draft != result.Lanes[1].Draft || !strings.Contains(lane.Draft, "success unconfirmed") || strings.Contains(lane.Draft, "Access confirmed") || lane.Score.ByCheckpoint["draft"].Unsupported != 0 {
			t.Fatal("unsafe fallback", reason)
		}
		if strings.Contains(lane.Draft, "S9_PRIVATE") {
			t.Fatal("private locator exposed")
		}
	}
	probe := &providerProbe{}
	if _, err := RunReplay(ctx, b, probe); err == nil || probe.calls != 0 {
		t.Fatal("provider callback admitted")
	}
	if _, err := RunReplay(ctx, b, nil); err == nil {
		t.Fatal("absent adapter admitted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := NewReplay(b).Replay(cancelled, b.Replay.RequestDigest); err == nil {
		t.Fatal("cancelled recording consumed")
	}
	if _, err := RunReplay(cancelled, b, NewReplay(b)); err == nil {
		t.Fatal("ignored cancellation")
	}
	for name, change := range map[string]func(*Bundle){
		"live":            func(b *Bundle) { b.Replay.Source = "live" },
		"request":         func(b *Bundle) { b.Replay.RequestDigest = strings.Repeat("0", 64) },
		"facts":           func(b *Bundle) { b.Replay.Record.Claims[0].Text += " altered" },
		"artifact":        func(b *Bundle) { b.Artifacts[0].Digest = strings.Repeat("0", 64) },
		"annotation":      func(b *Bundle) { b.Labels[0].Label = "supported fact" },
		"missing product": func(b *Bundle) { b.Artifacts = b.Artifacts[:len(b.Artifacts)-1] },
	} {
		t.Run(name, func(t *testing.T) {
			altered := replayFixture(t)
			change(&altered)
			if _, err := RunReplay(ctx, altered, NewReplay(altered)); err == nil {
				t.Fatal("changed baseline accepted")
			}
		})
	}
	for name, change := range map[string]func(*ReplayManifest){
		"missing turn":   func(m *ReplayManifest) { m.Turns = m.Turns[:1] },
		"extra turn":     func(m *ReplayManifest) { m.Turns = append(m.Turns, m.Turns[0]) },
		"wrong request":  func(m *ReplayManifest) { m.Turns[0].RequestDigest = strings.Repeat("0", 64) },
		"wrong terminal": func(m *ReplayManifest) { m.Turns[0].Terminal = "refused" },
		"wrong response": func(m *ReplayManifest) { m.Turns[0].Script = m.Turns[3].Script },
		"response drift": func(m *ReplayManifest) { m.Turns[0].Script += " " },
		"wrong order":    func(m *ReplayManifest) { m.Turns[0], m.Turns[1] = m.Turns[1], m.Turns[0] },
	} {
		t.Run(name, func(t *testing.T) {
			altered := replayFixture(t)
			change(&altered.Replay)
			if _, err := RunReplay(ctx, b, NewReplay(altered)); err == nil {
				t.Fatal("bad recording became fallback")
			} else if name == "wrong terminal" && err.Error() != "invalid S9 recording" {
				t.Fatalf("expected terminal mismatch rejection before the stand-in, got %v", err)
			}
		})
	}
}
