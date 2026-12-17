package containment

import (
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

func effectFixture(t *testing.T, c candidate, direction Direction) (Intent, Observation, ed25519.PrivateKey) {
	t.Helper()
	p, err := BuildPreview(example(c, direction))
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	at := p.Input.CreatedAt.Add(time.Second)
	i := Intent{
		Execution: Execution{WorkerID: "executor", OperationID: "operation", LeaseGeneration: 1},
		Grant:     Grant{Preview: p, OperationID: "operation"}, OperationID: "operation", AdmissionEpoch: 1,
		TargetDigest: [32]byte{1}, EffectDigest: [32]byte{2},
		WriterID: "writer", ObserverID: "observer", ObserverKey: pub,
		ObserverGeneration: "11111111-1111-4111-8111-111111111111",
		AdmittedAt:         at, SourceDeadline: at.Add(p.Definition.MaxCompletion),
	}
	o := Observation{
		OperationID: i.OperationID, TenantID: p.Input.TenantID, CaseID: p.Input.CaseID,
		TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest, AdmissionEpoch: i.AdmissionEpoch,
		Identity: p.Input.Observed.Identity, PathID: p.Input.Observed.PathID,
		ObserverID: i.ObserverID, ObserverGeneration: i.ObserverGeneration,
		SourceTime: at.Add(time.Second), ObservedAt: at.Add(2 * time.Second),
		ArtifactRevision: 1, ProfileRevision: 1,
		EvidenceIDs: []string{"proof"}, EvidenceDigests: [][32]byte{{9}},
	}
	o.Controls, o.Effects, err = RequiredObservationChecks(i)
	if err != nil {
		t.Fatal(err)
	}
	for j := range o.Controls {
		o.Controls[j].Result = CheckPass
	}
	for j := range o.Effects {
		o.Effects[j].Result = CheckPass
	}
	return i, o, key
}

func signEffect(t *testing.T, o Observation, key ed25519.PrivateKey) Observation {
	t.Helper()
	s, err := SignObservation(o, key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestM6EffectRequiresIndependentPostcondition(t *testing.T) {
	for name, mutate := range map[string]func(*Intent, *Observation){
		"writer":      func(i *Intent, o *Observation) { i.WriterID = "OBSERVER" },
		"executor":    func(i *Intent, o *Observation) { i.Execution.WorkerID = o.ObserverID },
		"untrusted":   func(i *Intent, o *Observation) { o.ObserverID = "another" },
		"missing key": func(i *Intent, o *Observation) { i.ObserverKey = nil },
		"restore":     func(i *Intent, o *Observation) { i.ObserverGeneration = "11111111-1111-4111-8111-111111111112" },
		"invalid generation": func(i *Intent, o *Observation) {
			i.ObserverGeneration = "different"
			o.ObserverGeneration = i.ObserverGeneration
		},
		"tenant":         func(i *Intent, o *Observation) { o.TenantID = "foreign" },
		"case":           func(i *Intent, o *Observation) { o.CaseID = "foreign" },
		"operation":      func(i *Intent, o *Observation) { o.OperationID = "foreign" },
		"admission":      func(i *Intent, o *Observation) { o.AdmissionEpoch++ },
		"path":           func(i *Intent, o *Observation) { o.PathID = "other" },
		"target":         func(i *Intent, o *Observation) { o.TargetDigest[0]++ },
		"effect":         func(i *Intent, o *Observation) { o.EffectDigest[0]++ },
		"reenrolled":     func(i *Intent, o *Observation) { o.Identity.Endpoint.EnrolmentGeneration++ },
		"profile":        func(i *Intent, o *Observation) { o.ProfileRevision++ },
		"artifact":       func(i *Intent, o *Observation) { o.ArtifactRevision++ },
		"no evidence":    func(i *Intent, o *Observation) { o.EvidenceIDs = nil },
		"no record":      func(i *Intent, o *Observation) { o.EvidenceDigests = nil },
		"ack":            func(i *Intent, o *Observation) { o.Effects[0].Result = "acknowledged" },
		"connector text": func(i *Intent, o *Observation) { o.Controls[0].Result = "success" },
		"model text":     func(i *Intent, o *Observation) { o.Effects[0].EffectID = "model says Contained" },
		"duplicate":      func(i *Intent, o *Observation) { o.Effects[1] = o.Effects[0] },
		"before":         func(i *Intent, o *Observation) { o.SourceTime = i.AdmittedAt.Add(-time.Microsecond) },
		"overlap":        func(i *Intent, o *Observation) { o.ClockUncertainty = time.Second },
		"impossible":     func(i *Intent, o *Observation) { o.SourceTime = o.ObservedAt.Add(time.Microsecond) },
		"future":         func(i *Intent, o *Observation) { o.ObservedAt = o.ObservedAt.Add(time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			i, o, key := effectFixture(t, candidates[0], Apply)
			now := o.ObservedAt
			mutate(&i, &o)
			v, err := EvaluateEffect(i, signEffect(t, o, key), now)
			if err == nil || v.Contained || v.VerifiedRecovery || len(v.EvidenceIDs) != 0 {
				t.Fatalf("accepted invalid evidence %+v", v)
			}
		})
	}
	i, o, key := effectFixture(t, candidates[0], Apply)
	if _, err := SignObservation(o, nil); err == nil {
		t.Fatal("signed without a key")
	}
	if _, err := EvaluateEffect(i, o, o.ObservedAt); err == nil {
		t.Fatal("unsigned checks established containment")
	}
	_, untrusted, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EvaluateEffect(i, signEffect(t, o, untrusted), o.ObservedAt); err == nil {
		t.Fatal("another key signed for this observer")
	}
	empty := o
	empty.Controls, empty.Effects = nil, nil
	v, err := EvaluateEffect(i, signEffect(t, empty, key), o.ObservedAt)
	if err != nil || v.State != "unknown" || v.Contained || len(v.Gaps) == 0 {
		t.Fatalf("receipt alone: %+v %v", v, err)
	}
	s := signEffect(t, o, key)
	if !VerifyObservation(s, i.ObserverKey) || VerifyObservation(s, nil) {
		t.Fatal("signature trust")
	}
	s.EvidenceDigests[0][0]++
	if _, err := EvaluateEffect(i, s, o.ObservedAt); err == nil {
		t.Fatal("accepted substituted record")
	}
}

func TestM6EffectRejectsUnknownDefinition(t *testing.T) {
	i, _, _ := effectFixture(t, candidates[0], Apply)
	i.Grant.Preview.Input.Proposal.Definition.Version++
	if controls, effects, err := RequiredObservationChecks(i); err == nil || controls != nil || effects != nil {
		t.Fatal("unknown definition produced a probe set")
	}
}

func TestM6EffectObservationSize(t *testing.T) {
	large := strings.Repeat("a", 128<<10)
	for name, change := range map[string]func(*Observation){
		"scalar":    func(o *Observation) { o.CaseID = large },
		"identity":  func(o *Observation) { o.Identity.Process.StartID = large },
		"control":   func(o *Observation) { o.Controls[0].ControlID = large },
		"effect":    func(o *Observation) { o.Effects[0].Result = CheckResult(large) },
		"escaped":   func(o *Observation) { o.PathID = strings.Repeat("\x01", 23000) },
		"aggregate": func(o *Observation) { o.TenantID, o.ObserverID = large[:66000], large[:66000] },
		"controls":  func(o *Observation) { o.Controls = make([]ControlCheck, 8192) },
		"effects":   func(o *Observation) { o.Effects = make([]EffectCheck, 8192) },
		"evidence":  func(o *Observation) { o.EvidenceIDs = make([]string, 65) },
		"digests":   func(o *Observation) { o.EvidenceDigests = make([][32]byte, 65) },
	} {
		t.Run(name, func(t *testing.T) {
			_, o, key := effectFixture(t, candidates[0], Apply)
			change(&o)
			if ValidateObservationSize(o) == nil {
				t.Fatal("accepted oversized report")
			}
			if _, err := SignObservation(o, key); err == nil {
				t.Fatal("signed oversized report")
			}
		})
	}
}

func TestM6EffectRecordsCoverageAndSurvivals(t *testing.T) {
	for _, c := range candidates {
		for _, direction := range []Direction{Apply, Recover} {
			t.Run(string(c.kind)+"_"+string(direction), func(t *testing.T) {
				i, o, key := effectFixture(t, c, direction)
				evaluate := func(sample Observation, now time.Time) Verdict {
					t.Helper()
					v, err := EvaluateEffect(i, signEffect(t, sample, key), now)
					if err != nil || !slices.Equal(v.EvidenceIDs, o.EvidenceIDs) {
						t.Fatalf("lost evidence: %+v %v", v, err)
					}
					return v
				}
				expiry := o.SourceTime.Add(5 * time.Minute)
				v := evaluate(o, expiry.Add(-time.Microsecond))
				if v.Reconciliation || v.Contained != (direction == Apply) || v.VerifiedRecovery != (direction == Recover) ||
					v.Coverage != CheckPass || v.Effect != CheckPass || len(v.Gaps) != 0 {
					t.Fatalf("complete: %+v", v)
				}
				gap := func(v Verdict) {
					t.Helper()
					if v.Contained || v.VerifiedRecovery || len(v.Gaps) == 0 {
						t.Fatalf("missing gap: %+v", v)
					}
				}
				gap(evaluate(o, expiry))
				for _, id := range i.Grant.Preview.Definition.Survivals {
					j := slices.Index(o.Effects, EffectCheck{"survival:" + id, CheckPass})
					if j < 0 {
						t.Errorf("missing catalogue survival %q", id)
						continue
					}
					for _, result := range []CheckResult{CheckUnknown, CheckFail} {
						x := o
						x.Effects = slices.Clone(o.Effects)
						if result == CheckUnknown {
							x.Effects = slices.Delete(x.Effects, j, j+1)
						} else {
							x.Effects[j].Result = result
						}
						r := evaluate(x, o.ObservedAt)
						gap(r)
						if r.Coverage != result || r.ResidualAccess != result || r.Effect != CheckPass || !slices.Contains(r.Gaps, "survival_"+string(result)) {
							t.Errorf("survival %s %s: %+v", id, result, r)
						}
					}
				}
				for j, check := range o.Controls {
					x := o
					x.Controls = slices.Delete(slices.Clone(o.Controls), j, j+1)
					r := evaluate(x, o.ObservedAt)
					gap(r)
					if (check.ControlID == "baseline" || check.ControlID == "comparison") && r.Effect != CheckUnknown {
						t.Fatal("connection failure alone established causation")
					}
				}
				for j, check := range o.Effects {
					x := o
					x.Effects = slices.Delete(slices.Clone(o.Effects), j, j+1)
					incomplete := evaluate(x, o.ObservedAt)
					gap(incomplete)
					if incomplete.Coverage != CheckUnknown {
						t.Fatalf("missing %s: %+v", check.EffectID, incomplete)
					}
					x.Effects = slices.Clone(o.Effects)
					x.Effects[j].Result = CheckFail
					r := evaluate(x, o.ObservedAt)
					gap(r)
					if check.EffectID == "independent_effect" {
						want := WorkflowState("failed")
						if direction == Recover {
							want = "recovery_failed"
						}
						if r.State != want || r.Effect != CheckFail {
							t.Fatalf("failed effect: %+v", r)
						}
					}
					if check.EffectID == "relying_service:example-service-a" && c.kind == RevokeSessions && direction == Apply &&
						(r.Issuer != CheckPass || r.RelyingServices != CheckFail || r.ResidualAccess != CheckFail || r.Effect != CheckPass) {
						t.Fatalf("issuer and application conflated: %+v", r)
					}
				}
				for _, id := range i.Grant.Preview.Definition.Verification {
					if !slices.ContainsFunc(o.Controls, func(a ControlCheck) bool { return a.ControlID == id }) &&
						!slices.ContainsFunc(o.Effects, func(a EffectCheck) bool { return a.EffectID == id }) {
						t.Errorf("missing catalogue probe %q", id)
					}
				}
				if c.kind == IsolateHost {
					for _, id := range []string{"baseline", "comparison", "actuator_state"} {
						if !slices.Contains(o.Controls, ControlCheck{id, CheckPass}) {
							t.Errorf("missing comparative control %q", id)
						}
					}
				}
				if c.target == Directory && !slices.Contains(o.Effects, EffectCheck{"relying_service:example-service-a", CheckPass}) {
					t.Fatal("missing individual relying service probe")
				}
			})
		}
	}
}

func TestM6EffectReceiptWithContinuingHarmfulAccess(t *testing.T) {
	i, o, key := effectFixture(t, candidates[2], Apply)
	ack := DispatchReceipt{OperationID: i.OperationID, Status: "acknowledged", SourceTime: i.AdmittedAt, EvidenceRef: "receipt"}
	o.OperationID = ack.OperationID
	for j := range o.Effects {
		if o.Effects[j].EffectID == "relying_service:example-service-a" {
			o.Effects[j].Result = CheckFail
		}
	}
	v, err := EvaluateEffect(i, signEffect(t, o, key), o.ObservedAt)
	if err != nil || v.Contained || v.State != "partial" || v.Issuer != CheckPass || v.RelyingServices != CheckFail ||
		!slices.Contains(v.Gaps, "relying_service_fail") || slices.Contains(v.EvidenceIDs, ack.EvidenceRef) {
		t.Fatalf("receipt %s, application session still active: %+v %v", ack.Status, v, err)
	}
}

func TestM6EffectReportsReviewedServicesOnly(t *testing.T) {
	i, o, key := effectFixture(t, candidates[2], Apply)
	slices.Reverse(o.Effects)
	for j := range o.Effects {
		switch o.Effects[j].EffectID {
		case "relying_service:example-service-b":
			o.Effects[j].Result = CheckFail
		case "access_token:example-service-a":
			o.Effects[j].Result = CheckUnknown
		}
	}
	want := []ServiceResult{
		{ServiceID: "example-service-a", Access: CheckPass, AccessToken: CheckUnknown},
		{ServiceID: "example-service-b", Access: CheckFail, AccessToken: CheckPass},
	}
	s := signEffect(t, o, key)
	v, err := EvaluateEffect(i, s, o.ObservedAt)
	if err != nil || v.Contained || v.RelyingServices != CheckFail || v.Issuer != CheckPass || !slices.Equal(v.Services, want) {
		t.Fatalf("lost per-service outcome: %+v %v", v, err)
	}
	for j := range want {
		want[j].Access, want[j].AccessToken = CheckUnknown, CheckUnknown
	}
	if stale, err := EvaluateEffect(i, s, v.FreshUntil); err != nil || !slices.Equal(stale.Services, want) {
		t.Fatalf("stale service result: %+v %v", stale, err)
	}
	o.Effects[0].EffectID = "access_token:unreviewed"
	if bad, err := EvaluateEffect(i, signEffect(t, o, key), o.ObservedAt); err == nil || len(bad.Services) != 0 {
		t.Fatal("projected an unreviewed service")
	}
}
