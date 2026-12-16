-- A stale approval must not monopolize the head of the brokered queue.
-- Preserve the 0041 candidate predicates and the 0016 operation grants.
CREATE OR REPLACE FUNCTION brokered_operate(p_case uuid,p_collection uuid,p_job uuid,p_worker text,p_generation int,
    p_action text,p_until timestamptz,p_requests bigint,p_pages bigint,p_objects bigint,p_bytes bigint) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    live jsonb;
    limits jsonb;
    request_uuid uuid;
    stamp timestamptz;
    reason constant text := 'Collection approval or checkpoint could not be verified. Request a fresh preview.';
BEGIN
    IF p_action='reject_claim' THEN
        -- Only the transaction that just claimed this generation can reject it.
        -- A touch updates jobs alone. Reservations require a session, which
        -- permanently disqualifies that generation from claim rejection.
        stamp := clock_timestamp();
        UPDATE jobs j SET status='failed',locked_by=NULL,locked_at=NULL,finished_at=stamp,error=reason
        FROM reach_decisions d JOIN brokered_execution x ON x.collection_id=d.collection_id
        WHERE j.id=p_job AND j.case_id=p_case AND j.kind='reach.collect' AND j.status='running'
            AND j.locked_by=p_worker AND j.attempts=p_generation
            AND j.xmin=pg_current_xact_id()::xid AND x.xmin=pg_current_xact_id()::xid
            AND d.job_id=j.id AND d.collection_id=p_collection AND d.kind='approved'
            AND NOT EXISTS (SELECT FROM brokered_sessions WHERE collection_id=p_collection AND generation=p_generation)
        RETURNING d.request_id INTO request_uuid;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'uncommitted claim required' USING ERRCODE='42501';
        END IF;
        INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
            VALUES(stamp,'system','reach.claim_failed','reach_request',request_uuid::text,
                jsonb_build_object('collection_id',p_collection,'job_id',p_job,'reason',reason));
        RETURN;
    END IF;
    live := brokered_live(p_case,p_collection,p_job,p_worker,p_generation);
    limits := live->'scope'->'limits';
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

CREATE OR REPLACE FUNCTION brokered_claim(p_worker text) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    candidate record;
    previous brokered_checkpoints%ROWTYPE;
    generation int;
    live jsonb;
BEGIN
    IF p_worker IS NULL OR length(p_worker) NOT BETWEEN 1 AND 128 THEN
        RAISE EXCEPTION 'invalid collection worker' USING ERRCODE='42501';
    END IF;
    SELECT j.id AS job_id,j.case_id,d.collection_id,q.scope INTO candidate
    FROM cases c JOIN jobs j ON j.case_id=c.id AND j.kind='reach.collect'
    JOIN reach_decisions d ON d.job_id=j.id AND d.kind='approved'
    JOIN reach_requests q ON q.id=d.request_id AND q.case_id=c.id
    LEFT JOIN brokered_execution x ON x.collection_id=d.collection_id
    WHERE c.status<>'closed' AND j.run_after<=clock_timestamp() AND reach_request_current(q.id)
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
        -- Stamp the new row version even on takeover without resetting the deadline or usage.
        ON CONFLICT(collection_id) DO UPDATE SET deadline=brokered_execution.deadline;
    SELECT * INTO previous FROM brokered_checkpoints WHERE collection_id=candidate.collection_id ORDER BY id DESC LIMIT 1;
    BEGIN
        live := brokered_live(candidate.case_id,candidate.collection_id,candidate.job_id,p_worker,generation);
    EXCEPTION WHEN insufficient_privilege THEN
        PERFORM brokered_operate(candidate.case_id,candidate.collection_id,candidate.job_id,p_worker,generation,
            'reject_claim',NULL,0,0,0,0);
        RETURN jsonb_build_object('rejected',true);
    END;
    RETURN live
        || jsonb_build_object('case_id',candidate.case_id,'collection_id',candidate.collection_id,'job_id',candidate.job_id,
            'generation',generation,'checkpoint',previous.checkpoint,'checkpoint_receipt',previous.receipt);
END
$$;

DO $paths$
DECLARE
    s text := current_schema();
    f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('brokered_claim','brokered_operate')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
