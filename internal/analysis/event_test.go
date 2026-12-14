package analysis

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestM3EventIdentity(t *testing.T) {
	ref := RawRef{
		CaseID: "case-a", EvidenceID: "evidence-a", SHA256: strings.Repeat("a", 64),
		Format: "evtx", Locator: "record:Synthetic/Operational#18446744073709551615", Size: 4096,
	}
	t.Run("retry and remap preserve identity", func(t *testing.T) {
		original := Event{Ref: ref, ParserVersion: "p1", SchemaVersion: "s1", MappingVersion: "m1"}
		if err := original.Ref.Validate(); err != nil {
			t.Fatal(err)
		}
		original.ID = EventID(original.Ref)
		if len(original.ID) != 64 {
			t.Fatalf("event ID has %d characters, want 64", len(original.ID))
		}
		retry := original
		remap := Event{Ref: ref, ParserVersion: "p2", SchemaVersion: "s2", MappingVersion: "m2"}
		remap.Ref.Format = "evtx-revision"
		if EventID(retry.Ref) != original.ID || EventID(remap.Ref) != original.ID {
			t.Fatal("retry or remap changed the custody identity")
		}
	})
	t.Run("custody and locator separate identity", func(t *testing.T) {
		id := EventID(ref)
		for name, change := range map[string]func(*RawRef){
			"case":     func(r *RawRef) { r.CaseID = "case-b" },
			"evidence": func(r *RawRef) { r.EvidenceID = "evidence-b" },
			"digest":   func(r *RawRef) { r.SHA256 = strings.Repeat("b", 64) },
			"channel":  func(r *RawRef) { r.Locator = "record:Other/Operational#18446744073709551615" },
			"ordinal":  func(r *RawRef) { r.Locator = "record:Synthetic/Operational#18446744073709551614" },
		} {
			other := ref
			change(&other)
			if got := EventID(other); got == "" || got == id {
				t.Errorf("%s did not produce a distinct identity: %q", name, got)
			}
		}
		a, b := ref, ref
		a.CaseID, a.EvidenceID = "ab", "c"
		b.CaseID, b.EvidenceID = "a", "bc"
		if EventID(a) == EventID(b) {
			t.Error("identity encoding collapsed distinct field boundaries")
		}
	})
	t.Run("invalid or ambiguous locators are rejected", func(t *testing.T) {
		badLocators := []string{
			"", "Synthetic/Operational", "record:#1", "record:/root#1",
			"record:a//b#1", "record:a/../b#1", "record:a/./b#1", "record:a\\b#1",
			"record:a#1#2", "record:a#01", "record:a#+1", "record:a#-1",
			"record:a#18446744073709551616", "record:%61#1", "record:a%2Fb#1",
			"record:a%00b#1", "record:a%5Cb#1", "record:\xff#1",
			"offset:4096", "offset:synthetic.jsonl#-1", "offset:C:/member#0", "offset:C:member#0",
		}
		for _, locator := range badLocators {
			current := ref
			current.Locator = locator
			if err := current.Validate(); err == nil {
				t.Errorf("validation accepted invalid locator %q", locator)
			}
			if id := EventID(current); id != "" {
				t.Errorf("invalid locator %q acquired identity %q", locator, id)
			}
		}
	})
	t.Run("exact object and structured locations are representable", func(t *testing.T) {
		for _, locator := range []string{"offset:0", "offset:4095", "offset:bundle/member%23a.jsonl#5000", "record:records/member.json#0"} {
			current := ref
			current.Locator = locator
			if err := current.Validate(); err != nil || EventID(current) == "" {
				t.Errorf("valid locator %q failed validation: %v", locator, err)
			}
		}
	})
	t.Run("OCSF projection accepts only bounded JSON objects", func(t *testing.T) {
		for _, raw := range []json.RawMessage{nil, []byte("{}"), []byte("{\"text\":\"" + strings.Repeat("a", MaxOCSFBytes-len("{\"text\":\"\"}")) + "\"}")} {
			if err := (Event{Ref: ref, ID: EventID(ref), OCSF: raw}).Validate(); err != nil {
				t.Errorf("valid %d-byte projection failed validation: %v", len(raw), err)
			}
		}
		for _, raw := range []json.RawMessage{{}, []byte("null"), []byte("[]"), []byte("{"), []byte("{\"text\":\"" + strings.Repeat("a", MaxOCSFBytes) + "\"}")} {
			if err := (Event{Ref: ref, ID: EventID(ref), OCSF: raw}).Validate(); err == nil {
				t.Errorf("invalid %d-byte projection passed validation", len(raw))
			}
		}
		if err := (Event{Ref: ref, ID: "incorrect", OCSF: json.RawMessage("{}")}).Validate(); err == nil {
			t.Error("event ID unrelated to custody reference passed validation")
		}
	})
	t.Run("envelope-only event survives JSON roundtrip", func(t *testing.T) {
		original := Event{Ref: ref, ID: EventID(ref)}
		encoded, err := json.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		var restored Event
		if err := json.Unmarshal(encoded, &restored); err != nil {
			t.Fatal(err)
		}
		if err := restored.Validate(); err != nil {
			t.Fatalf("envelope-only event failed validation after JSON roundtrip: %v", err)
		}
	})
}
