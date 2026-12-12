-- M1d Task 4: the read-only lead investigator.
--
-- New tables for the runs of the investigator, the steps it takes and the notes it
-- writes, and a database role of its own, fartex_agents.
--
-- The role is made here and not in 0008_roles.sql. 0008 holds the three roles of
-- M1c; a role that a later task adds belongs to the migration of that task. A
-- ledger that is new (all migrations in order) and a ledger that is upgraded from
-- version 9 end with the same rights: the roles test compares the two.
--
-- fartex_agents reads only what its tools show, and writes only its own run, step
-- and note rows and its own case events (agent.step, agent.note, agent.run). It
-- cannot write evidence, custody, findings, entities, edges, sessions or the audit
-- log. It has no password here: the migration step sets it from a secret file, as
-- for the other roles.
--
-- This file is applied once, like every other migration, and cannot run again: its
-- tables, triggers and function are created with CREATE and a second run would stop
-- at the first one. Its role part (the DO block) takes all rights from the role and
-- gives them again, but it must not be run by hand either: 0012_agents_review.sql
-- takes away rights that this block gives, and a repeat would give them back.

CREATE TABLE agent_runs (
    id                 uuid PRIMARY KEY,
    case_id            uuid NOT NULL REFERENCES cases (id),
    role               text NOT NULL DEFAULT 'lead_investigator' CHECK (role IN ('lead_investigator')),
    status             text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'stopped', 'failed')),
    -- Why the run ended. A short code, in the fixed set that internal/agents names.
    stop_reason        text NOT NULL DEFAULT '' CHECK (stop_reason ~ '^[a-z_]{0,40}$'),
    -- What an analyst reads. It holds no text from evidence or from the model.
    message            text NOT NULL DEFAULT '' CHECK (length(message) <= 600),
    requested_by       text NOT NULL,
    -- The newest case event when the run started: the version of the graph it read.
    graph_version_read bigint,
    tokens_in          bigint NOT NULL DEFAULT 0 CHECK (tokens_in >= 0),
    tokens_out         bigint NOT NULL DEFAULT 0 CHECK (tokens_out >= 0),
    turns              integer NOT NULL DEFAULT 0 CHECK (turns >= 0),
    stop_requested_at  timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now(),
    started_at         timestamptz,
    finished_at        timestamptz,
    -- A run that ended has a finish time, and a run that did not has none.
    CONSTRAINT agent_runs_finished_ck CHECK ((status IN ('done', 'stopped', 'failed')) = (finished_at IS NOT NULL)),
    UNIQUE (id, case_id)
);

-- One active run for each case. A second start finds the first.
CREATE UNIQUE INDEX agent_runs_one_active_idx ON agent_runs (case_id) WHERE status IN ('queued', 'running');
CREATE INDEX agent_runs_case_idx ON agent_runs (case_id, created_at DESC, id DESC);

-- Every action of a run, in order. Append only.
CREATE TABLE agent_steps (
    run_id     uuid NOT NULL REFERENCES agent_runs (id),
    seq        integer NOT NULL CHECK (seq >= 1),
    kind       text NOT NULL CHECK (kind IN ('model_turn', 'tool_call', 'tool_result', 'note', 'error')),
    summary    text NOT NULL CHECK (length(summary) <= 600),
    -- Bounded, and cleaned of control characters by the writer.
    payload    jsonb NOT NULL DEFAULT '{}' CHECK (octet_length(payload::text) <= 262144),
    tokens_in  integer NOT NULL DEFAULT 0 CHECK (tokens_in >= 0),
    tokens_out integer NOT NULL DEFAULT 0 CHECK (tokens_out >= 0),
    at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (run_id, seq)
);

CREATE TRIGGER agent_steps_append_only BEFORE UPDATE OR DELETE ON agent_steps
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER agent_steps_no_truncate BEFORE TRUNCATE ON agent_steps
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

-- The notes of the investigator. Each note cites the items of its own case: the
-- writer checks the citations in the same transaction that stores the note.
CREATE TABLE agent_notes (
    id         uuid PRIMARY KEY,
    case_id    uuid NOT NULL REFERENCES cases (id),
    run_id     uuid NOT NULL,
    seq        integer NOT NULL CHECK (seq >= 1),
    -- The tool call that wrote the note: a call that is made again writes nothing twice.
    call_id    text NOT NULL,
    text       text NOT NULL CHECK (length(text) BETWEEN 1 AND 4000),
    certainty  text NOT NULL CHECK (certainty IN ('observed', 'inferred', 'possible')),
    citations  jsonb NOT NULL CHECK (jsonb_typeof(citations) = 'array' AND jsonb_array_length(citations) BETWEEN 1 AND 20),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (run_id, seq),
    UNIQUE (run_id, call_id),
    -- The run belongs to the same case as the note.
    FOREIGN KEY (run_id, case_id) REFERENCES agent_runs (id, case_id)
);

CREATE INDEX agent_notes_case_idx ON agent_notes (case_id, created_at, id);

CREATE TRIGGER agent_notes_append_only BEFORE UPDATE OR DELETE ON agent_notes
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER agent_notes_no_truncate BEFORE TRUNCATE ON agent_notes
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

-- The investigator may add case events, and only of its own types. Its role does
-- not own the table, so it cannot drop this trigger.
CREATE FUNCTION fartex_agents_event_types() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user = 'fartex_agents' AND NEW.type NOT IN ('agent.step', 'agent.note', 'agent.run') THEN
        RAISE EXCEPTION 'the investigator may only write agent.step, agent.note and agent.run events'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER case_events_agents_types BEFORE INSERT ON case_events
    FOR EACH ROW EXECUTE FUNCTION fartex_agents_event_types();

DO $roles$
DECLARE
    s      text := current_schema();
    r      text := 'fartex_agents';
    g      text;
    parts  text[];
    -- role | table | privileges. A privilege with a column list is a column-level grant.
    grants text[] := ARRAY[
        -- The service waits for the schema version and reads nothing else of it.
        'fartex_agents|schema_migrations|SELECT',
        -- Locking the case before an event needs UPDATE on one column (SELECT ... FOR
        -- UPDATE), as for the collector. updated_at is the harmless one.
        'fartex_agents|cases|SELECT (id, ref, title, status, created_at), UPDATE (updated_at)',
        'fartex_agents|evidence|SELECT (id, case_id, sha256, size_bytes, kind, original_name, collected_at, added_at, event_log)',
        'fartex_agents|findings|SELECT (id, case_id, ref, kind, title, rule_id, severity, certainty, summary, occurred_at, tactics, techniques, host_entity_id, evidence_id, first_seen, last_seen, occurrence_count, host_mismatch, created_at)',
        'fartex_agents|finding_evidence|SELECT (finding_id, evidence_id)',
        'fartex_agents|finding_occurrences|SELECT',
        'fartex_agents|finding_entities|SELECT',
        'fartex_agents|entities|SELECT (id, case_id, kind, key, display, attrs, first_seen, last_seen)',
        'fartex_agents|edges|SELECT',
        'fartex_agents|edge_sources|SELECT',
        'fartex_agents|endpoints|SELECT (id, hostname, os)',
        'fartex_agents|collections|SELECT (id, case_id, endpoint_id, profile, status, message, stats, requested_at, started_at, finished_at)',
        'fartex_agents|detection_runs|SELECT (case_id, status)',
        -- The job queue: it claims and ends its own jobs. It cannot change what a job is
        -- (kind, payload, case).
        'fartex_agents|jobs|SELECT, UPDATE (status, attempts, run_after, locked_by, locked_at, error, finished_at)',
        -- Case events: it reads the newest id of a case, and writes its own types
        -- (the trigger above holds it to them).
        'fartex_agents|case_events|SELECT (id, case_id, type), INSERT',
        -- Its own tables.
        'fartex_agents|agent_runs|SELECT, UPDATE (status, stop_reason, message, graph_version_read, tokens_in, tokens_out, turns, started_at, finished_at)',
        'fartex_agents|agent_steps|SELECT, INSERT',
        'fartex_agents|agent_notes|SELECT, INSERT',
        -- The api starts a run, asks for a stop, and reads the trace and the notes.
        'fartex_api|agent_runs|SELECT, INSERT, UPDATE (stop_requested_at)',
        'fartex_api|agent_steps|SELECT',
        'fartex_api|agent_notes|SELECT'
    ];
BEGIN
    -- Roles belong to the whole database server: a role that exists is not made again.
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r) THEN
        BEGIN
            EXECUTE format('CREATE ROLE %I', r);
        EXCEPTION WHEN duplicate_object OR unique_violation THEN
            NULL;
        END;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r AND rolcanlogin AND NOT rolsuper AND NOT rolcreatedb
                   AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls AND NOT rolinherit
                   AND rolconnlimit = 16) THEN
        EXECUTE format('ALTER ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT CONNECTION LIMIT 16', r);
    END IF;
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM %I', s, r);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM %I', s, r);
    EXECUTE format('REVOKE ALL ON SCHEMA %I FROM %I', s, r);
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I', s, r);
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM %I', current_database(), r);
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), r);

    FOREACH g IN ARRAY grants LOOP
        parts := string_to_array(g, '|');
        EXECUTE format('GRANT %s ON TABLE %I.%I TO %I', parts[3], s, parts[2], parts[1]);
    END LOOP;
    -- USAGE only: nextval for the event id, never setval.
    EXECUTE format('GRANT USAGE ON SEQUENCE %I.case_events_id_seq TO %I', s, r);
END
$roles$;
