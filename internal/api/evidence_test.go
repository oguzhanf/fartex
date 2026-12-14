package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/oguzhanf/fartex/internal/evidence"
)

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestUploadHostileFileNamesStayData(t *testing.T) {
	f := newDBFixture(t)
	c := f.createCase("Hostile names")
	caseID := c["id"].(string)

	cases := []struct {
		label string
		param string // the filename parameter exactly as the client sends it
		want  string // original_name in the response
	}{
		{"path traversal", `filename="../../etc/passwd"`, "../../etc/passwd"},
		{"traversal and script", `filename="../../x<script>.txt"`, "../../x<script>.txt"},
		{"windows path", `filename="..\\..\\boot.ini"`, `..\..\boot.ini`},
		{"newline (RFC 2231)", `filename*=UTF-8''..%2F..%2Fx%3Cscript%3E%0A`, `../../x<script>\u000a`},
		{"right-to-left override", "filename=\"evil\u202etxt.exe\"", `evil\u202etxt.exe`},
		{"zero-width space", "filename=\"a\u200bb\"", `a\u200bb`},
		{"NUL byte", `filename*=UTF-8''a%00b`, "a�b"},
		{"no name", ``, ""},
		{"long name", `filename="` + strings.Repeat("é", 1500) + `"`, strings.Repeat("é", 512)},
	}
	for i, tc := range cases {
		content := []byte(fmt.Sprintf("content %d: %s", i, tc.label))
		param := tc.param
		if param == "" {
			param = `x="y"`
		}
		response := f.upload(caseID, "", param, content)
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: upload = %d %s", tc.label, response.Code, response.Body)
		}
		body := decodeJSON(t, response)
		if body["original_name"] != tc.want {
			t.Errorf("%s: original_name = %q, want %q", tc.label, body["original_name"], tc.want)
		}
		if body["sha256"] != sha(content) || body["duplicate"] != false || body["kind"] != "file" {
			t.Errorf("%s: body = %v", tc.label, body)
		}
		if raw := response.Body.String(); strings.Contains(raw, "<script>") {
			t.Errorf("%s: a raw <script> tag is in the JSON: %s", tc.label, raw)
		}
		// The name read back is the same.
		_, item := f.getJSON("/api/v1/evidence/" + body["id"].(string))
		if item["original_name"] != tc.want {
			t.Errorf("%s: stored name = %q, want %q", tc.label, item["original_name"], tc.want)
		}
	}

	// Every stored file is named by its hash and nothing else, and no
	// directory was created from a file name.
	hashPath := regexp.MustCompile(`^sha256/[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f]{64}$`)
	files := f.storedFiles()
	if len(files) != len(cases) {
		t.Errorf("%d stored files, want %d: %v", len(files), len(cases), files)
	}
	for _, file := range files {
		if !hashPath.MatchString(file) {
			t.Errorf("stored path %q is not a hash path", file)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.dir), "etc")); err == nil {
		t.Error("a directory was created outside the store")
	}
}

func TestUploadDuplicateReturnsExistingItem(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Duplicates")["id"].(string)
	content := []byte("the same file")
	first := f.upload(caseID, "", `filename="a.txt"`, content)
	second := f.upload(caseID, "", `filename="b.txt"`, content)
	if first.Code != http.StatusCreated || second.Code != http.StatusOK {
		t.Fatalf("statuses = %d, %d; want 201, 200", first.Code, second.Code)
	}
	one, two := decodeJSON(t, first), decodeJSON(t, second)
	if one["duplicate"] != false || two["duplicate"] != true || one["id"] != two["id"] || two["original_name"] != "a.txt" {
		t.Fatalf("first = %v\nsecond = %v", one, two)
	}
	_, list := f.getJSON("/api/v1/cases/" + caseID + "/evidence")
	if items := list["items"].([]any); len(items) != 1 {
		t.Fatalf("%d evidence items, want 1", len(items))
	}
	_, custody := f.getJSON("/api/v1/evidence/" + one["id"].(string) + "/custody")
	items := custody["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["action"] != "received" || items[1].(map[string]any)["action"] != "duplicate_add" || custody["chain_valid"] != true {
		t.Fatalf("custody = %v", custody)
	}
	if files := f.storedFiles(); len(files) != 1 {
		t.Fatalf("stored files = %v, want one", files)
	}
}

func TestUploadKindAndErrors(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Kinds")["id"].(string)

	response := f.upload(caseID, "disk-image", `filename="d.dd"`, []byte("disk"))
	if body := decodeJSON(t, response); response.Code != 201 || body["kind"] != "disk-image" {
		t.Fatalf("kind: %d %v", response.Code, body)
	}
	assertError(t, f.upload(caseID, "bad kind!", `filename="d"`, []byte("x")), 400, "bad_kind")

	// No file part.
	empty := []byte("--" + multipartBoundary + "\r\nContent-Disposition: form-data; name=\"other\"\r\n\r\nv\r\n--" + multipartBoundary + "--\r\n")
	assertError(t, f.do("POST", "/api/v1/cases/"+caseID+"/evidence", empty, "multipart/form-data; boundary="+multipartBoundary), 400, "no_file")
	// Not multipart.
	assertError(t, f.do("POST", "/api/v1/cases/"+caseID+"/evidence", []byte("raw"), "text/plain"), 400, "bad_request")
	// Unknown case: refused before the body is read.
	assertError(t, f.upload("00000000-0000-4000-8000-000000000001", "", `filename="a"`, []byte("x")), 404, "not_found")
	assertError(t, f.upload("nope", "", `filename="a"`, []byte("x")), 404, "not_found")
}

func TestUploadOverLimitIs413AndStoresNothing(t *testing.T) {
	f := newDBFixture(t)
	f.server.SetBackend(Backend{Auth: f.service, Ledger: f.db, Evidence: f.store, MaxUploadBytes: 1000})
	caseID := f.createCase("Limits")["id"].(string)
	assertError(t, f.upload(caseID, "", `filename="big"`, bytes.Repeat([]byte("x"), 1001)), 413, "too_large")
	if files := f.storedFiles(); len(files) != 0 {
		t.Fatalf("an over-limit upload left files: %v", files)
	}
	if n := f.count(`SELECT count(*) FROM evidence`); n != 0 {
		t.Fatalf("%d evidence rows after a refused upload", n)
	}
	// Exactly the limit is accepted.
	if response := f.upload(caseID, "", `filename="ok"`, bytes.Repeat([]byte("y"), 1000)); response.Code != http.StatusCreated {
		t.Fatalf("a file of exactly the limit = %d %s", response.Code, response.Body)
	}
}

func TestInterruptedUploadLeavesNothing(t *testing.T) {
	f := newDBFixture(t)
	listener := f.start(5*time.Second, 5*time.Second)
	caseID := f.createCase("Interrupted")["id"].(string)

	conn, err := net.Dial("tcp", strings.TrimPrefix(listener.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	head := fmt.Sprintf("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"cut.bin\"\r\n\r\n", multipartBoundary)
	partial := head + strings.Repeat("A", 200000) // far less than the announced length
	fmt.Fprintf(conn, "POST /api/v1/cases/%s/evidence HTTP/1.1\r\nHost: %s\r\nCookie: %s=%s\r\n%s: 1\r\nContent-Type: multipart/form-data; boundary=%s\r\nContent-Length: %d\r\n\r\n%s",
		caseID, strings.TrimPrefix(listener.URL, "http://"), f.cookie.Name, f.cookie.Value, requestHeader, multipartBoundary, len(partial)+5_000_000, partial)
	time.Sleep(300 * time.Millisecond) // the server is now in the middle of Put
	conn.Close()

	deadline := time.Now().Add(5 * time.Second)
	for len(f.storedFiles()) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("an interrupted upload left files: %v", f.storedFiles())
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if n := f.count(`SELECT count(*) FROM evidence`); n != 0 {
		t.Fatalf("%d evidence rows after an interrupted upload", n)
	}
	if n := f.count(`SELECT count(*) FROM custody_events`); n != 0 {
		t.Fatalf("%d custody rows after an interrupted upload", n)
	}
}

func TestContentDownloadAddsCustodyEntry(t *testing.T) {
	f := newDBFixture(t)
	c := f.createCase("Download")
	content := []byte("bytes of evidence\x00\x01\x02")
	item := decodeJSON(t, f.upload(c["id"].(string), "", `filename="../../name.exe"`, content))
	path := "/api/v1/evidence/" + item["id"].(string) + "/content"

	for round := 1; round <= 2; round++ {
		response := f.do("GET", path, nil, "")
		if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), content) {
			t.Fatalf("download %d = %d %q", round, response.Code, response.Body)
		}
		h := response.Header()
		wantName := fmt.Sprintf(`attachment; filename="%s-%s.bin"`, c["ref"], sha(content)[:12])
		if h.Get("Content-Type") != "application/octet-stream" || h.Get("Content-Disposition") != wantName ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Length") != fmt.Sprint(len(content)) ||
			h.Get("X-Fartex-SHA256") != sha(content) {
			t.Errorf("headers = %v, want disposition %s", h, wantName)
		}
		if strings.Contains(h.Get("Content-Disposition"), "name.exe") {
			t.Error("the file name sent by the client must not be used in the download name")
		}
		_, custody := f.getJSON("/api/v1/evidence/" + item["id"].(string) + "/custody")
		items := custody["items"].([]any)
		last, _ := items[len(items)-1].(map[string]any)
		detail, _ := last["detail"].(map[string]any)
		if len(items) != 1+round || last["action"] != "read" || custody["chain_valid"] != true ||
			detail["outcome"] != "completed" || detail["bytes_sent"] != float64(len(content)) {
			t.Fatalf("after download %d custody = %v", round, custody)
		}
		if custody["file_verified_at"] == nil || custody["file_verify_failed_at"] != nil || custody["legacy"] != false {
			t.Fatalf("after download %d the verification fields are %v", round, custody)
		}
	}
	// The custody entry has the documented fields.
	_, custody := f.getJSON("/api/v1/evidence/" + item["id"].(string) + "/custody")
	entry := custody["items"].([]any)[0].(map[string]any)
	for _, field := range []string{"id", "evidence_id", "at", "actor", "action", "detail", "prev_hash", "entry_hash"} {
		if entry[field] == nil {
			t.Errorf("custody entry has no %s: %v", field, entry)
		}
	}
	if entry["prev_hash"] != sha(content) || entry["actor"] != "operator" {
		t.Errorf("first custody entry = %v", entry)
	}
	if n := f.count(`SELECT count(*) FROM audit_log WHERE action = 'custody.read'`); n != 2 {
		t.Errorf("audit rows for reads = %d, want 2", n)
	}
}

func TestAlteredFileIs409AndContentIsNotServed(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Altered")["id"].(string)
	content := []byte("original evidence bytes, long enough to notice a change")
	item := decodeJSON(t, f.upload(caseID, "", `filename="e.bin"`, content))
	stored := filepath.Join(f.dir, filepath.FromSlash(evidence.StoredPath(item["sha256"].(string))))
	altered := bytes.Replace(content, []byte("original"), []byte("MODIFIED"), 1)
	if err := os.Chmod(stored, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, altered, 0o600); err != nil {
		t.Fatal(err)
	}

	response := f.do("GET", "/api/v1/evidence/"+item["id"].(string)+"/content", nil, "")
	assertError(t, response, http.StatusConflict, "integrity")
	if strings.Contains(response.Body.String(), "MODIFIED") || response.Header().Get("Content-Disposition") != "" {
		t.Fatal("altered content must not be served")
	}
	_, custody := f.getJSON("/api/v1/evidence/" + item["id"].(string) + "/custody")
	items := custody["items"].([]any)
	last := items[len(items)-1].(map[string]any)
	if len(items) != 2 || last["action"] != "verify_failed" || custody["chain_valid"] != true {
		t.Fatalf("custody after the failed check = %v", custody)
	}
	for _, e := range items {
		if e.(map[string]any)["action"] == "read" {
			t.Error("a failed download must not record a read")
		}
	}

	// A missing file is the same failure.
	if err := os.Remove(stored); err != nil {
		t.Fatal(err)
	}
	assertError(t, f.do("GET", "/api/v1/evidence/"+item["id"].(string)+"/content", nil, ""), http.StatusConflict, "integrity")
}

func TestEditedCustodyReportsChainInvalid(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Custody")["id"].(string)
	item := decodeJSON(t, f.upload(caseID, "", `filename="e"`, []byte("data")))
	id := item["id"].(string)
	f.do("GET", "/api/v1/evidence/"+id+"/content", nil, "")
	if _, c := f.getJSON("/api/v1/evidence/" + id + "/custody"); c["chain_valid"] != true {
		t.Fatalf("untouched chain: %v", c)
	}
	// The database refuses the edit; someone who owns it switches the trigger off first.
	if _, err := f.db.Exec(t.Context(), `UPDATE custody_events SET actor = 'mallory' WHERE evidence_id = $1`, id); err == nil {
		t.Fatal("the database must refuse an UPDATE of custody_events")
	}
	if _, err := f.db.Exec(t.Context(), `ALTER TABLE custody_events DISABLE TRIGGER USER`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(t.Context(), `UPDATE custody_events SET actor = 'mallory' WHERE evidence_id = $1 AND action = 'received'`, id); err != nil {
		t.Fatal(err)
	}
	status, c := f.getJSON("/api/v1/evidence/" + id + "/custody")
	if status != 200 || c["chain_valid"] != false {
		t.Fatalf("edited chain: %d %v, want 200 and chain_valid false", status, c)
	}
}

func TestEvidenceGetShape(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Shape")["id"].(string)
	item := decodeJSON(t, f.upload(caseID, "", `filename="e.bin"`, []byte("data")))
	status, got := f.getJSON("/api/v1/evidence/" + item["id"].(string))
	if status != 200 {
		t.Fatal(status)
	}
	for _, field := range []string{"id", "case_id", "sha256", "size_bytes", "kind", "original_name", "source", "collected_at", "added_at", "added_by"} {
		if _, present := got[field]; !present {
			t.Errorf("field %s is missing: %v", field, got)
		}
	}
	if _, leaked := got["stored_at"]; leaked {
		t.Error("stored_at is internal and must not be returned")
	}
	if got["size_bytes"] != float64(4) || got["collected_at"] != nil || got["added_by"] != "operator" {
		t.Errorf("evidence = %v", got)
	}
	if source, _ := got["source"].(map[string]any); source["type"] != "upload" {
		t.Errorf("source = %v", got["source"])
	}
}

// TestUploadSurvivesServerReadTimeout sends an upload slower than the server's
// ReadTimeout. The per-route idle deadline must let it finish.
func TestUploadSurvivesServerReadTimeout(t *testing.T) {
	f := newDBFixture(t)
	f.start(time.Second, time.Second)
	caseID := f.createCase("Slow upload")["id"].(string)

	pipeReader, pipeWriter := io.Pipe()
	form := multipart.NewWriter(pipeWriter)
	chunk := bytes.Repeat([]byte("z"), 1000)
	go func() {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", `form-data; name="file"; filename="slow.bin"`)
		part, _ := form.CreatePart(header)
		for i := 0; i < 5; i++ {
			part.Write(chunk)
			time.Sleep(600 * time.Millisecond) // 3 seconds in all, longer than ReadTimeout
		}
		form.Close()
		pipeWriter.Close()
	}()
	response, err := f.httpDo("POST", "/api/v1/cases/"+caseID+"/evidence", pipeReader, map[string]string{"Content-Type": form.FormDataContentType()})
	if err != nil {
		t.Fatalf("the slow upload was cut: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("slow upload = %d %s", response.StatusCode, body)
	}
}

func (f *dbFixture) custodyActions(id string) (actions []string, custody map[string]any) {
	f.t.Helper()
	_, custody = f.getJSON("/api/v1/evidence/" + id + "/custody")
	for _, e := range custody["items"].([]any) {
		actions = append(actions, e.(map[string]any)["action"].(string))
	}
	return actions, custody
}

func TestCustodyShowsNoFileVerificationBeforeFirstCheck(t *testing.T) {
	f := newDBFixture(t)
	caseID := f.createCase("Fresh")["id"].(string)
	item := decodeJSON(t, f.upload(caseID, "", `filename="e"`, []byte("data")))
	_, custody := f.getJSON("/api/v1/evidence/" + item["id"].(string) + "/custody")
	value, present := custody["file_verified_at"]
	if !present || value != nil || custody["file_verify_failed_at"] != nil || custody["chain_valid"] != true || custody["legacy"] != false {
		t.Fatalf("custody of a new item = %v, want file_verified_at present and null", custody)
	}
}

// TestFileAlteredMidStreamIsNeverACompleteResponse: the bytes change after the
// check and before the send ends. The client must not get a complete, valid
// response: the body stops short of Content-Length, and the failure is recorded.
func TestFileAlteredMidStreamIsNeverACompleteResponse(t *testing.T) {
	for name, size := range map[string]int{"several chunks": 300 << 10, "one small chunk": 1000, "exactly one chunk": 64 << 10} {
		t.Run(name, func(t *testing.T) {
			f := newDBFixture(t)
			f.start(30*time.Second, 30*time.Second)
			caseID := f.createCase("Altered mid-stream")["id"].(string)
			content := bytes.Repeat([]byte("evidence!"), size/9+1)[:size]
			item := decodeJSON(t, f.upload(caseID, "", `filename="e.bin"`, content))
			id := item["id"].(string)

			// After the check passes and before the first byte is sent, change a
			// byte in place, as a process on the volume could.
			f.store.SetAfterVerifyHook(func(hash string) {
				path := filepath.Join(f.dir, filepath.FromSlash(evidence.StoredPath(hash)))
				if err := os.Chmod(path, 0o600); err != nil {
					t.Error(err)
					return
				}
				file, err := os.OpenFile(path, os.O_WRONLY, 0)
				if err != nil {
					t.Error(err)
					return
				}
				defer file.Close()
				if _, err := file.WriteAt([]byte{content[10] ^ 0xff}, 10); err != nil {
					t.Error(err)
				}
			})

			response, err := f.httpDo("GET", "/api/v1/evidence/"+id+"/content", nil, nil)
			switch {
			case err != nil:
				// The connection was cut before any header went out. That is not a
				// complete response either.
				if !strings.Contains(err.Error(), "EOF") && !strings.Contains(err.Error(), "reset") {
					t.Fatalf("unexpected client error: %v", err)
				}
			default:
				defer response.Body.Close()
				body, readErr := io.ReadAll(response.Body)
				if readErr == nil {
					t.Fatalf("the response ended cleanly with %d of %d bytes: the client got a complete-looking answer for altered evidence", len(body), response.ContentLength)
				}
				if int64(len(body)) >= response.ContentLength {
					t.Fatalf("the client got %d bytes of %d: the last chunk must be held back", len(body), response.ContentLength)
				}
			}

			var actions []string
			deadline := time.Now().Add(5 * time.Second)
			for {
				actions, _ = f.custodyActions(id)
				if len(actions) >= 2 || time.Now().After(deadline) {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			_, custody := f.custodyActions(id)
			if len(actions) != 2 || actions[1] != "verify_failed" || custody["file_verify_failed_at"] == nil ||
				custody["file_verified_at"] != nil || custody["chain_valid"] != true {
				t.Fatalf("custody after the aborted download = %v %v", actions, custody)
			}
		})
	}
}

func TestDownloadLengthComesFromTheVerifiedFile(t *testing.T) {
	f := newDBFixture(t)
	f.start(30*time.Second, 30*time.Second)
	caseID := f.createCase("Length")["id"].(string)
	content := []byte("the verified length is what counts")
	item := decodeJSON(t, f.upload(caseID, "", `filename="e.bin"`, content))
	id := item["id"].(string)
	// The database row is edited (the evidence trigger is off): the download
	// must still state the length of the verified bytes.
	if _, err := f.db.Exec(t.Context(), `ALTER TABLE evidence DISABLE TRIGGER USER`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(t.Context(), `UPDATE evidence SET size_bytes = 5 WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	response, err := f.httpDo("GET", "/api/v1/evidence/"+id+"/content", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || !bytes.Equal(body, content) || response.ContentLength != int64(len(content)) {
		t.Fatalf("download = %d bytes (CL %d), %v; want the %d verified bytes", len(body), response.ContentLength, err, len(content))
	}
	// And the edited row is reported as inconsistent.
	_, custody := f.getJSON("/api/v1/evidence/" + id + "/custody")
	if custody["chain_valid"] != false {
		t.Fatalf("an edited size_bytes must be flagged: %v", custody)
	}
}

// TestFailedLedgerWriteRemovesTheStoredFile: when the ledger write fails and no
// other evidence row names the hash, the stored bytes are removed. When another
// row names it, they stay.
func TestFailedLedgerWriteRemovesTheStoredFile(t *testing.T) {
	f := newDBFixture(t)
	caseA := f.createCase("A")["id"].(string)
	caseB := f.createCase("B")["id"].(string)
	shared := []byte("content that a row already uses")
	if r := f.upload(caseA, "", `filename="a"`, shared); r.Code != http.StatusCreated {
		t.Fatalf("setup upload = %d %s", r.Code, r.Body)
	}
	if _, err := f.db.Exec(t.Context(), `
		CREATE FUNCTION refuse_insert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused by test'; END $$;
		CREATE TRIGGER refuse BEFORE INSERT ON custody_events FOR EACH ROW EXECUTE FUNCTION refuse_insert();`); err != nil {
		t.Fatal(err)
	}

	only := []byte("content that no row uses")
	assertError(t, f.upload(caseA, "", `filename="x"`, only), http.StatusInternalServerError, "internal")
	if files := f.storedFiles(); len(files) != 1 || !strings.HasSuffix(files[0], sha(shared)) {
		t.Fatalf("after the failed write the store holds %v, want only the file a row uses", files)
	}
	// The same bytes as an existing row, added to another case, fail too; the file stays.
	assertError(t, f.upload(caseB, "", `filename="y"`, shared), http.StatusInternalServerError, "internal")
	if files := f.storedFiles(); len(files) != 1 || !strings.HasSuffix(files[0], sha(shared)) {
		t.Fatalf("a file that a row uses was removed: %v", files)
	}
}

// TestUploadOverADamagedStoredCopyReplacesAndRecords: the same bytes arrive and
// the stored copy no longer matches its hash. The new, verified bytes replace it
// and every evidence row that names the hash records the repair.
func TestUploadOverADamagedStoredCopyReplacesAndRecords(t *testing.T) {
	f := newDBFixture(t)
	caseA := f.createCase("A")["id"].(string)
	caseB := f.createCase("B")["id"].(string)
	content := []byte("evidence that will be damaged on disk")
	first := decodeJSON(t, f.upload(caseA, "", `filename="a"`, content))
	stored := filepath.Join(f.dir, filepath.FromSlash(evidence.StoredPath(sha(content))))
	if err := os.Chmod(stored, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, []byte("damaged on disk bytes!!!!!!!!!!!!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertError(t, f.do("GET", "/api/v1/evidence/"+first["id"].(string)+"/content", nil, ""), http.StatusConflict, "integrity")

	second := decodeJSON(t, f.upload(caseB, "", `filename="b"`, content))
	if second["id"] == first["id"] {
		t.Fatal("another case must get its own evidence item")
	}
	actions, custody := f.custodyActions(first["id"].(string))
	if len(actions) != 3 || actions[1] != "verify_failed" || actions[2] != "verify_failed" || custody["chain_valid"] != true {
		t.Fatalf("custody of the first item = %v %v, want the failed read check and the repair recorded", actions, custody)
	}
	last := custody["items"].([]any)[2].(map[string]any)["detail"].(map[string]any)
	if last["replaced"] != true {
		t.Fatalf("repair entry detail = %v", last)
	}
	// The stored copy is whole again and downloads.
	response := f.do("GET", "/api/v1/evidence/"+first["id"].(string)+"/content", nil, "")
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), content) {
		t.Fatalf("download after the repair = %d", response.Code)
	}
}
