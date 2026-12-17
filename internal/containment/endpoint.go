package containment

import (
	"crypto/sha256"
	"encoding/json"
)

// EndpointFactsMatch compares local facts to a verified endpoint snapshot.
// The registry independently supplies protection revisions, evidence and
// path metadata. The host must also check its actual policy installation.
func EndpointFactsMatch(local, expected ObservedState) bool {
	return (expected.Target.Kind == Endpoint || expected.Target.Kind == Process) &&
		local.Target == expected.Target && local.Identity == expected.Identity &&
		local.StateDigest == expected.StateDigest && local.Control == expected.Control
}

// EndpointProofDigest binds the server challenge, operation, target, lease,
// stop generation and incarnation through the complete invitation. Sign the
// exact read even if it differs from the preview. The verifier decides drift.
func EndpointProofDigest(i Intent, local ObservedState) ([32]byte, error) {
	if i.EndpointNonce == [32]byte{} || !i.AdmittedAt.IsZero() || i.WriterID != "" ||
		i.ObserverID != "" || i.ObserverGeneration != "" || i.ObserverKey != nil {
		return [32]byte{}, errDispatch
	}
	raw, err := json.Marshal(local)
	if err != nil {
		return [32]byte{}, err
	}
	return hashV1("endpoint-redeem", struct {
		Invite            Intent
		ObservationDigest [32]byte
	}{i, sha256.Sum256(raw)})
}
