-- Provisional, awaiting owner. Nothing is scheduled by migration.
CREATE TABLE brief_schedules (
    id uuid PRIMARY KEY,
    case_id uuid NOT NULL,
    audience text NOT NULL,
    revision bigint NOT NULL CHECK(revision>0),
    operator_id uuid NOT NULL REFERENCES operators,
    config jsonb NOT NULL,
    next_due timestamptz,
    retry_after timestamptz NOT NULL DEFAULT '-infinity',
    FOREIGN KEY(case_id,audience) REFERENCES brief_audiences,
    UNIQUE(case_id,audience)
);
CREATE TABLE brief_slots (
    schedule_id uuid REFERENCES brief_schedules,
    revision bigint NOT NULL,
    due_at timestamptz NOT NULL,
    next_due timestamptz NOT NULL,
    missed_from timestamptz,
    generation bigint NOT NULL CHECK(generation>0),
    worker text NOT NULL,
    lease_until timestamptz NOT NULL,
    slot jsonb NOT NULL,
    draft jsonb,
    PRIMARY KEY(schedule_id,revision,due_at)
);
GRANT SELECT,INSERT,UPDATE(revision,operator_id,config,next_due,retry_after) ON brief_schedules TO fartex_briefs;
GRANT SELECT,INSERT,UPDATE(generation,worker,lease_until,slot,draft) ON brief_slots TO fartex_briefs;
