package caseexport

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// staged owns only files it created exclusively in its private directory.
type staged struct {
	dir   string
	names []string
}

func stage(parent string) (*staged, error) {
	dir, err := os.MkdirTemp(parent, ".m8-case-")
	if err != nil {
		return nil, err
	}
	return &staged{dir: dir}, nil
}
func (s *staged) discard() {
	for _, name := range s.names {
		_ = os.Remove(filepath.Join(s.dir, name))
	}
	_ = os.Remove(s.dir)
}
func (s *staged) write(name string, write func(io.Writer) error) error {
	f, err := os.OpenFile(filepath.Join(s.dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	s.names = append(s.names, name)
	err = write(f)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Every chunk authenticates its position, object and complete policy. The
// signed length determines the exact framing and an extra byte fails closed.
func (v verified) transfer(ctx context.Context, e Entry, in io.Reader, out io.Writer, encrypt bool) error {
	h := sha256.New()
	buf := make([]byte, chunk+v.aead.Overhead())
	for offset := int64(0); offset < e.SizeBytes; offset += chunk {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(int64(chunk), e.SizeBytes-offset)
		aad := []byte(v.hash + "/" + e.ID + "/" + strconv.FormatInt(offset, 10))
		if !encrypt {
			n += int64(v.aead.Overhead())
		}
		data := buf[:n]
		if _, err := io.ReadFull(in, data); err != nil {
			return refused
		}
		if encrypt {
			h.Write(data)
			data = v.aead.Seal(nil, nil, data, aad)
		} else {
			plain, err := v.aead.Open(nil, nil, data, aad)
			if err != nil {
				return refused
			}
			h.Write(plain)
			data = plain
		}
		if _, err := out.Write(data); err != nil {
			return err
		}
	}
	if n, err := in.Read(buf[:1]); n != 0 || err != io.EOF || hex.EncodeToString(h.Sum(nil)) != e.SHA256 {
		return refused
	}
	return nil
}

func Export(ctx context.Context, req ExportRequest) (ExportReceipt, error) {
	fail := ExportReceipt{Retain: true}
	m := req.Policy.Manifest
	parent := filepath.Dir(req.Out)
	if req.Open == nil || req.Signer == nil || !separate(req.Out, req.Boundary) || !separate(m.Target, req.Boundary) {
		return fail, refused
	}
	if st, err := os.Stat(req.Boundary); err != nil || !st.IsDir() {
		return fail, refused
	}
	if _, err := os.Lstat(req.Out); !os.IsNotExist(err) {
		return fail, refused
	}
	v, err := authorize(ctx, req.Policy, req.Trust, req.Out, m.Target, parent)
	if err != nil {
		return fail, err
	}
	s, err := stage(parent)
	if err != nil {
		return fail, err
	}
	defer func() {
		if s != nil {
			s.discard()
		}
	}()
	for _, e := range m.Entries {
		err = s.write(e.Path, func(dst io.Writer) error {
			src, version, err := req.Open(ctx, e.ID)
			if err != nil || src == nil {
				return refused
			}
			defer src.Close()
			if version != e.StorageVersion {
				return refused
			}
			return v.transfer(ctx, e, src, dst, true)
		})
		if err != nil {
			return fail, err
		}
	}
	if err = syncDir(s.dir); err != nil {
		return fail, err
	}
	if req.interrupt != nil {
		if err = req.interrupt("before-seal"); err != nil {
			return fail, err
		}
	}
	message := append([]byte("fartex/custody/v1/"), v.raw...)
	signature, err := req.Signer.Sign(rand.Reader, message, crypto.Hash(0))
	if err != nil || !ed25519.Verify(req.Trust.Signer, message, signature) {
		return fail, refused
	}
	err = s.write("manifest.enc", func(w io.Writer) error {
		_, err := w.Write(v.aead.Seal(nil, nil, append(signature, v.raw...), []byte(v.hash)))
		return err
	})
	if err != nil {
		return fail, err
	}
	if err = syncDir(s.dir); err != nil {
		return fail, err
	}
	if req.interrupt != nil {
		if err = req.interrupt("after-seal"); err != nil {
			return fail, err
		}
	}
	if ctx.Err() != nil || !m.Expires.After(time.Now()) {
		return fail, refused
	}
	if _, err = os.Lstat(req.Out); !os.IsNotExist(err) {
		return fail, refused
	}
	if err = os.Rename(s.dir, req.Out); err != nil {
		return fail, err
	}
	s = nil
	if err = syncDir(parent); err != nil {
		return fail, err
	}
	return v.receipt(m.Scope), nil
}
