package evidence

import (
	"bytes"
	"context"
	"io"
)

type versionedBlob struct {
	Key, Version string
	Held         bool
	Data         []byte
}

// Create is conditional on absence. Read with no version resolves the
// immutable object after a possibly lost completion acknowledgement.
type immutableObjects interface {
	Create(context.Context, string, []byte) error
	Read(context.Context, string, string) (versionedBlob, error)
}

// S3 models version-pinned readback against an injected fixture, without a client.
type S3 struct {
	CaseID  string
	Objects immutableObjects
}

func (b *S3) read(ctx context.Context, w BlobWrite, version string) (versionedBlob, error) {
	key := blobKey(w.CaseID, w.SHA256)
	obj, err := b.Objects.Read(ctx, key, version)
	if err != nil || ctx.Err() != nil || obj.Key != key || !obj.Held || obj.Version == "" || version != "" && version != obj.Version {
		return versionedBlob{}, errBlob
	}
	w.Data = obj.Data
	if !w.verified(b.CaseID) {
		return versionedBlob{}, errBlob
	}
	return obj, nil
}

func (b *S3) PutVerified(ctx context.Context, w BlobWrite) (BlobReceipt, error) {
	if b.Objects == nil || ctx.Err() != nil || !w.verified(b.CaseID) {
		return BlobReceipt{}, errBlob
	}
	// Only independent readback can resolve success, including retries.
	_ = b.Objects.Create(ctx, blobKey(w.CaseID, w.SHA256), bytes.Clone(w.Data))
	obj, err := b.read(ctx, w, "")
	if err != nil {
		return BlobReceipt{}, err
	}
	return w.receipt(obj.Version), nil
}

func (b *S3) OpenRecorded(ctx context.Context, r BlobReceipt) (io.ReadCloser, error) {
	if b.Objects == nil || !r.valid(b.CaseID) {
		return nil, errBlob
	}
	obj, err := b.read(ctx, BlobWrite{CaseID: r.CaseID, SHA256: r.SHA256}, r.Version)
	if err != nil || int64(len(obj.Data)) != r.Size {
		return nil, errBlob
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(obj.Data))), nil
}
