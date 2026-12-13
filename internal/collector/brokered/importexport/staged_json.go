package importexport

import (
	"bufio"
	"unicode/utf8"
)

// streamJSON recognizes the JSON grammar and UTF-8. A string, number or
// collection can span arbitrarily many chunks within the outer byte limit.
type streamJSON struct{ *bufio.Reader }

func (s streamJSON) next() byte {
	b, err := s.Peek(1)
	if err != nil {
		return 0
	}
	return b[0]
}

func (s streamJSON) take(want byte) bool {
	if s.next() != want {
		return false
	}
	_, err := s.ReadByte()
	return err == nil
}

func (s streamJSON) space() {
	for {
		switch s.next() {
		case ' ', '\t', '\r', '\n':
			_, _ = s.ReadByte()
		default:
			return
		}
	}
}

func (s streamJSON) value(depth int) bool {
	s.space()
	switch s.next() {
	case '[':
		return s.collection('[', ']', depth)
	case '{':
		return s.collection('{', '}', depth)
	case '"':
		return s.quoted()
	case 't':
		return s.literal("true")
	case 'f':
		return s.literal("false")
	case 'n':
		return s.literal("null")
	default:
		return s.number()
	}
}

func (s streamJSON) collection(open, close byte, depth int) bool {
	if depth >= 10000 || !s.take(open) {
		return false
	}
	s.space()
	if s.take(close) {
		return true
	}
	for {
		if open == '{' {
			if !s.quoted() {
				return false
			}
			s.space()
			if !s.take(':') {
				return false
			}
		}
		if !s.value(depth + 1) {
			return false
		}
		s.space()
		if s.take(close) {
			return true
		}
		if !s.take(',') {
			return false
		}
		s.space()
	}
}

func (s streamJSON) quoted() bool {
	if !s.take('"') {
		return false
	}
	for {
		r, width, err := s.ReadRune()
		if err != nil || r < 0x20 || r == utf8.RuneError && width == 1 {
			return false
		}
		switch r {
		case '"':
			return true
		case '\\':
			escape, err := s.ReadByte()
			if err != nil {
				return false
			}
			switch escape {
			case 'u':
				for range 4 {
					b, err := s.ReadByte()
					if err != nil || !hexDigit(b) {
						return false
					}
				}
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			default:
				return false
			}
		}
	}
}

func hexDigit(b byte) bool { return digit(b) || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F' }
func digit(b byte) bool    { return b >= '0' && b <= '9' }

func (s streamJSON) digits() bool {
	if !digit(s.next()) {
		return false
	}
	for digit(s.next()) {
		_, _ = s.ReadByte()
	}
	return true
}

func (s streamJSON) number() bool {
	s.take('-')
	if !s.take('0') && !s.digits() {
		return false
	}
	if s.take('.') && !s.digits() {
		return false
	}
	if s.take('e') || s.take('E') {
		if !s.take('+') {
			s.take('-')
		}
		return s.digits()
	}
	return true
}

func (s streamJSON) literal(word string) bool {
	for i := range len(word) {
		if !s.take(word[i]) {
			return false
		}
	}
	return true
}
