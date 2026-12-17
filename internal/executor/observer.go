package executor

import (
	"context"

	"github.com/oguzhanf/fartex/internal/containment"
)

// Inspector supplies read-only preflight facts. Preflight does not prove effect.
type Inspector interface {
	Current(context.Context, containment.TargetRef, containment.DefinitionRef) (containment.ObservedState, error)
}

// Observer is the independent read path. Only ledger verification of its
// attestation against current trust and custody can produce a case verdict.
type Observer interface {
	Observe(context.Context, containment.Intent) (containment.Observation, error)
}
