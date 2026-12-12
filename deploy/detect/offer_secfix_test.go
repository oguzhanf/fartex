package detect

import (
	"strings"
	"testing"
)

// The offer must be valid for anyone who receives the image, not only for the
// operator of an installation: it must name the upstream tag, the commit and the
// address of the exact source archive, say to whom it is made, and not send the
// reader to "the operator". The promise of a copy on the fartex release page is
// recorded as an open item for the release milestone, and the offer says so.
func TestSourceOfferIsValidForAnyoneWhoReceivesTheImage(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	data, err := Files.ReadFile("SOURCE-OFFER.txt")
	if err != nil {
		t.Fatal(err)
	}
	offer := string(data)
	for name, want := range map[string]string{
		"upstream tag":         m.Engine.Source.Tag,
		"upstream commit":      m.Engine.Source.Commit,
		"exact archive URL":    m.Engine.Source.ArchiveURL,
		"exact archive SHA256": m.Engine.Source.ArchiveSHA256,
		"anyone who receives":  "anyone who receives this image",
		"release page":         "release page",
		"three years":          "three years",
		"no charge":            "no charge",
	} {
		if !strings.Contains(offer, want) {
			t.Errorf("the source offer lacks the %s (%q)", name, want)
		}
	}
	for _, banned := range []string{"operator of this Fartex installation", "write to the operator"} {
		if strings.Contains(offer, banned) {
			t.Errorf("the source offer still sends the reader to someone who may not exist: %q", banned)
		}
	}
	if !strings.Contains(offer, "release page of the fartex project") || !strings.Contains(offer, "Not yet in place") {
		t.Error("the offer must say that the copy on the fartex release page is a promise that is not yet in place")
	}
}
