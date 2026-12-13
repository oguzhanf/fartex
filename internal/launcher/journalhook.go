//go:build !fartextest

package launcher

// journalAfterHook is nil in a normal build. A binary built with the
// fartextest tag can stop itself after a chosen journal record.
var journalAfterHook func(seq int, event string)
