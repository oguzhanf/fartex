package collector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	assets "github.com/oguzhanf/fartex/deploy/collector"
	"github.com/oguzhanf/fartex/internal/collector/vr"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

const testClientID = "C.0123456789abcdef"

func sum(data string) string {
	h := sha256.Sum256([]byte(data))
	return hex.EncodeToString(h[:])
}

// fakeFlow is a flow that the fake server holds.
type fakeFlow struct {
	ID        string
	Client    string
	Artifacts []string
	Created   time.Time
	Creator   string
}

// fakeFile is a file on the fake server. Content is what a read returns; Reported
// is the hash the server claims. They differ for a corrupted transfer.
type fakeFile struct {
	Upload  vr.Upload
	Content string
	// CutAt, when above zero, ends the read after that many bytes with ErrTruncated.
	CutAt int
}

type fakeVR struct {
	mu        sync.Mutex
	down      bool
	phase     vr.Phase
	flowState string
	status    string
	files     []fakeFile
	reported  int // FilesUploaded override; -1 means len(files)
	tables    map[string][]string
	artifacts []string
	clients   []vr.Endpoint

	starts       int
	cancels      int
	cancelErr    error
	statusErr    error // returned by FlowStatus
	artifactsErr error // returned by ArtifactNames
	findErr      error
	flows        []fakeFlow
	startHook    func(id string) // runs after the flow exists and before StartCollection returns
	batchCalls   int
	singleReads  int
	batchErr     error
	omitInBatch  map[string]bool
	block        map[string]bool // ReadUpload of these paths blocks until its context ends
	cancelled    []string
	reads        map[string]int
	afterRead    func(vfs string)
	startedWith  []vr.Profile
	// listedOnly are result names the flow reports although Results returns no rows.
	listedOnly []string
}

func newFakeVR() *fakeVR {
	return &fakeVR{phase: vr.PhaseFinished, reported: -1, reads: map[string]int{}, tables: map[string][]string{},
		artifacts: []string{"Generic.Collectors.File", "Linux.Sys.Pslist", "Linux.Network.Netstat", "Linux.Sys.Crontab",
			"Windows.Triage.Targets", "Windows.System.Pslist", "Windows.Network.Netstat", "Windows.System.TaskScheduler"}}
}

func (f *fakeVR) downErr() error {
	if f.down {
		return &vr.Error{Kind: vr.KindUnreachable, Op: "fake", Detail: "connection refused"}
	}
	return nil
}

func (f *fakeVR) setDown(v bool) { f.mu.Lock(); f.down = v; f.mu.Unlock() }
func (f *fakeVR) setPhase(p vr.Phase) {
	f.mu.Lock()
	f.phase = p
	f.mu.Unlock()
}

func (f *fakeVR) Ping(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.downErr()
}
func (f *fakeVR) ArtifactNames(ctx context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.artifactsErr != nil {
		return nil, f.artifactsErr
	}
	return f.artifacts, f.downErr()
}
func (f *fakeVR) ListClients(ctx context.Context) ([]vr.Endpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clients, f.downErr()
}
func (f *fakeVR) StartCollection(ctx context.Context, clientID string, p vr.Profile, l vr.Limits) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.downErr(); err != nil {
		return "", err
	}
	f.starts++
	f.startedWith = append(f.startedWith, p)
	id := "F.ABCDEF" + string(rune('0'+f.starts))
	f.flows = append(f.flows, fakeFlow{ID: id, Client: clientID, Artifacts: p.Artifacts, Created: time.Now(), Creator: "collector"})
	hook := f.startHook
	f.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	f.mu.Lock()
	return id, nil
}
func (f *fakeVR) FindFlows(ctx context.Context, clientID string) ([]vr.FlowRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.downErr(); err != nil {
		return nil, err
	}
	if f.findErr != nil {
		return nil, f.findErr
	}
	var list []vr.FlowRef
	for _, fl := range f.flows {
		if fl.Client == clientID {
			list = append(list, vr.FlowRef{FlowID: fl.ID, Created: fl.Created, Creator: fl.Creator, Artifacts: fl.Artifacts})
		}
	}
	return list, nil
}
func (f *fakeVR) FlowStatus(ctx context.Context, clientID, flowID string) (vr.FlowState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.downErr(); err != nil {
		return vr.FlowState{}, err
	}
	if f.statusErr != nil {
		return vr.FlowState{}, f.statusErr
	}
	state := vr.FlowState{FlowID: flowID, FilesUploaded: len(f.files)}
	for name, rows := range f.tables {
		if len(rows) > 0 { // Velociraptor lists only the result names that have rows
			state.Artifacts = append(state.Artifacts, name)
		}
	}
	state.Artifacts = append(state.Artifacts, f.listedOnly...)
	if f.reported >= 0 {
		state.FilesUploaded = f.reported
	}
	switch f.phase {
	case vr.PhaseWaiting:
		state.State, state.Started = "RUNNING", false
	case vr.PhaseRunning:
		state.State, state.Started = "IN_PROGRESS", true
	case vr.PhaseFinished:
		state.State = "FINISHED"
	case vr.PhaseLimit:
		state.State, state.Status = "ERROR", "Upload bytes 2000 exceeded limit 1000 for flow "+flowID+". Cancelling."
	case vr.PhaseError:
		state.State, state.Status = "ERROR", f.status
	}
	return state, nil
}
func (f *fakeVR) CancelFlow(ctx context.Context, clientID, flowID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancelErr != nil {
		return f.cancelErr
	}
	if err := f.downErr(); err != nil {
		return err
	}
	f.cancels++
	f.cancelled = append(f.cancelled, flowID)
	return nil
}
func (f *fakeVR) ListUploads(ctx context.Context, clientID, flowID string, maxBytes int64, maxFiles int) ([]vr.Upload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.downErr(); err != nil {
		return nil, err
	}
	var list []vr.Upload
	for _, file := range f.files {
		list = append(list, file.Upload)
		if len(list) > maxFiles {
			break
		}
	}
	return list, nil
}
func (f *fakeVR) ReadUpload(ctx context.Context, clientID, flowID string, u vr.Upload, w io.Writer) (int64, error) {
	f.mu.Lock()
	if err := f.downErr(); err != nil {
		f.mu.Unlock()
		return 0, err
	}
	f.reads[u.VfsPath]++
	f.singleReads++
	blocking := f.block[u.VfsPath]
	var file fakeFile
	for _, candidate := range f.files {
		if candidate.Upload.VfsPath == u.VfsPath {
			file = candidate
		}
	}
	hook := f.afterRead
	f.mu.Unlock()
	content := []byte(file.Content)
	if blocking {
		// A slow copy: write a little, then wait until the collector stops it.
		n, _ := w.Write(content[:min(len(content), 1)])
		<-ctx.Done()
		return int64(n), ctx.Err()
	}
	if file.CutAt > 0 {
		n, _ := w.Write(content[:file.CutAt])
		return int64(n), &vr.Error{Kind: vr.KindTruncated, Op: "read upload"}
	}
	n, err := w.Write(content)
	if err == nil && hook != nil {
		hook(u.VfsPath)
	}
	return int64(n), err
}
func (f *fakeVR) ReadUploads(ctx context.Context, clientID, flowID string, batch []vr.Upload, fn func(u vr.Upload, data []byte) error) error {
	f.mu.Lock()
	if err := f.downErr(); err != nil {
		f.mu.Unlock()
		return err
	}
	f.batchCalls++
	err := f.batchErr
	byPath := map[string]fakeFile{}
	for _, file := range f.files {
		byPath[file.Upload.VfsPath] = file
	}
	omit := f.omitInBatch
	hook := f.afterRead
	f.mu.Unlock()
	if err != nil {
		return err
	}
	for _, u := range batch {
		if omit[u.VfsPath] {
			continue
		}
		f.mu.Lock()
		f.reads[u.VfsPath]++
		f.mu.Unlock()
		file := byPath[u.VfsPath]
		content := []byte(file.Content)
		if file.CutAt > 0 {
			content = content[:file.CutAt]
		}
		if err := fn(u, content); err != nil {
			return err
		}
		if hook != nil {
			hook(u.VfsPath)
		}
	}
	return nil
}
func (f *fakeVR) Results(ctx context.Context, clientID, flowID, artifact string, fn func(json.RawMessage) error) error {
	f.mu.Lock()
	if err := f.downErr(); err != nil {
		f.mu.Unlock()
		return err
	}
	rows := f.tables[artifact]
	f.mu.Unlock()
	for _, row := range rows {
		if err := fn(json.RawMessage(row)); err != nil {
			return err
		}
	}
	return nil
}
func (f *fakeVR) readCount(vfs string) int { f.mu.Lock(); defer f.mu.Unlock(); return f.reads[vfs] }

func goodFile(vfs, path, content string) fakeFile {
	return fakeFile{Upload: vr.Upload{VfsPath: vfs, Path: path, Size: int64(len(content)), SHA256: sum(content)}, Content: content}
}

type rig struct {
	t       *testing.T
	db      *ledger.DB // owner: seeds and inspects
	wdb     *ledger.DB // the pool of the service role under test
	store   *evidence.Store
	dir     string
	vr      *fakeVR
	worker  *Worker
	caseID  string
	caseRef string
	end     ledger.Endpoint
	logMu   sync.Mutex
	logs    []string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	roles := ledgertest.OpenRoles(t)
	db := roles.Owner
	dir := filepath.Join(t.TempDir(), "evidence")
	store, err := evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := LoadProfiles(assets.Files)
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeVR()
	f.clients = []vr.Endpoint{{ClientID: testClientID, Hostname: "web-01", OS: "linux", LastSeen: time.Now(), Raw: json.RawMessage(`{}`)}}
	w := &Worker{DB: roles.Collector, Store: store, VR: f, Profiles: profiles, Name: "test", FlowPoll: 5 * time.Millisecond,
		PollInterval: 5 * time.Millisecond, MonitorEvery: 20 * time.Millisecond, MinRetry: 10 * time.Millisecond, MaxRetry: 40 * time.Millisecond, CancelPoll: 5 * time.Millisecond,
		Log: func(format string, args ...any) { t.Logf(format, args...) }}
	ctx := context.Background()
	operatorID := ledger.NewID()
	if _, err := db.Exec(ctx, `INSERT INTO operators (id, name) VALUES ($1, 'operator')`, operatorID); err != nil {
		t.Fatal(err)
	}
	c, err := db.CreateCase(ctx, operatorID, "operator", "Collect")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, db: db, wdb: roles.Collector, store: store, dir: dir, vr: f, worker: w, caseID: c.ID, caseRef: c.Ref}
	w.Log = func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		r.logMu.Lock()
		r.logs = append(r.logs, line)
		r.logMu.Unlock()
		t.Log(line)
	}
	if o := w.sync(ctx); o.err != nil {
		t.Fatal(o.err)
	}
	endpoints, _ := db.ListEndpoints(ctx)
	r.end = endpoints[0]
	return r
}

func (r *rig) request() ledger.Collection {
	r.t.Helper()
	limits := json.RawMessage(`{"timeout_seconds":900,"max_bytes":1073741824,"cpu_percent":25}`)
	col, _, err := r.db.CreateCollection(context.Background(), ledger.NewCollection{
		CaseID: r.caseID, EndpointID: r.end.ID, Profile: "triage-linux", Limits: limits, Actor: "operator"})
	if err != nil {
		r.t.Fatal(err)
	}
	return col
}

func (r *rig) get(id string) ledger.Collection {
	r.t.Helper()
	col, err := r.db.GetCollection(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return col
}

func (r *rig) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *rig) waitFor(id, status string) ledger.Collection {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if col := r.get(id); col.Status == status {
			return col
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.t.Fatalf("collection never reached %s; it is %s (%s)", status, r.get(id).Status, r.get(id).Message)
	return ledger.Collection{}
}

// storedFiles lists every regular file in the evidence store, relative to it.
func (r *rig) storedFiles() []string {
	var files []string
	_ = filepath.WalkDir(r.dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			rel, _ := filepath.Rel(r.dir, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files
}

// drive is one step of the worker: it looks at the flow once.
func (r *rig) drive(id string) outcome {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return r.worker.drive(ctx, id)
}

// run repeats drive until the collection does not wait any more.
func (r *rig) run(id string) outcome {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		o := r.worker.drive(ctx, id)
		if !o.poll {
			return o
		}
		select {
		case <-time.After(2 * time.Millisecond):
		case <-ctx.Done():
			r.t.Fatalf("the collection kept waiting: %s", r.get(id).Status)
		}
	}
}

// runJobs claims and runs every job of the kind that is due.
func (r *rig) runJobs(kind string) int {
	r.t.Helper()
	n := 0
	for {
		job, err := r.db.ClaimJob(context.Background(), []string{kind}, "test-jobs")
		if err != nil {
			r.t.Fatal(err)
		}
		if job == nil {
			return n
		}
		r.worker.runJob(context.Background(), job, "test-jobs")
		n++
	}
}

func (r *rig) logText() string {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	return strings.Join(r.logs, "\n")
}

// Review Focus 1: the endpoint is offline.
func TestOfflineEndpointWaitsAndCanBeCancelled(t *testing.T) {
	r := newRig(t)
	r.vr.setPhase(vr.PhaseWaiting)
	col := r.request()
	// One look at the flow: the collection waits and the job goes back to the queue.
	o := r.drive(col.ID)
	if o.err != nil || o.free || !o.poll || o.retryAfter <= 0 {
		t.Fatalf("outcome = %+v, want a poll that re-queues the job", o)
	}
	waiting := r.get(col.ID)
	if waiting.Status != ledger.StatusWaitingEndpoint || waiting.Message != "Waiting for the endpoint" || waiting.FlowID == nil {
		t.Fatalf("waiting = %+v", waiting)
	}
	if _, changed, err := r.db.CancelCollection(context.Background(), col.ID, "operator"); err != nil || !changed {
		t.Fatal(changed, err)
	}
	// The collect job stops without touching the collection; the flow cancel is its own job.
	if o := r.drive(col.ID); o.err != nil || o.free || o.poll {
		t.Fatalf("outcome after the cancel = %+v", o)
	}
	if n := r.runJobs(JobCancelPending); n != 1 {
		t.Fatalf("flow cancel jobs run = %d, want 1", n)
	}
	if r.vr.cancels != 1 {
		t.Errorf("flow cancels = %d, want 1: the flow must not stay on the server for a cancelled collection", r.vr.cancels)
	}
	if got := r.get(col.ID); got.Status != ledger.StatusCancelled {
		t.Errorf("status = %s, want cancelled (a worker must not overwrite a cancel)", got.Status)
	}
	if r.vr.starts != 1 {
		t.Errorf("flows started = %d, want 1", r.vr.starts)
	}
}

func TestOfflineEndpointExpiresWithAPlainMessage(t *testing.T) {
	r := newRig(t)
	r.vr.setPhase(vr.PhaseWaiting)
	col := r.request()
	r.worker.Now = func() time.Time { return time.Now().Add(16 * time.Minute) }
	if o := r.run(col.ID); o.err != nil || o.free {
		t.Fatalf("outcome = %+v", o)
	}
	if n := r.runJobs(JobCancelPending); n != 1 {
		t.Fatalf("flow cancel jobs run = %d, want 1", n)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusExpired || !strings.Contains(got.Message, "did not connect within 15 minutes") || got.FinishedAt == nil {
		t.Fatalf("collection = %+v", got)
	}
	if r.vr.cancels != 1 {
		t.Errorf("flow cancels = %d, want 1", r.vr.cancels)
	}
	// The endpoint and profile are free again.
	if _, created, err := r.db.CreateCollection(context.Background(), ledger.NewCollection{
		CaseID: r.caseID, EndpointID: r.end.ID, Profile: "triage-linux", Limits: col.Limits, Actor: "operator"}); err != nil || !created {
		t.Errorf("a new request after expiry: created=%v err=%v", created, err)
	}
}

// Review Focus 2: hostile data from the endpoint stays data.
func TestHostileEndpointDataIsStoredAsData(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	hostileHost := "evil'); DROP TABLE cases;--<img src=x onerror=alert(1)>\x00‮"
	r.vr.clients = []vr.Endpoint{{ClientID: "C.aaaabbbbccccdddd", Hostname: hostileHost, OS: "Linux", LastSeen: time.Now(), Raw: json.RawMessage(`{"fqdn":"a\u0000b"}`)}}
	if o := r.worker.sync(ctx); o.err != nil {
		t.Fatal(o.err)
	}
	endpoints, _ := r.db.ListEndpoints(ctx)
	found := false
	for _, e := range endpoints {
		if strings.Contains(e.Hostname, "DROP TABLE cases") && strings.Contains(e.Hostname, "<img src=x") {
			found = true
			if e.OS != "linux" || strings.ContainsRune(e.Hostname, 0) {
				t.Errorf("endpoint = %+v", e)
			}
		}
	}
	if !found {
		t.Fatalf("the hostile host name was not stored as data: %+v", endpoints)
	}

	hostilePath := "../../../etc/cron.d/x'; SELECT 1 --\n\"$(rm -rf /)\"<script>alert(1)</script>\x00"
	vfs := "/clients/" + testClientID + "/collections/F.1/uploads/" + hostilePath
	r.vr.files = []fakeFile{goodFile(vfs, hostilePath, "payload bytes")}
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.waitFor(col.ID, ledger.StatusDone)
	_ = got
	hash := sum("payload bytes")
	want := "sha256/" + hash[:2] + "/" + hash[2:4] + "/" + hash
	for _, file := range r.storedFiles() {
		if strings.HasPrefix(file, "tmp/") {
			t.Errorf("temporary file left behind: %s", file)
			continue
		}
		if file != want {
			t.Errorf("a file was stored at %q, want only %q: no path may come from the endpoint", file, want)
		}
	}
	reader, err := r.store.Open(ctx, hash)
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	var name string
	var source []byte
	if err := r.db.QueryRow(ctx, `SELECT original_name, source FROM evidence WHERE case_id = $1`, r.caseID).Scan(&name, &source); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(name, "SELECT 1 --") || strings.ContainsRune(name, 0) {
		t.Errorf("original_name = %q: the text must be kept as data, without NUL", name)
	}
	var parsed map[string]any
	if err := json.Unmarshal(source, &parsed); err != nil {
		t.Fatalf("the source is not valid JSON: %v", err)
	}
}

// Review Focus 3: a transfer that is cut, or a hash that does not match.
func TestCutOrCorruptedTransferStoresNothingAndEndsPartial(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	good := goodFile("/up/good", "/var/log/auth.log", "good content")
	corrupt := goodFile("/up/corrupt", "/etc/passwd", "the real bytes")
	corrupt.Content = "tampered bytes" // same length class, different hash
	corrupt.Upload.Size = int64(len(corrupt.Content))
	cut := goodFile("/up/cut", "/var/log/syslog", "a long file that stops early")
	cut.CutAt = 6
	r.vr.files = []fakeFile{good, corrupt, cut}
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial {
		t.Fatalf("status = %s (%s), want partial", got.Status, got.Message)
	}
	if !strings.Contains(got.Message, "Partly collected") || !strings.Contains(got.Message, "1 of 3") || !strings.Contains(got.Message, "2 failed") {
		t.Errorf("message = %q, want a count and a reason", got.Message)
	}
	if got.Stats.FilesDone != 1 || got.Stats.FilesFailed != 2 || got.Stats.FilesTotal != 3 {
		t.Errorf("stats = %+v", got.Stats)
	}
	if n := r.count(`SELECT count(*) FROM evidence WHERE case_id = $1`, r.caseID); n != 1 {
		t.Errorf("evidence rows = %d, want only the good file", n)
	}
	for _, bad := range []string{"tampered bytes", "a long fi"} {
		if _, err := r.store.Open(ctx, sum(bad)); err == nil {
			t.Errorf("bytes that failed verification can be opened: %q", bad)
		}
	}
	for _, file := range r.storedFiles() {
		if strings.HasPrefix(file, "tmp/") {
			t.Errorf("temporary file left behind: %s", file)
		}
	}
	files, _ := r.db.CollectionFiles(ctx, col.ID)
	for _, key := range []string{fileKey("/up/corrupt"), fileKey("/up/cut")} {
		if files[key].Status != "failed" || files[key].Reason == "" {
			t.Errorf("%s = %+v, want failed with a reason", key, files[key])
		}
	}
	if files[fileKey("/up/corrupt")].Reason == files[fileKey("/up/cut")].Reason {
		t.Errorf("the two failures have the same reason; they differ")
	}
}

// Review Focus 4: the collector stops in the middle and starts again.
func TestRestartResumesFromTheStoredFlowWithoutDuplicates(t *testing.T) {
	r := newRig(t)
	r.vr.files = []fakeFile{
		goodFile("/up/a", "/etc/a", "alpha"), goodFile("/up/b", "/etc/b", "bravo"), goodFile("/up/c", "/etc/c", "charlie"),
	}
	col := r.request()
	ctx, crash := context.WithCancel(context.Background())
	r.vr.mu.Lock()
	r.vr.afterRead = func(vfs string) {
		if vfs == "/up/b" {
			crash() // the process dies right after the second file was received
		}
	}
	r.vr.mu.Unlock()
	o := r.worker.drive(ctx, col.ID)
	if o.err == nil {
		t.Fatalf("the interrupted run reported success: %+v", o)
	}
	mid := r.get(col.ID)
	if mid.Status != ledger.StatusTransferring || mid.FlowID == nil {
		t.Fatalf("after the crash: %+v", mid)
	}
	flowBefore := *mid.FlowID

	r.vr.mu.Lock()
	r.vr.afterRead = nil
	r.vr.mu.Unlock()
	// A new process: new worker, same ledger and store.
	second := &Worker{DB: r.wdb, Store: r.store, VR: r.vr, Profiles: r.worker.Profiles, Name: "second", FlowPoll: 5 * time.Millisecond, Log: r.worker.Log}
	if o := second.drive(context.Background(), col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	final := r.get(col.ID)
	if final.Status != ledger.StatusDone || *final.FlowID != flowBefore {
		t.Fatalf("final = %+v", final)
	}
	if r.vr.starts != 1 {
		t.Errorf("flows started = %d, want 1: a restart must not start a second collection", r.vr.starts)
	}
	if n := r.count(`SELECT count(*) FROM evidence WHERE case_id = $1`, r.caseID); n != 3 {
		t.Errorf("evidence rows = %d, want 3", n)
	}
	if n := r.count(`SELECT count(*) FROM custody_events`); n != 3 {
		t.Errorf("custody entries = %d, want 3 (one received each, no duplicate_add)", n)
	}
	if got := r.vr.readCount("/up/a"); got != 1 {
		t.Errorf("file a was read %d times, want 1", got)
	}
	if final.Stats.FilesDone != 3 {
		t.Errorf("stats = %+v", final.Stats)
	}
}

// Review Focus 5: Velociraptor is down.
func TestJobsWaitAndRetryWithBackoffWhileVelociraptorIsDown(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", "alpha")}
	r.vr.setDown(true)
	col := r.request()

	var delays []time.Duration
	for i := 0; i < 3; i++ {
		var job *ledger.Job
		deadline := time.Now().Add(2 * time.Second)
		for job == nil && time.Now().Before(deadline) {
			job, _ = r.db.ClaimJob(ctx, []string{JobCollect}, "test-1")
			time.Sleep(5 * time.Millisecond)
		}
		if job == nil {
			t.Fatalf("attempt %d: the job did not come back", i)
		}
		if job.Attempts != 1 {
			t.Errorf("attempt %d: attempts = %d; waiting for a service must not use up attempts", i, job.Attempts)
		}
		r.worker.runJob(ctx, job, "test-1")
		var status string
		var runAfter, lockedAt *time.Time
		if err := r.db.QueryRow(ctx, `SELECT status, run_after, locked_at FROM jobs WHERE id = $1`, job.ID).Scan(&status, &runAfter, &lockedAt); err != nil {
			t.Fatal(err)
		}
		if status != "queued" {
			t.Fatalf("attempt %d: job status = %s, want queued", i, status)
		}
		delays = append(delays, time.Until(*runAfter))
		if got := r.get(col.ID); got.Status != ledger.StatusQueued {
			t.Errorf("collection status = %s while the service is down, want queued", got.Status)
		}
	}
	if r.vr.starts != 0 {
		t.Errorf("flows started = %d while down", r.vr.starts)
	}
	if !(delays[2] > delays[0]) {
		t.Errorf("retry delays %v do not grow", delays)
	}

	r.vr.setDown(false)
	r.worker.resetBackoff(col.ID)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if job, _ := r.db.ClaimJob(ctx, []string{JobCollect}, "test-2"); job != nil {
			r.worker.runJob(ctx, job, "test-2")
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := r.get(col.ID); got.Status != ledger.StatusDone {
		t.Fatalf("after the service came back: %s (%s)", got.Status, got.Message)
	}
	// Cases and evidence stay readable meanwhile (nothing in the ledger depends on Velociraptor).
	if _, err := r.db.GetCase(ctx, r.caseID); err != nil {
		t.Error(err)
	}
}

func TestMonitorRecordsWhetherVelociraptorAnswers(t *testing.T) {
	r := newRig(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	go func() { defer close(done); r.worker.Run(ctx) }()
	waitState := func(want bool) ledger.CollectorState {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if s, err := r.db.GetCollectorState(ctx); err == nil && s.Reachable == want && s.Heartbeat != nil {
				return s
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("collector state never became reachable=%v", want)
		return ledger.CollectorState{}
	}
	up := waitState(true)
	r.vr.setDown(true)
	down := waitState(false)
	if !down.Since.After(*up.Since) {
		t.Errorf("since did not move when the service went away: %v then %v", up.Since, down.Since)
	}
	r.vr.setDown(false)
	waitState(true)
	// A reader that sees nothing (a missing right answers with an empty list) is not "reachable".
	r.vr.mu.Lock()
	r.vr.artifacts = nil
	r.vr.mu.Unlock()
	waitState(false)
	stop()
	<-done
	// The sync job ran and filled the endpoint list.
	if n := r.count(`SELECT count(*) FROM endpoints`); n < 1 {
		t.Errorf("endpoints = %d", n)
	}
}

// Review Focus 6: the byte limit was reached.
func TestByteLimitKeepsVerifiedFilesAndSaysSo(t *testing.T) {
	r := newRig(t)
	r.vr.setPhase(vr.PhaseLimit)
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", "alpha")}
	r.vr.reported = 1
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial || got.Message != "The collection reached its size limit. 1 of 1 files were stored." {
		t.Fatalf("collection = %s: %s", got.Status, got.Message)
	}
	if n := r.count(`SELECT count(*) FROM evidence WHERE case_id = $1`, r.caseID); n != 1 {
		t.Errorf("evidence rows = %d, want the one verified file", n)
	}
}

func TestEvidenceCarriesItsSourceAndTables(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/passwd", "root:x:0:0")}
	r.vr.tables["Linux.Sys.Pslist"] = []string{`{"Pid":1,"Name":"init"}`, `{"Pid":2,"Name":"kthreadd"}`}
	r.vr.tables["Linux.Network.Netstat/TCP4"] = []string{`{"Laddr.Port":22}`} // a source of a multi-source artifact
	r.vr.tables["Linux.Sys.Crontab/CronTabs"] = nil                           // empty: no evidence
	r.vr.tables["Generic.Collectors.File/Uploads"] = []string{`{"Path":"x"}`} // not a profile table: not stored
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	final := r.get(col.ID)
	if final.Status != ledger.StatusDone {
		t.Fatalf("status = %s (%s)", final.Status, final.Message)
	}
	rows, err := r.db.Query(ctx, `SELECT kind, original_name, source FROM evidence WHERE case_id = $1 ORDER BY original_name`, r.caseID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	kinds := map[string]map[string]any{}
	for rows.Next() {
		var kind, name string
		var source []byte
		if err := rows.Scan(&kind, &name, &source); err != nil {
			t.Fatal(err)
		}
		var parsed map[string]any
		if err := json.Unmarshal(source, &parsed); err != nil {
			t.Fatal(err)
		}
		kinds[name] = parsed
		parsed["_kind"] = kind
		for key, want := range map[string]any{"collector": "velociraptor", "endpoint": "web-01", "flow_id": *final.FlowID, "collection_id": col.ID} {
			if parsed[key] != want {
				t.Errorf("%s source.%s = %v, want %v", kind, key, parsed[key], want)
			}
		}
	}
	file, table, netstat := kinds["/etc/passwd"], kinds["Linux.Sys.Pslist.jsonl"], kinds["Linux.Network.Netstat.TCP4.jsonl"]
	if file == nil || table == nil || netstat == nil || len(kinds) != 3 {
		t.Fatalf("evidence = %v, want the file and two tables (the empty table and the file listing are not stored)", kinds)
	}
	if file["_kind"] != "collected_file" || table["_kind"] != "collected_table" || netstat["_kind"] != "collected_table" {
		t.Errorf("kinds = %v", kinds)
	}
	if netstat["artifact"] != "Linux.Network.Netstat" || netstat["result_source"] != "Linux.Network.Netstat/TCP4" {
		t.Errorf("netstat source = %v", netstat)
	}
	if file["original_path"] != "/etc/passwd" || file["reported_sha256"] != sum("root:x:0:0") || file["hash_source"] != "velociraptor-server" {
		t.Errorf("file source = %v", file)
	}
	if table["artifact"] != "Linux.Sys.Pslist" || table["rows"] != float64(2) {
		t.Errorf("table source = %v", table)
	}
	want := `{"Pid":1,"Name":"init"}` + "\n" + `{"Pid":2,"Name":"kthreadd"}` + "\n"
	reader, err := r.store.Open(ctx, sum(want))
	if err != nil {
		t.Fatalf("the table is not stored under its hash: %v", err)
	}
	data, _ := io.ReadAll(reader)
	reader.Close()
	if string(data) != want {
		t.Errorf("table content = %q", data)
	}
	if final.Stats.FilesDone != 3 || final.Stats.BytesDone != int64(len("root:x:0:0")+len(want)+len(`{"Laddr.Port":22}`)+1) {
		t.Errorf("stats = %+v", final.Stats)
	}
}

func TestCancelDuringTransferStopsBeforeTheNextFile(t *testing.T) {
	r := newRig(t)
	// Files above the batch size are read one at a time, so the cancel can come between them.
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/a", strings.Repeat("a", vr.SmallFileMax+1)), goodFile("/up/b", "/etc/b", strings.Repeat("b", vr.SmallFileMax+1))}
	col := r.request()
	r.vr.mu.Lock()
	r.vr.afterRead = func(vfs string) {
		r.db.CancelCollection(context.Background(), col.ID, "operator")
	}
	r.vr.mu.Unlock()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	if got := r.get(col.ID); got.Status != ledger.StatusCancelled {
		t.Errorf("status = %s, want cancelled", got.Status)
	}
	if n := r.count(`SELECT count(*) FROM evidence`); n > 1 {
		t.Errorf("evidence rows = %d: the cancelled collection kept storing files", n)
	}
	if got := r.vr.readCount("/up/b"); got != 0 {
		t.Errorf("file b was read after the cancel")
	}
}

func TestAnEmptyUploadListIsNotTrusted(t *testing.T) {
	r := newRig(t)
	r.vr.files = nil
	r.vr.reported = 3 // the flow says it uploaded 3 files; the listing shows none
	col := r.request()
	o := r.run(col.ID)
	if o.err == nil {
		t.Fatalf("outcome = %+v: an empty list for a flow with uploads must be an error", o)
	}
	if got := r.get(col.ID); got.Status == ledger.StatusDone || got.Status == ledger.StatusPartial {
		t.Errorf("collection ended as %s on an empty listing", got.Status)
	}
}

func TestRefusedFlowCancelIsAnError(t *testing.T) {
	r := newRig(t)
	r.vr.setPhase(vr.PhaseWaiting)
	col := r.request()
	r.drive(col.ID)
	r.vr.mu.Lock()
	r.vr.cancelErr = &vr.Error{Kind: vr.KindRefused, Op: "cancel flow"}
	r.vr.mu.Unlock()
	r.db.CancelCollection(context.Background(), col.ID, "operator")
	job, _ := r.db.ClaimJob(context.Background(), []string{JobCancelPending}, "test-jobs")
	if job == nil {
		t.Fatal("no cancel job was queued")
	}
	o := r.worker.cancelPending(context.Background(), job)
	if o.err == nil || o.free {
		t.Fatalf("outcome = %+v: a refused cancel must make the job fail and retry, not complete", o)
	}
}

// Security review item 12: text from the endpoint or from the collection service
// is not put in the message that the analyst reads. The detail goes to the log.
func TestEndpointErrorFailsTheCollectionWithAFixedMessage(t *testing.T) {
	r := newRig(t)
	r.vr.setPhase(vr.PhaseError)
	r.vr.status = "Artifact failed: boom\x00 <b>x</b> secret-looking detail"
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusFailed || !strings.Contains(got.Message, "The endpoint reported an error") {
		t.Errorf("collection = %s: %q", got.Status, got.Message)
	}
	if strings.Contains(got.Message, "boom") || strings.Contains(got.Message, "secret") || strings.Contains(got.Message, "<b>") {
		t.Errorf("the message repeats text from the endpoint: %q", got.Message)
	}
	if !strings.Contains(r.logText(), "boom") {
		t.Errorf("the detail is not in the collector log: %q", r.logText())
	}
}

func TestPermissionErrorFailsFastWithAClearMessage(t *testing.T) {
	r := newRig(t)
	col := r.request()
	r.worker.VR = permissionDenied{r.vr}
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusFailed || !strings.Contains(got.Message, "not allowed") {
		t.Errorf("collection = %s: %q", got.Status, got.Message)
	}
}

type permissionDenied struct{ *fakeVR }

func (permissionDenied) StartCollection(ctx context.Context, clientID string, p vr.Profile, l vr.Limits) (string, error) {
	return "", &vr.Error{Kind: vr.KindPermission, Op: "collect"}
}

func TestProfileParametersReachVelociraptor(t *testing.T) {
	r := newRig(t)
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	if len(r.vr.startedWith) != 1 || r.vr.startedWith[0].Artifacts[0] != "Generic.Collectors.File" {
		t.Fatalf("started with %+v", r.vr.startedWith)
	}
	if r.vr.startedWith[0].Parameters["Generic.Collectors.File"]["Root"] != "/" {
		t.Errorf("the Linux profile must set Root to /")
	}
}

func TestOverlongJobFailureEndsTheCollection(t *testing.T) {
	r := newRig(t)
	col := r.request()
	job, err := r.db.ClaimJob(context.Background(), []string{JobCollect}, "w")
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	job.Attempts = ledger.MaxJobAttempts
	r.vr.mu.Lock()
	r.vr.phase = 99 // an unknown state is an error of this attempt
	r.vr.mu.Unlock()
	r.worker.runJob(context.Background(), job, "w")
	got := r.get(col.ID)
	if got.Status != ledger.StatusFailed || got.Message != ledger.MessageJobExhausted {
		t.Errorf("collection = %s: %q", got.Status, got.Message)
	}
	if n := r.count(`SELECT count(*) FROM jobs WHERE id = $1 AND status = 'failed'`, job.ID); n != 1 {
		t.Errorf("the job is not failed")
	}
	if n := r.count(`SELECT count(*) FROM audit_log WHERE action = 'collection.failed' AND object_id = $1`, col.ID); n != 1 {
		t.Errorf("audit rows = %d, want 1", n)
	}
}

// A result name that the flow lists but whose rows cannot be read is a failed
// table, not an empty one: the collection must not end as done.
func TestAListedTableWithNoRowsEndsPartial(t *testing.T) {
	r := newRig(t)
	r.vr.files = []fakeFile{goodFile("/up/a", "/etc/passwd", "root:x:0:0")}
	r.vr.listedOnly = []string{"Linux.Sys.Pslist"} // listed in artifacts_with_results, but Results yields nothing
	col := r.request()
	if o := r.run(col.ID); o.err != nil {
		t.Fatal(o.err)
	}
	got := r.get(col.ID)
	if got.Status != ledger.StatusPartial || !strings.Contains(got.Message, "Partly collected") || got.Stats.FilesFailed != 1 || got.Stats.FilesDone != 1 {
		t.Fatalf("collection = %s %q %+v, want partial with one failed table", got.Status, got.Message, got.Stats)
	}
	files, _ := r.db.CollectionFiles(context.Background(), col.ID)
	if f := files[tableKey("Linux.Sys.Pslist")]; f.Status != "failed" || !strings.Contains(f.Reason, "no rows") {
		t.Errorf("table = %+v", f)
	}
	if n := r.count(`SELECT count(*) FROM evidence WHERE kind = 'collected_table'`); n != 0 {
		t.Errorf("table evidence rows = %d", n)
	}
}
