package evidence_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/evidence"
)

const (
	evidenceID = "11111111-1111-4111-8111-111111111111"
	caseID     = "33333333-3333-4333-8333-333333333333"
)

// buildChain makes a chain of n entries for content with hash sha. The first
// entry is a received entry that carries the facts of the evidence row.
func buildChain(t *testing.T, hash, forCase string, n int) []evidence.Entry {
	t.Helper()
	at := time.Date(2026, 12, 12, 8, 0, 0, 123456000, time.UTC)
	prev := hash
	var entries []evidence.Entry
	actions := []string{"received", "read", "verified", "read", "duplicate_add", "read"}
	for i := 0; i < n; i++ {
		var detail any = map[string]any{"n": i, "name": "<b>x</b>\n"}
		if i == 0 {
			detail = map[string]any{"sha256": hash, "size_bytes": 7, "kind": "file", "original_name": "a.bin"}
		}
		entry, err := evidence.NewEntry(prev, forCase, evidenceID, at.Add(time.Duration(i)*time.Minute), "operator", actions[i%len(actions)], detail)
		if err != nil {
			t.Fatal(err)
		}
		entry.ID = int64(i + 1)
		entries = append(entries, entry)
		prev = entry.EntryHash
	}
	return entries
}

func clone(entries []evidence.Entry) []evidence.Entry {
	out := make([]evidence.Entry, len(entries))
	for i, e := range entries {
		e.Detail = append(json.RawMessage(nil), e.Detail...)
		out[i] = e
	}
	return out
}

func TestCustodyChainDetectsEditAndDelete(t *testing.T) {
	hash := sha([]byte("content"))
	chain := buildChain(t, hash, caseID, 5)
	if !evidence.Verify(hash, caseID, chain) {
		t.Fatal("an untouched chain must verify")
	}
	if chain[0].PrevHash != hash {
		t.Fatal("the first entry must start from the evidence hash")
	}

	t.Run("edit any field of any entry", func(t *testing.T) {
		for i := range chain {
			edits := map[string]func(e *evidence.Entry){
				"actor":      func(e *evidence.Entry) { e.Actor = "someone else" },
				"action":     func(e *evidence.Entry) { e.Action = "exported" },
				"at":         func(e *evidence.Entry) { e.At = e.At.Add(time.Second) },
				"detail":     func(e *evidence.Entry) { e.Detail = json.RawMessage(`{"n":99}`) },
				"evidenceid": func(e *evidence.Entry) { e.EvidenceID = "22222222-2222-4222-8222-222222222222" },
				"prev_hash":  func(e *evidence.Entry) { e.PrevHash = strings.Repeat("0", 64) },
				"entry_hash": func(e *evidence.Entry) { e.EntryHash = strings.Repeat("0", 64) },
			}
			for field, edit := range edits {
				edited := clone(chain)
				edit(&edited[i])
				if evidence.Verify(hash, caseID, edited) {
					t.Errorf("an edit of %s in entry %d was not detected", field, i)
				}
			}
		}
	})

	t.Run("edit that recomputes its own hash", func(t *testing.T) {
		// An attacker who fixes the hash of the edited entry still breaks the
		// next entry, which holds the old hash. Only the last entry has no
		// next entry; the ledger checks the last hash against the audit log.
		edited := clone(chain)
		edited[1].Actor = "someone else"
		edited[1].CaseID = caseID
		recomputed, err := evidence.HashEntry(edited[1])
		if err != nil {
			t.Fatal(err)
		}
		edited[1].EntryHash = recomputed
		if evidence.Verify(hash, caseID, edited) {
			t.Error("a recomputed middle entry was not detected")
		}
	})

	t.Run("delete first, middle", func(t *testing.T) {
		for _, i := range []int{0, 1, 2, 3} {
			deleted := append(clone(chain)[:i], clone(chain)[i+1:]...)
			if evidence.Verify(hash, caseID, deleted) {
				t.Errorf("deleting entry %d was not detected", i)
			}
		}
	})

	t.Run("reorder", func(t *testing.T) {
		swapped := clone(chain)
		swapped[1], swapped[2] = swapped[2], swapped[1]
		if evidence.Verify(hash, caseID, swapped) {
			t.Error("reordering was not detected")
		}
	})

	t.Run("wrong evidence hash and empty chain", func(t *testing.T) {
		if evidence.Verify(sha([]byte("other")), caseID, chain) {
			t.Error("a chain that does not start at the evidence hash must fail")
		}
		if evidence.Verify(hash, caseID, nil) {
			t.Error("an empty chain must fail: every evidence item has a received entry")
		}
	})
}

// TestCustodyHashIncludesCaseID: the case id is part of the hashed payload, so a
// chain cannot be moved to another case, and an edit of the case id shows.
func TestCustodyHashIncludesCaseID(t *testing.T) {
	hash := sha([]byte("content"))
	chain := buildChain(t, hash, caseID, 3)
	if evidence.Verify(hash, "44444444-4444-4444-8444-444444444444", chain) {
		t.Fatal("a chain verified against another case id")
	}
	if evidence.Verify(hash, "", chain) {
		t.Fatal("a chain verified with no case id; only legacy chains verify that way")
	}
	if evidence.VerifyLegacy(hash, chain) {
		t.Fatal("a chain with a case id verified under the legacy rules")
	}
	// The same entry for another case has another hash.
	other := buildChain(t, hash, "44444444-4444-4444-8444-444444444444", 1)
	if other[0].EntryHash == chain[0].EntryHash {
		t.Fatal("the entry hash does not depend on the case id")
	}
}

// TestLegacyChainVerifiesUnderLegacyRules: chains written before the case id
// joined the payload still verify, by their own rules, and only by them.
func TestLegacyChainVerifiesUnderLegacyRules(t *testing.T) {
	hash := sha([]byte("content"))
	legacy := buildChain(t, hash, "", 4)
	if !evidence.VerifyLegacy(hash, legacy) {
		t.Fatal("an untouched legacy chain must verify as legacy")
	}
	if evidence.Verify(hash, caseID, legacy) {
		t.Fatal("a legacy chain must not verify as a current chain")
	}
	legacy[2].Actor = "someone else"
	if evidence.VerifyLegacy(hash, legacy) {
		t.Fatal("an edit of a legacy chain was not detected")
	}
}

func TestEntryHashSurvivesJSONNormalisation(t *testing.T) {
	// PostgreSQL jsonb changes key order and spacing. The hash must not depend on them.
	hash := sha([]byte("content"))
	at := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	a, err := evidence.NewEntry(hash, caseID, evidenceID, at, "operator", "read", map[string]any{"a": 1, "b": "two"})
	if err != nil {
		t.Fatal(err)
	}
	b := a
	b.Detail = json.RawMessage(`{ "b" : "two",   "a" : 1 }`)
	got, err := evidence.HashEntry(b)
	if err != nil || got != a.EntryHash {
		t.Fatalf("hash of a reordered detail = %s, want %s (%v)", got, a.EntryHash, err)
	}
}

func TestCheckReceivedComparesEvidenceFacts(t *testing.T) {
	hash := sha([]byte("content"))
	facts := evidence.Facts{SHA256: hash, SizeBytes: 7, Kind: "file", OriginalName: "a.bin"}
	chain := buildChain(t, hash, caseID, 2)
	if !evidence.CheckReceived(chain, facts, false) {
		t.Fatal("matching facts were refused")
	}
	for name, edited := range map[string]evidence.Facts{
		"sha256":        {SHA256: sha([]byte("x")), SizeBytes: 7, Kind: "file", OriginalName: "a.bin"},
		"size_bytes":    {SHA256: hash, SizeBytes: 8, Kind: "file", OriginalName: "a.bin"},
		"kind":          {SHA256: hash, SizeBytes: 7, Kind: "disk-image", OriginalName: "a.bin"},
		"original_name": {SHA256: hash, SizeBytes: 7, Kind: "file", OriginalName: "b.bin"},
	} {
		if evidence.CheckReceived(chain, edited, false) {
			t.Errorf("a different %s was accepted", name)
		}
	}
	if evidence.CheckReceived(nil, facts, false) {
		t.Error("no entries were accepted")
	}
	notReceived := clone(chain)
	notReceived[0].Action = "read"
	if evidence.CheckReceived(notReceived, facts, false) {
		t.Error("a first entry that is not received was accepted")
	}

	// A legacy received entry has no sha256; it is compared by the facts it has.
	legacy := []evidence.Entry{{Action: "received", Detail: json.RawMessage(`{"original_name":"a.bin","size_bytes":7,"kind":"file"}`)}}
	if !evidence.CheckReceived(legacy, facts, true) {
		t.Error("a matching legacy received entry was refused")
	}
	facts.OriginalName = "b.bin"
	if evidence.CheckReceived(legacy, facts, true) {
		t.Error("a legacy received entry with another name was accepted")
	}
	// A current received entry that lacks a fact is refused.
	missing := clone(chain)
	missing[0].Detail = json.RawMessage(`{"original_name":"a.bin","size_bytes":7,"kind":"file"}`)
	if evidence.CheckReceived(missing, evidence.Facts{SHA256: hash, SizeBytes: 7, Kind: "file", OriginalName: "a.bin"}, false) {
		t.Error("a current received entry without sha256 was accepted")
	}
}
