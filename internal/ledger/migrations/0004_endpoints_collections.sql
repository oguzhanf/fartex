-- M1b: endpoints, collections and what each collection stored.
--
-- Everything that an endpoint reports (host name, operating system, file paths)
-- is data: it is kept as text and never used to build a path, a command or a
-- query.

CREATE TABLE endpoints (
    id                  uuid PRIMARY KEY,
    collector_client_id text NOT NULL UNIQUE,
    hostname            text NOT NULL DEFAULT '',
    os                  text NOT NULL DEFAULT '',
    first_seen_at       timestamptz NOT NULL,
    last_seen_at        timestamptz NOT NULL,
    raw                 jsonb NOT NULL DEFAULT '{}'
);

CREATE TABLE collections (
    id           uuid PRIMARY KEY,
    case_id      uuid NOT NULL REFERENCES cases (id),
    endpoint_id  uuid NOT NULL REFERENCES endpoints (id),
    profile      text NOT NULL,
    status       text NOT NULL CHECK (status IN
                 ('queued', 'waiting_endpoint', 'running', 'transferring',
                  'done', 'partial', 'failed', 'cancelled', 'expired')),
    flow_id      text,
    limits       jsonb NOT NULL,
    stats        jsonb NOT NULL DEFAULT '{}',
    message      text NOT NULL DEFAULT '',
    requested_by text NOT NULL,
    requested_at timestamptz NOT NULL,
    started_at   timestamptz,
    finished_at  timestamptz
);

CREATE INDEX collections_case_idx ON collections (case_id, requested_at, id);

-- One active collection for an endpoint and a profile. A second request finds
-- the first one.
CREATE UNIQUE INDEX collections_one_active_idx ON collections (endpoint_id, profile)
    WHERE status IN ('queued', 'waiting_endpoint', 'running', 'transferring');

-- One row for each file or result table that a collection handled. The row is
-- written in the same transaction as the evidence, so a collector that stops at
-- any moment and starts again stores nothing twice.
CREATE TABLE collection_files (
    collection_id uuid NOT NULL REFERENCES collections (id),
    key           text NOT NULL,
    original_path text NOT NULL,
    status        text NOT NULL CHECK (status IN ('stored', 'failed')),
    evidence_id   uuid REFERENCES evidence (id),
    size_bytes    bigint NOT NULL DEFAULT 0,
    reason        text NOT NULL DEFAULT '',
    at            timestamptz NOT NULL,
    PRIMARY KEY (collection_id, key)
);

-- The job queue (table jobs) exists since 0002. Workers claim with
-- FOR UPDATE SKIP LOCKED and a lease; this index serves the claim.
CREATE INDEX jobs_kind_status_run_after_idx ON jobs (kind, status, run_after);
