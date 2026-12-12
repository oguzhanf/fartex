package agents

import (
	"context"
	"errors"
	"time"

	"github.com/oguzhanf/fartex/internal/ledger"
)

// HealthRecorder writes the heartbeat of a service. *ledger.DB implements it, and in
// the service it is connected as the investigator role: the database lets that role
// write the row of the gateway and no other.
type HealthRecorder interface {
	RecordServiceHealth(ctx context.Context, service, state, detail string) error
}

var _ HealthRecorder = (*ledger.DB)(nil)

// StatusTimeout is the longest one status call to the gateway may take: for the
// probe of the monitor and for the read of the model when a run begins.
const StatusTimeout = 5 * time.Second

// MonitorGateway probes the gateway at once and then every interval, and writes each
// answer as the heartbeat of the gateway into the ledger, until ctx ends. A gateway
// that answers its status route (a gateway with no model answers it too) is
// reachable. Any other outcome is unreachable, with a short fixed code in the detail:
// never the text of an error, which holds the address. A failure to write the
// heartbeat is logged once and the monitor goes on; the api reads a heartbeat that is
// too old as unknown.
func MonitorGateway(ctx context.Context, prober StatusReader, recorder HealthRecorder, interval time.Duration, logf func(format string, args ...any)) {
	if interval <= 0 {
		interval = ledger.GatewayProbeInterval
	}
	failing := false
	probe := func() {
		pctx, cancel := context.WithTimeout(ctx, StatusTimeout)
		_, err := prober.Status(pctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		state, detail := ledger.HealthReachable, ""
		if err != nil {
			state, detail = ledger.HealthUnreachable, healthDetail(err)
		}
		// The write is not tied to the probe's timeout, but it has one of its own.
		wctx, wcancel := context.WithTimeout(ctx, StatusTimeout)
		werr := recorder.RecordServiceHealth(wctx, ledger.ServiceGateway, state, detail)
		wcancel()
		switch {
		case werr != nil && ctx.Err() == nil && !failing:
			failing = true
			if logf != nil {
				logf("the gateway heartbeat could not be written to the ledger: %v", werr)
			}
		case werr == nil:
			failing = false
		}
	}
	probe()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probe()
		}
	}
}

// healthDetail turns a failed probe into a short fixed code.
func healthDetail(err error) string {
	var gerr *GatewayError
	if errors.As(err, &gerr) && gerr.Code != "" {
		return gerr.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "gateway_down"
}
