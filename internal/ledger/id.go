package ledger

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
)

// NewID returns a random (version 4) UUID in its text form.
func NewID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// crypto/rand does not fail on supported systems. An id that is not
		// random is worse than stopping.
		panic("ledger: no random source: " + err.Error())
	}
	raw[6] = raw[6]&0x0f | 0x40 // version 4
	raw[8] = raw[8]&0x3f | 0x80 // variant 10
	text := hex.EncodeToString(raw[:])
	return text[0:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:32]
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidID reports whether s is a lower-case UUID in its text form. Handlers
// check ids with it so that a bad id gives 404, not a database error.
func ValidID(s string) bool { return uuidPattern.MatchString(s) }
