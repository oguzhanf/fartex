package containment

import (
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"
)

func TestM6EndpointProof(t *testing.T) {
	p, err := BuildPreview(example(candidates[0], Apply))
	if err != nil {
		t.Fatal(err)
	}
	i := Intent{Grant: Grant{Preview: p}, OperationID: "op", TargetDigest: [32]byte{1},
		Execution:      Execution{StopGeneration: 3, Incarnation: "current", LeaseGeneration: 2},
		AdmissionEpoch: 2, EndpointNonce: [32]byte{8}}
	local := p.Input.Observed
	digest, err := EndpointProofDigest(i, local)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(local)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(struct {
		Invite            Intent
		ObservationDigest [32]byte
	}{i, sha256.Sum256(raw)})
	if err != nil || digest != sha256.Sum256(append([]byte("fartex/containment/endpoint-redeem/v1\x00"), wire...)) {
		t.Fatal("unexpected endpoint proof transcript")
	}
	for name, change := range map[string]func(*Intent, *ObservedState){
		"operation":   func(i *Intent, _ *ObservedState) { i.OperationID = "other" },
		"target":      func(i *Intent, _ *ObservedState) { i.TargetDigest[0]++ },
		"stop":        func(i *Intent, _ *ObservedState) { i.Execution.StopGeneration++ },
		"incarnation": func(i *Intent, _ *ObservedState) { i.Execution.Incarnation = "other" },
		"lease":       func(i *Intent, _ *ObservedState) { i.Execution.LeaseGeneration++ },
		"nonce":       func(i *Intent, _ *ObservedState) { i.EndpointNonce[0]++ },
		"time":        func(_ *Intent, s *ObservedState) { s.ObservedAt = s.ObservedAt.Add(time.Second) },
		"evidence":    func(_ *Intent, s *ObservedState) { s.EvidenceIDs = []string{"other"} },
		"state":       func(_ *Intent, s *ObservedState) { s.StateDigest[0]++ },
	} {
		t.Run(name, func(t *testing.T) {
			other, state := i, local
			change(&other, &state)
			if d, err := EndpointProofDigest(other, state); err != nil || d == digest {
				t.Fatal("binding missing", err)
			}
		})
	}
	i.EndpointNonce = [32]byte{}
	if _, err := EndpointProofDigest(i, local); err == nil {
		t.Fatal("accepted missing challenge")
	}
}
