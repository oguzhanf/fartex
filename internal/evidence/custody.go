package evidence

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"
)

// Entry is one custody record. EntryHash chains it to the one before.
//
//	entry_hash = SHA-256(prev_hash || canonical JSON of {case_id, evidence_id, at, actor, action, detail})
//
// The first entry of an evidence item has prev_hash equal to the SHA-256 of the
// evidence content. Canonical JSON has sorted keys and no spaces, and "at" is
// RFC 3339 in UTC. Detail holds only strings and whole numbers, so PostgreSQL
// jsonb gives it back unchanged apart from key order and spacing.
//
// CaseID is part of the hashed payload. An empty CaseID means a legacy entry,
// written before the case id joined the payload: its hash has no case_id key.
// Only chains marked legacy by the ledger are checked that way.
type Entry struct {
	ID         int64           `json:"id"`
	EvidenceID string          `json:"evidence_id"`
	CaseID     string          `json:"case_id,omitempty"`
	At         time.Time       `json:"at"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	Detail     json.RawMessage `json:"detail"`
	PrevHash   string          `json:"prev_hash"`
	EntryHash  string          `json:"entry_hash"`
}

// NewEntry builds an entry that follows prevHash. at is cut to microseconds
// so that it survives a round trip through PostgreSQL. An empty caseID builds
// a legacy entry; only tests and the legacy path of the ledger do that.
func NewEntry(prevHash, caseID, evidenceID string, at time.Time, actor, action string, detail any) (Entry, error) {
	raw, err := json.Marshal(detail)
	if err != nil {
		return Entry{}, err
	}
	if detail == nil {
		raw = []byte("{}")
	}
	entry := Entry{
		EvidenceID: evidenceID,
		CaseID:     caseID,
		At:         at.UTC().Truncate(time.Microsecond),
		Actor:      actor,
		Action:     action,
		Detail:     raw,
		PrevHash:   prevHash,
	}
	entry.EntryHash, err = HashEntry(entry)
	return entry, err
}

// HashEntry computes the hash an entry must have from its PrevHash and fields.
func HashEntry(e Entry) (string, error) {
	detail, err := canonical(e.Detail)
	if err != nil {
		return "", err
	}
	payload := map[string]any{ // a map: json.Marshal sorts its keys
		"evidence_id": e.EvidenceID,
		"at":          e.At.UTC().Format(time.RFC3339Nano),
		"actor":       e.Actor,
		"action":      e.Action,
		"detail":      detail,
	}
	if e.CaseID != "" {
		payload["case_id"] = e.CaseID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	sum.Write([]byte(e.PrevHash))
	sum.Write(body)
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// canonical decodes JSON and gives back a value that encodes with sorted keys.
func canonical(raw json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

// Verify reports whether entries (in id order) form an unbroken chain that
// starts at evidenceSHA256, with every entry hashed together with caseID. An
// empty chain fails, because every evidence item has a first entry, and so does
// an empty caseID. It detects an edited, reordered or removed entry before the
// last. It cannot see that the last entries were removed from the end; the
// ledger compares the last hash with the audit log for that.
func Verify(evidenceSHA256, caseID string, entries []Entry) bool {
	if caseID == "" {
		return false
	}
	return verify(evidenceSHA256, caseID, entries)
}

// VerifyLegacy checks a chain written before the case id joined the hashed
// payload. It fails a chain that was written with a case id.
func VerifyLegacy(evidenceSHA256 string, entries []Entry) bool {
	return verify(evidenceSHA256, "", entries)
}

func verify(evidenceSHA256, caseID string, entries []Entry) bool {
	if len(entries) == 0 {
		return false
	}
	prev := evidenceSHA256
	for _, entry := range entries {
		if entry.PrevHash != prev {
			return false
		}
		entry.CaseID = caseID
		want, err := HashEntry(entry)
		if err != nil || want != entry.EntryHash {
			return false
		}
		prev = entry.EntryHash
	}
	return true
}

// Facts are the values of an evidence row that its first custody entry vouches for.
type Facts struct {
	SHA256       string
	SizeBytes    int64
	Kind         string
	OriginalName string
}

// CheckReceived reports whether the first entry is a received entry whose
// detail agrees with the evidence row. A current received entry holds all four
// facts. A legacy one holds no hash (the chain starts at it) and is compared by
// the facts it has.
func CheckReceived(entries []Entry, facts Facts, legacy bool) bool {
	if len(entries) == 0 || entries[0].Action != "received" {
		return false
	}
	var detail struct {
		SHA256       *string `json:"sha256"`
		SizeBytes    *int64  `json:"size_bytes"`
		Kind         *string `json:"kind"`
		OriginalName *string `json:"original_name"`
	}
	if err := json.Unmarshal(entries[0].Detail, &detail); err != nil {
		return false
	}
	check := func(present bool, same bool) bool {
		if !present {
			return legacy
		}
		return same
	}
	return check(detail.SHA256 != nil, detail.SHA256 != nil && *detail.SHA256 == facts.SHA256) &&
		check(detail.SizeBytes != nil, detail.SizeBytes != nil && *detail.SizeBytes == facts.SizeBytes) &&
		check(detail.Kind != nil, detail.Kind != nil && *detail.Kind == facts.Kind) &&
		check(detail.OriginalName != nil, detail.OriginalName != nil && *detail.OriginalName == facts.OriginalName)
}

var (
	ErrRestrictedAccess    = errors.New("restricted custody access denied")
	ErrAcquisitionTransfer = errors.New("acquisition transfer could not be verified and stored")
)

// RestrictedReceipt identifies a verified original on the restricted volume.
// It is protected custody data and is not an authorization token.
type RestrictedReceipt struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func (r RestrictedReceipt) valid() bool {
	return ValidHash(r.ID) && r.ID == r.SHA256 && r.Size >= 0
}

// RestrictedStore is the write capability for a private custody volume. Its
// staged files and sealed originals are separate from the published store.
type RestrictedStore struct {
	root      *os.Root
	originals *Store
}

const sealedAcquisitionDir = "sealed-originals"

func OpenRestrictedStore(dir string) (*RestrictedStore, error) {
	originals, err := openStore(filepath.Join(dir, sealedAcquisitionDir), "acquisition", false)
	if err != nil {
		return nil, ErrAcquisitionTransfer
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		originals.Close()
		return nil, ErrAcquisitionTransfer
	}
	if err := root.MkdirAll("staging", 0o700); err != nil {
		root.Close()
		originals.Close()
		return nil, ErrAcquisitionTransfer
	}
	return &RestrictedStore{root: root, originals: originals}, nil
}

func (s *RestrictedStore) Close() error {
	return errors.Join(s.originals.Close(), s.root.Close())
}

// StagedAcquisition contains a private file and verified receipt facts. Dispose
// of it with Close on all paths, including after successful transfer.
type StagedAcquisition struct {
	Hash         string
	Size         int64
	Verification SourceVerification

	store      *RestrictedStore
	mu         sync.Mutex
	file       *os.File
	name       string
	digest     string
	length     int64
	sealedOnly bool
	finished   bool
}

func (s *RestrictedStore) StageAcquisition(ctx context.Context, r io.Reader, maxBytes int64, expectedSHA256 string, sig *SuppliedSourceSignature, sourceKey CustodyVerificationKey) (*StagedAcquisition, error) {
	if r == nil || maxBytes < 0 || maxBytes == 1<<63-1 {
		return nil, ErrTooLarge
	}
	if expectedSHA256 != "" && !ValidHash(expectedSHA256) {
		return nil, ErrBadHash
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, ErrAcquisitionTransfer
	}
	name := path.Join("staging", hex.EncodeToString(token[:]))
	file, err := s.root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, ErrAcquisitionTransfer
	}
	keep := false
	defer func() {
		if !keep {
			file.Close()
			_ = s.root.Remove(name)
		}
	}()

	hasher := sha256.New()
	limited := io.LimitReader(contextReader{ctx: ctx, r: r}, maxBytes+1)
	size, err := io.Copy(io.MultiWriter(file, hasher), limited)
	if err != nil {
		return nil, acquisitionTransferError(ctx)
	}
	if size > maxBytes {
		return nil, ErrTooLarge
	}
	hash := hex.EncodeToString(hasher.Sum(nil))
	verification := SourceVerification{SHA256: VerificationUnavailable, Signature: VerificationUnavailable}
	if expectedSHA256 != "" {
		if expectedSHA256 != hash {
			return nil, ErrHashMismatch
		}
		verification.SHA256 = VerificationVerified
	}
	if sig != nil {
		if err := VerifySourceSignature(hash, *sig, sourceKey); err != nil {
			return nil, err
		}
		verification.Signature = VerificationVerified
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := file.Sync(); err != nil {
		return nil, ErrAcquisitionTransfer
	}
	if err := syncRootDirectory(s.root, "staging"); err != nil {
		return nil, ErrAcquisitionTransfer
	}
	if err := syncRootDirectory(s.root, "."); err != nil {
		return nil, ErrAcquisitionTransfer
	}
	keep = true
	return &StagedAcquisition{Hash: hash, Size: size, Verification: verification,
		store: s, file: file, name: name, digest: hash, length: size}, nil
}

func (s *StagedAcquisition) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return nil
	}
	closeErr := s.file.Close()
	s.file = nil
	removeErr := s.store.root.Remove(s.name)
	if closeErr != nil || (removeErr != nil && !errors.Is(removeErr, os.ErrNotExist)) {
		return ErrAcquisitionTransfer
	}
	return nil
}

func acquisitionTransferError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrAcquisitionTransfer
}

// Publish verifies the staged digest again while copying to the published
// volume. The caller releases the returned hold after the ledger transaction.
func (s *StagedAcquisition) Publish(ctx context.Context, dst *Store) (*PutResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store == nil || s.sealedOnly || dst == s.store.originals {
		return nil, ErrRestrictedAccess
	}
	result, err := s.transfer(ctx, dst)
	if err != nil {
		return nil, err
	}
	s.finished = true
	return result, nil
}

// Seal fixes the original's restricted disposition and verifies the copy in
// the sealed namespace before returning a receipt.
func (s *RestrictedStore) Seal(ctx context.Context, staged *StagedAcquisition) (RestrictedReceipt, error) {
	if staged == nil || staged.store != s {
		return RestrictedReceipt{}, ErrRestrictedAccess
	}
	staged.mu.Lock()
	defer staged.mu.Unlock()
	staged.sealedOnly = true
	result, err := staged.transfer(ctx, s.originals)
	if err != nil {
		return RestrictedReceipt{}, err
	}
	defer result.Release()
	if err := syncRootDirectory(s.root, "."); err != nil {
		return RestrictedReceipt{}, ErrAcquisitionTransfer
	}
	staged.finished = true
	return RestrictedReceipt{ID: result.Hash, SHA256: result.Hash, Size: result.Size}, nil
}

func (s *StagedAcquisition) transfer(ctx context.Context, dst *Store) (*PutResult, error) {
	if s.file == nil || s.finished || dst == nil {
		return nil, ErrAcquisitionTransfer
	}
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return nil, ErrAcquisitionTransfer
	}
	result, err := dst.PutFileExpecting(ctx, s.file, s.length, s.digest)
	if err != nil {
		return nil, acquisitionTransferError(ctx)
	}
	if result.Size != s.length {
		result.Release()
		return nil, ErrIntegrity
	}
	if err := dst.syncAcquisition(ctx, result); err != nil {
		result.Release()
		return nil, acquisitionTransferError(ctx)
	}
	return result, nil
}

// RestrictedReader is a separate capability for the authorized custody
// service. The authorizer checks the whole receipt in its case context and
// records access before returning permission to open the original.
type RestrictedReader struct {
	originals *Store
	authorize func(context.Context, RestrictedReceipt) error
}

func OpenRestrictedReader(dir string, authorize func(context.Context, RestrictedReceipt) error) (*RestrictedReader, error) {
	if authorize == nil {
		return nil, ErrRestrictedAccess
	}
	originals, err := OpenReadOnly(filepath.Join(dir, sealedAcquisitionDir))
	if err != nil {
		return nil, ErrRestrictedAccess
	}
	return &RestrictedReader{originals: originals, authorize: authorize}, nil
}

func (r *RestrictedReader) Close() error { return r.originals.Close() }

func (r *RestrictedReader) OpenOriginal(ctx context.Context, receipt RestrictedReceipt) (*Reader, error) {
	if !receipt.valid() || ctx.Err() != nil || r.authorize(ctx, receipt) != nil {
		return nil, ErrRestrictedAccess
	}
	return r.originals.open(ctx, receipt.SHA256, receipt.Size, receipt.Size)
}
