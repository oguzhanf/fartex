package importexport

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/oguzhanf/fartex/internal/reach"
)

const kubernetesAudit = "kubernetes-audit"

// auditObservation recognizes a bounded Kubernetes audit v1 Event. The
// timestamps describe this object only and never establish completeness.
func auditObservation(ctx context.Context, receipt Receipt, body []byte) (start, end time.Time, err error) {
	if receipt.Format != FormatJSON || len(body) > 256<<10 {
		return start, end, nil
	}
	d := json.NewDecoder(bytes.NewReader(body))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return start, end, nil
	}
	fields := [...]string{"kind", "apiVersion", "requestReceivedTimestamp", "stageTimestamp"}
	var values [len(fields)]string
	var seen [len(fields)]bool
	duplicate := false
	seenEventKind, seenAuditVersion := false, false
	for d.More() {
		if ctx.Err() != nil {
			return start, end, reach.ErrDenied
		}
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return start, end, reach.ErrDenied
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return start, end, reach.ErrDenied
		}
		slot := slices.Index(fields[:], key)
		if slot == -1 {
			continue
		}
		if seen[slot] {
			duplicate = true
		}
		seen[slot] = true
		if err := json.Unmarshal(raw, &values[slot]); err != nil {
			values[slot] = ""
		}
		seenEventKind = seenEventKind || slot == 0 && values[slot] == "Event"
		seenAuditVersion = seenAuditVersion || slot == 1 && values[slot] == "audit.k8s.io/v1"
	}
	if !seenEventKind || !seenAuditVersion {
		return start, end, nil
	}
	if duplicate || !slices.Contains(receipt.Classes, kubernetesAudit) {
		return start, end, reach.ErrDenied
	}
	start, firstErr := time.Parse(time.RFC3339Nano, values[2])
	last, lastErr := time.Parse(time.RFC3339Nano, values[3])
	if firstErr != nil || lastErr != nil || !utcStamp(start) || !utcStamp(last) || last.Before(start) ||
		start.Before(receipt.WindowStart) || !last.Before(receipt.WindowEnd) {
		return time.Time{}, time.Time{}, reach.ErrDenied
	}
	return start.UTC(), last.UTC().Add(time.Microsecond), nil
}
