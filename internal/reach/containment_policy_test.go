package reach

import (
	"context"
	"strings"
	"testing"
	"time"

	data "github.com/oguzhanf/fartex/deploy/containment"
	c "github.com/oguzhanf/fartex/internal/containment"
)

func TestM6PolicyDeniesByDefault(t *testing.T) {
	raw := string(data.Policy())
	row := strings.Split(raw, "\n")[4] + "\n"
	for _, bad := range []string{"", "{}", raw + "{}", strings.Replace(raw, row, "", 1), strings.Replace(raw, row, row+row, 1),
		strings.Replace(raw, `"tier":1`, `"tier":1,"tier":1`, 1), strings.Replace(raw, `"tier":1`, `"tier":0`, 1)} {
		if _, err := ParseContainmentRules([]byte(bad)); err == nil {
			t.Error("invalid rules accepted")
		}
	}
	in, r, trust := policyExample(t, c.IsolateHost, c.Apply)
	p := GoPolicy{Revision: 1}
	if explicitAllow(t.Context(), true, ErrContainmentDenied, func() (bool, error) { return true, context.Canceled }) != ErrContainmentDenied {
		t.Error("allowed result with error")
	}
	preview := in
	preview.Phase = "preview"
	preview.Approver, preview.ApproverID, preview.ApproverRevision = c.Delegation{}, "", 0
	if ok, err := p.allowContainment(t.Context(), preview, r, trust); !ok || err != nil {
		t.Fatal("eligible preview denied")
	}
	if ValidateContainmentFacts(t.Context(), &p, preview, r) != nil || !EligibleContainmentAsset(preview) {
		t.Fatal("consistent fixture rejected")
	}
	preview.Phase = "approval"
	expectRefusal(t, preview, r, trust)
	if EvaluateContainment(t.Context(), &p, in, r) == nil {
		t.Error("production accepted untrusted receipt")
	}
	if EvaluateContainment(t.Context(), nil, in, r) == nil {
		t.Error("missing evaluator")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if ok, _ := p.allowContainment(ctx, in, r, trust); ok {
		t.Error("cancelled evaluation allowed")
	}
	for name, change := range map[string]func(*c.PolicyInput){
		"inventory-digest": func(i *c.PolicyInput) { i.Current.ProtectionDigest[0]++ },
		"expired":          func(i *c.PolicyInput) { i.Now = i.Preview.Input.DispatchExpiresAt },
		"zero-clock":       func(i *c.PolicyInput) { i.Now = time.Time{} },
		"non-utc-clock":    func(i *c.PolicyInput) { i.Now = i.Now.In(time.FixedZone("example", 0)) },
		"stale-inventory":  func(i *c.PolicyInput) { i.Inventory.ObservedAt = i.Now.Add(-5 * time.Minute) },
		"short-delegation": func(i *c.PolicyInput) {
			i.Approver.ExpiresAt = i.Preview.Input.DispatchExpiresAt.Add(-time.Microsecond)
		},
		"other-tenant":     func(i *c.PolicyInput) { i.Requester.TenantID = "example-other" },
		"other-class":      func(i *c.PolicyInput) { i.Approver.Class = "noncritical_member_server" },
		"other-operator":   func(i *c.PolicyInput) { i.ApproverID = "example-other" },
		"preview-approver": func(i *c.PolicyInput) { i.Phase = "preview" },
		"case-variant-self": func(i *c.PolicyInput) {
			i.ApproverID = strings.ToUpper(i.Requester.Actor.OperatorID)
			i.Approver.Actor.OperatorID = i.ApproverID
		},
		"changed-class": func(i *c.PolicyInput) {
			i.Inventory.Class = "noncritical_member_server"
			i.Inventory.HostClass = i.Inventory.Class
			i.Requester.Class, i.Approver.Class = i.Inventory.Class, i.Inventory.Class
		},
		"malformedEvidence": func(i *c.PolicyInput) { i.Current.EvidenceIDs = []string{"bad/ref"} },
		"duplicateEvidence": func(i *c.PolicyInput) { i.Current.EvidenceIDs = []string{"example-ref", "example-ref"} },
		"malformedActor":    func(i *c.PolicyInput) { i.ApproverID = "bad/actor"; i.Approver.Actor.OperatorID = i.ApproverID },
		"prestate":          func(i *c.PolicyInput) { i.Current.StateDigest[0]++ },
		"unverified":        func(i *c.PolicyInput) { i.Scope.Verified = false },
		"stale":             func(i *c.PolicyInput) { i.Current.ObservedAt = i.Now.Add(-time.Hour) },
		"deadline":          func(i *c.PolicyInput) { i.Scope.CredentialExpiresAt = i.Now },
		"action":            func(i *c.PolicyInput) { i.Scope.Definition.Version++ },
		"recovery":          func(i *c.PolicyInput) { i.Phase = "recovery" },
		"phase":             func(i *c.PolicyInput) { i.Phase = "unknown" },
		"future":            func(i *c.PolicyInput) { i.Now = i.Now.Add(-time.Minute) },
		"digest":            func(i *c.PolicyInput) { i.ExpectedDigest[0]++ },
		"scope":             func(i *c.PolicyInput) { i.Scope.CaseID = "example-other" },
		"target":            func(i *c.PolicyInput) { i.Scope.Target.Revision++ },
		"authority":         func(i *c.PolicyInput) { i.Scope.AuthorityRevision++ },
		"credential":        func(i *c.PolicyInput) { i.Scope.CredentialRevision++ },
		"revoked":           func(i *c.PolicyInput) { i.Scope.Revoked = true },
		"offline":           func(i *c.PolicyInput) { i.Scope.Connected = false },
		"read":              func(i *c.PolicyInput) { i.Scope.ReadAuthorized = false },
		"stop":              func(i *c.PolicyInput) { i.Scope.Armed = false },
		"generation":        func(i *c.PolicyInput) { i.Scope.StopGeneration++ },
		"qualification":     func(i *c.PolicyInput) { i.Receipt.Digest[0]++ },
		"profile":           func(i *c.PolicyInput) { i.Receipt.Profile = "example-other" },
		"self": func(i *c.PolicyInput) {
			i.Approver.Actor.OperatorID = i.Requester.Actor.OperatorID
			i.ApproverID = i.Requester.Actor.OperatorID
		},
		"shared":        func(i *c.PolicyInput) { i.Approver.NamedHuman = false },
		"worker":        func(i *c.PolicyInput) { i.Requester.Actor.WorkerID = "example-worker" },
		"self-assigned": func(i *c.PolicyInput) { i.Approver.IndependentGrant = false },
		"membership":    func(i *c.PolicyInput) { i.Requester.Member = false },
		"role":          func(i *c.PolicyInput) { i.Approver.Permission = "request" },
		"delegation":    func(i *c.PolicyInput) { i.Approver.Revision++ },
		"reauth":        func(i *c.PolicyInput) { i.Approver.Actor.ReauthenticatedAt = i.Now.Add(-time.Hour) },
		"reauth-limit":  func(i *c.PolicyInput) { i.Approver.Actor.ReauthenticatedAt = i.Now.Add(-5 * time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := in
			change(&bad)
			expectRefusal(t, bad, r, trust)
			if ValidateContainmentFacts(t.Context(), &p, bad, r) == nil {
				t.Error("inconsistent fixture accepted")
			}
			if name == "changed-class" {
				// Even a valid refreshed evaluation cannot replace the approved one.
				var err error
				bad.Current.ProtectionDigest, err = bad.Inventory.Digest()
				if err != nil {
					t.Fatal(err)
				}
				expectRefusal(t, bad, r, trust)
			}
		})
	}
	altered := r
	altered.Rows[0].Tier = 0
	expectRefusal(t, in, altered, trust)
	altered = r
	altered.Rows[1] = r.Rows[0]
	expectRefusal(t, in, altered, trust)
	for _, direction := range []c.Direction{c.Apply, c.Recover} {
		for _, kind := range []c.Kind{c.IsolateHost, c.StopProcess, c.DisableAccount, c.RevokeSessions} {
			v, r, trust := policyExample(t, kind, direction)
			if ok, err := p.allowContainment(t.Context(), v, r, trust); !ok || err != nil {
				t.Fatalf("eligible %s %s denied: %v", kind, direction, err)
			}
			if EvaluateContainment(t.Context(), &p, v, r) == nil {
				t.Error("fixture escaped")
			}
			if direction == c.Recover {
				v.Phase = "recovery"
				if ok, err := p.allowContainment(t.Context(), v, r, trust); !ok || err != nil {
					t.Fatal("eligible recovery denied")
				}
				v.CurrentClearance = c.RecoveryClearance{}
				expectRefusal(t, v, r, trust)
			}
		}
	}
}

func TestM6PolicyRecoveryLineage(t *testing.T) {
	in, r, trust := policyExample(t, c.StopProcess, c.Recover)
	for name, change := range map[string]func(*c.PolicyInput){
		"missing":        func(i *c.PolicyInput) { i.CurrentClearance = c.RecoveryClearance{} },
		"reissued":       func(i *c.PolicyInput) { i.CurrentClearance.IssuedAt = i.Now.Add(-time.Second) },
		"expired":        func(i *c.PolicyInput) { i.CurrentClearance.ExpiresAt = i.Now },
		"owner":          func(i *c.PolicyInput) { i.Owner.Actor.OperatorID = "example-other" },
		"shared":         func(i *c.PolicyInput) { i.Owner.NamedHuman = false },
		"unauthorized":   func(i *c.PolicyInput) { i.Owner.Permission = "approve" },
		"owner-tenant":   func(i *c.PolicyInput) { i.Owner.TenantID = "example-other" },
		"owner-expiry":   func(i *c.PolicyInput) { i.Owner.ExpiresAt = i.Now },
		"owner-revision": func(i *c.PolicyInput) { i.Owner.Revision++ },
		"owner-reauth":   func(i *c.PolicyInput) { i.Owner.Actor.ReauthenticatedAt = i.Now.Add(-5 * time.Minute) },
		"unapplied":      func(i *c.PolicyInput) { i.Parent.Applied = false },
		"operation":      func(i *c.PolicyInput) { i.Parent.OperationID = "example-other" },
		"parent-tenant":  func(i *c.PolicyInput) { i.Parent.TenantID = "example-other" },
		"parent-case":    func(i *c.PolicyInput) { i.Parent.CaseID = "example-other" },
		"parent-target":  func(i *c.PolicyInput) { i.Parent.Target.Revision++ },
		"parent-control": func(i *c.PolicyInput) { i.Parent.Definition.Kind = c.IsolateHost },
		"parent-role":    func(i *c.PolicyInput) { i.Parent.Definition.Direction = c.Recover },
		"identity":       func(i *c.PolicyInput) { i.Parent.Identity.Process.StartID = "example-other" },
		"effect":         func(i *c.PolicyInput) { i.Parent.EffectDigest[0]++ },
		"owner-approver": func(i *c.PolicyInput) {
			i.ApproverID = strings.ToUpper(i.Owner.Actor.OperatorID)
			i.Approver.Actor.OperatorID = i.ApproverID
		},
	} {
		t.Run(name, func(t *testing.T) { bad := in; change(&bad); expectRefusal(t, bad, r, trust) })
	}
	bad := in
	bad.Owner.Actor.OperatorID = strings.ToUpper(in.Requester.Actor.OperatorID)
	bad.CurrentClearance.OwnerID = bad.Owner.Actor.OperatorID
	bad.Preview.Input.Clearance = bad.CurrentClearance
	var err error
	bad.ExpectedDigest, err = bad.Preview.Digest()
	if err != nil {
		t.Fatal(err)
	}
	expectRefusal(t, bad, r, trust)

	apply, r, trust := policyExample(t, c.StopProcess, c.Apply)
	apply.Parent = in.Parent
	expectRefusal(t, apply, r, trust)
	apply.Parent = c.ParentOperation{}
	apply.Owner = in.Owner
	expectRefusal(t, apply, r, trust)
	apply.Owner = c.Delegation{}
	apply.CurrentClearance = in.CurrentClearance
	expectRefusal(t, apply, r, trust)
}

func TestM6PolicyProtectedAndUnknown(t *testing.T) {
	for _, kind := range []c.Kind{c.IsolateHost, c.StopProcess} {
		w, r, trust := policyExample(t, kind, c.Apply)
		for _, class := range []string{"", "domain_controller", "fartex_host", "control_plane"} {
			w.Inventory.HostClass = class
			expectRefusal(t, w, r, trust)
		}
	}
	in, r, trust := policyExample(t, c.DisableAccount, c.Apply)
	for name, change := range map[string]func(*c.Protection){
		"old":       func(p *c.Protection) { p.ObservedAt = in.Now.Add(-5 * time.Minute) },
		"tenant":    func(p *c.Protection) { p.TenantID = "example-other" },
		"case":      func(p *c.Protection) { p.CaseID = "example-other" },
		"unchecked": func(p *c.Protection) { p.Privileged = 0 },
		"invalid":   func(p *c.Protection) { p.ServiceIdentity = 255 },
		"unknown":   func(p *c.Protection) { p.Class = "" }, "inferred": func(p *c.Protection) { p.OwnerEnrolled = false },
		"self":     func(p *c.Protection) { p.Independent = false },
		"stale":    func(p *c.Protection) { p.ObservedAt = in.Now.Add(-time.Minute); p.ValidUntil = in.Now },
		"revision": func(p *c.Protection) { p.Revision++ }, "incomplete": func(p *c.Protection) { p.GroupsComplete = false },
		"nested": func(p *c.Protection) { p.TransitivePrivilege = c.Protected }, "primary": func(p *c.Protection) { p.PrimaryGroupPrivilege = c.Protected },
		"dependencies": func(p *c.Protection) { p.DependenciesClear = false },
		"dc":           func(p *c.Protection) { p.DomainController = c.Protected },
		"host":         func(p *c.Protection) { p.FartexHost = c.Protected },
		"control":      func(p *c.Protection) { p.ControlPlane = c.Protected },
		"agent":        func(p *c.Protection) { p.EndpointAgent = c.Protected },
		"responder":    func(p *c.Protection) { p.Responder = c.Protected },
		"emergency":    func(p *c.Protection) { p.EmergencyAccess = c.Protected },
		"privileged":   func(p *c.Protection) { p.Privileged = c.Protected },
		"service":      func(p *c.Protection) { p.ServiceIdentity = c.Protected },
	} {
		t.Run(name, func(t *testing.T) {
			bad := in
			change(&bad.Inventory)
			// Bind the changed facts so a stale digest cannot mask a missing check.
			digest, err := bad.Inventory.Digest()
			if err != nil {
				t.Fatal(err)
			}
			bad.Current.ProtectionDigest = digest
			bad.Preview.Input.Observed.ProtectionDigest = digest
			bad.ExpectedDigest, err = bad.Preview.Digest()
			if err != nil {
				t.Fatal(err)
			}
			expectRefusal(t, bad, r, trust)
		})
	}
	for _, class := range []string{"domain_controller", "fartex_host", "control_plane", "endpoint_agent", "responder", "emergency", "privileged", "service", "unknown"} {
		bad := in
		bad.Inventory.Class = class
		expectRefusal(t, bad, r, trust)
	}
}

func TestM6PolicyRefusesIdentityDrift(t *testing.T) {
	for name, change := range map[string]func(*c.Identity){
		"enrolment": func(i *c.Identity) { i.Endpoint.EnrolmentGeneration++ },
		"boot":      func(i *c.Identity) { i.Endpoint.BootID = "example-new" },
		"object":    func(i *c.Identity) { i.Directory.ObjectID = "44444444-4444-4444-8444-444444444444" },
		"peer":      func(i *c.Identity) { i.PeerID = "example-other" },
		"pid":       func(i *c.Identity) { i.Process.PID++ },
		"start":     func(i *c.Identity) { i.Process.StartID = "example-new" },
		"config":    func(i *c.Identity) { i.ConfigDigest[0]++ },
		"workload":  func(i *c.Identity) { i.Process.WorkloadDigest[0]++ },
	} {
		t.Run(name, func(t *testing.T) {
			kind := c.StopProcess
			if name == "object" {
				kind = c.DisableAccount
			}
			in, r, trust := policyExample(t, kind, c.Apply)
			for _, phase := range []c.PolicyPhase{"approval", "dispatch"} {
				bad := in
				bad.Phase = phase
				if ok, err := (GoPolicy{Revision: 1}).allowContainment(t.Context(), bad, r, trust); !ok || err != nil {
					t.Fatal("eligible phase denied")
				}
				change(&bad.Current.Identity)
				bad.Inventory.Identity = bad.Current.Identity
				expectRefusal(t, bad, r, trust)
			}
		})
	}
}

func expectRefusal(t *testing.T, in c.PolicyInput, r c.PolicyRules, trust []c.QualificationReceipt) {
	t.Helper()
	if ok, _ := (GoPolicy{Revision: 1}).allowContainment(t.Context(), in, r, trust); ok {
		t.Error("unsafe tuple allowed")
	}
}

func policyExample(t *testing.T, k c.Kind, d c.Direction) (c.PolicyInput, c.PolicyRules, []c.QualificationReceipt) {
	t.Helper()
	r, err := ParseContainmentRules(data.Policy())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := now.Add(4 * time.Minute)
	platform := c.Windows
	if k == c.DisableAccount {
		platform = c.ADDS
	}
	if k == c.RevokeSessions {
		platform = c.Entra
	}
	ref := c.DefinitionRef{Kind: k, Platform: platform, Direction: d, Version: 1}
	def, _ := c.Lookup(ref)
	target := c.TargetRef{ID: "example-target", Revision: 1, Kind: def.TargetKind}
	id := c.Identity{Kind: target.Kind, PeerID: "example-peer", ConfigDigest: [32]byte{1}}
	class := "windows_client"
	obs := c.ObservedState{Target: target, Control: def.Before, PathID: "example-path", StateDigest: [32]byte{2}, ObservedAt: now, ProtectRevision: 1, EvidenceIDs: []string{"example-ref"}, DependencyIDs: []string{"example-dependency"}}
	if platform == c.Windows {
		id.Endpoint = c.EndpointIdentity{AssetID: "example-asset", ClientID: "example-client", OSBuild: "example-build", BootID: "example-boot", EnrolmentGeneration: 1, BootGeneration: 1}
		if k == c.StopProcess {
			class = "recoverable_workload"
			id.Process = c.ProcessIdentity{PID: 42, StartID: "example-start", RecoveryProfileID: "example-profile", WorkloadDigest: [32]byte{3}}
		} else {
			obs.ExceptionIDs = []string{"example-exception"}
		}
	} else {
		class = "ordinary_user"
		obs.RelyingServiceIDs = []string{"example-service"}
		id.Directory = c.DirectoryIdentity{ObjectID: "11111111-1111-4111-8111-111111111111", ScopeID: "example-scope"}
		if platform == c.ADDS {
			id.Directory.DomainGUID = "22222222-2222-4222-8222-222222222222"
			id.Directory.SID = "S-1-5-21-111111111-222222222-333333333-1001"
			obs.ReplicaIDs = []string{"example-replica"}
		} else {
			id.Directory.IssuerID = "33333333-3333-4333-8333-333333333333"
		}
	}
	obs.Identity = id
	target.ID = id.Endpoint.AssetID
	switch target.Kind {
	case c.Process:
		target.ID = id.ProcessTargetID()
	case c.Directory:
		target.ID = id.Directory.ObjectID
	}
	obs.Target = target
	inventory := c.Protection{
		TenantID: "example-tenant", CaseID: "example-case", Identity: id, Target: target,
		Class: class, Revision: 1, Independent: true, OwnerEnrolled: true, GroupsComplete: true,
		DependenciesClear: true, ObservedAt: now, ValidUntil: end.Add(time.Minute),
		TransitivePrivilege: c.Clear, PrimaryGroupPrivilege: c.Clear, DomainController: c.Clear,
		FartexHost: c.Clear, ControlPlane: c.Clear, EndpointAgent: c.Clear, Responder: c.Clear,
		EmergencyAccess: c.Clear, Privileged: c.Clear, ServiceIdentity: c.Clear,
	}
	if platform == c.Windows {
		inventory.HostClass = "windows_client"
	}
	obs.ProtectionDigest, err = inventory.Digest()
	if err != nil {
		t.Fatal(err)
	}
	proposal := c.ProposalInput{Definition: ref, Target: target, Reason: c.HarmfulPath, EvidenceIDs: []string{"example-evidence"}}
	if d == c.Recover {
		proposal.Reason = c.OwnerClearance
		proposal.ParentOperationID = "example-parent"
	}
	receipt := c.QualificationReceipt{Definition: ref, Profile: def.QualificationProfile, Digest: [32]byte{4}}
	v := c.PreviewInput{TenantID: "example-tenant", CaseID: "example-case", RequestID: "example-request", RequesterID: "example-requester", ProposalID: "example-proposal", Revision: 1, ProposalRevision: 1, Proposal: proposal, Observed: obs, PolicyDigest: r.Digest, CatalogueDigest: c.CatalogueDigest(), QualificationDigest: receipt.Digest, AuthorityRevision: 1, CredentialRevision: 1, CreatedAt: now, ApprovalExpiresAt: end, DispatchExpiresAt: end, CaseExpiresAt: end, AuthorityExpiresAt: end, IdentityExpiresAt: end, CredentialExpiresAt: end}
	if d == c.Recover {
		v.Clearance = c.RecoveryClearance{
			OwnerID: "example-owner", ParentOperationID: proposal.ParentOperationID, ParentIdentity: id,
			ParentEffectDigest: [32]byte{5}, IssuedAt: now, ExpiresAt: end,
		}
	}
	preview, err := c.BuildPreview(v)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := preview.Digest()
	if err != nil {
		t.Fatal(err)
	}
	operator := func(name, permission string) c.Delegation {
		return c.Delegation{Actor: c.Actor{OperatorID: name, ReauthenticatedAt: now}, TenantID: v.TenantID, CaseID: v.CaseID, Definition: ref, Class: class, Permission: permission, Revision: 1, Member: true, NamedHuman: true, IndependentGrant: true, ExpiresAt: end}
	}
	in := c.PolicyInput{Phase: "dispatch", Now: now, Preview: preview, ExpectedDigest: digest, Receipt: receipt, Current: obs, Requester: operator(v.RequesterID, "request"), Approver: operator("example-approver", "approve"), ApproverID: "example-approver", RequesterRevision: 1, ApproverRevision: 1, StopGeneration: 1, CurrentClearance: v.Clearance,
		Scope:     c.PolicyScope{TenantID: v.TenantID, CaseID: v.CaseID, Definition: ref, Target: target, AuthorityRevision: 1, CredentialRevision: 1, StopGeneration: 1, Armed: true, Connected: true, ReadAuthorized: true, CaseOpen: true, Verified: true, CaseExpiresAt: end, AuthorityExpiresAt: end, IdentityExpiresAt: end, CredentialExpiresAt: end},
		Inventory: inventory}
	if d == c.Recover {
		in.Owner = operator(v.Clearance.OwnerID, "clear")
		in.OwnerRevision = in.Owner.Revision
		parentRef := ref
		parentRef.Direction = c.Apply
		in.Parent = c.ParentOperation{
			TenantID: v.TenantID, CaseID: v.CaseID, OperationID: proposal.ParentOperationID, Definition: parentRef,
			Target: target, Identity: id, EffectDigest: v.Clearance.ParentEffectDigest, Applied: true,
		}
	}
	return in, r, []c.QualificationReceipt{receipt}
}
