package vr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Security review item 2: a timeout is its own kind, and long operations have
// their own, longer, bounded limit.
func TestLongOperationsHaveALongerBoundedTimeout(t *testing.T) {
	slow := RunnerFunc(func(ctx context.Context, args []string, w io.Writer) (string, error) {
		select {
		case <-time.After(250 * time.Millisecond):
		case <-ctx.Done():
			return "", ctx.Err()
		}
		switch queryOf(args) {
		case qUploads:
			lines(w, `{"VfsPath":"fs:/a","Path":"/a","StoredSize":3,"SHA256":null}`)
		case qResults:
			lines(w, `{"a":1}`)
		case qFlow:
			lines(w, `{"session_id":"`+goodFlow+`","state":"FINISHED","status":"","start_time":1}`)
		}
		return "", nil
	})
	c := newTestClient(slow)
	c.Timeout = 60 * time.Millisecond
	c.LongTimeout = 5 * time.Second
	ctx := context.Background()
	if _, err := c.FlowStatus(ctx, goodClient, goodFlow); !errors.Is(err, ErrTimeout) {
		t.Errorf("a short call that takes too long: err = %v, want ErrTimeout", err)
	}
	if uploads, err := c.ListUploads(ctx, goodClient, goodFlow, 100, 10); err != nil || len(uploads) != 1 {
		t.Errorf("the upload listing must get the long timeout: %v %v", uploads, err)
	}
	rows := 0
	if err := c.Results(ctx, goodClient, goodFlow, "A", func(json.RawMessage) error { rows++; return nil }); err != nil || rows != 1 {
		t.Errorf("reading results must get the long timeout: rows=%d err=%v", rows, err)
	}

	// The long timeout is a bound, not a removal of the bound.
	blocked := RunnerFunc(func(ctx context.Context, args []string, w io.Writer) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	c = newTestClient(blocked)
	c.Timeout = 20 * time.Millisecond
	c.LongTimeout = 80 * time.Millisecond
	started := time.Now()
	if _, err := c.ListUploads(ctx, goodClient, goodFlow, 100, 10); !errors.Is(err, ErrTimeout) {
		t.Errorf("a stuck listing: err = %v, want ErrTimeout", err)
	}
	if err := c.Results(ctx, goodClient, goodFlow, "A", func(json.RawMessage) error { return nil }); !errors.Is(err, ErrTimeout) {
		t.Errorf("stuck results: err = %v, want ErrTimeout", err)
	}
	if time.Since(started) > 2*time.Second {
		t.Errorf("the long timeout did not bound the call")
	}
	if (&Client{}).longTimeout() <= (&Client{}).timeout() {
		t.Errorf("the default long timeout must be longer than the default timeout")
	}
}

// Security review item 3: the upload listing is bounded in memory. The client
// reads at most maxFiles+1 rows and stops the program.
func TestListUploadsStopsAtTheCap(t *testing.T) {
	var written atomic.Int64
	runner := RunnerFunc(func(ctx context.Context, args []string, w io.Writer) (string, error) {
		for i := 0; i < 1000; i++ {
			_, err := io.WriteString(w, `{"VfsPath":"fs:/f`+strconv.Itoa(i)+`","Path":"/f","StoredSize":1,"SHA256":null}`+"\n")
			if err != nil {
				return "", err // the reader went away: the program is stopped
			}
			written.Add(1)
		}
		return "", nil
	})
	c := newTestClient(runner)
	uploads, err := c.ListUploads(context.Background(), goodClient, goodFlow, 100, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(uploads) != 6 {
		t.Fatalf("got %d rows, want maxFiles+1 = 6: the caller must learn that there are more, and memory stays bounded", len(uploads))
	}
	if _, err := c.ListUploads(context.Background(), goodClient, goodFlow, 100, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a cap of zero: err = %v, want ErrInvalid", err)
	}
}

func TestPhaseUsesExactServerStringsOnly(t *testing.T) {
	flow := goodFlow
	cases := []struct {
		status string
		phase  Phase
	}{
		{"Cancelled by VQL query", PhaseCancelled},
		{"Upload bytes 2000 exceeded limit 1000 for flow " + flow + ". Cancelling.", PhaseLimit},
		// Text that an endpoint can influence must not decide the phase.
		{"Artifact failed: file 'cancelled' exceeded limit", PhaseError},
		{"Error: Cancelled by VQL query (really)", PhaseError},
		{"x Cancelled by VQL query", PhaseError},
		{"Upload bytes 2000 exceeded limit 1000 for flow F.OTHER. Cancelling.", PhaseError},
		{"Upload bytes 2000 exceeded limit 1000 for flow " + flow + ". Cancelling. and more", PhaseError},
		{"Upload bytes x exceeded limit 1000 for flow " + flow + ". Cancelling.", PhaseError},
	}
	for _, tc := range cases {
		state := FlowState{FlowID: flow, State: "ERROR", Status: tc.status, Started: true}
		if got := state.Phase(); got != tc.phase {
			t.Errorf("status %q: phase %v, want %v", tc.status, got, tc.phase)
		}
	}
}

// Security review item 3: one query reads many small files.
func TestReadUploadsReadsABatchInOneCall(t *testing.T) {
	var calls atomic.Int64
	contents := map[string]string{"fs:/a": "alpha", "fs:/b": "bravo-bravo", "fs:/c": ""}
	runner := RunnerFunc(func(ctx context.Context, args []string, w io.Writer) (string, error) {
		calls.Add(1)
		if queryOf(args) != qBatch {
			t.Errorf("query = %q, want the constant batch query", queryOf(args))
		}
		env := envOf(args)
		var paths []string
		if err := json.Unmarshal([]byte(env["VfsPaths"]), &paths); err != nil {
			t.Errorf("VfsPaths is not a JSON list: %v", err)
		}
		if size, _ := strconv.Atoi(env["ChunkSize"]); size != SmallFileMax+1 {
			t.Errorf("ChunkSize = %d, want SmallFileMax+1 so that excess data is seen", size)
		}
		for _, p := range paths {
			lines(w, `{"VfsPath":`+strconv.Quote(p)+`,"Chunk":"`+base64.StdEncoding.EncodeToString([]byte(contents[p]))+`"}`)
		}
		return "", nil
	})
	c := newTestClient(runner)
	batch := []Upload{{VfsPath: "fs:/a", Size: 5}, {VfsPath: "fs:/b", Size: 11}, {VfsPath: "fs:/c", Size: 0}}
	got := map[string]string{}
	err := c.ReadUploads(context.Background(), goodClient, goodFlow, batch, func(u Upload, data []byte) error {
		got[u.VfsPath] = string(data)
		return nil
	})
	if err != nil || calls.Load() != 1 {
		t.Fatalf("err = %v, calls = %d, want one call", err, calls.Load())
	}
	for path, want := range contents {
		if got[path] != want {
			t.Errorf("%s = %q, want %q", path, got[path], want)
		}
	}
}

func TestReadUploadsRefusesWhatItCannotBound(t *testing.T) {
	c := newTestClient(RunnerFunc(func(ctx context.Context, args []string, w io.Writer) (string, error) {
		t.Error("a process started for a refused batch")
		return "", nil
	}))
	ctx := context.Background()
	noop := func(Upload, []byte) error { return nil }
	var many []Upload
	for i := 0; i <= MaxBatchFiles; i++ {
		many = append(many, Upload{VfsPath: "fs:/x" + strconv.Itoa(i), Size: 1})
	}
	for name, batch := range map[string][]Upload{
		"too many files": many,
		"a big file":     {{VfsPath: "fs:/big", Size: SmallFileMax + 1}},
		"negative size":  {{VfsPath: "fs:/neg", Size: -1}},
		"no path":        {{VfsPath: "", Size: 1}},
		"empty batch":    nil,
		"long paths":     {{VfsPath: "fs:/" + strings.Repeat("x", 200<<10), Size: 1}},
	} {
		if err := c.ReadUploads(ctx, goodClient, goodFlow, batch, noop); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestReadUploadsRejectsAFileThatIsNotInTheBatch(t *testing.T) {
	c := newTestClient(RunnerFunc(func(ctx context.Context, args []string, w io.Writer) (string, error) {
		lines(w, `{"VfsPath":"fs:/other","Chunk":""}`)
		return "", nil
	}))
	err := c.ReadUploads(context.Background(), goodClient, goodFlow, []Upload{{VfsPath: "fs:/a", Size: 0}}, func(Upload, []byte) error { return nil })
	if !errors.Is(err, ErrProtocol) {
		t.Fatalf("err = %v, want ErrProtocol", err)
	}
}

// Security review item 6: find a flow that was started before a crash.
func TestFindFlowsUsesTheReaderAndAConstantQuery(t *testing.T) {
	runner := &fakeRunner{handle: func(query string, env map[string]string, w io.Writer) (string, error) {
		lines(w,
			`{"session_id":"F.AAAA1","create_time":1797000000000000,"creator":"collector","artifacts":["A","B"]}`,
			`{"session_id":"F.AAAA2","create_time":1797000100000000,"creator":"InterrogationService","artifacts":["Generic.Client.Info"]}`,
			`{"session_id":"bad id","create_time":1,"creator":"collector","artifacts":["A"]}`)
		return "", nil
	}}
	flows, err := newTestClient(runner).FindFlows(context.Background(), goodClient)
	if err != nil {
		t.Fatal(err)
	}
	if len(flows) != 2 || flows[0].FlowID != "F.AAAA1" || flows[0].Creator != "collector" || len(flows[0].Artifacts) != 2 ||
		!flows[0].Created.Equal(time.UnixMicro(1797000000000000)) {
		t.Fatalf("flows = %+v: a row without a valid flow id must be left out", flows)
	}
	calls := runner.recorded()
	if len(calls) != 1 || queryOf(calls[0]) != qFlowList || identityOf(calls[0]) != "/keys/reader.yaml" {
		t.Fatalf("calls = %v", calls)
	}
	if _, err := newTestClient(runner).FindFlows(context.Background(), "C.x y"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a bad client id: err = %v", err)
	}
}

// On Velociraptor 0.77.4 a flow that reaches its upload limit ends as ERROR with
// the status "Cancelled" (checked live), and its counters show that the limit
// was reached. A flow that is cancelled for another reason has a different
// status, so the status alone does not say "limit": the counters decide.
func TestACancelledFlowAtItsUploadLimitIsALimitStop(t *testing.T) {
	flow := goodFlow
	cases := []struct {
		name  string
		state FlowState
		phase Phase
	}{
		{"at the limit", FlowState{FlowID: flow, State: "ERROR", Status: "Cancelled", Started: true, MaxUploadBytes: 1048576, BytesUploaded: 1050444}, PhaseLimit},
		{"exactly at the limit", FlowState{FlowID: flow, State: "ERROR", Status: "Cancelled", Started: true, MaxUploadBytes: 100, BytesUploaded: 100}, PhaseLimit},
		{"below the limit", FlowState{FlowID: flow, State: "ERROR", Status: "Cancelled", Started: true, MaxUploadBytes: 1048576, BytesUploaded: 10}, PhaseError},
		{"no limit known", FlowState{FlowID: flow, State: "ERROR", Status: "Cancelled", Started: true, BytesUploaded: 5000}, PhaseError},
		{"other text at the limit", FlowState{FlowID: flow, State: "ERROR", Status: "Cancelled by someone", Started: true, MaxUploadBytes: 10, BytesUploaded: 50}, PhaseError},
	}
	for _, tc := range cases {
		if got := tc.state.Phase(); got != tc.phase {
			t.Errorf("%s: phase %v, want %v", tc.name, got, tc.phase)
		}
	}
}

func TestFlowStatusReadsTheUploadLimitOfTheFlow(t *testing.T) {
	runner := RunnerFunc(func(ctx context.Context, args []string, w io.Writer) (string, error) {
		lines(w, `{"session_id":"`+goodFlow+`","state":"ERROR","status":"Cancelled","start_time":5,"total_uploaded_bytes":1050444,"max_upload_bytes":1048576}`)
		return "", nil
	})
	state, err := newTestClient(runner).FlowStatus(context.Background(), goodClient, goodFlow)
	if err != nil {
		t.Fatal(err)
	}
	if state.MaxUploadBytes != 1048576 || state.Phase() != PhaseLimit {
		t.Errorf("state = %+v, phase %v", state, state.Phase())
	}
}
