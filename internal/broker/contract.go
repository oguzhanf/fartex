// Package broker defines the session boundary used by the collection worker.
package broker

import (
	"context"

	"github.com/oguzhanf/fartex/internal/reach"
)

// Connection grants only the operation-specific capability the broker created.
// Close interrupts ongoing reads. Success proves that the session can no
// longer access the source. A separate
// provider lease, if used, must be denied or expire before Close can succeed.
type Connection interface {
	Close() error
}

// Opener is the Task 2 broker boundary. Before returning a capability it must
// recheck current authority and peer/lease identity, and bound upstream access
// to the approved expiry. A failed Open with uncertain dispatch must report
// the failure without reach.ErrNoSession, so custody can fence replacement access.
type Opener interface {
	Open(context.Context, reach.Execution) (Connection, error)
}
