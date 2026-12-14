package ledger

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oguzhanf/fartex/internal/reach"
)

var (
	ErrReachAdminRequired      = errors.New("a current collection administrator is required")
	ErrReachCaseUnregistered   = errors.New("register the case for collection first")
	ErrReachAuthorityInvalid   = errors.New("provide verified, bounded collection authority for the target")
	ErrReachTargetUnregistered = errors.New("register the target and profile for this case first")
	ErrReachOperatorIneligible = errors.New("a current operator with the requested role is required")
	ErrReachSelfGrant          = errors.New("a second administrator must grant the complementary right")
	ErrReachCaseClosed         = errors.New("collection requires an open case")
	ErrReachAuthorityExpired   = errors.New("collection target authority has expired")
	ErrReachRegistryConflict   = errors.New("collection registration conflicts with an existing record")
)

// RegisterReachCase makes an existing case eligible for the Kit collection registry.
func (db *DB) RegisterReachCase(ctx context.Context, caseID, actorID string) error {
	if !ValidID(caseID) {
		return ErrNotFound
	}
	if !ValidID(actorID) {
		return ErrReachAdminRequired
	}
	_, err := db.Exec(ctx, `SELECT reach_register_case($1,$2)`, caseID, actorID)
	return reachRegistryError(err)
}

// RegisterReachTarget registers a live target with an attested authority record.
func (db *DB) RegisterReachTarget(ctx context.Context, caseID, actorID string, authority reach.Authority, enrolledEndpointID string) error {
	if !ValidID(caseID) || (enrolledEndpointID != "" && !ValidID(enrolledEndpointID)) {
		return ErrNotFound
	}
	if !ValidID(actorID) {
		return ErrReachAdminRequired
	}
	_, err := db.Exec(ctx, `SELECT reach_register_target($1,$2,$3,$4)`, caseID, actorID, authority, reachOptional(enrolledEndpointID))
	return reachRegistryError(err)
}

// GrantReachMembership delegates one right for the exact registered operation.
func (db *DB) GrantReachMembership(ctx context.Context, caseID, actorID, operatorID, targetID, profileID, right string) error {
	if !ValidID(caseID) {
		return ErrNotFound
	}
	if !ValidID(actorID) {
		return ErrReachAdminRequired
	}
	if !ValidID(operatorID) {
		return ErrReachOperatorIneligible
	}
	_, err := db.Exec(ctx, `SELECT reach_grant_membership($1,$2,$3,$4,$5,$6)`, caseID, actorID, operatorID, targetID, profileID, right)
	return reachRegistryError(err)
}

func reachRegistryError(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.Code {
	case "FX001":
		return ErrReachAdminRequired
	case "FX002":
		return ErrReachCaseUnregistered
	case "FX003", "22023":
		return ErrReachAuthorityInvalid
	case "FX004":
		return ErrReachTargetUnregistered
	case "FX005":
		return ErrReachOperatorIneligible
	case "FX006":
		return ErrReachSelfGrant
	case "FX007":
		return ErrReachCaseClosed
	case "FX008":
		return ErrReachAuthorityExpired
	case "23505":
		return ErrReachRegistryConflict
	case "P0002":
		return ErrNotFound
	case "42501":
		return reach.ErrDenied
	default:
		return err
	}
}
