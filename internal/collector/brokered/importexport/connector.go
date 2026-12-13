// Package importexport imports an approved native object from private local staging.
package importexport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/collector/brokered"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	ProfileID      = "brokered:import-native-export"
	profileID      = ProfileID
	revision       = 1
	operation      = "import-approved-staged-native-export"
	MaxStagedBytes = 8 << 20
	maxStagedBytes = MaxStagedBytes
	ordinaryName   = "native-export"
	secretName     = "restricted-secret-export"
	uncertainName  = "restricted-native-export"
)

type Format string

const (
	FormatJSON Format = "json"
	FormatZIP  Format = "zip"
	FormatTAR  Format = "tar"
	FormatGZIP Format = "gzip-json"
)

// Receipt comes from authenticated, protected staging after the uploader and
// registered source have been checked. Identifiers are opaque and must never
// hold display names, credential values, file paths, URLs or provider payloads.
// SourceReceipt references the independently recorded provenance. A local
// stage digest is never treated as proof of provider origin.
type Receipt struct {
	StageID           string           `json:"stage_id"`
	Version           string           `json:"version"`
	TenantID          string           `json:"tenant_id"`
	CaseID            string           `json:"case_id"`
	Source            string           `json:"source"`
	SourceOwner       string           `json:"source_owner"`
	Stager            string           `json:"stager"`
	SourceReceipt     string           `json:"source_receipt"`
	Format            Format           `json:"format"`
	Classes           []string         `json:"classes"`
	WindowStart       time.Time        `json:"window_start"`
	WindowEnd         time.Time        `json:"window_end"`
	ExportedAt        time.Time        `json:"exported_at"`
	StageSize         int64            `json:"stage_size"`
	StageSHA256       string           `json:"stage_sha256"`
	SuspectedFilename bool             `json:"suspected_filename"`
	SourceSHA256      string           `json:"source_sha256,omitempty"`
	SourceSignature   *SourceSignature `json:"source_signature,omitempty"`
}

// SourceSignature refers to signature material recorded with the receipt. A
// normalized Ed25519 signature over the native SHA-256 can be verified with a
// configured custody key. Other schemes stay unverified and private.
type SourceSignature struct {
	Scheme string `json:"scheme"`
	KeyRef string `json:"key_ref"`
	Value  []byte `json:"value"`
}

// ApprovedTarget is for the trusted registration path. The immutable target
// commits the exact normalized receipt. The fixed destination and credential
// fields name only the local capability required by the shared reach policy.
func ApprovedTarget(receipt Receipt, purpose string) (reach.Target, error) {
	digest, err := receiptDigest(receipt)
	if err != nil || !opaque(purpose) {
		return reach.Target{}, reach.ErrDenied
	}
	return reach.Target{
		ID: receipt.StageID, Revision: revision, ProfileID: profileID, ProfileRevision: revision,
		Operation: operation, Purpose: purpose, Source: receipt.Source, Boundary: digest,
		Destination: "local-staged-export", Peer: "private-staging-root",
		CredentialBinding: "local-read-capability", CredentialRevision: revision,
	}, nil
}

func receiptDigest(r Receipt) (string, error) {
	if !evidence.ValidHash(r.StageID) || !evidence.ValidHash(r.StageSHA256) || r.StageSize <= 0 ||
		(r.SourceSHA256 != "" && !evidence.ValidHash(r.SourceSHA256)) {
		return "", reach.ErrDenied
	}
	if r.StageSize > maxStagedBytes {
		return "", reach.ErrBounds
	}
	for _, id := range []string{r.Version, r.TenantID, r.CaseID, r.Source, r.SourceOwner, r.Stager, r.SourceReceipt} {
		if !opaque(id) {
			return "", reach.ErrDenied
		}
	}
	switch r.Format {
	case FormatJSON, FormatZIP, FormatTAR, FormatGZIP:
	default:
		return "", reach.ErrUnsupported
	}
	if !utcStamp(r.WindowStart) || !utcStamp(r.WindowEnd) || !utcStamp(r.ExportedAt) || !r.WindowStart.Before(r.WindowEnd) ||
		r.ExportedAt.Before(r.WindowStart) || len(r.Classes) == 0 || len(r.Classes) > 12 {
		return "", reach.ErrDenied
	}
	for i, class := range r.Classes {
		if !opaque(class) || !evidence.ValidAcquisitionName(class) || (i > 0 && r.Classes[i-1] >= class) {
			return "", reach.ErrDenied
		}
	}
	if sig := r.SourceSignature; sig != nil {
		if !opaque(sig.Scheme) || !opaque(sig.KeyRef) || len(sig.Value) == 0 || len(sig.Value) > 256 ||
			(sig.Scheme == "ed25519-sha256" && len(sig.Value) != ed25519.SignatureSize) {
			return "", reach.ErrDenied
		}
	}
	r.WindowStart, r.WindowEnd, r.ExportedAt = r.WindowStart.UTC(), r.WindowEnd.UTC(), r.ExportedAt.UTC()
	data, err := json.Marshal(r)
	if err != nil {
		return "", reach.ErrDenied
	}
	h := sha256.New()
	h.Write([]byte("fartex-native-export-receipt-v1\x00"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil)), nil
}

func opaque(s string) bool {
	if len(s) == 0 || len(s) > 96 || !alphanumeric(s[0]) {
		return false
	}
	for i := range len(s) {
		if b := s[i]; !alphanumeric(b) && b != '-' && b != '_' && b != '.' {
			return false
		}
	}
	return true
}

func alphanumeric(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func utcStamp(t time.Time) bool {
	_, offset := t.Zone()
	return t.Year() >= 1970 && t.Year() < 10000 && offset == 0 && t.Nanosecond()%1000 == 0
}

// Loader resolves an execution against the current Task 1 grant and lease and
// loads the protected registration and staged receipt. It supplies cumulative
// reservations and the durable deadline from Task 3. It must never resolve a
// path, destination, or source identity taken directly from an API request.
type Loader func(context.Context, reach.Execution) (reach.Attempt, Receipt, error)

// Broker owns a root opened at startup. Staging itself is written only by its
// trusted service. The uploader has no filesystem privileges in this root.
type Broker struct {
	root *os.Root
	load Loader
}

func NewBroker(stagingDir string, load Loader) (*Broker, error) {
	if stagingDir == "" || load == nil {
		return nil, reach.ErrDenied
	}
	root, err := os.OpenRoot(stagingDir)
	if err != nil {
		return nil, reach.ErrDenied
	}
	return &Broker{root: root, load: load}, nil
}

func (b *Broker) Close() error { return b.root.Close() }

func (b *Broker) Open(ctx context.Context, execution reach.Execution) (broker.Connection, error) {
	if ctx.Err() != nil || execution.CollectionID == "" || execution.JobID == "" || execution.Worker == "" || execution.LeaseGeneration <= 0 {
		return nil, errors.Join(reach.ErrNoSession, reach.ErrDenied)
	}
	a, r, err := b.load(ctx, execution)
	if err != nil || ctx.Err() != nil || a.Execution != execution || a.CaseID != r.CaseID ||
		a.Scope.CaseID != r.CaseID || a.Scope.TenantID != r.TenantID || a.SourceOwner != r.SourceOwner {
		return nil, errors.Join(reach.ErrNoSession, reach.ErrDenied)
	}
	r.Classes = slices.Clone(r.Classes)
	if r.SourceSignature != nil {
		copy := *r.SourceSignature
		copy.Value = bytes.Clone(copy.Value)
		r.SourceSignature = &copy
	}
	target, err := ApprovedTarget(r, a.Scope.Target.Purpose)
	if err != nil {
		return nil, errors.Join(reach.ErrNoSession, err)
	}
	if target != a.Scope.Target || !a.Scope.WindowStart.Equal(r.WindowStart) || !a.Scope.WindowEnd.Equal(r.WindowEnd) ||
		!utcStamp(a.Scope.WindowStart) || !utcStamp(a.Scope.WindowEnd) ||
		!utcStamp(a.Scope.ExpiresAt) || a.Scope.ExpiresAt.Before(a.Scope.WindowEnd) {
		return nil, errors.Join(reach.ErrNoSession, reach.ErrDenied)
	}
	deadline := time.Now().Add(a.Scope.Limits.Deadline)
	if !a.Deadline.IsZero() && a.Deadline.Before(deadline) {
		deadline = a.Deadline
	}
	if a.Scope.ExpiresAt.Before(deadline) {
		deadline = a.Scope.ExpiresAt
	}
	if !time.Now().Before(deadline) {
		return nil, errors.Join(reach.ErrNoSession, reach.ErrDenied)
	}
	return &localConnection{root: b.root, load: b.load, attempt: a, receipt: r, expires: deadline}, nil
}

type localConnection struct {
	root    *os.Root
	load    Loader
	attempt reach.Attempt
	receipt Receipt
	expires time.Time
	used    atomic.Bool
	closed  atomic.Bool
	disk    sync.Mutex
}

func (c *localConnection) Source() string { return c.receipt.Source }

func (c *localConnection) Close() error {
	c.closed.Store(true)
	c.disk.Lock()
	c.disk.Unlock()
	return nil
}

func (c *localConnection) check(ctx context.Context) error {
	if ctx.Err() != nil || c.closed.Load() || !time.Now().Before(c.expires) {
		return reach.ErrDenied
	}
	return nil
}

func (c *localConnection) read(ctx context.Context) ([]byte, error) {
	c.disk.Lock()
	defer c.disk.Unlock()
	if err := c.verify(ctx); err != nil {
		return nil, err
	}
	leaf := c.receipt.StageID
	info, err := c.root.Lstat(leaf)
	if err != nil || !info.Mode().IsRegular() {
		return nil, reach.ErrDenied
	}
	if info.Size() != c.receipt.StageSize {
		return nil, reach.ErrBounds
	}
	file, err := openStaged(c.root, leaf)
	if err != nil {
		return nil, reach.ErrDenied
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || opened.Size() != c.receipt.StageSize {
		return nil, reach.ErrDenied
	}
	body := make([]byte, int(c.receipt.StageSize))
	for offset := 0; offset < len(body); {
		if err := c.verify(ctx); err != nil {
			return nil, err
		}
		n, err := io.ReadFull(file, body[offset:min(offset+(32<<10), len(body))])
		if err != nil {
			return nil, reach.ErrDenied
		}
		offset += n
	}
	// The final stat does not consume an extra byte at the exact grant cap.
	final, err := file.Stat()
	if err != nil || final.Size() != c.receipt.StageSize {
		return nil, reach.ErrBounds
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != c.receipt.StageSHA256 {
		return nil, reach.ErrDenied
	}
	return body, c.check(ctx)
}

func (c *localConnection) verify(ctx context.Context) error {
	if err := c.check(ctx); err != nil {
		return err
	}
	current, _, err := c.load(ctx, c.attempt.Execution)
	if err != nil || current.Execution != c.attempt.Execution || current.Scope != c.attempt.Scope ||
		current.CaseID != c.attempt.CaseID || current.SourceOwner != c.receipt.SourceOwner {
		return reach.ErrDenied
	}
	return c.check(ctx)
}

type connector struct {
	source       string
	sourceKeyRef string
}

// SourceVerification identifies the independent key for one registered source.
type SourceVerification struct {
	Source string
	Key    evidence.CustodyVerificationKey
}

// WorkerProfile and CustodyProfile are registered together. A matching source
// key enables normalized source-signature verification by custody.
func WorkerProfile(verification ...SourceVerification) brokered.Profile {
	var c connector
	if len(verification) == 1 {
		v := verification[0]
		if opaque(v.Source) && opaque(v.Key.Reference) && len(v.Key.PublicKey) == ed25519.PublicKeySize {
			c.source, c.sourceKeyRef = v.Source, v.Key.Reference
		}
	}
	return brokered.Profile{ID: profileID, Revision: revision, Connector: c}
}

func CustodyProfile(sourceKey evidence.CustodyVerificationKey) brokered.CustodyProfile {
	sourceKey.PublicKey = bytes.Clone(sourceKey.PublicKey)
	return brokered.CustodyProfile{
		ID: profileID, Revision: revision, SourceKey: sourceKey,
		Parameters: map[string]string{"method": "bounded-local-import-v1"},
		Classify: func(item reach.Item) reach.Classification {
			switch item.OriginalName {
			case ordinaryName:
				return reach.Ordinary
			case secretName:
				return reach.SuspectedSecret
			default:
				return reach.Uncertain
			}
		},
	}
}

type provenance struct {
	Receipt         Receipt `json:"receipt"`
	ReceiptDigest   string  `json:"receipt_sha256"`
	SourceTimeBasis string  `json:"source_time_basis"`
}

func (p connector) Collect(ctx context.Context, conn broker.Connection, scope reach.Scope, sink reach.Sink) error {
	c, ok := conn.(*localConnection)
	if !ok || sink == nil || scope != c.attempt.Scope || !c.used.CompareAndSwap(false, true) || c.check(ctx) != nil {
		return reach.ErrDenied
	}
	ctx, cancel := context.WithDeadline(ctx, c.expires)
	defer cancel()
	receipt := c.receipt
	coverage := reach.Coverage{State: reach.CoverageUnknown, ExpectedClasses: slices.Clone(receipt.Classes)}
	cursor := reach.Cursor(scope.Target.Boundary)
	if previous, ok := sink.Resume(); ok && previous.Cursor == cursor && c.attempt.HasEvidence {
		if previous.Coverage.State != reach.CoverageUnknown {
			return reach.ErrDenied
		}
		return safeSinkError(sink.Checkpoint(ctx, cursor, previous.Coverage))
	}
	u, limit := c.attempt.Usage, scope.Limits
	// An admitted import can have already read its entire object even if
	// capture never began. Do not read it a second time under the same grant.
	if u.Requests != 0 || u.Pages != 0 || u.Objects < 0 || u.Bytes < 0 ||
		limit.Requests <= 0 || limit.Pages <= 0 || limit.Objects <= u.Objects || limit.Bytes < u.Bytes ||
		receipt.StageSize > limit.Bytes-u.Bytes || limit.Deadline <= 0 || limit.Concurrent <= 0 {
		return reach.ErrBounds
	}
	if err := sink.Page(ctx); err != nil {
		return safeSinkError(err)
	}
	if err := sink.Request(ctx); err != nil {
		return safeSinkError(err)
	}
	body, err := c.read(ctx)
	if err != nil {
		return err
	}
	disposition, err := inspect(ctx, receipt.Format, body)
	if err != nil {
		return err
	}
	coverage.WindowStart, coverage.WindowEnd, err = auditObservation(ctx, receipt, body)
	if err != nil {
		return err
	}
	if receipt.SuspectedFilename {
		disposition = secretName
	}
	if err := c.verify(ctx); err != nil {
		return err
	}
	// Task 3 requires an in-window SourceTime. When this format supplies no
	// observed event time, use the approved-window start solely as an anchor.
	sourceTime, basis := receipt.WindowStart, "approved-window-anchor"
	if !coverage.WindowStart.IsZero() {
		sourceTime, basis = coverage.WindowStart, "observed-event-time"
	}
	metadata, err := json.Marshal(provenance{Receipt: receipt, ReceiptDigest: scope.Target.Boundary, SourceTimeBasis: basis})
	if err != nil || len(metadata) > 4096 {
		return reach.ErrDenied
	}
	item := reach.Item{
		Source: receipt.Source, ObjectKey: receipt.StageID, Version: receipt.Version,
		OriginalName: disposition, Size: receipt.StageSize, SourceTime: sourceTime,
		ProviderReceipt: string(metadata), SHA256: receipt.SourceSHA256,
	}
	if sig := receipt.SourceSignature; sig != nil && sig.Scheme == "ed25519-sha256" && sig.KeyRef == p.sourceKeyRef && receipt.Source == p.source {
		item.SourceSignature = &reach.SourceSignature{KeyRef: sig.KeyRef, Signature: sig.Value}
	}
	if err := sink.Put(ctx, item, &nativeReader{body: body}); err != nil {
		return safeSinkError(err)
	}
	return safeSinkError(sink.Checkpoint(ctx, cursor, coverage))
}

// The exact last chunk carries EOF. Task 3 cannot authorize a probe after the
// final byte when the object consumes the entire remaining grant budget.
type nativeReader struct{ body []byte }

func (r *nativeReader) Read(p []byte) (int, error) {
	n := copy(p, r.body)
	r.body = r.body[n:]
	if len(r.body) == 0 {
		return n, io.EOF
	}
	return n, nil
}

func safeSinkError(err error) error {
	if err == nil {
		return nil
	}
	for _, safe := range []error{reach.ErrBounds, reach.ErrDenied, reach.ErrUnsupported, brokered.ErrStopped} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	return brokered.ErrCollectionFailed
}
