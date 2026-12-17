package containment

import (
	"crypto/ed25519"
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	// Pass means affirmative proof of the named postcondition. In particular,
	// residual_access passes only when no harmful access remains in scope.
	CheckPass    CheckResult = "pass"
	CheckFail    CheckResult = "fail"
	CheckUnknown CheckResult = "unknown"

	// Provisional, awaiting owner. This bounds the age of current evidence.
	// M9 separately measures dispatch-to-effect latency against 60 seconds.
	ObservationFreshness = 5 * time.Minute
)

var errObservation = errors.New("invalid containment observation")

// ValidateObservationSize bounds the signed wire representation before any
// marshaling, including on the observer. The ledger independently limits
// PostgreSQL's JSONB text. Both limits are provisional, awaiting owner.
func ValidateObservationSize(o Observation) error {
	const limit = 128 << 10
	if len(o.Signature) > ed25519.SignatureSize || len(o.EvidenceIDs) > 64 || len(o.EvidenceDigests) > 64 ||
		len(o.Controls) > limit/48 || len(o.Effects) > limit/48 {
		return errObservation
	}
	// Reserve 4 KiB for fixed keys, numbers, timestamps, four 32-byte
	// arrays and a base64 signature. Each digest needs at most 32 decimal
	// octets and separators. Check overhead includes both keys and quotes.
	left := limit - 4096 - 164*len(o.EvidenceDigests) - 4*len(o.EvidenceIDs) - 48*(len(o.Controls)+len(o.Effects))
	charge := func(values ...string) bool {
		for _, s := range values {
			if len(s) > left {
				return false
			}
			left -= len(s)
			for j := 0; j < len(s); j++ {
				// Allow a six-byte escape for every non-safe byte, including
				// invalid UTF-8, HTML-sensitive characters and line separators.
				b := s[j]
				if b < 0x20 || b >= 0x80 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
					left -= 5
					if left < 0 {
						return false
					}
				}
			}
		}
		return true
	}
	id := o.Identity
	e, d, p := id.Endpoint, id.Directory, id.Process
	if !charge(o.TenantID, o.CaseID, o.PathID, o.ObserverGeneration, o.OperationID, o.ObserverID,
		string(id.Kind), id.PeerID, e.AssetID, e.ClientID, e.OSBuild, e.BootID,
		d.DomainGUID, d.SID, d.IssuerID, d.ObjectID, d.ScopeID, p.StartID, p.RecoveryProfileID) ||
		!charge(o.EvidenceIDs...) {
		return errObservation
	}
	for _, c := range o.Controls {
		if !charge(c.ControlID, string(c.Result)) {
			return errObservation
		}
	}
	for _, e := range o.Effects {
		if !charge(e.EffectID, string(e.Result)) {
			return errObservation
		}
	}
	return nil
}

// SignObservation binds each custody reference and digest in the same order.
// The observer holds this key separately from both writer and decision keys.
func SignObservation(o Observation, key ed25519.PrivateKey) (Observation, error) {
	if len(key) != ed25519.PrivateKeySize || o.Signature != nil || ValidateObservationSize(o) != nil {
		return Observation{}, errObservation
	}
	digest, err := hashV1("observation", o)
	if err != nil {
		return Observation{}, errObservation
	}
	o.Signature = ed25519.Sign(key, digest[:])
	return o, nil
}

// VerifyObservation verifies only the signature, not scope, custody or time.
func VerifyObservation(o Observation, key ed25519.PublicKey) bool {
	if len(key) != ed25519.PublicKeySize || len(o.Signature) != ed25519.SignatureSize || ValidateObservationSize(o) != nil {
		return false
	}
	sig := o.Signature
	o.Signature = nil
	digest, err := hashV1("observation", o)
	return err == nil && ed25519.Verify(key, digest[:], sig)
}

// RequiredObservationChecks derives the closed probe set from the registered
// definition and reviewed scope. Omitted probes always remain unknown.
func RequiredObservationChecks(i Intent) ([]ControlCheck, []EffectCheck, error) {
	p := i.Grant.Preview
	d, ok := Lookup(p.Input.Proposal.Definition)
	if !ok {
		return nil, nil, errObservation
	}
	var controls []ControlCheck
	var effects []EffectCheck
	control := func(id string) { controls = append(controls, ControlCheck{id, CheckUnknown}) }
	effect := func(id string) { effects = append(effects, EffectCheck{id, CheckUnknown}) }
	for _, id := range d.Verification {
		switch id {
		case "management_survival", "evidence_collection", "agent_check_in", "unrelated_state_preserved":
			control(id)
		default:
			effect(id)
		}
	}
	// Pass means the reviewed survival is safe for this path and direction.
	// A residual failure must not erase proof of the primary action.
	for _, id := range d.Survivals {
		effect("survival:" + id)
	}
	control("actuator_state")
	if d.Ref.Kind == IsolateHost {
		control("baseline")
		control("comparison")
	}
	for _, id := range p.Input.Observed.DependencyIDs {
		control("dependency:" + id)
	}
	for _, id := range p.Input.Observed.ExceptionIDs {
		control("exception:" + id)
	}
	for _, id := range p.Input.Observed.ReplicaIDs {
		effect("replica:" + id)
	}
	for _, id := range p.Input.Observed.RelyingServiceIDs {
		effect("relying_service:" + id)
		if d.Ref.Kind == RevokeSessions {
			effect("access_token:" + id)
		}
	}
	return controls, effects, nil
}

func validObservation(i Intent, o Observation, now time.Time) bool {
	p, e := i.Grant.Preview, i.Execution
	if _, err := p.Digest(); err != nil || !ids(i.OperationID, i.WriterID, i.ObserverID, e.WorkerID) ||
		i.OperationID != e.OperationID || i.OperationID != i.Grant.OperationID || o.OperationID != i.OperationID ||
		o.TenantID != p.Input.TenantID || o.CaseID != p.Input.CaseID || o.PathID != p.Input.Observed.PathID ||
		o.Identity != p.Input.Observed.Identity || o.AdmissionEpoch <= 0 || o.AdmissionEpoch != i.AdmissionEpoch ||
		i.AdmissionEpoch != int64(e.LeaseGeneration) || o.TargetDigest == [32]byte{} || o.TargetDigest != i.TargetDigest ||
		o.EffectDigest == [32]byte{} || o.EffectDigest != i.EffectDigest || o.ArtifactRevision != 1 || o.ProfileRevision != 1 ||
		o.ObserverID != i.ObserverID || !validGUID(i.ObserverGeneration) || o.ObserverGeneration != i.ObserverGeneration ||
		strings.EqualFold(i.ObserverID, i.WriterID) || strings.EqualFold(i.ObserverID, e.WorkerID) {
		return false
	}
	if !validStamp(now) || !validStamp(i.AdmittedAt) || !validStamp(o.SourceTime) || !validStamp(o.ObservedAt) ||
		i.AdmittedAt.Before(p.Input.CreatedAt) || !i.AdmittedAt.Before(p.Input.DispatchExpiresAt) ||
		!i.SourceDeadline.Equal(i.AdmittedAt.Add(p.Definition.MaxCompletion)) ||
		o.ClockUncertainty < 0 || o.ClockUncertainty%time.Microsecond != 0 ||
		!o.SourceTime.Add(-o.ClockUncertainty).After(i.AdmittedAt) ||
		o.SourceTime.Add(o.ClockUncertainty).After(o.ObservedAt) || o.ObservedAt.After(now) {
		return false
	}
	refs, ok := sortedRefs(o.EvidenceIDs)
	if !ok || !slices.Equal(refs, o.EvidenceIDs) || len(refs) != len(o.EvidenceDigests) {
		return false
	}
	for _, digest := range o.EvidenceDigests {
		if digest == [32]byte{} {
			return false
		}
	}
	return VerifyObservation(o, i.ObserverKey)
}

// Each expected probe starts unknown. Reject extra, duplicate, misplaced and
// unsupported results instead of silently discarding a possible conflict.
func matchChecks(controls []ControlCheck, effects []EffectCheck, o Observation) bool {
	seen := make(map[string]bool)
	add := func(id string, result CheckResult) bool {
		if seen[id] || (result != CheckPass && result != CheckFail && result != CheckUnknown) {
			return false
		}
		seen[id] = true
		return true
	}
	for _, c := range o.Controls {
		j := slices.IndexFunc(controls, func(x ControlCheck) bool { return x.ControlID == c.ControlID })
		if j < 0 || !add(c.ControlID, c.Result) {
			return false
		}
		controls[j].Result = c.Result
	}
	for _, e := range o.Effects {
		j := slices.IndexFunc(effects, func(x EffectCheck) bool { return x.EffectID == e.EffectID })
		if j < 0 || !add(e.EffectID, e.Result) {
			return false
		}
		effects[j].Result = e.Result
	}
	return true
}

func combine(a, b CheckResult) CheckResult {
	if a == CheckFail || b == CheckFail {
		return CheckFail
	}
	if a != CheckPass || b != CheckPass {
		return CheckUnknown
	}
	return CheckPass
}

// EvaluateEffect requires a trusted ledger reconstruction of final admission
// and observer trust. The ledger separately verifies protected custody and
// supplies DB UTC on every read. Historical observations never confer authority.
func EvaluateEffect(i Intent, o Observation, now time.Time) (Verdict, error) {
	controls, effects, err := RequiredObservationChecks(i)
	if err != nil || len(o.Controls) > len(controls) || len(o.Effects) > len(effects) ||
		!validObservation(i, o, now) || !matchChecks(controls, effects, o) {
		return Verdict{}, errObservation
	}
	v := Verdict{
		PathID: o.PathID, SourceTime: o.SourceTime, ObservedAt: o.ObservedAt,
		FreshUntil:  o.SourceTime.Add(-o.ClockUncertainty).Add(ObservationFreshness),
		EvidenceIDs: slices.Clone(o.EvidenceIDs), Provenance: CheckPass, State: "unknown",
		Freshness: CheckPass, Coverage: CheckPass, Effect: CheckPass, ResidualAccess: CheckPass,
		Issuer: CheckUnknown, RelyingServices: CheckUnknown,
	}
	serviceIDs := i.Grant.Preview.Input.Observed.RelyingServiceIDs
	for _, id := range serviceIDs {
		v.Services = append(v.Services, ServiceResult{ServiceID: id, Access: CheckUnknown, AccessToken: CheckUnknown})
	}
	if !now.Before(v.FreshUntil) {
		v.Gaps = []string{"stale"}
		v.Freshness, v.Coverage, v.Effect, v.ResidualAccess = CheckFail, CheckUnknown, CheckUnknown, CheckUnknown
		return v, nil
	}
	d := i.Grant.Preview.Definition
	if d.TargetKind == Directory {
		v.RelyingServices = CheckPass
	}
	// Emit only fixed gap codes. Preserve exact original checks in custody.
	record := func(id string, result CheckResult) {
		if result == CheckPass {
			return
		}
		v.Coverage = combine(v.Coverage, result)
		code, _, _ := strings.Cut(id, ":")
		code += "_" + string(result)
		if !slices.Contains(v.Gaps, code) {
			v.Gaps = append(v.Gaps, code)
		}
	}
	for _, e := range effects {
		record(e.EffectID, e.Result)
		code, id, _ := strings.Cut(e.EffectID, ":")
		switch code {
		case "application_access", "relying_service", "access_token":
			if code != "application_access" {
				j, ok := slices.BinarySearch(serviceIDs, id)
				if !ok {
					return Verdict{}, errObservation
				}
				if code == "access_token" {
					v.Services[j].AccessToken = e.Result
				} else {
					v.Services[j].Access = e.Result
				}
			}
			v.RelyingServices = combine(v.RelyingServices, e.Result)
			v.ResidualAccess = combine(v.ResidualAccess, e.Result)
		case "residual_access", "continuing_activity", "survival":
			v.ResidualAccess = combine(v.ResidualAccess, e.Result)
		default:
			v.Effect = combine(v.Effect, e.Result)
		}
	}
	for _, c := range controls {
		record(c.ControlID, c.Result)
		switch c.ControlID {
		case "baseline", "comparison", "actuator_state":
			if c.Result != CheckPass && v.Effect == CheckPass {
				v.Effect = CheckUnknown
			}
		}
	}
	if d.Ref.Kind == RevokeSessions {
		v.Issuer = v.Effect
	}
	switch {
	case v.Coverage == CheckPass && d.Ref.Direction == Recover:
		v.State, v.VerifiedRecovery = "recovered", true
	case v.Coverage == CheckPass:
		v.State, v.Contained = "verified", true
	case d.Ref.Direction == Recover && v.Coverage == CheckFail:
		v.State = "recovery_failed"
	case v.Effect == CheckFail:
		v.State = "failed"
	case v.Effect == CheckPass:
		v.State = "partial"
	}
	return v, nil
}
