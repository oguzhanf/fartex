package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/reach"
	protocol "golang.org/x/crypto/ssh"
)

const (
	sshFixtureUser     = "collector"
	sshFixtureIdentity = "linux\nbrokered:linux-ssh\n1\nfxm2-linux-fixture-v1\n"
	sshFixtureWindow   = "1767225600000000\n1767229200000000\n"
	sshFixtureJournal  = sshFixtureWindow + "sshd.service,systemd-logind.service\n"
)

type sshFixtureExit struct {
	kind    string
	payload []byte
}

func exitStatus(code uint32) sshFixtureExit {
	return sshFixtureExit{"exit-status", protocol.Marshal(struct{ Code uint32 }{code})}
}

type sshFixtureExchange struct {
	command, stdin string
	header, body   string
	stderr         string
	exits          []sshFixtureExit
	releaseBody    <-chan struct{}
	probeChannels  bool
}

func sshExchange(command, stdin, body string, sample, earliest int64) sshFixtureExchange {
	return sshFixtureExchange{
		command: command,
		stdin:   stdin,
		header:  fmt.Sprintf("FARTEX-SSH-1 ok %d %d %d\n", len(body), sample, earliest),
		body:    body,
		exits:   []sshFixtureExit{exitStatus(0)},
	}
}

func sshIdentity(body string) sshFixtureExchange {
	return sshExchange("identify", "", body, 0, 0)
}

func sshTestSigner(t *testing.T) protocol.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate synthetic SSH fixture key")
	}
	signer, err := protocol.NewSignerFromKey(key)
	if err != nil {
		t.Fatal("load synthetic SSH fixture signer")
	}
	return signer
}

type sshFixture struct {
	scope       reach.Scope
	signer      protocol.Signer
	authOffers  atomic.Int32
	authTraffic atomic.Int32
	handshake   chan struct{}
}

func startSSHFixture(t *testing.T, host, pin protocol.Signer, exchanges ...sshFixtureExchange) *sshFixture {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for loopback SSH fixture: %v", err)
	}
	scope := fixtureScope(false)
	scope.Target.Destination = listener.Addr().String()
	scope.Target.Peer = protocol.FingerprintSHA256(pin.PublicKey())
	scope.Limits.Deadline = 10 * time.Second
	f := &sshFixture{scope: scope, signer: sshTestSigner(t), handshake: make(chan struct{})}
	config := &protocol.ServerConfig{
		PublicKeyCallback: func(conn protocol.ConnMetadata, key protocol.PublicKey) (*protocol.Permissions, error) {
			f.authOffers.Add(1)
			if conn.User() != sshFixtureUser || protocol.FingerprintSHA256(key) != protocol.FingerprintSHA256(f.signer.PublicKey()) {
				return nil, errors.New("unexpected fixture principal or key")
			}
			return nil, nil
		},
		AuthLogCallback: func(_ protocol.ConnMetadata, method string, _ error) {
			f.authTraffic.Add(1)
			if method != "publickey" && method != "none" {
				t.Errorf("unexpected client authentication method %q", method)
			}
		},
	}
	config.AddHostKey(host)
	done := make(chan struct{})
	go func() {
		defer close(done)
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		if err := raw.SetDeadline(time.Now().Add(scope.Limits.Deadline)); err != nil {
			t.Error("set SSH fixture deadline")
			close(f.handshake)
			return
		}
		conn, channels, requests, err := protocol.NewServerConn(raw, config)
		close(f.handshake)
		if err != nil {
			if len(exchanges) != 0 {
				t.Error("pinned fixture handshake failed")
			}
			return
		}
		defer conn.Close()
		var pending sync.WaitGroup
		pending.Go(func() {
			for req := range requests {
				t.Errorf("unexpected client global request %q", req.Type)
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
			}
		})
		index := 0
		for channel := range channels {
			if channel.ChannelType() != "session" || len(channel.ExtraData()) != 0 || index >= len(exchanges) {
				t.Errorf("unexpected client channel %q or extra session", channel.ChannelType())
				_ = channel.Reject(protocol.Prohibited, "fixture expects one session per operation")
				continue
			}
			serveSSHExchange(t, conn, channel, exchanges[index], &pending)
			index++
		}
		pending.Wait()
		if index != len(exchanges) {
			t.Errorf("received %d of %d expected SSH sessions", index, len(exchanges))
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return f
}

func serveSSHExchange(t *testing.T, conn *protocol.ServerConn, incoming protocol.NewChannel, ex sshFixtureExchange, pending *sync.WaitGroup) {
	channel, requests, err := incoming.Accept()
	if err != nil {
		t.Error("accept fixture session")
		return
	}
	defer channel.Close()
	req, ok := <-requests
	var payload struct{ Command string }
	if !ok || req.Type != "exec" || !req.WantReply || protocol.Unmarshal(req.Payload, &payload) != nil || payload.Command != ex.command {
		t.Errorf("expected exactly one fixed exec request for %q", ex.command)
		if ok && req.WantReply {
			_ = req.Reply(false, nil)
		}
		return
	}
	if err := req.Reply(true, nil); err != nil {
		t.Error("accept fixed fixture operation")
		return
	}
	pending.Go(func() {
		for req := range requests {
			t.Errorf("unexpected client session request %q", req.Type)
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	})
	input, err := io.ReadAll(io.LimitReader(channel, 130))
	if err != nil || string(input) != ex.stdin {
		t.Errorf("unexpected stdin frame for %q", ex.command)
		return
	}
	if ex.probeChannels {
		assertServerChannelsRefused(t, conn)
	}
	if _, err := io.WriteString(channel, ex.header); err != nil {
		t.Error("write fixture response header")
		return
	}
	if ex.releaseBody != nil {
		select {
		case <-ex.releaseBody:
		case <-t.Context().Done():
			return
		}
	}
	if ex.body != "" {
		if _, err := io.WriteString(channel, ex.body); err != nil {
			t.Error("write fixture native bytes")
			return
		}
	}
	for _, exit := range ex.exits {
		if _, err := channel.SendRequest(exit.kind, false, exit.payload); err != nil && !errors.Is(err, io.EOF) {
			t.Error("write fixture exit request")
			return
		}
	}
	if ex.stderr != "" {
		if _, err := io.WriteString(channel.Stderr(), ex.stderr); err != nil {
			t.Error("write fixture stderr")
		}
	}
}

func assertServerChannelsRefused(t *testing.T, conn *protocol.ServerConn) {
	for _, ch := range []struct {
		kind    string
		payload []byte
	}{
		{"forwarded-tcpip", protocol.Marshal(struct {
			Address string
			Port    uint32
			Origin  string
			From    uint32
		}{"127.0.0.1", 2222, "127.0.0.1", 3333})},
		{"forwarded-streamlocal@openssh.com", protocol.Marshal(struct{ Path, Reserved string }{"/fixture.sock", ""})},
		{"auth-agent@openssh.com", nil},
		{"x11", protocol.Marshal(struct {
			Origin string
			From   uint32
		}{"127.0.0.1", 3333})},
	} {
		opened, _, err := conn.OpenChannel(ch.kind, ch.payload)
		if opened != nil {
			_ = opened.Close()
		}
		var rejected *protocol.OpenChannelError
		if !errors.As(err, &rejected) || rejected.Reason != protocol.Prohibited {
			t.Errorf("server-originated %q channel did not receive an explicit prohibition", ch.kind)
		}
	}
}

func (f *sshFixture) open(t *testing.T) Connection {
	t.Helper()
	conn, err := OpenLinux(t.Context(), f.scope, sshFixtureUser, f.signer)
	if err != nil {
		t.Fatal("open pinned SSH fixture")
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error("close pinned SSH fixture")
		}
	})
	if f.authOffers.Load() == 0 || conn.Source() != f.scope.Target.Source || !conn.Matches(f.scope) {
		t.Fatal("connection lacked client authentication or the expected scope binding")
	}
	return conn
}

func assertTransportDenial(t *testing.T, conn Connection, err error) {
	t.Helper()
	if conn != nil {
		_ = conn.Close()
	}
	if conn != nil || !errors.Is(err, reach.ErrNoSession) || !errors.Is(err, reach.ErrDenied) ||
		errors.Is(err, errProtocol) || strings.Contains(err.Error(), hostile) {
		t.Fatal("expected a safe denial without an SSH capability")
	}
}

func assertTransportOutage(t *testing.T, conn Connection, err error) {
	t.Helper()
	if conn != nil {
		_ = conn.Close()
	}
	if conn != nil || !errors.Is(err, reach.ErrNoSession) || !errors.Is(err, errProtocol) ||
		errors.Is(err, reach.ErrDenied) || strings.Contains(err.Error(), hostile) {
		t.Fatal("expected a fixed protocol error without an SSH capability")
	}
}

func TestM2EndpointSSHTransport(t *testing.T) {
	t.Run("host_pin", func(t *testing.T) {
		original, replacement := sshTestSigner(t), sshTestSigner(t)
		t.Run("valid", func(t *testing.T) {
			startSSHFixture(t, original, original, sshIdentity(sshFixtureIdentity)).open(t)
		})
		for _, tc := range []struct {
			name      string
			host, pin protocol.Signer
		}{
			{"changed", replacement, original},
			{"unknown", original, replacement},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := startSSHFixture(t, tc.host, tc.pin)
				conn, err := OpenLinux(t.Context(), f.scope, sshFixtureUser, f.signer)
				assertTransportDenial(t, conn, err)
				select {
				case <-f.handshake:
				case <-time.After(f.scope.Limits.Deadline):
					t.Fatal("fixture did not receive a handshake")
				}
				if f.authOffers.Load() != 0 || f.authTraffic.Load() != 0 {
					t.Fatal("client sent authentication traffic before validating the host pin")
				}
			})
		}
	})
	t.Run("dropped_handshake", func(t *testing.T) {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal("listen for dropped loopback SSH handshake")
		}
		dropped := make(chan error, 1)
		go func() {
			raw, err := listener.Accept()
			if err == nil {
				err = raw.Close()
			}
			dropped <- err
		}()
		t.Cleanup(func() {
			_ = listener.Close()
			if err := <-dropped; err != nil {
				t.Error("fixture did not drop an accepted connection")
			}
		})
		scope := fixtureScope(false)
		scope.Limits.Deadline = 10 * time.Second
		scope.Target.Destination = listener.Addr().String()
		scope.Target.Peer = protocol.FingerprintSHA256(sshTestSigner(t).PublicKey())
		conn, err := OpenLinux(t.Context(), scope, sshFixtureUser, sshTestSigner(t))
		assertTransportOutage(t, conn, err)
	})
	t.Run("denied_authentication", func(t *testing.T) {
		host := sshTestSigner(t)
		f := startSSHFixture(t, host, host)
		conn, err := OpenLinux(t.Context(), f.scope, sshFixtureUser, sshTestSigner(t))
		assertTransportDenial(t, conn, err)
		if f.authOffers.Load() == 0 {
			t.Fatal("fixture did not reject the client key")
		}
	})
	t.Run("logical_identity", func(t *testing.T) {
		for _, tc := range []struct {
			name, identity string
		}{
			{"wrong_source", "linux\nbrokered:linux-ssh\n1\nfxm2-linux-fixture-v2\n"},
			{"wrong_os", "other\nbrokered:linux-ssh\n1\nfxm2-linux-fixture-v1\n"},
			{"wrong_profile", "linux\nbrokered:other-ssh\n1\nfxm2-linux-fixture-v1\n"},
			{"wrong_revision", "linux\nbrokered:linux-ssh\n2\nfxm2-linux-fixture-v1\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				host := sshTestSigner(t)
				f := startSSHFixture(t, host, host, sshIdentity(tc.identity))
				conn, err := OpenLinux(t.Context(), f.scope, sshFixtureUser, f.signer)
				assertTransportDenial(t, conn, err)
				if f.authOffers.Load() == 0 {
					t.Fatal("fixture did not reach authenticated identity verification")
				}
			})
		}
		t.Run("failed_query", func(t *testing.T) {
			host := sshTestSigner(t)
			identity := sshIdentity("")
			identity.header = "FARTEX-SSH-1 failed 0 0 0\n"
			identity.stderr = hostile
			f := startSSHFixture(t, host, host, identity)
			conn, err := OpenLinux(t.Context(), f.scope, sshFixtureUser, f.signer)
			assertTransportOutage(t, conn, err)
		})
		t.Run("truncated_reply", func(t *testing.T) {
			host := sshTestSigner(t)
			identity := sshIdentity(sshFixtureIdentity)
			identity.body = identity.body[:len(identity.body)-1]
			f := startSSHFixture(t, host, host, identity)
			conn, err := OpenLinux(t.Context(), f.scope, sshFixtureUser, f.signer)
			assertTransportOutage(t, conn, err)
		})
	})
	t.Run("no_forwarding", func(t *testing.T) {
		host := sshTestSigner(t)
		identify := sshIdentity(sshFixtureIdentity)
		identify.probeChannels = true
		f := startSSHFixture(t, host, host, identify,
			sshExchange("journal", sshFixtureJournal, "journal bytes\n", 0, fixtureStart.UnixMicro()),
			sshExchange("audit", sshFixtureWindow+"\n", "audit bytes\n", 0, fixtureStart.UnixMicro()),
			sshExchange("state", sshFixtureWindow+"\n", "state bytes\n", fixtureStart.Add(time.Minute).UnixMicro(), 0))
		sink := &fixtureSink{}
		if err := Linux().Collect(t.Context(), f.open(t), f.scope, sink); err != nil || len(sink.items) != 3 {
			t.Fatal("fixed exec-only collection did not capture all three verified operations")
		}
		assertVerifiedSSHCheckpoint(t, sink, f.scope)
	})
	t.Run("approved_scope", func(t *testing.T) {
		host := sshTestSigner(t)
		f := startSSHFixture(t, host, host, sshIdentity(sshFixtureIdentity))
		conn := f.open(t)
		for _, mutated := range []struct {
			name   string
			mutate func(*reach.Scope)
		}{
			{"target_revision", func(s *reach.Scope) { s.Target.Revision++ }},
			{"case", func(s *reach.Scope) { s.CaseID = "different-case" }},
			{"window", func(s *reach.Scope) { s.WindowEnd = s.WindowEnd.Add(time.Microsecond) }},
		} {
			t.Run(mutated.name, func(t *testing.T) {
				scope := f.scope
				mutated.mutate(&scope)
				assertDeniedBeforeRead(t, Linux(), conn, scope)
			})
		}
		for _, req := range []Request{
			{Operation: Audit, Window: Window{f.scope.WindowStart, f.scope.WindowEnd.Add(-time.Microsecond)}},
			{Operation: "audit extra", Window: Window{f.scope.WindowStart, f.scope.WindowEnd}},
			{Operation: Journal, Window: Window{f.scope.WindowStart, f.scope.WindowEnd}, Units: []Unit{"unapproved.service"}},
		} {
			reply, err := conn.ReadArtifact(t.Context(), req)
			if reply != nil || !errors.Is(err, reach.ErrDenied) {
				t.Fatal("transport accepted a request outside the approved parameters")
			}
		}
	})
	t.Run("response_integrity", testSSHResponseIntegrity)
	t.Run("stream_at_exact_budget", testSSHStreaming)
}

func assertVerifiedSSHCheckpoint(t *testing.T, sink *fixtureSink, scope reach.Scope) {
	t.Helper()
	if len(sink.checkpoints) != 1 || len(sink.trace) == 0 || sink.trace[len(sink.trace)-1] != "checkpoint" {
		t.Fatalf("expected one final checkpoint after the artifact writes, got %d checkpoints", len(sink.checkpoints))
	}
	checkpoint := sink.checkpoints[0]
	coverage := checkpoint.Coverage
	if checkpoint.Cursor == "" || coverage.State != reach.CoverageVerified || !coverage.SourceLive || len(coverage.Gaps) != 0 ||
		!coverage.WindowStart.Equal(scope.WindowStart) || !coverage.WindowEnd.Equal(scope.WindowEnd) ||
		!coverage.EarliestAvailable.Equal(fixtureStart) ||
		!slices.Equal(coverage.ExpectedClasses, []string{"linux-ssh", "journal", "audit", "state"}) {
		t.Error("final checkpoint does not cover all three verified operations in the requested window")
	}
}

func testSSHResponseIntegrity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*sshFixtureExchange)
		atOpen bool
	}{
		{"hostile_header", func(ex *sshFixtureExchange) { ex.header = hostile + "\n" }, true},
		{"overlong_header", func(ex *sshFixtureExchange) { ex.header = strings.Repeat("A", 129) + "\n" }, true},
		{"noncanonical_size", func(ex *sshFixtureExchange) { ex.header = "FARTEX-SSH-1 ok 00 0 0\n" }, true},
		{"unrecognized_status", func(ex *sshFixtureExchange) { ex.header = "FARTEX-SSH-1 unrecognized 0 0 0\n" }, true},
		{"truncated", func(ex *sshFixtureExchange) { ex.body = ex.body[:len(ex.body)-1] }, false},
		{"trailing_stdout", func(ex *sshFixtureExchange) { ex.body += "x" }, false},
		{"nonzero_exit_with_stderr", func(ex *sshFixtureExchange) {
			ex.stderr, ex.exits = hostile, []sshFixtureExit{exitStatus(1)}
		}, false},
		{"excess_stderr", func(ex *sshFixtureExchange) { ex.stderr = strings.Repeat("e", 4097) }, false},
		{"no_exit", func(ex *sshFixtureExchange) { ex.exits = nil }, false},
		{"duplicate_exit", func(ex *sshFixtureExchange) { ex.exits = []sshFixtureExit{exitStatus(0), exitStatus(0)} }, false},
		{"malformed_exit", func(ex *sshFixtureExchange) { ex.exits[0].payload = []byte{0} }, false},
		{"exit_signal", func(ex *sshFixtureExchange) {
			ex.exits = append(ex.exits, sshFixtureExit{"exit-signal", protocol.Marshal(struct {
				Signal     string
				CoreDumped bool
				Message    string
				Language   string
			}{"TERM", false, hostile, ""})})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := sshTestSigner(t)
			audit := sshExchange("audit", sshFixtureWindow+"\n", "native bytes\n", 0, fixtureStart.UnixMicro())
			tc.mutate(&audit)
			if tc.atOpen {
				audit.body, audit.exits = "", nil
			}
			f := startSSHFixture(t, host, host, sshIdentity(sshFixtureIdentity), audit)
			conn := f.open(t)
			reply, err := conn.ReadArtifact(t.Context(), Request{Operation: Audit, Window: Window{f.scope.WindowStart, f.scope.WindowEnd}})
			if !tc.atOpen {
				if err != nil || reply == nil {
					t.Fatal("valid response header rejected before validating the body")
				}
				defer reply.Body.Close()
				_, err = io.ReadAll(reply.Body)
			}
			if !errors.Is(err, errProtocol) || strings.Contains(err.Error(), hostile) {
				t.Fatal("expected a fixed protocol error without remote diagnostics")
			}
		})
	}
}

func testSSHStreaming(t *testing.T) {
	host := sshTestSigner(t)
	release := make(chan struct{})
	native := "\x00native bytes\xff\n"
	audit := sshExchange("audit", sshFixtureWindow+"\n", native, 0, fixtureStart.UnixMicro())
	audit.releaseBody = release
	audit.stderr = strings.Repeat("e", 4096)
	f := startSSHFixture(t, host, host, sshIdentity(sshFixtureIdentity), audit)
	f.scope.Limits.Bytes = int64(len(native))
	conn := f.open(t)
	ctx, cancel := context.WithTimeout(t.Context(), f.scope.Limits.Deadline)
	defer cancel()
	reply, err := conn.ReadArtifact(ctx, Request{Operation: Audit, Window: Window{f.scope.WindowStart, f.scope.WindowEnd}})
	close(release)
	if err != nil || reply == nil || reply.Size != f.scope.Limits.Bytes {
		t.Fatal("transport did not return the frame before the native bytes were released")
	}
	defer reply.Body.Close()
	assertReadOnlySSHBody(t, reply.Body)
	buffer := make([]byte, reply.Size)
	offset := 0
	for offset < len(buffer) {
		n, err := reply.Body.Read(buffer[offset:])
		offset += n
		if n == 0 || err != nil && !errors.Is(err, io.EOF) {
			t.Fatal("native stream failed inside its byte budget")
		}
		if offset == len(buffer) && !errors.Is(err, io.EOF) {
			t.Fatal("transport required an extra read after the budget was exhausted")
		}
		if errors.Is(err, io.EOF) && offset != len(buffer) {
			t.Fatal("native stream ended before the declared size")
		}
	}
	if !slices.Equal(buffer, []byte(native)) {
		t.Fatal("transport changed native bytes")
	}
}

func assertReadOnlySSHBody(t *testing.T, body io.ReadCloser) {
	t.Helper()
	switch body.(type) {
	case protocol.Channel:
		t.Fatal("native body exposed an SSH channel")
	case io.Writer:
		t.Fatal("native body was writable")
	case interface {
		SendRequest(string, bool, []byte) (bool, error)
	}:
		t.Fatal("native body allowed sending SSH requests")
	case interface{ CloseWrite() error }:
		t.Fatal("native body allowed half-closing the SSH channel")
	case interface{ Stderr() io.ReadWriter }:
		t.Fatal("native body exposed the SSH stderr channel")
	}
}
