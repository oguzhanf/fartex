package evidence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// Entry is one custody record. EntryHash chains it to the one before.
//
//	entry_hash = SHA-256(prev_hash || canonical JSON of {case_id, evidence_id, at, actor, action, detail})
//
// The first entry of an evidence item has prev_hash equal to the SHA-256 of the
// evidence content. Canonical JSON has sorted keys and no spaces, and "at" is
// RFC 3339 in UTC. Detail holds only strings and whole numbers, so PostgreSQL
// jsonb gives it back unchanged apart from key order and spacing.
//
// CaseID is part of the hashed payload. An empty CaseID means a legacy entry,
// written before the case id joined the payload: its hash has no case_id key.
// Only chains marked legacy by the ledger are checked that way.
type Entry struct {
	ID         int64           `json:"id"`
	EvidenceID string          `json:"evidence_id"`
	CaseID     string          `json:"case_id,omitempty"`
	At         time.Time       `json:"at"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	Detail     json.RawMessage `json:"detail"`
	PrevHash   string          `json:"prev_hash"`
	EntryHash  string          `json:"entry_hash"`
}

// NewEntry builds an entry that follows prevHash. at is cut to microseconds
// so that it survives a round trip through PostgreSQL. An empty caseID builds
// a legacy entry; only tests and the legacy path of the ledger do that.
func NewEntry(prevHash, caseID, evidenceID string, at time.Time, actor, action string, detail any) (Entry, error) {
	raw, err := json.Marshal(detail)
	if err != nil {
		return Entry{}, err
	}
	if detail == nil {
		raw = []byte("{}")
	}
	entry := Entry{
		EvidenceID: evidenceID,
		CaseID:     caseID,
		At:         at.UTC().Truncate(time.Microsecond),
		Actor:      actor,
		Action:     action,
		Detail:     raw,
		PrevHash:   prevHash,
	}
	entry.EntryHash, err = HashEntry(entry)
	return entry, err
}

// HashEntry computes the hash an entry must have from its PrevHash and fields.
func HashEntry(e Entry) (string, error) {
	detail, err := canonical(e.Detail)
	if err != nil {
		return "", err
	}
	payload := map[string]any{ // a map: json.Marshal sorts its keys
		"evidence_id": e.EvidenceID,
		"at":          e.At.UTC().Format(time.RFC3339Nano),
		"actor":       e.Actor,
		"action":      e.Action,
		"detail":      detail,
	}
	if e.CaseID != "" {
		payload["case_id"] = e.CaseID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	sum.Write([]byte(e.PrevHash))
	sum.Write(body)
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// canonical decodes JSON and gives back a value that encodes with sorted keys.
func canonical(raw json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

// Verify reports whether entries (in id order) form an unbroken chain that
// starts at evidenceSHA256, with every entry hashed together with caseID. An
// empty chain fails, because every evidence item has a first entry, and so does
// an empty caseID. It detects an edited, reordered or removed entry before the
// last. It cannot see that the last entries were removed from the end; the
// ledger compares the last hash with the audit log for that.
func Verify(evidenceSHA256, caseID string, entries []Entry) bool {
	if caseID == "" {
		return false
	}
	return verify(evidenceSHA256, caseID, entries)
}

// VerifyLegacy checks a chain written before the case id joined the hashed
// payload. It fails a chain that was written with a case id.
func VerifyLegacy(evidenceSHA256 string, entries []Entry) bool {
	return verify(evidenceSHA256, "", entries)
}

func verify(evidenceSHA256, caseID string, entries []Entry) bool {
	if len(entries) == 0 {
		return false
	}
	prev := evidenceSHA256
	for _, entry := range entries {
		if entry.PrevHash != prev {
			return false
		}
		entry.CaseID = caseID
		want, err := HashEntry(entry)
		if err != nil || want != entry.EntryHash {
			return false
		}
		prev = entry.EntryHash
	}
	return true
}

// Facts are the values of an evidence row that its first custody entry vouches for.
type Facts struct {
	SHA256       string
	SizeBytes    int64
	Kind         string
	OriginalName string
}

// CheckReceived reports whether the first entry is a received entry whose
// detail agrees with the evidence row. A current received entry holds all four
// facts. A legacy one holds no hash (the chain starts at it) and is compared by
// the facts it has.
func CheckReceived(entries []Entry, facts Facts, legacy bool) bool {
	if len(entries) == 0 || entries[0].Action != "received" {
		return false
	}
	var detail struct {
		SHA256       *string `json:"sha256"`
		SizeBytes    *int64  `json:"size_bytes"`
		Kind         *string `json:"kind"`
		OriginalName *string `json:"original_name"`
	}
	if err := json.Unmarshal(entries[0].Detail, &detail); err != nil {
		return false
	}
	check := func(present bool, same bool) bool {
		if !present {
			return legacy
		}
		return same
	}
	return check(detail.SHA256 != nil, detail.SHA256 != nil && *detail.SHA256 == facts.SHA256) &&
		check(detail.SizeBytes != nil, detail.SizeBytes != nil && *detail.SizeBytes == facts.SizeBytes) &&
		check(detail.Kind != nil, detail.Kind != nil && *detail.Kind == facts.Kind) &&
		check(detail.OriginalName != nil, detail.OriginalName != nil && *detail.OriginalName == facts.OriginalName)
}
