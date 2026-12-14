package worker

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/ocsf"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestBrokeredOriginalReader(t *testing.T) {
	ctx := t.Context()
	legacy, err := evidence.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	dir := t.TempDir()
	writer, err := evidence.OpenAcquisitionStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	ordinary, err := evidence.OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ordinary.Close()
	hash, size, err := writer.Put(ctx, strings.NewReader(fleetAudit), 4096)
	if err != nil {
		t.Fatal(err)
	}
	lease := analysis.Lease{JobID: ledger.NewID(), CaseID: ledger.NewID(), EvidenceID: ledger.NewID(),
		Kind: analysis.KindScan, Worker: "reader", Revision: "one", Generation: 2}
	ref := analysis.RawRef{CaseID: lease.CaseID, EvidenceID: lease.EvidenceID, SHA256: hash, Size: size, Format: ocsf.FormatAudit}
	source := workSource{Brokered: true, ObjectID: lease.EvidenceID, Profile: "brokered:linux-ssh",
		Format: ref.Format, SHA256: hash, Size: size, ManifestSHA256: strings.Repeat("a", 64)}
	w := Worker{Store: legacy, Brokered: ordinary}
	reader := w.reader(lease, source)
	current := source
	live := true
	reader.lookup = func(_ context.Context, got analysis.Lease) (workSource, error) {
		if got != lease || !live {
			return workSource{}, ledger.ErrLeaseLost
		}
		return current, nil
	}
	file, err := reader.open(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	file.Close()
	if err != nil || string(data) != fleetAudit || legacy.HasBlob(hash) {
		t.Fatal("the original must be verified in its own store without a legacy copy")
	}
	deny := func(ref analysis.RawRef) {
		t.Helper()
		if file, err := reader.open(ctx, ref); file != nil || !errors.Is(err, ledger.ErrLeaseLost) {
			t.Fatalf("unauthorized original opened: %v", err)
		}
	}
	wrong := ref
	wrong.CaseID = ledger.NewID()
	deny(wrong)
	wrong = ref
	wrong.EvidenceID = ledger.NewID()
	deny(wrong)
	current.ObjectID = ledger.NewID()
	deny(ref)
	current = source
	current.Brokered = false
	deny(ref)
	current = source
	current.ManifestSHA256 = strings.Repeat("b", 64)
	deny(ref)
	current = source
	ordinary.SetAfterVerifyHook(func(string) { live = false })
	deny(ref)
	ordinary.SetAfterVerifyHook(nil)
	deny(ref)
	live = true
	scratch := t.TempDir()
	lease.Kind = analysis.KindNormalize
	reader.lease = lease
	input := ocsf.Input{Ref: ref, SourceID: "fixture-source", SourceVersion: hash, ManifestSHA256: source.ManifestSHA256,
		Format: ref.Format, Profile: source.Profile, Mapping: ocsf.CurrentMapping(), Classification: reach.Ordinary,
		Authorize: reader.authorize}
	stageCtx, staged, err := reader.stage(ctx, input, scratch)
	if err != nil {
		t.Fatal(err)
	}
	var events []analysis.Event
	_, err = ocsf.Normalize(stageCtx, input, staged, size, func(event analysis.Event) error {
		events = append(events, event)
		return nil
	})
	staged.Close()
	if err != nil || len(events) != 1 || events[0].Ref.EvidenceID != lease.EvidenceID ||
		events[0].Ref.Locator != "offset:0" || events[0].Fields["manifest_sha256"] != source.ManifestSHA256 || legacy.HasBlob(hash) {
		t.Fatalf("normalization lost the original reference: %d rows, %v", len(events), err)
	}
	deniedScratch := t.TempDir()
	ordinary.SetAfterVerifyHook(func(string) { live = false })
	if _, f, err := reader.stage(ctx, input, deniedScratch); f != nil || !errors.Is(err, ocsf.ErrSourceDenied) {
		t.Fatalf("withdrawal while staging returned %v", err)
	}
	if entries, err := os.ReadDir(deniedScratch); err != nil || len(entries) != 0 {
		t.Fatal("denied staging left scratch behind")
	}
	ordinary.SetAfterVerifyHook(nil)
	live = true
	lease.Kind = analysis.KindScan
	reader.lease = lease
	if _, _, err := legacy.Put(ctx, strings.NewReader(fleetAudit), 4096); err != nil {
		t.Fatal(err)
	}
	reader.ordinary = nil
	deny(ref)
	current.Brokered, current.ObjectID = false, ""
	lookup := reader.lookup
	reader = w.reader(lease, current)
	reader.lookup = lookup
	legacy.SetAfterVerifyHook(func(string) { live = false })
	deny(ref)
	if live {
		t.Fatal("expected a legacy verification before withdrawal")
	}
}
