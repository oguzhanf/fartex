package containment

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	errProposal = errors.New("invalid containment proposal")
	errPreview  = errors.New("invalid containment preview")
	opaque      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)
	guid        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	key         = regexp.MustCompile(`^[a-z_]+$`)
)

func ids(values ...string) bool {
	for _, v := range values {
		if !opaque.MatchString(v) {
			return false
		}
	}
	return true
}
func validGUID(id string) bool {
	return guid.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}
func userSID(id string) bool {
	parts := strings.Split(strings.TrimPrefix(id, "S-1-5-21-"), "-")
	if !strings.HasPrefix(id, "S-1-5-21-") || len(parts) != 4 {
		return false
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != part || (i == 3 && n < 1000) {
			return false
		}
	}
	return true
}

// ProcessTargetID binds the instance to its enrolled endpoint and boot.
// Neither a PID nor a workload profile alone identifies an instance.
func (id Identity) ProcessTargetID() string {
	if id.Kind != Process {
		return ""
	}
	sum, err := hashV1("process-target", id)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(sum[:])
}

func (id Identity) valid(ref DefinitionRef, target TargetRef) bool {
	if !ids(id.PeerID) || id.ConfigDigest == [32]byte{} {
		return false
	}
	e, d, p := id.Endpoint, id.Directory, id.Process
	switch id.Kind {
	case Directory:
		if e != (EndpointIdentity{}) || p != (ProcessIdentity{}) || !validGUID(d.ObjectID) || !ids(d.ScopeID) || target.ID != d.ObjectID {
			return false
		}
		switch ref.Platform {
		case ADDS:
			return validGUID(d.DomainGUID) && userSID(d.SID) && d.IssuerID == ""
		case Entra:
			return validGUID(d.IssuerID) && d.DomainGUID == "" && d.SID == ""
		}
	case Endpoint, Process:
		if d != (DirectoryIdentity{}) || !ids(e.AssetID, e.ClientID, e.BootID) || !ids(strings.ReplaceAll(e.OSBuild, ".", "_")) || e.EnrolmentGeneration <= 0 || e.BootGeneration <= 0 {
			return false
		}
		if id.Kind == Endpoint {
			return p == (ProcessIdentity{}) && target.ID == e.AssetID
		}
		return p.PID > 0 && ids(p.StartID, p.RecoveryProfileID) && p.WorkloadDigest != [32]byte{} && target.ID == id.ProcessTargetID()
	}
	return false
}

// The standard decoder folds case and accepts duplicate keys. Inspect keys at
// both object levels before decoding, including JSON-escaped spellings.
func strictObject(dec *json.Decoder, depth int) bool {
	if depth > 1 {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		k, ok := token.(string)
		if err != nil || !ok || !key.MatchString(k) || seen[k] {
			return false
		}
		seen[k] = true
		token, err = dec.Token()
		if err != nil || token == nil {
			return false
		}
		switch token {
		case json.Delim('{'):
			if !strictObject(dec, depth+1) {
				return false
			}
		case json.Delim('['):
			for dec.More() {
				v, err := dec.Token()
				if _, ok := v.(string); !ok || err != nil {
					return false
				}
			}
			if end, err := dec.Token(); err != nil || end != json.Delim(']') {
				return false
			}
		}
	}
	end, err := dec.Token()
	return err == nil && end == json.Delim('}')
}

func (p *ProposalInput) UnmarshalJSON(data []byte) error {
	if len(data) > 16384 {
		return errProposal
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') || !strictObject(dec, 0) {
		return errProposal
	}
	if _, err := dec.Token(); err != io.EOF {
		return errProposal
	}
	type wire ProposalInput
	var next wire
	dec = json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&next); err != nil {
		return errProposal
	}
	if _, ok := ProposalInput(next).definition(); !ok {
		return errProposal
	}
	*p = ProposalInput(next)
	return nil
}

func sortedRefs(refs []string) ([]string, bool) {
	if len(refs) == 0 || len(refs) > 64 || !ids(refs...) {
		return nil, false
	}
	out := slices.Clone(refs)
	slices.Sort(out)
	return out, len(slices.Compact(out)) == len(refs)
}

func (p ProposalInput) definition() (Definition, bool) {
	d, ok := Lookup(p.Definition)
	if !ok || !ids(p.Target.ID) || p.Target.Revision <= 0 || p.Target.Kind != d.TargetKind {
		return Definition{}, false
	}
	if _, ok := sortedRefs(p.EvidenceIDs); !ok {
		return Definition{}, false
	}
	if p.Definition.Direction == Recover {
		return d, p.Reason == OwnerClearance && ids(p.ParentOperationID)
	}
	return d, p.Reason == HarmfulPath && p.ParentOperationID == ""
}

func validStamp(v time.Time) bool {
	return !v.IsZero() && v.Location() == time.UTC && v.Nanosecond()%1000 == 0 && v.Year() >= 1 && v.Year() <= 9999
}

func validClearance(in PreviewInput) bool {
	c := in.Clearance
	if in.Proposal.Definition.Direction != Recover {
		return c == (RecoveryClearance{})
	}
	return ids(c.OwnerID) && c.ParentOperationID == in.Proposal.ParentOperationID &&
		c.ParentIdentity == in.Observed.Identity && c.ParentEffectDigest != [32]byte{} &&
		validStamp(c.IssuedAt) && !c.IssuedAt.After(in.CreatedAt) &&
		validStamp(c.ExpiresAt) && !c.ExpiresAt.Before(in.DispatchExpiresAt)
}

func validTimes(in PreviewInput) bool {
	end := in.ApprovalExpiresAt
	if end != in.DispatchExpiresAt || !end.After(in.CreatedAt) || end.Sub(in.CreatedAt) > 5*time.Minute || in.Observed.ObservedAt.After(in.CreatedAt) {
		return false
	}
	for _, v := range []time.Time{in.CreatedAt, in.Observed.ObservedAt, end, in.CaseExpiresAt, in.AuthorityExpiresAt, in.IdentityExpiresAt, in.CredentialExpiresAt} {
		if !validStamp(v) {
			return false
		}
	}
	return !end.After(in.CaseExpiresAt) && !end.After(in.AuthorityExpiresAt) && !end.After(in.IdentityExpiresAt) && !end.After(in.CredentialExpiresAt)
}

// BuildPreview uses only authoritative facts supplied by the caller. Policy
// must independently recheck current DB time, freshness and authority.
func BuildPreview(in PreviewInput) (Preview, error) {
	d, ok := in.Proposal.definition()
	if !ok {
		return Preview{}, errProposal
	}
	o := in.Observed
	if o.Target != in.Proposal.Target || o.Identity.Kind != d.TargetKind || !o.Identity.valid(d.Ref, o.Target) || o.Control != d.Before ||
		o.ProtectRevision <= 0 || o.ProtectionDigest == [32]byte{} || o.StateDigest == [32]byte{} || !validClearance(in) {
		return Preview{}, errPreview
	}
	if !ids(in.TenantID, in.CaseID, in.RequestID, in.RequesterID, in.ProposalID, o.PathID) || in.Revision <= 0 || in.ProposalRevision <= 0 || in.AuthorityRevision <= 0 || in.CredentialRevision <= 0 {
		return Preview{}, errPreview
	}
	if in.PolicyDigest == [32]byte{} || in.QualificationDigest == [32]byte{} || in.CatalogueDigest != CatalogueDigest() || !validTimes(in) {
		return Preview{}, errPreview
	}
	for _, set := range []struct {
		refs     *[]string
		required bool
	}{
		{&in.Observed.EvidenceIDs, true},
		{&in.Observed.DependencyIDs, true},
		{&in.Observed.ExceptionIDs, d.Ref.Kind == IsolateHost},
		{&in.Observed.ReplicaIDs, d.Ref.Platform == ADDS},
		{&in.Observed.RelyingServiceIDs, d.TargetKind == Directory},
	} {
		if !set.required {
			if len(*set.refs) != 0 {
				return Preview{}, errPreview
			}
			*set.refs = nil
			continue
		}
		*set.refs, ok = sortedRefs(*set.refs)
		if !ok {
			return Preview{}, errPreview
		}
	}
	in.Proposal.EvidenceIDs, _ = sortedRefs(in.Proposal.EvidenceIDs)
	return Preview{Input: in, Definition: d}, nil
}

func (p Preview) Digest() ([32]byte, error) {
	canonical, err := BuildPreview(p.Input)
	if err != nil || !reflect.DeepEqual(p, canonical) {
		return [32]byte{}, errPreview
	}
	return hashV1("preview", p)
}
