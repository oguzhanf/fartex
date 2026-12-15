// Package replay accepts a single reviewed, synthetic incident recording.
package replay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

type Policy struct {
	Lane           string    `json:"lane"`
	Corpus         int       `json:"corpus"`
	Projection     int       `json:"projection"`
	Playbook       int       `json:"playbook"`
	PlaybookDigest string    `json:"playbook_digest"`
	CaseID         string    `json:"case_id"`
	RunID          string    `json:"run_id"`
	SourceID       string    `json:"source_id"`
	CaseRevision   int       `json:"case_revision"`
	Clock          time.Time `json:"clock"`
}

var errRecording = errors.New("invalid offline recording")

// CaseRevision is the synthetic knowledge revision at Clock. It is not
// derived from a live case. The M4 historical revision reader remains open.
func OfflinePolicy() Policy {
	return Policy{
		Lane: "synthetic-offline", Corpus: 1, Projection: 1, Playbook: 1,
		PlaybookDigest: "73611c38bc3e18bfcff753fe4b54b2b0e56963d4f22332afc945596f98262ca0",
		CaseID:         "00000000-0000-4000-8000-000000000001",
		RunID:          "00000000-0000-4000-8000-000000000002",
		SourceID:       "00000000-0000-4000-8000-000000000003",
		CaseRevision:   1, Clock: time.Date(2021, 6, 10, 21, 0, 0, 0, time.UTC),
	}
}

const (
	maxRecordingBytes = 65536
	maxTurns          = 16
	// This release admits only the reviewed synthetic corpus. Canonical
	// compaction accommodates CRLF without accepting changes to any value.
	recordingDigest = "8a86de5c5af4827babc8568a336a66316d6a7b78277df09110b58ced29895a5c"
)

type recording struct {
	Policy       Policy `json:"policy"`
	PolicyDigest string `json:"policy_digest"`
	RoleDigest   string `json:"role_digest"`
	Turns        []turn `json:"turns"`
}

type turn struct {
	Step          string              `json:"step"`
	Reads         []string            `json:"reads"`
	Projection    gateway.ContextPage `json:"projection"`
	RequestDigest string              `json:"request_digest"`
	Outcome       string              `json:"outcome"`
	Input         int                 `json:"input"`
	Output        int                 `json:"output"`
}

type Provider struct {
	mu     sync.Mutex
	turns  []turn
	next   int
	failed bool
}

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Open accepts inert bytes only. A Reader backed by a socket, file path,
// callback or lazy decompressor cannot perform work during offline admission.
func Open(r io.Reader, policy Policy) (*Provider, error) {
	if policy != OfflinePolicy() {
		return nil, errRecording
	}
	switch v := r.(type) {
	case *bytes.Reader:
		if v == nil {
			return nil, errRecording
		}
	case *bytes.Buffer:
		if v == nil {
			return nil, errRecording
		}
	case *strings.Reader:
		if v == nil {
			return nil, errRecording
		}
	default:
		return nil, errRecording
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxRecordingBytes+1))
	if err != nil || len(raw) > maxRecordingBytes || gateway.ValidateUniqueJSON(raw) != nil {
		return nil, errRecording
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil || digest(compact.Bytes()) != recordingDigest {
		return nil, errRecording
	}
	var doc recording
	dec := json.NewDecoder(&compact)
	dec.DisallowUnknownFields()
	if dec.Decode(&doc) != nil || doc.Policy != policy || len(doc.Turns) == 0 || len(doc.Turns) > maxTurns {
		return nil, errRecording
	}
	metadata, err := json.Marshal(policy)
	if err != nil || digest(metadata) != doc.PolicyDigest {
		return nil, errRecording
	}
	for _, t := range doc.Turns {
		if t.Projection.Role != gateway.AgentRoleLead || digest([]byte(t.Projection.Role)) != doc.RoleDigest ||
			t.Projection.Revision != uint32(policy.Projection) || len(t.Reads) == 0 || t.Reads[0] != t.Projection.Read ||
			t.Input < 1 || t.Output < 1 || (t.Outcome != "success" && t.Outcome != "refusal") {
			return nil, errRecording
		}
		req, err := gateway.ProjectedTurn(policy.RunID, t.Projection)
		if err != nil || t.Output > req.MaxOutputTokens || !t.matches(req) {
			return nil, errRecording
		}
	}
	return &Provider{turns: doc.Turns}, nil
}

func (t turn) matches(req gateway.TurnRequest) bool {
	d, err := gateway.ProjectionDigest(req)
	return err == nil && hex.EncodeToString(d[:]) == t.RequestDigest
}

func (p *Provider) Name() string     { return "replay" }
func (p *Provider) ReplayOnly() bool { return true }
func (p *Provider) ReplayScope() (string, string) {
	if p == nil || len(p.turns) == 0 {
		return "", ""
	}
	policy := OfflinePolicy()
	return policy.CaseID, policy.RunID
}

func (p *Provider) Probe(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed || len(p.turns) == 0 {
		return errRecording
	}
	return ctx.Err()
}

// Verification never advances the cursor. A mismatch permanently closes
// this instance, even if a later caller presents the expected request.
func (p *Provider) verifyLocked(req gateway.TurnRequest) error {
	if p.failed || p.next >= len(p.turns) || !p.turns[p.next].matches(req) {
		p.failed = true
		return errRecording
	}
	return nil
}

func (p *Provider) VerifyReplay(req gateway.TurnRequest) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.verifyLocked(req)
}

func (p *Provider) GenerateTurn(ctx context.Context, req gateway.TurnRequest) (gateway.TurnResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return gateway.TurnResult{}, err
	}
	if err := p.verifyLocked(req); err != nil {
		return gateway.TurnResult{}, err
	}
	t := p.turns[p.next]
	p.next++
	out := gateway.TurnResult{
		UsageKnown: true, Usage: gateway.Usage{InputTokens: t.Input, OutputTokens: t.Output},
		ModelFamily: "replay", ModelID: "replay",
	}
	if t.Outcome == "refusal" {
		out.StopReason = gateway.StopRefused
	} else {
		out.StopReason = gateway.StopEnd
		out.StructuredOutput = json.RawMessage(`{"ok":true}`)
	}
	return out, nil
}

func (p *Provider) Complete() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed || p.next != len(p.turns) || p.next == 0 {
		return errRecording
	}
	return nil
}

// Reads returns only the expected tool trace through consumed turns.
func (p *Provider) Reads() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var reads []string
	for _, t := range p.turns[:p.next] {
		reads = append(reads, t.Reads...)
	}
	return reads
}
