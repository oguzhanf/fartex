// Package vrtest provides a fixed offline peer for endpoint contract tests.
// Only tests of the endpoint package import it.
package vrtest

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/collector/vr"
	"github.com/oguzhanf/fartex/internal/collector/vr/cliargs"
	c "github.com/oguzhanf/fartex/internal/containment"
)

const (
	endpointArtifact = "Fartex.Windows.EndpointContainment"
	// SHA-256 of deploy/containment/artifacts/EndpointContainment.yaml (LF).
	endpointSHA256 = "b1d15029638fa8bc2c4a1b267c47f0a697439ec430a873f8f9894e976ec62e2f"
	// Independent recording pin for the exact final CLI argument.
	endpointQuerySHA256 = "468dcb7bc373bfe5603c259a62b9ae05b349a7c7939497d65c2c15a65bd1bc26"
	endpointQuery       = `SELECT collect_client(client_id=ClientId, artifacts=['` + endpointArtifact +
		`'], spec=dict(` + "`" + endpointArtifact + "`" + `=dict(Invitation=Invitation))).flow_id AS FlowId FROM scope()`
)

var errEndpoint = errors.New("recorded endpoint unavailable")

// The recording includes the server and artifact pins alongside the one
// FlowId row. Decode exact keys once each, including escaped duplicates.
func recordedFlow(raw []byte, client string) (string, error) {
	if len(raw) > 2048 {
		return "", errEndpoint
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return "", errEndpoint
	}
	fields := make(map[string]string)
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		var value string
		if _, duplicate := fields[key]; err != nil || !ok || duplicate || d.Decode(&value) != nil || value == "" {
			return "", errEndpoint
		}
		fields[key] = value
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') || d.Decode(new(any)) != io.EOF ||
		len(fields) != 5 || fields["Version"] != "v0.77.4" || fields["ClientId"] != client ||
		fields["Artifact"] != endpointArtifact || fields["ArtifactSHA256"] != endpointSHA256 || !vr.ValidFlowID(fields["FlowId"]) {
		return "", errEndpoint
	}
	return fields["FlowId"], nil
}

const (
	connected uint32 = iota
	challenged
	authenticated
	consumed
	peerClosed
)

// One in-memory connection holds the registered identity, writer pin,
// challenge state and recording. No live runner or credential can be supplied.
type recordedPeer struct {
	state                  atomic.Uint32
	intent                 c.Intent
	writer                 ed25519.PublicKey
	now                    time.Time
	client, flow, evidence string
}

// NewRecordedContainmentPeer models a preverified connection for offline
// contract tests only. Neither a recording nor a flow row proves effect.
func NewRecordedContainmentPeer(r broker.ContainmentRoute, i c.Intent, now time.Time, raw []byte) (broker.ContainmentPeer, error) {
	in := i.Grant.Preview.Input
	if !vr.ValidContainmentIntent(i) || r.Identity != in.Observed.Identity || r.Target != in.Proposal.Target ||
		r.Definition != in.Proposal.Definition || r.TenantID != in.TenantID || r.CaseID != in.CaseID ||
		r.Incarnation != i.Execution.Incarnation || !r.Binding.ValidFor(i) || !now.Before(r.ExpiresAt) ||
		!now.Before(i.Grant.ExpiresAt) || !now.Before(i.SourceDeadline) || now.Before(in.CreatedAt) || now.Before(i.AdmittedAt) {
		return nil, errEndpoint
	}
	// ValidContainmentIntent has checked the exact ledger namespace and suffix.
	client := "C." + strings.TrimPrefix(r.Identity.Endpoint.ClientID, "C_")
	flow, err := recordedFlow(raw, client)
	if err != nil {
		return nil, err
	}
	i.Grant.Preview, err = c.BuildPreview(in)
	if err != nil {
		return nil, errEndpoint
	}
	i.Grant.SignedBinding = slices.Clone(i.Grant.SignedBinding)
	i.ObserverKey = slices.Clone(i.ObserverKey)
	sum := sha256.Sum256(raw)
	return &recordedPeer{intent: i, writer: slices.Clone(r.Binding.WriterKey), now: now, client: client, flow: flow, evidence: hex.EncodeToString(sum[:])}, nil
}

func (p *recordedPeer) Identity() c.Identity {
	return p.intent.Grant.Preview.Input.Observed.Identity
}

func (p *recordedPeer) Authenticate(ctx context.Context, proof broker.ContainmentWriterProof) error {
	if ctx == nil || ctx.Err() != nil || proof == nil || (reflect.ValueOf(proof).Kind() == reflect.Pointer && reflect.ValueOf(proof).IsNil()) || !p.state.CompareAndSwap(connected, challenged) {
		return errEndpoint
	}
	key, ok := proof.Public().(ed25519.PublicKey)
	nonce := proof.Nonce()
	if !ok || !bytes.Equal(key, p.writer) || nonce == [32]byte{} {
		return errEndpoint
	}
	var challenge [32]byte
	rand.Read(challenge[:])
	i := p.intent
	msg := []byte("fartex/containment/writer-proof/v1\x00" + i.OperationID + "\x00" + p.Identity().PeerID + "\x00")
	msg = append(msg, i.TargetDigest[:]...)
	msg = append(msg, nonce[:]...)
	msg = append(msg, challenge[:]...)
	sig, err := proof.Sign(rand.Reader, challenge[:], crypto.Hash(0))
	if err != nil || !ed25519.Verify(p.writer, msg, sig) || ctx.Err() != nil || !p.state.CompareAndSwap(challenged, authenticated) {
		return errEndpoint
	}
	return nil
}

func (p *recordedPeer) Dispatch(ctx context.Context, i c.Intent) (c.DispatchReceipt, error) {
	if ctx == nil || ctx.Err() != nil || !p.state.CompareAndSwap(authenticated, consumed) || !reflect.DeepEqual(p.intent, i) {
		return c.DispatchReceipt{}, errEndpoint
	}
	// Exercise the CLI argument boundary using only a synthetic writer.
	// No collector profile, key file, caller query or arbitrary arguments.
	client := p.client
	replay := vr.RunnerFunc(func(ctx context.Context, args []string, w io.Writer) (string, error) {
		want := []string{"--api_config", "recorded-writer.yaml", "query", "--format", "jsonl",
			"--env", "ClientId=" + client, "--env", "Invitation=" + p.intent.OperationID}
		if ctx.Err() != nil || p.state.Load() != consumed || len(args) != len(want)+1 || !slices.Equal(args[:len(want)], want) {
			return "", errEndpoint
		}
		sum := sha256.Sum256([]byte(args[len(want)]))
		if hex.EncodeToString(sum[:]) != endpointQuerySHA256 {
			return "", errEndpoint
		}
		return "", json.NewEncoder(w).Encode(map[string]string{"FlowId": p.flow})
	})
	var row struct{ FlowId string }
	env := map[string]string{"ClientId": client, "Invitation": i.OperationID}
	args := cliargs.Query("", "recorded-writer", endpointQuery, env)
	var out bytes.Buffer
	if _, err := replay.Run(ctx, args, &out); err != nil || ctx.Err() != nil ||
		json.Unmarshal(out.Bytes(), &row) != nil || row.FlowId != p.flow {
		return c.DispatchReceipt{}, errEndpoint
	}
	return c.DispatchReceipt{OperationID: i.OperationID, AdmissionEpoch: i.AdmissionEpoch, PeerID: p.Identity().PeerID,
		TargetDigest: i.TargetDigest, EffectDigest: i.EffectDigest, Status: c.ReceiptAcknowledged, SourceTime: p.now,
		ProviderRef: strings.Replace(row.FlowId, "F.", "F_", 1), EvidenceRef: p.evidence}, nil
}

func (p *recordedPeer) Close() error {
	p.state.Store(peerClosed)
	return nil
}
