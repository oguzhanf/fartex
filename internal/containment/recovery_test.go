package containment

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

type recoveryFixture struct {
	parent    Intent
	current   ObservedState
	clearance Clearance
}

func recoveryExample(t *testing.T, row candidate) recoveryFixture {
	t.Helper()
	p, err := BuildPreview(example(row, Apply))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	op := OperationID(digest)
	admitted := p.Input.CreatedAt.Add(time.Second)
	parent := Intent{
		Execution:   Execution{OperationID: op, LeaseGeneration: 1},
		Grant:       Grant{Preview: p, OperationID: op, ExpiresAt: p.Input.ApprovalExpiresAt},
		OperationID: op, AdmissionEpoch: 1, AdmittedAt: admitted, SourceDeadline: admitted.Add(p.Definition.MaxCompletion),
	}
	parent.TargetDigest, parent.EffectDigest = IntentDigests(p, digest)
	// The original approval has expired. Only a new decision may authorize recovery.
	now := parent.Grant.ExpiresAt.Add(time.Hour)
	current := example(row, Recover).Observed
	current.ObservedAt = now.Add(-time.Second)
	current.StateDigest = [32]byte{22}
	current.EvidenceIDs = []string{"recent-b", "recent-a"}
	roles := map[Kind]string{IsolateHost: "asset", DisableAccount: "directory", RevokeSessions: "identity", StopProcess: "workload"}
	c := Clearance{
		RecoveryClearance: RecoveryClearance{
			OwnerID: "owner", ParentOperationID: op, ParentIdentity: current.Identity,
			ParentEffectDigest: parent.EffectDigest, IssuedAt: now, ExpiresAt: now.Add(time.Minute),
		},
		Now: now, OwnerRole: roles[row.kind], OwnerReceiptID: "11111111-1111-4111-8111-111111111111",
		RecoveryProfile: p.Definition.QualificationProfile, CleanupDigest: current.StateDigest, PostStateDigest: current.StateDigest,
		ParentState: "verified", Owned: true, RemoteFenced: true, NoExternalHold: true, Remediated: true, Unchanged: true,
	}
	return recoveryFixture{parent, current, c}
}

func (f recoveryFixture) deny(t *testing.T) {
	t.Helper()
	if p, err := PlanRecovery(f.parent, f.current, f.clearance); err == nil || !reflect.DeepEqual(p, ProposalInput{}) {
		t.Fatalf("unsafe recovery proposal: %+v, %v", p, err)
	}
}

func TestM6RecoveryPostStateSignature(t *testing.T) {
	i, o, key := effectFixture(t, candidates[0], Apply)
	o.PostStateDigest = [32]byte{8}
	signed := signEffect(t, o, key)
	if !VerifyObservation(signed, i.ObserverKey) {
		t.Fatal("valid post-state signature rejected")
	}
	signed.PostStateDigest[0]++
	if VerifyObservation(signed, i.ObserverKey) {
		t.Fatal("observer signature accepted a substituted post-state")
	}
}

func TestM6RecoveryProtectsInterveningState(t *testing.T) {
	t.Run("recovery of recovery", func(t *testing.T) {
		f := recoveryExample(t, candidates[0])
		p, err := BuildPreview(example(candidates[0], Recover))
		if err != nil {
			t.Fatal(err)
		}
		digest, err := p.Digest()
		if err != nil {
			t.Fatal(err)
		}
		op := OperationID(digest)
		f.parent.Grant.Preview = p
		f.parent.OperationID, f.parent.Execution.OperationID, f.parent.Grant.OperationID = op, op, op
		f.parent.TargetDigest, f.parent.EffectDigest = IntentDigests(p, digest)
		f.clearance.ParentOperationID, f.clearance.ParentEffectDigest = op, f.parent.EffectDigest
		f.deny(t)
	})
	for name, change := range map[string]func(*recoveryFixture){
		"arbitrary operation": func(f *recoveryFixture) {
			f.parent.OperationID, f.parent.Grant.OperationID, f.parent.Execution.OperationID = "other", "other", "other"
			f.clearance.ParentOperationID = "other"
		},
		"missing epoch":           func(f *recoveryFixture) { f.parent.AdmissionEpoch, f.parent.Execution.LeaseGeneration = 0, 0 },
		"inconsistent deadline":   func(f *recoveryFixture) { f.parent.SourceDeadline = f.parent.SourceDeadline.Add(time.Second) },
		"grant expiry drift":      func(f *recoveryFixture) { f.parent.Grant.ExpiresAt = f.parent.Grant.ExpiresAt.Add(time.Second) },
		"invalid admission clock": func(f *recoveryFixture) { f.parent.AdmittedAt = f.parent.AdmittedAt.In(time.FixedZone("offset", 60)) },
		"early admission": func(f *recoveryFixture) {
			f.parent.AdmittedAt = f.parent.Grant.Preview.Input.CreatedAt.Add(-time.Microsecond)
			f.parent.SourceDeadline = f.parent.AdmittedAt.Add(f.parent.Grant.Preview.Definition.MaxCompletion)
		},
		"late admission": func(f *recoveryFixture) {
			f.parent.AdmittedAt = f.parent.Grant.ExpiresAt
			f.parent.SourceDeadline = f.parent.AdmittedAt.Add(f.parent.Grant.Preview.Definition.MaxCompletion)
		},
		"invalid now":                 func(f *recoveryFixture) { f.clearance.Now = f.clearance.Now.Add(time.Nanosecond) },
		"invalid issue time":          func(f *recoveryFixture) { f.clearance.IssuedAt = f.clearance.IssuedAt.Add(-time.Nanosecond) },
		"invalid expiry":              func(f *recoveryFixture) { f.clearance.ExpiresAt = f.clearance.ExpiresAt.Add(time.Nanosecond) },
		"invalid observed time":       func(f *recoveryFixture) { f.current.ObservedAt = f.current.ObservedAt.Add(time.Nanosecond) },
		"missing protection revision": func(f *recoveryFixture) { f.current.ProtectRevision = 0 },
		"missing parent":              func(f *recoveryFixture) { f.parent = Intent{} },
		"unsupported platform":        func(f *recoveryFixture) { f.parent.Grant.Preview.Input.Proposal.Definition.Platform = "linux" },
		"unsupported version":         func(f *recoveryFixture) { f.parent.Grant.Preview.Input.Proposal.Definition.Version++ },
		"unknown action":              func(f *recoveryFixture) { f.parent.Grant.Preview.Input.Proposal.Definition.Kind = "restore" },
		"wrong operation":             func(f *recoveryFixture) { f.clearance.ParentOperationID = "other" },
		"changed admission":           func(f *recoveryFixture) { f.parent.AdmissionEpoch++ },
		"undelivered invitation":      func(f *recoveryFixture) { f.parent.EndpointNonce[0]++ },
		"wrong grant":                 func(f *recoveryFixture) { f.parent.Grant.OperationID = "other" },
		"wrong execution":             func(f *recoveryFixture) { f.parent.Execution.OperationID = "other" },
		"changed case":                func(f *recoveryFixture) { f.parent.Grant.Preview.Input.CaseID = "other" },
		"changed target digest":       func(f *recoveryFixture) { f.parent.TargetDigest[0]++ },
		"changed effect digest":       func(f *recoveryFixture) { f.parent.EffectDigest[0]++ },
		"wrong cleared effect":        func(f *recoveryFixture) { f.clearance.ParentEffectDigest[0]++ },
		"unknown":                     func(f *recoveryFixture) { f.clearance.ParentState = "unknown"; f.clearance.Reconciled = true },
		"failed":                      func(f *recoveryFixture) { f.clearance.ParentState = "failed" },
		"receipt only":                func(f *recoveryFixture) { f.clearance.ParentState = "acknowledged" },
		"unreconciled partial":        func(f *recoveryFixture) { f.clearance.ParentState = "partial" },
		"open remote intent":          func(f *recoveryFixture) { f.clearance.RemoteFenced = false },
		"outside ownership":           func(f *recoveryFixture) { f.clearance.Owned = false },
		"intervening admin change":    func(f *recoveryFixture) { f.clearance.Unchanged = false },
		"external hold":               func(f *recoveryFixture) { f.clearance.NoExternalHold = false },
		"no cleanup":                  func(f *recoveryFixture) { f.clearance.Remediated = false },
		"missing clearance":           func(f *recoveryFixture) { f.clearance = Clearance{} },
		"missing owner":               func(f *recoveryFixture) { f.clearance.OwnerID = "" },
		"wrong owner role":            func(f *recoveryFixture) { f.clearance.OwnerRole = "directory" },
		"missing receipt":             func(f *recoveryFixture) { f.clearance.OwnerReceiptID = "" },
		"wrong profile":               func(f *recoveryFixture) { f.clearance.RecoveryProfile = "other" },
		"expired":                     func(f *recoveryFixture) { f.clearance.ExpiresAt = f.clearance.Now },
		"future":                      func(f *recoveryFixture) { f.clearance.IssuedAt = f.clearance.Now.Add(time.Microsecond) },
		"pre-cleared":                 func(f *recoveryFixture) { f.clearance.IssuedAt = f.current.ObservedAt.Add(-time.Microsecond) },
		"stale evidence":              func(f *recoveryFixture) { f.current.ObservedAt = f.clearance.Now.Add(-ObservationFreshness) },
		"pre-application": func(f *recoveryFixture) {
			f.current.ObservedAt = f.parent.AdmittedAt
			f.clearance.Now, f.clearance.IssuedAt = f.parent.AdmittedAt, f.parent.AdmittedAt
		},
		"missing evidence":       func(f *recoveryFixture) { f.current.EvidenceIDs = nil },
		"unclassified":           func(f *recoveryFixture) { f.current.ProtectionDigest = [32]byte{} },
		"wrong cleared identity": func(f *recoveryFixture) { f.clearance.ParentIdentity.PeerID = "other" },
		"reenrolled": func(f *recoveryFixture) {
			f.current.Identity.Endpoint.EnrolmentGeneration++
			f.clearance.ParentIdentity = f.current.Identity
		},
		"revision drift":       func(f *recoveryFixture) { f.current.Target.Revision++ },
		"path drift":           func(f *recoveryFixture) { f.current.PathID = "other" },
		"changed dependencies": func(f *recoveryFixture) { f.current.DependencyIDs[0] = "other" },
		"changed exceptions":   func(f *recoveryFixture) { f.current.ExceptionIDs = nil },
		"wrong control":        func(f *recoveryFixture) { f.current.Control = "path_reachable" },
		"changed cleanup":      func(f *recoveryFixture) { f.current.StateDigest[0]++ },
		"changed state despite unchanged receipt": func(f *recoveryFixture) {
			f.current.StateDigest[0]++
			f.clearance.CleanupDigest = f.current.StateDigest
		},
		"missing observer state": func(f *recoveryFixture) { f.clearance.PostStateDigest = [32]byte{} },
		"missing state": func(f *recoveryFixture) {
			f.current.StateDigest, f.clearance.CleanupDigest, f.clearance.PostStateDigest = [32]byte{}, [32]byte{}, [32]byte{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := recoveryExample(t, candidates[0])
			change(&f)
			f.deny(t)
		})
	}
}

func TestM6RecoveryRevocationReceipt(t *testing.T) {
	i, _, _ := effectFixture(t, candidates[2], Recover)
	r := DispatchReceipt{
		Status: ReceiptAcknowledged, ProviderRef: "provider", OperationID: i.OperationID,
		EvidenceRef: i.Grant.Preview.Input.Proposal.ParentOperationID, SourceTime: i.AdmittedAt,
		PeerID: i.Grant.Preview.Input.Observed.Identity.PeerID, AdmissionEpoch: i.AdmissionEpoch,
		TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest,
		Binding: DispatchBinding{WriterID: i.WriterID, ExecutorID: i.Execution.WorkerID,
			WriterKey: make([]byte, 32), ExecutorKey: make([]byte, 32), CredentialRevision: i.Grant.Preview.Input.CredentialRevision},
	}
	r.Binding.WriterKey[0], r.Binding.ExecutorKey[0] = 1, 2
	if err := ValidateDispatchReceipt(i, r); err != nil {
		t.Fatal(err)
	}
	r.EvidenceRef = "other"
	if ValidateDispatchReceipt(i, r) == nil {
		t.Fatal("accepted clearance acknowledgement for a different parent")
	}
}

func TestM6RecoveryChecksEveryAction(t *testing.T) {
	probes := map[Kind]string{
		IsolateHost: "owned_policy_absent_connectivity_restored", DisableAccount: "replication_and_clean_sign_in",
		RevokeSessions: "new_sign_in_and_old_sessions_rejected", StopProcess: "new_instance_identity_and_health",
	}
	for _, row := range candidates {
		t.Run(string(row.kind), func(t *testing.T) {
			f := recoveryExample(t, row)
			p, err := PlanRecovery(f.parent, f.current, f.clearance)
			d, ok := Lookup(p.Definition)
			if err != nil || !ok || p.Definition != (DefinitionRef{row.kind, Recover, row.platform, 1}) ||
				p.ParentOperationID != f.parent.OperationID || p.Target != f.current.Target || p.Reason != OwnerClearance ||
				!slices.Equal(p.EvidenceIDs, []string{"recent-a", "recent-b"}) || d.Effect != row.recover {
				t.Fatalf("wrong recovery: %+v, %v", p, err)
			}
			if row.kind == RevokeSessions && (d.After != "new_authentication_only" || d.Effect != "fresh_authentication") {
				t.Fatal("revocation clearance must leave old sessions revoked")
			}
			f.current.EvidenceIDs[0] = "changed"
			if !slices.Equal(p.EvidenceIDs, []string{"recent-a", "recent-b"}) {
				t.Fatal("proposal aliases the caller's evidence")
			}

			f = recoveryExample(t, row)
			f.clearance.ParentState, f.clearance.Reconciled = "partial", true
			if _, err := PlanRecovery(f.parent, f.current, f.clearance); err != nil {
				t.Fatalf("fenced and reconciled owned effect: %v", err)
			}
			f.clearance.RemoteFenced = false
			f.deny(t)
			f.clearance.RemoteFenced, f.clearance.Owned = true, false
			f.deny(t)

			f = recoveryExample(t, row)
			switch row.kind {
			case IsolateHost:
				f.current.Identity.Endpoint.BootID = "other"
			case StopProcess:
				f.current.Identity.Process.RecoveryProfileID = "other"
			case DisableAccount:
				f.current.ReplicaIDs[0] = "other"
			case RevokeSessions:
				f.current.RelyingServiceIDs[0] = "other"
			}
			f.clearance.ParentIdentity = f.current.Identity
			f.deny(t)

			i, o, key := effectFixture(t, row, Recover)
			v, err := EvaluateEffect(i, signEffect(t, o, key), o.ObservedAt)
			if err != nil || !v.VerifiedRecovery || v.State != "recovered" || v.Contained {
				t.Fatalf("independent recovery verification: %+v, %v", v, err)
			}
			j := slices.Index(o.Effects, EffectCheck{probes[row.kind], CheckPass})
			if j < 0 {
				t.Fatal("missing action-specific recovery probe")
			}
			o.Effects[j].Result = CheckFail
			v, err = EvaluateEffect(i, signEffect(t, o, key), o.ObservedAt)
			if err != nil || v.VerifiedRecovery || v.State != "recovery_failed" || len(v.Gaps) == 0 {
				t.Fatalf("failed recovery lost its gap: %+v, %v", v, err)
			}
		})
	}
}
