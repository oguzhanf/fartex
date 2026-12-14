package worker

import (
	"context"
	"os"

	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/ocsf"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
)

// originalReader is bound to one leased identity. A brokered digest names
// bytes only after the ledger has authorized that particular custody object.
// Neither a missing object nor a matching hash permits switching stores.
type originalReader struct {
	lease    analysis.Lease
	source   workSource
	ordinary *evidence.Store
	lookup   func(context.Context, analysis.Lease) (workSource, error)
}

func (w *Worker) reader(lease analysis.Lease, source workSource) originalReader {
	store := w.Store
	if source.Brokered {
		store = w.Brokered
	}
	return originalReader{lease: lease, source: source, ordinary: store, lookup: w.source}
}

func (r originalReader) authorize(ctx context.Context, ref analysis.RawRef) error {
	if r.ordinary == nil || ref.CaseID != r.lease.CaseID || ref.EvidenceID != r.lease.EvidenceID ||
		ref.SHA256 != r.source.SHA256 || ref.Size != r.source.Size {
		return ledger.ErrLeaseLost
	}
	current, err := r.lookup(ctx, r.lease)
	if err != nil {
		return err
	}
	if current.Brokered != r.source.Brokered ||
		current.Brokered && (current.ObjectID != ref.EvidenceID || r.source.ObjectID != ref.EvidenceID) ||
		!current.Brokered && (current.ObjectID != "" || r.source.ObjectID != "") ||
		current.ManifestSHA256 != r.source.ManifestSHA256 || !evidence.ValidHash(current.ManifestSHA256) ||
		current.SHA256 != ref.SHA256 || current.Size != ref.Size {
		return ledger.ErrLeaseLost
	}
	return nil
}

func (r originalReader) open(ctx context.Context, ref analysis.RawRef) (*evidence.Reader, error) {
	if err := r.authorize(ctx, ref); err != nil {
		return nil, err
	}
	file, err := r.ordinary.OpenRecorded(ctx, ref.SHA256, ref.Size)
	if err != nil {
		return nil, err
	}
	// Verification can outlast the grant. Recheck before releasing any bytes.
	if err := r.authorize(ctx, ref); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func (r originalReader) stage(ctx context.Context, input ocsf.Input, scratch string) (context.Context, *os.File, error) {
	// The staging callback checks the exact identity before and after copying.
	// Normalize retains its own per-record lease-renewal callback.
	input.Authorize = r.authorize
	ctx = ocsf.WithStagingAuthorization(ctx, input)
	file, err := ocsf.StageVerified(ctx, r.ordinary, input.Ref, scratch, maxSourceBytes)
	return ctx, file, err
}
