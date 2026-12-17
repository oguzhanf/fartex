package endpoint

import (
	"context"
	"errors"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/collector/vr"
	c "github.com/oguzhanf/fartex/internal/containment"
)

// Adapter has only the broker's single-operation capability. The broker
// checks final admission, current authority and grant signature on use.
type Adapter struct {
	Handle broker.ContainmentHandle
}

var errAdapter = errors.New("endpoint dispatch unavailable")

func (a *Adapter) Dispatch(ctx context.Context, intent c.Intent) (c.DispatchReceipt, error) {
	if a == nil || guardMissing(a.Handle) || ctx == nil || ctx.Err() != nil || !vr.ValidContainmentIntent(intent) {
		return c.DispatchReceipt{}, errAdapter
	}
	r, err := a.Handle.Dispatch(ctx, intent)
	if err != nil || c.ValidateDispatchReceipt(intent, r) != nil {
		return c.DispatchReceipt{}, errAdapter
	}
	return r, nil
}

func (a *Adapter) Close() error {
	if a == nil || guardMissing(a.Handle) || a.Handle.Close() != nil {
		return errAdapter
	}
	return nil
}
