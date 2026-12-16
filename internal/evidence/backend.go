package evidence

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"time"
)

// BlobBackend is a provisional bounded fixture interface. CaseID must come
// from current authority and receipts from the trusted custody record.
type BlobBackend interface {
	PutVerified(context.Context, BlobWrite) (BlobReceipt, error)
	OpenRecorded(context.Context, BlobReceipt) (io.ReadCloser, error)
}

type BlobWrite struct {
	CaseID, SHA256 string
	Data           []byte
}

type BlobReceipt struct {
	CaseID, Object, Version, SHA256 string
	Size                            int64
	CheckedAt                       time.Time
}

var errBlob = errors.New("blob verification failed")

func blobKey(scope, hash string) string {
	return fmt.Sprintf("%x/%s", sha256.Sum256([]byte(scope)), hash)
}

func (w BlobWrite) verified(scope string) bool {
	return scope != "" && scope == w.CaseID && len(w.Data) <= 8<<20 && fmt.Sprintf("%x", sha256.Sum256(w.Data)) == w.SHA256
}

func (w BlobWrite) receipt(version string) BlobReceipt {
	return BlobReceipt{CaseID: w.CaseID, Object: blobKey(w.CaseID, w.SHA256), Version: version, SHA256: w.SHA256, Size: int64(len(w.Data)), CheckedAt: time.Now().UTC()}
}

func (r BlobReceipt) valid(scope string) bool {
	return scope != "" && scope == r.CaseID && ValidHash(r.SHA256) && r.Object == blobKey(scope, r.SHA256) && r.Version != "" && r.Size >= 0 && r.Size <= 8<<20 && !r.CheckedAt.IsZero()
}

// StoreBackend gives existing content-addressed files a logical case key.
// A filesystem version is the verified content hash.
type StoreBackend struct {
	CaseID string
	Store  *Store
}

func (b *StoreBackend) PutVerified(ctx context.Context, w BlobWrite) (BlobReceipt, error) {
	if b.Store == nil || !w.verified(b.CaseID) {
		return BlobReceipt{}, errBlob
	}
	res, err := b.Store.PutFileExpecting(ctx, bytes.NewReader(w.Data), 8<<20, w.SHA256)
	if err != nil {
		return BlobReceipt{}, err
	}
	defer res.Release()
	return w.receipt(res.Hash), nil
}

func (b *StoreBackend) OpenRecorded(ctx context.Context, r BlobReceipt) (io.ReadCloser, error) {
	if b.Store == nil || !r.valid(b.CaseID) || r.Version != r.SHA256 {
		return nil, errBlob
	}
	reader, err := b.Store.OpenRecorded(ctx, r.SHA256, r.Size)
	if err != nil {
		return nil, err
	}
	return reader, nil
}
