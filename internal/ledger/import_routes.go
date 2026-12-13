package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/oguzhanf/fartex/internal/collector/brokered/importexport"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/reach"
)

// ImportSource reads the registered source after checking current staging
// delegation. Keep the exact registry record for the publication recheck.
func (db *DB) ImportSource(ctx context.Context, caseID, actor, source string, classes []string, start, end time.Time, size int64) (json.RawMessage, error) {
	var raw json.RawMessage
	err := db.QueryRow(ctx, "SELECT reach_import_source($1,$2,$3,$4,$5,$6,$7)", caseID, actor, source, classes, start, end, size).Scan(&raw)
	if err == nil && len(raw) == 0 {
		return nil, ErrNotFound
	}
	return raw, reachError(err)
}

func (db *DB) RegisterImport(ctx context.Context, caseID, actor string, receipt importexport.Receipt, stage reach.Authority, source json.RawMessage) error {
	_, err := db.Exec(ctx, "SELECT reach_register_import($1,$2,$3,$4,$5)", caseID, actor, receipt, stage, source)
	return reachError(err)
}

func (db *DB) ResolveImport(ctx context.Context, caseID, actor, stageID string) (reach.Scope, error) {
	var scope *reach.Scope
	err := db.QueryRow(ctx, "SELECT reach_resolve_import($1,$2,$3)", caseID, actor, stageID).Scan(&scope)
	if err == nil && scope == nil {
		return reach.Scope{}, ErrNotFound
	}
	if err != nil {
		return reach.Scope{}, reachError(err)
	}
	return *scope, nil
}

func (db *DB) ImportIsExpired(ctx context.Context, caseID, actor, stageID string) bool {
	var expired bool
	err := db.QueryRow(ctx, "SELECT reach_import_is_expired($1,$2,$3)", caseID, actor, stageID).Scan(&expired)
	return err == nil && expired
}

func (db *DB) ExpiredImports(ctx context.Context, ids []string) ([]string, error) {
	rows, err := db.Query(ctx, "SELECT reach_expired_imports($1)", ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type BrokeredDownload struct {
	SHA256 string
	Size   int64
}

// BrokeredDownload retrieves the ordinary original or atomically rechecks
// permission and records its admission. The browser receives nothing if the
// admission transaction fails.
func (db *DB) BrokeredDownload(ctx context.Context, caseID, actor, objectID string, admit bool) (BrokeredDownload, error) {
	var download BrokeredDownload
	err := db.QueryRow(ctx, "SELECT * FROM brokered_read_download($1,$2,$3,$4)", caseID, actor, objectID, admit).Scan(&download.SHA256, &download.Size)
	if errors.Is(err, pgx.ErrNoRows) {
		return BrokeredDownload{}, ErrNotFound
	}
	return download, reachError(err)
}

// LoadImport supplies the existing broker with the protected receipt and the
// current grant's durable usage and deadline. The worker supplies only its
// active lease identity.
func (b *BrokeredLedger) LoadImport(ctx context.Context, e reach.Execution) (reach.Attempt, importexport.Receipt, error) {
	if !ValidID(e.CollectionID) || !ValidID(e.JobID) || !validBrokeredWorker(e.Worker) || e.LeaseGeneration <= 0 {
		return reach.Attempt{}, importexport.Receipt{}, reach.ErrDenied
	}
	var attempt reach.Attempt
	var receipt importexport.Receipt
	err := b.authority.db.inTx(ctx, func(tx pgx.Tx) error {
		var result struct {
			brokeredGrant
			Receipt importexport.Receipt `json:"receipt"`
		}
		if err := tx.QueryRow(ctx, "SELECT brokered_import_receipt($1,$2,$3,$4)", e.CollectionID, e.JobID, e.Worker, e.LeaseGeneration).Scan(&result); err != nil {
			return err
		}
		g := result.brokeredGrant
		if !validBrokeredExecution(g.CaseID, e) || g.Deadline.IsZero() {
			return reach.ErrDenied
		}
		if err := b.verify(ctx, g, e); err != nil {
			return err
		}
		target, err := importexport.ApprovedTarget(result.Receipt, g.Scope.Target.Purpose)
		if err != nil || target != g.Scope.Target {
			return evidence.ErrCustodyVerification
		}
		attempt = reach.Attempt{
			CaseID: g.CaseID, Execution: e, Scope: g.Scope, Usage: g.Usage, Deadline: g.Deadline,
			RequestID: g.RequestID, AuthorityRecord: g.AuthorityRecord, AuthorityDigest: g.AuthorityDigest,
			ApproverID: g.ApproverID, RequesterID: g.RequesterID, SourceOwner: g.SourceOwner,
			ExpectedCoverage: g.Current.Authority.ExpectedCoverage, HasEvidence: g.CommittedObjects > 0,
		}
		receipt = result.Receipt
		return nil
	})
	return attempt, receipt, brokeredError(err)
}
