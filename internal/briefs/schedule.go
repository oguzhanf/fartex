package briefs

import (
	"slices"
	"time"
)

type Schedule struct {
	ID               string              `json:"id"`
	CaseID           string              `json:"case_id"`
	AudienceID       string              `json:"audience_id"`
	Revision         int64               `json:"revision,string"`
	AudienceRevision int64               `json:"audience_revision,string"`
	RecipientIDs     []string            `json:"recipient_ids"`
	StartsAt         time.Time           `json:"starts_at"`
	FirstAfter       time.Duration       `json:"first_after"`
	Every            time.Duration       `json:"every"`
	Enabled          bool                `json:"enabled"`
	ReasonBaseline   string              `json:"reason_baseline"`
	Reasons          map[string]ClaimKey `json:"reasons"`
}

type Slot struct {
	ScheduleID        string      `json:"schedule_id"`
	CaseID            string      `json:"case_id"`
	AudienceID        string      `json:"audience_id"`
	PreviousReleaseID string      `json:"previous_release_id"`
	ScheduleRevision  int64       `json:"schedule_revision,string"`
	Generation        int64       `json:"generation,string"`
	DueAt             time.Time   `json:"due_at"`
	NextDueAt         time.Time   `json:"next_due_at"`
	MissedFrom        time.Time   `json:"missed_from"`
	Record            RecordKey   `json:"record"`
	View              ProductView `json:"view"`
}

func (s Slot) Issue() *IssueSlot {
	return &IssueSlot{ScheduleID: s.ScheduleID, ScheduleRevision: s.ScheduleRevision, PreviousReleaseID: s.PreviousReleaseID, DueAt: s.DueAt}
}

// DiffUpdate accepts only the ledger-selected issue for this stream. Old
// prose and references never enter the delta. Project removes Before keys.
func DiffUpdate(previous *IssuedBaseline, current Record, visible []ClaimKey, reasons map[string]ClaimKey, nextDue time.Time) (Delta, error) {
	d := Delta{NextDue: instant(nextDue), Entries: []DeltaEntry{}}
	if nextDue.IsZero() {
		return Delta{}, errProjection
	}
	before := map[string]ClaimKey{}
	if previous != nil {
		v := previous.View
		if !opaque.MatchString(previous.ID) || v.Kind != "scheduled_update" || v.Record.CaseID != current.Key.CaseID || v.Record.Revision > current.Key.Revision || v.Digest == "" || viewDigest(v) != v.Digest {
			return Delta{}, errProjection
		}
		d.PreviousReleaseID = previous.ID
		for _, section := range v.Sections {
			for _, c := range section.Claims {
				key := ClaimKey{c.ID, c.Revision}
				if old, ok := before[c.ID]; ok && old != key {
					return Delta{}, errProjection
				}
				before[c.ID] = key
			}
		}
	}
	currentKeys := map[ClaimKey]bool{}
	for _, c := range current.Claims {
		if slices.Contains(c.Products, "scheduled_update") {
			currentKeys[ClaimKey{c.ID, c.Revision}] = true
		}
	}
	after := map[string]ClaimKey{}
	var ids []string
	for _, key := range visible {
		if !currentKeys[key] || after[key.ID].ID != "" {
			return Delta{}, errProjection
		}
		after[key.ID] = key
		ids = append(ids, key.ID)
	}
	for id := range before {
		if after[id].ID == "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for id, reason := range reasons {
		if before[id].ID == "" || after[reason.ID] != reason || reason.ID == "" {
			return Delta{}, errProjection
		}
	}
	for _, id := range ids {
		old, had := before[id]
		key, has := after[id]
		reason, explained := reasons[id]
		switch {
		case !had:
			d.Entries = append(d.Entries, DeltaEntry{Kind: "added", After: &key})
		case !has:
			if !explained {
				return Delta{}, errProjection
			}
			d.Entries = append(d.Entries, DeltaEntry{Kind: "withdrawn", Before: &old, Reason: &reason})
		case old.Revision > key.Revision:
			return Delta{}, errProjection
		case old == key:
			if explained {
				return Delta{}, errProjection
			}
		case explained:
			d.Entries = append(d.Entries, DeltaEntry{Kind: "corrected", Before: &old, After: &key, Reason: &reason})
		default:
			d.Entries = append(d.Entries, DeltaEntry{Kind: "changed", Before: &old, After: &key})
		}
	}
	return d, nil
}
