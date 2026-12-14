package ledger

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/reach"
)

// BrokerOpenAuthority verifies every source use against the same database
// incarnation to which the broker's credential volume was bound at startup.
type BrokerOpenAuthority struct {
	ledger      *BrokeredLedger
	incarnation string
}

// StoreIncarnation returns the non-secret identity of the live ledger instance.
func (b *BrokeredLedger) StoreIncarnation(ctx context.Context) (string, error) {
	var incarnation string
	err := b.authority.db.QueryRow(ctx, "SELECT credential_broker_incarnation()").Scan(&incarnation)
	if err != nil {
		return "", brokeredError(err)
	}
	return incarnation, nil
}

func (b *BrokeredLedger) ForBrokerIncarnation(incarnation string) *BrokerOpenAuthority {
	return &BrokerOpenAuthority{ledger: b, incarnation: incarnation}
}

func (b *BrokerOpenAuthority) VerifyBrokerOpen(ctx context.Context, e reach.Execution) (reach.Scope, time.Time, error) {
	if b.incarnation == "" || len(b.incarnation) > 128 || !ValidID(e.CollectionID) || !ValidID(e.JobID) ||
		e.LeaseGeneration <= 0 || !validBrokeredWorker(e.Worker) {
		return reach.Scope{}, time.Time{}, reach.ErrDenied
	}
	var g brokeredGrant
	err := b.ledger.authority.db.inTx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT credential_broker_open_authority($1,$2,$3,$4,$5)",
			e.CollectionID, e.JobID, e.Worker, e.LeaseGeneration, b.incarnation).Scan(&g); err != nil {
			return err
		}
		return b.ledger.verify(ctx, g, e)
	})
	if err != nil {
		return reach.Scope{}, time.Time{}, brokeredError(err)
	}
	return g.Scope, g.Deadline, nil
}
