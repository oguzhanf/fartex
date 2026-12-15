package caseexport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"time"

	pq "github.com/parquet-go/parquet-go"
)

// Require a single link even for an inode also named outside the archive.
// Unsupported filesystem metadata fails closed in this Linux fixture.
func uniqueFile(root *os.Root, name string) (*os.File, error) {
	st, err := root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, refused
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, refused
	}
	info, err := f.Stat()
	if err == nil && os.SameFile(st, info) {
		system := reflect.Indirect(reflect.ValueOf(info.Sys()))
		if system.Kind() == reflect.Struct {
			links := system.FieldByName("Nlink")
			if links.CanUint() && links.Uint() == 1 {
				return f, nil
			}
		}
	}
	f.Close()
	return nil, refused
}

func (v verified) authenticate(root *os.Root, key ed25519.PublicKey) error {
	f, err := uniqueFile(root, "manifest.enc")
	if err != nil {
		return err
	}
	defer f.Close()
	size := len(v.raw) + ed25519.SignatureSize + v.aead.Overhead()
	raw, err := io.ReadAll(io.LimitReader(f, int64(size+1)))
	if err != nil || len(raw) != size {
		return refused
	}
	sealed, err := v.aead.Open(nil, nil, raw, []byte(v.hash))
	if err != nil || !bytes.Equal(sealed[ed25519.SignatureSize:], v.raw) {
		return refused
	}
	if !ed25519.Verify(key, append([]byte("fartex/custody/v1/"), v.raw...), sealed[:ed25519.SignatureSize]) {
		return refused
	}
	return nil
}

func VerifyAndRestore(ctx context.Context, req RestoreRequest) (RestoreReceipt, error) {
	fail := RestoreReceipt{ExportReceipt: ExportReceipt{Retain: true}}
	m := req.Policy.Manifest
	v, err := authorize(ctx, req.Policy, req.Trust, req.Input, req.Target, req.Target)
	if err != nil {
		return fail, err
	}
	before, err := os.ReadDir(req.Target)
	if err != nil || len(before) != 0 {
		return fail, refused
	}
	root, err := os.OpenRoot(req.Input)
	if err != nil {
		return fail, err
	}
	defer root.Close()
	names, err := fs.ReadDir(root.FS(), ".")
	if err != nil || len(names) != len(m.Entries)+1 {
		return fail, refused
	}
	if err = v.authenticate(root, req.Trust.Signer); err != nil {
		return fail, err
	}
	s, err := stage(req.Target)
	if err != nil {
		return fail, err
	}
	defer s.discard()
	for _, e := range m.Entries {
		err = s.write(e.ID, func(dst io.Writer) error {
			f, err := uniqueFile(root, e.Path)
			if err != nil {
				return err
			}
			defer f.Close()
			return v.transfer(ctx, e, f, dst, false)
		})
		if err != nil {
			return fail, err
		}
	}
	result, err := reconcile(s.dir, m)
	if err != nil {
		return fail, err
	}
	if ctx.Err() != nil || !m.Expires.After(time.Now()) {
		return fail, refused
	}
	// Only publish fully checked data, never replacing an existing name.
	var installed []string
	defer func() {
		for _, name := range installed {
			a, ea := os.Lstat(filepath.Join(s.dir, name))
			path := filepath.Join(req.Target, name)
			b, eb := os.Lstat(path)
			if ea == nil && eb == nil && os.SameFile(a, b) {
				_ = os.Remove(path)
			}
		}
	}()
	for _, name := range s.names {
		if err = os.Link(filepath.Join(s.dir, name), filepath.Join(req.Target, name)); err != nil {
			return fail, err
		}
		installed = append(installed, name)
	}
	if err = syncDir(req.Target); err != nil {
		return fail, err
	}
	installed = nil
	result.ExportReceipt = v.receipt(m.Scope)
	result.Target = req.Target
	result.Files = int64(len(s.names))
	return result, nil
}

func inspectSegment(path string, e Entry, m Manifest, originals map[string]Entry) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	file, err := pq.OpenFile(f, e.SizeBytes, pq.SkipPageIndex(true), pq.SkipBloomFilters(true))
	if err != nil || file.NumRows() <= 0 || file.NumRows() > 100000 {
		return 0, refused
	}
	rows, err := pq.Read[Event](f, e.SizeBytes)
	if err != nil || int64(len(rows)) != file.NumRows() {
		return 0, refused
	}
	for _, row := range rows {
		source, ok := originals[row.EvidenceID]
		if !ok || row.CaseID != m.Scope.CaseID || row.SHA256 != source.SHA256 || source.CustodyHash != e.CustodyHash {
			return 0, refused
		}
	}
	return int64(len(rows)), nil
}

// Decode the durable fixture ledger and rebuild query indexes without calling
// a source-side service. Each release must resolve to a verified original.
func reconcile(dir string, m Manifest) (RestoreReceipt, error) {
	var r RestoreReceipt
	var snapshot Snapshot
	originals := map[string]Entry{}
	for _, e := range m.Entries {
		switch e.Kind {
		case "original":
			originals[e.ID] = e
		case "ledger":
			b, err := os.ReadFile(filepath.Join(dir, e.ID))
			if err != nil || json.Unmarshal(b, &snapshot) != nil {
				return r, refused
			}
			canonical, err := json.Marshal(snapshot)
			if err != nil || !bytes.Equal(b, canonical) || !reflect.DeepEqual(snapshot.Scope, m.Scope) || snapshot.Schema != m.Schema || snapshot.Migration != m.Migration {
				return r, refused
			}
		}
	}
	for _, e := range m.Entries {
		if e.Kind != "segment" {
			continue
		}
		n, err := inspectSegment(filepath.Join(dir, e.ID), e, m, originals)
		if err != nil {
			return r, err
		}
		r.Rows += n
	}
	if r.Rows != m.ExpectedRows {
		return r, refused
	}
	audit := map[string]bool{}
	effects := map[string]bool{}
	for _, a := range snapshot.Audit {
		if !identifier.MatchString(a.ApprovalID) || !identifier.MatchString(a.EffectID) || effects[a.EffectID] || !a.Verified || originals[a.EvidenceID].ID == "" {
			return r, refused
		}
		effects[a.EffectID] = true
		audit[a.EvidenceID] = true
		r.Audits++
	}
	findings := map[string]string{}
	for _, f := range snapshot.Findings {
		if !identifier.MatchString(f.ID) || findings[f.ID] != "" || !audit[f.EvidenceID] || originals[f.EvidenceID].SHA256 != f.SHA256 {
			return r, refused
		}
		findings[f.ID] = f.EvidenceID
	}
	graph := map[string]string{}
	for _, edge := range snapshot.Graph {
		if !identifier.MatchString(edge.ID) || graph[edge.ID] != "" || findings[edge.FindingID] == "" {
			return r, refused
		}
		graph[edge.ID] = edge.FindingID
	}
	if len(snapshot.Released) != len(m.Briefs) {
		return r, refused
	}
	for i, link := range snapshot.Released {
		if link.Release != m.Briefs[i] || findings[graph[link.GraphID]] == "" {
			return r, refused
		}
		r.QueryMatches++
	}
	return r, nil
}
