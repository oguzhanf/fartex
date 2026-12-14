package analysis

import "time"

const (
	KindNormalize = "analysis.normalize"
	KindScan      = "analysis.scan"

	DefaultLeaseDuration    = 45 * time.Second
	DefaultHeartbeat        = 10 * time.Second
	DefaultFreeSpacePercent = 10
)

type WorkSpec struct {
	CaseID, EvidenceID, Kind, Revision string
	EstimatedBytes                     int64
}

// Admission states are available, admitted, deferred or rejected.
type Admission struct {
	State, JobID, Reason string
	RetryAt              *time.Time
}

type Lease struct {
	JobID, CaseID, EvidenceID, Kind, Worker, Revision string
	Generation                                        int64
	ExpiresAt                                         time.Time
}

// ReservedBytes is the caller's required free-space reserve, including any
// percentage floor. The ledger also enforces its configured absolute floor
// and accounts for active analysis reservations.
type Pressure struct {
	FreeBytes, ReservedBytes int64
	Healthy                  bool
}

// StoragePressure applies a percentage floor to a measured storage capacity.
// A failed measurement or invalid configuration must stop work.
func StoragePressure(freeBytes, totalBytes int64, reservePercent int) Pressure {
	if freeBytes < 0 || totalBytes <= 0 || freeBytes > totalBytes || reservePercent < 0 || reservePercent > 100 {
		return Pressure{}
	}
	percent := int64(reservePercent)
	reserve := totalBytes/100*percent + (totalBytes%100*percent+99)/100
	return Pressure{FreeBytes: freeBytes, ReservedBytes: reserve, Healthy: true}
}

// Outcome states are covered, failed and retry. Reason is a stable code.
type Outcome struct {
	State, Reason string
	RetryAt       *time.Time
}

type Progress struct {
	Pending, PendingBytes, Deferred, Active, Failed, Covered int64
	OldestPendingAt, LastCoveredAt                           *time.Time
	Reasons                                                  []string
	// InvalidatedAt identifies the last one-second bucket of changes the
	// reader may see. An event publisher waits for the bucket to close.
	InvalidatedAt *time.Time
	// ScopeToken changes when the reader's visible set changes, even when
	// multiple sources share an invalidation bucket.
	ScopeToken string
	// Stale marks a database failure. Keep the existing authorized display
	// until the next successful read or until the reader's scope changes.
	Stale bool
}
