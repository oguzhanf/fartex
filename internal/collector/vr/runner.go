package vr

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"time"
)

// Runner starts the velociraptor program with an argument list and streams its
// standard output to stdout. It returns the program's (limited) standard error.
// It never uses a shell.
type Runner interface {
	Run(ctx context.Context, args []string, stdout io.Writer) (stderr string, err error)
}

// RunnerFunc makes a Runner from a function.
type RunnerFunc func(ctx context.Context, args []string, stdout io.Writer) (string, error)

func (f RunnerFunc) Run(ctx context.Context, args []string, stdout io.Writer) (string, error) {
	return f(ctx, args, stdout)
}

// ExecRunner runs the real program. The child gets a small environment of its
// own: it must not see the database password or any other variable of the
// collector.
type ExecRunner struct {
	Binary string
}

const stderrLimit = 16 << 10

func (r ExecRunner) Run(ctx context.Context, args []string, stdout io.Writer) (string, error) {
	cmd := exec.CommandContext(ctx, r.Binary, args...)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "TMPDIR=/tmp"}
	cmd.Stdout = stdout
	stderr := &limitedBuffer{limit: stderrLimit}
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	return stderr.String(), err
}

// limitedBuffer keeps the first limit bytes and drops the rest.
type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }
