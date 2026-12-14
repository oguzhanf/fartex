package lakequery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis"
)

const (
	maxWireRequest = 3 << 20
	maxWireReply   = analysis.MaxQueryResponse + 4096
	authTimeout    = time.Second
)

type IPCClient struct {
	URL string
	Key []byte
}

type wireRequest struct {
	Request  EngineRequest
	Segments []analysis.Segment
}

type wireReply struct {
	Events       []analysis.Event
	Code         string
	SegmentID    string
	Rule         *ruleScanResult `json:",omitempty"`
	TotalMatches *uint64         `json:",omitempty"`
}

type segmentFailure struct{ id string }

func (e *segmentFailure) Error() string { return ErrSegment.Error() }
func (e *segmentFailure) Unwrap() error { return ErrSegment }

// Search authenticates the Unix-socket peer before sending any manifest or
// payload. The socket carries one request and an authenticated reply.
func (c *IPCClient) Search(ctx context.Context, request EngineRequest, inputs []SegmentInput) ([]analysis.Event, error) {
	endpoint, err := url.Parse(c.URL)
	if err != nil || len(c.Key) != 32 || endpoint.Scheme != "unix" || endpoint.Host != "" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || !filepath.IsAbs(endpoint.Path) {
		return nil, ErrUnavailable
	}
	wire := wireRequest{Request: request, Segments: make([]analysis.Segment, 0, len(inputs))}
	for _, in := range inputs {
		if in.Reader == nil || in.Segment.Validate() != nil {
			return nil, ErrSegment
		}
		seg := in.Segment
		seg.StorageKey = "" // The worker reconstructs and verifies this name.
		wire.Segments = append(wire.Segments, seg)
	}
	if err := validateWireRequest(wire); err != nil {
		return nil, err
	}
	body, err := json.Marshal(wire)
	if err != nil || len(body) > maxWireRequest {
		return nil, ErrLimit
	}

	ctx, cancel := context.WithTimeout(ctx, maxQueryTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", endpoint.Path)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	var nonces [64]byte
	rand.Read(nonces[:32])
	if _, err := conn.Write(nonces[:32]); err != nil {
		return nil, ErrUnavailable
	}
	var proof [64]byte
	if _, err := io.ReadFull(conn, proof[:]); err != nil {
		return nil, ErrUnavailable
	}
	copy(nonces[32:], proof[:32])
	if !hmac.Equal(proof[32:], wireMAC(c.Key, nonces[:], "hello", nil)) {
		return nil, ErrUnavailable
	}
	if err := writeFrame(conn, body, c.Key, nonces[:], "request"); err != nil {
		return nil, ErrUnavailable
	}
	var ready [sha256.Size]byte
	if _, err := io.ReadFull(conn, ready[:]); err != nil ||
		!hmac.Equal(ready[:], wireMAC(c.Key, nonces[:], "ready", body)) {
		return nil, ErrUnavailable
	}
	go func() {
		for _, in := range inputs {
			if _, err := io.CopyN(conn, contextReader{ctx, in.Reader}, in.Segment.Bytes); err != nil {
				// A server-side digest refusal may already be in flight.
				conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
				return
			}
		}
	}()
	payload, err := readFrame(conn, min(maxWireReply, request.MaxResponseBytes+4096), c.Key, nonces[:], "reply")
	if err != nil {
		return nil, ErrUnavailable
	}
	var reply wireReply
	if decodeOne(payload, &reply) != nil || len(reply.Events) > request.Query.Limit+1 {
		return nil, ErrUnavailable
	}
	return reply.engineResult(request)
}

func wireMAC(key, nonce []byte, domain string, payload []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("fartex/lake-ipc/v1\x00" + domain + "\x00"))
	h.Write(nonce)
	h.Write(payload)
	return h.Sum(nil)
}

func writeFrame(w io.Writer, payload, key, nonce []byte, domain string) error {
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(payload)))
	if _, err := w.Write(size[:]); err != nil {
		return err
	}
	if _, err := w.Write(payload); err != nil {
		return err
	}
	_, err := w.Write(wireMAC(key, nonce, domain, payload))
	return err
}

func readFrame(r io.Reader, cap int, key, nonce []byte, domain string) ([]byte, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, ErrUnavailable
	}
	length := binary.BigEndian.Uint32(size[:])
	if length == 0 || uint64(length) > uint64(cap) {
		return nil, ErrLimit
	}
	body := make([]byte, int(length))
	var tag [sha256.Size]byte
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, ErrUnavailable
	}
	if _, err := io.ReadFull(r, tag[:]); err != nil || !hmac.Equal(tag[:], wireMAC(key, nonce, domain, body)) {
		return nil, ErrUnavailable
	}
	return body, nil
}

// ServeChild runs the typed request inside the one-shot native subprocess.
func ServeChild(ctx context.Context, input io.Reader, output io.Writer, dir string, scan StagedScan) error {
	body, err := io.ReadAll(io.LimitReader(input, maxWireRequest+1))
	if err != nil || len(body) > maxWireRequest {
		return ErrQuery
	}
	var wire wireRequest
	if decodeOne(body, &wire) != nil || !filepath.IsAbs(dir) {
		return ErrQuery
	}
	if err := validateWireRequest(wire); err != nil {
		return err
	}
	payload, err := encodeReply(stagedReply(ctx, dir, wire, scan), wire.Request.MaxResponseBytes)
	if err != nil {
		return err
	}
	_, err = output.Write(payload)
	return err
}

// ScanInChild gives the supervisor an OS process boundary around DuckDB. It
// transfers typed scalars and receipts. The child gets no shared socket key.
func ScanInChild(ctx context.Context, dir string, req EngineRequest, segments []analysis.Segment) ([]analysis.Event, error) {
	input, err := json.Marshal(wireRequest{Request: req, Segments: segments})
	if err != nil || len(input) > maxWireRequest {
		return nil, ErrQuery
	}
	binaryPath, err := filepath.Abs(os.Args[0])
	if err != nil {
		return nil, ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, binaryPath, "--scan")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "LC_ALL=C", "TZ=UTC", "GOMAXPROCS=2"}
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, ErrUnavailable
	}
	response, readErr := io.ReadAll(io.LimitReader(stdout, int64(maxWireReply)+1))
	if len(response) > maxWireReply {
		cmd.Process.Kill()
	}
	if err := cmd.Wait(); err != nil || readErr != nil || len(response) > maxWireReply {
		return nil, ErrUnavailable
	}
	var reply wireReply
	if decodeOne(response, &reply) != nil {
		return nil, ErrUnavailable
	}
	return reply.engineResult(req)
}

func decodeOne(body []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return ErrQuery
	}
	if decoder.Decode(new(any)) != io.EOF {
		return ErrQuery
	}
	return nil
}

func validateWireRequest(w wireRequest) error {
	q, after := w.Request.Query, w.Request.After
	if err := q.Validate(); err != nil {
		return err
	}
	if q.Cursor != "" || q.SnapshotToken != "" || q.Limit <= 0 || w.Request.CaseID == "" || len(w.Request.CaseID) > 64 ||
		w.Request.TotalMatches != nil && (after.ID != "" || w.Request.Rule != nil || *w.Request.TotalMatches != 0) ||
		after.ID != "" && !validEventID(after.ID) || after.UTC != nil &&
		(after.ID == "" || after.UTC.UTC().Year() < 1 || after.UTC.UTC().Year() > 9999) {
		return ErrQuery
	}
	if err := validateRuleRequest(w.Request); err != nil {
		return err
	}
	if w.Request.MaxResponseBytes <= 0 || w.Request.MaxResponseBytes > analysis.MaxQueryResponse ||
		len(w.Segments) > analysis.MaxQuerySegments {
		return ErrLimit
	}
	var scanBytes int64
	ids := make(map[string]bool, len(w.Segments))
	for _, s := range w.Segments {
		if s.StorageKey != "" {
			return ErrSegment
		}
		s.StorageKey = stageName(s)
		if s.Validate() != nil || s.CaseID != w.Request.CaseID || ids[s.ID] {
			return ErrSegment
		}
		ids[s.ID] = true
		if s.Bytes > analysis.MaxQueryScan-scanBytes {
			return ErrLimit
		}
		scanBytes += s.Bytes
	}
	return nil
}

func stageName(s analysis.Segment) string { return s.ID + "-" + s.SHA256 + ".parquet" }

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

// Both the broker's open descriptor and the worker's staged bytes must match
// the immutable receipt. Cancellation is checked between bounded reads.
func copyVerifiedSegment(ctx context.Context, dst io.Writer, src io.Reader, s analysis.Segment) error {
	hash := sha256.New()
	written, err := io.CopyBuffer(io.MultiWriter(dst, hash),
		io.LimitReader(contextReader{ctx, src}, s.Bytes), make([]byte, 128<<10))
	if err != nil || written != s.Bytes || hex.EncodeToString(hash.Sum(nil)) != s.SHA256 {
		return &segmentFailure{id: s.ID}
	}
	return nil
}

func makeReply(events []analysis.Event, err error) wireReply {
	if err == nil {
		return wireReply{Events: events}
	}
	var refused *segmentFailure
	if errors.As(err, &refused) {
		return wireReply{Code: ErrSegment.Error(), SegmentID: refused.id}
	}
	return wireReply{Code: publicEngineError(err).Error()}
}

func (r wireReply) result() ([]analysis.Event, error) {
	if r.Code == "" && r.SegmentID == "" {
		return r.Events, nil
	}
	if r.Code == ErrSegment.Error() && validEventID(r.SegmentID) {
		return nil, &segmentFailure{id: r.SegmentID}
	}
	for _, code := range []error{ErrSegment, ErrLimit, ErrQuery, ErrForbidden} {
		if r.Code == code.Error() {
			return nil, code
		}
	}
	return nil, ErrUnavailable
}

func (r wireReply) engineResult(req EngineRequest) ([]analysis.Event, error) {
	events, err := r.result()
	if err != nil {
		return nil, err
	}
	if (req.TotalMatches == nil) != (r.TotalMatches == nil) {
		return nil, ErrUnavailable
	}
	if req.TotalMatches != nil {
		*req.TotalMatches = *r.TotalMatches
	}
	if req.Rule != nil && req.ruleResult != nil && r.Rule != nil &&
		len(r.Rule.Counts) <= analysis.MaxQuerySegments && len(r.Rule.Segments) <= req.Query.Limit {
		*req.ruleResult = *r.Rule
	} else if req.Rule != nil || r.Rule != nil {
		return nil, ErrUnavailable
	}
	return events, nil
}

// StagedScan runs a typed query over the verified files in a private directory.
type StagedScan func(context.Context, string, EngineRequest, []analysis.Segment) ([]analysis.Event, error)

func stagedReply(ctx context.Context, dir string, wire wireRequest, scan StagedScan) wireReply {
	if wire.Request.Rule != nil {
		wire.Request.ruleResult = new(ruleScanResult)
	}
	events, err := scan(ctx, dir, wire.Request, wire.Segments)
	reply := makeReply(events, err)
	if err == nil {
		reply.Rule = wire.Request.ruleResult
		reply.TotalMatches = wire.Request.TotalMatches
	}
	return reply
}

// Serve serializes queries in the isolated runner. Each accepted connection
// and subprocess share a deadline even if DuckDB fails to interrupt.
func Serve(ctx context.Context, listener *net.UnixListener, key []byte, tempRoot string, scan StagedScan) error {
	if len(key) != 32 || listener == nil || !filepath.IsAbs(tempRoot) || scan == nil {
		return ErrUnavailable
	}
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return ErrUnavailable
		}
		serveQuery(ctx, conn, key, tempRoot, scan)
	}
}

func serveQuery(ctx context.Context, conn *net.UnixConn, key []byte, tempRoot string, scan StagedScan) {
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, maxQueryTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	conn.SetDeadline(time.Now().Add(authTimeout))
	var nonces [64]byte
	if _, err := io.ReadFull(conn, nonces[:32]); err != nil {
		return
	}
	rand.Read(nonces[32:])
	proof := append(nonces[32:], wireMAC(key, nonces[:], "hello", nil)...)
	if _, err := conn.Write(proof); err != nil {
		return
	}
	body, err := readFrame(conn, maxWireRequest, key, nonces[:], "request")
	if err != nil {
		return
	}
	var wire wireRequest
	if decodeOne(body, &wire) != nil || validateWireRequest(wire) != nil {
		return
	}

	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	if _, err := conn.Write(wireMAC(key, nonces[:], "ready", body)); err != nil {
		return
	}
	dir, err := os.MkdirTemp(tempRoot, "query-")
	if err != nil {
		postReply(conn, key, nonces[:], makeReply(nil, ErrUnavailable), wire.Request.MaxResponseBytes)
		return
	}
	defer os.RemoveAll(dir)
	for _, seg := range wire.Segments {
		if err := stageSegment(ctx, conn, dir, seg); err != nil {
			postReply(conn, key, nonces[:], makeReply(nil, err), wire.Request.MaxResponseBytes)
			return
		}
	}
	// EOF or additional client traffic terminates the native child.
	go func() {
		var extra [1]byte
		conn.Read(extra[:])
		cancel()
	}()
	reply := stagedReply(ctx, dir, wire, scan)
	if ctx.Err() == nil {
		postReply(conn, key, nonces[:], reply, wire.Request.MaxResponseBytes)
	}
}

func stageSegment(ctx context.Context, reader io.Reader, dir string, s analysis.Segment) error {
	file, err := os.OpenFile(filepath.Join(dir, stageName(s)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ErrUnavailable
	}
	check := copyVerifiedSegment(ctx, file, reader, s)
	closeErr := file.Close()
	if check != nil {
		return check
	}
	if closeErr != nil {
		return ErrUnavailable
	}
	return nil
}

func postReply(conn io.Writer, key, nonce []byte, r wireReply, responseCap int) {
	body, err := encodeReply(r, responseCap)
	if err != nil {
		return
	}
	writeFrame(conn, body, key, nonce, "reply")
}

func encodeReply(r wireReply, responseCap int) ([]byte, error) {
	body, err := json.Marshal(r)
	if err != nil {
		return nil, ErrUnavailable
	}
	if len(body) > responseCap+4096 || len(body) > maxWireReply {
		return json.Marshal(makeReply(nil, ErrLimit))
	}
	return body, nil
}
