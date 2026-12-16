-- Offline tree workers never share the legacy investigator connection.
-- Only the offline test harness provisions a password for this login.
DO $role$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='fartex_scoped_worker') THEN
        BEGIN
            CREATE ROLE fartex_scoped_worker LOGIN NOINHERIT CONNECTION LIMIT 16;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
    IF EXISTS (SELECT FROM pg_roles r WHERE r.rolname='fartex_scoped_worker' AND
        (NOT r.rolcanlogin OR r.rolsuper OR r.rolinherit OR r.rolcreatedb OR r.rolcreaterole
        OR r.rolreplication OR r.rolbypassrls OR r.rolconnlimit<>16
        OR EXISTS (SELECT FROM pg_auth_members WHERE member=r.oid OR roleid=r.oid))) THEN
        RAISE EXCEPTION 'unsafe scoped worker role';
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO fartex_scoped_worker',current_database());
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO fartex_scoped_worker',current_schema());
END
$role$;

-- Existing triggers run without direct EXECUTE grants on their functions.
REVOKE EXECUTE ON FUNCTION fartex_refuse_change(), fartex_protect_evidence(),
    fartex_protect_findings(), fartex_agents_event_types(), fartex_collector_job_deletes(),
    fartex_agents_job_updates(), fartex_agent_runs_guard(), fartex_agent_notes_citations(),
    fartex_agent_notes_model(), fartex_service_health_writes() FROM PUBLIC;

REVOKE EXECUTE ON FUNCTION agent_tree_pin(jsonb,text), agent_tree_spawn(jsonb,jsonb),
    agent_tree_claim(jsonb,uuid), agent_tree_save(jsonb,jsonb), agent_tree_steps(jsonb),
    agent_route_pause(jsonb,jsonb) FROM fartex_agents;
GRANT EXECUTE ON FUNCTION agent_tree_pin(jsonb,text), agent_tree_spawn(jsonb,jsonb),
    agent_tree_claim(jsonb,uuid), agent_tree_save(jsonb,jsonb), agent_tree_steps(jsonb),
    agent_route_pause(jsonb,jsonb) TO fartex_scoped_worker;

-- Legacy investigations keep their queue, run lifecycle, note and health
-- writes. The model reads below reuse the existing redacted projections.
-- Each function derives the case from the running investigation itself.
REVOKE ALL ON cases, findings, finding_occurrences, evidence, entities, edges,
    endpoints, collections, detection_runs, finding_entities, finding_evidence,
    agent_model_cases, agent_model_findings, agent_model_occurrences, agent_model_evidence,
    agent_model_entities, agent_model_edges, agent_model_collections, agent_model_analyses
    FROM fartex_agents;
REVOKE SELECT ON jobs, agent_steps, agent_notes, agent_runs, service_health, schema_migrations FROM fartex_agents;
REVOKE INSERT ON case_events FROM fartex_agents;
GRANT INSERT (case_id,at,type,payload) ON case_events TO fartex_agents;
GRANT SELECT (service,state,detail) ON service_health TO fartex_agents;
-- The note model guard checks run_id. Retries use the unique call key and
-- allocate seq while holding the case lock. Note content stays behind legacy_note.
GRANT SELECT (run_id,seq,call_id) ON agent_notes TO fartex_agents;
-- The case event trigger reads xmin to recognize a run ended by this transaction.
GRANT SELECT (id,case_id,role,status,stop_reason,message,requested_by,graph_version_read,
    tokens_in,tokens_out,turns,model_family,model_id,stop_requested_at,created_at,started_at,
    finished_at,xmin) ON agent_runs TO fartex_agents;
REVOKE SELECT (id,case_id,type) ON case_events FROM fartex_agents;
GRANT SELECT (version) ON schema_migrations TO fartex_agents;
GRANT SELECT (run_id,seq) ON agent_steps TO fartex_agents;
GRANT SELECT (id,case_id,kind,payload,attempts,status,locked_by,locked_at,run_after,created_at)
    ON jobs TO fartex_agents;

CREATE FUNCTION legacy_cases(run uuid) RETURNS SETOF agent_model_cases
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT v.* FROM agent_model_cases v JOIN agent_runs r ON r.case_id=v.id
    WHERE r.id=run AND r.status='running' AND r.stop_requested_at IS NULL
$$;

CREATE FUNCTION legacy_findings(run uuid) RETURNS SETOF agent_model_findings
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT v.* FROM agent_model_findings v JOIN agent_runs r ON r.case_id=v.case_id
    WHERE r.id=run AND r.status='running' AND r.stop_requested_at IS NULL
$$;

CREATE FUNCTION legacy_entities(run uuid) RETURNS SETOF agent_model_entities
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT v.* FROM agent_model_entities v JOIN agent_runs r ON r.case_id=v.case_id
    WHERE r.id=run AND r.status='running' AND r.stop_requested_at IS NULL
$$;

CREATE FUNCTION legacy_occurrences(run uuid) RETURNS SETOF agent_model_occurrences
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT v.* FROM agent_model_occurrences v JOIN agent_runs r ON r.case_id=v.case_id
    WHERE r.id=run AND r.status='running' AND r.stop_requested_at IS NULL
$$;

CREATE FUNCTION legacy_evidence(run uuid) RETURNS SETOF agent_model_evidence
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT v.* FROM agent_model_evidence v JOIN agent_runs r ON r.case_id=v.case_id
    WHERE r.id=run AND r.status='running' AND r.stop_requested_at IS NULL
$$;

CREATE FUNCTION legacy_edges(run uuid) RETURNS SETOF agent_model_edges
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT v.* FROM agent_model_edges v JOIN agent_runs r ON r.case_id=v.case_id
    WHERE r.id=run AND r.status='running' AND r.stop_requested_at IS NULL
$$;

CREATE FUNCTION legacy_collections(run uuid) RETURNS SETOF agent_model_collections
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT v.* FROM agent_model_collections v JOIN agent_runs r ON r.case_id=v.case_id
    WHERE r.id=run AND r.status='running' AND r.stop_requested_at IS NULL
$$;

CREATE FUNCTION legacy_analyses(run uuid) RETURNS SETOF agent_model_analyses
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT v.* FROM agent_model_analyses v JOIN agent_runs r ON r.case_id=v.case_id
    WHERE r.id=run AND r.status='running' AND r.stop_requested_at IS NULL
$$;

CREATE FUNCTION legacy_finding_evidence(run uuid) RETURNS TABLE(finding_id uuid,evidence_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT fe.finding_id,fe.evidence_id FROM finding_evidence fe
    JOIN legacy_findings(run) f ON f.id=fe.finding_id
    JOIN legacy_evidence(run) e ON e.id=fe.evidence_id
$$;

CREATE FUNCTION legacy_finding_entities(run uuid) RETURNS TABLE(finding_id uuid,entity_id uuid,role text)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT fe.finding_id,fe.entity_id,CASE WHEN c.model_restricted THEN '' ELSE fe.role END
    FROM finding_entities fe JOIN legacy_findings(run) f ON f.id=fe.finding_id
    JOIN legacy_entities(run) e ON e.id=fe.entity_id JOIN legacy_cases(run) c ON c.id=f.case_id
$$;

CREATE FUNCTION legacy_note(run uuid, call_key text) RETURNS SETOF agent_notes
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT n.* FROM agent_notes n JOIN agent_runs r ON r.id=n.run_id AND r.case_id=n.case_id
    WHERE r.id=run AND n.call_id=call_key AND r.status='running' AND r.stop_requested_at IS NULL
$$;

CREATE FUNCTION legacy_events(run uuid) RETURNS TABLE(id bigint,case_id uuid,changed boolean)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT e.id,e.case_id,e.type NOT LIKE 'agent.%' FROM case_events e JOIN legacy_cases(run) c ON c.id=e.case_id
    WHERE NOT c.model_restricted
$$;

-- Serialize event writes on the run's case. Begin also needs the initial
-- graph version, before the run becomes visible to the projection readers.
CREATE FUNCTION legacy_lock_case(run uuid, target uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    PERFORM 1 FROM cases c JOIN agent_runs r ON r.case_id=c.id
        WHERE r.id=run AND c.id=target FOR UPDATE OF c;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'run does not belong to case' USING ERRCODE='insufficient_privilege';
    END IF;
    RETURN (SELECT COALESCE(max(e.id),0) FROM case_events e JOIN agent_runs r ON r.case_id=e.case_id
        WHERE r.id=run AND r.status='queued' AND e.case_id=target);
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY[
        'legacy_cases(uuid)'::regprocedure,
        'legacy_findings(uuid)'::regprocedure,
        'legacy_entities(uuid)'::regprocedure,
        'legacy_occurrences(uuid)'::regprocedure,
        'legacy_evidence(uuid)'::regprocedure,
        'legacy_edges(uuid)'::regprocedure,
        'legacy_collections(uuid)'::regprocedure,
        'legacy_analyses(uuid)'::regprocedure,
        'legacy_finding_evidence(uuid)'::regprocedure,
        'legacy_finding_entities(uuid)'::regprocedure,
        'legacy_note(uuid,text)'::regprocedure,
        'legacy_events(uuid)'::regprocedure,
        'legacy_lock_case(uuid,uuid)'::regprocedure
    ] LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO fartex_agents',f);
    END LOOP;
END
$paths$;

-- Keep the existing note shape and case checks with the same invoker.
-- The trigger now reads through the very same run-bound projections.
CREATE OR REPLACE FUNCTION fartex_agent_notes_citations() RETURNS trigger LANGUAGE plpgsql AS $$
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
            found := EXISTS (SELECT 1 FROM legacy_occurrences(NEW.run_id) o WHERE o.id = cid::bigint AND o.case_id = NEW.case_id);
        ELSIF kind IN ('finding', 'evidence', 'entity') THEN
            IF cid !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
                RAISE EXCEPTION 'the id of a citation is not an id of its kind' USING ERRCODE = 'check_violation';
            END IF;
            IF kind = 'finding' THEN
                found := EXISTS (SELECT 1 FROM legacy_findings(NEW.run_id) f WHERE f.id = cid::uuid AND f.case_id = NEW.case_id);
            ELSIF kind = 'evidence' THEN
                found := EXISTS (SELECT 1 FROM legacy_evidence(NEW.run_id) e WHERE e.id = cid::uuid AND e.case_id = NEW.case_id);
            ELSE
                found := EXISTS (SELECT 1 FROM legacy_entities(NEW.run_id) n WHERE n.id = cid::uuid AND n.case_id = NEW.case_id);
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
