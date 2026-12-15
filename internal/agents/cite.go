package agents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// parseCitations checks the shape of the citations of a note: how many there are,
// that each has a kind and an id, and that nothing else is in them. That each one
// names an item of the case is checked by the ledger, in the transaction that
// stores the note.
func parseCitations(raw json.RawMessage) ([]ledger.Citation, error) {
	bad := func(message string) ([]ledger.Citation, error) { return nil, ToolError{message} }
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var items []json.RawMessage
	if err := decoder.Decode(&items); err != nil {
		return bad(`The argument "citations" must be a list of objects with a "kind" and an "id".`)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return bad(`The argument "citations" must be a list of objects with a "kind" and an "id".`)
	}
	if len(items) == 0 {
		return bad("A note needs at least one citation. Cite the findings, occurrences, evidence or entities that it rests on.")
	}
	if len(items) > ledger.MaxNoteCitations {
		return bad(fmt.Sprintf("A note may cite at most %d items.", ledger.MaxNoteCitations))
	}
	// Use the same exact-key, duplicate-rejecting parser as tool calls.
	// Unmarshalling straight into Citation accepts both id and ID.
	shape := Tool{Name: "citation", Params: []param{{Name: "kind", Kind: pString, Required: true}, {Name: "id", Kind: pString, Required: true}}}
	list := make([]ledger.Citation, len(items))
	for i, item := range items {
		args, err := shape.Validate(item)
		if err != nil {
			return bad(`The argument "citations" must be a list of objects with a "kind" and an "id".`)
		}
		c := &list[i]
		c.Kind, c.ID = args.str("kind"), args.str("id")
		switch c.Kind {
		case ledger.CiteFinding, ledger.CiteOccurrence, ledger.CiteEvidence, ledger.CiteEntity:
		default:
			return bad(fmt.Sprintf("Citation %d: the kind must be finding, occurrence, evidence or entity.", i+1))
		}
		if c.ID == "" || len(c.ID) > 40 {
			return bad(fmt.Sprintf("Citation %d: the id is missing or too long.", i+1))
		}
		for _, r := range c.ID {
			if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r == '-') {
				return bad(fmt.Sprintf("Citation %d: the id must be an id as a tool gave it.", i+1))
			}
		}
	}
	return list, nil
}
