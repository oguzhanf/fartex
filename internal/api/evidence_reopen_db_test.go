package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// Keep only the test schema and evidence directory across API instances.
// A fresh login avoids relying on the lifetime of the earlier session.
func (f *dbFixture) reopenEvidence() {
	f.t.Helper()
	if err := f.store.Close(); err != nil {
		f.t.Fatal(err)
	}
	config := f.apiDB.Config()
	f.apiDB.Close()
	pool, err := pgxpool.NewWithConfig(f.t.Context(), config)
	if err != nil {
		f.t.Fatal("could not reopen API database pool")
	}
	f.t.Cleanup(pool.Close)
	f.apiDB = &ledger.DB{Pool: pool}
	f.store, err = evidence.NewStore(f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	f.service = &auth.Service{Store: f.apiDB}
	f.server = NewServer(f.apiDB, portalDir(f.t), time.Now())
	f.server.MarkMigrationsApplied(2)
	f.server.SetBackend(Backend{Auth: f.service, Ledger: f.apiDB, Evidence: f.store})
	f.cookie = f.signIn()
}

func TestEvidenceReopen(t *testing.T) {
	f := newDBFixture(t)
	defer func() { f.store.Close() }()
	c := f.createCase("Persistence")
	caseID := c["id"].(string)
	data := []byte("synthetic payload")
	item := decodeJSON(t, f.upload(caseID, "", `filename="sample.bin"`, data))
	path := "/api/v1/evidence/" + item["id"].(string)
	f.reopenEvidence()
	if status, got := f.getJSON("/api/v1/cases/" + caseID); status != 200 || got["ref"] != c["ref"] || got["title"] != c["title"] {
		t.Fatal("case did not survive reopening")
	}
	if status, got := f.getJSON(path); status != 200 || got["id"] != item["id"] || got["case_id"] != caseID ||
		got["sha256"] != sha(data) || got["size_bytes"] != float64(len(data)) || got["original_name"] != "sample.bin" {
		t.Fatal("evidence identity changed across reopening")
	}
	if r := f.do("GET", path+"/content", nil, ""); r.Code != 200 || !bytes.Equal(r.Body.Bytes(), data) {
		t.Fatal("reopened evidence did not match the upload")
	}
	_, before := f.getJSON(path + "/custody")
	if before["chain_valid"] != true || before["legacy"] != false || before["file_verified_at"] == nil || before["file_verify_failed_at"] != nil {
		t.Fatal("expected a completed verification before damage")
	}
	stored := filepath.Join(f.dir, evidence.StoredPath(sha(data)))
	if err := os.Chmod(stored, 0o600); err != nil {
		t.Fatal(err)
	}
	data[0] ^= 1 // Same length, different digest.
	if err := os.WriteFile(stored, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.reopenEvidence()
	r := f.do("GET", path+"/content", nil, "")
	assertError(t, r, http.StatusConflict, "integrity")
	if bytes.Contains(r.Body.Bytes(), data) || r.Header().Get("Content-Disposition") != "" {
		t.Fatal("damaged file was offered as a download")
	}
	f.reopenEvidence()
	_, after := f.getJSON(path + "/custody")
	events := after["items"].([]any)
	if len(events) != 3 || after["chain_valid"] != true || after["file_verified_at"] != before["file_verified_at"] ||
		after["file_verify_failed_at"] == nil || after["file_verify_failed_at"] != events[2].(map[string]any)["at"] {
		t.Fatal("expected both the original success and the later failed check after reopening")
	}
	for i, action := range []string{"received", "read", "verify_failed"} {
		event := events[i].(map[string]any)
		if event["action"] != action || event["case_id"] != caseID || event["evidence_id"] != item["id"] {
			t.Fatalf("unexpected custody event at index %d", i)
		}
	}
	detail := events[0].(map[string]any)["detail"].(map[string]any)
	for _, key := range []string{"sha256", "size_bytes", "kind", "original_name"} {
		if detail[key] != item[key] {
			t.Errorf("received entry disagrees with upload on %s", key)
		}
	}
}

func TestEvidenceReopenCustodyDamage(t *testing.T) {
	f := newDBFixture(t)
	defer func() { f.store.Close() }()
	caseID := f.createCase("Custody")["id"].(string)
	id := decodeJSON(t, f.upload(caseID, "", `filename="sample.bin"`, []byte("fixture")))["id"].(string)
	path := "/api/v1/evidence/" + id
	if r := f.do("GET", path+"/content", nil, ""); r.Code != 200 {
		t.Fatal("expected a successful read")
	}
	_, before := f.getJSON(path + "/custody")
	if before["chain_valid"] != true || len(before["items"].([]any)) != 2 {
		t.Fatal("expected a consistent two-entry record")
	}
	// A missing tail leaves a valid prefix. Only the audit anchor distinguishes
	// it from a record which never contained the completed read.
	const removeTail = `DELETE FROM custody_events WHERE evidence_id = $1 AND action = 'read'`
	ctx := t.Context()
	if _, err := f.db.Exec(ctx, removeTail, id); err == nil {
		t.Fatal("append-only trigger accepted deletion")
	}
	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "ALTER TABLE custody_events DISABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if tag, err := tx.Exec(ctx, removeTail, id); err != nil || tag.RowsAffected() != 1 {
		t.Fatal("could not simulate loss of exactly one custody entry")
	}
	if _, err := tx.Exec(ctx, "ALTER TABLE custody_events ENABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.reopenEvidence()
	status, after := f.getJSON(path + "/custody")
	if status != 200 || after["chain_valid"] != false || len(after["items"].([]any)) != 1 {
		t.Fatal("reopened API did not flag the missing custody tail")
	}
}

type evidenceZeroStream struct{}

func (evidenceZeroStream) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestEvidenceReopenGiB(t *testing.T) {
	if os.Getenv("FARTEX_TEST_GIB") != "1" {
		t.Skip("set FARTEX_TEST_GIB=1 with at least 1 GiB free in the test temp directory")
	}
	const size = 1 << 30
	f := newDBFixture(t)
	defer func() { f.store.Close() }()
	caseID := f.createCase("Large stream")["id"].(string)
	frame, contentType := uploadBody("", `filename="generated.bin"`, []byte{0})
	head, tail, _ := bytes.Cut(frame, []byte{0})
	input := sha256.New()
	payload := io.TeeReader(io.LimitReader(evidenceZeroStream{}, size), input)
	request := newRequestWithCookie(f, "POST", "/api/v1/cases/"+caseID+"/evidence")
	request.Header.Set(requestHeader, "1")
	request.Header.Set("Content-Type", contentType)
	request.ContentLength = int64(len(frame) - 1 + size)
	request.Body = io.NopCloser(io.MultiReader(bytes.NewReader(head), payload, bytes.NewReader(tail)))
	response := serve(f, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("1 GiB upload returned %d", response.Code)
	}
	item := decodeJSON(t, response)
	want := hex.EncodeToString(input.Sum(nil))
	if item["sha256"] != want || item["size_bytes"] != float64(size) {
		t.Fatal("upload hash or size differs from generated stream")
	}
	f.reopenEvidence()
	path := "/api/v1/evidence/" + item["id"].(string)
	listener := f.start(0, 0)
	res, err := f.httpDo("GET", path+"/content", nil, nil)
	if err != nil {
		t.Fatal("could not download generated stream")
	}
	output := sha256.New()
	n, err := io.Copy(output, res.Body)
	res.Body.Close()
	listener.Close() // Wait for the post-send custody transaction.
	if err != nil || res.StatusCode != 200 || res.ContentLength != size || n != size ||
		res.Header.Get("X-Fartex-SHA256") != want || hex.EncodeToString(output.Sum(nil)) != want {
		t.Fatal("download hash or size differs from generated stream")
	}
	_, report := f.getJSON(path + "/custody")
	events := report["items"].([]any)
	if len(events) != 2 || report["chain_valid"] != true || report["file_verified_at"] == nil {
		t.Fatal("missing verification for streamed download")
	}
	entry := events[1].(map[string]any)
	detail := entry["detail"].(map[string]any)
	if entry["action"] != "read" || detail["outcome"] != "completed" || detail["bytes_sent"] != float64(size) {
		t.Fatal("streamed read was not recorded as complete")
	}
}
