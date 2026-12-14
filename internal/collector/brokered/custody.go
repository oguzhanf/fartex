package brokered

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

type CustodyLedger interface {
	VerifyReach(context.Context, string, reach.Execution) (reach.Scope, error)
	CommitBrokered(context.Context, string, reach.Execution, evidence.SignedCustodyRecord) error
	CheckpointBrokered(context.Context, string, reach.Execution, reach.Checkpoint, evidence.SignedCustodyRecord) error
	FinishBrokered(context.Context, string, reach.Execution, reach.Outcome, evidence.SignedCustodyRecord) error
}

// CustodyProfile is configured by the custody service. Classification can
// match trusted metadata only. With no explicit ordinary decision, custody
// seals the original. Classifiers never receive a reader or source session.
type CustodyProfile struct {
	ID         string
	Revision   int64
	Parameters map[string]string
	SourceKey  evidence.CustodyVerificationKey
	Classify   func(reach.Item) reach.Classification
}

type Custody struct {
	published  *evidence.Store
	restricted *evidence.RestrictedStore
	signer     evidence.CustodySigner
	ledger     CustodyLedger
	profiles   []CustodyProfile
}

// NewCustody belongs to the custody service composition. Its published and
// restricted stores are private to M2. The executor uses CustodyClient.
func NewCustody(published *evidence.Store, restricted *evidence.RestrictedStore, signer evidence.CustodySigner, ledger CustodyLedger, profiles ...CustodyProfile) *Custody {
	return &Custody{published: published, restricted: restricted, signer: signer, ledger: ledger, profiles: profiles}
}

func (c *Custody) current(ctx context.Context, a reach.Attempt) error {
	if c.ledger == nil || c.signer == nil {
		return ErrCollectionFailed
	}
	scope, err := c.ledger.VerifyReach(ctx, a.CaseID, a.Execution)
	if err != nil || scope != a.Scope {
		return reach.ErrDenied
	}
	return nil
}

func (c *Custody) profile(a reach.Attempt) CustodyProfile {
	index := slices.IndexFunc(c.profiles, func(p CustodyProfile) bool {
		return p.ID == a.Scope.Target.ProfileID && p.Revision == a.Scope.Target.ProfileRevision
	})
	if index < 0 {
		return CustodyProfile{}
	}
	return c.profiles[index]
}

func (c *Custody) Capture(ctx context.Context, a reach.Attempt, version string, item reach.Item, input io.Reader) error {
	if err := c.current(ctx, a); err != nil {
		return err
	}
	if c.restricted == nil || !validItem(a, item) || input == nil || item.Size > a.Scope.Limits.Bytes {
		return reach.ErrBounds
	}
	profile := c.profile(a)
	object := evidence.AcquisitionObject{ObjectKey: item.ObjectKey, Version: item.Version, OriginalName: item.OriginalName,
		SourceTime: item.SourceTime, Size: item.Size, ProviderReceipt: item.ProviderReceipt, SourceSHA256: item.SHA256}
	if item.SourceSignature != nil {
		object.SourceSignature = &evidence.SuppliedSourceSignature{KeyRef: item.SourceSignature.KeyRef, Signature: bytes.Clone(item.SourceSignature.Signature)}
	}
	staged, err := c.restricted.StageAcquisition(ctx, input, item.Size, item.SHA256, object.SourceSignature, profile.SourceKey)
	if err != nil {
		return verifyFailure(object, err)
	}
	defer staged.Close()
	if staged.Size != item.Size {
		return ErrCollectionFailed
	}
	if err := c.current(ctx, a); err != nil {
		return err
	}
	object.SHA256, object.Verification = staged.Hash, staged.Verification
	// Classification sees the locally verified digest even for providers
	// without a checksum. Keep the source's own claim unchanged in custody.
	item.SHA256 = staged.Hash
	if profile.Classify != nil && profile.Classify(item) == reach.Ordinary {
		if c.published == nil {
			return ErrCollectionFailed
		}
		result, err := staged.Publish(ctx, c.published)
		if err != nil {
			return err
		}
		defer result.Release()
	} else {
		receipt, err := c.restricted.Seal(ctx, staged)
		if err != nil {
			return err
		}
		object.Restricted = &receipt
	}
	object.TransferredAt = custodyTime()
	manifest := c.manifest(a, version, profile, "received", reach.Coverage{State: reach.CoverageUnknown})
	manifest.Object = &object
	record, err := c.signer.SignManifest(ctx, manifest)
	if err != nil {
		return err
	}
	return c.ledger.CommitBrokered(ctx, a.CaseID, a.Execution, record)
}

type sourceFailure struct {
	object evidence.AcquisitionObject
}

func (*sourceFailure) Error() string { return "source verification failed" }

func verifyFailure(o evidence.AcquisitionObject, err error) error {
	o.Verification = evidence.SourceVerification{SHA256: evidence.VerificationUnavailable, Signature: evidence.VerificationUnavailable}
	switch {
	case errors.Is(err, evidence.ErrHashMismatch), errors.Is(err, evidence.ErrBadHash):
		o.Verification.SHA256 = evidence.VerificationFailed
	case errors.Is(err, evidence.ErrSourceVerification):
		o.Verification.Signature = evidence.VerificationFailed
		if o.SourceSHA256 != "" {
			o.Verification.SHA256 = evidence.VerificationVerified
		}
	default:
		return err
	}
	return &sourceFailure{object: o}
}

func (c *Custody) SaveCheckpoint(ctx context.Context, a reach.Attempt, checkpoint reach.Checkpoint) error {
	if err := c.current(ctx, a); err != nil {
		return err
	}
	if !validCoverage(a, checkpoint.Coverage) || len(checkpoint.Cursor) > 4096 {
		return reach.ErrBounds
	}
	digest := sha256.Sum256([]byte(checkpoint.Cursor))
	receipt := evidence.CheckpointReceipt{TenantID: a.Scope.TenantID, CaseID: a.CaseID,
		CollectionID: a.Execution.CollectionID, JobID: a.Execution.JobID, Worker: a.Execution.Worker,
		LeaseGeneration: a.Execution.LeaseGeneration, RequestID: a.RequestID,
		CursorSHA256: hex.EncodeToString(digest[:]), RecordedAt: custodyTime(), Coverage: checkpoint.Coverage}
	record, err := c.signer.SignCheckpoint(ctx, receipt)
	if err != nil {
		return err
	}
	return c.ledger.CheckpointBrokered(ctx, a.CaseID, a.Execution, checkpoint, record)
}

func (c *Custody) Finish(ctx context.Context, a reach.Attempt, version string, outcome reach.Outcome, captureErr error) error {
	if err := c.current(ctx, a); err != nil {
		return err
	}
	if !validCoverage(a, outcome.Coverage) {
		return ErrCollectionFailed
	}
	manifest := c.manifest(a, version, c.profile(a), string(outcome.State), cloneCoverage(outcome.Coverage))
	var failure *sourceFailure
	if errors.As(captureErr, &failure) {
		manifest.FailedVerification = &failure.object
	}
	record, err := c.signer.SignManifest(ctx, manifest)
	if err != nil {
		return err
	}
	return c.ledger.FinishBrokered(ctx, a.CaseID, a.Execution, outcome, record)
}

func (c *Custody) manifest(a reach.Attempt, version string, profile CustodyProfile, status string, coverage reach.Coverage) evidence.AcquisitionManifest {
	return evidence.AcquisitionManifest{TenantID: a.Scope.TenantID, CaseID: a.CaseID, CollectionID: a.Execution.CollectionID,
		JobID: a.Execution.JobID, Worker: a.Execution.Worker, LeaseGeneration: a.Execution.LeaseGeneration,
		RequestID: a.RequestID, AuthorityRecord: a.AuthorityRecord, AuthorityDigest: a.AuthorityDigest,
		ApproverID: a.ApproverID, RequesterID: a.RequesterID, Source: a.Scope.Target.Source, SourceOwner: a.SourceOwner,
		CollectorVersion: version, TargetID: a.Scope.Target.ID, TargetRevision: a.Scope.Target.Revision,
		ProfileID: a.Scope.Target.ProfileID, ProfileRevision: a.Scope.Target.ProfileRevision, PolicyRevision: a.Scope.PolicyRevision,
		Parameters: maps.Clone(profile.Parameters), RequestedStart: a.Scope.WindowStart, RequestedEnd: a.Scope.WindowEnd,
		ReceivedAt: custodyTime(), Status: status, Coverage: coverage}
}

func custodyTime() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }
