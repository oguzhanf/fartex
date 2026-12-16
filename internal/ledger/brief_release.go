package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oguzhanf/fartex/internal/briefs"
)

// Only the isolated NOLOGIN ledger lane can perform these operations.
// No access, delivery or signing capabilities are installed at startup.
type briefAuthority struct {
	Previous                             *briefs.IssuedBaseline
	queue                                bool
	Record                               briefs.Record
	Work, Revision                       int64
	Proposer, Approver, Key, Incarnation string
	Topics, Recipients                   []string
	At                                   time.Time
}

func loadBriefAuthority(ctx context.Context, tx pgx.Tx, c, stream string, historical *int64) (briefAuthority, error) {
	var a briefAuthority
	err := tx.QueryRow(ctx, "SELECT brief_authority($1,$2,$3)", c, stream, historical).Scan(&a)
	if err == nil {
		a.Record.BindLedgerConfirmations()
	}
	a.At = a.At.UTC()
	slices.Sort(a.Recipients)
	return a, err
}

func (a briefAuthority) audience(stream string) briefs.Audience {
	return briefs.Audience{ID: stream, Handling: "internal", Channel: "portal", Revision: a.Revision, RecipientIDs: a.Recipients}
}
func (a briefAuthority) keys() []briefs.ClaimKey {
	var keys []briefs.ClaimKey
	for _, c := range a.Record.Claims {
		if slices.Contains(a.Topics, c.TopicKey) {
			keys = append(keys, briefs.ClaimKey{ID: c.ID, Revision: c.Revision})
		}
	}
	return keys
}

func latestBrief(ctx context.Context, tx pgx.Tx, c, stream string, kind briefs.Product) (briefs.Release, error) {
	var r briefs.Release
	err := tx.QueryRow(ctx, `SELECT issued FROM brief_releases WHERE case_id=$1 AND audience=$2 AND product=$3 ORDER BY version DESC LIMIT 1`, c, stream, kind).Scan(&r)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return r, err
}

func sameBrief(a, b any) bool      { return bytes.Equal(mustJSON(a), mustJSON(b)) }
func briefHash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func renderBrief(ctx context.Context, v briefs.ProductView, version int64) (briefs.Artifact, error) {
	return briefs.Export(ctx, briefs.ExportInput{Version: version, View: v}, "txt", nil)
}

// Never derive the allowlist, version, predecessor, recipients, or bytes from
// the caller's DTO. Rebuild all of them under the same lock at approval.
func prepareBrief(ctx context.Context, tx pgx.Tx, a briefAuthority, in briefs.StagePreviewCommand) (briefs.Preview, briefs.Artifact, error) {
	var p briefs.Preview
	var file briefs.Artifact
	v := in.View
	stream := v.Audience.ID
	prior, err := latestBrief(ctx, tx, a.Record.Key.CaseID, stream, v.Kind)
	if err != nil {
		return p, file, err
	}
	var expected briefs.ProductView
	if v.Kind == "scheduled_update" {
		expected, err = scheduledPreview(ctx, tx, a, in, prior)
		if err != nil {
			return p, file, err
		}
		supersedes := ""
		for _, entry := range expected.Update.Entries {
			if entry.Kind == "corrected" || entry.Kind == "withdrawn" {
				supersedes = prior.ID
			}
		}
		if in.SupersedesID != "" && in.SupersedesID != supersedes {
			return p, file, ErrNotFound
		}
		in.SupersedesID = supersedes
	} else {
		if in.Slot != nil || prior.ID != in.SupersedesID || prior.ID != "" && (prior.View.Record.Revision >= a.Record.Key.Revision || !slices.Equal(prior.View.Audience.RecipientIDs, a.Recipients)) {
			return p, file, ErrNotFound
		}
		expected, err = briefs.Project(a.Record, v.Kind, a.audience(stream), a.keys(), nil)
	}
	if err != nil || !sameBrief(expected, v) {
		return p, file, ErrNotFound
	}
	selected := 0
	for _, s := range expected.Sections {
		selected += len(s.Claims)
	}
	if selected == 0 {
		return p, file, ErrNotFound
	}
	p = briefs.Preview{ProposerID: a.Proposer, ApproverID: a.Approver, KeyID: a.Key, ProductDigest: expected.Digest, View: expected, Version: prior.Version + 1, PolicyRevision: a.Record.SupportPolicyRevision, WorkRevision: a.Work, Incarnation: a.Incarnation, SupersedesID: in.SupersedesID, Slot: in.Slot}
	file, err = renderBrief(ctx, expected, p.Version)
	if err != nil || len(in.Artifacts) > 0 && !sameBrief(in.Artifacts, []briefs.Artifact{file}) {
		return p, file, ErrNotFound
	}
	p.Artifacts = []briefs.ArtifactRef{file.Ref}
	return p, file, nil
}

func (db *DB) StageBriefPreview(ctx context.Context, actor string, in briefs.StagePreviewCommand) (briefs.Preview, error) {
	var p briefs.Preview
	c, stream := in.View.Record.CaseID, in.View.Audience.ID
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		a, err := loadBriefAuthority(ctx, tx, c, stream, nil)
		if err != nil || actor != a.Proposer {
			return ErrNotFound
		}
		var file briefs.Artifact
		p, file, err = prepareBrief(ctx, tx, a, in)
		if err != nil {
			return err
		}
		p.ID = NewID()
		p.ExpiresAt = a.At.Add(15 * time.Minute)
		p.BindingDigest = p.Digest()
		_, err = tx.Exec(ctx, `INSERT INTO brief_previews(id,case_id,audience,preview,artifact) VALUES ($1,$2,$3,$4,$5)`, p.ID, c, stream, p, file)
		return err
	})
	if err != nil {
		return briefs.Preview{}, ErrNotFound
	}
	return p, nil
}

func (db *DB) ApproveBriefRelease(ctx context.Context, actor string, cmd briefs.ApproveCommand, key []byte) (briefs.Release, error) {
	var issued briefs.Release
	c := cmd.CaseID
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var p briefs.Preview
		var file briefs.Artifact
		if err := tx.QueryRow(ctx, `SELECT preview,artifact FROM brief_previews WHERE case_id=$1 AND id=$2`, c, cmd.PreviewID).Scan(&p, &file); err != nil {
			return err
		}
		stream := p.View.Audience.ID
		a, err := loadBriefAuthority(ctx, tx, c, stream, nil)
		if err != nil || actor != a.Approver || actor == p.ProposerID || a.Key != briefHash(key) || p.KeyID != a.Key ||
			p.BindingDigest != cmd.ExpectedBindingDigest || p.Version != cmd.ExpectedVersion || p.Digest() != p.BindingDigest || p.ID != cmd.PreviewID || a.Incarnation != p.Incarnation ||
			!file.Intact() || len(p.Artifacts) != 1 || file.Ref != p.Artifacts[0] || a.Proposer != p.ProposerID || !sameBrief(a.audience(stream), p.View.Audience) {
			return ErrNotFound
		}
		binding := briefs.ReleaseBinding{Preview: p, ApproverID: actor, KeyID: a.Key}
		var tag []byte
		err = tx.QueryRow(ctx, "SELECT issued,signature FROM brief_releases WHERE preview_id=$1", p.ID).Scan(&issued, &tag)
		if err == nil {
			binding.DecisionID, binding.ReleaseID = issued.DecisionID, issued.ID
			for _, s := range p.View.Sections {
				for _, claim := range s.Claims {
					if !slices.Contains(a.Topics, claim.TopicKey) {
						return ErrNotFound
					}
				}
			}
			if p.View.Record != a.Record.Key || issued.BindingDigest != p.BindingDigest || !sameBrief(issued.View, p.View) {
				return ErrNotFound
			}
			return binding.Verify(key, tag)
		}
		if !errors.Is(err, pgx.ErrNoRows) || !a.At.Before(p.ExpiresAt) {
			return ErrNotFound
		}
		expected, _, err := prepareBrief(ctx, tx, a, briefs.StagePreviewCommand{View: p.View, Artifacts: []briefs.Artifact{file}, SupersedesID: p.SupersedesID, Slot: p.Slot})
		if err != nil {
			return err
		}
		expected.ID, expected.ExpiresAt = p.ID, p.ExpiresAt
		if expected.Digest() != p.BindingDigest {
			return ErrNotFound
		}
		binding.DecisionID, binding.ReleaseID = NewID(), NewID()
		tag, err = binding.Sign(key)
		if err != nil {
			return err
		}
		issued = briefs.Release{ID: binding.ReleaseID, DecisionID: binding.DecisionID, ApproverID: actor, ReleasedBy: actor, BindingDigest: p.BindingDigest, SupersedesID: p.SupersedesID, Version: p.Version, View: p.View, Artifacts: p.Artifacts, Slot: p.Slot, IssuedAt: a.At}
		if _, err = tx.Exec(ctx, `INSERT INTO brief_releases VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, issued.ID, p.ID, c, stream, p.View.Kind, p.Version, issued, tag); err != nil {
			return err
		}
		for _, id := range a.Recipients {
			if _, err = tx.Exec(ctx, "INSERT INTO brief_visibility VALUES ($1,$2)", issued.ID, id); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO brief_delivery VALUES ($1,$2,$3,'available',$4,$5)`, issued.ID, id, "portal-"+id, actor, a.At); err != nil {
				return err
			}
		}
		detail := map[string]any{"case_id": c, "decision_id": issued.DecisionID, "proposer": a.Proposer, "approver": actor, "issuer": actor, "binding": p.BindingDigest, "product": p.View.Kind, "digest": p.ProductDigest, "version": p.Version,
			"release_id": issued.ID, "audience_id": stream, "audience_revision": a.Revision, "channel": p.View.Audience.Channel,
			"audience_digest": briefHash(mustJSON(p.View.Audience)), "policy": p.PolicyRevision, "outcome": "available", "supersedes": p.SupersedesID}
		if err = writeAudit(ctx, tx, a.At, actor, "brief.issue", "brief", issued.ID, detail); err != nil {
			return err
		}
		return writeCaseEvent(ctx, tx, c, a.At, "brief.issued", map[string]string{})
	})
	if err != nil {
		return briefs.Release{}, ErrNotFound
	}
	return issued, nil
}

// A stored artifact is immutable. A read requires both an issuance grant and
// current fixture authority, including support for this historical revision.
func issuedBrief(ctx context.Context, tx pgx.Tx, id, recipient string) (briefs.Release, briefs.Artifact, briefAuthority, error) {
	var r briefs.Release
	var file briefs.Artifact
	var a briefAuthority
	err := tx.QueryRow(ctx, `SELECT r.issued,p.artifact FROM brief_releases r JOIN brief_previews p
 ON p.id=r.preview_id AND p.case_id=r.case_id AND p.audience=r.audience
 JOIN brief_visibility v ON v.release_id=r.id WHERE r.id=$1 AND v.recipient=$2
 AND r.issued->>'id'=r.id::text AND r.issued#>>'{view,record,case_id}'=r.case_id::text
 AND r.issued#>>'{view,audience,id}'=r.audience AND r.issued->>'version'=r.version::text
 AND r.issued->'view'=p.preview->'view' AND r.issued->'artifacts'=p.preview->'artifacts'
 AND r.issued->>'binding_digest'=p.preview->>'binding_digest'`, id, recipient).Scan(&r, &file)
	if err != nil {
		return r, file, a, err
	}
	a, err = loadBriefAuthority(ctx, tx, r.View.Record.CaseID, r.View.Audience.ID, &r.View.Record.Revision)
	if err != nil || a.Record.Key != r.View.Record || !slices.Contains(a.Recipients, recipient) || !sameBrief(a.audience(r.View.Audience.ID), r.View.Audience) ||
		len(r.Artifacts) != 1 || file.Ref != r.Artifacts[0] || !file.Intact() || file.Ref.ContentDigest != r.View.Digest {
		return r, file, a, ErrNotFound
	}
	for _, s := range r.View.Sections {
		for _, claim := range s.Claims {
			if !slices.Contains(a.Topics, claim.TopicKey) {
				return r, file, a, ErrNotFound
			}
		}
	}
	return r, file, a, nil
}

func (db *DB) ReadIssuedBriefFile(ctx context.Context, c, id, actor, format string) (briefs.Artifact, error) {
	file, _, err := db.DownloadBrief(ctx, c, id, actor, format)
	return file, err
}

func (db *DB) DownloadBrief(ctx context.Context, c, id, actor, format string) (briefs.Artifact, int64, error) {
	var file briefs.Artifact
	var version int64
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		r, f, a, err := issuedBrief(ctx, tx, id, actor)
		if err != nil || c != r.View.Record.CaseID || format != "txt" {
			return ErrNotFound
		}
		file = f
		version = r.Version
		if err := writeAudit(ctx, tx, a.At, actor, "brief.download", "brief", id, map[string]any{"case_id": c, "byte_digest": f.Ref.ByteDigest, "version": version, "format": format}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO brief_delivery VALUES ($1,$2,$3,'downloaded',$2,$4)`, id, actor, NewID(), a.At)
		return err
	})
	if err != nil {
		return briefs.Artifact{}, 0, ErrNotFound
	}
	return file, version, nil
}

func (db *DB) RecordBriefDelivery(ctx context.Context, actor string, r briefs.DeliveryReceipt) error {
	if !r.At.IsZero() {
		return ErrNotFound
	}
	return db.recordBriefDelivery(ctx, "", actor, r)
}

// Only authenticated retrieval establishes a successful portal download.
// Synthetic manual receipts can record ambiguity or failure, never success.
func (db *DB) RecordCaseBriefDelivery(ctx context.Context, c, actor string, r briefs.DeliveryReceipt) error {
	if c == "" || r.At.IsZero() {
		return ErrNotFound
	}
	r.At = r.At.UTC().Truncate(time.Microsecond)
	if r.Status == "failed" {
		r.Status = "unavailable"
	}
	return db.recordBriefDelivery(ctx, c, actor, r)
}

func (db *DB) recordBriefDelivery(ctx context.Context, c, actor string, r briefs.DeliveryReceipt) error {
	if r.Channel != "portal" || r.Status != "unknown" && r.Status != "unavailable" || r.Basis != nil || len(r.IdempotencyKey) == 0 || len(r.IdempotencyKey) > 128 {
		return ErrNotFound
	}
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		issued, _, a, err := issuedBrief(ctx, tx, r.ReleaseID, r.RecipientID)
		if err != nil || actor != a.Approver || c != "" && (issued.View.Record.CaseID != c || r.At.Before(issued.IssuedAt) || r.At.After(a.At)) {
			return ErrNotFound
		}
		at := a.At
		if c != "" {
			at = r.At
		}
		token := "receipt-" + briefHash([]byte(r.IdempotencyKey))
		_, err = tx.Exec(ctx, `INSERT INTO brief_delivery VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, r.ReleaseID, r.RecipientID, token, r.Status, actor, at)
		if err != nil {
			return err
		}
		var ok bool
		return tx.QueryRow(ctx, `SELECT true FROM brief_delivery WHERE release_id=$1 AND token=$2 AND recipient=$3 AND status=$4 AND actor=$5 AND ($6 OR at=$7)`, r.ReleaseID, token, r.RecipientID, r.Status, actor, c == "", at).Scan(&ok)
	})
	if err != nil {
		return ErrNotFound
	}
	return nil
}

// LastIssuedBrief is scoped to the named stream operator. The scheduler
// uses a separate internal predecessor lookup that never exposes old prose.
func (db *DB) LastIssuedBrief(ctx context.Context, actor, c, stream string, kind briefs.Product) (*briefs.IssuedBaseline, error) {
	var out *briefs.IssuedBaseline
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		a, err := loadBriefAuthority(ctx, tx, c, stream, nil)
		if err != nil || actor != a.Proposer {
			return ErrNotFound
		}
		r, err := latestBrief(ctx, tx, c, stream, kind)
		if err != nil || r.ID == "" {
			return err
		}
		if _, _, _, err := issuedBrief(ctx, tx, r.ID, a.Recipients[0]); err != nil {
			return err
		}
		out = &briefs.IssuedBaseline{ID: r.ID, View: r.View}
		return nil
	})
	if err != nil {
		return nil, ErrNotFound
	}
	return out, nil
}
