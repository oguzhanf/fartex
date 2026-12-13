-- The connector owns the execution admission interface. The isolated custody
-- service verifies signatures and alone may call the guarded receipt writers.
DO $roles$
DECLARE
    r text;
    s text := current_schema();
BEGIN
    FOREACH r IN ARRAY ARRAY['fartex_connectors', 'fartex_custody'] LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=r) THEN
            BEGIN
                EXECUTE format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT CONNECTION LIMIT 16',r);
            EXCEPTION WHEN duplicate_object OR unique_violation THEN
                NULL;
            END;
        END IF;
        IF EXISTS (SELECT 1 FROM pg_roles u WHERE u.rolname=r
                   AND (NOT u.rolcanlogin OR u.rolsuper OR u.rolcreatedb OR u.rolcreaterole
                        OR u.rolreplication OR u.rolbypassrls OR u.rolinherit
                        OR EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member=u.oid))) THEN
            RAISE EXCEPTION 'Unsafe brokered service role %', r;
        END IF;
        EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I',s,r);
        EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I',current_database(),r);
    END LOOP;
END
$roles$;

CREATE TABLE brokered_execution (
    collection_id uuid PRIMARY KEY REFERENCES reach_decisions(collection_id),
    deadline timestamptz NOT NULL,
    requests bigint NOT NULL DEFAULT 0 CHECK (requests>=0),
    pages bigint NOT NULL DEFAULT 0 CHECK (pages>=0),
    objects bigint NOT NULL DEFAULT 0 CHECK (objects>=0),
    bytes bigint NOT NULL DEFAULT 0 CHECK (bytes>=0),
    committed_objects bigint NOT NULL DEFAULT 0,
    committed_bytes bigint NOT NULL DEFAULT 0
);

CREATE TABLE brokered_sessions (
    collection_id uuid NOT NULL REFERENCES brokered_execution(collection_id),
    generation integer NOT NULL CHECK (generation>0),
    worker text NOT NULL,
    access_until timestamptz NOT NULL,
    closed_at timestamptz,
    PRIMARY KEY (collection_id,generation)
);

-- No legacy evidence row points at these originals. Case permission for
-- brokered reads is a later integration. Signatures and source fields remain
-- available to the custodian, outside ordinary and model projections.
CREATE TABLE brokered_artifacts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    case_id uuid NOT NULL REFERENCES cases(id),
    sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes>=0),
    restricted boolean NOT NULL,
    UNIQUE(case_id,sha256,restricted)
);

CREATE TABLE brokered_objects (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    collection_id uuid NOT NULL REFERENCES brokered_execution(collection_id),
    artifact_id uuid NOT NULL REFERENCES brokered_artifacts(id),
    source text NOT NULL,
    object_key text NOT NULL,
    object_version text NOT NULL,
    receipt jsonb NOT NULL,
    UNIQUE(collection_id,source,object_key,object_version)
);

CREATE TABLE brokered_rotation (
    object_id uuid PRIMARY KEY REFERENCES brokered_objects(id),
    source_owner text NOT NULL,
    requested_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE brokered_checkpoints (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    collection_id uuid NOT NULL REFERENCES brokered_execution(collection_id),
    checkpoint jsonb NOT NULL,
    receipt jsonb NOT NULL,
    object_count bigint NOT NULL
);
CREATE INDEX brokered_checkpoint_collection_idx ON brokered_checkpoints(collection_id,id DESC);

CREATE TABLE brokered_outcomes (
    collection_id uuid PRIMARY KEY REFERENCES brokered_execution(collection_id),
    status text NOT NULL CHECK (status IN ('complete','empty','partial','denied','unsupported','failed','stopped','unknown_coverage')),
    receipt jsonb NOT NULL
);

CREATE TABLE brokered_audit (
    collection_id uuid NOT NULL REFERENCES brokered_execution(collection_id),
    generation integer NOT NULL,
    at timestamptz NOT NULL,
    action text NOT NULL CHECK (action IN ('reach.received','reach.checkpoint','reach.finished')),
    receipt_digest text NOT NULL CHECK (receipt_digest ~ '^[0-9a-f]{64}$')
);

-- All live paths lock in the same case-then-job order as approval/revocation.
-- The Go verifier additionally validates the approval binding with its key
-- and evaluates deployed policy while these locks are held.
CREATE FUNCTION brokered_live(p_case uuid,p_collection uuid,p_job uuid,p_worker text,p_generation int) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    q reach_requests%ROWTYPE;
    d reach_decisions%ROWTYPE;
    j jobs%ROWTYPE;
    current_authority jsonb;
    started brokered_execution%ROWTYPE;
BEGIN
    PERFORM 1 FROM cases WHERE id=p_case FOR UPDATE;
    SELECT * INTO j FROM jobs WHERE id=p_job AND case_id=p_case AND kind='reach.collect'
        AND payload=jsonb_build_object('collection_id',p_collection)
        AND status='running' AND locked_by=p_worker AND attempts=p_generation
        AND locked_at > clock_timestamp()-interval '45 seconds'
        FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'current collection lease required' USING ERRCODE='42501';
    END IF;
    SELECT * INTO d FROM reach_decisions WHERE collection_id=p_collection AND job_id=p_job AND kind='approved';
    SELECT * INTO q FROM reach_requests WHERE id=d.request_id AND case_id=p_case;
    IF NOT FOUND OR EXISTS (SELECT 1 FROM reach_decisions WHERE request_id=q.id AND kind='revoked')
        OR NOT EXISTS (SELECT 1 FROM case_events WHERE case_id=p_case AND at=d.at AND type='reach.approved'
            AND payload=jsonb_build_object('request_id',q.id,'collection_id',p_collection))
        OR NOT EXISTS (SELECT 1 FROM audit_log WHERE at=d.at AND actor=d.actor_id::text AND action='reach.approved'
            AND object_type='reach_request' AND object_id=q.id::text
            AND detail=jsonb_build_object('request_id',q.id,'collection_id',p_collection)) THEN
        RAISE EXCEPTION 'current collection approval required' USING ERRCODE='42501';
    END IF;
    SELECT * INTO started FROM brokered_execution WHERE collection_id=p_collection;
    IF started.deadline <= clock_timestamp() THEN
        RAISE EXCEPTION 'collection deadline reached' USING ERRCODE='42501';
    END IF;
    current_authority := reach_current(q.scope,q.requester_id,d.actor_id,NULL,NULL,0);
    PERFORM reach_require_scope(q.scope,current_authority);
    IF (current_authority->'approver'->>'can_approve')::boolean IS DISTINCT FROM true
        OR q.requester_revision IS DISTINCT FROM (current_authority->'requester'->>'revision')::bigint
        OR d.approver_revision IS DISTINCT FROM (current_authority->'approver'->>'revision')::bigint
        OR q.authority_digest IS DISTINCT FROM current_authority->>'authority_digest'
        OR q.authority_record IS DISTINCT FROM current_authority->'authority'->>'record'
        OR q.source_owner IS DISTINCT FROM current_authority->'authority'->>'owner' THEN
        RAISE EXCEPTION 'collection approval changed' USING ERRCODE='42501';
    END IF;
    RETURN jsonb_build_object('request_id',q.id,'revision',q.revision,'scope',q.scope,
        'requester_id',q.requester_id,'run_id',COALESCE(q.run_id::text,''),'requester_revision',q.requester_revision,
        'authority_record',q.authority_record,'authority_digest',q.authority_digest,'source_owner',q.source_owner,
        'approver_id',d.actor_id,'binding',encode(d.binding,'base64'),'current',current_authority,
        'deadline',started.deadline,'usage',to_jsonb(started)-ARRAY['collection_id','deadline','committed_objects','committed_bytes'],
        'committed_objects',started.committed_objects);
END
$$;

CREATE FUNCTION brokered_claim(p_worker text) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    candidate record;
    previous brokered_checkpoints%ROWTYPE;
    generation int;
BEGIN
    IF p_worker IS NULL OR length(p_worker) NOT BETWEEN 1 AND 128 THEN
        RAISE EXCEPTION 'invalid collection worker' USING ERRCODE='42501';
    END IF;
    SELECT j.id AS job_id,j.case_id,d.collection_id,q.scope INTO candidate
    FROM cases c JOIN jobs j ON j.case_id=c.id AND j.kind='reach.collect'
    JOIN reach_decisions d ON d.job_id=j.id AND d.kind='approved'
    JOIN reach_requests q ON q.id=d.request_id AND q.case_id=c.id
    LEFT JOIN brokered_execution x ON x.collection_id=d.collection_id
    WHERE c.status<>'closed' AND j.run_after<=clock_timestamp()
        AND (q.scope->>'expires_at')::timestamptz>clock_timestamp()
        AND NOT EXISTS (SELECT 1 FROM reach_decisions r WHERE r.request_id=q.id AND r.kind='revoked')
        AND ((j.status='queued' AND j.attempts=0)
            OR (j.status='running' AND j.locked_at<=clock_timestamp()-interval '45 seconds'
                AND j.attempts<3 AND x.deadline>clock_timestamp()
                AND x.requests<(q.scope->'limits'->>'requests')::bigint
                AND x.pages<(q.scope->'limits'->>'pages')::bigint
                AND x.objects<(q.scope->'limits'->>'objects')::bigint
                AND x.bytes<(q.scope->'limits'->>'bytes')::bigint
                AND EXISTS (SELECT 1 FROM brokered_checkpoints k WHERE k.collection_id=d.collection_id)
                AND NOT EXISTS (SELECT 1 FROM brokered_sessions s WHERE s.collection_id=d.collection_id
                    AND s.closed_at IS NULL AND s.access_until>clock_timestamp())))
    ORDER BY j.run_after,j.id LIMIT 1 FOR UPDATE OF c SKIP LOCKED;
    IF NOT FOUND THEN RETURN NULL; END IF;
    -- A legacy owner claim can take a job without first locking the case.
    -- Predicates on the job update also fence that exceptional path.
    UPDATE jobs SET status='running',locked_by=p_worker,locked_at=clock_timestamp(),attempts=attempts+1
        WHERE id=candidate.job_id AND ((status='queued' AND attempts=0)
            OR (status='running' AND attempts<3 AND locked_at<=clock_timestamp()-interval '45 seconds'))
        RETURNING attempts INTO generation;
    IF NOT FOUND THEN RETURN NULL; END IF;
    INSERT INTO brokered_execution(collection_id,deadline) VALUES (candidate.collection_id,
        LEAST((candidate.scope->>'expires_at')::timestamptz,clock_timestamp()
            +make_interval(secs => (candidate.scope->'limits'->>'deadline_ns')::bigint/1e9)))
        ON CONFLICT(collection_id) DO NOTHING;
    SELECT * INTO previous FROM brokered_checkpoints WHERE collection_id=candidate.collection_id ORDER BY id DESC LIMIT 1;
    RETURN brokered_live(candidate.case_id,candidate.collection_id,candidate.job_id,p_worker,generation)
        || jsonb_build_object('case_id',candidate.case_id,'collection_id',candidate.collection_id,'job_id',candidate.job_id,
            'generation',generation,'checkpoint',previous.checkpoint,'checkpoint_receipt',previous.receipt);
END
$$;

CREATE FUNCTION brokered_operate(p_case uuid,p_collection uuid,p_job uuid,p_worker text,p_generation int,
    p_action text,p_until timestamptz,p_requests bigint,p_pages bigint,p_objects bigint,p_bytes bigint) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    live jsonb := brokered_live(p_case,p_collection,p_job,p_worker,p_generation);
    limits jsonb := live->'scope'->'limits';
BEGIN
    IF (live->>'deadline') IS NULL THEN
        RAISE EXCEPTION 'collection has no execution record' USING ERRCODE='42501';
    END IF;
    CASE p_action
    WHEN 'touch' THEN
        UPDATE jobs SET locked_at=clock_timestamp() WHERE id=p_job;
    WHEN 'begin' THEN
        IF p_until IS NULL OR p_until<=clock_timestamp() OR p_until>(live->'scope'->>'expires_at')::timestamptz
            OR EXISTS (SELECT 1 FROM brokered_sessions WHERE collection_id=p_collection AND
                (generation=p_generation OR (closed_at IS NULL AND access_until>clock_timestamp()))) THEN
            RAISE EXCEPTION 'collection session unavailable' USING ERRCODE='42501';
        END IF;
        INSERT INTO brokered_sessions(collection_id,generation,worker,access_until) VALUES (p_collection,p_generation,p_worker,p_until);
    WHEN 'reserve' THEN
        PERFORM 1 FROM brokered_sessions WHERE collection_id=p_collection AND generation=p_generation AND worker=p_worker
            AND closed_at IS NULL AND access_until>clock_timestamp();
        IF NOT FOUND THEN
            RAISE EXCEPTION 'open collection session required' USING ERRCODE='42501';
        END IF;
        UPDATE brokered_execution SET requests=requests+p_requests,pages=pages+p_pages,objects=objects+p_objects,bytes=bytes+p_bytes
            WHERE collection_id=p_collection
                AND p_requests BETWEEN 0 AND (limits->>'requests')::bigint-requests
                AND p_pages BETWEEN 0 AND (limits->>'pages')::bigint-pages
                AND p_objects BETWEEN 0 AND (limits->>'objects')::bigint-objects
                AND p_bytes BETWEEN 0 AND (limits->>'bytes')::bigint-bytes;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'collection limit reached' USING ERRCODE='22003';
        END IF;
    ELSE
        RAISE EXCEPTION 'collection operation unavailable' USING ERRCODE='42501';
    END CASE;
END
$$;

-- A fenced worker may confirm closure of its own recorded session. This
-- function cannot change the current lease or close a replacement generation.
CREATE FUNCTION brokered_end(p_case uuid,p_collection uuid,p_job uuid,p_worker text,p_generation int) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    PERFORM 1 FROM cases WHERE id=p_case FOR UPDATE;
    UPDATE brokered_sessions s SET closed_at=COALESCE(s.closed_at,clock_timestamp())
        FROM reach_decisions d JOIN reach_requests q ON q.id=d.request_id
        WHERE q.case_id=p_case AND d.job_id=p_job AND d.collection_id=p_collection
            AND s.collection_id=p_collection AND s.generation=p_generation AND s.worker=p_worker;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'collection session does not match' USING ERRCODE='42501';
    END IF;
END
$$;

CREATE FUNCTION brokered_record(p_case uuid,p_collection uuid,p_job uuid,p_worker text,p_generation int,
    p_receipt jsonb,p_body jsonb,p_checkpoint jsonb) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    live jsonb := brokered_live(p_case,p_collection,p_job,p_worker,p_generation);
    scope jsonb := live->'scope';
    scope_target jsonb := scope->'target';
    coverage jsonb := p_body->'coverage';
    gap_codes jsonb := COALESCE(NULLIF(coverage->'gaps','null'::jsonb),'[]'::jsonb);
    state brokered_execution%ROWTYPE;
    prior brokered_checkpoints%ROWTYPE;
    saved brokered_artifacts%ROWTYPE;
    object jsonb := p_body->'object';
    is_restricted boolean := COALESCE(p_body->'object'->'restricted'<>'null'::jsonb,false);
    at_time timestamptz := clock_timestamp();
    action text;
    object_id uuid;
    public_receipt jsonb := jsonb_build_object('collection_id',p_collection);
BEGIN
    SELECT * INTO state FROM brokered_execution WHERE collection_id=p_collection;
    IF NOT FOUND OR NOT COALESCE(
        p_body->>'case_id'=p_case::text AND p_body->>'collection_id'=p_collection::text
        AND p_body->>'job_id'=p_job::text AND p_body->>'worker'=p_worker
        AND (p_body->>'lease_generation')::int=p_generation AND p_body->>'tenant_id'=scope->>'tenant_id'
        AND p_body->>'request_id'=live->>'request_id',false) THEN
        RAISE EXCEPTION 'custody does not match the collection lease' USING ERRCODE='42501';
    END IF;
    IF jsonb_typeof(gap_codes)<>'array' THEN
        RAISE EXCEPTION 'invalid collection gap codes' USING ERRCODE='42501';
    END IF;
    IF jsonb_array_length(gap_codes)>0 AND (
        jsonb_array_length(gap_codes)>12
        OR NOT COALESCE(coverage->>'state' IN ('partial','unknown')
            AND (coverage->>'window_start')::timestamptz >= (scope->>'window_start')::timestamptz
            AND (coverage->>'window_end')::timestamptz <= (scope->>'window_end')::timestamptz
            AND (coverage->>'window_start')::timestamptz < (coverage->>'window_end')::timestamptz,false)
        OR EXISTS (SELECT 1 FROM jsonb_array_elements_text(gap_codes) AS gap(code)
            WHERE code IS NULL OR code NOT IN ('access-denied','query-failed','truncated','unavailable','retention','verification-failed'))
    ) THEN
        RAISE EXCEPTION 'invalid collection gap coverage' USING ERRCODE='42501';
    END IF;
    IF p_checkpoint IS NOT NULL THEN
        IF NOT COALESCE(p_body->>'cursor_sha256'=encode(sha256(convert_to(p_checkpoint->>'cursor','UTF8')),'hex')
            AND p_checkpoint->'coverage'=coverage,false) THEN
            RAISE EXCEPTION 'checkpoint receipt does not match requested progress' USING ERRCODE='42501';
        END IF;
        IF coverage->>'state'='verified' AND NOT COALESCE(
            (coverage->>'window_start')::timestamptz=(scope->>'window_start')::timestamptz
            AND (coverage->>'window_end')::timestamptz=(scope->>'window_end')::timestamptz,false) THEN
            RAISE EXCEPTION 'verified checkpoint must cover the approved window' USING ERRCODE='42501';
        END IF;
        SELECT * INTO prior FROM brokered_checkpoints WHERE collection_id=p_collection ORDER BY id DESC LIMIT 1;
        IF FOUND AND prior.checkpoint=p_checkpoint THEN RETURN; END IF;
        -- A coverage-only write can update the signed report at the existing
        -- position. Changing the position requires a newly committed object.
        IF p_checkpoint->>'cursor' IS DISTINCT FROM COALESCE(prior.checkpoint->>'cursor','')
            AND state.committed_objects<=COALESCE(prior.object_count,0) THEN
            RAISE EXCEPTION 'checkpoint requires durable evidence' USING ERRCODE='42501';
        END IF;
        INSERT INTO brokered_checkpoints(collection_id,checkpoint,receipt,object_count)
            VALUES (p_collection,p_checkpoint,p_receipt,state.committed_objects);
        action := 'reach.checkpoint';
    ELSE
        IF NOT COALESCE(p_body->>'authority_record'=live->>'authority_record'
            AND p_body->>'authority_digest'=live->>'authority_digest'
            AND p_body->>'source_owner'=live->>'source_owner'
            AND p_body->>'approver_id'=live->>'approver_id'
            AND p_body->>'requester_id'=live->>'requester_id'
            AND p_body->>'source'=scope_target->>'source'
            AND p_body->>'target_id'=scope_target->>'id'
            AND p_body->>'target_revision'=scope_target->>'revision'
            AND p_body->>'profile_id'=scope_target->>'profile_id'
            AND p_body->>'profile_revision'=scope_target->>'profile_revision'
            AND p_body->>'policy_revision'=scope->>'policy_revision'
            AND (p_body->>'requested_start')::timestamptz=(scope->>'window_start')::timestamptz
            AND (p_body->>'requested_end')::timestamptz=(scope->>'window_end')::timestamptz,false) THEN
            RAISE EXCEPTION 'custody does not match the collection authority' USING ERRCODE='42501';
        END IF;
        IF p_body->>'status'='received' THEN
            PERFORM 1 FROM brokered_sessions WHERE collection_id=p_collection AND generation=p_generation AND worker=p_worker
                AND closed_at IS NULL AND access_until>clock_timestamp();
            IF NOT FOUND OR NOT COALESCE((object->>'source_time')::timestamptz >= (scope->>'window_start')::timestamptz
                AND (object->>'source_time')::timestamptz < (scope->>'window_end')::timestamptz,false) THEN
                RAISE EXCEPTION 'object outside collection session or scope' USING ERRCODE='42501';
            END IF;
            SELECT a.* INTO saved FROM brokered_objects o JOIN brokered_artifacts a ON a.id=o.artifact_id
                WHERE o.collection_id=p_collection AND o.source=p_body->>'source'
                AND o.object_key=object->>'object_key' AND o.object_version=object->>'version';
            IF FOUND THEN
                IF saved.sha256=object->>'sha256' AND saved.size_bytes=(object->>'size')::bigint AND saved.restricted=is_restricted THEN
                    RETURN;
                END IF;
                RAISE EXCEPTION 'conflicting content for existing source version' USING ERRCODE='42501';
            END IF;
            IF state.committed_objects>=state.objects OR (object->>'size')::bigint>state.bytes-state.committed_bytes THEN
                RAISE EXCEPTION 'object exceeds admitted collection budget' USING ERRCODE='42501';
            END IF;
            INSERT INTO brokered_artifacts(case_id,sha256,size_bytes,restricted)
                VALUES (p_case,object->>'sha256',(object->>'size')::bigint,is_restricted)
                ON CONFLICT(case_id,sha256,restricted) DO NOTHING;
            SELECT * INTO saved FROM brokered_artifacts
                WHERE case_id=p_case AND sha256=object->>'sha256' AND restricted=is_restricted;
            IF NOT FOUND OR saved.size_bytes<>(object->>'size')::bigint THEN
                RAISE EXCEPTION 'conflicting content size' USING ERRCODE='42501';
            END IF;
            INSERT INTO brokered_objects(collection_id,artifact_id,source,object_key,object_version,receipt)
                VALUES (p_collection,saved.id,p_body->>'source',object->>'object_key',object->>'version',p_receipt)
                RETURNING id INTO object_id;
            UPDATE brokered_execution SET committed_objects=committed_objects+1,
                committed_bytes=committed_bytes+(object->>'size')::bigint WHERE collection_id=p_collection;
            IF is_restricted THEN
                INSERT INTO brokered_rotation(object_id,source_owner) VALUES (object_id,live->>'source_owner');
            END IF;
            action := 'reach.received';
        ELSE
            IF EXISTS (SELECT 1 FROM brokered_sessions WHERE collection_id=p_collection AND closed_at IS NULL
                AND access_until>clock_timestamp()) THEN
                RAISE EXCEPTION 'collection session must be closed' USING ERRCODE='42501';
            END IF;
            IF p_body->>'status' IN ('complete','empty') AND NOT COALESCE(
                p_body->'coverage'->>'state'='verified'
                AND (p_body->'coverage'->>'window_start')::timestamptz=(scope->>'window_start')::timestamptz
                AND (p_body->'coverage'->>'window_end')::timestamptz=(scope->>'window_end')::timestamptz
                AND (p_body->>'status'='empty')=(state.committed_objects=0)
                AND (p_body->>'status'<>'empty' OR state.objects=0),false) THEN
                RAISE EXCEPTION 'collection result is inconsistent with verified coverage' USING ERRCODE='42501';
            END IF;
            INSERT INTO brokered_outcomes(collection_id,status,receipt) VALUES (p_collection,p_body->>'status',p_receipt);
            UPDATE jobs SET status=CASE WHEN p_body->>'status' IN ('failed','stopped','denied','unsupported') THEN 'failed' ELSE 'done' END,
                finished_at=at_time,locked_at=NULL,locked_by=NULL WHERE id=p_job;
            public_receipt := public_receipt||jsonb_build_object('status',p_body->>'status');
            action := 'reach.finished';
        END IF;
    END IF;
    INSERT INTO brokered_audit(collection_id,generation,at,action,receipt_digest)
        VALUES (p_collection,p_generation,at_time,action,encode(sha256(convert_to(p_receipt::text,'UTF8')),'hex'));
    -- Ordinary projections may observe a final collection status. Artifact,
    -- checkpoint and restricted-rotation counts stay inside custody.
    IF action='reach.finished' THEN
        INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
            VALUES (at_time,'fartex_custody',action,'reach_collection',p_collection::text,public_receipt);
        INSERT INTO case_events(case_id,at,type,payload) VALUES (p_case,at_time,action,public_receipt);
    END IF;
END
$$;

CREATE TRIGGER brokered_artifacts_immutable BEFORE UPDATE OR DELETE ON brokered_artifacts
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER brokered_objects_immutable BEFORE UPDATE OR DELETE ON brokered_objects
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER brokered_checkpoints_immutable BEFORE UPDATE OR DELETE ON brokered_checkpoints
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER brokered_outcomes_immutable BEFORE UPDATE OR DELETE ON brokered_outcomes
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER brokered_audit_immutable BEFORE UPDATE OR DELETE ON brokered_audit
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();

DO $paths$
DECLARE
    s text := current_schema();
    f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc
        WHERE pronamespace=s::regnamespace AND proname LIKE 'brokered\_%'
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

GRANT SELECT ON schema_migrations TO fartex_connectors,fartex_custody;
GRANT EXECUTE ON FUNCTION brokered_live(uuid,uuid,uuid,text,int) TO fartex_connectors,fartex_custody;
GRANT EXECUTE ON FUNCTION brokered_claim(text), brokered_end(uuid,uuid,uuid,text,int),
    brokered_operate(uuid,uuid,uuid,text,int,text,timestamptz,bigint,bigint,bigint,bigint) TO fartex_connectors;
GRANT EXECUTE ON FUNCTION brokered_record(uuid,uuid,uuid,text,int,jsonb,jsonb,jsonb) TO fartex_custody;
