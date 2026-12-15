package briefs

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

var layouts = map[Product][]string{
	"executive_briefing": {"impact", "posture", "decision", "next_update"},
	"scheduled_update":   {"changes", "status", "blockers", "next_due"},
	"executive_outbrief": {"impact", "milestones", "residual_risk", "decision"},
	"medium_outbrief":    {"impact", "milestones", "residual_risk", "decision", "scope", "chronology", "improvement_owners"},
	"extreme_outbrief":   {"impact", "milestones", "residual_risk", "decision", "scope", "chronology", "improvement_owners", "provenance", "alternatives", "gaps"},
}

var labels = map[string]string{
	"impact": "Impact", "posture": "Current posture", "decision": "Decisions", "next_update": "Next update",
	"changes": "Changes", "status": "Current status", "blockers": "Blockers", "next_due": "Next due",
	"milestones": "Milestones", "residual_risk": "Residual risk", "scope": "Scope", "chronology": "Chronology",
	"improvement_owners": "Improvement owners", "provenance": "Provenance", "alternatives": "Alternatives", "gaps": "Coverage gaps",
}

func projectDelta(d Delta, visible map[ClaimKey]Claim, changes *Section) (Delta, error) {
	if d.NextDue.IsZero() || d.PreviousReleaseID != "" && !opaque.MatchString(d.PreviousReleaseID) {
		return Delta{}, errProjection
	}
	d.NextDue = instant(d.NextDue)
	d.Entries = slices.Clone(d.Entries)
	seen := make(map[string]bool)
	included := make(map[ClaimKey]bool)
	for i, e := range d.Entries {
		switch e.Kind {
		case "added":
			if e.Before != nil || e.After == nil || e.Reason != nil {
				return Delta{}, errProjection
			}
		case "changed", "corrected":
			if e.Before == nil || e.After == nil || e.Before.ID != e.After.ID || e.After.Revision <= e.Before.Revision || e.Kind == "corrected" && e.Reason == nil {
				return Delta{}, errProjection
			}
		case "withdrawn":
			if e.Before == nil || e.After != nil || e.Reason == nil {
				return Delta{}, errProjection
			}
		default:
			return Delta{}, errProjection
		}
		target := e.After
		if e.Before != nil {
			if d.PreviousReleaseID == "" || !opaque.MatchString(e.Before.ID) || e.Before.Revision < 1 {
				return Delta{}, errProjection
			}
			target = e.Before
		}
		if seen[target.ID] {
			return Delta{}, errProjection
		}
		seen[target.ID] = true
		// The predecessor is a server input only. Never copy withdrawn
		// references or historical details into a display projection.
		d.Entries[i].Before = nil
		for _, slot := range []**ClaimKey{&d.Entries[i].After, &d.Entries[i].Reason} {
			if *slot == nil {
				continue
			}
			key := **slot
			c, ok := visible[key]
			if !ok {
				return Delta{}, errProjection
			}
			*slot = &key
			if !included[key] {
				changes.Claims = append(changes.Claims, c)
				included[key] = true
			}
		}
	}
	slices.SortFunc(changes.Claims, func(a, b Claim) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(d.Entries, func(a, b DeltaEntry) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(keyLabel(a.After), keyLabel(b.After)), cmp.Compare(keyLabel(a.Reason), keyLabel(b.Reason)))
	})
	return d, nil
}

func keyLabel(k *ClaimKey) string {
	if k == nil {
		return ""
	}
	return fmt.Sprintf("%s@%d", k.ID, k.Revision)
}

func writeChanges(out *strings.Builder, d *Delta) {
	if d.PreviousReleaseID == "" {
		out.WriteString("No prior issue.\n")
	} else {
		fmt.Fprintln(out, "Previous issue", d.PreviousReleaseID)
		if len(d.Entries) == 0 {
			out.WriteString("No material change.\n")
		}
	}
	for _, e := range d.Entries {
		fmt.Fprint(out, e.Kind)
		if e.After != nil {
			fmt.Fprint(out, " ", keyLabel(e.After))
		}
		if e.Reason != nil {
			fmt.Fprint(out, " — reason ", keyLabel(e.Reason))
		}
		out.WriteByte('\n')
	}
}

func boundLabel(t *time.Time) string {
	if t == nil {
		return "unknown"
	}
	return t.Format(time.RFC3339Nano)
}

func writeClaim(out *strings.Builder, c Claim) {
	fmt.Fprintf(out, "%s@%d [%s] %s\n", c.ID, c.Revision, c.Certainty, c.Text)
	for _, q := range c.Qualifiers {
		fmt.Fprintln(out, "  Qualifier", q)
	}
	if w := c.When; w != nil {
		fmt.Fprintf(out, "  Earliest %s, latest %s (%s %s, %s)\n", boundLabel(w.Earliest), boundLabel(w.Latest), w.Zone, w.OriginalOffset, w.Precision)
	}
	for _, ref := range c.Support {
		fmt.Fprintf(out, "  Support %s %s@%d\n", ref.Kind, ref.ID, ref.Revision)
	}
	for _, ref := range c.Contrary {
		fmt.Fprintf(out, "  Contrary %s %s@%d\n", ref.Kind, ref.ID, ref.Revision)
	}
}

func DraftPlain(view ProductView) ([]byte, error) {
	if !canonical(view) {
		return nil, errProjection
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Deterministic draft — %s\nRecord %s@%d — cutoff %s\nAudience %s — %s\n",
		strings.ReplaceAll(string(view.Kind), "_", " "), view.Record.CaseID, view.Record.Revision,
		view.Cutoff.Format(time.RFC3339Nano), view.Audience.ID, view.Audience.Handling)
	for _, section := range view.Sections {
		fmt.Fprintf(&out, "\n%s\n", labels[section.Code])
		switch section.Code {
		case "changes":
			writeChanges(&out, view.Update)
		case "next_due":
			fmt.Fprintln(&out, view.Update.NextDue.Format(time.RFC3339Nano))
		default:
			if len(section.Claims) == 0 {
				out.WriteString("Gap — no reviewed information available.\n")
			}
		}
		for _, claim := range section.Claims {
			writeClaim(&out, claim)
		}
	}
	return []byte(out.String()), nil
}
