package importexport

import (
	"context"
	"strings"
	"testing"
	"time"
)

func FuzzExportArchiveLayouts(f *testing.F) {
	f.Add(byte(0), zipped(f, "audit.json", safeNative))
	f.Add(byte(0), zipped(f, "../outside.json", safeNative))
	f.Add(byte(1), tarred(f, "audit.json", safeNative))
	f.Add(byte(2), gzipped(f, []byte(secretNative)))
	f.Fuzz(func(t *testing.T, choice byte, data []byte) {
		if len(data) > 128<<10 {
			t.Skip()
		}
		format := [3]Format{FormatZIP, FormatTAR, FormatGZIP}[choice%3]
		got, err := inspect(context.Background(), format, data)
		if err == nil && got != secretName && got != uncertainName {
			t.Fatalf("unsafe archive disposition %q", got)
		}
	})
}

func FuzzExportStagedID(f *testing.F) {
	f.Add(strings.Repeat("a", 64))
	f.Add("../outside")
	f.Add("file:alternate-stream")
	f.Add(strings.Repeat("A", 64))
	f.Fuzz(func(t *testing.T, id string) {
		start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		r := Receipt{StageID: id, Version: "version", TenantID: "tenant", CaseID: "case", Source: "source", SourceOwner: "owner",
			Stager: "stager", SourceReceipt: "receipt", Format: FormatJSON, Classes: []string{"audit"}, WindowStart: start,
			WindowEnd: start.Add(time.Hour), ExportedAt: start.Add(time.Hour), StageSize: 1, StageSHA256: fixtureHash([]byte{1})}
		target, err := ApprovedTarget(r, "investigation")
		valid := len(id) == 64 && strings.Trim(id, "0123456789abcdef") == ""
		if valid != (err == nil) || err == nil && target.ID != id {
			t.Fatal("stage ID admission violated canonical lowercase digest-shaped leaf constraint")
		}
	})
}
