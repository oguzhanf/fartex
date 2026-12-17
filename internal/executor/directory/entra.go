// Package directory models the offline Entra v1.0 contract. Only the
// recording harness supplies a broker peer. There is no live registration.
package directory

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	c "github.com/oguzhanf/fartex/internal/containment"
)

var errEntra = errors.New("directory dispatch unavailable")

// Entra exposes one broker-bound operation. The broker verifies the signed
// grant and commits a single start, including for clearance-only recovery.
type Entra struct {
	handle broker.ContainmentHandle
}

var _ broker.ContainmentHandle = (*Entra)(nil)

func (a *Entra) available() bool {
	return a != nil && a.handle != nil && !(reflect.ValueOf(a.handle).Kind() == reflect.Pointer && reflect.ValueOf(a.handle).IsNil())
}

func validRevocation(i c.Intent) bool {
	p := i.Grant.Preview
	ref := p.Input.Proposal.Definition
	if ref.Platform != c.Entra || ref.Kind != c.RevokeSessions || ref.Version != 1 ||
		i.EndpointNonce != [32]byte{} || i.AdmissionEpoch <= 0 || i.AdmissionEpoch != int64(i.Execution.LeaseGeneration) {
		return false
	}
	// Digest rebuilds the catalogue definition and validates the immutable
	// object and the direction-specific owner clearance (absent on apply).
	digest, err := p.Digest()
	if err != nil || i.OperationID != c.OperationID(digest) || i.Grant.OperationID != i.OperationID || i.Execution.OperationID != i.OperationID {
		return false
	}
	target, effect := c.IntentDigests(p, digest)
	return i.TargetDigest == target && i.EffectDigest == effect
}

func boundedContext(ctx context.Context) bool {
	if ctx == nil || ctx.Err() != nil {
		return false
	}
	_, ok := ctx.Deadline()
	return ok
}

func (a *Entra) Dispatch(ctx context.Context, i c.Intent) (c.DispatchReceipt, error) {
	if !a.available() || !boundedContext(ctx) || !validRevocation(i) {
		return c.DispatchReceipt{}, errEntra
	}
	r, err := a.handle.Dispatch(ctx, i)
	if err != nil || c.ValidateDispatchReceipt(i, r) != nil {
		return c.DispatchReceipt{}, errEntra
	}
	return r, nil
}

func (a *Entra) Close() error {
	if !a.available() || a.handle.Close() != nil {
		return errEntra
	}
	return nil
}

const graphOrigin = "https://graph.example.invalid"

// graphScope is a fresh source-side snapshot from the recorded peer,
// independent of the caller. Fencing includes the exact target, permission
// boundary and concurrent-change guard. No real provider proves these here.
type graphScope struct {
	now, admittedAt                                         time.Time
	operation, tenant, issuer, audience, object, permission string
	definition                                              c.DefinitionRef
	inventory                                               c.Protection
	member, internal, fenced                                bool
	qualification, precondition                             [32]byte
}

func (s graphScope) matches(i c.Intent) bool {
	p := i.Grant.Preview
	in := p.Input
	id := in.Observed.Identity.Directory
	return s.operation == i.OperationID && s.definition == in.Proposal.Definition &&
		s.qualification == in.QualificationDigest && s.precondition == in.Observed.StateDigest &&
		// IssuerID is the tenant GUID (tid). Bind iss separately to its exact v2 URL.
		s.tenant == id.IssuerID && s.issuer == "https://login.microsoftonline.com/"+id.IssuerID+"/v2.0" &&
		s.audience == graphOrigin &&
		s.object == id.ObjectID && s.permission == "User.RevokeSessions.All" &&
		s.member && s.internal && s.fenced &&
		!s.admittedAt.IsZero() && !s.admittedAt.Before(in.CreatedAt) && !s.now.Before(s.admittedAt) &&
		s.now.Before(in.DispatchExpiresAt) && s.now.Before(i.SourceDeadline) &&
		s.now.Before(i.Grant.ExpiresAt) &&
		(s.definition.Direction != c.Recover || s.now.Before(in.Clearance.ExpiresAt)) &&
		s.ordinaryMember(in)
}

// Recheck the source snapshot even when its digest matches the approved
// preview. A matching snapshot of an ineligible account must still fail.
func (s graphScope) ordinaryMember(in c.PreviewInput) bool {
	p, o := s.inventory, in.Observed
	digest, err := p.Digest() // also checks both UTC timestamps and their order
	return err == nil && digest == o.ProtectionDigest &&
		s.now.Location() == time.UTC && s.now.Nanosecond()%1000 == 0 &&
		!p.ObservedAt.After(s.now) && s.now.Sub(p.ObservedAt) < 5*time.Minute && s.now.Before(p.ValidUntil) &&
		p.TenantID == in.TenantID && p.CaseID == in.CaseID && p.Revision == o.ProtectRevision &&
		p.Target == o.Target && p.Identity == o.Identity && p.Target.Kind == c.Directory &&
		p.Class == "ordinary_user" && p.HostClass == "" && p.Independent && p.OwnerEnrolled &&
		p.DependenciesClear && p.GroupsComplete && p.TransitivePrivilege == c.Clear &&
		p.PrimaryGroupPrivilege == c.Clear && p.Privileged == c.Clear && p.EmergencyAccess == c.Clear &&
		p.ServiceIdentity == c.Clear && p.DomainController == c.Clear && p.FartexHost == c.Clear &&
		p.ControlPlane == c.Clear && p.EndpointAgent == c.Clear && p.Responder == c.Clear
}

func nilTransport(transport http.RoundTripper) bool {
	if transport == nil {
		return true
	}
	v := reflect.ValueOf(transport)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return v.IsNil()
	}
	return false
}

// dispatchGraph is entered by the authenticated recording peer after broker
// start. The peer owns the one-shot transport and any authentication. Never
// default to the process HTTP transport or expose its errors to the caller.
func dispatchGraph(ctx context.Context, i c.Intent, s graphScope, transport http.RoundTripper) (c.DispatchReceipt, error) {
	in := i.Grant.Preview.Input
	if !boundedContext(ctx) || !validRevocation(i) || !s.matches(i) ||
		!in.Observed.Identity.ValidFor(s.definition, in.Observed.Target) {
		return c.DispatchReceipt{}, errEntra
	}
	r := c.DispatchReceipt{OperationID: i.OperationID, SourceTime: s.now, Status: c.ReceiptAcknowledged,
		PeerID: i.Grant.Preview.Input.Observed.Identity.PeerID, AdmissionEpoch: i.AdmissionEpoch, TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest}
	switch s.definition.Direction {
	case c.Recover:
		r.ProviderRef = "fresh_authentication"
		r.EvidenceRef = i.Grant.Preview.Input.Proposal.ParentOperationID
		return r, nil
	case c.Apply:
		if nilTransport(transport) {
			return c.DispatchReceipt{}, errEntra
		}
	default:
		return c.DispatchReceipt{}, errEntra
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, graphOrigin+"/v1.0/users/"+url.PathEscape(s.object)+"/revokeSignInSessions", nil)
	if err != nil {
		return c.DispatchReceipt{}, errEntra
	}
	client := http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return c.DispatchReceipt{}, errEntra
	}
	// Accept only the bounded, exact v1 fixture acknowledgement. Never retry,
	// including on throttling, lost replies or ambiguous success payloads.
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 4097))
	closeErr := response.Body.Close()
	if response.StatusCode != http.StatusOK || readErr != nil || closeErr != nil || len(body) > 4096 || strings.TrimSpace(string(body)) != `{"value":true}` {
		return c.DispatchReceipt{}, errEntra
	}
	r.ProviderRef = "graph_v1_revocation"
	r.EvidenceRef = i.OperationID
	return r, nil
}
