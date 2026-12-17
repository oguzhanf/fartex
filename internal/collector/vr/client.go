// Package vr drives a Velociraptor server through its own command-line client.
// It runs the velociraptor program as a subprocess with an argument list and
// reads JSON lines from its output. It does not import Velociraptor's Go
// module or its generated bindings.
//
// Three identities (key files) are used, each only for its purpose: reader
// (list clients, read flow state and results), collector (schedule and cancel
// collections) and transfer (read uploaded bytes).
package vr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/collector/vr/cliargs"
)

const (
	identityReader    = "reader"
	identityCollector = "collector"
	identityTransfer  = "transfer"

	// DefaultChunkSize is the size of one read from an upload. The client
	// receives at most 4 MiB in one answer, and base64 adds a third.
	DefaultChunkSize = 2 << 20
	// maxLine is the longest output line the parser accepts.
	maxLine = 6 << 20

	defaultTimeout = 2 * time.Minute
	// defaultLongTimeout bounds the operations that legitimately take long: the
	// upload listing (the server hashes every file) and reading a result table.
	defaultLongTimeout = 10 * time.Minute

	// SmallFileMax is the largest file that ReadUploads reads. MaxBatchFiles files
	// of this size, plus one byte each, stay below the 4 MiB limit of one answer
	// (base64 adds a third).
	SmallFileMax  = 64 << 10
	MaxBatchFiles = 32
	// maxBatchPaths bounds the text of the path list, which travels as one
	// program argument.
	maxBatchPaths = 96 << 10
)

var (
	clientIDPattern = regexp.MustCompile(`^C\.[0-9a-zA-Z]{1,40}$`)
	flowIDPattern   = regexp.MustCompile(`^F\.[0-9A-Z]{1,40}$`)
	hashPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidClientID and ValidFlowID report whether text has the form Velociraptor
// gives to its identifiers. Nothing else is accepted as an identifier.
func ValidClientID(s string) bool { return clientIDPattern.MatchString(s) }
func ValidFlowID(s string) bool   { return flowIDPattern.MatchString(s) }

// Client talks to one Velociraptor server.
type Client struct {
	Runner Runner
	// KeyDir holds reader.yaml, collector.yaml and transfer.yaml.
	KeyDir string
	// Timeout limits one call. Zero means two minutes.
	Timeout time.Duration
	// LongTimeout limits the upload listing and the reading of result tables,
	// which take longer. Zero means ten minutes.
	LongTimeout time.Duration
	// ChunkSize is the size of one upload read. Zero means DefaultChunkSize.
	ChunkSize int
	// Parallel is how many chunks are read at the same time. Zero means 4.
	Parallel int
}

// Endpoint is one client of the server, as it reports itself. Every text field
// is data from the endpoint.
type Endpoint struct {
	ClientID string
	Hostname string
	OS       string
	LastSeen time.Time
	Raw      json.RawMessage
}

// DefaultMaxFiles is the number of files that one collection may store when its
// limits name no other number.
const DefaultMaxFiles = 10000

// Limits bound one collection. The timeout, the byte limit and the CPU limit are
// given to Velociraptor; fartex enforces the byte limit and the file limit
// itself as well, on what it receives.
type Limits struct {
	TimeoutSeconds int   `json:"timeout_seconds"`
	MaxBytes       int64 `json:"max_bytes"`
	CPUPercent     int   `json:"cpu_percent"`
	// MaxFiles is the most files that fartex stores. Zero means DefaultMaxFiles.
	MaxFiles int `json:"max_files,omitempty"`
}

// FileCap is the most files that are stored for these limits.
func (l Limits) FileCap() int {
	if l.MaxFiles > 0 {
		return l.MaxFiles
	}
	return DefaultMaxFiles
}

// Profile is what is collected: artifacts and their fixed parameters. It comes
// from a profile that ships with fartex.
type Profile struct {
	Artifacts  []string
	Parameters map[string]map[string]string
}

// Phase is the state of a flow, reduced to what the collector decides on.
type Phase int

const (
	PhaseUnknown   Phase = iota
	PhaseWaiting         // scheduled; the endpoint has not started it
	PhaseRunning         // the endpoint is working
	PhaseFinished        // done on the endpoint; uploads are on the server
	PhaseError           // failed on the endpoint
	PhaseCancelled       // cancelled
	PhaseLimit           // stopped because the upload limit was reached
)

// FlowState is what the server reports about one flow.
type FlowState struct {
	FlowID        string
	State         string
	Status        string
	Started       bool
	FilesUploaded int
	BytesUploaded int64
	Rows          int64
	Artifacts     []string
	// MaxUploadBytes is the upload limit that the flow was started with.
	MaxUploadBytes int64
}

// The two server-generated statuses of a flow that was stopped. The status is
// free text, and on an ERROR flow an endpoint can influence it, so only the
// exact strings that the server itself writes count, and the limit text must
// name this flow. A flow has no structured field for the reason (its columns
// are state, status and counters; checked on 0.77.4). An endpoint that sends
// one of these strings exactly can only make its own collection end as
// cancelled or as a limit stop.
const statusCancelled = "Cancelled by VQL query"

// statusLimitCancelled is the status that Velociraptor 0.77.4 gives a flow that
// it cancelled itself because the flow reached its upload limit (checked live:
// state ERROR, status "Cancelled", the uploaded bytes at or just over the limit
// of the request). The text alone is not proof, so it counts only together with
// the counters of the flow.
const statusLimitCancelled = "Cancelled"

var limitStatusPattern = regexp.MustCompile(`^Upload bytes [0-9]+ exceeded limit [0-9]+ for flow (F\.[0-9A-Z]{1,40})\. Cancelling\.$`)

func (s FlowState) Phase() Phase {
	switch s.State {
	case "RUNNING":
		if !s.Started {
			return PhaseWaiting
		}
		return PhaseRunning
	case "IN_PROGRESS":
		return PhaseRunning
	case "FINISHED":
		return PhaseFinished
	case "ERROR":
		if s.Status == statusCancelled {
			return PhaseCancelled
		}
		if m := limitStatusPattern.FindStringSubmatch(s.Status); m != nil && m[1] == s.FlowID {
			return PhaseLimit
		}
		if s.Status == statusLimitCancelled && s.MaxUploadBytes > 0 && s.BytesUploaded >= s.MaxUploadBytes {
			return PhaseLimit
		}
		return PhaseError
	}
	return PhaseUnknown
}

// Upload is one file the endpoint sent to the server. Path is data from the
// endpoint. Size is the number of stored bytes. SHA256 is the server's hash of
// those bytes; it is empty when the server gave none.
type Upload struct {
	VfsPath string
	Path    string
	Size    int64
	SHA256  string
}

func (c *Client) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return defaultTimeout
}

func (c *Client) longTimeout() time.Duration {
	if c.LongTimeout > 0 {
		return c.LongTimeout
	}
	return defaultLongTimeout
}

func (c *Client) chunkSize() int {
	if c.ChunkSize > 0 {
		return c.ChunkSize
	}
	return DefaultChunkSize
}

func (c *Client) parallel() int {
	if c.Parallel > 0 {
		return c.Parallel
	}
	return 4
}

func invalid(op, what string) error {
	return &Error{Kind: KindInvalid, Op: op, Detail: what}
}

func protocol(op, what string) error {
	return &Error{Kind: KindProtocol, Op: op, Detail: what}
}

// query runs one constant query with one identity and calls fn for every output
// line. Values go in env only.
func (c *Client) query(ctx context.Context, op, identity, text string, env map[string]string, fn func(line []byte) error) error {
	return c.queryWithin(ctx, c.timeout(), op, identity, text, env, fn)
}

// queryWithin is query with its own time limit.
func (c *Client) queryWithin(ctx context.Context, limit time.Duration, op, identity, text string, env map[string]string, fn func(line []byte) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	args := cliargs.Query(c.KeyDir, identity, text, env)

	reader, writer := io.Pipe()
	type result struct {
		stderr string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		stderr, err := c.Runner.Run(ctx, args, writer)
		writer.CloseWithError(err)
		done <- result{stderr, err}
	}()

	var parseErr error
	buffered := bufio.NewReaderSize(reader, 64<<10)
	for parseErr == nil {
		line, err := readLine(buffered)
		if len(bytes.TrimSpace(line)) > 0 {
			parseErr = fn(bytes.TrimSpace(line))
		}
		if err != nil {
			// Any other error here is the program's own failure. It is reported
			// below, from the program's result.
			if errors.Is(err, bufio.ErrBufferFull) && parseErr == nil {
				parseErr = protocol(op, "an output line was too long")
			}
			break
		}
	}
	if parseErr != nil {
		// Stop the program and wait for it, so no process is left behind.
		cancel()
		_, _ = io.Copy(io.Discard, reader)
		<-done
		return parseErr
	}
	_, _ = io.Copy(io.Discard, reader)
	res := <-done
	if res.err != nil {
		return classify(op, ctx, res.stderr, res.err)
	}
	return nil
}

// readLine reads one line of any length up to maxLine.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxLine {
			return nil, bufio.ErrBufferFull
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}

// one runs a query that must give exactly one row and decodes it into out.
func (c *Client) one(ctx context.Context, op, identity, text string, env map[string]string, out any) error {
	rows := 0
	err := c.query(ctx, op, identity, text, env, func(line []byte) error {
		rows++
		if rows > 1 {
			return protocol(op, "more than one row")
		}
		return decode(op, line, out)
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return &Error{Kind: KindNotFound, Op: op}
	}
	return nil
}

func decode(op string, line []byte, out any) error {
	if err := json.Unmarshal(line, out); err != nil {
		// The line is not repeated: it holds data from an endpoint.
		return protocol(op, "a line is not valid JSON")
	}
	return nil
}

// Ping checks that the server answers the reader identity.
func (c *Client) Ping(ctx context.Context) error {
	var row struct {
		OK int `json:"ok"`
	}
	if err := c.one(ctx, "ping", identityReader, qPing, nil, &row); err != nil {
		return err
	}
	if row.OK != 1 {
		return protocol("ping", "unexpected answer")
	}
	return nil
}

// ArtifactNames lists the artifacts the server knows.
func (c *Client) ArtifactNames(ctx context.Context) ([]string, error) {
	var names []string
	err := c.query(ctx, "artifact list", identityReader, qArtifactNames, nil, func(line []byte) error {
		var row struct {
			Name string `json:"name"`
		}
		if err := decode("artifact list", line, &row); err != nil {
			return err
		}
		names = append(names, row.Name)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}

// ListClients returns the clients of the server. A row with an identifier that
// does not have Velociraptor's form is left out.
func (c *Client) ListClients(ctx context.Context) ([]Endpoint, error) {
	var endpoints []Endpoint
	err := c.query(ctx, "list clients", identityReader, qClients, nil, func(line []byte) error {
		var row struct {
			ClientID string  `json:"client_id"`
			FQDN     string  `json:"fqdn"`
			OS       string  `json:"os"`
			LastSeen float64 `json:"last_seen_at"`
		}
		if err := decode("list clients", line, &row); err != nil {
			return err
		}
		if !ValidClientID(row.ClientID) {
			return nil
		}
		endpoints = append(endpoints, Endpoint{
			ClientID: row.ClientID, Hostname: row.FQDN, OS: row.OS,
			LastSeen: time.UnixMicro(int64(row.LastSeen)).UTC(), Raw: json.RawMessage(append([]byte(nil), line...)),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return endpoints, nil
}

// StartCollection schedules the profile on the endpoint and returns the flow id.
// The endpoint need not be connected: the server holds the flow until it is.
func (c *Client) StartCollection(ctx context.Context, clientID string, p Profile, limits Limits) (string, error) {
	if !ValidClientID(clientID) {
		return "", invalid("start collection", "client id")
	}
	if len(p.Artifacts) == 0 {
		return "", invalid("start collection", "no artifacts")
	}
	// Only the exact artifacts in the shipped read profiles can be scheduled.
	// Spec is also keyed by artifact, so it cannot introduce a second set.
	for _, name := range p.Artifacts {
		switch name {
		case "Generic.Collectors.File", "Linux.Sys.Pslist", "Linux.Network.Netstat", "Linux.Sys.Crontab",
			"Windows.Triage.Targets", "Windows.System.Pslist", "Windows.Network.Netstat", "Windows.System.TaskScheduler":
		default:
			return "", invalid("start collection", "unknown read artifact")
		}
	}
	for name := range p.Parameters {
		if !slices.Contains(p.Artifacts, name) {
			return "", invalid("start collection", "unrequested artifact parameters")
		}
	}
	artifacts, err := json.Marshal(p.Artifacts)
	if err != nil {
		return "", invalid("start collection", "artifacts")
	}
	spec := p.Parameters
	if spec == nil {
		spec = map[string]map[string]string{}
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return "", invalid("start collection", "parameters")
	}
	env := map[string]string{
		"ClientId": clientID, "Artifacts": string(artifacts), "Spec": string(specJSON),
		"Timeout": strconv.Itoa(limits.TimeoutSeconds), "CpuLimit": strconv.Itoa(limits.CPUPercent),
		"MaxBytes": strconv.FormatInt(limits.MaxBytes, 10),
	}
	var row struct {
		FlowID string `json:"FlowId"`
	}
	if err := c.one(ctx, "start collection", identityCollector, qCollect, env, &row); err != nil {
		return "", err
	}
	if !ValidFlowID(row.FlowID) {
		return "", protocol("start collection", "the flow id has an unexpected form")
	}
	return row.FlowID, nil
}

// FlowStatus reads the state of one flow.
func (c *Client) FlowStatus(ctx context.Context, clientID, flowID string) (FlowState, error) {
	if !ValidClientID(clientID) || !ValidFlowID(flowID) {
		return FlowState{}, invalid("flow status", "identifier")
	}
	var row struct {
		SessionID string          `json:"session_id"`
		State     string          `json:"state"`
		Status    string          `json:"status"`
		StartTime float64         `json:"start_time"`
		Files     float64         `json:"total_uploaded_files"`
		Bytes     float64         `json:"total_uploaded_bytes"`
		Rows      float64         `json:"total_collected_rows"`
		Artifacts json.RawMessage `json:"artifacts_with_results"`
		MaxUpload float64         `json:"max_upload_bytes"`
	}
	env := map[string]string{"ClientId": clientID, "FlowId": flowID}
	if err := c.one(ctx, "flow status", identityReader, qFlow, env, &row); err != nil {
		return FlowState{}, err
	}
	var artifacts []string
	if len(row.Artifacts) > 0 && string(row.Artifacts) != "null" {
		if err := json.Unmarshal(row.Artifacts, &artifacts); err != nil {
			return FlowState{}, protocol("flow status", "the artifact list is not a list of names")
		}
	}
	return FlowState{
		FlowID: row.SessionID, State: row.State, Status: row.Status, Started: row.StartTime != 0,
		FilesUploaded: int(row.Files), BytesUploaded: int64(row.Bytes), Rows: int64(row.Rows), Artifacts: artifacts,
		MaxUploadBytes: int64(row.MaxUpload),
	}, nil
}

// CancelFlow cancels a flow. The server answers null, without an error, when the
// identity may not cancel; that is reported as ErrRefused.
func (c *Client) CancelFlow(ctx context.Context, clientID, flowID string) error {
	if !ValidClientID(clientID) || !ValidFlowID(flowID) {
		return invalid("cancel flow", "identifier")
	}
	var row struct {
		Cancelled json.RawMessage `json:"Cancelled"`
	}
	env := map[string]string{"ClientId": clientID, "FlowId": flowID}
	if err := c.one(ctx, "cancel flow", identityCollector, qCancel, env, &row); err != nil {
		return err
	}
	if len(row.Cancelled) == 0 || string(row.Cancelled) == "null" {
		return &Error{Kind: KindRefused, Op: "cancel flow"}
	}
	return nil
}

// ListUploads lists the files of a flow with the stored size and the server's
// SHA-256 of the stored bytes. maxBytes is the largest file the server hashes.
// An upload the server could not hash comes back with an empty SHA256.
//
// The list is bounded in memory: at most maxFiles+1 rows are read, then the
// program is stopped. More than maxFiles rows in the answer means that there
// are more uploads than the caller will take. (VQL has no OFFSET, so the answer
// cannot be paged; it is cut instead.) The call has the long timeout, because
// the server hashes every file of the list.
func (c *Client) ListUploads(ctx context.Context, clientID, flowID string, maxBytes int64, maxFiles int) ([]Upload, error) {
	if !ValidClientID(clientID) || !ValidFlowID(flowID) {
		return nil, invalid("list uploads", "identifier")
	}
	if maxBytes <= 0 {
		return nil, invalid("list uploads", "size limit")
	}
	if maxFiles <= 0 {
		return nil, invalid("list uploads", "file limit")
	}
	env := map[string]string{"ClientId": clientID, "FlowId": flowID, "MaxBytes": strconv.FormatInt(maxBytes, 10)}
	var uploads []Upload
	err := c.queryWithin(ctx, c.longTimeout(), "list uploads", identityTransfer, qUploads, env, func(line []byte) error {
		var row struct {
			VfsPath    string  `json:"VfsPath"`
			Path       string  `json:"Path"`
			StoredSize float64 `json:"StoredSize"`
			SHA256     *string `json:"SHA256"`
		}
		if err := decode("list uploads", line, &row); err != nil {
			return err
		}
		upload := Upload{VfsPath: row.VfsPath, Path: row.Path, Size: int64(row.StoredSize)}
		if row.SHA256 != nil && hashPattern.MatchString(strings.ToLower(*row.SHA256)) {
			upload.SHA256 = strings.ToLower(*row.SHA256)
		}
		uploads = append(uploads, upload)
		if len(uploads) > maxFiles {
			return errEnough
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return nil, err
	}
	return uploads, nil
}

// errEnough stops a listing that has reached its cap. It never leaves the package.
var errEnough = errors.New("enough rows")

// ReadUploads reads a batch of small uploads in one program call and gives each
// file to fn with its bytes. One call costs about a second of start-up, so
// reading a thousand small files one by one is slow; a batch of up to
// MaxBatchFiles files of at most SmallFileMax bytes needs one call. The query
// asks for SmallFileMax+1 bytes of every file, so a file that is longer than the
// size the listing gave shows as longer; the caller compares the length with the
// size. A file of the batch that the answer does not contain is not given to fn.
func (c *Client) ReadUploads(ctx context.Context, clientID, flowID string, batch []Upload, fn func(u Upload, data []byte) error) error {
	if !ValidClientID(clientID) || !ValidFlowID(flowID) {
		return invalid("read uploads", "identifier")
	}
	if len(batch) == 0 || len(batch) > MaxBatchFiles {
		return invalid("read uploads", "batch size")
	}
	byPath := make(map[string]Upload, len(batch))
	paths := make([]string, 0, len(batch))
	for _, u := range batch {
		if u.VfsPath == "" || u.Size < 0 || u.Size > SmallFileMax {
			return invalid("read uploads", "upload")
		}
		if _, dup := byPath[u.VfsPath]; dup {
			return invalid("read uploads", "duplicate upload")
		}
		byPath[u.VfsPath] = u
		paths = append(paths, u.VfsPath)
	}
	list, err := json.Marshal(paths)
	if err != nil || len(list) > maxBatchPaths {
		return invalid("read uploads", "path list")
	}
	env := map[string]string{
		"ClientId": clientID, "FlowId": flowID, "VfsPaths": string(list), "ChunkSize": strconv.Itoa(SmallFileMax + 1),
	}
	return c.query(ctx, "read uploads", identityTransfer, qBatch, env, func(line []byte) error {
		var row struct {
			VfsPath string `json:"VfsPath"`
			Chunk   string `json:"Chunk"`
		}
		if err := decode("read uploads", line, &row); err != nil {
			return err
		}
		u, ok := byPath[row.VfsPath]
		if !ok {
			return protocol("read uploads", "a file that is not in the batch")
		}
		data, err := base64.StdEncoding.DecodeString(row.Chunk)
		if err != nil {
			return protocol("read uploads", "a chunk is not valid base64")
		}
		delete(byPath, row.VfsPath)
		return fn(u, data)
	})
}

// FlowRef is a flow of a client as the server lists it.
type FlowRef struct {
	FlowID    string
	Created   time.Time
	Creator   string
	Artifacts []string
}

// FindFlows lists the newest flows of a client. The collector uses it to find a
// flow that it started and did not get an answer for (a crash between the start
// and the write of the flow id). The reader identity is used: the collector
// identity may not read flows.
func (c *Client) FindFlows(ctx context.Context, clientID string) ([]FlowRef, error) {
	if !ValidClientID(clientID) {
		return nil, invalid("find flows", "identifier")
	}
	var flows []FlowRef
	err := c.query(ctx, "find flows", identityReader, qFlowList, map[string]string{"ClientId": clientID}, func(line []byte) error {
		var row struct {
			SessionID string   `json:"session_id"`
			Created   float64  `json:"create_time"`
			Creator   string   `json:"creator"`
			Artifacts []string `json:"artifacts"`
		}
		if err := decode("find flows", line, &row); err != nil {
			return err
		}
		if !ValidFlowID(row.SessionID) {
			return nil
		}
		flows = append(flows, FlowRef{
			FlowID: row.SessionID, Created: time.UnixMicro(int64(row.Created)).UTC(), Creator: row.Creator, Artifacts: row.Artifacts,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return flows, nil
}

type chunkResult struct {
	data []byte
	err  error
}

// ReadUpload writes the bytes of one upload to w, in order, in bounded chunks.
// It reads exactly u.Size bytes: a chunk that is short gives ErrTruncated, and
// a chunk that is longer than asked gives ErrProtocol. Several chunks are read
// at the same time; w sees them in order.
func (c *Client) ReadUpload(ctx context.Context, clientID, flowID string, u Upload, w io.Writer) (int64, error) {
	if !ValidClientID(clientID) || !ValidFlowID(flowID) {
		return 0, invalid("read upload", "identifier")
	}
	if u.Size < 0 || u.VfsPath == "" {
		return 0, invalid("read upload", "upload")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	type pending struct {
		want int64
		ch   chan chunkResult
	}
	var queue []pending
	var next, written int64
	chunk := int64(c.chunkSize())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	for {
		for len(queue) < c.parallel() && next < u.Size {
			want := min(chunk, u.Size-next)
			ch := make(chan chunkResult, 1)
			queue = append(queue, pending{want: want, ch: ch})
			wg.Add(1)
			go func(offset, length int64) {
				defer wg.Done()
				data, err := c.readChunk(ctx, clientID, flowID, u.VfsPath, offset, length)
				ch <- chunkResult{data, err}
			}(next, want)
			next += want
		}
		if len(queue) == 0 {
			return written, nil
		}
		head := queue[0]
		queue = queue[1:]
		var result chunkResult
		select {
		case result = <-head.ch:
		case <-ctx.Done():
			return written, ctx.Err()
		}
		if result.err != nil {
			return written, result.err
		}
		switch {
		case int64(len(result.data)) < head.want:
			return written, &Error{Kind: KindTruncated, Op: "read upload"}
		case int64(len(result.data)) > head.want:
			return written, protocol("read upload", "a chunk is longer than asked")
		}
		n, err := w.Write(result.data)
		written += int64(n)
		if err != nil {
			return written, err
		}
	}
}

func (c *Client) readChunk(ctx context.Context, clientID, flowID, vfsPath string, offset, length int64) ([]byte, error) {
	env := map[string]string{
		"ClientId": clientID, "FlowId": flowID, "VfsPath": vfsPath,
		"Offset": strconv.FormatInt(offset, 10), "ChunkSize": strconv.FormatInt(length, 10),
	}
	var row struct {
		Chunk string `json:"Chunk"`
	}
	if err := c.one(ctx, "read upload", identityTransfer, qChunk, env, &row); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, &Error{Kind: KindTruncated, Op: "read upload"}
		}
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(row.Chunk)
	if err != nil {
		return nil, protocol("read upload", "a chunk is not valid base64")
	}
	return data, nil
}

// Results streams the rows of one result source of a flow, such as
// "Linux.Sys.Pslist" or "Generic.Collectors.File/Uploads". fn gets each row as
// JSON; the slice is only valid during the call.
func (c *Client) Results(ctx context.Context, clientID, flowID, artifact string, fn func(row json.RawMessage) error) error {
	if !ValidClientID(clientID) || !ValidFlowID(flowID) {
		return invalid("results", "identifier")
	}
	if artifact == "" || len(artifact) > 300 {
		return invalid("results", "artifact name")
	}
	env := map[string]string{"ClientId": clientID, "FlowId": flowID, "ArtifactName": artifact}
	return c.queryWithin(ctx, c.longTimeout(), "results", identityReader, qResults, env, func(line []byte) error {
		if !json.Valid(line) {
			return protocol("results", "a line is not valid JSON")
		}
		return fn(json.RawMessage(line))
	})
}
