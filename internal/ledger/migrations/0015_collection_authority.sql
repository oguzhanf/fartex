-- M2 collection authority. Registration and delegation are owner-managed.
-- The request and its decisions are immutable. An approved decision is the
-- grant and gives one brokered collection its identity and exclusive job.
CREATE TABLE reach_cases (
    case_id uuid PRIMARY KEY REFERENCES cases(id),
    tenant_id text NOT NULL CHECK (tenant_id <> ''),
    policy_revision bigint NOT NULL CHECK (policy_revision > 0)
);

CREATE TABLE reach_targets (
    case_id uuid NOT NULL REFERENCES reach_cases(case_id),
    target_id text NOT NULL CHECK (target_id <> ''),
    profile_id text NOT NULL CHECK (profile_id LIKE 'brokered:_%'),
    authority jsonb NOT NULL CHECK (jsonb_typeof(authority) = 'object'),
    enrolled_endpoint_id uuid REFERENCES endpoints(id),
    PRIMARY KEY (case_id, target_id, profile_id)
);
CREATE INDEX reach_enrolled_fence ON reach_targets (enrolled_endpoint_id) WHERE enrolled_endpoint_id IS NOT NULL;

CREATE TABLE reach_memberships (
    case_id uuid NOT NULL,
    target_id text NOT NULL,
    profile_id text NOT NULL,
    actor_id uuid NOT NULL REFERENCES operators(id),
    revision bigint NOT NULL CHECK (revision > 0),
    can_request boolean NOT NULL,
    can_approve boolean NOT NULL,
    operation text NOT NULL CHECK (operation <> ''),
    PRIMARY KEY (case_id, target_id, profile_id, actor_id),
    FOREIGN KEY (case_id, target_id, profile_id) REFERENCES reach_targets(case_id, target_id, profile_id)
);

CREATE TABLE reach_requests (
    id uuid PRIMARY KEY,
    case_id uuid NOT NULL REFERENCES reach_cases(case_id),
    requester_id uuid NOT NULL REFERENCES operators(id),
    run_id uuid REFERENCES agent_runs(id),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    requester_revision bigint NOT NULL CHECK (requester_revision > 0),
    authority_record text NOT NULL CHECK (authority_record <> ''),
    authority_digest text NOT NULL CHECK (length(authority_digest) = 64),
    source_owner text NOT NULL CHECK (source_owner <> ''),
    scope jsonb NOT NULL,
    expires_at timestamptz NOT NULL,
    reason text NOT NULL DEFAULT '' CHECK (length(reason) <= 1000),
    at timestamptz NOT NULL
);

CREATE TABLE reach_decisions (
    id uuid PRIMARY KEY,
    request_id uuid NOT NULL REFERENCES reach_requests(id),
    kind text NOT NULL CHECK (kind IN ('approved', 'denied', 'revoked')),
    actor_id uuid NOT NULL REFERENCES operators(id),
    approver_revision bigint CHECK (approver_revision > 0),
    at timestamptz NOT NULL,
    collection_id uuid UNIQUE,
    job_id uuid UNIQUE REFERENCES jobs(id) DEFERRABLE INITIALLY DEFERRED,
    binding bytea,
    CHECK (
        (kind = 'approved' AND collection_id IS NOT NULL AND job_id IS NOT NULL
         AND approver_revision IS NOT NULL AND binding IS NOT NULL AND length(binding) = 32)
        OR (kind <> 'approved' AND collection_id IS NULL AND job_id IS NULL
            AND approver_revision IS NULL AND binding IS NULL)
    )
);
CREATE UNIQUE INDEX reach_one_initial_decision ON reach_decisions (request_id) WHERE kind IN ('approved', 'denied');
CREATE UNIQUE INDEX reach_one_revocation ON reach_decisions (request_id) WHERE kind = 'revoked';

CREATE FUNCTION reach_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'collection authority records are immutable' USING ERRCODE = '42501';
END
$$;

CREATE TRIGGER reach_requests_immutable BEFORE UPDATE OR DELETE ON reach_requests
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER reach_decisions_immutable BEFORE UPDATE OR DELETE ON reach_decisions
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();

-- Existing runs used the operator's display name. Bind new runs to the stable
-- principal at creation. A pre-upgrade run can finish without proposing reach.
ALTER TABLE agent_runs ADD COLUMN reach_requester_id uuid REFERENCES operators(id);

CREATE FUNCTION reach_bind_run_requester() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    SELECT id INTO NEW.reach_requester_id FROM operators WHERE name=NEW.requested_by;
    RETURN NEW;
END
$$;

CREATE TRIGGER reach_run_requester BEFORE INSERT ON agent_runs
    FOR EACH ROW EXECUTE FUNCTION reach_bind_run_requester();

-- The same lease that owns an active investigator run must own its proposal.
-- The role has no direct write access even to the pending request table.
CREATE FUNCTION reach_current(p_scope jsonb, p_requester uuid, p_approver uuid,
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

    SELECT authority INTO registered FROM reach_targets
        WHERE case_id = c AND target_id = target AND profile_id = profile FOR SHARE;
    SELECT jsonb_build_object('id', actor_id, 'revision', revision,
            'can_request', can_request, 'can_approve', can_approve) INTO requester
        FROM reach_memberships
        WHERE case_id = c AND target_id = target AND profile_id = profile AND actor_id = p_requester
            AND operation = requested_operation FOR SHARE;
    SELECT jsonb_build_object('id', actor_id, 'revision', revision,
            'can_request', can_request, 'can_approve', can_approve) INTO approver
        FROM reach_memberships
        WHERE case_id = c AND target_id = target AND profile_id = profile AND actor_id = p_approver
            AND operation = requested_operation FOR SHARE;

    IF session_user = 'fartex_agents' AND (requester->>'can_request')::boolean IS DISTINCT FROM true THEN
        RAISE EXCEPTION 'current source delegation required' USING ERRCODE = '42501';
    END IF;

    RETURN jsonb_build_object('now', clock_timestamp(), 'case_open', COALESCE(case_status <> 'closed', false),
        'authority', registered, 'requester', requester, 'approver', approver,
        'authority_digest', encode(sha256(convert_to(registered::text, 'UTF8')), 'hex'));
END
$$;

-- Validate the database-level scope and delegation invariants before accepting
-- an insert, including calls made directly by a runtime login.
CREATE FUNCTION reach_require_scope(p_scope jsonb, p_current jsonb) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    ceiling jsonb := p_current->'authority'->'scope';
    budget text;
BEGIN
    IF (p_current->>'case_open')::boolean IS DISTINCT FROM true
        OR (p_current->'requester'->>'can_request')::boolean IS DISTINCT FROM true
        OR (p_current->'authority'->>'identity_verified')::boolean IS DISTINCT FROM true
        OR ceiling IS NULL
        OR NOT COALESCE(
            p_scope->'target' = ceiling->'target'
            AND p_scope->>'tenant_id' = ceiling->>'tenant_id'
            AND p_scope->>'case_id' = ceiling->>'case_id'
            AND p_scope->>'policy_revision' = ceiling->>'policy_revision'
            AND (p_scope->>'window_start')::timestamptz >= (ceiling->>'window_start')::timestamptz
            AND (p_scope->>'window_start')::timestamptz >= clock_timestamp()
                - make_interval(secs => (p_current->'authority'->>'retention_ns')::bigint / 1e9)
            AND (p_scope->>'window_end')::timestamptz <= (ceiling->>'window_end')::timestamptz
            AND (p_scope->>'window_end')::timestamptz > (p_scope->>'window_start')::timestamptz
            AND (p_scope->>'expires_at')::timestamptz >= (p_scope->>'window_end')::timestamptz
            AND (p_scope->>'expires_at')::timestamptz <= (ceiling->>'expires_at')::timestamptz
            AND (p_scope->>'expires_at')::timestamptz > clock_timestamp(), false) THEN
        RAISE EXCEPTION 'collection scope is outside current authority' USING ERRCODE = '42501';
    END IF;

    FOREACH budget IN ARRAY ARRAY['requests', 'pages', 'objects', 'bytes', 'deadline_ns', 'concurrent'] LOOP
        IF NOT COALESCE((p_scope->'limits'->>budget)::bigint BETWEEN 1 AND (ceiling->'limits'->>budget)::bigint, false) THEN
            RAISE EXCEPTION 'collection budget is outside current authority' USING ERRCODE = '42501';
        END IF;
    END LOOP;
END
$$;

CREATE FUNCTION reach_propose(p_id uuid, p_scope jsonb, p_actor uuid, p_run uuid,
    p_worker text, p_generation int, p_reason text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    authority jsonb := reach_current(p_scope, p_actor, NULL, p_run, p_worker, p_generation);
BEGIN
    PERFORM reach_require_scope(p_scope, authority);
    INSERT INTO reach_requests (id,case_id,requester_id,run_id,requester_revision,authority_record,authority_digest,source_owner,scope,expires_at,reason,at)
        VALUES (p_id,(p_scope->>'case_id')::uuid,p_actor,p_run,
            (authority->'requester'->>'revision')::bigint,authority->'authority'->>'record',
            authority->>'authority_digest',authority->'authority'->>'owner',
            p_scope,(p_scope->>'expires_at')::timestamptz,p_reason,clock_timestamp());
END
$$;

-- The login must call this transaction path for decisions. The approval MAC
-- is made outside PostgreSQL. Credential users must verify it before use.
CREATE FUNCTION reach_record_decision(p_case uuid, p_request uuid, p_revision bigint, p_actor uuid, p_kind text,
    p_collection uuid, p_job uuid, p_binding bytea) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    preview reach_requests%ROWTYPE;
    authority jsonb;
    at_time timestamptz;
    receipt jsonb := jsonb_build_object('request_id', p_request, 'collection_id', p_collection);
BEGIN
    PERFORM 1 FROM cases WHERE id=p_case FOR UPDATE;
    SELECT * INTO preview FROM reach_requests
        WHERE case_id=p_case AND id=p_request AND revision=p_revision;
    IF NOT FOUND OR (p_kind = 'approved' AND p_actor = preview.requester_id) THEN
        RAISE EXCEPTION 'decision does not match the case preview' USING ERRCODE = '42501';
    END IF;
    PERFORM 1 FROM reach_memberships WHERE case_id=p_case AND target_id=preview.scope->'target'->>'id'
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

CREATE FUNCTION reach_protect_job() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user <> pg_get_userbyid((SELECT relowner FROM pg_class WHERE oid=TG_RELID))
        AND ((TG_OP <> 'INSERT' AND OLD.kind = 'reach.collect')
            OR (TG_OP <> 'DELETE' AND NEW.kind = 'reach.collect')) THEN
        RAISE EXCEPTION 'brokered jobs require the collection authority path' USING ERRCODE = '42501';
    END IF;
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER reach_protected_job BEFORE INSERT OR UPDATE OR DELETE ON jobs
    FOR EACH ROW EXECUTE FUNCTION reach_protect_job();

CREATE FUNCTION reach_protect_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user <> pg_get_userbyid((SELECT relowner FROM pg_class WHERE oid=TG_RELID))
        AND COALESCE(to_jsonb(NEW)->>'type',to_jsonb(NEW)->>'action') LIKE 'reach.%' THEN
        RAISE EXCEPTION 'collection authority receipts require the decision path' USING ERRCODE = '42501';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER reach_case_receipt BEFORE INSERT ON case_events FOR EACH ROW EXECUTE FUNCTION reach_protect_receipt();
CREATE TRIGGER reach_audit_receipt BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION reach_protect_receipt();

CREATE FUNCTION reach_legacy_fence() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF TG_TABLE_NAME = 'collections' THEN
        IF NEW.profile LIKE 'brokered:%' THEN
            RAISE EXCEPTION 'brokered profiles require collection authority' USING ERRCODE = '42501';
        END IF;
        IF NEW.status IN ('queued','waiting_endpoint','running','transferring') THEN
            PERFORM pg_advisory_xact_lock(hashtextextended('reach endpoint:' || NEW.endpoint_id::text, 0));
            IF EXISTS (SELECT 1 FROM reach_targets WHERE enrolled_endpoint_id=NEW.endpoint_id) THEN
                RAISE EXCEPTION 'enrolled endpoint requires collection authority' USING ERRCODE = '42501';
            END IF;
        END IF;
    ELSIF NEW.enrolled_endpoint_id IS NOT NULL THEN
        PERFORM pg_advisory_xact_lock(hashtextextended('reach endpoint:' || NEW.enrolled_endpoint_id::text, 0));
        IF EXISTS (SELECT 1 FROM collections WHERE endpoint_id=NEW.enrolled_endpoint_id
            AND status IN ('queued','waiting_endpoint','running','transferring')) THEN
            RAISE EXCEPTION 'stop active enrolled work before fencing an endpoint' USING ERRCODE = '42501';
        END IF;
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER reach_legacy_collection BEFORE INSERT OR UPDATE OF endpoint_id,profile,status ON collections
    FOR EACH ROW EXECUTE FUNCTION reach_legacy_fence();
CREATE TRIGGER reach_legacy_registration BEFORE INSERT OR UPDATE OF enrolled_endpoint_id ON reach_targets
    FOR EACH ROW EXECUTE FUNCTION reach_legacy_fence();

-- Pin function lookup to this ledger schema, even when the caller supplies a
-- different search path. No new runtime login is provisioned in this task.
DO $$
DECLARE
    signature regprocedure;
    ledger_schema name := current_schema();
BEGIN
    FOR signature IN SELECT oid FROM pg_proc
        WHERE pronamespace=ledger_schema::regnamespace AND proname LIKE 'reach\_%'
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',signature,ledger_schema);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',signature);
    END LOOP;
END
$$;

GRANT EXECUTE ON FUNCTION reach_current(jsonb,uuid,uuid,uuid,text,int),
    reach_propose(uuid,jsonb,uuid,uuid,text,int,text) TO fartex_api, fartex_agents;
GRANT EXECUTE ON FUNCTION reach_record_decision(uuid,uuid,bigint,uuid,text,uuid,uuid,bytea) TO fartex_api;
GRANT SELECT ON reach_requests, reach_decisions TO fartex_api;
