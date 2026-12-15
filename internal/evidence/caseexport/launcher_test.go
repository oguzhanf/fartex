package caseexport_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/evidence/caseexport"
	"github.com/oguzhanf/fartex/internal/launcher"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/custodyadapter"
)

func TestM8CaseExportLauncherRoundTrip(t *testing.T) {
	ex, re := caseexport.NewLauncherFixture(t)
	m := ex.Policy.Manifest
	s := m.Scope
	snap := ledger.CustodySnapshot{
		CustodyScope:  ledger.CustodyScope{Deployment: s.Deployment, CaseID: s.CaseID, OperatorID: s.OperatorID, PolicyDigest: s.GrantDigest},
		SchemaVersion: 37,
		Checkpoint:    s.Checkpoint, Cutoff: s.Cutoff, Watermark: s.Watermark, Holds: s.Holds, PendingRecovery: s.PendingRecovery, Gaps: s.Gaps,
	}
	for _, b := range m.Briefs {
		snap.Briefs = append(snap.Briefs, ledger.CustodyBrief(b))
	}
	for _, e := range m.Entries {
		switch e.Kind {
		case "original":
			snap.Originals = append(snap.Originals, ledger.CustodyOriginal{ID: e.ID, SHA256: e.SHA256, CustodyHash: e.CustodyHash, SizeBytes: e.SizeBytes, Version: e.StorageVersion})
		case "segment":
			o := snap.Originals[0]
			snap.Segments = append(snap.Segments, analysis.Segment{ID: e.ID, CaseID: e.CaseID, SHA256: e.SHA256, Bytes: e.SizeBytes, GenerationID: e.StorageVersion, Rows: m.ExpectedRows, EvidenceID: o.ID, SourceSHA256: o.SHA256, SourceSize: o.SizeBytes})
		}
	}
	check := func() error { return custodyadapter.CheckCustodyManifest(snap, m) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	snap.PolicyDigest = ""
	if check() == nil {
		t.Fatal("missing grant accepted")
	}
	snap.PolicyDigest = s.GrantDigest
	snap.Segments[0].Rows++
	if check() == nil {
		t.Fatal("wrong Parquet row count accepted")
	}
	snap.Segments[0].Rows--
	snap.Briefs[0].Version++
	if check() == nil {
		t.Fatal("wrong M7 release accepted")
	}
	snap.Briefs[0].Version--
	snap.Originals[0].SizeBytes++
	if check() == nil {
		t.Fatal("wrong original accepted")
	}
	snap.Originals[0].SizeBytes--
	path := filepath.Join(t.TempDir(), "policy")
	data, err := json.Marshal(ex.Policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	config := launcher.CaseCustody{
		PolicyFile: path, PolicySHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
		ExportRequest: func(_ context.Context, p []byte) (caseexport.ExportRequest, error) {
			req := ex
			req.Policy = caseexport.SignedPolicy{}
			if err := json.Unmarshal(p, &req.Policy); err != nil {
				return req, err
			}
			return req, custodyadapter.CheckCustodyManifest(snap, req.Policy.Manifest)
		},
		RestoreRequest: func(_ context.Context, p []byte) (caseexport.RestoreRequest, error) {
			req := re
			req.Policy = caseexport.SignedPolicy{}
			err := json.Unmarshal(p, &req.Policy)
			return req, err
		},
	}
	var output bytes.Buffer
	run := func(want int, args ...string) {
		t.Helper()
		output.Reset()
		l := launcher.New(nil, &output).WithCaseCustody(config)
		if got := l.Execute(t.Context(), append([]string{"evidence"}, args...)); got != want {
			t.Fatalf("code %d: %s", got, output.String())
		}
		if strings.Contains(output.String(), ex.Out) || strings.Contains(output.String(), re.Target) || strings.Contains(output.String(), ex.Policy.Manifest.Scope.CaseID) {
			t.Fatal("custody input disclosed")
		}
		if want == 0 && !strings.Contains(output.String(), "retain") {
			t.Fatal("missing retain disposition")
		}
	}
	run(1, "export", "--out", ex.Out+"-other")
	run(0, "export", "--out", "@policy")
	config.ExportRequest = nil
	run(1, "verify-restore", "--input", re.Input, "--target", re.Target+"-other")
	run(0, "verify-restore", "--input", re.Input, "--target", "@policy")
	run(1, "verify-restore", "--input", re.Input, "--target", re.Target)
}
