package vr

import (
	"crypto/ed25519"
	"strings"

	c "github.com/oguzhanf/fartex/internal/containment"
)

// Ledger identifiers exclude dots. Replace only the namespace separator.
func endpointClient(id c.Identity) string {
	suffix, ok := strings.CutPrefix(id.Endpoint.ClientID, "C_")
	if !ok || !ValidClientID("C."+suffix) {
		return ""
	}
	return "C." + suffix
}

// ValidContainmentIntent checks the fixed request shape only. The broker
// owns the tenant key, clock and one-use admission check.
func ValidContainmentIntent(i c.Intent) bool {
	p, e, g := i.Grant.Preview, i.Execution, i.Grant
	ref := p.Input.Proposal.Definition
	if i.EndpointNonce != [32]byte{} || ref.Platform != c.Windows || ref.Version != 1 || (ref.Kind != c.IsolateHost && ref.Kind != c.StopProcess) ||
		endpointClient(p.Input.Observed.Identity) == "" {
		return false
	}
	d, err := p.Digest()
	if err != nil {
		return false
	}
	target, effect := c.IntentDigests(p, d)
	return i.OperationID == c.OperationID(d) && e.OperationID == i.OperationID && g.OperationID == i.OperationID &&
		i.TargetDigest == target && i.EffectDigest == effect && e.LeaseGeneration > 0 && i.AdmissionEpoch == int64(e.LeaseGeneration) &&
		e.Incarnation == g.Incarnation && e.StopGeneration == g.StopGeneration && e.JobID == g.JobID &&
		len(g.SignedBinding) == ed25519.SignatureSize && !i.SourceDeadline.IsZero()
}
