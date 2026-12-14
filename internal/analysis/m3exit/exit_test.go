package m3exit

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const caseID = "11111111-1111-4111-8111-111111111111"
const evidence = "22222222-2222-4222-8222-222222222222"

func TestM3ExitReconciliation(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	later := now.Add(time.Second)
	end := later.Add(time.Second)
	ref := analysis.RawRef{CaseID: caseID, EvidenceID: evidence, Format: "evtx", SHA256: strings.Repeat("a", 64), Size: 9000, Locator: "offset:4608"}
	a := Row{Ref: ref, Source: "sensor", Best: &now, First: &now, Last: &later}
	a.ID = analysis.EventID(ref)
	b := a
	b.Ref.Locator = "offset:4900"
	b.ID = analysis.EventID(b.Ref)
	b.Best, b.First, b.Last = &later, &later, &end
	c := b
	c.Ref.Locator = "offset:5100"
	c.ID = analysis.EventID(c.Ref)
	c.Best, c.First, c.Last = nil, nil, nil
	c.Unknown = true
	s := Source{Source: "sensor", Evidence: evidence, Hash: ref.SHA256, Size: ref.Size, Format: ref.Format, Parsed: 2, Fallback: 1, Skipped: 1, Gap: "malformed", Rows: []Row{a, b, c}}
	truth := Truth{Mode: "synthetic", Case: caseID, Required: []string{"sensor"}, Sources: []Source{s}}
	sample := func() Observation {
		return Observation{Parsed: 2, Fallback: 1, Skipped: 1, Reasons: []string{"malformed"}, Lake: []Row{a, b, c}, Search: []Row{a, b, c}, Timeline: []Row{a, b, c}}
	}
	check := func(o Observation) error { return Reconcile(truth, o) }
	if err := check(sample()); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Observation){
		"parser":    func(o *Observation) { o.Parsed-- },
		"gap":       func(o *Observation) { o.Reasons = nil },
		"lake":      func(o *Observation) { o.Lake = o.Lake[:2] },
		"nonmatch":  func(o *Observation) { o.Search = o.Search[:2] },
		"duplicate": func(o *Observation) { o.Search[1] = a },
		"timeline":  func(o *Observation) { o.Timeline = o.Timeline[:2] },
		"order":     func(o *Observation) { o.Timeline[1], o.Timeline[2] = c, b },
		"locator":   func(o *Observation) { o.Search[0].Ref.Locator = "offset:1" },
		"hash":      func(o *Observation) { o.Lake[0].Ref.SHA256 = strings.Repeat("b", 64) },
		"clock":     func(o *Observation) { o.Timeline[0].Last = &now },
		"touching":  func(o *Observation) { o.Timeline[1].AfterPrevious = true },
		"unknown":   func(o *Observation) { o.Timeline[2].AfterPrevious = true },
	} {
		t.Run(name, func(t *testing.T) {
			o := sample()
			change(&o)
			if check(o) == nil {
				t.Fatal("accepted inconsistent observation")
			}
		})
	}
	truth.Required = append(truth.Required, "absent")
	if check(sample()) == nil {
		t.Fatal("missing sensor accepted")
	}
	truth.Required = truth.Required[:1]
	truth.Sources[0].Rows[1] = a
	if check(sample()) == nil {
		t.Fatal("duplicate truth accepted")
	}
}

func TestM3ExitRejectsReplayAsLive(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	digest := sha256.Sum256([]byte("protected fixture"))
	r := Receipt{Case: caseID, Mode: "live", TruthSHA256: hex.EncodeToString(digest[:]), Scope: "isolated-defender", Origin: "https://portal.invalid", IsolationAt: now.Add(-time.Minute), Expires: now.Add(time.Minute), Approval: "S1", Kind: "stimulus"}
	verify := func(r Receipt, mode string, valid bool) error {
		data, _ := json.Marshal(r)
		sig := ed25519.Sign(key, data)
		if !valid {
			sig[0] ^= 1
		}
		return Verify(mode, caseID, "https://portal.invalid", digest, data, sig, pub, now)
	}
	if err := verify(r, "live", true); err != nil {
		t.Fatal(err)
	}
	if Verify("live", caseID, r.Origin, digest, nil, nil, pub, now) == nil {
		t.Fatal("missing receipt")
	}
	if verify(r, "live", false) == nil {
		t.Fatal("invalid attestation")
	}
	for name, change := range map[string]func(*Receipt){
		"case":      func(r *Receipt) { r.Case = evidence },
		"replay":    func(r *Receipt) { r.Mode = "replay" },
		"synthetic": func(r *Receipt) { r.Mode = "synthetic" },
		"scope":     func(r *Receipt) { r.Scope = "" },
		"approval":  func(r *Receipt) { r.Approval = "" },
		"origin":    func(r *Receipt) { r.Origin = "https://other.invalid" },
		"stale":     func(r *Receipt) { r.IsolationAt = now.Add(-31 * time.Minute) },
		"future":    func(r *Receipt) { r.IsolationAt = now.Add(time.Second) },
		"expiry":    func(r *Receipt) { r.Expires = now },
		"digest":    func(r *Receipt) { r.TruthSHA256 = strings.Repeat("0", 64) },
		"detector":  func(r *Receipt) { r.Kind = "detector" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := r
			change(&bad)
			if verify(bad, "live", true) == nil {
				t.Fatal("accepted invalid live claim")
			}
		})
	}
}
