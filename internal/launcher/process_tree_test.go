package launcher

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPodmanComposeDeadlineKillsDescendantAndRollsBack(t *testing.T) {
	f := newInstallFixture(t)
	podmanOnly(f)
	before := f.imagesNow()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	connected := make(chan net.Conn, 1)
	go func() {
		conn, _ := listener.Accept()
		connected <- conn
	}()
	runner := &deadlinePodmanRunner{fakeEngine: f.engine, program: program, address: listener.Addr().String()}
	f.app.runner = runner
	startedAt := time.Now()
	if code := f.run("install", "--yes", "--no-open"); code != 1 {
		t.Errorf("install returned %d, want a startup failure", code)
	}
	if elapsed := time.Since(startedAt); !runner.deadlineExpired || elapsed >= 6*time.Second {
		t.Errorf("install returned in %s, Compose deadline expired=%t, want deadline failure and rollback within 6s", elapsed, runner.deadlineExpired)
	}
	if !strings.Contains(f.out.String(), "Everything was undone") || f.engine.count("rm", "-f", "-v", "c-ledger") == 0 {
		t.Error("install did not report a completed rollback of the partially created stack")
	}
	f.assertClean(t, before)
	select {
	case conn := <-connected:
		if conn == nil {
			t.Fatal("could not accept the Compose descendant's connection")
		}
		defer conn.Close()
		if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		// TerminateJobObject may reset the socket instead of sending EOF.
		const wsaConnectionReset = syscall.Errno(10054)
		if _, err := conn.Read(b[:]); !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) && !errors.Is(err, wsaConnectionReset) {
			t.Errorf("the Compose descendant still owns its TCP connection: %v", err)
		}
	case <-time.After(time.Second):
		t.Error("the Compose descendant did not start before the deadline")
	}
}

type deadlinePodmanRunner struct {
	*fakeEngine
	program, address string
	deadlineExpired  bool
}

func (r *deadlinePodmanRunner) Run(ctx context.Context, name string, args ...string) (string, string, int, error) {
	stdout, stderr, code, err := r.fakeEngine.Run(ctx, name, args...)
	if !strings.EqualFold(strings.TrimSuffix(filepath.Base(name), ".exe"), "podman") || composeAction(args) != "up" || err != nil {
		return stdout, stderr, code, err
	}
	// The fake engine has already created resources. Only the Compose process
	// is real, so a deadline leaves the installer work to roll back.
	startup, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	stdout, stderr, code, err = (ExecRunner{}).Run(startup, r.program, "-test.run=^TestComposePipeProcess$", "--", "compose", r.address)
	r.deadlineExpired = errors.Is(startup.Err(), context.DeadlineExceeded)
	return stdout, stderr, code, err
}

func TestComposePipeProcess(t *testing.T) {
	if len(os.Args) != 5 || os.Args[2] != "--" {
		return
	}
	address := os.Args[4]
	switch os.Args[3] {
	case "compose":
		child := exec.Command(os.Args[0], "-test.run=^TestComposePipeProcess$", "--", "descendant", address)
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Run(); err != nil {
			t.Fatal(err)
		}
	case "descendant":
		conn, err := net.DialTimeout("tcp4", address, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		// Keep Compose's output pipes open even when only its leader is killed.
		// The finite timeout guarantees cleanup when the broken code is tested.
		if err := conn.SetReadDeadline(time.Now().Add(7 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		_, _ = conn.Read(b[:])
	}
}
