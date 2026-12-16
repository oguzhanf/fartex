-- A logical restore preserves requests but changes the physical identity
-- from 0020. Set the default separately: backfilling legacy rows would silently
-- certify an unknown origin. Such requests require a fresh preview on upgrade.
ALTER TABLE reach_requests ADD COLUMN incarnation text;
ALTER TABLE reach_requests ALTER COLUMN incarnation SET DEFAULT credential_broker_incarnation();

-- Stop authority without rewriting signed decisions or attributing a system
-- action to a human operator.
CREATE TABLE reach_restore_cancellations (
    request_id uuid PRIMARY KEY REFERENCES reach_requests(id),
    at timestamptz NOT NULL,
    reason text NOT NULL
);
CREATE TRIGGER reach_restore_cancellations_immutable BEFORE UPDATE OR DELETE ON reach_restore_cancellations
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
REVOKE ALL ON reach_restore_cancellations FROM PUBLIC;

-- Every profile, including future ones, requires a positive match even before
-- recovery. New approval domains must bind the original preview and enforce
-- the same check before each decision, lease and effect. Cancellation remains
-- final even if the previous identity is seen again.
CREATE FUNCTION reach_request_current(p_request uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT EXISTS (
        SELECT FROM reach_requests q WHERE q.id=p_request
        AND q.incarnation=credential_broker_incarnation()
        AND NOT EXISTS (SELECT FROM reach_restore_cancellations c WHERE c.request_id=q.id)
    )
$$;

-- Only the migration owner may run recovery. A second startup cannot
-- duplicate either receipt. Preserve open session intents and checkpoints
-- for reconciliation. Stopping a job says nothing about external effects.
CREATE FUNCTION cancel_restored_approvals() RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    live text := credential_broker_incarnation();
    message constant text := 'Cancelled after restore — request again';
    item record;
    stamp timestamptz;
    receipt jsonb;
    cancelled bigint := 0;
BEGIN
    FOR item IN
        SELECT q.case_id,q.id,d.collection_id,d.job_id
        FROM reach_requests q
        LEFT JOIN reach_decisions d ON d.request_id=q.id AND d.kind='approved'
        WHERE q.incarnation IS DISTINCT FROM live
          AND NOT EXISTS (SELECT FROM reach_decisions r WHERE r.request_id=q.id AND r.kind IN ('denied','revoked'))
          AND NOT EXISTS (SELECT FROM reach_restore_cancellations c WHERE c.request_id=q.id)
        ORDER BY q.case_id,q.id
    LOOP
        PERFORM FROM cases WHERE id=item.case_id FOR UPDATE;
        stamp := clock_timestamp();
        INSERT INTO reach_restore_cancellations(request_id,at,reason)
            VALUES(item.id,stamp,message) ON CONFLICT DO NOTHING;
        IF NOT FOUND THEN CONTINUE; END IF;
        UPDATE jobs SET status='failed',locked_by=NULL,locked_at=NULL,finished_at=stamp,error=message
            WHERE id=item.job_id AND kind='reach.collect' AND status IN ('queued','running');
        receipt := jsonb_build_object('request_id',item.id,'collection_id',item.collection_id,
            'previous_state',CASE WHEN item.job_id IS NULL THEN 'pending' ELSE 'approved' END,
            'reason',message,'reconciliation_required',EXISTS (
                SELECT FROM brokered_sessions s WHERE s.collection_id=item.collection_id
                AND NOT EXISTS (SELECT FROM brokered_outcomes o WHERE o.collection_id=s.collection_id)));
        INSERT INTO case_events(case_id,at,type,payload)
            VALUES(item.case_id,stamp,'reach.cancelled_after_restore',receipt);
        INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
            VALUES(stamp,'system','reach.cancelled_after_restore','reach_request',item.id::text,receipt);
        cancelled := cancelled+1;
    END LOOP;
    RETURN cancelled;
END
$$;

-- Keep the decision, claim, live verification and read predicates from
-- 0018 and 0016. Dispatch, open, import and custody all use brokered_live.
-- brokered_end remains available only to confirm closure.

CREATE OR REPLACE FUNCTION reach_record_decision(p_case uuid, p_request uuid, p_revision bigint, p_actor uuid, p_kind text,
    p_collection uuid, p_job uuid, p_binding bytea) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    preview reach_requests%ROWTYPE;
    authority jsonb;
    membership_target text;
    at_time timestamptz;
    receipt jsonb := jsonb_build_object('request_id', p_request, 'collection_id', p_collection);
BEGIN
    PERFORM 1 FROM cases WHERE id=p_case FOR UPDATE;
    SELECT * INTO preview FROM reach_requests
        WHERE case_id=p_case AND id=p_request AND revision=p_revision AND reach_request_current(id);
    IF NOT FOUND OR (p_kind = 'approved' AND p_actor = preview.requester_id) THEN
        RAISE EXCEPTION 'decision does not match the case preview' USING ERRCODE = '42501';
    END IF;
    membership_target := preview.scope->'target'->>'id';
    IF preview.scope->'target'->>'profile_id'='brokered:import-native-export' THEN
        IF NOT EXISTS (SELECT 1 FROM reach_import_memberships(p_case,p_actor) m
            WHERE m.target_id=membership_target
                AND (m.can_approve OR (p_kind='revoked' AND p_actor=preview.requester_id AND m.can_request))) THEN
            RAISE EXCEPTION 'current source delegation required' USING ERRCODE='42501';
        END IF;
        SELECT i.source_id INTO membership_target FROM reach_staged_imports i
            WHERE i.case_id=p_case AND i.stage_id=membership_target;
    END IF;
    PERFORM 1 FROM reach_memberships WHERE case_id=p_case AND target_id=membership_target
        AND profile_id=preview.scope->'target'->>'profile_id' AND actor_id=p_actor
        AND operation=preview.scope->'target'->>'operation'
        AND (can_approve OR (p_kind='revoked' AND p_actor=preview.requester_id AND can_request)) FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'current source delegation required' USING ERRCODE = '42501';
    END IF;

    IF p_kind = 'approved' THEN
        authority := reach_current(preview.scope,preview.requester_id,p_actor,NULL,NULL,0);
        PERFORM reach_require_scope(preview.scope,authority);
        IF preview.requester_revision IS DISTINCT FROM (authority->'requester'->>'revision')::bigint
            OR preview.authority_record IS DISTINCT FROM (authority->'authority'->>'record')
            OR preview.authority_digest IS DISTINCT FROM (authority->>'authority_digest')
            OR preview.source_owner IS DISTINCT FROM (authority->'authority'->>'owner') THEN
            RAISE EXCEPTION 'preview authority changed' USING ERRCODE = '42501';
        END IF;
    ELSIF p_kind = 'revoked' THEN
        SELECT collection_id, job_id INTO p_collection, p_job
            FROM reach_decisions WHERE request_id=p_request AND kind='approved';
        IF NOT FOUND THEN
            RAISE EXCEPTION 'no approval to revoke' USING ERRCODE = '42501';
        END IF;
        receipt := jsonb_build_object('request_id', p_request, 'collection_id', p_collection);
    END IF;

    at_time := clock_timestamp();
    INSERT INTO reach_decisions (id,request_id,kind,actor_id,at,collection_id,job_id,binding,approver_revision)
        VALUES (gen_random_uuid(),p_request,p_kind,p_actor,at_time,
            CASE WHEN p_kind='approved' THEN p_collection END,
            CASE WHEN p_kind='approved' THEN p_job END,p_binding,(authority->'approver'->>'revision')::bigint);

    IF p_kind = 'approved' THEN
        INSERT INTO jobs (id,case_id,kind,payload,run_after,created_at)
            VALUES (p_job,p_case,'reach.collect',jsonb_build_object('collection_id',p_collection),at_time,at_time);
    ELSIF p_kind = 'revoked' THEN
        UPDATE jobs SET status='failed',locked_by=NULL,locked_at=NULL,finished_at=at_time,error='Collection authority revoked'
            WHERE id=p_job AND status IN ('queued','running');
    END IF;
    INSERT INTO case_events (case_id,at,type,payload) VALUES (p_case,at_time,'reach.' || p_kind,receipt);
    INSERT INTO audit_log (at,actor,action,object_type,object_id,detail)
        VALUES (at_time,p_actor::text,'reach.' || p_kind,'reach_request',p_request::text,receipt);
END
$$;

CREATE OR REPLACE FUNCTION brokered_claim(p_worker text) RETURNS jsonb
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
        ON CONFLICT(collection_id) DO NOTHING;
    SELECT * INTO previous FROM brokered_checkpoints WHERE collection_id=candidate.collection_id ORDER BY id DESC LIMIT 1;
    RETURN brokered_live(candidate.case_id,candidate.collection_id,candidate.job_id,p_worker,generation)
        || jsonb_build_object('case_id',candidate.case_id,'collection_id',candidate.collection_id,'job_id',candidate.job_id,
            'generation',generation,'checkpoint',previous.checkpoint,'checkpoint_receipt',previous.receipt);
END
$$;

CREATE OR REPLACE FUNCTION brokered_live(p_case uuid,p_collection uuid,p_job uuid,p_worker text,p_generation int) RETURNS jsonb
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
    SELECT * INTO q FROM reach_requests WHERE id=d.request_id AND case_id=p_case AND reach_request_current(id);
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

CREATE OR REPLACE FUNCTION reach_read_requests(p_case uuid, p_actor uuid, p_request uuid, p_collection uuid)
RETURNS TABLE(id uuid,revision bigint,scope jsonb,requester_id uuid,run_id uuid,reason text,source_owner text,at timestamptz,
    state text,collection_id uuid,job_status text,outcome_status text,coverage jsonb,evidence jsonb,
    can_request boolean, can_approve boolean)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT q.id,q.revision,(q.scope - 'target'::text) || jsonb_build_object('target',
        (q.scope->'target') - ARRAY['destination','peer','credential_binding','credential_revision']::text[]),
        q.requester_id,q.run_id,q.reason,q.source_owner,q.at,
        CASE WHEN restored.cancelled THEN 'cancelled' ELSE COALESCE(stopped.kind,d.kind,'pending') END,d.collection_id,
        CASE WHEN restored.cancelled AND (j.status IN ('queued','running') OR
                  (j.status='failed' AND j.finished_at=stop.at AND j.error=stop.reason)) THEN ''
             WHEN j.status IN ('queued','running','done','failed') THEN j.status ELSE '' END,
        COALESCE(o.status,''),
        CASE WHEN projection.coverage->>'state' IN ('unknown','partial','verified') THEN jsonb_build_object(
            'state',projection.coverage->>'state','window_start',projection.coverage->'window_start',
            'window_end',projection.coverage->'window_end','gaps',projection.coverage->'gaps') END,
        COALESCE((SELECT jsonb_agg(receipts ORDER BY receipts.id) FROM (
            SELECT bo.id,ba.size_bytes FROM brokered_objects bo JOIN brokered_artifacts ba ON ba.id=bo.artifact_id
            WHERE bo.collection_id=d.collection_id AND ba.case_id=q.case_id AND NOT ba.restricted
            ORDER BY bo.id LIMIT 100) receipts),'[]'::jsonb),m.can_request,m.can_approve AND NOT restored.cancelled
    FROM reach_requests q
    JOIN reach_cases c ON c.case_id=q.case_id AND c.tenant_id=q.scope->>'tenant_id'
    JOIN (SELECT * FROM reach_read_memberships(p_case,p_actor)
          UNION ALL SELECT * FROM reach_import_memberships(p_case,p_actor)) m ON m.case_id=q.case_id
        AND m.target_id=q.scope->'target'->>'id' AND m.profile_id=q.scope->'target'->>'profile_id'
        AND m.operation=q.scope->'target'->>'operation'
    LEFT JOIN reach_decisions d ON d.request_id=q.id AND d.kind IN ('approved','denied')
    LEFT JOIN reach_decisions stopped ON stopped.request_id=q.id AND stopped.kind='revoked'
    LEFT JOIN reach_restore_cancellations stop ON stop.request_id=q.id
    CROSS JOIN LATERAL (SELECT stopped.kind IS NULL AND d.kind IS DISTINCT FROM 'denied'
        AND NOT reach_request_current(q.id) AS cancelled) restored
    LEFT JOIN jobs j ON j.id=d.job_id AND j.case_id=q.case_id
    LEFT JOIN brokered_outcomes o ON o.collection_id=d.collection_id
    LEFT JOIN LATERAL (SELECT COALESCE(
        (convert_from(decode(o.receipt->>'payload','base64'),'UTF8')::jsonb)->'coverage',
        (SELECT b.checkpoint->'coverage' FROM brokered_checkpoints b
          WHERE b.collection_id=d.collection_id ORDER BY b.id DESC LIMIT 1)) AS coverage) projection ON true
    WHERE q.case_id=p_case AND (p_request IS NULL OR q.id=p_request)
        AND (p_collection IS NULL OR d.collection_id=p_collection)
    ORDER BY q.at DESC,q.id DESC
    LIMIT 100
$$;

-- Owner-side legacy job methods can otherwise touch or finish a stale lease
-- before recovery. Only the recovery transition may update that queue entry.
-- Keep this trigger SECURITY INVOKER so it still checks the caller's role.
CREATE OR REPLACE FUNCTION reach_protect_job() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user <> pg_get_userbyid((SELECT relowner FROM pg_class WHERE oid=TG_RELID))
        AND ((TG_OP <> 'INSERT' AND OLD.kind = 'reach.collect')
            OR (TG_OP <> 'DELETE' AND NEW.kind = 'reach.collect')) THEN
        RAISE EXCEPTION 'brokered jobs require the collection authority path' USING ERRCODE = '42501';
    END IF;
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    IF TG_OP = 'UPDATE' AND OLD.kind='reach.collect' THEN
        IF NOT EXISTS (
            SELECT FROM reach_decisions d WHERE d.job_id=OLD.id AND d.kind='approved'
            AND (reach_request_current(d.request_id) OR
                (NEW.status='failed' AND NEW.locked_at IS NULL AND NEW.locked_by IS NULL
                 AND EXISTS (SELECT FROM reach_restore_cancellations c WHERE c.request_id=d.request_id)))
        ) THEN
            RAISE EXCEPTION 'current collection approval required' USING ERRCODE='42501';
        END IF;
    END IF;
    RETURN NEW;
END
$$;

DO $paths$
DECLARE
    s text := current_schema();
    f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('reach_request_current','cancel_restored_approvals','reach_record_decision',
            'brokered_claim','brokered_live','reach_read_requests','reach_protect_job')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

-- Cancel approvals of unknown origin atomically with the upgrade.
SELECT cancel_restored_approvals();
