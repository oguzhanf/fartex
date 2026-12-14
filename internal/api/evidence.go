package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
)

const (
	defaultMaxUploadBytes = 4 << 30 // 4 GiB per file
	multipartOverhead     = 1 << 20 // room for part headers and boundaries
	maxNameBytes          = 1024
)

var kindPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var caseRefPattern = regexp.MustCompile(`^C-[0-9]{1,20}$`)

func (s *Server) evidenceReady(w http.ResponseWriter) bool {
	if !s.ledgerReady(w) {
		return false
	}
	if s.backend.Evidence == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "The evidence store is not available yet. Try again shortly.")
		return false
	}
	return true
}

func (s *Server) listEvidence(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "case")
	if !ok || !s.ledgerReady(w) {
		return
	}
	registered, ok := s.checkReachCase(w, r, id, "case")
	if !ok {
		return
	}
	items, err := s.backend.Ledger.ListEvidence(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	if registered {
		ids := make([]string, len(items))
		for i, item := range items {
			ids[i] = item.ID
		}
		visible, err := s.backend.Ledger.ReachEvidenceVisible(r.Context(), id, ids)
		if err != nil {
			writeReachError(w, err)
			return
		}
		allowed := items[:0]
		for _, item := range items {
			if visible[item.ID] {
				allowed = append(allowed, item)
			}
		}
		items = allowed
	}
	views, err := s.evidenceViews(r.Context(), items)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	for i := range views {
		views[i].EvidenceItem = shownEvidence(views[i].EvidenceItem)
		views[i].DisplayKind = showText(views[i].DisplayKind)
		views[i].Analysis.Message = showText(views[i].Analysis.Message)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": views})
}

func (s *Server) getEvidence(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "evidence item")
	if !ok || !s.ledgerReady(w) {
		return
	}
	item, err := s.backend.Ledger.GetEvidence(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "evidence item")
		return
	}
	if !s.caseExists(w, r, item.CaseID, "evidence item") {
		return
	}
	registered, ok := s.checkReachCase(w, r, item.CaseID, "evidence item")
	if !ok || registered && !s.reachEvidenceVisible(w, r.Context(), item) {
		return
	}
	kind, analysis := s.analysisOf(r.Context(), item)
	analysis.Message = showText(analysis.Message)
	writeJSON(w, http.StatusOK, evidenceView{EvidenceItem: shownEvidence(item), DisplayKind: showText(kind), Analysis: analysis})
}

// Project metadata after the case and evidence checks, leaving custody bytes
// and the recorded filename available to the storage layer.
func shownEvidence(item ledger.EvidenceItem) ledger.EvidenceItem {
	item.OriginalName = showText(item.OriginalName)
	item.Kind = showText(item.Kind)
	item.AddedBy = showText(item.AddedBy)
	item.Source = shownJSON(item.Source)
	return item
}

func (s *Server) reachEvidenceVisible(w http.ResponseWriter, ctx context.Context, item ledger.EvidenceItem) bool {
	visible, err := s.backend.Ledger.ReachEvidenceVisible(ctx, item.CaseID, []string{item.ID})
	if err != nil {
		writeReachError(w, err)
		return false
	}
	if !visible[item.ID] {
		writeNotFound(w, "evidence item")
		return false
	}
	return true
}

func (s *Server) getCustody(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "evidence item")
	if !ok || !s.ledgerReady(w) {
		return
	}
	item, err := s.backend.Ledger.GetEvidence(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "evidence item")
		return
	}
	if !s.caseExists(w, r, item.CaseID, "evidence item") {
		return
	}
	if registered, ok := s.checkReachCase(w, r, item.CaseID, "evidence item"); !ok || registered && !s.reachEvidenceVisible(w, r.Context(), item) {
		return
	}
	report, err := s.backend.Ledger.CustodyReport(r.Context(), id)
	if err != nil {
		writeLedgerError(w, err, "evidence item")
		return
	}
	projected := false
	for i := range report.Entries {
		entry := &report.Entries[i]
		actor, detail := showText(entry.Actor), shownJSON(entry.Detail)
		projected = projected || actor != entry.Actor || !bytes.Equal(detail, entry.Detail)
		entry.Actor, entry.Detail = actor, detail
	}
	// chain_valid false means the record is inconsistent. True means no
	// inconsistency was found; it does not prove the record was never rewritten
	// by someone who controls the database. file_verified_at is when the stored
	// file last passed a hash check, null if never. file_verify_failed_at is when
	// it last failed one, null if never. legacy marks a record from before the
	// case id joined the hashed payload.
	writeJSON(w, http.StatusOK, map[string]any{
		"items":                 report.Entries,
		"chain_valid":           report.ChainValid,
		"display_projected":     projected,
		"legacy":                report.Legacy,
		"file_verified_at":      report.FileVerifiedAt,
		"file_verify_failed_at": report.FileVerifyFailedAt,
	})
}

type evidenceResponse struct {
	ledger.EvidenceItem
	DisplayKind string                  `json:"display_kind"`
	Analysis    ledger.EvidenceAnalysis `json:"analysis"`
	Duplicate   bool                    `json:"duplicate"`
}

type bodyCloser struct {
	io.Reader
	io.Closer
}

// uploadEvidence streams one file from a multipart body into the store. It
// never holds the file in memory and never writes a temporary file outside the
// store. The file name is data: it is read from the Content-Disposition header
// as it was sent, kept as text, and never used as a path.
func (s *Server) uploadEvidence(w http.ResponseWriter, r *http.Request) {
	caseID, ok := idParam(w, r, "case")
	if !ok || !s.evidenceReady(w) {
		return
	}
	registered, ok := s.checkReachCase(w, r, caseID, "case")
	if !ok {
		return
	}
	if _, err := s.backend.Ledger.GetCase(r.Context(), caseID); err != nil {
		writeLedgerError(w, err, "case")
		return
	}

	// The server's ReadTimeout is for small requests. An upload may take long,
	// so it is cut only when it stops sending for idleTimeout.
	rc := http.NewResponseController(w)
	limited := http.MaxBytesReader(w, r.Body, s.backend.MaxUploadBytes+multipartOverhead)
	r.Body = bodyCloser{Reader: idleReader{reader: limited, rc: rc}, Closer: limited}
	reader, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "Send the file as multipart/form-data with one part named file.")
		return
	}

	kind := "file"
	for {
		part, err := reader.NextPart()
		if err != nil {
			s.uploadReadError(w, err, true)
			return
		}
		switch part.FormName() {
		case "kind":
			value, err := io.ReadAll(io.LimitReader(part, 65))
			if err != nil {
				s.uploadReadError(w, err, false)
				return
			}
			if !kindPattern.Match(value) {
				writeError(w, http.StatusBadRequest, "bad_kind",
					"The kind must be 1 to 64 letters, digits, dots, dashes or underscores. Send kind before file.")
				return
			}
			kind = string(value)
		case "file":
			s.storeUploadedFile(w, r, caseID, kind, part, registered)
			return
		}
	}
}

func (s *Server) uploadReadError(w http.ResponseWriter, err error, noFile bool) {
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeTooLarge(w, s.backend.MaxUploadBytes)
	case errors.Is(err, io.EOF) && noFile:
		writeError(w, http.StatusBadRequest, "no_file", "The upload has no part named file. Send the file in a part named file.")
	default:
		// The connection dropped or the body was not valid multipart. Nothing
		// was stored: the store removes its temporary file on any failure.
		writeError(w, http.StatusBadRequest, "bad_request", "The upload was interrupted or is not valid. Send it again.")
	}
}

func writeTooLarge(w http.ResponseWriter, limit int64) {
	writeError(w, http.StatusRequestEntityTooLarge, "too_large",
		"The file is larger than the limit of "+strconv.FormatInt(limit, 10)+" bytes.")
}

func (s *Server) storeUploadedFile(w http.ResponseWriter, r *http.Request, caseID, kind string, part *multipart.Part, registered bool) {
	name := cleanName(rawFileName(part))
	stored, err := s.backend.Evidence.PutFile(r.Context(), part, s.backend.MaxUploadBytes)
	if err != nil {
		var tooBig *http.MaxBytesError
		switch {
		case errors.Is(err, evidence.ErrTooLarge), errors.As(err, &tooBig):
			writeTooLarge(w, s.backend.MaxUploadBytes)
		case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, context.Canceled):
			writeError(w, http.StatusBadRequest, "bad_request", "The upload was interrupted. Send it again.")
		default:
			log.Printf("storing evidence failed: %v", err)
			writeError(w, http.StatusInternalServerError, "internal", "Fartex could not store the file. Check the free disk space and try again.")
		}
		return
	}

	// The stored file is held until the ledger write ends, so a failed upload of
	// the same bytes cannot remove it from under this one.
	defer stored.Release()

	// The response is written long after the server's WriteTimeout started.
	extendWriteDeadline(w)
	session := sessionFrom(r.Context())
	// Finish the ledger write even if the client has gone: the file is stored.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	if stored.Replaced {
		// The stored copy of these bytes was damaged. It is replaced now, and
		// every item that names the hash records that.
		if _, err := s.backend.Ledger.AppendCustodyForHash(ctx, stored.Hash, session.Operator.Name, "verify_failed", map[string]any{
			"reason":   "the stored copy did not match its hash and was replaced by newly uploaded, verified bytes",
			"replaced": true,
		}); err != nil {
			log.Printf("recording the repair of a stored file failed: %v", err)
		}
	}
	item, created, err := s.backend.Ledger.AddEvidence(ctx, caseID, ledger.EvidenceMeta{
		Kind:         kind,
		OriginalName: name,
		Source:       json.RawMessage(`{"type":"upload"}`),
		Actor:        session.Operator.Name,
	}, stored.Hash, stored.Size)
	if err != nil {
		// Nothing in the ledger names the file yet: do not leave it behind.
		if _, discardErr := stored.DiscardIfUnreferenced(ctx, s.backend.Ledger.RemoveBlobIfUnreferenced); discardErr != nil {
			log.Printf("removing a stored file after a failed ledger write failed: %v", discardErr)
		}
		if errors.Is(err, ledger.ErrBlobMissing) {
			writeError(w, http.StatusServiceUnavailable, "retry_upload",
				"Fartex could not finish storing this file because another process cleaned up at the same moment. Nothing was added. Send the file again.")
			return
		}
		writeLedgerError(w, err, "case")
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	kind, analysis := s.analysisOf(ctx, item)
	if registered && !s.reachEvidenceVisible(w, ctx, item) {
		return
	}
	analysis.Message = showText(analysis.Message)
	writeJSON(w, status, evidenceResponse{EvidenceItem: shownEvidence(item), DisplayKind: showText(kind), Analysis: analysis, Duplicate: !created})
}

// rawFileName returns the filename exactly as the client sent it. It does not
// use Part.FileName, which cuts a name down to its last path element.
func rawFileName(part *multipart.Part) string {
	_, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil {
		return ""
	}
	return params["filename"]
}

// cleanName keeps the name as received, with only the changes the database
// forces: bytes that are not valid UTF-8 and NUL characters become U+FFFD, and
// the name is cut to 1024 bytes at a character boundary.
func cleanName(name string) string {
	name = strings.ToValidUTF8(name, "�")
	name = strings.ReplaceAll(name, "\x00", "�")
	if len(name) > maxNameBytes {
		cut := maxNameBytes
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = name[:cut]
	}
	return name
}

// contentChunk is the size of one piece of a download. The last piece is held
// back until the whole file has been checked.
const contentChunk = 64 << 10

// getEvidenceContent sends the stored bytes. It checks the whole file against
// its hash first, then sends it while it hashes it again. The last chunk is held
// back until that second hash is confirmed. If the bytes changed in between, the
// last chunk is never sent and the connection is cut, so the body is short of
// Content-Length and no client takes the download for complete. The failed check
// goes into the custody record. A completed download goes into it after the
// send, with its outcome. The length and the hash header come from the checked
// file, not from the database.
func (s *Server) getEvidenceContent(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "evidence item")
	if !ok || !s.evidenceReady(w) {
		return
	}
	if r.Method == http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Download the content with GET.")
		return
	}
	ctx := r.Context()
	item, err := s.backend.Ledger.GetEvidence(ctx, id)
	if err != nil {
		writeLedgerError(w, err, "evidence item")
		return
	}
	if registered, ok := s.checkReachCase(w, r, item.CaseID, "evidence item"); !ok || registered && !s.reachEvidenceVisible(w, r.Context(), item) {
		return
	}
	caseRow, err := s.backend.Ledger.GetCase(ctx, item.CaseID)
	if err != nil {
		writeLedgerError(w, err, "case")
		return
	}
	actor := sessionFrom(ctx).Operator.Name

	// A download can take longer than the server's ReadTimeout and WriteTimeout.
	clearReadDeadline(w)

	content, err := s.backend.Evidence.Open(ctx, item.SHA256)
	if err != nil {
		if errors.Is(err, evidence.ErrIntegrity) {
			s.integrityFailed(w, r, id, actor, err)
			return
		}
		log.Printf("opening evidence failed: %v", err)
		writeError(w, http.StatusInternalServerError, "internal", "Fartex could not read the stored file. Check the evidence volume and try again.")
		return
	}
	defer content.Close()
	size := content.Size()

	name := "evidence-" + id + ".bin"
	if caseRefPattern.MatchString(caseRow.Ref) && evidence.ValidHash(item.SHA256) {
		name = caseRow.Ref + "-" + item.SHA256[:12] + ".bin"
	}
	setAttachmentHeaders(w.Header(), name, size)
	w.Header().Set("X-Fartex-SHA256", item.SHA256)
	w.WriteHeader(http.StatusOK)

	sent, err := sendHeldBack(w, content, size)
	switch {
	case err == nil:
		s.recordRead(id, actor, map[string]any{"outcome": "completed", "size_bytes": size, "bytes_sent": sent, "sha256": item.SHA256})
	case errors.Is(err, errClientGone) || errors.Is(err, context.Canceled):
		s.recordRead(id, actor, map[string]any{"outcome": "client_gone", "size_bytes": size, "bytes_sent": sent, "sha256": item.SHA256})
	case errors.Is(err, evidence.ErrIntegrity):
		// The client cannot tell the download is bad from the status, so break
		// the connection. The last chunk was never sent, so the body is short.
		s.recordVerifyFailure(id, actor, err, map[string]any{"phase": "send", "bytes_sent": sent, "size_bytes": size})
		panic(http.ErrAbortHandler)
	default:
		log.Printf("reading evidence while sending failed: %v", err)
		s.recordRead(id, actor, map[string]any{"outcome": "read_error", "size_bytes": size, "bytes_sent": sent, "sha256": item.SHA256})
		panic(http.ErrAbortHandler)
	}
}

func setAttachmentHeaders(header http.Header, name string, size int64) {
	setTypedAttachmentHeaders(header, "application/octet-stream", name, size)
}

// name is generated from validated IDs or a fixed server-owned filename.
func setTypedAttachmentHeaders(header http.Header, contentType, name string, size int64) {
	header.Set("Content-Type", contentType)
	header.Set("Content-Disposition", `attachment; filename="`+name+`"`)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Length", strconv.FormatInt(size, 10))
}

// sendHeldBack copies src to w in chunks. It sends a chunk only after it has
// read the one that follows, or has seen the end of src with its check passed.
// src must return evidence.ErrIntegrity at its end if the bytes do not match.
// So when the bytes changed, the last chunk is not sent, and the body is shorter
// than the Content-Length the caller announced. It returns the bytes sent.
func sendHeldBack(w http.ResponseWriter, src io.Reader, size int64) (int64, error) {
	var sent, read int64
	held, spare := make([]byte, contentChunk), make([]byte, contentChunk)
	heldN := 0
	write := func(chunk []byte) error {
		if len(chunk) == 0 {
			return nil
		}
		extendWriteDeadline(w)
		n, err := w.Write(chunk)
		sent += int64(n)
		if err != nil {
			return errClientGone
		}
		return nil
	}
	for {
		n, err := src.Read(spare)
		read += int64(n)
		if read > size {
			return sent, fmt.Errorf("%w: the file is longer than the length that was checked", evidence.ErrIntegrity)
		}
		if n > 0 {
			if err := write(held[:heldN]); err != nil {
				return sent, err
			}
			held, spare = spare, held
			heldN = n
		}
		switch {
		case errors.Is(err, io.EOF):
			if read != size {
				return sent, fmt.Errorf("%w: the file is shorter than the length that was checked", evidence.ErrIntegrity)
			}
			if err := write(held[:heldN]); err != nil {
				return sent, err
			}
			_ = http.NewResponseController(w).Flush()
			return sent, nil
		case err != nil:
			return sent, err
		}
	}
}

func (s *Server) recordRead(id, actor string, detail map[string]any) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := s.backend.Ledger.AppendCustody(ctx, id, actor, "read", detail); err != nil {
		// The bytes are already sent. Say so in the log.
		log.Printf("recording a read of evidence failed: %v", err)
	}
}

func (s *Server) integrityFailed(w http.ResponseWriter, r *http.Request, id, actor string, cause error) {
	s.recordVerifyFailure(id, actor, cause, map[string]any{"phase": "check"})
	writeError(w, http.StatusConflict, "integrity",
		"The stored file no longer matches its hash, so Fartex did not send it. The failed check is recorded in the custody record.")
}

func (s *Server) recordVerifyFailure(id, actor string, cause error, detail map[string]any) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	detail["reason"] = cause.Error()
	if _, err := s.backend.Ledger.AppendCustody(ctx, id, actor, "verify_failed", detail); err != nil {
		log.Printf("recording a failed integrity check failed: %v", err)
	}
}
