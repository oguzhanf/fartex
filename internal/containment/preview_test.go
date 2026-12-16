package containment

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestM6ProtectionDigestBindsEvaluation(t *testing.T) {
	in := example(candidates[1], Apply)
	p := Protection{
		TenantID: in.TenantID, CaseID: in.CaseID, Target: in.Observed.Target,
		Identity: in.Observed.Identity, Class: "ordinary_user", Revision: 1,
		ObservedAt: in.CreatedAt, ValidUntil: in.DispatchExpiresAt,
		Independent: true, OwnerEnrolled: true, GroupsComplete: true, DependenciesClear: true,
		TransitivePrivilege: Clear, PrimaryGroupPrivilege: Clear, DomainController: Clear,
		FartexHost: Clear, ControlPlane: Clear, EndpointAgent: Clear, Responder: Clear,
		EmergencyAccess: Clear, Privileged: Clear, ServiceIdentity: Clear,
	}
	digest, err := p.Digest()
	if err != nil || digest == [32]byte{} {
		t.Fatalf("invalid protection digest: %v", err)
	}
	mutateFields(t, reflect.ValueOf(&p).Elem(), "protection", func(field string) {
		if got, err := p.Digest(); err == nil && got == digest {
			t.Errorf("digest ignored %s", field)
		}
	})
}

func TestM6RecoveryClearance(t *testing.T) {
	for name, mutate := range map[string]func(*PreviewInput){
		"missing":                   func(i *PreviewInput) { i.Clearance = RecoveryClearance{} },
		"invalid owner":             func(i *PreviewInput) { i.Clearance.OwnerID = "*" },
		"other operation":           func(i *PreviewInput) { i.Clearance.ParentOperationID = "example-other" },
		"other identity":            func(i *PreviewInput) { i.Clearance.ParentIdentity.ConfigDigest[0]++ },
		"missing effect":            func(i *PreviewInput) { i.Clearance.ParentEffectDigest = [32]byte{} },
		"missing issue time":        func(i *PreviewInput) { i.Clearance.IssuedAt = time.Time{} },
		"future":                    func(i *PreviewInput) { i.Clearance.IssuedAt = i.CreatedAt.Add(time.Microsecond) },
		"non-UTC":                   func(i *PreviewInput) { i.Clearance.IssuedAt = i.CreatedAt.In(time.FixedZone("example", 3600)) },
		"short":                     func(i *PreviewInput) { i.Clearance.ExpiresAt = i.DispatchExpiresAt.Add(-time.Microsecond) },
		"fraction":                  func(i *PreviewInput) { i.Clearance.ExpiresAt = i.DispatchExpiresAt.Add(time.Nanosecond) },
		"missing protection digest": func(i *PreviewInput) { i.Observed.ProtectionDigest = [32]byte{} },
		"apply with clearance": func(i *PreviewInput) {
			clearance := i.Clearance
			*i = example(candidates[1], Apply)
			i.Clearance = clearance
		},
	} {
		in := example(candidates[1], Recover)
		mutate(&in)
		if _, err := BuildPreview(in); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestM6DirectProposalRequiresEOF(t *testing.T) {
	raw, err := json.Marshal(example(candidates[0], Apply).Proposal)
	if err != nil {
		t.Fatal(err)
	}
	var p ProposalInput
	if err := p.UnmarshalJSON(append(raw, ' ', '\n')); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{" {}", " null", "x", "]", "\x00"} {
		if err := p.UnmarshalJSON([]byte(string(raw) + suffix)); err == nil {
			t.Errorf("accepted trailing %q", suffix)
		}
	}
}

func TestM6ReservedRID(t *testing.T) {
	for _, sid := range []string{"S-1-5-18", "S-1-5-32-544", "S-1-5-21-111111111-222222222-333333333-0500"} {
		in := example(candidates[1], Apply)
		in.Observed.Identity.Directory.SID = sid
		if _, err := BuildPreview(in); err == nil {
			t.Errorf("accepted well-known or noncanonical SID %s", sid)
		}
	}
	for _, rid := range []int{1, 500, 501, 502, 512, 999, 1000} {
		in := example(candidates[1], Apply)
		in.Observed.Identity.Directory.SID = fmt.Sprintf("S-1-5-21-111111111-222222222-333333333-%d", rid)
		if _, err := BuildPreview(in); (err == nil) != (rid == 1000) {
			t.Errorf("unexpected result for RID %d: %v", rid, err)
		}
	}
}

func TestM6TargetMatchesIdentity(t *testing.T) {
	for _, c := range candidates {
		in := example(c, Apply)
		in.Proposal.Target.ID = "example-other"
		in.Observed.Target = in.Proposal.Target
		if _, err := BuildPreview(in); err == nil {
			t.Errorf("accepted mismatched %s target", c.kind)
		}
	}
	in := example(candidates[3], Apply)
	in.Observed.Identity.Process.PID++
	if _, err := BuildPreview(in); err == nil {
		t.Error("accepted changed process instance")
	}
}

func TestM6PreviewGolden(t *testing.T) {
	p, err := BuildPreview(example(candidates[1], Recover))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", digest); got != "772aa68b92f0ec06782bfc4b5a94c66907be73def106b43f0c4a6f8363251f6f" {
		t.Errorf("v1 recovery preview changed: %s", got)
	}
}
