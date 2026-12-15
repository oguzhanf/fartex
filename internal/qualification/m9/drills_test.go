package m9

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func TestM9FailureDrillsRequireIndependentRecoveryProof(t *testing.T) {
	path := "../../../scripts/test/m9/fixtures/drills.json"
	if p := os.Getenv("FXM9_DRILL_MANIFEST"); p != "" {
		path = p
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("missing drill manifest")
	}
	drills, err := readDrills(raw)
	if err != nil || len(drills) != 7 {
		t.Fatal("expected seven provisional drills")
	}
	if _, err := readDrills([]byte(strings.Replace(string(raw), "database-loss", "full-disk", 1))); err == nil {
		t.Fatal("accepted duplicate drill")
	}
	if dir, supplied := os.LookupEnv("FXM9_DRILL_RECEIPTS"); supplied {
		if dir == "" {
			t.Fatal("missing receipt directory")
		}
		files := RecoveryFiles{FS: os.DirFS(dir)}
		results := files.assessAll(t.Context(), drills)
		for _, d := range drills {
			out := results[d.ID]
			t.Logf("%s provisional-fixture %s RPO=%s RTO=%s", d.ID, out.Verdict, out.RPO, out.RTO)
			if out.Verdict != "pass" {
				t.Fail()
			}
		}
		return
	}
	t.Log("Synthetic evaluator checks only. All infrastructure drills not_run.")
	t.Run("distinct-file-proofs", func(t *testing.T) {
		fs := fstest.MapFS{}
		files := RecoveryFiles{FS: fs, Expected: map[DrillID]RecoveryExpectation{}}
		put := func(r RecoveryReceipt) {
			data, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			fs[string(r.Drill)+".json"] = &fstest.MapFile{Data: data}
			files.Expected[r.Drill] = RecoveryExpectation{Component: string(r.Drill), Verifier: "examiner", Digest: sha256.Sum256(data)}
		}
		a, b := exampleRecovery(drills[0]), exampleRecovery(drills[1])
		b.BoundaryRef, b.VerificationRef = "second-boundary", "second-examiner-proof"
		put(a)
		put(b)
		valid := files.Expected[a.Drill]
		delete(files.Expected, a.Drill)
		if files.assessAll(t.Context(), drills)[a.Drill].Verdict != "blocked" {
			t.Error("missing independent configuration")
		}
		for _, field := range []string{"component", "verifier", "digest"} {
			changed := valid
			switch field {
			case "component":
				changed.Component = valid.Verifier
			case "verifier":
				changed.Verifier = "other"
			case "digest":
				changed.Digest[0]++
			}
			files.Expected[a.Drill] = changed
			if files.assessAll(t.Context(), drills)[a.Drill].Verdict != "blocked" {
				t.Errorf("accepted inconsistent %s", field)
			}
		}
		files.Expected[a.Drill] = valid
		results := files.assessAll(t.Context(), drills)
		if results[a.Drill].Verdict != "pass" || results[b.Drill].Verdict != "pass" || results[drills[2].ID].Verdict != "blocked" {
			t.Fatal("distinct files or missing file misclassified")
		}
		for _, pair := range [][2]string{{a.BoundaryRef, b.VerificationRef}, {b.BoundaryRef, a.VerificationRef}, {b.BoundaryRef, a.BoundaryRef}, {a.CleanupRef, b.VerificationRef}, {b.BoundaryRef, a.Observations[0].Ref}} {
			duplicate := b
			duplicate.BoundaryRef, duplicate.VerificationRef = pair[0], pair[1]
			put(duplicate)
			results := files.assessAll(t.Context(), drills)
			for _, id := range []DrillID{a.Drill, b.Drill} {
				if results[id].Verdict != "blocked" || results[id].RTO != "unknown" {
					t.Fatal("reused independent or boundary proof accepted")
				}
			}
		}
		b.CleanupRef = a.VerificationRef
		put(b)
		results = files.assessAll(t.Context(), drills)
		if results[a.Drill].Verdict != "blocked" || results[b.Drill].Verdict != "blocked" {
			t.Fatal("examiner proof reused as cleanup")
		}
		delete(files.Expected, b.Drill)
		if files.assessAll(t.Context(), drills)[a.Drill].Verdict != "blocked" {
			t.Error("duplicate ignored when second expectation missing")
		}
	})
	t.Run("failure-order", func(t *testing.T) {
		d := drills[0]
		r := exampleRecovery(d)
		r.Observations[0].Verdict = "unknown"
		if out := assessRecovery(d, r); out.Verdict != "blocked" || out.RTO != "unknown" {
			t.Fatal("unknown verdict treated as conclusive")
		}
		r.Observations[1].Verdict = "fail"
		for range 2 {
			if out := assessRecovery(d, r); out.Verdict != "fail" || out.RTO != "unknown" {
				t.Error("failure masked by incomplete evidence")
			}
			r.Observations[0], r.Observations[1] = r.Observations[1], r.Observations[0]
		}
	})
	for _, d := range drills {
		t.Run(string(d.ID), func(t *testing.T) {
			if len(d.Baseline) == 0 || len(d.Degraded) == 0 || len(d.Recovered) == 0 {
				t.Fatal("missing phase")
			}
			r := exampleRecovery(d)
			if d.ID == "engine-restart" {
				retry := exampleRecovery(d)
				*retry.Attempted = 2
				if assessRecovery(d, retry).Verdict != "pass" {
					t.Fatal("retry with one effect rejected")
				}
				*retry.Applied = 2
				if assessRecovery(d, retry).Verdict != "fail" {
					t.Fatal("two effects accepted on retry")
				}
			}
			data, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			name := string(d.ID) + ".json"
			fs := fstest.MapFS{}
			files := RecoveryFiles{FS: fs}
			reject := func(ctx context.Context, id DrillID) {
				t.Helper()
				if _, err := files.Observe(ctx, id); err == nil {
					t.Fatal("invalid receipt accepted")
				}
			}
			reject(t.Context(), d.ID)
			for _, bad := range []string{
				string(data) + "{}",
				`{"extra":true,` + string(data[1:]),
				`{"lost":12,` + string(data[1:]),
				strings.Replace(string(data), "provisional-fixture", "live", 1),
				strings.Replace(string(data), string(d.ID), "unknown", 1),
			} {
				fs[name] = &fstest.MapFile{Data: []byte(bad)}
				reject(t.Context(), d.ID)
			}
			fs[name] = &fstest.MapFile{Data: data}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			reject(ctx, d.ID)
			got, err := files.Observe(t.Context(), d.ID)
			if err != nil {
				t.Fatal(err)
			}
			out := assessRecovery(d, got)
			if out.Verdict != "pass" || out.RPO != "50ms" || out.RTO != "310ms" {
				t.Fatalf("wrong synthetic measurement %+v", out)
			}
			got.Observations[len(got.Observations)-2].ObservedMS = 850
			if assessRecovery(d, got).RTO != "600ms" {
				t.Fatal("recovery timed before the final observation")
			}
			for i := range r.Observations {
				partial := exampleRecovery(d)
				partial.Observations = append(partial.Observations[:i], partial.Observations[i+1:]...)
				if out := assessRecovery(d, partial); out.Verdict == "pass" || out.RTO != "unknown" {
					t.Fatalf("missing %s accepted", r.Observations[i].Check)
				}
			}
			for label, change := range map[string]func(*RecoveryReceipt){
				"operator self-verification": func(r *RecoveryReceipt) { r.Verifier = r.Operator },
				"missing proof":              func(r *RecoveryReceipt) { r.VerificationRef = "" },
				"unacknowledged fault":       func(r *RecoveryReceipt) { r.BoundaryRef = "" },
				"no approval":                func(r *RecoveryReceipt) { r.ApprovalRef = "" },
				"no cleanup":                 func(r *RecoveryReceipt) { r.CleanupRef = "" },
				"reused proof":               func(r *RecoveryReceipt) { r.CleanupRef = r.VerificationRef },
				"unverified objects":         func(r *RecoveryReceipt) { r.Verified.Objects = r.Baseline.Manifest },
				"changed manifest":           func(r *RecoveryReceipt) { r.Restored.Manifest = r.Baseline.Objects },
				"changed authority": func(r *RecoveryReceipt) {
					r.Restored.Authority = r.Baseline.Objects
					r.Verified = r.Restored
				},
				"missing count":      func(r *RecoveryReceipt) { r.Verified.Count = 0 },
				"unknown loss":       func(r *RecoveryReceipt) { r.Lost = nil },
				"lost input":         func(r *RecoveryReceipt) { *r.Lost = 1 },
				"unreconciled write": func(r *RecoveryReceipt) { *r.Unreconciled = 1 },
				"extra effect":       func(r *RecoveryReceipt) { *r.Applied = 2 },
				"unknown attempts":   func(r *RecoveryReceipt) { r.Attempted = nil },
				"late baseline":      func(r *RecoveryReceipt) { r.BaselineMS = r.FaultMS },
				"early detection":    func(r *RecoveryReceipt) { r.DetectedMS = r.FaultMS - 1 },
				"future checkpoint":  func(r *RecoveryReceipt) { r.CheckpointMS = r.FaultMS + 1 },
				"unmeasured recovery": func(r *RecoveryReceipt) {
					r.RecoveredMS = 0
				},
				"failed observation": func(r *RecoveryReceipt) { r.Observations[0].Verdict = "fail" },
				"wrong window":       func(r *RecoveryReceipt) { r.Observations[0].ObservedMS = r.RecoveredMS },
				"wrong phase":        func(r *RecoveryReceipt) { r.Observations[0].Phase = "degraded" },
				"reused reference":   func(r *RecoveryReceipt) { r.Observations[0].Ref = r.Observations[1].Ref },
				"duplicate check":    func(r *RecoveryReceipt) { r.Observations[0] = r.Observations[1] },
			} {
				bad := exampleRecovery(d)
				change(&bad)
				if out := assessRecovery(d, bad); out.Verdict == "pass" || out.RTO != "unknown" {
					t.Errorf("%s accepted", label)
				}
			}
			if out := assessRecovery(d, RecoveryReceipt{}); out.Verdict != "blocked" || out.RPO != "unknown" || out.RTO != "unknown" {
				t.Fatal("absence counted as a measurement")
			}
		})
	}
}

// Synthetic positive control. Never used when reading operator receipts.
func exampleRecovery(d drillSpec) RecoveryReceipt {
	state := recoveryState{strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), 8}
	r := RecoveryReceipt{
		Version: 1, Lane: "provisional-fixture", Drill: d.ID, Run: "sample",
		Operator: "operator", BoundaryRef: "boundary", ApprovalRef: "approval", CleanupRef: "cleanup",
		Verifier: "examiner", VerificationRef: "independent",
		BaselineMS: 100, FaultMS: 200, DetectedMS: 220, RestoreStartMS: 250, RecoveredMS: 550, CheckpointMS: 150,
		Attempted: new(1), Applied: new(1), Unreconciled: new(0), Lost: new(0),
		Baseline: state, Restored: state, Verified: state,
	}
	add := func(phase string, ms int64, names []string) {
		for _, name := range names {
			ref := fmt.Sprintf("probe-%d", len(r.Observations))
			r.Observations = append(r.Observations, drillObservation{phase, name, ref, ms, "pass"})
		}
	}
	add("baseline", 120, d.Baseline)
	add("degraded", 225, d.Degraded)
	add("recovered", 560, d.Recovered)
	return r
}
