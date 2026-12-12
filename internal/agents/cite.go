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
	decoder.DisallowUnknownFields()
	var list []ledger.Citation
	if err := decoder.Decode(&list); err != nil {
		return bad(`The argument "citations" must be a list of objects with a "kind" and an "id".`)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return bad(`The argument "citations" must be a list of objects with a "kind" and an "id".`)
	}
	if len(list) == 0 {
		return bad("A note needs at least one citation. Cite the findings, occurrences, evidence or entities that it rests on.")
	}
	if len(list) > ledger.MaxNoteCitations {
		return bad(fmt.Sprintf("A note may cite at most %d items.", ledger.MaxNoteCitations))
	}
	for i := range list {
		c := &list[i]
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
