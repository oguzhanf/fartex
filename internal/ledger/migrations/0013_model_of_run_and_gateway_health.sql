-- M1d post-fixes, items a and b.
--
-- (a) A run and a note record the model that wrote them (the provider family and
--     the model id, as the gateway reports them when the run begins). The portal
--     shows that, and never the name of the model that is connected now: a model
--     can change between two runs, and a note keeps the model that wrote it. Rows
--     that were written before this migration have no model (NULL).
-- (b) Gateway health. The investigator service probes the gateway and writes the
--     answer as a heartbeat into a table of its own. The api cannot reach the
--     gateway, and has no need to: it reads the heartbeat.
--
-- Like every file here this one is applied once. A new ledger (all files in order)
-- and a ledger upgraded from version 9, 10, 11 or 12 end with the same rights and
-- the same triggers: agents_roles_db_test.go compares them. Nothing here repeats a
-- grant of an earlier file. Table-level grants already cover the new columns:
-- fartex_agents and fartex_api have SELECT on agent_runs and agent_notes, and the
-- api's INSERT on agent_runs is limited to named columns, so it cannot set a model.

-- 1. The model of a run. Both columns are NULL, or both hold text. The family is a
--    short name, the model id is plain text without control characters.
ALTER TABLE agent_runs
    ADD COLUMN model_family text,
    ADD COLUMN model_id text,
    ADD CONSTRAINT agent_runs_model_ck CHECK (
        (model_family IS NULL) = (model_id IS NULL)
        AND (model_family IS NULL OR (
            model_family ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$'
            AND length(model_id) BETWEEN 1 AND 200
            AND model_id !~ '[[:cntrl:]]')));

-- 2. The model of a note: the model of its run. The writer copies it in the same
--    INSERT (INSERT ... SELECT from the run). The trigger below makes sure of it
--    for any statement, so a note cannot name a model that its run does not.
ALTER TABLE agent_notes
    ADD COLUMN model_family text,
    ADD COLUMN model_id text,
    ADD CONSTRAINT agent_notes_model_ck CHECK (
        (model_family IS NULL) = (model_id IS NULL)
        AND (model_family IS NULL OR (
            model_family ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$'
            AND length(model_id) BETWEEN 1 AND 200
            AND model_id !~ '[[:cntrl:]]')));

CREATE FUNCTION fartex_agent_notes_model() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- A run that does not exist leaves the columns NULL: the foreign key refuses the row.
    SELECT r.model_family, r.model_id INTO NEW.model_family, NEW.model_id
    FROM agent_runs r WHERE r.id = NEW.run_id;
    RETURN NEW;
END
$$;

CREATE TRIGGER agent_notes_model BEFORE INSERT ON agent_notes
    FOR EACH ROW EXECUTE FUNCTION fartex_agent_notes_model();

-- 3. The investigator may set the model of its own run. The guard (0012) is
--    replaced below: the model goes from NULL to a value once, while the run is
--    running and before its first turn, and never changes after.
GRANT UPDATE (model_family, model_id) ON TABLE agent_runs TO fartex_agents;

CREATE OR REPLACE FUNCTION fartex_agent_runs_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user = 'fartex_agents' THEN
        IF NEW.id IS DISTINCT FROM OLD.id OR NEW.case_id IS DISTINCT FROM OLD.case_id OR NEW.role IS DISTINCT FROM OLD.role
           OR NEW.requested_by IS DISTINCT FROM OLD.requested_by OR NEW.created_at IS DISTINCT FROM OLD.created_at
           OR NEW.stop_requested_at IS DISTINCT FROM OLD.stop_requested_at THEN
            RAISE EXCEPTION 'the investigator may not change what a run is' USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF OLD.status NOT IN ('queued', 'running') THEN
            RAISE EXCEPTION 'a run that has ended cannot be changed' USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF NEW.tokens_in < OLD.tokens_in OR NEW.tokens_out < OLD.tokens_out OR NEW.turns < OLD.turns THEN
            RAISE EXCEPTION 'the totals of a run cannot go down' USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF NEW.status = 'queued' AND OLD.status <> 'queued' THEN
            RAISE EXCEPTION 'a run cannot go back to queued' USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF OLD.started_at IS NOT NULL AND NEW.started_at IS DISTINCT FROM OLD.started_at THEN
            RAISE EXCEPTION 'the start of a run cannot change' USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF OLD.graph_version_read IS NOT NULL AND NEW.graph_version_read IS DISTINCT FROM OLD.graph_version_read THEN
            RAISE EXCEPTION 'the graph version of a run cannot change' USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF NEW.model_family IS DISTINCT FROM OLD.model_family OR NEW.model_id IS DISTINCT FROM OLD.model_id THEN
            IF OLD.model_family IS NOT NULL OR OLD.model_id IS NOT NULL THEN
                RAISE EXCEPTION 'the model of a run is set once and cannot change' USING ERRCODE = 'insufficient_privilege';
            END IF;
            -- Before the first turn, so that every note of the run carries the model of the run.
            IF OLD.status <> 'running' OR OLD.turns <> 0 THEN
                RAISE EXCEPTION 'the model of a run is recorded while it runs, before its first turn' USING ERRCODE = 'insufficient_privilege';
            END IF;
        END IF;
    ELSIF current_user = 'fartex_api' THEN
        IF OLD.status NOT IN ('queued', 'running') THEN
            RAISE EXCEPTION 'a run that has ended cannot be changed' USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF NEW.model_family IS DISTINCT FROM OLD.model_family OR NEW.model_id IS DISTINCT FROM OLD.model_id THEN
            RAISE EXCEPTION 'the api may not change the model of a run' USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF NEW.stop_requested_at IS NULL OR (OLD.stop_requested_at IS NOT NULL AND NEW.stop_requested_at <> OLD.stop_requested_at) THEN
            RAISE EXCEPTION 'the api may set the stop request and not clear or move it' USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF NEW.status = OLD.status THEN
            IF NEW.stop_reason IS DISTINCT FROM OLD.stop_reason OR NEW.message IS DISTINCT FROM OLD.message
               OR NEW.finished_at IS DISTINCT FROM OLD.finished_at THEN
                RAISE EXCEPTION 'the api may only ask a run to stop' USING ERRCODE = 'insufficient_privilege';
            END IF;
        ELSE
            IF NEW.status <> 'stopped' OR NEW.stop_reason <> 'operator_stop' OR NEW.finished_at IS NULL THEN
                RAISE EXCEPTION 'the api may end a run only as stopped by an operator' USING ERRCODE = 'insufficient_privilege';
            END IF;
            -- A running run whose job beats still has a worker: the worker ends it.
            IF OLD.status = 'running' AND EXISTS (
                   SELECT 1 FROM jobs j
                   WHERE j.kind = 'agents.investigate' AND j.payload ->> 'run_id' = OLD.id::text
                     AND j.status = 'running' AND j.locked_at > now() - interval '15 seconds') THEN
                RAISE EXCEPTION 'the run is still held by the investigation service' USING ERRCODE = 'insufficient_privilege';
            END IF;
        END IF;
    END IF;
    RETURN NEW;
END
$$;

-- 4. The heartbeat of a service that the investigator service can see and the api
--    cannot. One row for each service; today only the gateway. The row says what
--    the last probe found and when. detail is a short fixed code, never text of a
--    transport error (it would hold an address).
CREATE TABLE service_health (
    service    text PRIMARY KEY CHECK (service ~ '^[a-z][a-z0-9_]{0,39}$'),
    state      text NOT NULL CHECK (state IN ('reachable', 'unreachable')),
    checked_at timestamptz NOT NULL DEFAULT now(),
    detail     text NOT NULL DEFAULT '' CHECK (length(detail) <= 200 AND detail !~ '[[:cntrl:]]')
);

-- The investigator role writes the row of the gateway and no other. Its rights do
-- not let it change the name of a row, delete or truncate; this trigger holds it to
-- one row whatever the statement is.
CREATE FUNCTION fartex_service_health_writes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user = 'fartex_agents' AND (NEW.service <> 'gateway' OR (TG_OP = 'UPDATE' AND OLD.service <> 'gateway')) THEN
        RAISE EXCEPTION 'the investigator may write only the heartbeat of the gateway' USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER service_health_writes BEFORE INSERT OR UPDATE ON service_health
    FOR EACH ROW EXECUTE FUNCTION fartex_service_health_writes();

-- An upsert (INSERT ... ON CONFLICT DO UPDATE) and an UPDATE with a WHERE clause read the
-- columns, so the investigator needs SELECT. The table holds no secret.
GRANT SELECT, INSERT, UPDATE (state, checked_at, detail) ON TABLE service_health TO fartex_agents;
GRANT SELECT ON TABLE service_health TO fartex_api;
