package ledger

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- the model of a run ----

// Plain-text rules for the family and the model id of a run. The database holds the
// same rules (0013 for the family, 0014 for the model id; a test holds the model id
// rule of the database to the one here). The code checks first, so that a value that
// the gateway should never send gives a plain error and not a constraint failure.
var (
	modelFamilyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)
	modelIDPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
)

// ErrBadModel means a model family or model id is not plain text of the allowed shape.
var ErrBadModel = errors.New("the model family or the model id is not valid")

// ValidModel reports whether a family and a model id can be recorded.
func ValidModel(family, model string) bool {
	return modelFamilyPattern.MatchString(family) && modelIDPattern.MatchString(model)
}

// SetAgentRunModel records the model that answers a running run: the provider
// family and the model id, as the gateway reports them. It sets them once. A run
// that has a model keeps it (the call changes nothing and returns the run as it
// is), and a run that is not running, or has begun a turn, is refused by the
// database. The investigator calls it when a run begins, before the first turn,
// so every note of the run carries the same model. It writes an agent.run event,
// so that a portal that is watching the case reads the run again.
func (db *DB) SetAgentRunModel(ctx context.Context, runID, family, model string) (AgentRun, error) {
	if !ValidID(runID) {
		return AgentRun{}, ErrNotFound
	}
	if !ValidModel(family, model) {
		return AgentRun{}, ErrBadModel
	}
	var out AgentRun
	err := db.inTx(ctx, func(tx pgx.Tx) error {
		var caseID string
		if err := tx.QueryRow(ctx, `SELECT case_id::text FROM agent_runs WHERE id = $1`, runID).Scan(&caseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := lockLegacyCase(ctx, tx, runID, caseID); err != nil {
			return err
		}
		run, err := scanAgentRun(tx.QueryRow(ctx,
			`UPDATE agent_runs SET model_family = $2, model_id = $3
			 WHERE id = $1 AND status = 'running' AND stop_requested_at IS NULL
			   AND model_family IS NULL AND model_id IS NULL RETURNING `+agentRunColumns,
			runID, family, model))
		if errors.Is(err, pgx.ErrNoRows) {
			// Historical attribution remains readable after a stop. A stale
			// worker cannot assign or replace it.
			out, err = scanAgentRun(tx.QueryRow(ctx, `SELECT `+agentRunColumns+` FROM agent_runs WHERE id = $1`, runID))
			return err
		}
		if err != nil {
			return err
		}
		out = run
		return writeCaseEvent(ctx, tx, caseID, now(), EventAgentRun, agentRunEvent(run))
	})
	return out, err
}

// ---- the health of a service ----

// The services whose health the ledger holds, and the states.
const (
	ServiceGateway    = "gateway"
	HealthReachable   = "reachable"
	HealthUnreachable = "unreachable"
	// HealthUnknown is what the api says when there is no heartbeat or it is too old.
	HealthUnknown = "unknown"
)

// GatewayProbeInterval is how often the investigator service probes the gateway,
// and GatewayHealthMaxAge is how old a heartbeat may be before it is not believed:
// three intervals. An older heartbeat is "unknown", never "reachable".
const (
	GatewayProbeInterval = 10 * time.Second
	GatewayHealthMaxAge  = 3 * GatewayProbeInterval
)

// heartbeatClockSkew is how far a heartbeat may be ahead of the database clock
// before it is not believed. Both clocks are the database's (now() is read there),
// so the allowance is only for a heartbeat that was written by hand.
const heartbeatClockSkew = 5 * time.Second

// RecordServiceHealth writes the heartbeat of a service: its state, a short fixed
// code in detail (never the text of an error: it would hold an address) and the
// time, which is the database clock. The statement names now(), and for the
// investigator role the trigger of migration 0014 sets the time again whatever the
// statement says: the role has no right to update the column, so the upsert leaves
// it out. There is one row for each service. The database lets the investigator role
// write the row of the gateway only.
func (db *DB) RecordServiceHealth(ctx context.Context, service, state, detail string) error {
	switch state {
	case HealthReachable, HealthUnreachable:
	default:
		return errors.New("a service is reachable or unreachable")
	}
	_, err := db.Exec(ctx,
		`INSERT INTO service_health (service, state, checked_at, detail) VALUES ($1, $2, now(), $3)
		 ON CONFLICT (service) DO UPDATE SET state = EXCLUDED.state, detail = EXCLUDED.detail`,
		service, state, scrub(detail, 200))
	return err
}

// GatewayHealthView is what the api reports about the gateway.
type GatewayHealthView struct {
	// State is reachable, unreachable or unknown.
	State string
	// CheckedAt is when the last probe was made, when there is a heartbeat at all.
	CheckedAt *time.Time
}

// GatewayHealth reads the heartbeat of the gateway. The state is "unknown" when
// there is no heartbeat, when it is older than GatewayHealthMaxAge, or when it is
// dated in the future: a heartbeat that cannot be trusted is never "reachable".
// The age is measured by the database clock.
func (db *DB) GatewayHealth(ctx context.Context) (GatewayHealthView, error) {
	var state string
	var checked time.Time
	var age float64
	err := db.QueryRow(ctx,
		`SELECT state, checked_at, extract(epoch FROM now() - checked_at)::float8 FROM service_health WHERE service = $1`,
		ServiceGateway).Scan(&state, &checked, &age)
	if errors.Is(err, pgx.ErrNoRows) {
		return GatewayHealthView{State: HealthUnknown}, nil
	}
	if err != nil {
		return GatewayHealthView{State: HealthUnknown}, err
	}
	checked = checked.UTC()
	view := GatewayHealthView{State: HealthUnknown, CheckedAt: &checked}
	if age > -heartbeatClockSkew.Seconds() && age <= GatewayHealthMaxAge.Seconds() {
		view.State = state
	}
	return view, nil
}
