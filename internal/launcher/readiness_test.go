package launcher

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func readyTrial(lane string, total time.Duration) ([]ReadyObservation, ReadyBudget) {
	b := ReadyBudget{Lane: lane, Profile: "kit", ReleaseDigest: "sha256:" + strings.Repeat("a", 64), OS: "linux", Arch: "amd64", OSVersion: "fixture", Runtime: "engine-v1", VM: "none", Browser: "browser-v1", API: "fixture-api", Screen: "sign-in", CleanHost: true, ServicesStopped: true}
	if lane == "warm" {
		b.ImagesDigest = b.ReleaseDigest
	}
	start := time.Hour
	return []ReadyObservation{
		{Stage: "download", At: start},
		{Stage: "command", At: start + time.Second},
		{Stage: "wizard", At: start + 2*time.Second, Questions: 5},
		{Stage: "migrated", At: start + 3*time.Second},
		{Stage: "healthy", At: start + 4*time.Second, API: b.API, Healthy: true},
		{Stage: "browser", At: start + total, API: b.API, Screen: b.Screen, Fresh: true, Rendered: true},
	}, b
}

func TestM8ReadinessMeasuresDownloadToUsablePortal(t *testing.T) {
	for lane, limit := range map[string]time.Duration{"cold": 15 * time.Minute, "warm": 2 * time.Minute} {
		t.Run(lane, func(t *testing.T) {
			o, b := readyTrial(lane, limit)
			if lane == "warm" {
				b.Screen = "landing"
				o[5].Screen = b.Screen
			} else {
				b.PreStaged, b.EgressDenied = true, true
				b.InstallerPrepared, b.Preparation = true, time.Second
			}
			got, err := EvaluateReadiness(o, b)
			if err != nil || got.Total != limit || got.Acquisition != time.Second || got.CommandToOpen != limit-time.Second || got.Questions != 5 || got.Durations["browser"] != limit-4*time.Second || got.Health != o[4] || got.Browser != o[5] || !reflect.DeepEqual(got.Environment, b) {
				t.Fatalf("incomplete boundary receipt: %+v %v", got, err)
			}
			o[5].At++
			if _, err := EvaluateReadiness(o, b); err == nil {
				t.Fatal("accepted over budget")
			}
			o[5].At--
			o[2].Questions++
			if _, err := EvaluateReadiness(o, b); err == nil {
				t.Fatal("accepted six questions")
			}
		})
	}
}

func TestM8ReadinessRejectsPartialAndSkippedStages(t *testing.T) {
	o, b := readyTrial("cold", time.Minute)
	if _, err := EvaluateReadiness(o, b); err != nil {
		t.Fatalf("valid control rejected: %v", err)
	}
	reject := func(t *testing.T, obs []ReadyObservation, b ReadyBudget) {
		t.Helper()
		if _, err := EvaluateReadiness(obs, b); err == nil {
			t.Fatal("accepted partial evidence")
		}
	}
	for i, v := range o {
		t.Run("skip-"+v.Stage, func(t *testing.T) { reject(t, slices.Delete(slices.Clone(o), i, i+1), b) })
	}
	for _, stage := range []string{"ready", "http-200", "sign-in-link", "container-start"} {
		t.Run(stage, func(t *testing.T) { x := slices.Clone(o); x[5].Stage = stage; reject(t, x, b) })
	}
	for name, edit := range map[string]func([]ReadyObservation, *ReadyBudget){
		"unhealthy":       func(x []ReadyObservation, _ *ReadyBudget) { x[4].Healthy = false },
		"wrong health":    func(x []ReadyObservation, _ *ReadyBudget) { x[4].API = "other" },
		"wrong API":       func(x []ReadyObservation, _ *ReadyBudget) { x[5].API = "other" },
		"wrong screen":    func(x []ReadyObservation, _ *ReadyBudget) { x[5].Screen = "landing" },
		"no render":       func(x []ReadyObservation, _ *ReadyBudget) { x[5].Rendered = false },
		"old browser":     func(x []ReadyObservation, _ *ReadyBudget) { x[5].Fresh = false },
		"backwards":       func(x []ReadyObservation, _ *ReadyBudget) { x[4].At = x[3].At - 1 },
		"order":           func(x []ReadyObservation, _ *ReadyBudget) { x[3].Stage = "healthy" },
		"images":          func(_ []ReadyObservation, b *ReadyBudget) { b.ImagesDigest = b.ReleaseDigest },
		"warm cache":      func(_ []ReadyObservation, b *ReadyBudget) { b.Lane = "warm" },
		"offline":         func(_ []ReadyObservation, b *ReadyBudget) { b.PreStaged = true },
		"extra questions": func(x []ReadyObservation, _ *ReadyBudget) { x[1].Questions = 1 },
	} {
		t.Run(name, func(t *testing.T) { x, c := slices.Clone(o), b; edit(x, &c); reject(t, x, c) })
	}
}
