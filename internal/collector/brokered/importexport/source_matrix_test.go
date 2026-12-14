package importexport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"testing"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

// These are synthetic staged JSON exports. They do not exercise native
// adapters, authenticate a provider or establish coverage of a live source.
func TestM2ExportWindowsFixture(t *testing.T) {
	checkSyntheticExport(t, "fixture-windows", "windows-security", "fixture-win-receipt",
		`{"Channel":"Security","EventID":4624,"EventRecordID":17,"Computer":"fixture-host","LogonType":2}`)
}

func TestM2ExportADFixture(t *testing.T) {
	checkSyntheticExport(t, "fixture-ad", "ad-group-membership", "fixture-ad-receipt",
		`{"objectClass":"group","distinguishedName":"CN=Fixture,DC=example,DC=invalid","member":["CN=Sample,DC=example,DC=invalid"]}`)
}

func TestM2ExportAPIFixture(t *testing.T) {
	checkSyntheticExport(t, "fixture-api", "api-audit", "fixture-api-receipt",
		`{"items":[{"id":"fixture-event","action":"document.read","result":"success"}],"nextPage":null}`)
}

func stagedSourceFixture(t *testing.T, source, class, reference, body string) *fixtureSetup {
	t.Helper()
	f := setup(t, []byte(body), FormatJSON)
	f.receipt.Source = source
	f.receipt.Classes = []string{class}
	f.receipt.SourceReceipt = reference
	f.approve(t)
	return f
}

func checkSyntheticExport(t *testing.T, source, class, reference, body string) {
	t.Helper()
	t.Run("preserved", func(t *testing.T) {
		f := stagedSourceFixture(t, source, class, reference, body)
		want := f.receipt
		want.Classes = []string{class}
		if err := f.run(t); err != nil || len(f.ledger.objects) != 1 {
			t.Fatalf("expected one signed export: %v", err)
		}
		m := f.ledger.objects[0]
		o := m.Object
		var metadata provenance
		if m.Source != source || o == nil || o.Restricted == nil || o.SHA256 != fixtureHash([]byte(body)) ||
			json.Unmarshal([]byte(o.ProviderReceipt), &metadata) != nil || !reflect.DeepEqual(metadata.Receipt, want) ||
			metadata.ReceiptDigest != f.ledger.attempt.Scope.Target.Boundary || metadata.SourceTimeBasis != "approved-window-anchor" {
			t.Fatal("signed export changed its source, receipt, class or original digest")
		}
		c := f.ledger.outcome.Coverage
		if c.SourceLive || c.State != reach.CoverageUnknown || !slices.Equal(c.ExpectedClasses, []string{class}) {
			t.Fatal("synthetic export lost its class or claimed source coverage")
		}
		reader, err := evidence.OpenRestrictedReader(f.sealed, func(context.Context, evidence.RestrictedReceipt) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		original, err := reader.OpenOriginal(t.Context(), *o.Restricted)
		if err != nil {
			t.Fatal(err)
		}
		defer original.Close()
		got, err := io.ReadAll(original)
		if err != nil || !bytes.Equal(got, []byte(body)) {
			t.Fatal("restricted export bytes changed")
		}
	})
	for _, change := range []string{"class", "receipt"} {
		t.Run("deny-changed-"+change, func(t *testing.T) {
			f := stagedSourceFixture(t, source, class, reference, body)
			if change == "class" {
				f.receipt.Classes = []string{"different-class"}
			} else {
				f.receipt.SourceReceipt = "different-receipt"
			}
			f.deny(t)
			if f.ledger.usage != (reach.Usage{}) {
				t.Fatal("a changed export consumed read budget")
			}
		})
	}
}
