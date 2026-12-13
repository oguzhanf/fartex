package ssh

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/reach"
	protocol "golang.org/x/crypto/ssh"
)

const (
	identify     = "identify"
	wireMagic    = "FARTEX-SSH-1"
	maxHeader    = 128
	stderrBudget = 4096
)

type linuxConnection struct {
	conn     protocol.Conn
	scope    reach.Scope
	stop     func() bool
	close    sync.Once
	closeErr error
}

var _ Connection = (*linuxConnection)(nil)

// OpenLinux is called on the broker side, after approval and credential
// resolution. It authenticates only to the approved destination and rejects
// any unpinned Ed25519 host key before offering the broker's signer. The
// returned capability does not expose the signer or a general SSH session.
func OpenLinux(ctx context.Context, scope reach.Scope, user string, signer protocol.Signer) (Connection, error) {
	target := scope.Target
	denied := errors.Join(reach.ErrNoSession, reach.ErrDenied)
	if !Linux().scopeAllowed(scope) || !validDestination(target.Destination) || !validFingerprint(target.Peer) ||
		user == "" || signer == nil || scope.Limits.Deadline <= 0 || !scope.ExpiresAt.After(time.Now()) {
		return nil, denied
	}
	deadline := minTime(scope.ExpiresAt, time.Now().Add(scope.Limits.Deadline))
	if contextDeadline, ok := ctx.Deadline(); ok {
		deadline = minTime(deadline, contextDeadline)
	}
	dialer := net.Dialer{Deadline: deadline}
	raw, err := dialer.DialContext(ctx, "tcp", target.Destination)
	if err != nil {
		return nil, errors.Join(reach.ErrNoSession, errProtocol)
	}
	if err := raw.SetDeadline(deadline); err != nil {
		return failedOpen(raw, errProtocol)
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	authAttempted, authRejected := false, false
	config := &protocol.ClientConfig{
		User:              user,
		HostKeyAlgorithms: []string{protocol.KeyAlgoED25519},
		HostKeyCallback: func(hostname string, _ net.Addr, key protocol.PublicKey) error {
			if hostname != target.Destination || protocol.FingerprintSHA256(key) != target.Peer {
				return reach.ErrDenied
			}
			return nil
		},
		AuthCallback: func(auth *protocol.ClientAuthContext) (protocol.AuthMethod, error) {
			if authAttempted || !slices.Contains(auth.AllowedMethods, "publickey") {
				authRejected = true
				// Let SSH return an underlying I/O error if authentication lost the connection.
				return nil, nil
			}
			authAttempted = true
			return protocol.PublicKeys(signer), nil
		},
	}
	peer, channels, requests, err := protocol.NewClientConn(raw, target.Destination, config)
	if err != nil {
		stop()
		return failedOpen(raw, handshakeFailure(err, authRejected))
	}
	go rejectChannels(channels)
	go protocol.DiscardRequests(requests)
	conn := &linuxConnection{conn: peer, scope: scope, stop: stop}
	reason := reach.ErrDenied
	if authAttempted {
		reason = conn.verifyIdentity(ctx)
	}
	if reason != nil {
		if err := conn.Close(); err != nil {
			return conn, err
		}
		return nil, errors.Join(reach.ErrNoSession, reason)
	}
	return conn, nil
}

func handshakeFailure(err error, authRejected bool) error {
	var network net.Error
	if errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
		return errProtocol
	}
	var negotiation *protocol.AlgorithmNegotiationError
	if errors.Is(err, reach.ErrDenied) || authRejected ||
		errors.As(err, &negotiation) && negotiation.What == "host key" {
		return reach.ErrDenied
	}
	return errProtocol
}

func failedOpen(raw net.Conn, reason error) (Connection, error) {
	if err := raw.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return nil, errProtocol
	}
	return nil, errors.Join(reach.ErrNoSession, reason)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func validDestination(destination string) bool {
	host, port, err := net.SplitHostPort(destination)
	if err != nil || host == "" || strings.ContainsAny(host, "\x00\r\n\t /\\") || net.JoinHostPort(host, port) != destination {
		return false
	}
	number, err := strconv.ParseUint(port, 10, 16)
	return err == nil && number > 0 && strconv.FormatUint(number, 10) == port
}

func validFingerprint(s string) bool {
	value, ok := strings.CutPrefix(s, "SHA256:")
	decoded, err := base64.RawStdEncoding.Strict().DecodeString(value)
	return ok && err == nil && len(decoded) == 32
}

func rejectChannels(channels <-chan protocol.NewChannel) {
	for ch := range channels {
		_ = ch.Reject(protocol.Prohibited, "channel disabled")
	}
}

func (c *linuxConnection) Close() error {
	c.close.Do(func() {
		c.stop()
		if err := c.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			c.closeErr = errProtocol
		}
	})
	return c.closeErr
}

func (c *linuxConnection) Source() string                 { return c.scope.Target.Source }
func (c *linuxConnection) Matches(scope reach.Scope) bool { return c.scope == scope }

func (c *linuxConnection) verifyIdentity(ctx context.Context) error {
	reply, err := c.exec(ctx, identify, "")
	if err != nil {
		return errProtocol
	}
	defer reply.Body.Close()
	if reply.Status != StatusOK {
		if reply.Size != 0 || !reply.SampleTime.IsZero() || !reply.EarliestAvailable.IsZero() {
			return errProtocol
		}
		if _, err := io.Copy(io.Discard, reply.Body); err != nil {
			return errProtocol
		}
		if reply.Status == StatusDenied {
			return reach.ErrDenied
		}
		return errProtocol
	}
	expected := fmt.Sprintf("linux\n%s\n%d\n%s\n", LinuxProfileID, ProfileRevision, c.scope.Target.Source)
	if reply.Size != int64(len(expected)) || !reply.SampleTime.IsZero() || !reply.EarliestAvailable.IsZero() {
		return reach.ErrDenied
	}
	body, err := io.ReadAll(reply.Body)
	if err != nil {
		return errProtocol
	}
	if string(body) != expected {
		return reach.ErrDenied
	}
	return nil
}

func (c *linuxConnection) ReadArtifact(ctx context.Context, request Request) (*Reply, error) {
	if request.Window.Start != c.scope.WindowStart || request.Window.End != c.scope.WindowEnd {
		return nil, reach.ErrDenied
	}
	params, err := encodeRequest(request)
	if err != nil {
		return nil, err
	}
	return c.exec(ctx, string(request.Operation), params)
}

func encodeRequest(request Request) (string, error) {
	var units string
	switch request.Operation {
	case Journal:
		if len(request.Units) != 2 || request.Units[0] != sshUnit || request.Units[1] != loginUnit {
			return "", reach.ErrDenied
		}
		units = string(sshUnit) + "," + string(loginUnit)
	case Audit, State:
		if len(request.Units) != 0 {
			return "", reach.ErrDenied
		}
	default:
		return "", reach.ErrDenied
	}
	if !validWindow(request.Window) {
		return "", reach.ErrDenied
	}
	return fmt.Sprintf("%d\n%d\n%s\n", request.Window.Start.UnixMicro(), request.Window.End.UnixMicro(), units), nil
}

func (c *linuxConnection) exec(ctx context.Context, operation, params string) (*Reply, error) {
	if ctx.Err() != nil {
		return nil, errProtocol
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	channel, requests, err := c.conn.OpenChannel("session", nil)
	if err != nil {
		stop()
		return nil, errProtocol
	}
	body := &wireBody{channel: channel, stop: stop, exit: readExit(requests)}
	accepted, err := channel.SendRequest("exec", true, protocol.Marshal(struct{ Command string }{operation}))
	if err != nil || !accepted {
		_ = body.Close()
		return nil, errProtocol
	}
	body.stderr = readStderr(channel)
	if _, err := io.WriteString(channel, params); err != nil || channel.CloseWrite() != nil {
		_ = body.Close()
		return nil, errProtocol
	}
	reply, err := readHeader(channel)
	if err != nil {
		_ = body.Close()
		return nil, errProtocol
	}
	if _, _, valid := statusDetails(Operation(operation), reply.Status); !valid {
		_ = body.Close()
		return nil, errProtocol
	}
	body.remaining = reply.Size
	reply.Body = body
	return reply, nil
}

func readExit(requests <-chan *protocol.Request) <-chan bool {
	result := make(chan bool, 1)
	go func() {
		seen, valid := false, true
		for req := range requests {
			switch req.Type {
			case "exit-status":
				valid = valid && !seen && len(req.Payload) == 4 && binary.BigEndian.Uint32(req.Payload) == 0
				seen = true
			case "exit-signal":
				valid = false
			}
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
		result <- seen && valid
	}()
	return result
}

func readStderr(channel protocol.Channel) <-chan bool {
	result := make(chan bool, 1)
	go func() {
		if _, err := io.CopyN(io.Discard, channel.Stderr(), stderrBudget+1); err != io.EOF {
			result <- false
			_ = channel.Close()
			return
		}
		result <- true
	}()
	return result
}

func readHeader(r io.Reader) (*Reply, error) {
	// Read only the control line here. The Sink owns all native body reads.
	var line [maxHeader]byte
	for index := range line {
		if _, err := io.ReadFull(r, line[index:index+1]); err != nil {
			break
		}
		if line[index] == '\n' {
			f := strings.Split(string(line[:index]), " ")
			if len(f) != 5 || f[0] != wireMagic {
				break
			}
			size, validSize := parseDecimal(f[2])
			sample, validSample := parseTime(f[3])
			earliest, validEarliest := parseTime(f[4])
			if validSize && validSample && validEarliest {
				return &Reply{Status: Status(f[1]), Size: size, SampleTime: sample, EarliestAvailable: earliest}, nil
			}
			break
		}
	}
	return nil, errProtocol
}

func parseDecimal(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n >= 0 && strconv.FormatInt(n, 10) == s
}

func parseTime(s string) (time.Time, bool) {
	n, valid := parseDecimal(s)
	if n == 0 {
		return time.Time{}, valid
	}
	return time.UnixMicro(n).UTC(), valid && n <= maxWireTime
}

type wireBody struct {
	channel   protocol.Channel
	stop      func() bool
	exit      <-chan bool
	stderr    <-chan bool
	remaining int64
	finished  error
}

func (b *wireBody) Read(p []byte) (int, error) {
	if b.finished != nil || len(p) == 0 {
		return 0, b.finished
	}
	var n int
	if b.remaining > 0 {
		var err error
		n, err = b.channel.Read(p[:min(int64(len(p)), b.remaining)])
		b.remaining -= int64(n)
		if err != nil && (err != io.EOF || b.remaining != 0) || n == 0 {
			b.finished = errProtocol
			return n, b.finished
		}
		if b.remaining > 0 {
			return n, nil
		}
	}
	// Finish checking the frame and SSH status before the Sink sees EOF. This
	// also handles an exact byte budget without a second Sink read.
	var probe [1]byte
	extra, err := b.channel.Read(probe[:])
	if extra != 0 || err != io.EOF || !<-b.stderr || !<-b.exit {
		b.finished = errProtocol
	} else {
		b.finished = io.EOF
	}
	return n, b.finished
}

func (b *wireBody) Close() error {
	b.stop()
	_ = b.channel.Close()
	return nil
}
