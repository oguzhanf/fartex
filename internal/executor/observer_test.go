package executor

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	c "github.com/oguzhanf/fartex/internal/containment"
)

type readFixture struct {
	state  c.ObservedState
	report c.Observation
}

func (f readFixture) Current(_ context.Context, _ c.TargetRef, _ c.DefinitionRef) (c.ObservedState, error) {
	return f.state, nil
}

func (f readFixture) Observe(_ context.Context, i c.Intent) (c.Observation, error) {
	f.report.OperationID, f.report.Identity = i.OperationID, f.state.Identity
	return f.report, nil
}

func TestM6EffectWriterAcknowledgementIsNotObservation(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := at.Add(5 * time.Minute)
	ref := c.DefinitionRef{Kind: c.IsolateHost, Platform: c.Windows, Direction: c.Apply, Version: 1}
	target := c.TargetRef{ID: "target", Kind: c.Endpoint, Revision: 1}
	f := readFixture{state: c.ObservedState{
		Target: target, Identity: c.Identity{Kind: c.Endpoint, PeerID: "peer", ConfigDigest: [32]byte{1},
			Endpoint: c.EndpointIdentity{AssetID: target.ID, ClientID: "client", OSBuild: "build", BootID: "boot", EnrolmentGeneration: 1, BootGeneration: 1}},
		Control: "path_reachable", PathID: "path", StateDigest: [32]byte{2}, ObservedAt: at,
		ProtectRevision: 1, ProtectionDigest: [32]byte{3}, EvidenceIDs: []string{"original"},
		DependencyIDs: []string{"dependency"}, ExceptionIDs: []string{"exception"},
	}}
	var inspector Inspector = f
	state, err := inspector.Current(t.Context(), f.state.Target, ref)
	if err != nil || state.Target != f.state.Target {
		t.Fatal("preflight did not return the target")
	}
	p, err := c.BuildPreview(c.PreviewInput{
		Proposal: c.ProposalInput{Definition: ref, Target: target, Reason: c.HarmfulPath, EvidenceIDs: state.EvidenceIDs},
		Observed: state, TenantID: "tenant", CaseID: "case", RequestID: "request", RequesterID: "requester", ProposalID: "proposal",
		Revision: 1, ProposalRevision: 1, AuthorityRevision: 1, CredentialRevision: 1,
		PolicyDigest: [32]byte{4}, CatalogueDigest: c.CatalogueDigest(), QualificationDigest: [32]byte{5},
		CreatedAt: at, ApprovalExpiresAt: end, DispatchExpiresAt: end, CaseExpiresAt: end, AuthorityExpiresAt: end, IdentityExpiresAt: end, CredentialExpiresAt: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	receipt := c.DispatchReceipt{OperationID: "operation", Status: "acknowledged", SourceTime: at.Add(2 * time.Second)}
	i := c.Intent{OperationID: receipt.OperationID, AdmissionEpoch: 1,
		Execution:    c.Execution{OperationID: receipt.OperationID, WorkerID: "worker", LeaseGeneration: 1},
		Grant:        c.Grant{OperationID: receipt.OperationID, Preview: p},
		TargetDigest: [32]byte{6}, EffectDigest: [32]byte{7}, WriterID: "writer", ObserverID: "observer", ObserverKey: pub,
		ObserverGeneration: "11111111-1111-4111-8111-111111111111", AdmittedAt: at.Add(time.Second)}
	i.SourceDeadline = i.AdmittedAt.Add(p.Definition.MaxCompletion)
	f.report = c.Observation{TenantID: p.Input.TenantID, CaseID: p.Input.CaseID, PathID: state.PathID,
		ObserverID: i.ObserverID, ObserverGeneration: i.ObserverGeneration, AdmissionEpoch: i.AdmissionEpoch,
		TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest, ArtifactRevision: 1, ProfileRevision: 1,
		SourceTime: receipt.SourceTime, ObservedAt: receipt.SourceTime, EvidenceIDs: []string{"record"}, EvidenceDigests: [][32]byte{{8}}}
	f.report.Controls, f.report.Effects, err = c.RequiredObservationChecks(i)
	if err != nil {
		t.Fatal(err)
	}
	for j := range f.report.Controls {
		f.report.Controls[j].Result = c.CheckPass
	}
	for j := range f.report.Effects {
		f.report.Effects[j].Result = c.CheckPass
	}
	var observer Observer = f
	o, err := observer.Observe(t.Context(), i)
	if err != nil || o.OperationID != receipt.OperationID {
		t.Fatal("observer did not correlate operation")
	}
	signed, err := c.SignObservation(o, key)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := c.EvaluateEffect(i, signed, o.ObservedAt); err != nil || !v.Contained {
		t.Fatalf("signed control: %+v %v", v, err)
	}
	if v, err := c.EvaluateEffect(i, o, o.ObservedAt); err == nil || v.Contained || v.VerifiedRecovery {
		t.Fatal("an unsigned echo of the receipt proved effect")
	}
}
