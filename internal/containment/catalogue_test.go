package containment

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type candidate struct {
	kind           Kind
	platform       Platform
	target         TargetKind
	apply, recover string
	before, after  string
}

var candidates = []candidate{
	{"isolate_host", "windows", "endpoint", "isolate_host", "release_isolation", "path_reachable", "owned_isolation"},
	{"disable_account", "ad_ds", "directory", "disable_account", "reenable_account", "account_enabled", "owned_disable"},
	{"revoke_sessions", "entra", "directory", "revoke_sessions", "fresh_authentication", "prior_sessions_valid", "prior_sessions_revoked"},
	{"stop_process", "windows", "process", "stop_process", "clean_restart", "instance_running", "instance_exited"},
}

func example(c candidate, d Direction) PreviewInput {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	proposal := ProposalInput{Definition: DefinitionRef{c.kind, d, c.platform, 1}, Target: TargetRef{"example-target", 1, c.target}, Reason: "harmful_path", EvidenceIDs: []string{"example-b", "example-a"}}
	pre := c.before
	if d == "recover" {
		proposal.ParentOperationID = "example-parent"
		proposal.Reason = "owner_clearance"
		pre = c.after
	}
	id := Identity{Kind: c.target, PeerID: "example-peer", ConfigDigest: [32]byte{1}}
	if c.target == "directory" {
		id.Directory = DirectoryIdentity{ObjectID: "11111111-1111-4111-8111-111111111111", ScopeID: "example-scope"}
		proposal.Target.ID = id.Directory.ObjectID
		if c.platform == "ad_ds" {
			id.Directory.DomainGUID = "22222222-2222-4222-8222-222222222222"
			id.Directory.SID = "S-1-5-21-111111111-222222222-333333333-1001"
		} else {
			id.Directory.IssuerID = "33333333-3333-4333-8333-333333333333"
		}
	} else {
		id.Endpoint = EndpointIdentity{"example-asset", "example-client", "example-build", "example-boot", 1, 1}
		proposal.Target.ID = id.Endpoint.AssetID
		if c.target == "process" {
			id.Process = ProcessIdentity{123, "example-start", "example-profile", [32]byte{2}}
			proposal.Target.ID = id.ProcessTargetID()
		}
	}
	end := now.Add(5 * time.Minute)
	in := PreviewInput{Proposal: proposal, TenantID: "example-tenant", CaseID: "example-case", RequestID: "example-request", RequesterID: "example-operator", ProposalID: "example-proposal", Revision: 1, ProposalRevision: 1,
		Observed:     ObservedState{Target: proposal.Target, Identity: id, Control: pre, PathID: "example-path", StateDigest: [32]byte{3}, ObservedAt: now, ProtectRevision: 1, EvidenceIDs: []string{"example-y", "example-x"}},
		PolicyDigest: [32]byte{4}, CatalogueDigest: CatalogueDigest(), QualificationDigest: [32]byte{5}, AuthorityRevision: 1, CredentialRevision: 1, CreatedAt: now, ApprovalExpiresAt: end, DispatchExpiresAt: end, CaseExpiresAt: end, AuthorityExpiresAt: end, IdentityExpiresAt: end, CredentialExpiresAt: end}
	in.Observed.ProtectionDigest = [32]byte{6}
	if d == Recover {
		in.Clearance = RecoveryClearance{
			OwnerID: "example-owner", ParentOperationID: proposal.ParentOperationID,
			ParentIdentity: id, ParentEffectDigest: [32]byte{7}, IssuedAt: now, ExpiresAt: end,
		}
	}
	in.Observed.DependencyIDs = []string{"example-dep-b", "example-dep-a"}
	if c.kind == "isolate_host" {
		in.Observed.ExceptionIDs = []string{"example-path-b", "example-path-a"}
	}
	if c.platform == "ad_ds" {
		in.Observed.ReplicaIDs = []string{"example-replica-b", "example-replica-a"}
	}
	if c.target == "directory" {
		in.Observed.RelyingServiceIDs = []string{"example-service-b", "example-service-a"}
	}
	return in
}

func TestM6DecisionSignature(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p, err := BuildPreview(example(candidates[1], Recover))
	if err != nil {
		t.Fatal(err)
	}
	g := Grant{
		Preview: p, Approver: Actor{OperatorID: "example-approver", ReauthenticatedAt: p.Input.CreatedAt},
		RequesterDelegationRevision: 1, ApproverDelegationRevision: 2, OwnerDelegationRevision: 3,
		OperationID: "example-operation", JobID: "example-job", Incarnation: "example-store",
		StopGeneration: 1, ExpiresAt: p.Input.ApprovalExpiresAt,
	}
	if _, err := SignGrant(nil, g); err == nil {
		t.Error("accepted missing signing key")
	}
	apply := g
	apply.Preview, err = BuildPreview(example(candidates[1], Apply))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SignGrant(private, apply); err == nil {
		t.Error("signed application with recovery delegation")
	}
	apply.OwnerDelegationRevision = 0
	if _, err := SignGrant(private, apply); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Grant){
		"self":       func(v *Grant) { v.Approver.OperatorID = strings.ToUpper(p.Input.RequesterID) },
		"owner":      func(v *Grant) { v.Approver.OperatorID = strings.ToUpper(p.Input.Clearance.OwnerID) },
		"agent":      func(v *Grant) { v.Approver.RunID = "example-run" },
		"precision":  func(v *Grant) { v.Approver.ReauthenticatedAt = p.Input.CreatedAt.Add(time.Nanosecond) },
		"deadline":   func(v *Grant) { v.ExpiresAt = v.ExpiresAt.Add(-time.Microsecond) },
		"revision":   func(v *Grant) { v.RequesterDelegationRevision = 0 },
		"no-owner":   func(v *Grant) { v.OwnerDelegationRevision = 0 },
		"bad-owner":  func(v *Grant) { v.OwnerDelegationRevision = -1 },
		"generation": func(v *Grant) { v.StopGeneration = 0 },
		"preview":    func(v *Grant) { v.Preview.Definition.After = "other" },
	} {
		bad := g
		change(&bad)
		if _, err := SignGrant(private, bad); err == nil {
			t.Errorf("signed invalid %s", name)
		}
	}
	g.SignedBinding, err = SignGrant(private, g)
	if err != nil || VerifyGrant(public, g) != nil {
		t.Fatalf("valid grant failed: %v", err)
	}
	// Pin the v1 signing domain and encoding independently of VerifyGrant.
	message, err := hex.DecodeString("fda78ca2826392304ae024ecbd477ddfca1c4c407875972f17d234deffb7d61f")
	if err != nil || !ed25519.Verify(public, message, g.SignedBinding) {
		t.Fatal("v1 recovery grant binding changed")
	}
	if _, err := SignGrant(private, g); err == nil || VerifyGrant(nil, g) == nil || VerifyGrant(other, g) == nil {
		t.Error("accepted a signed input or wrong verification key")
	}
	for name, change := range map[string]func(*Grant){
		"case":        func(v *Grant) { v.Preview.Input.CaseID = "example-other" },
		"proposal":    func(v *Grant) { v.Preview.Input.ProposalRevision++ },
		"approver":    func(v *Grant) { v.Approver.OperatorID = "example-other" },
		"reauth":      func(v *Grant) { v.Approver.ReauthenticatedAt = p.Input.CreatedAt.Add(time.Second) },
		"requester":   func(v *Grant) { v.RequesterDelegationRevision++ },
		"delegation":  func(v *Grant) { v.ApproverDelegationRevision++ },
		"owner":       func(v *Grant) { v.OwnerDelegationRevision++ },
		"operation":   func(v *Grant) { v.OperationID = "example-other" },
		"job":         func(v *Grant) { v.JobID = "example-other" },
		"incarnation": func(v *Grant) { v.Incarnation = "example-other" },
		"stop":        func(v *Grant) { v.StopGeneration++ },
		"signature":   func(v *Grant) { v.SignedBinding = v.SignedBinding[:32] },
	} {
		bad := g
		change(&bad)
		if VerifyGrant(public, bad) == nil {
			t.Errorf("accepted substituted %s", name)
		}
	}
}

func TestM6DecisionRegistrationIdentity(t *testing.T) {
	for _, candidate := range candidates {
		in := example(candidate, Apply)
		id, ref, target := in.Observed.Identity, in.Proposal.Definition, in.Proposal.Target
		if !id.ValidFor(ref, target) {
			t.Fatalf("invalid fixture for %s", ref.Kind)
		}
		wrong := target
		wrong.ID = "example-other"
		if id.ValidFor(ref, wrong) {
			t.Error("accepted mismatched target")
		}
		ref.Version++
		if id.ValidFor(ref, target) {
			t.Error("accepted unregistered definition")
		}
	}
}

func TestM6DecisionProposalDigest(t *testing.T) {
	in := example(candidates[0], Apply)
	h, err := ProposalDigest(in)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(in.Proposal.EvidenceIDs)
	if got, err := ProposalDigest(in); err != nil || got != h {
		t.Fatal("proposal evidence must have canonical order")
	}
	for _, change := range []func(*PreviewInput){
		func(v *PreviewInput) { v.CaseID = "example-other" },
		func(v *PreviewInput) { v.TenantID = "example-other" },
		func(v *PreviewInput) { v.ProposalID = "example-other" },
		func(v *PreviewInput) { v.RequestID = "example-other" },
		func(v *PreviewInput) { v.Revision++ },
		func(v *PreviewInput) { v.ProposalRevision++ },
		func(v *PreviewInput) { v.Proposal.Target.Revision++ },
	} {
		other := in
		change(&other)
		if got, err := ProposalDigest(other); err == nil && got == h {
			t.Fatal("proposal substitution accepted")
		}
	}
}

func TestM6CatalogueRejectsUnregisteredInput(t *testing.T) {
	in := example(candidates[0], "apply")
	if _, ok := Lookup(in.Proposal.Definition); !ok {
		t.Error("registered Windows isolation missing")
	}
	for _, ref := range []DefinitionRef{
		{"isolate_host", "apply", "windows", 2},
		{"stop_process", "apply", "linux", 1},
		{"isolate_host", "apply", "macos", 1},
		{"disable_account", "apply", "entra", 1},
		{"revoke_sessions", "apply", "ad_ds", 1},
		{"isolate_host", "undo", "windows", 1},
		{"execute", "apply", "windows", 1},
	} {
		if _, ok := Lookup(ref); ok {
			t.Errorf("unexpected definition %+v", ref)
		}
	}
	raw, _ := json.Marshal(in.Proposal)
	var decoded ProposalInput
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"[" + string(raw) + "]", `{"targets":[],` + string(raw[1:]), `{"target":{},` + string(raw[1:]), `{"Target":{},` + string(raw[1:]),
		strings.Replace(string(raw), `"kind":`, `"kind":"execute","kind":`, 1),
		strings.Replace(string(raw), `"id":`, `"command":"example","id":`, 1),
		strings.Replace(string(raw), "isolate_host", "execute", 1),
	} {
		if err := json.Unmarshal([]byte(bad), &decoded); err == nil {
			t.Errorf("accepted malformed proposal %s", bad)
		}
	}
	for name, change := range map[string]func(*PreviewInput){
		"missing exceptions":     func(i *PreviewInput) { i.Observed.ExceptionIDs = nil },
		"missing dependencies":   func(i *PreviewInput) { i.Observed.DependencyIDs = nil },
		"missing replicas":       func(i *PreviewInput) { *i = example(candidates[1], "apply"); i.Observed.ReplicaIDs = nil },
		"missing services":       func(i *PreviewInput) { *i = example(candidates[2], "recover"); i.Observed.RelyingServiceIDs = nil },
		"unrelated replicas":     func(i *PreviewInput) { i.Observed.ReplicaIDs = []string{"example-replica"} },
		"duplicate dependencies": func(i *PreviewInput) { i.Observed.DependencyIDs = []string{"example-a", "example-a"} },
		"bad exception":          func(i *PreviewInput) { i.Observed.ExceptionIDs = []string{"*"} },
		"target":                 func(i *PreviewInput) { i.Proposal.Target.Kind = "directory"; i.Observed.Target = i.Proposal.Target },
		"substitution":           func(i *PreviewInput) { i.Observed.Target.ID = "example-other" },
		"generic":                func(i *PreviewInput) { i.Proposal.Reason = "command" },
		"selector":               func(i *PreviewInput) { i.Proposal.Target.ID = "*"; i.Observed.Target = i.Proposal.Target },
		"mixed":                  func(i *PreviewInput) { i.Observed.Identity.Directory.SID = "example-sid" },
		"unregistered":           func(i *PreviewInput) { i.Proposal.Definition.Version++ },
		"parent":                 func(i *PreviewInput) { i.Proposal.ParentOperationID = "example-parent" },
		"missing parent":         func(i *PreviewInput) { *i = example(candidates[1], "recover"); i.Proposal.ParentOperationID = "" },
		"duplicate":              func(i *PreviewInput) { i.Proposal.EvidenceIDs = []string{"example-a", "example-a"} },
		"missing evidence":       func(i *PreviewInput) { i.Observed.EvidenceIDs = nil },
		"too many": func(i *PreviewInput) {
			for j := range 63 {
				i.Proposal.EvidenceIDs = append(i.Proposal.EvidenceIDs, fmt.Sprintf("example-%d", j))
			}
		},
		"catalogue drift":       func(i *PreviewInput) { i.CatalogueDigest[0]++ },
		"missing peer":          func(i *PreviewInput) { i.Observed.Identity.PeerID = "" },
		"missing configuration": func(i *PreviewInput) { i.Observed.Identity.ConfigDigest = [32]byte{} },
		"missing policy":        func(i *PreviewInput) { i.PolicyDigest = [32]byte{} },
		"missing qualification": func(i *PreviewInput) { i.QualificationDigest = [32]byte{} },
		"missing protection":    func(i *PreviewInput) { i.Observed.ProtectRevision = 0 },
		"missing boot":          func(i *PreviewInput) { i.Observed.Identity.Endpoint.BootGeneration = 0 },
		"split deadline":        func(i *PreviewInput) { i.ApprovalExpiresAt = i.CreatedAt.Add(time.Minute) },
		"short case":            func(i *PreviewInput) { i.CaseExpiresAt = i.CreatedAt.Add(time.Minute) },
		"short identity":        func(i *PreviewInput) { i.IdentityExpiresAt = i.CreatedAt.Add(time.Minute) },
		"short authority":       func(i *PreviewInput) { i.AuthorityExpiresAt = i.CreatedAt.Add(time.Minute) },
		"expired":               func(i *PreviewInput) { i.ApprovalExpiresAt = i.CreatedAt; i.DispatchExpiresAt = i.CreatedAt },
		"late": func(i *PreviewInput) {
			i.ApprovalExpiresAt = i.CreatedAt.Add(6 * time.Minute)
			i.DispatchExpiresAt = i.ApprovalExpiresAt
			i.AuthorityExpiresAt = i.ApprovalExpiresAt
			i.IdentityExpiresAt = i.ApprovalExpiresAt
			i.CaseExpiresAt = i.ApprovalExpiresAt
			i.CredentialExpiresAt = i.ApprovalExpiresAt
		},
		"short credential": func(i *PreviewInput) { i.CredentialExpiresAt = i.CreatedAt.Add(time.Minute) },
		"fraction":         func(i *PreviewInput) { i.CreatedAt = i.CreatedAt.Add(time.Nanosecond) },
		"future":           func(i *PreviewInput) { i.Observed.ObservedAt = i.CreatedAt.Add(time.Second) },
		"wrong control":    func(i *PreviewInput) { i.Observed.Control = "owned_isolation" },
		"missing SID":      func(i *PreviewInput) { *i = example(candidates[1], "apply"); i.Observed.Identity.Directory.SID = "" },
		"malformed SID": func(i *PreviewInput) {
			*i = example(candidates[1], "apply")
			i.Observed.Identity.Directory.SID = "S-1-5-21-0-0-0-0"
		},
		"invalid issuer": func(i *PreviewInput) {
			*i = example(candidates[2], "apply")
			i.Observed.Identity.Directory.IssuerID = "example-invalid"
		},
		"zero object": func(i *PreviewInput) {
			*i = example(candidates[2], "apply")
			i.Observed.Identity.Directory.ObjectID = "00000000-0000-0000-0000-000000000000"
		},
		"missing start": func(i *PreviewInput) { *i = example(candidates[3], "apply"); i.Observed.Identity.Process.StartID = "" },
	} {
		i := example(candidates[0], "apply")
		change(&i)
		if _, err := BuildPreview(i); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestM6PreviewBindsExactEffect(t *testing.T) {
	if got := fmt.Sprintf("%x", CatalogueDigest()); got != "2c55106cd5c992cc36ef1b30203946850078f5cb45b767ea48a7fcabff590d02" {
		t.Errorf("v1 catalogue changed: %s", got)
	}
	for _, c := range candidates {
		for _, d := range []Direction{"apply", "recover"} {
			in := example(c, d)
			p, err := BuildPreview(in)
			if err != nil {
				t.Fatalf("%s/%s preview: %v", c.kind, d, err)
			}
			def := p.Definition
			scope := map[Kind][2]string{
				"isolate_host":    {"one_enrolled_endpoint", "one_enrolled_endpoint"},
				"disable_account": {"one_directory_object", "one_directory_object"},
				"revoke_sessions": {"all_issuer_sessions_one_principal", "one_principal_fresh_authentication_old_sessions_unchanged"},
				"stop_process":    {"one_process_instance", "one_registered_workload_new_instance"},
			}[c.kind]
			if (d == Apply && def.BlastRadius != scope[0]) || (d == Recover && def.BlastRadius != scope[1]) {
				t.Errorf("incorrect %s/%s scope %s", c.kind, d, def.BlastRadius)
			}
			effect, before, after := c.apply, c.before, c.after
			if d == "recover" {
				effect, before, after = c.recover, c.after, c.before
				if c.kind == "revoke_sessions" {
					after = "new_authentication_only"
				}
				if c.kind == "stop_process" {
					after = "healthy_new_instance"
				}
			}
			if def.Effect != effect || def.Before != before || def.After != after || def.TargetKind != c.target || def.RecoveryKind != c.recover || def.Ref != in.Proposal.Definition || def.BlastRadius == "" || def.Disruption == "" || def.Dependencies == "" || len(def.Survivals) == 0 || def.RecoveryConditions == "" || len(def.Verification) == 0 || def.MaxAdmission <= 0 || def.MaxCompletion <= 0 {
				t.Fatalf("wrong effect %+v", def)
			}
			digest, err := p.Digest()
			if err != nil || digest == [32]byte{} {
				t.Fatalf("invalid digest %v", err)
			}
			slices.Reverse(in.Proposal.EvidenceIDs)
			slices.Reverse(in.Observed.EvidenceIDs)
			for _, refs := range [][]string{in.Observed.DependencyIDs, in.Observed.ExceptionIDs, in.Observed.ReplicaIDs, in.Observed.RelyingServiceIDs} {
				slices.Reverse(refs)
			}
			other, err := BuildPreview(in)
			if err != nil || !reflect.DeepEqual(other, p) || !slices.IsSorted(p.Input.Proposal.EvidenceIDs) || !slices.IsSorted(p.Input.Observed.EvidenceIDs) {
				t.Fatal("unstable evidence order")
			}
			in.Proposal.EvidenceIDs[0] = "example-other"
			in.Observed.EvidenceIDs[0] = "example-other"
			if got, err := p.Digest(); err != nil || got != digest {
				t.Fatal("preview aliases input")
			}
			mutateFields(t, reflect.ValueOf(&p).Elem(), "preview", func(field string) {
				if got, err := p.Digest(); err == nil && got == digest {
					t.Errorf("digest ignored %s", field)
				}
				if strings.HasPrefix(field, "preview.Input.") {
					if q, err := BuildPreview(p.Input); err == nil {
						if got, err := q.Digest(); err != nil || got == digest {
							t.Errorf("build lost %s", field)
						}
					}
				}
			})
		}
	}
}

// Exercise every leaf, including zero fields in inactive identity variants.
func mutateFields(t *testing.T, v reflect.Value, name string, check func(string)) {
	t.Helper()
	if v.Type() == reflect.TypeFor[time.Time]() {
		old := v.Interface().(time.Time)
		v.Set(reflect.ValueOf(old.Add(time.Microsecond)))
		check(name)
		v.Set(reflect.ValueOf(old))
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		old := v.Bool()
		v.SetBool(!old)
		check(name)
		v.SetBool(old)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			mutateFields(t, v.Field(i), name+"."+v.Type().Field(i).Name, check)
		}
	case reflect.Slice, reflect.Array:
		if v.Len() == 0 {
			old := v.Interface()
			v.Set(reflect.ValueOf([]string{"example-extra"}))
			check(name)
			v.Set(reflect.ValueOf(old))
			return
		}
		mutateFields(t, v.Index(0), name+"[0]", check)
	case reflect.String:
		old := v.String()
		v.SetString(old + "x")
		check(name)
		v.SetString(old)
	case reflect.Int64:
		old := v.Int()
		v.SetInt(old + 1)
		check(name)
		v.SetInt(old)
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		old := v.Uint()
		v.SetUint(old + 1)
		check(name)
		v.SetUint(old)
	default:
		t.Fatalf("no mutation for %s", name)
	}
}
