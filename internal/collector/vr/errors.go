package vr

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

// Kind says what went wrong with a Velociraptor call. It is what the collector
// decides on: wait and retry (unreachable, timeout), stop (permission, invalid),
// or fail one file (truncated, protocol).
type Kind int

const (
	KindFailed      Kind = iota // the program ran and reported an error
	KindUnreachable             // the server could not be reached
	KindPermission              // the server refused the identity
	KindTimeout                 // the call took longer than its limit
	KindProtocol                // the answer was not what the query promises
	KindTruncated               // fewer bytes arrived than were asked for
	KindInvalid                 // an argument was refused before any call
	KindNotFound                // the call worked and found nothing
	KindRefused                 // the server accepted the call but did nothing
)

// Error is the one error type of the package. Its text names the operation and
// a scrubbed first line of the server's message. It never holds key material and
// never repeats rows of an answer.
type Error struct {
	Kind   Kind
	Op     string
	Detail string
	Err    error
}

func (e *Error) Error() string {
	text := "velociraptor " + e.Op
	switch e.Kind {
	case KindUnreachable:
		text += ": the server could not be reached"
	case KindPermission:
		text += ": the server refused this identity"
	case KindTimeout:
		text += ": the call timed out"
	case KindProtocol:
		text += ": the answer was not in the expected form"
	case KindTruncated:
		text += ": fewer bytes arrived than were asked for"
	case KindInvalid:
		text += ": an argument is not valid"
	case KindNotFound:
		text += ": nothing was found"
	case KindRefused:
		text += ": the server did not do what was asked"
	default:
		text += ": the call failed"
	}
	if e.Detail != "" {
		text += " (" + e.Detail + ")"
	}
	return text
}

func (e *Error) Unwrap() error { return e.Err }

// Is lets errors.Is(err, ErrUnreachable) match by kind.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Op == "" && t.Kind == e.Kind
}

var (
	ErrFailed      = &Error{Kind: KindFailed}
	ErrUnreachable = &Error{Kind: KindUnreachable}
	ErrPermission  = &Error{Kind: KindPermission}
	ErrTimeout     = &Error{Kind: KindTimeout}
	ErrProtocol    = &Error{Kind: KindProtocol}
	ErrTruncated   = &Error{Kind: KindTruncated}
	ErrInvalid     = &Error{Kind: KindInvalid}
	ErrNotFound    = &Error{Kind: KindNotFound}
	ErrRefused     = &Error{Kind: KindRefused}
)

var longBlob = regexp.MustCompile(`[A-Za-z0-9+/=_-]{40,}`)

// scrub keeps the first useful line of a message from the program. Lines that
// look like key material are dropped, long encoded runs are cut, control
// characters are removed and the length is limited.
func scrub(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		upper := strings.ToUpper(line)
		if line == "" || strings.Contains(upper, "PRIVATE KEY") || strings.Contains(upper, "BEGIN ") ||
			strings.Contains(upper, "END ") && strings.Contains(upper, "-----") {
			continue
		}
		line = longBlob.ReplaceAllString(line, "[removed]")
		line = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return ' '
			}
			return r
		}, line)
		if len(line) > 240 {
			line = line[:240]
		}
		return line
	}
	return ""
}

// classify turns a failed run into an *Error.
func classify(op string, ctx context.Context, stderr string, err error) error {
	if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Kind: KindTimeout, Op: op, Err: ctx.Err()}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	lower := strings.ToLower(stderr)
	kind := KindFailed
	switch {
	case strings.Contains(lower, "permissiondenied") || strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "user not found") || strings.Contains(lower, "unauthenticated"):
		kind = KindPermission
	case strings.Contains(lower, "connection refused") || strings.Contains(lower, "code = unavailable") ||
		strings.Contains(lower, "no such host") || strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "connection reset") || strings.Contains(lower, "deadline exceeded") ||
		strings.Contains(lower, "transport is closing") || strings.Contains(lower, "no route to host"):
		kind = KindUnreachable
	}
	return &Error{Kind: kind, Op: op, Detail: scrub(stderr), Err: err}
}

// CommandError turns a failed run of the program into an *Error with a scrubbed
// message. Callers outside this package use it for the setup commands (config,
// acl), so no key material reaches a log.
func CommandError(op, stderr string, err error) error {
	return classify(op, context.Background(), stderr, err)
}
