package m9

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
)

type DrillID string

type drillSpec struct {
	ID        DrillID  `json:"id"`
	Baseline  []string `json:"baseline"`
	Degraded  []string `json:"degraded"`
	Recovered []string `json:"recovered"`
}

// Pin the reviewed observation population independently of supplied receipts.
// Only leading/trailing whitespace and checkout line endings may vary.
func readDrills(raw []byte) ([]drillSpec, error) {
	const digest = "b3efb5ae822f35740bb8e765d5ea42a907b69b86d88f0ba0d89c815164913e72"
	var m struct {
		Version int         `json:"schema_version"`
		Lane    string      `json:"lane"`
		Drills  []drillSpec `json:"drills"`
	}
	raw = bytes.ReplaceAll(bytes.TrimSpace(raw), []byte("\r\n"), []byte("\n"))
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != digest || json.Unmarshal(raw, &m) != nil ||
		m.Version != 1 || m.Lane != "provisional-fixture" || len(m.Drills) != 7 {
		return nil, errors.New("blocked: unrecognized drill manifest")
	}
	return m.Drills, nil
}

// Authority covers protected trust and policy, excluding rotating generations.
// Objects is the digest of the ordered evidence object hash inventory.
type recoveryState struct {
	Manifest  string `json:"manifest_sha256"`
	Objects   string `json:"objects_sha256"`
	Authority string `json:"authority_sha256"`
	Count     int    `json:"count"`
}

type drillObservation struct {
	Phase      string `json:"phase"`
	Check      string `json:"check"`
	Ref        string `json:"ref"`
	ObservedMS int64  `json:"observed_ms"`
	Verdict    string `json:"verdict"`
}

// RecoveryReceipt contains only sanitized fixture summaries. Operator and
// verifier identities and referenced artifacts require separate custody review.
type RecoveryReceipt struct {
	Version         int                `json:"schema_version"`
	Lane            string             `json:"lane"`
	Drill           DrillID            `json:"drill"`
	Run             string             `json:"run"`
	Operator        string             `json:"operator"`
	BoundaryRef     string             `json:"boundary_ref"`
	ApprovalRef     string             `json:"approval_ref"`
	CleanupRef      string             `json:"cleanup_ref"`
	Verifier        string             `json:"verifier"`
	VerificationRef string             `json:"verification_ref"`
	BaselineMS      int64              `json:"baseline_ms"`
	FaultMS         int64              `json:"fault_ms"`
	DetectedMS      int64              `json:"detected_ms"`
	RestoreStartMS  int64              `json:"restore_start_ms"`
	RecoveredMS     int64              `json:"recovered_ms"`
	CheckpointMS    int64              `json:"checkpoint_ms"`
	Attempted       *int               `json:"attempted"`
	Applied         *int               `json:"applied"`
	Unreconciled    *int               `json:"unreconciled"`
	Lost            *int               `json:"lost"`
	Baseline        recoveryState      `json:"baseline"`
	Restored        recoveryState      `json:"restored"`
	Verified        recoveryState      `json:"verified"`
	Observations    []drillObservation `json:"observations"`
}

// Expectations must be supplied independently of the receipt directory.
// The digest covers the canonical JSON of the complete decoded receipt.
type RecoveryExpectation struct {
	Component, Verifier string
	Digest              [sha256.Size]byte
}

type RecoveryFiles struct {
	FS       fs.FS
	Expected map[DrillID]RecoveryExpectation
}

var invalidRecovery = errors.New("blocked: missing or invalid fixture receipt")

// Observe only reads a bounded receipt. No fault or recovery controls exist here.
func (f RecoveryFiles) Observe(ctx context.Context, drill DrillID) (RecoveryReceipt, error) {
	var empty RecoveryReceipt
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	switch drill {
	case "database-loss", "full-disk", "model-outage", "engine-restart", "interrupted-update", "lost-approval-key", "expired-credentials":
	default:
		return empty, invalidRecovery
	}
	if f.FS == nil {
		return empty, invalidRecovery
	}
	file, err := f.FS.Open(string(drill) + ".json")
	if err != nil {
		return empty, invalidRecovery
	}
	defer file.Close()
	const limit = 64 << 10
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return empty, invalidRecovery
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(raw) > limit {
		return empty, invalidRecovery
	}
	var r RecoveryReceipt
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&r) != nil || dec.Decode(new(any)) != io.EOF ||
		!uniqueRecoveryFields(json.NewDecoder(bytes.NewReader(raw))) ||
		r.Version != 1 || r.Lane != "provisional-fixture" || r.Drill != drill {
		return empty, invalidRecovery
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return r, nil
}

// encoding/json normally lets a later verdict or count overwrite an earlier one.
// Walk the already type-checked document, rejecting duplicates and case aliases.
var recoveryField = regexp.MustCompile("^[a-z0-9_]+$")

func uniqueRecoveryFields(dec *json.Decoder) bool {
	token, err := dec.Token()
	if err != nil {
		return false
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return true
	}
	seen := map[string]bool{}
	for dec.More() {
		if token == json.Delim('{') {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok || !recoveryField.MatchString(name) || seen[name] {
				return false
			}
			seen[name] = true
		}
		if !uniqueRecoveryFields(dec) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

var recoveryRef = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,95}$")
var recoveryDigest = regexp.MustCompile("^[a-f0-9]{64}$")

type recoveryOutcome struct{ Verdict, RPO, RTO string }

// A reused fault acknowledgement or examiner proof disqualifies both receipts,
// regardless of file order or which role the reference is used for.
func (f RecoveryFiles) assessAll(ctx context.Context, drills []drillSpec) map[DrillID]recoveryOutcome {
	results := make(map[DrillID]recoveryOutcome)
	owners := make(map[string][]DrillID)
	exclusive := make(map[string]bool)
	blocked := recoveryOutcome{"blocked", "unknown", "unknown"}
	for _, d := range drills {
		r, err := f.Observe(ctx, d.ID)
		if err != nil {
			results[d.ID] = blocked
			continue
		}
		expected, ok := f.Expected[d.ID]
		raw, err := json.Marshal(r)
		if !ok || !recoveryRef.MatchString(expected.Component) || expected.Component == expected.Verifier ||
			expected.Verifier != r.Verifier || err != nil || expected.Digest != sha256.Sum256(raw) {
			results[d.ID] = blocked
		} else {
			results[d.ID] = assessRecovery(d, r)
		}
		exclusive[r.BoundaryRef], exclusive[r.VerificationRef] = true, true
		refs := []string{r.BoundaryRef, r.VerificationRef, r.ApprovalRef, r.CleanupRef}
		for _, observation := range r.Observations {
			refs = append(refs, observation.Ref)
		}
		for _, ref := range refs {
			if !recoveryRef.MatchString(ref) {
				continue
			}
			owners[ref] = append(owners[ref], d.ID)
		}
	}
	for ref, ids := range owners {
		if exclusive[ref] && len(ids) > 1 {
			for _, id := range ids {
				if results[id].Verdict != "fail" {
					results[id] = blocked
				}
			}
		}
	}
	return results
}

// A fixture pass is evidence consistency only. Owner limits remain unset.
func assessRecovery(d drillSpec, r RecoveryReceipt) recoveryOutcome {
	out := recoveryOutcome{"blocked", "unknown", "unknown"}
	if r.Version != 1 || r.Lane != "provisional-fixture" || r.Drill != d.ID ||
		!recoveryRef.MatchString(r.Run) || !recoveryRef.MatchString(r.Operator) ||
		!recoveryRef.MatchString(r.Verifier) || r.Verifier == r.Operator {
		return out
	}
	used := map[string]bool{}
	claim := func(ref string) bool {
		if !recoveryRef.MatchString(ref) || used[ref] {
			return false
		}
		used[ref] = true
		return true
	}
	if !claim(r.BoundaryRef) || !claim(r.ApprovalRef) || !claim(r.CleanupRef) || !claim(r.VerificationRef) {
		return out
	}
	if r.BaselineMS <= 0 || r.FaultMS <= r.BaselineMS || r.DetectedMS < r.FaultMS ||
		r.RestoreStartMS < r.DetectedMS || r.RecoveredMS < r.RestoreStartMS ||
		r.CheckpointMS <= 0 || r.CheckpointMS > r.FaultMS {
		return out
	}
	b := r.Baseline
	if b.Count <= 0 || !recoveryDigest.MatchString(b.Manifest) || !recoveryDigest.MatchString(b.Objects) ||
		!recoveryDigest.MatchString(b.Authority) || r.Attempted == nil || r.Applied == nil ||
		r.Unreconciled == nil || r.Lost == nil {
		return out
	}
	if b != r.Restored || r.Verified != r.Restored || *r.Attempted < 0 || *r.Applied < 0 ||
		*r.Applied > *r.Attempted || (d.ID == "engine-restart" && *r.Applied > 1) ||
		*r.Unreconciled != 0 || *r.Lost != 0 {
		out.Verdict = "fail"
		return out
	}
	type observationKey struct{ phase, check string }
	required := map[observationKey]bool{}
	for phase, names := range map[string][]string{"baseline": d.Baseline, "degraded": d.Degraded, "recovered": d.Recovered} {
		if len(names) == 0 {
			return out
		}
		for _, name := range names {
			required[observationKey{phase, name}] = true
		}
	}
	var lastProofMS int64
	incomplete := false
	for _, o := range r.Observations {
		key := observationKey{o.Phase, o.Check}
		if !required[key] || !claim(o.Ref) {
			incomplete = true
			continue
		}
		delete(required, key)
		ms := o.ObservedMS
		if (o.Phase == "baseline" && (ms < r.BaselineMS || ms >= r.FaultMS)) ||
			(o.Phase == "degraded" && (ms < r.FaultMS || ms >= r.RecoveredMS)) ||
			(o.Phase == "recovered" && ms < r.RecoveredMS) {
			incomplete = true
			continue
		}
		if o.Verdict != "pass" {
			if o.Verdict == "fail" {
				out.Verdict = "fail"
			}
			incomplete = true
			continue
		}
		if o.Phase == "recovered" {
			lastProofMS = max(lastProofMS, ms)
		}
	}
	if !incomplete && len(required) == 0 {
		out.RPO = fmt.Sprintf("%dms", r.FaultMS-r.CheckpointMS)
		out.RTO = fmt.Sprintf("%dms", lastProofMS-r.RestoreStartMS)
		out.Verdict = "pass"
	}
	return out
}
