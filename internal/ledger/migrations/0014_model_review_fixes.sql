-- M1d: the findings of the independent review of migration 0013.
--
-- 0013 was applied on running stacks, so it is not edited. Everything here changes
-- what 0013 made, with ALTER, REVOKE and CREATE OR REPLACE. This file is applied
-- once, like every other file. A new ledger (all files in order) and a ledger that
-- is upgraded from version 9, 10, 11, 12 or 13 end with the same rights, the same
-- constraints and the same triggers: agents_review_db_test.go compares them.

-- 1. The time of the heartbeat. 0013 let fartex_agents write checked_at, so a faulty
--    or hijacked investigator service could report a gateway as reachable with the
--    time of its choice. The role keeps SELECT and INSERT on the table and UPDATE on
--    state and detail. The time comes from the database clock: for the investigator
--    role the trigger sets it on every insert and every update, and ignores the value
--    that the statement names. Use the clock at the write so a transaction that
--    began earlier cannot backdate a later heartbeat. (An update needs no right on
--    a column that a trigger sets.) The owner can still write dates for repairs.
REVOKE UPDATE (checked_at) ON TABLE service_health FROM fartex_agents;

CREATE OR REPLACE FUNCTION fartex_service_health_writes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user = 'fartex_agents' THEN
        IF NEW.service <> 'gateway' OR (TG_OP = 'UPDATE' AND OLD.service <> 'gateway') THEN
            RAISE EXCEPTION 'the investigator may write only the heartbeat of the gateway' USING ERRCODE = 'insufficient_privilege';
        END IF;
        NEW.checked_at := clock_timestamp();
    END IF;
    RETURN NEW;
END
$$;

-- 2. The model id. The code accepts a model id of 1 to 128 characters: a letter or digit,
--    then letters, digits and . _ : / @ + - (internal/ledger/model_health.go). 0013 let the
--    database accept 200 characters of any kind but control characters, which is a
--    wider rule than the code and leaves room for text that is not plain. The
--    constraints now state the rule of the code. The family rule is not changed.
--
--    Rows that were written under the old rule are handled so the upgrade cannot fail on
--    them. An active run with an invalid model and no notes can continue without that
--    model. Stop an active run that already wrote notes so the run and its immutable
--    notes keep their original attribution. The new constraints bind all new and
--    changed rows, and are validated independently when the old rows allow it.
LOCK TABLE agent_runs, agent_notes IN ACCESS EXCLUSIVE MODE;

UPDATE agent_runs r
SET status = 'stopped', stop_reason = 'interrupted', finished_at = clock_timestamp(),
    message = 'The investigation was stopped during the ledger upgrade. Its notes and original model attribution are preserved. Start a new investigation to continue.'
WHERE r.status IN ('queued', 'running') AND r.model_id IS NOT NULL
  AND r.model_id !~ '^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$'
  AND EXISTS (SELECT 1 FROM agent_notes n WHERE n.run_id = r.id);

UPDATE agent_runs SET model_family = NULL, model_id = NULL
WHERE status IN ('queued', 'running') AND model_id IS NOT NULL
  AND model_id !~ '^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$';

ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_model_ck;
ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_model_ck CHECK (
    (model_family IS NULL) = (model_id IS NULL)
    AND (model_family IS NULL OR (
        model_family ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$'
        AND model_id ~ '^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$'))) NOT VALID;

ALTER TABLE agent_notes DROP CONSTRAINT agent_notes_model_ck;
ALTER TABLE agent_notes ADD CONSTRAINT agent_notes_model_ck CHECK (
    (model_family IS NULL) = (model_id IS NULL)
    AND (model_family IS NULL OR (
        model_family ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$'
        AND model_id ~ '^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$'))) NOT VALID;

DO $validate$
BEGIN
    BEGIN
        ALTER TABLE agent_runs VALIDATE CONSTRAINT agent_runs_model_ck;
    EXCEPTION WHEN check_violation THEN
        NULL;
    END;
    BEGIN
        ALTER TABLE agent_notes VALIDATE CONSTRAINT agent_notes_model_ck;
    EXCEPTION WHEN check_violation THEN
        NULL;
    END;
END
$validate$;

-- 3. A note and its run agree on the model. 0013 said that the rule "the model is set
--    before the first turn (turns = 0)" keeps every note of a run in agreement with its
--    run. It does not: the investigator role may insert a note while turns is 0 (the
--    database does not require a turn first), and the model could then be set after
--    it. The run guard now checks for notes while the model writer holds the row
--    lock. The note trigger takes a conflicting lock and reads the model from the
--    locked row. For a model-free run it also creates a fresh row version. In
--    REPEATABLE READ and SERIALIZABLE, a model writer with an older snapshot must
--    retry rather than checking for the note against that older snapshot.
CREATE OR REPLACE FUNCTION fartex_agent_notes_model() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    run_status text;
BEGIN
    SELECT r.model_family, r.model_id, r.status
        INTO NEW.model_family, NEW.model_id, run_status
        FROM agent_runs r WHERE r.id = NEW.run_id AND r.case_id = NEW.case_id
        FOR NO KEY UPDATE;
    IF current_user = 'fartex_agents' THEN
        -- Recheck after waiting for a concurrent update, including an API stop.
        IF NOT FOUND OR run_status <> 'running' THEN
            RAISE EXCEPTION 'a note belongs to a running investigation of its own case' USING ERRCODE = 'check_violation';
        END IF;
        IF NEW.model_id IS NULL THEN
            UPDATE agent_runs SET turns = turns WHERE id = NEW.run_id;
        END IF;
    END IF;
    RETURN NEW;
END
$$;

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
            -- Recorded while the run runs, before its first turn and before any note: every note
            -- of a run takes the model of its run when it is written (see the note above).
            IF OLD.status <> 'running' OR NEW.status <> 'running' OR OLD.turns <> 0 OR NEW.turns <> 0 THEN
                RAISE EXCEPTION 'the model of a run is recorded while it runs, before its first turn' USING ERRCODE = 'insufficient_privilege';
            END IF;
            IF EXISTS (SELECT 1 FROM agent_notes n WHERE n.run_id = OLD.id) THEN
                RAISE EXCEPTION 'the model of a run cannot be recorded once the run has a note' USING ERRCODE = 'insufficient_privilege';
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
