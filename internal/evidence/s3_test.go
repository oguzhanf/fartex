package evidence

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"testing"
)

type fixtureBucket struct {
	obj    versionedBlob
	mode   string
	writes int
}

func (f *fixtureBucket) Create(_ context.Context, key string, data []byte) error {
	f.writes++
	if f.mode == "interrupted" {
		return errors.New("multipart interrupted")
	}
	if f.obj.Key != "" {
		return errors.New("already exists")
	}
	f.obj = versionedBlob{Key: key, Version: "v1", Held: true, Data: append([]byte(nil), data...)}
	if f.mode == "lost ack" {
		return errors.New("commit unknown")
	}
	return nil
}

func (f *fixtureBucket) Read(_ context.Context, key, version string) (versionedBlob, error) {
	if key != f.obj.Key || (version != "" && version != f.obj.Version) {
		return versionedBlob{}, errors.New("missing")
	}
	obj := f.obj
	switch f.mode {
	case "bytes":
		obj.Data = []byte("other")
	case "version":
		obj.Version = ""
	case "changed":
		obj.Version = "v2"
	case "key":
		obj.Key = "foreign"
	case "hold":
		obj.Held = false
	}
	return obj, nil
}

func TestM8TeamCustodyRequiresVerifiedObject(t *testing.T) {
	ctx := t.Context()
	data := []byte("proof")
	req := BlobWrite{CaseID: "c1", Data: data, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	for _, mode := range []string{"interrupted", "bytes", "version", "key", "hold", "scope", "hash"} {
		t.Run(mode, func(t *testing.T) {
			f := &fixtureBucket{mode: mode}
			b := &S3{CaseID: "c1", Objects: f}
			bad := req
			if mode == "scope" {
				bad.CaseID = "c2"
			}
			if mode == "hash" {
				bad.SHA256 = fmt.Sprintf("%x", sha256.Sum256(nil))
			}
			if got, err := b.PutVerified(ctx, bad); err == nil || got != (BlobReceipt{}) {
				t.Fatal("unverified receipt")
			}
			if (mode == "scope" || mode == "hash") && f.writes != 0 {
				t.Fatal("wrote before validation")
			}
		})
	}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	f := &fixtureBucket{mode: "lost ack"}
	for _, b := range []BlobBackend{&StoreBackend{CaseID: "c1", Store: store}, &S3{CaseID: "c1", Objects: f}} {
		ref, err := b.PutVerified(ctx, req)
		if err != nil || ref.CaseID != "c1" || ref.Version == "" || ref.Object == "" || ref.Size != 5 || ref.SHA256 != req.SHA256 || ref.CheckedAt.IsZero() {
			t.Fatalf("receipt %v %v", ref, err)
		}
		again, err := b.PutVerified(ctx, req)
		if err != nil || again.Version != ref.Version || again.Object != ref.Object {
			t.Fatal("retry changed immutable binding")
		}
		r, err := b.OpenRecorded(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		r.Close()
		if err != nil || string(got) != "proof" {
			t.Fatal("wrong bytes")
		}
		foreign := ref
		foreign.CaseID = "c2"
		if r, err := b.OpenRecorded(ctx, foreign); r != nil || err == nil {
			t.Fatal("foreign receipt")
		}
		if _, ok := b.(*S3); ok {
			for _, mode := range []string{"changed", "bytes", "hold"} {
				f.mode = mode
				if r, err := b.OpenRecorded(ctx, ref); r != nil || err == nil {
					t.Fatalf("opened after %s", mode)
				}
			}
		}
	}
}
