package briefs

import (
	"context"
	"errors"
	"strings"
	"time"
)

// UpdateJobs can only lease work and return drafts for review.
type UpdateJobs interface {
	ClaimBriefUpdate(context.Context, string) (*Slot, error)
	CompleteBriefUpdate(context.Context, string, Slot, ProductView) error
}

func RunUpdateWorker(ctx context.Context, jobs UpdateJobs, project func(context.Context, Slot) (ProductView, error), workerID string) error {
	if jobs == nil || project == nil || strings.TrimSpace(workerID) == "" || len(workerID) > 128 {
		return errors.New("invalid brief worker configuration")
	}
	for ctx.Err() == nil {
		slot, err := jobs.ClaimBriefUpdate(ctx, workerID)
		if err == nil && slot != nil && ctx.Err() == nil {
			view, err := project(ctx, *slot)
			if err == nil && ctx.Err() == nil {
				if err := jobs.CompleteBriefUpdate(ctx, workerID, *slot, view); err == nil {
					continue
				}
			}
		}
		// An ambiguous commit might already have queued a draft. Return to
		// claim and let the ledger choose when a lease can be retried.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return ctx.Err()
}
