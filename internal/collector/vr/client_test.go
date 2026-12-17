package vr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunner stands in for the velociraptor binary. It records every argument
// list and answers with what handle returns for the query text.
type fakeRunner struct {
	mu     sync.Mutex
	calls  [][]string
	handle func(query string, env map[string]string, w io.Writer) (string, error)
}

func (f *fakeRunner) Run(ctx context.Context, args []string, stdout io.Writer) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	f.mu.Unlock()
	if f.handle == nil {
		return "", nil
	}
	return f.handle(queryOf(args), envOf(args), stdout)
}

func (f *fakeRunner) recorded() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.calls...)
}

func queryOf(args []string) string { return args[len(args)-1] }

func envOf(args []string) map[string]string {
	env := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--env" {
			name, value, _ := strings.Cut(args[i+1], "=")
			env[name] = value
		}
	}
	return env
}

func identityOf(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--api_config" {
			return args[i+1]
		}
	}
	return ""
}

const goodClient = "C.0123456789abcdef"
const goodFlow = "F.DCEHJO69RK08E"

func newTestClient(r Runner) *Client {
	return &Client{Runner: r, KeyDir: "/keys", ChunkSize: 4, Parallel: 2}
}

func lines(w io.Writer, rows ...string) {
	for _, row := range rows {
		fmt.Fprintln(w, row)
	}
}

// hostile values for every field that can come from a user, an endpoint or the ledger.
var hostile = []string{
	`x"; SELECT * FROM info() --`,
	"line\nbreak' OR 1=1 --",
	`{{ .Env }} $(rm -rf /) ` + "`id`" + ` <script>alert(1)</script>`,
	`../../etc/passwd\x00`,
}

// TestNoValueReachesQueryText: every method sends one of the constant query
// texts. A value that a user, an endpoint or the ledger can influence travels
// only as an --env parameter.
func TestNoValueReachesQueryText(t *testing.T) {
	for _, bad := range hostile {
		runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
			switch query {
			case qClients:
				lines(w, `{"client_id":"`+goodClient+`","fqdn":`+strconv.Quote(bad)+`,"os":"linux","last_seen_at":1797069000000000}`)
			case qCollect:
				lines(w, `{"FlowId":"`+goodFlow+`"}`)
			case qFlow:
				lines(w, `{"session_id":"`+goodFlow+`","state":"FINISHED","status":"","start_time":1,"total_uploaded_files":1,"total_uploaded_bytes":2,"total_collected_rows":0,"artifacts_with_results":[]}`)
			case qCancel:
				lines(w, `{"Cancelled":{"flow_id":"`+goodFlow+`"}}`)
			case qUploads:
				lines(w, `{"VfsPath":`+strconv.Quote(bad)+`,"Path":`+strconv.Quote(bad)+`,"StoredSize":4,"SHA256":"`+strings.Repeat("a", 64)+`"}`)
			case qChunk:
				lines(w, `{"Chunk":"`+base64.StdEncoding.EncodeToString([]byte("abcd"))+`"}`)
			case qResults:
				lines(w, `{"a":1}`)
			}
			return "", nil
		}}
		c := newTestClient(runner)
		ctx := context.Background()
		profile := Profile{
			Artifacts:  []string{"Generic.Collectors.File"},
			Parameters: map[string]map[string]string{"Generic.Collectors.File": {"Root": bad, bad: bad}},
		}
		_, _ = c.ListClients(ctx)
		_, _ = c.StartCollection(ctx, goodClient, profile, Limits{TimeoutSeconds: 9, MaxBytes: 99, CPUPercent: 5})
		_, _ = c.FlowStatus(ctx, goodClient, goodFlow)
		_ = c.CancelFlow(ctx, goodClient, goodFlow)
		uploads, _ := c.ListUploads(ctx, goodClient, goodFlow, 1<<20, 100)
		upload := Upload{VfsPath: bad, Path: bad, Size: 8, SHA256: strings.Repeat("a", 64)}
		if len(uploads) > 0 {
			upload = uploads[0]
		}
		var sink bytes.Buffer
		_, _ = c.ReadUpload(ctx, goodClient, goodFlow, upload, &sink)
		_ = c.Results(ctx, goodClient, goodFlow, "Artifact/"+bad, func(json.RawMessage) error { return nil })
		_ = c.Results(ctx, goodClient, goodFlow, bad, func(json.RawMessage) error { return nil })

		// Hostile identifiers are refused before any process starts.
		before := len(runner.recorded())
		for _, id := range []string{bad, "C." + bad} {
			if _, err := c.FlowStatus(ctx, id, goodFlow); !errors.Is(err, ErrInvalid) {
				t.Errorf("client id %q: err = %v, want ErrInvalid", id, err)
			}
			if _, err := c.FlowStatus(ctx, goodClient, id); !errors.Is(err, ErrInvalid) {
				t.Errorf("flow id %q: err = %v, want ErrInvalid", id, err)
			}
			if err := c.CancelFlow(ctx, id, goodFlow); !errors.Is(err, ErrInvalid) {
				t.Errorf("cancel with client id %q: err = %v", id, err)
			}
		}
		if after := len(runner.recorded()); after != before {
			t.Errorf("a process started for an invalid identifier (%d calls before, %d after)", before, after)
		}

		allowed := map[string]bool{}
		for _, q := range allQueries {
			allowed[q] = true
		}
		calls := runner.recorded()
		if len(calls) < 7 {
			t.Fatalf("only %d calls were made; every method should run once", len(calls))
		}
		for _, args := range calls {
			query := queryOf(args)
			if !allowed[query] {
				t.Fatalf("a query that is not one of the constants was sent: %q", query)
			}
			for _, value := range append([]string{bad}, goodClient, goodFlow) {
				if value != "" && strings.Contains(query, value) {
					t.Fatalf("value %q is inside the query text %q", value, query)
				}
			}
		}
	}
}

func TestQueryConstantsHaveNoFormatting(t *testing.T) {
	for _, q := range allQueries {
		if strings.Contains(q, "%") || strings.Contains(q, "{{") {
			t.Errorf("query text looks formatted: %q", q)
		}
	}
}

func TestEachMethodUsesItsIdentity(t *testing.T) {
	runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		switch query {
		case qCollect:
			lines(w, `{"FlowId":"`+goodFlow+`"}`)
		case qFlow:
			lines(w, `{"session_id":"`+goodFlow+`","state":"FINISHED","status":"","start_time":1,"total_uploaded_files":0,"total_uploaded_bytes":0,"total_collected_rows":0,"artifacts_with_results":[]}`)
		case qCancel:
			lines(w, `{"Cancelled":{"flow_id":"`+goodFlow+`"}}`)
		case qChunk:
			lines(w, `{"Chunk":""}`)
		}
		return "", nil
	}}
	c := newTestClient(runner)
	ctx := context.Background()
	want := map[string]string{
		qPing: "/keys/reader.yaml", qClients: "/keys/reader.yaml", qFlow: "/keys/reader.yaml", qResults: "/keys/reader.yaml",
		qCollect: "/keys/collector.yaml", qCancel: "/keys/collector.yaml",
		qUploads: "/keys/transfer.yaml", qChunk: "/keys/transfer.yaml",
	}
	_ = c.Ping(ctx)
	_, _ = c.ListClients(ctx)
	_, _ = c.StartCollection(ctx, goodClient, Profile{Artifacts: []string{"Linux.Sys.Pslist"}}, Limits{})
	_, _ = c.FlowStatus(ctx, goodClient, goodFlow)
	_ = c.CancelFlow(ctx, goodClient, goodFlow)
	_, _ = c.ListUploads(ctx, goodClient, goodFlow, 10, 10)
	_, _ = c.ReadUpload(ctx, goodClient, goodFlow, Upload{VfsPath: "fs:/x", Size: 0}, io.Discard)
	_, _ = c.ReadUpload(ctx, goodClient, goodFlow, Upload{VfsPath: "fs:/x", Size: 3, SHA256: strings.Repeat("a", 64)}, io.Discard)
	_ = c.Results(ctx, goodClient, goodFlow, "A", func(json.RawMessage) error { return nil })
	seen := map[string]bool{}
	for _, args := range runner.recorded() {
		query := queryOf(args)
		seen[query] = true
		if got := identityOf(args); got != want[query] {
			t.Errorf("query %q ran with identity %q, want %q", query, got, want[query])
		}
	}
	for query := range want {
		if !seen[query] {
			t.Errorf("no call used query %q", query)
		}
	}
}

func TestJSONLinesWithMalformedLine(t *testing.T) {
	runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		lines(w, `{"client_id":"`+goodClient+`","fqdn":"h","os":"linux","last_seen_at":1}`, `this is not json`, `{"client_id":"`+goodClient+`"}`)
		return "", nil
	}}
	endpoints, err := newTestClient(runner).ListClients(context.Background())
	if !errors.Is(err, ErrProtocol) {
		t.Fatalf("err = %v, want ErrProtocol", err)
	}
	if endpoints != nil {
		t.Errorf("a failed listing must return no endpoints, got %v", endpoints)
	}
	if strings.Contains(err.Error(), "this is not json") {
		t.Errorf("the error repeats endpoint-derived output: %v", err)
	}
}

func TestListClientsSkipsInvalidIdentifiersAndKeepsText(t *testing.T) {
	runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		lines(w,
			`{"client_id":"`+goodClient+`","fqdn":"web-01\n<b>","os":"windows","last_seen_at":1797069000000000}`,
			`{"client_id":"C.x\"; DROP","fqdn":"evil","os":"linux","last_seen_at":1}`)
		return "", nil
	}}
	endpoints, err := newTestClient(runner).ListClients(context.Background())
	if err != nil || len(endpoints) != 1 {
		t.Fatalf("endpoints = %v, err = %v", endpoints, err)
	}
	if endpoints[0].Hostname != "web-01\n<b>" || endpoints[0].OS != "windows" || endpoints[0].LastSeen.UnixMicro() != 1797069000000000 {
		t.Errorf("endpoint = %+v", endpoints[0])
	}
}

func TestReadUploadStopsAtItsSize(t *testing.T) {
	content := []byte("0123456789")
	runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		offset, _ := strconv.Atoi(env["Offset"])
		length, _ := strconv.Atoi(env["ChunkSize"])
		end := min(offset+length, len(content))
		lines(w, `{"Chunk":"`+base64.StdEncoding.EncodeToString(content[min(offset, end):end])+`"}`)
		return "", nil
	}}
	c := newTestClient(runner)
	var out bytes.Buffer
	n, err := c.ReadUpload(context.Background(), goodClient, goodFlow, Upload{VfsPath: "fs:/f", Path: "/f", Size: 10}, &out)
	if err != nil || n != 10 || out.String() != "0123456789" {
		t.Fatalf("n = %d, err = %v, out = %q", n, err, out.String())
	}
	if calls := len(runner.recorded()); calls != 3 {
		t.Errorf("chunk calls = %d, want 3 (4+4+2 bytes)", calls)
	}
	for _, args := range runner.recorded() {
		if size, _ := strconv.Atoi(envOf(args)["ChunkSize"]); size > 4 || size < 1 {
			t.Errorf("chunk size %d is outside 1..4", size)
		}
	}
}

func TestReadUploadDetectsCutAndExcess(t *testing.T) {
	short := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		lines(w, `{"Chunk":"`+base64.StdEncoding.EncodeToString([]byte("ab"))+`"}`) // always 2 bytes, 4 were asked
		return "", nil
	}}
	_, err := newTestClient(short).ReadUpload(context.Background(), goodClient, goodFlow, Upload{VfsPath: "fs:/f", Size: 8}, io.Discard)
	if !errors.Is(err, ErrTruncated) {
		t.Errorf("a short chunk: err = %v, want ErrTruncated", err)
	}
	long := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		lines(w, `{"Chunk":"`+base64.StdEncoding.EncodeToString([]byte("abcdefgh"))+`"}`)
		return "", nil
	}}
	var out bytes.Buffer
	n, err := newTestClient(long).ReadUpload(context.Background(), goodClient, goodFlow, Upload{VfsPath: "fs:/f", Size: 8}, &out)
	if !errors.Is(err, ErrProtocol) || n > 8 {
		t.Errorf("a long chunk: n = %d, err = %v, want ErrProtocol and at most 8 bytes", n, err)
	}
}

func TestSubprocessFailureIsTypedAndLeaksNoKeyMaterial(t *testing.T) {
	secret := "MIIEpQIBAAKCAQEAw5BVfdhKUug5bHHf2keFYDSlV6O+A0UsOLSekDU1cHsgX2cUq3wxg"
	stderr := "velociraptor: error: query: rpc error: code = Unavailable desc = connection error\n" +
		"-----BEGIN RSA PRIVATE KEY-----\n" + secret + "\n-----END RSA PRIVATE KEY-----\n"
	cases := []struct {
		stderr string
		want   error
	}{
		{stderr, ErrUnreachable},
		{"velociraptor: error: query: rpc error: code = PermissionDenied desc = Permission denied: User fartex-reader requires permission ANY_QUERY\n-----BEGIN RSA PRIVATE KEY-----\n" + secret, ErrPermission},
		{"velociraptor: error: something else\n" + secret, ErrFailed},
	}
	for _, tc := range cases {
		runner := &fakeRunner{handle: func(string, map[string]string, io.Writer) (string, error) {
			return tc.stderr, errors.New("exit status 1")
		}}
		err := newTestClient(runner).Ping(context.Background())
		if !errors.Is(err, tc.want) {
			t.Errorf("err = %v, want kind %v", err, tc.want)
		}
		if text := err.Error(); strings.Contains(text, "PRIVATE KEY") || strings.Contains(text, secret[:30]) || strings.Contains(text, "BEGIN") {
			t.Errorf("the error leaks key material: %q", text)
		}
	}
}

func TestTimeoutIsTyped(t *testing.T) {
	runner := &fakeRunner{handle: func(string, map[string]string, io.Writer) (string, error) { return "", nil }}
	blocking := RunnerFunc(func(ctx context.Context, args []string, w io.Writer) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	_ = runner
	c := newTestClient(blocking)
	c.Timeout = 30 * time.Millisecond
	err := c.Ping(context.Background())
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	// A cancelled caller is not reported as a service timeout.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Timeout = time.Minute
	if err := c.Ping(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled context: err = %v, want context.Canceled", err)
	}
}

func TestCancelFlowRefusedIsAnError(t *testing.T) {
	runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		lines(w, `{"Cancelled":null}`)
		return "", nil
	}}
	if err := newTestClient(runner).CancelFlow(context.Background(), goodClient, goodFlow); !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want ErrRefused", err)
	}
}

func TestFlowStatusPhases(t *testing.T) {
	cases := []struct {
		row   string
		phase Phase
	}{
		{`"state":"RUNNING","status":"","start_time":0`, PhaseWaiting},
		{`"state":"RUNNING","status":"","start_time":5`, PhaseRunning},
		{`"state":"IN_PROGRESS","status":"","start_time":5`, PhaseRunning},
		{`"state":"FINISHED","status":"","start_time":5`, PhaseFinished},
		{`"state":"ERROR","status":"Cancelled by VQL query","start_time":5`, PhaseCancelled},
		{`"state":"ERROR","status":"Upload bytes 10 exceeded limit 5 for flow F.DCEHJO69RK08E. Cancelling.","start_time":5`, PhaseLimit},
		{`"state":"ERROR","status":"boom","start_time":5`, PhaseError},
		{`"state":"SOMETHING","status":"","start_time":5`, PhaseUnknown},
	}
	for _, tc := range cases {
		runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
			lines(w, `{"session_id":"`+goodFlow+`",`+tc.row+`,"total_uploaded_files":2,"total_uploaded_bytes":9,"total_collected_rows":4,"artifacts_with_results":["A/B"]}`)
			return "", nil
		}}
		state, err := newTestClient(runner).FlowStatus(context.Background(), goodClient, goodFlow)
		if err != nil || state.Phase() != tc.phase || state.FilesUploaded != 2 || state.BytesUploaded != 9 || len(state.Artifacts) != 1 {
			t.Errorf("%s: state = %+v phase %v err %v, want phase %v", tc.row, state, state.Phase(), err, tc.phase)
		}
	}
	empty := &fakeRunner{}
	if _, err := newTestClient(empty).FlowStatus(context.Background(), goodClient, goodFlow); !errors.Is(err, ErrNotFound) {
		t.Errorf("no row: err = %v, want ErrNotFound", err)
	}
}

func TestListUploadsRequiresAHash(t *testing.T) {
	runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		lines(w, `{"VfsPath":"fs:/a","Path":"/a","StoredSize":3,"SHA256":null}`)
		return "", nil
	}}
	uploads, err := newTestClient(runner).ListUploads(context.Background(), goodClient, goodFlow, 100, 10)
	if err != nil || len(uploads) != 1 || uploads[0].SHA256 != "" {
		t.Fatalf("uploads = %+v err = %v: a missing hash must be reported as empty, not guessed", uploads, err)
	}
}

func TestExecRunnerRunsWithoutAShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix program")
	}
	var out bytes.Buffer
	// If a shell read this argument, it would run the command inside it.
	stderr, err := ExecRunner{Binary: "printf"}.Run(context.Background(), []string{"%s", "$(echo shell) `echo shell`; echo shell"}, &out)
	if err != nil || out.String() != "$(echo shell) `echo shell`; echo shell" || stderr != "" {
		t.Fatalf("out = %q stderr = %q err = %v", out.String(), stderr, err)
	}
	if _, err := (ExecRunner{Binary: "false"}).Run(context.Background(), nil, io.Discard); err == nil {
		t.Error("a failing program must return an error")
	}
	if _, err := (ExecRunner{Binary: "/does/not/exist"}).Run(context.Background(), nil, io.Discard); err == nil {
		t.Error("a missing program must return an error")
	}
}

// Velociraptor ignores a query variable named Artifact: flow_results then
// returns no rows and no error. The variable must have another name. This was
// found in the real stack, not by a unit test, so the name is pinned here.
func TestResultsQueryDoesNotUseTheReservedVariableName(t *testing.T) {
	runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		io.WriteString(w, `{"Pid":1}`+"\n")
		return "", nil
	}}
	c := &Client{Runner: runner, KeyDir: "/keys"}
	rows := 0
	err := c.Results(context.Background(), "C.0123456789abcdef", "F.ABCDEF123", "Linux.Network.Netstat/TCP4", func(json.RawMessage) error { rows++; return nil })
	if err != nil || rows != 1 {
		t.Fatalf("rows = %d err = %v", rows, err)
	}
	args := runner.recorded()[0]
	env := envOf(args)
	if _, bad := env["Artifact"]; bad {
		t.Error("the query variable is named Artifact; Velociraptor ignores that name and returns no rows")
	}
	if env["ArtifactName"] != "Linux.Network.Netstat/TCP4" || !strings.Contains(queryOf(args), "artifact=ArtifactName") {
		t.Errorf("env = %v, query = %s", env, queryOf(args))
	}
}
