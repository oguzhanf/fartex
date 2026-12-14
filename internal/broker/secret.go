package broker

import (
	"bytes"
	"fmt"
	"io"
)

const redaction = "[redacted]"

// Secret holds credential material with a redacted representation. Copies of
// Secret share a buffer. The owner must call Destroy when it is finished.
type Secret struct {
	value *[]byte
}

// NewSecret copies material supplied by a credential administrator.
func NewSecret(value []byte) Secret { return takeSecret(bytes.Clone(value)) }

func takeSecret(value []byte) Secret { return Secret{value: &value} }

func (s Secret) bytes() []byte {
	if s.value == nil {
		return nil
	}
	return *s.value
}

// WithBytes borrows an in-memory buffer for synchronous use by a trusted
// dialer. The callback must not retain it or send it to diagnostics or callers.
func (s Secret) WithBytes(use func([]byte) error) error { return use(s.bytes()) }

// Destroy zeroes the bytes shared by all copies of the Secret.
func (s Secret) Destroy()                     { clear(s.bytes()) }
func (Secret) String() string                 { return redaction }
func (Secret) GoString() string               { return redaction }
func (Secret) MarshalJSON() ([]byte, error)   { return []byte(`"` + redaction + `"`), nil }
func (Secret) MarshalText() ([]byte, error)   { return []byte(redaction), nil }
func (Secret) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, redaction) }
