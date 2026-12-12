-- M1d: the findings of the independent review of the investigator and its roles.
--
-- Every change here is a rule of the database, so it holds whatever code runs as
-- the role. The rules that name a role (current_user) bind that role only. The
-- owner, which runs the migrations and repairs, and the other service roles are
-- not held to the rules of another role. A function is not SECURITY DEFINER: it
-- reads with the rights of the role that fires it, and the roles that it names
-- already hold those rights. None of the roles owns a table, so none can drop
-- or disable a trigger.
--
-- This file is applied once, by the migration step, like every other file. The
-- grants of 0008, 0010 and 0011 are not repeated: what changes is changed here
-- with GRANT and REVOKE, so a new ledger (all files in order) and a ledger
-- upgraded from version 11 end with the same rights and the same triggers.
-- agents_roles_db_test.go compares the two.

-- 1. The collector may delete one kind of job: its own finished sync jobs that are
--    more than an hour old. That is all that EnsurePeriodicJob deletes (it clears
--    them so they do not pile up). Until now the grant of DELETE reached every job,
--    so a faulty or hijacked collector could erase the detection and investigation
--    queue and the record of what ran.
CREATE FUNCTION fartex_collector_job_deletes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user = 'fartex_collector' AND NOT (
           OLD.kind = 'collector.sync_endpoints' AND OLD.status = 'done'
           AND OLD.finished_at IS NOT NULL AND OLD.finished_at < now() - interval '1 hour') THEN
        RAISE EXCEPTION 'the collection service may delete only its own finished sync jobs that are over an hour old'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN OLD;
END
$$;

CREATE TRIGGER jobs_collector_deletes BEFORE DELETE ON jobs
    FOR EACH ROW EXECUTE FUNCTION fartex_collector_job_deletes();

-- 2. The investigator claims and ends investigation jobs. It may not touch a job of
--    any other kind, and it may not change the kind of its own.
CREATE FUNCTION fartex_agents_job_updates() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user = 'fartex_agents' AND (OLD.kind <> 'agents.investigate' OR NEW.kind <> OLD.kind) THEN
        RAISE EXCEPTION 'the investigator may change only investigation jobs'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER jobs_agents_updates BEFORE UPDATE ON jobs
    FOR EACH ROW EXECUTE FUNCTION fartex_agents_job_updates();

-- 3. The run row. The investigator may only move its own run forward: no lower
--    totals, no change of case, no run that is brought back to life after it ended.
--    The api may ask for a stop, and may end a run that nobody works on: a queued
--    run, or a running run whose job has had no heartbeat (the service is down).
--    Both end as stopped, with the reason operator_stop.
CREATE FUNCTION fartex_agent_runs_guard() RETURNS trigger LANGUAGE plpgsql AS $$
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
    ELSIF current_user = 'fartex_api' THEN
        IF OLD.status NOT IN ('queued', 'running') THEN
            RAISE EXCEPTION 'a run that has ended cannot be changed' USING ERRCODE = 'insufficient_privilege';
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

CREATE TRIGGER agent_runs_guard BEFORE UPDATE ON agent_runs
    FOR EACH ROW EXECUTE FUNCTION fartex_agent_runs_guard();

-- The api ends a run that nobody works on (the trigger above holds it to that).
GRANT UPDATE (status, stop_reason, message, finished_at) ON TABLE agent_runs TO fartex_api;

-- 4. Events of the investigator. The type rule of 0010 stays. A step, a note or a
--    run event also needs a run of the same case: an active run, or the run that
--    this very transaction ended (the event that ends a run is written after the
--    run row changes). The run id in the payload must name that run.
CREATE OR REPLACE FUNCTION fartex_agents_event_types() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user <> 'fartex_agents' THEN
        RETURN NEW;
    END IF;
    IF NEW.type NOT IN ('agent.step', 'agent.note', 'agent.run') THEN
        RAISE EXCEPTION 'the investigator may only write agent.step, agent.note and agent.run events'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF NOT EXISTS (
           SELECT 1 FROM agent_runs r
           WHERE r.case_id = NEW.case_id AND r.id::text = NEW.payload ->> 'run_id'
             AND (r.status IN ('queued', 'running') OR r.xmin::text = (pg_current_xact_id()::xid)::text)) THEN
        RAISE EXCEPTION 'the investigator may only write events for a case that has an active run of its own'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END
$$;

-- 5. Notes. The writer checks the citations in the same transaction; the database
--    checks them again for the investigator role, so a note without a citation, a
--    note that cites an item of another case, or a note for a run that is not
--    running cannot be stored by any statement. The owner (migrations, repairs,
--    test data) is not held to this rule.
CREATE FUNCTION fartex_agent_notes_citations() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    item   jsonb;
    kind   text;
    cid    text;
    found  boolean;
BEGIN
    IF current_user <> 'fartex_agents' THEN
        RETURN NEW;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM agent_runs r WHERE r.id = NEW.run_id AND r.case_id = NEW.case_id AND r.status = 'running') THEN
        RAISE EXCEPTION 'a note belongs to a running investigation of its own case' USING ERRCODE = 'check_violation';
    END IF;
    IF jsonb_typeof(NEW.citations) IS DISTINCT FROM 'array' OR jsonb_array_length(NEW.citations) < 1 THEN
        RAISE EXCEPTION 'a note needs at least one citation' USING ERRCODE = 'check_violation';
    END IF;
    FOR item IN SELECT value FROM jsonb_array_elements(NEW.citations) LOOP
        IF jsonb_typeof(item) IS DISTINCT FROM 'object' OR jsonb_typeof(item -> 'kind') IS DISTINCT FROM 'string'
           OR jsonb_typeof(item -> 'id') IS DISTINCT FROM 'string' THEN
            RAISE EXCEPTION 'a citation is an object with a kind and an id' USING ERRCODE = 'check_violation';
        END IF;
        kind := item ->> 'kind';
        cid := item ->> 'id';
        IF kind = 'occurrence' THEN
            IF cid !~ '^[1-9][0-9]{0,17}$' THEN
                RAISE EXCEPTION 'an occurrence id is a whole number' USING ERRCODE = 'check_violation';
            END IF;
            found := EXISTS (SELECT 1 FROM finding_occurrences o WHERE o.id = cid::bigint AND o.case_id = NEW.case_id);
        ELSIF kind IN ('finding', 'evidence', 'entity') THEN
            IF cid !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
                RAISE EXCEPTION 'the id of a citation is not an id of its kind' USING ERRCODE = 'check_violation';
            END IF;
            IF kind = 'finding' THEN
                found := EXISTS (SELECT 1 FROM findings f WHERE f.id = cid::uuid AND f.case_id = NEW.case_id);
            ELSIF kind = 'evidence' THEN
                found := EXISTS (SELECT 1 FROM evidence e WHERE e.id = cid::uuid AND e.case_id = NEW.case_id);
            ELSE
                found := EXISTS (SELECT 1 FROM entities n WHERE n.id = cid::uuid AND n.case_id = NEW.case_id);
            END IF;
        ELSE
            RAISE EXCEPTION 'a citation is a finding, an occurrence, an evidence item or an entity' USING ERRCODE = 'check_violation';
        END IF;
        IF NOT found THEN
            RAISE EXCEPTION 'a citation names an item that is not in the case of the note' USING ERRCODE = 'check_violation';
        END IF;
    END LOOP;
    RETURN NEW;
END
$$;

CREATE TRIGGER agent_notes_citations BEFORE INSERT ON agent_notes
    FOR EACH ROW EXECUTE FUNCTION fartex_agent_notes_citations();

-- 6. Grants that no code of the investigator uses. It reads no edge source and no
--    entity key (the key is how the detector tells entities apart, not something
--    the investigator shows).
REVOKE ALL ON TABLE edge_sources FROM fartex_agents;
REVOKE SELECT (key) ON TABLE entities FROM fartex_agents;
