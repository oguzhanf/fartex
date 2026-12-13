-- Owner-managed import source classes and separate download permission.
CREATE TABLE reach_import_sources (
    case_id uuid NOT NULL,
    source_id text NOT NULL CHECK (source_id ~ '^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$'),
    profile_id text NOT NULL DEFAULT 'brokered:import-native-export' CHECK (profile_id='brokered:import-native-export'),
    classes text[] NOT NULL CHECK (cardinality(classes) BETWEEN 1 AND 12 AND array_position(classes,NULL) IS NULL),
    PRIMARY KEY(case_id,source_id),
    FOREIGN KEY(case_id,source_id,profile_id) REFERENCES reach_targets(case_id,target_id,profile_id)
);

CREATE TABLE reach_staged_imports (
    stage_id text PRIMARY KEY CHECK (stage_id ~ '^[0-9a-f]{64}$'),
    case_id uuid NOT NULL REFERENCES reach_cases(case_id),
    stager_id uuid NOT NULL REFERENCES operators(id),
    source_id text NOT NULL,
    expires_at timestamptz NOT NULL,
    receipt jsonb NOT NULL,
    authority jsonb NOT NULL,
    source_authority jsonb NOT NULL,
    UNIQUE(case_id,stage_id)
);

CREATE INDEX reach_staged_imports_expiry ON reach_staged_imports(expires_at);

CREATE TABLE brokered_download_permissions (
    case_id uuid NOT NULL,
    target_id text NOT NULL,
    profile_id text NOT NULL,
    actor_id uuid NOT NULL REFERENCES operators(id),
    PRIMARY KEY(case_id,target_id,profile_id,actor_id),
    FOREIGN KEY(case_id,target_id,profile_id) REFERENCES reach_targets(case_id,target_id,profile_id)
);

CREATE FUNCTION reach_import_source(p_case uuid,p_actor uuid,p_source text,p_classes text[],
    p_start timestamptz,p_end timestamptz,p_size bigint)
RETURNS jsonb LANGUAGE sql VOLATILE SECURITY DEFINER AS $$
    SELECT t.authority
    FROM reach_import_sources src
    JOIN reach_targets t ON (t.case_id,t.target_id,t.profile_id)=(src.case_id,src.source_id,src.profile_id)
    JOIN reach_cases c ON c.case_id=t.case_id
    JOIN cases k ON k.id=c.case_id
    JOIN reach_memberships m ON (m.case_id,m.target_id,m.profile_id)=(t.case_id,t.target_id,t.profile_id)
    WHERE src.case_id=p_case AND src.source_id=p_source AND m.actor_id=p_actor
        AND m.can_request AND k.status<>'closed' AND c.policy_revision=1
        AND t.authority->'identity_verified'='true'::jsonb
        AND t.authority->'scope'->>'case_id'=c.case_id::text
        AND t.authority->'scope'->>'tenant_id'=c.tenant_id
        AND t.authority->'scope'->'policy_revision'=to_jsonb(c.policy_revision)
        AND t.authority->'scope'->'target'->>'id'=t.target_id
        AND t.authority->'scope'->'target'->>'source'=src.source_id
        AND t.authority->'scope'->'target'->>'profile_id'=src.profile_id
        AND t.authority->'scope'->'target'->'profile_revision'='1'::jsonb
        AND t.authority->'scope'->'target'->>'operation'='import-approved-staged-native-export'
        AND m.operation=t.authority->'scope'->'target'->>'operation'
        AND cardinality(p_classes) BETWEEN 1 AND 12 AND p_classes <@ src.classes
        AND p_size BETWEEN 1 AND LEAST(8388608,(t.authority->'scope'->'limits'->>'bytes')::bigint)
        AND p_start<p_end AND p_start >= (t.authority->'scope'->>'window_start')::timestamptz
        AND p_start >= clock_timestamp() - make_interval(secs => (t.authority->>'retention_ns')::bigint / 1e9)
        AND p_end <= (t.authority->'scope'->>'window_end')::timestamptz
        AND (t.authority->'scope'->>'expires_at')::timestamptz>clock_timestamp()
    FOR SHARE OF src,t,c,k,m
$$;

CREATE FUNCTION reach_register_import(p_case uuid,p_actor uuid,p_receipt jsonb,p_authority jsonb,p_source_authority jsonb)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    current_source jsonb;
    source_scope jsonb := p_source_authority->'scope';
    stage_scope jsonb := p_authority->'scope';
    stage_target jsonb := stage_scope->'target';
    expires timestamptz := (stage_scope->>'expires_at')::timestamptz;
BEGIN
    SELECT reach_import_source(p_case,p_actor,p_receipt->>'source',
        ARRAY(SELECT jsonb_array_elements_text(p_receipt->'classes')),
        (p_receipt->>'window_start')::timestamptz,(p_receipt->>'window_end')::timestamptz,
        (p_receipt->>'stage_size')::bigint) INTO current_source;
    IF current_source IS NULL OR current_source IS DISTINCT FROM p_source_authority OR NOT COALESCE(
        p_receipt->>'case_id'=p_case::text AND p_receipt->>'stager'=p_actor::text
        AND p_receipt->>'tenant_id'=source_scope->>'tenant_id'
        AND p_receipt->>'source_owner'=p_source_authority->>'owner'
        AND p_receipt->>'stage_id' ~ '^[0-9a-f]{64}$'
        AND p_receipt->>'version' ~ '^[0-9a-f]{64}$'
        AND p_receipt->>'stage_sha256' ~ '^[0-9a-f]{64}$'
        AND p_receipt->>'source_receipt' ~ '^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$'
        AND p_receipt->>'format' IN ('json','zip','tar','gzip-json')
        AND octet_length(p_receipt::text) <= 4096
        AND p_authority - 'scope' = p_source_authority - 'scope'
        AND stage_scope - ARRAY['target','window_start','window_end','expires_at'] =
            source_scope - ARRAY['target','window_start','window_end','expires_at']
        AND (stage_scope->>'window_start')::timestamptz=(p_receipt->>'window_start')::timestamptz
        AND (stage_scope->>'window_end')::timestamptz=(p_receipt->>'window_end')::timestamptz
        AND expires>clock_timestamp()
        AND expires<=LEAST(clock_timestamp()+interval '1 hour',(source_scope->>'expires_at')::timestamptz)
        AND expires<=(p_receipt->>'window_start')::timestamptz
            + make_interval(secs => (p_source_authority->>'retention_ns')::bigint / 1e9)
        AND stage_target = jsonb_build_object('id',p_receipt->>'stage_id','revision',1,
            'profile_id','brokered:import-native-export','profile_revision',1,
            'operation','import-approved-staged-native-export','purpose',source_scope->'target'->>'purpose',
            'source',p_receipt->>'source','boundary',stage_target->>'boundary',
            'destination','local-staged-export','peer','private-staging-root',
            'credential_binding','local-read-capability','credential_revision',1)
        AND stage_target->>'boundary' ~ '^[0-9a-f]{64}$',false) THEN
        RAISE EXCEPTION 'staging scope unavailable' USING ERRCODE='42501';
    END IF;
    INSERT INTO reach_staged_imports(stage_id,case_id,stager_id,source_id,expires_at,receipt,authority,source_authority)
        VALUES (p_receipt->>'stage_id',p_case,p_actor,p_receipt->>'source',expires,p_receipt,p_authority,p_source_authority);
END
$$;

CREATE FUNCTION reach_import_memberships(p_case uuid,p_actor uuid)
RETURNS SETOF reach_memberships LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT m.case_id,i.stage_id,m.profile_id,m.actor_id,m.revision,m.can_request AND m.actor_id=i.stager_id,m.can_approve,m.operation
    FROM reach_staged_imports i
    JOIN reach_import_sources src ON src.case_id=i.case_id AND src.source_id=i.source_id
    JOIN reach_cases c ON c.case_id=i.case_id
    JOIN reach_targets t ON (t.case_id,t.target_id,t.profile_id)=(src.case_id,src.source_id,src.profile_id)
    JOIN reach_memberships m ON (m.case_id,m.target_id,m.profile_id)=(t.case_id,t.target_id,t.profile_id)
    WHERE i.case_id=p_case AND m.actor_id=p_actor AND (m.can_request AND m.actor_id=i.stager_id OR m.can_approve)
        AND m.operation='import-approved-staged-native-export'
        AND t.authority=i.source_authority
        AND t.authority->'scope'->>'tenant_id'=c.tenant_id
        AND t.authority->'scope'->'policy_revision'=to_jsonb(c.policy_revision)
        AND ARRAY(SELECT jsonb_array_elements_text(i.receipt->'classes')) <@ src.classes
$$;

CREATE FUNCTION reach_resolve_import(p_case uuid,p_actor uuid,p_stage text)
RETURNS jsonb LANGUAGE sql VOLATILE SECURITY DEFINER AS $$
    SELECT i.authority->'scope'
    FROM reach_staged_imports i
    WHERE i.case_id=p_case AND i.stage_id=p_stage AND i.stager_id=p_actor AND i.expires_at>clock_timestamp()
        AND EXISTS (SELECT 1 FROM reach_import_memberships(p_case,p_actor) m WHERE m.target_id=p_stage AND m.can_request)
$$;

CREATE FUNCTION reach_import_is_expired(p_case uuid,p_actor uuid,p_stage text)
RETURNS boolean LANGUAGE sql VOLATILE SECURITY DEFINER AS $$
    SELECT EXISTS (SELECT 1 FROM reach_staged_imports i WHERE i.case_id=p_case AND i.stager_id=p_actor
        AND i.stage_id=p_stage AND i.expires_at<=clock_timestamp())
$$;

CREATE FUNCTION reach_expired_imports(p_ids text[])
RETURNS SETOF text LANGUAGE sql VOLATILE SECURITY DEFINER AS $$
    SELECT i.stage_id FROM reach_staged_imports i
        WHERE i.stage_id=ANY(p_ids) AND i.expires_at<=clock_timestamp()
$$;

CREATE FUNCTION brokered_import_receipt(p_collection uuid,p_job uuid,p_worker text,p_generation integer)
RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    p_case uuid;
    live jsonb;
    staged jsonb;
BEGIN
    SELECT j.case_id INTO p_case FROM jobs j WHERE j.id=p_job AND j.kind='reach.collect';
    live := brokered_live(p_case,p_collection,p_job,p_worker,p_generation);
    SELECT i.receipt INTO staged FROM reach_staged_imports i
        WHERE i.case_id=p_case AND i.stage_id=live->'scope'->'target'->>'id' AND i.expires_at>clock_timestamp()
            AND live->'scope'->'target'->>'profile_id'='brokered:import-native-export'
            AND live->>'requester_id'=i.stager_id::text;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'staging scope unavailable' USING ERRCODE='42501';
    END IF;
    RETURN live || jsonb_build_object('case_id',p_case,'receipt',staged);
END
$$;

-- The audit entry records admission after integrity verification, before
-- granting the HTTP response any bytes. The second lookup rechecks access.
CREATE FUNCTION brokered_read_download(p_case uuid,p_actor uuid,p_evidence uuid,p_admit boolean)
RETURNS TABLE(sha256 text,size_bytes bigint) LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF p_admit THEN
        PERFORM 1 FROM cases WHERE id=p_case FOR UPDATE;
    END IF;
    SELECT ba.sha256,ba.size_bytes INTO sha256,size_bytes
    FROM brokered_objects bo
    JOIN brokered_artifacts ba ON ba.id=bo.artifact_id AND ba.case_id=p_case
    JOIN reach_decisions d ON d.collection_id=bo.collection_id AND d.kind='approved'
    JOIN reach_requests q ON q.id=d.request_id AND q.case_id=ba.case_id
    JOIN reach_cases c ON c.case_id=q.case_id AND c.tenant_id=q.scope->>'tenant_id'
    LEFT JOIN reach_staged_imports i ON i.case_id=q.case_id AND i.stage_id=q.scope->'target'->>'id'
        AND q.scope->'target'->>'profile_id'='brokered:import-native-export'
    JOIN brokered_download_permissions p ON p.case_id=q.case_id AND p.actor_id=p_actor
        AND p.target_id=COALESCE(i.source_id,q.scope->'target'->>'id') AND p.profile_id=q.scope->'target'->>'profile_id'
    JOIN reach_memberships m ON (m.case_id,m.target_id,m.profile_id,m.actor_id)=(p.case_id,p.target_id,p.profile_id,p.actor_id)
    JOIN reach_targets t ON (t.case_id,t.target_id,t.profile_id)=(p.case_id,p.target_id,p.profile_id)
    WHERE bo.id=p_evidence AND NOT ba.restricted
        AND NOT EXISTS (SELECT 1 FROM brokered_artifacts sealed WHERE sealed.case_id=ba.case_id
            AND sealed.sha256=ba.sha256 AND sealed.restricted AND sealed.id<>ba.id)
        AND (m.can_request OR m.can_approve) AND m.operation=q.scope->'target'->>'operation'
        AND t.authority->'scope'->'target'->>'operation'=m.operation
        AND t.authority->'scope'->>'tenant_id'=c.tenant_id
        AND t.authority->'scope'->'policy_revision'=to_jsonb(c.policy_revision)
        AND (i.stage_id IS NULL OR EXISTS (SELECT 1 FROM reach_import_sources src
            WHERE src.case_id=i.case_id AND src.source_id=i.source_id
                AND ARRAY(SELECT jsonb_array_elements_text(i.receipt->'classes')) <@ src.classes))
    FOR SHARE OF p,m,t,c;
    IF NOT FOUND THEN RETURN; END IF;
    IF p_admit THEN
        INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
            VALUES (clock_timestamp(),p_actor::text,'brokered.download','brokered_evidence',p_evidence::text,
                jsonb_build_object('case_id',p_case,'outcome','admitted'));
    END IF;
    RETURN NEXT;
END
$$;


CREATE OR REPLACE FUNCTION reach_current(p_scope jsonb, p_requester uuid, p_approver uuid,
    p_run uuid, p_worker text, p_generation int) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    c uuid := (p_scope->>'case_id')::uuid;
    target text := p_scope->'target'->>'id';
    profile text := p_scope->'target'->>'profile_id';
    requested_operation text := p_scope->'target'->>'operation';
    case_status text;
    registry reach_cases%ROWTYPE;
    registered jsonb;
    staged reach_staged_imports%ROWTYPE;
    membership_target text := target;
    requester jsonb;
    approver jsonb;
BEGIN
    SELECT status INTO case_status FROM cases WHERE id = c FOR UPDATE;
    IF session_user = 'fartex_agents' OR p_run IS NOT NULL THEN
        PERFORM 1 FROM agent_runs r JOIN jobs j ON j.case_id = r.case_id
                AND j.kind = 'agents.investigate' AND j.payload->>'run_id' = r.id::text
            WHERE r.id = p_run AND r.case_id = c AND r.reach_requester_id = p_requester
                AND r.status = 'running' AND r.stop_requested_at IS NULL
                AND j.status = 'running' AND j.locked_by = p_worker AND j.attempts = p_generation
                AND j.locked_at > clock_timestamp() - interval '45 seconds'
            FOR SHARE OF r, j;
        IF NOT FOUND OR p_approver IS NOT NULL THEN
            RAISE EXCEPTION 'active investigator lease required' USING ERRCODE = '42501';
        END IF;
    END IF;

    SELECT * INTO registry FROM reach_cases WHERE case_id = c FOR SHARE;
    IF registry.tenant_id IS DISTINCT FROM (p_scope->>'tenant_id')
        OR registry.policy_revision IS DISTINCT FROM (p_scope->>'policy_revision')::bigint THEN
        RAISE EXCEPTION 'collection case authority mismatch' USING ERRCODE = '42501';
    END IF;

    IF profile='brokered:import-native-export' THEN
        IF session_user='fartex_agents' OR p_run IS NOT NULL THEN
            RAISE EXCEPTION 'operator required' USING ERRCODE='42501';
        END IF;
        SELECT * INTO staged FROM reach_staged_imports i
            WHERE i.case_id=c AND i.stage_id=target AND i.stager_id=p_requester
                AND i.expires_at>clock_timestamp() AND i.authority->'scope'=p_scope
            FOR SHARE;
        IF NOT FOUND OR reach_import_source(c,p_requester,staged.source_id,
            ARRAY(SELECT jsonb_array_elements_text(staged.receipt->'classes')),
            (staged.receipt->>'window_start')::timestamptz,(staged.receipt->>'window_end')::timestamptz,
            (staged.receipt->>'stage_size')::bigint) IS DISTINCT FROM staged.source_authority THEN
            RAISE EXCEPTION 'staging scope unavailable' USING ERRCODE='42501';
        END IF;
        registered := staged.authority;
        membership_target := staged.source_id;
    ELSE
        SELECT authority INTO registered FROM reach_targets
            WHERE case_id = c AND target_id = target AND profile_id = profile FOR SHARE;
    END IF;
    SELECT jsonb_build_object('id', actor_id, 'revision', revision,
            'can_request', can_request, 'can_approve', can_approve) INTO requester
        FROM reach_memberships
        WHERE case_id = c AND target_id = membership_target AND profile_id = profile AND actor_id = p_requester
            AND operation = requested_operation FOR SHARE;
    SELECT jsonb_build_object('id', actor_id, 'revision', revision,
            'can_request', can_request, 'can_approve', can_approve) INTO approver
        FROM reach_memberships
        WHERE case_id = c AND target_id = membership_target AND profile_id = profile AND actor_id = p_approver
            AND operation = requested_operation FOR SHARE;

    IF session_user = 'fartex_agents' AND (requester->>'can_request')::boolean IS DISTINCT FROM true THEN
        RAISE EXCEPTION 'current source delegation required' USING ERRCODE = '42501';
    END IF;

    RETURN jsonb_build_object('now', clock_timestamp(), 'case_open', COALESCE(case_status <> 'closed', false),
        'authority', registered, 'requester', requester, 'approver', approver,
        'authority_digest', encode(sha256(convert_to(registered::text, 'UTF8')), 'hex'));
END
$$;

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
        WHERE case_id=p_case AND id=p_request AND revision=p_revision;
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

CREATE OR REPLACE FUNCTION reach_read_targets(p_case uuid, p_actor uuid)
RETURNS TABLE(tenant_id text, policy_revision bigint, authority jsonb, can_request boolean, can_approve boolean)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT c.tenant_id,c.policy_revision,t.authority,m.can_request,m.can_approve
    FROM reach_read_memberships(p_case,p_actor) m
    JOIN reach_targets t USING (case_id,target_id,profile_id)
    JOIN reach_cases c USING (case_id)
    WHERE m.profile_id<>'brokered:import-native-export'
    ORDER BY m.target_id,m.profile_id
    LIMIT 100
$$;

CREATE OR REPLACE FUNCTION reach_propose(p_id uuid, p_scope jsonb, p_actor uuid, p_run uuid,
    p_worker text, p_generation int, p_reason text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    authority jsonb := reach_current(p_scope, p_actor, NULL, p_run, p_worker, p_generation);
BEGIN
    PERFORM reach_require_scope(p_scope, authority);
    -- reach_current locks the case, serializing proposed use of this staged ID.
    IF p_scope->'target'->>'profile_id'='brokered:import-native-export' AND EXISTS (
        SELECT 1 FROM reach_requests q WHERE q.case_id=(p_scope->>'case_id')::uuid
            AND q.scope->'target'->>'profile_id'='brokered:import-native-export'
            AND q.scope->'target'->>'id'=p_scope->'target'->>'id') THEN
        RAISE EXCEPTION 'staged import already proposed' USING ERRCODE='42501';
    END IF;
    INSERT INTO reach_requests (id,case_id,requester_id,run_id,requester_revision,authority_record,authority_digest,source_owner,scope,expires_at,reason,at)
        VALUES (p_id,(p_scope->>'case_id')::uuid,p_actor,p_run,
            (authority->'requester'->>'revision')::bigint,authority->'authority'->>'record',
            authority->>'authority_digest',authority->'authority'->>'owner',
            p_scope,(p_scope->>'expires_at')::timestamptz,p_reason,clock_timestamp());
END
$$;

CREATE OR REPLACE FUNCTION reach_read_agent_targets(p_run uuid, p_actor uuid, p_worker text, p_generation integer,
    p_target text, p_profile text)
RETURNS TABLE(tenant_id text, policy_revision bigint, authority jsonb, can_request boolean, can_approve boolean)
LANGUAGE sql VOLATILE SECURITY DEFINER AS $$
    SELECT c.tenant_id,c.policy_revision,
        CASE WHEN p_target IS NOT NULL THEN t.authority
            ELSE jsonb_build_object('scope',jsonb_build_object('target',jsonb_build_object('id',m.target_id,'profile_id',m.profile_id,
                'revision',t.authority->'scope'->'target'->'revision','profile_revision',t.authority->'scope'->'target'->'profile_revision',
                'credential_revision',t.authority->'scope'->'target'->'credential_revision'))) END,
        true,false
    FROM reach_agent_lease(p_run,p_actor,p_worker,p_generation) live
    JOIN cases k ON k.id=live.case_id AND k.status<>'closed'
    JOIN reach_cases c ON c.case_id=live.case_id
    CROSS JOIN LATERAL reach_read_memberships(live.case_id,live.actor_id) m
    JOIN reach_targets t ON t.case_id=m.case_id AND t.target_id=m.target_id AND t.profile_id=m.profile_id
    WHERE p_actor IS NOT NULL AND m.can_request AND c.policy_revision=1 AND m.profile_id<>'brokered:import-native-export'
        AND t.authority->'identity_verified'='true'::jsonb
        AND (t.authority->'scope'->>'expires_at')::timestamptz>clock_timestamp()
        AND m.target_id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$'
        AND m.profile_id ~ '^brokered:[a-z0-9][a-z0-9_-]{0,63}$'
        AND (p_target IS NULL OR (m.target_id=p_target AND m.profile_id=p_profile))
    ORDER BY m.target_id,m.profile_id
    LIMIT 100
$$;

CREATE OR REPLACE FUNCTION reach_read_requests(p_case uuid, p_actor uuid, p_request uuid, p_collection uuid)
RETURNS TABLE(id uuid,revision bigint,scope jsonb,requester_id uuid,run_id uuid,reason text,source_owner text,at timestamptz,
    state text,collection_id uuid,job_status text,outcome_status text,coverage jsonb,evidence jsonb,
    can_request boolean, can_approve boolean)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT q.id,q.revision,(q.scope - 'target'::text) || jsonb_build_object('target',
        (q.scope->'target') - ARRAY['destination','peer','credential_binding','credential_revision']::text[]),
        q.requester_id,q.run_id,q.reason,q.source_owner,q.at,COALESCE(stopped.kind,d.kind,'pending'),d.collection_id,
        CASE WHEN j.status IN ('queued','running','done','failed') THEN j.status ELSE '' END,
        COALESCE(o.status,''),
        CASE WHEN projection.coverage->>'state' IN ('unknown','partial','verified') THEN jsonb_build_object(
            'state',projection.coverage->>'state','window_start',projection.coverage->'window_start',
            'window_end',projection.coverage->'window_end','gaps',projection.coverage->'gaps') END,
        COALESCE((SELECT jsonb_agg(receipts ORDER BY receipts.id) FROM (
            SELECT bo.id,ba.size_bytes FROM brokered_objects bo JOIN brokered_artifacts ba ON ba.id=bo.artifact_id
            WHERE bo.collection_id=d.collection_id AND ba.case_id=q.case_id AND NOT ba.restricted
            ORDER BY bo.id LIMIT 100) receipts),'[]'::jsonb),m.can_request,m.can_approve
    FROM reach_requests q
    JOIN reach_cases c ON c.case_id=q.case_id AND c.tenant_id=q.scope->>'tenant_id'
    JOIN (SELECT * FROM reach_read_memberships(p_case,p_actor)
          UNION ALL SELECT * FROM reach_import_memberships(p_case,p_actor)) m ON m.case_id=q.case_id
        AND m.target_id=q.scope->'target'->>'id' AND m.profile_id=q.scope->'target'->>'profile_id'
        AND m.operation=q.scope->'target'->>'operation'
    LEFT JOIN reach_decisions d ON d.request_id=q.id AND d.kind IN ('approved','denied')
    LEFT JOIN reach_decisions stopped ON stopped.request_id=q.id AND stopped.kind='revoked'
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

CREATE OR REPLACE FUNCTION reach_case_access(p_case uuid,p_actor uuid)
RETURNS TABLE(registered boolean,fingerprint text) LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT EXISTS (SELECT 1 FROM reach_cases WHERE case_id=p_case),
        COALESCE(encode(sha256(convert_to((SELECT jsonb_agg(jsonb_build_array(m,t.authority,src.classes)
            ORDER BY m.target_id,m.profile_id)::text
            FROM reach_read_memberships(p_case,p_actor) m JOIN reach_targets t USING (case_id,target_id,profile_id)
            LEFT JOIN reach_import_sources src ON (src.case_id,src.source_id,src.profile_id)=(m.case_id,m.target_id,m.profile_id))
            || (SELECT to_jsonb(c)::text FROM reach_cases c WHERE case_id=p_case),'UTF8')),'hex'),'')
$$;

DO $paths$
DECLARE s text := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace AND proname IN
        ('reach_import_source','reach_register_import','reach_import_memberships','reach_resolve_import',
         'reach_import_is_expired','reach_expired_imports','brokered_import_receipt','brokered_read_download',
         'reach_current','reach_propose','reach_record_decision','reach_read_targets','reach_read_agent_targets',
         'reach_read_requests','reach_case_access')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

GRANT EXECUTE ON FUNCTION reach_import_source(uuid,uuid,text,text[],timestamptz,timestamptz,bigint),
    reach_register_import(uuid,uuid,jsonb,jsonb,jsonb),reach_resolve_import(uuid,uuid,text),
    reach_import_is_expired(uuid,uuid,text),reach_expired_imports(text[]),brokered_read_download(uuid,uuid,uuid,boolean) TO fartex_api;
GRANT EXECUTE ON FUNCTION brokered_import_receipt(uuid,uuid,text,integer) TO fartex_connectors;

