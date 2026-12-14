-- Bind each one-time Kit sign-in link to a stable operator. Existing links
-- belonged to the bootstrap operator, including links issued before first use.
ALTER TABLE operators
    ADD COLUMN investigator boolean NOT NULL DEFAULT true,
    ADD COLUMN approver boolean NOT NULL DEFAULT true,
    ADD COLUMN reach_admin boolean NOT NULL DEFAULT false,
    ADD COLUMN disabled_at timestamptz,
    ADD CONSTRAINT operators_collection_role CHECK (investigator OR approver);

INSERT INTO operators (id, name)
    SELECT gen_random_uuid(), 'operator' WHERE EXISTS (SELECT FROM login_links)
    ON CONFLICT (name) DO NOTHING;
UPDATE operators SET reach_admin=true WHERE name='operator';

ALTER TABLE login_links ADD COLUMN operator_id uuid REFERENCES operators(id);
UPDATE login_links SET operator_id=(SELECT id FROM operators WHERE name='operator');
ALTER TABLE login_links ALTER COLUMN operator_id SET NOT NULL;
CREATE INDEX login_links_operator ON login_links (operator_id);

CREATE FUNCTION kit_issue_operator_link(p_operator uuid, p_hash bytea, p_at timestamptz, p_expires timestamptz)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE recipient uuid;
BEGIN
    IF p_operator IS NULL THEN
        IF NOT EXISTS (SELECT FROM operators WHERE name='operator') THEN
            INSERT INTO operators(id,name,created_at,reach_admin)
                VALUES (gen_random_uuid(),'operator',p_at,true) ON CONFLICT (name) DO NOTHING;
        END IF;
        SELECT id INTO recipient FROM operators WHERE name='operator' AND disabled_at IS NULL FOR NO KEY UPDATE;
    ELSE
        SELECT id INTO recipient FROM operators WHERE id=p_operator AND disabled_at IS NULL FOR NO KEY UPDATE;
    END IF;
    IF NOT FOUND THEN RETURN false; END IF;
    INSERT INTO login_links(token_hash,created_at,expires_at,operator_id) VALUES (p_hash,p_at,p_expires,recipient);
    INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
        VALUES (p_at,'system','login_link.created','login_link',gen_random_uuid()::text,
                jsonb_build_object('operator_id',recipient,'expires_at',p_expires));
    RETURN true;
END
$$;

CREATE FUNCTION kit_add_operator(p_id uuid, p_name text, p_investigator boolean, p_approver boolean, p_admin boolean,
                                 p_hash bytea, p_at timestamptz, p_expires timestamptz)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF p_name='operator' OR p_name !~ '^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$' THEN
        RAISE EXCEPTION 'invalid Kit operator name' USING ERRCODE='22023';
    END IF;
    INSERT INTO operators(id,name,created_at,investigator,approver,reach_admin)
        VALUES (p_id,p_name,p_at,p_investigator,p_approver,p_admin) ON CONFLICT (name) DO NOTHING;
    IF NOT FOUND THEN RETURN false; END IF;
    PERFORM kit_issue_operator_link(p_id,p_hash,p_at,p_expires);
    INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
        VALUES (p_at,'system','operator.added','operator',p_id::text,
                jsonb_build_object('investigator',p_investigator,'approver',p_approver,'admin',p_admin));
    RETURN true;
END
$$;

CREATE FUNCTION kit_redeem_operator_link(p_link bytea, p_token bytea, p_session uuid, p_at timestamptz, p_expires timestamptz)
RETURNS TABLE (operator_id uuid, name text, investigator boolean, approver boolean, reach_admin boolean)
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE recipient operators%ROWTYPE;
BEGIN
    -- Take the operator lock before consuming the link, in the same order
    -- as disable. A disabled operator cannot acquire a new session.
    SELECT o.* INTO recipient FROM operators o JOIN login_links l ON l.operator_id=o.id
        WHERE l.token_hash=p_link AND o.disabled_at IS NULL FOR NO KEY UPDATE OF o;
    IF NOT FOUND THEN RETURN; END IF;
    UPDATE login_links SET used_at=p_at
        WHERE token_hash=p_link AND used_at IS NULL AND expires_at>p_at;
    IF NOT FOUND THEN RETURN; END IF;
    INSERT INTO sessions(id,operator_id,token_hash,created_at,expires_at)
        VALUES (p_session,recipient.id,p_token,p_at,p_expires);
    INSERT INTO audit_log(at,actor,action,object_type,object_id)
        VALUES (p_at,recipient.name,'session.login','session',p_session::text);
    RETURN QUERY SELECT recipient.id,recipient.name,recipient.investigator,recipient.approver,recipient.reach_admin;
END
$$;

CREATE FUNCTION kit_disable_operator(p_id uuid, p_at timestamptz)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    UPDATE operators SET disabled_at=p_at WHERE id=p_id AND disabled_at IS NULL;
    IF NOT FOUND THEN RETURN EXISTS (SELECT FROM operators WHERE id=p_id); END IF;
    DELETE FROM login_links WHERE operator_id=p_id;
    UPDATE sessions SET revoked_at=p_at WHERE operator_id=p_id AND revoked_at IS NULL;
    -- Decision paths lock the case before looking up its memberships. Match
    -- that order before the membership deletions and case event inserts.
    PERFORM 1 FROM cases c WHERE EXISTS (SELECT FROM reach_memberships m WHERE m.case_id=c.id AND m.actor_id=p_id)
        ORDER BY c.id FOR KEY SHARE OF c;
    WITH removed AS (
        DELETE FROM reach_memberships WHERE actor_id=p_id
        RETURNING case_id,target_id,profile_id,actor_id,revision
    ), receipts AS (
        INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
        SELECT p_at,'system','reach.membership_removed','operator',actor_id::text,to_jsonb(removed) FROM removed
        RETURNING detail
    )
    INSERT INTO case_events(case_id,at,type,payload)
        SELECT (detail->>'case_id')::uuid,p_at,'reach.membership_removed',detail FROM receipts;
    INSERT INTO audit_log(at,actor,action,object_type,object_id)
        VALUES (p_at,'system','operator.disabled','operator',p_id::text);
    RETURN true;
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace AND proname IN
        ('kit_issue_operator_link','kit_add_operator','kit_redeem_operator_link','kit_disable_operator')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

REVOKE INSERT, UPDATE (name) ON operators FROM fartex_api;
REVOKE INSERT, UPDATE ON login_links FROM fartex_api;
REVOKE INSERT ON sessions FROM fartex_api;
GRANT EXECUTE ON FUNCTION kit_issue_operator_link(uuid,bytea,timestamptz,timestamptz),
    kit_add_operator(uuid,text,boolean,boolean,boolean,bytea,timestamptz,timestamptz),
    kit_redeem_operator_link(bytea,bytea,uuid,timestamptz,timestamptz),
    kit_disable_operator(uuid,timestamptz) TO fartex_api;


-- The Kit registry can be written only through human-admin operations.
CREATE FUNCTION reach_require_registry_admin(p_actor uuid) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    PERFORM 1 FROM operators WHERE id=p_actor AND reach_admin AND disabled_at IS NULL
        FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'a current collection administrator is required' USING ERRCODE='FX001';
    END IF;
END
$$;

CREATE FUNCTION reach_log_registry_change(p_case uuid, p_actor uuid, p_action text,
    p_object_type text, p_object_id text, p_detail jsonb) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    at_time timestamptz := clock_timestamp();
    detail jsonb := p_detail || jsonb_build_object('case_id',p_case,'actor_id',p_actor);
BEGIN
    INSERT INTO case_events (case_id,at,type,payload) VALUES (p_case,at_time,p_action,detail);
    INSERT INTO audit_log (at,actor,action,object_type,object_id,detail)
        VALUES (at_time,p_actor::text,p_action,p_object_type,p_object_id,detail);
END
$$;

CREATE FUNCTION reach_register_case(p_case uuid, p_actor uuid) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    case_status text;
BEGIN
    PERFORM reach_require_registry_admin(p_actor);
    SELECT status INTO case_status FROM cases WHERE id=p_case FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'case not found' USING ERRCODE='P0002';
    END IF;
    IF case_status='closed' THEN
        RAISE EXCEPTION 'collection requires an open case' USING ERRCODE='FX007';
    END IF;

    INSERT INTO reach_cases (case_id,tenant_id,policy_revision) VALUES (p_case,'kit',1);
    PERFORM reach_log_registry_change(p_case,p_actor,'reach.case_registered','reach_case',p_case::text,
        jsonb_build_object('tenant_id','kit','policy_revision',1));
END
$$;

CREATE FUNCTION reach_register_target(p_case uuid, p_actor uuid, p_authority jsonb,
    p_endpoint uuid) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    case_status text;
    registration reach_cases%ROWTYPE;
    scope jsonb := p_authority->'scope';
    target jsonb := scope->'target';
    field text;
    value jsonb;
    window_start timestamptz;
    window_end timestamptz;
    expires_at timestamptz;
BEGIN
    PERFORM reach_require_registry_admin(p_actor);
    -- Serialize collection decisions and case status changes while allowing
    -- legacy collection inserts to check their case foreign key.
    SELECT status INTO case_status FROM cases WHERE id=p_case FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'case not found' USING ERRCODE='P0002';
    END IF;
    IF case_status='closed' THEN
        RAISE EXCEPTION 'collection requires an open case' USING ERRCODE='FX007';
    END IF;
    SELECT * INTO registration FROM reach_cases WHERE case_id=p_case FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'register the case for collection first' USING ERRCODE='FX002';
    END IF;

    IF jsonb_typeof(p_authority) IS DISTINCT FROM 'object'
        OR jsonb_typeof(scope) IS DISTINCT FROM 'object'
        OR jsonb_typeof(target) IS DISTINCT FROM 'object'
        OR jsonb_typeof(scope->'limits') IS DISTINCT FROM 'object' THEN
        RAISE EXCEPTION 'collection authority requires a scope, target and limits' USING ERRCODE='FX003';
    END IF;
    IF p_authority->'identity_verified' IS DISTINCT FROM 'true'::jsonb
        OR (p_authority - ARRAY['scope','owner','record','identity_verified','retention_ns','expected_coverage']) <> '{}'::jsonb
        OR (scope - ARRAY['case_id','tenant_id','policy_revision','target','window_start','window_end','expires_at','limits']) <> '{}'::jsonb
        OR (target - ARRAY['id','revision','profile_id','profile_revision','operation','purpose','destination','peer',
            'source','boundary','credential_binding','credential_revision']) <> '{}'::jsonb
        OR COALESCE(NULLIF(scope->>'case_id',''),p_case::text) <> p_case::text
        OR COALESCE(NULLIF(scope->>'tenant_id',''),registration.tenant_id) <> registration.tenant_id
        OR COALESCE(NULLIF(scope->'policy_revision','0'::jsonb),to_jsonb(registration.policy_revision)) <> to_jsonb(registration.policy_revision)
        OR NOT COALESCE(target->>'id' ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$'
            AND target->>'profile_id' ~ '^brokered:[a-z0-9][a-z0-9_-]{0,63}$'
            AND target->>'profile_id' <> 'brokered:import-native-export',false) THEN
        RAISE EXCEPTION 'invalid collection authority or target identity' USING ERRCODE='FX003';
    END IF;

    FOREACH value IN ARRAY ARRAY[p_authority->'owner',p_authority->'record',p_authority->'expected_coverage',
        target->'id',target->'profile_id',target->'operation',target->'purpose',target->'destination',
        target->'peer',target->'source',target->'boundary',target->'credential_binding'] LOOP
        IF jsonb_typeof(value) IS DISTINCT FROM 'string'
            OR octet_length(value#>>'{}') NOT BETWEEN 1 AND 1024
            OR (value#>>'{}') ~ '^[[:space:]]|[[:space:]]$' THEN
            RAISE EXCEPTION 'missing or invalid collection authority text' USING ERRCODE='FX003';
        END IF;
    END LOOP;

    IF ((scope->'limits') - ARRAY['requests','pages','objects','bytes','deadline_ns','concurrent']) <> '{}'::jsonb THEN
        RAISE EXCEPTION 'invalid collection authority limits' USING ERRCODE='FX003';
    END IF;
    FOREACH value IN ARRAY ARRAY[target->'revision',target->'profile_revision',target->'credential_revision',p_authority->'retention_ns',
        scope->'limits'->'requests',scope->'limits'->'pages',scope->'limits'->'objects',scope->'limits'->'bytes',
        scope->'limits'->'deadline_ns',scope->'limits'->'concurrent'] LOOP
        IF (CASE WHEN jsonb_typeof(value)='number' THEN (value#>>'{}') !~ '^[1-9][0-9]{0,18}$'
            OR (value#>>'{}')::numeric > 9223372036854775807 ELSE true END) THEN
            RAISE EXCEPTION 'collection authority requires positive revisions, retention and limits' USING ERRCODE='FX003';
        END IF;
    END LOOP;

    FOREACH field IN ARRAY ARRAY['window_start','window_end','expires_at'] LOOP
        IF NOT COALESCE(scope->>field ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,6})?Z$',false) THEN
            RAISE EXCEPTION 'collection authority times require UTC and microsecond precision' USING ERRCODE='FX003';
        END IF;
    END LOOP;
    BEGIN
        window_start := (scope->>'window_start')::timestamptz;
        window_end := (scope->>'window_end')::timestamptz;
        expires_at := (scope->>'expires_at')::timestamptz;
    EXCEPTION WHEN invalid_datetime_format OR datetime_field_overflow THEN
        RAISE EXCEPTION 'invalid collection authority times' USING ERRCODE='FX003';
    END;
    IF window_start >= window_end OR window_end > expires_at THEN
        RAISE EXCEPTION 'invalid collection authority window' USING ERRCODE='FX003';
    END IF;
    IF expires_at <= clock_timestamp() THEN
        RAISE EXCEPTION 'collection target authority has expired' USING ERRCODE='FX008';
    END IF;

    scope := scope || jsonb_build_object('case_id',p_case,'tenant_id',registration.tenant_id,
        'policy_revision',registration.policy_revision);
    IF p_endpoint IS NOT NULL THEN
        PERFORM 1 FROM endpoints WHERE id=p_endpoint FOR KEY SHARE;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'enrolled endpoint not found' USING ERRCODE='P0002';
        END IF;
    END IF;
    INSERT INTO reach_targets (case_id,target_id,profile_id,authority,enrolled_endpoint_id)
        VALUES (p_case,target->>'id',target->>'profile_id',p_authority || jsonb_build_object('scope',scope),p_endpoint);
    PERFORM reach_log_registry_change(p_case,p_actor,'reach.target_registered','reach_target',target->>'id',
        jsonb_build_object('target_id',target->>'id','profile_id',target->>'profile_id','operation',target->>'operation',
            'target_revision',target->'revision','profile_revision',target->'profile_revision','enrolled_endpoint_id',p_endpoint));
END
$$;

CREATE FUNCTION reach_grant_membership(p_case uuid, p_actor uuid, p_operator uuid,
    p_target text, p_profile text, p_right text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    case_status text;
    recipient operators%ROWTYPE;
    target_authority jsonb;
    target_operation text;
    new_revision bigint;
BEGIN
    -- Both grant and disable lock operator rows before changing membership.
    PERFORM 1 FROM operators WHERE id IN (p_actor,p_operator) ORDER BY id FOR NO KEY UPDATE;
    PERFORM reach_require_registry_admin(p_actor);
    IF p_right IS NULL OR p_right NOT IN ('request','approve') THEN
        RAISE EXCEPTION 'collection membership right must be request or approve' USING ERRCODE='22023';
    END IF;
    SELECT * INTO recipient FROM operators WHERE id=p_operator;
    IF NOT FOUND OR recipient.disabled_at IS NOT NULL
        OR (p_right='request' AND NOT recipient.investigator)
        OR (p_right='approve' AND NOT recipient.approver) THEN
        RAISE EXCEPTION 'a current operator with the requested role is required' USING ERRCODE='FX005';
    END IF;
    SELECT status INTO case_status FROM cases WHERE id=p_case FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'case not found' USING ERRCODE='P0002';
    END IF;
    IF case_status='closed' THEN
        RAISE EXCEPTION 'collection requires an open case' USING ERRCODE='FX007';
    END IF;
    PERFORM 1 FROM reach_cases WHERE case_id=p_case FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'register the case for collection first' USING ERRCODE='FX002';
    END IF;
    SELECT authority INTO target_authority FROM reach_targets
        WHERE case_id=p_case AND target_id=p_target AND profile_id=p_profile FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'register the target and profile for this case first' USING ERRCODE='FX004';
    END IF;
    IF NOT COALESCE((target_authority->'scope'->>'expires_at')::timestamptz > clock_timestamp(),false) THEN
        RAISE EXCEPTION 'collection target authority has expired' USING ERRCODE='FX008';
    END IF;
    target_operation := target_authority->'scope'->'target'->>'operation';
    IF NOT COALESCE(target_operation <> '',false) THEN
        RAISE EXCEPTION 'target authority is missing an operation' USING ERRCODE='FX003';
    END IF;

    IF EXISTS (SELECT 1 FROM reach_memberships WHERE case_id=p_case AND target_id=p_target AND profile_id=p_profile
        AND actor_id=p_operator AND operation<>target_operation) THEN
        RAISE EXCEPTION 'existing membership has a different operation' USING ERRCODE='23505';
    END IF;
    IF EXISTS (SELECT 1 FROM reach_memberships WHERE case_id=p_case AND target_id=p_target AND profile_id=p_profile
        AND actor_id=p_operator AND CASE p_right WHEN 'request' THEN can_request ELSE can_approve END) THEN
        RETURN;
    END IF;
    -- A second authenticated administrator can grant the complementary right.
    -- Apply the same rule in either order and across profiles of this target.
    IF p_actor=p_operator AND EXISTS (SELECT 1 FROM reach_memberships
        WHERE case_id=p_case AND target_id=p_target AND actor_id=p_operator
            AND CASE p_right WHEN 'approve' THEN can_request ELSE can_approve END) THEN
        RAISE EXCEPTION 'a second administrator must grant the complementary right' USING ERRCODE='FX006';
    END IF;

    INSERT INTO reach_memberships AS m (case_id,target_id,profile_id,actor_id,revision,can_request,can_approve,operation)
        VALUES (p_case,p_target,p_profile,p_operator,1,p_right='request',p_right='approve',target_operation)
        ON CONFLICT (case_id,target_id,profile_id,actor_id) DO UPDATE
            SET revision=m.revision+1,can_request=m.can_request OR EXCLUDED.can_request,
                can_approve=m.can_approve OR EXCLUDED.can_approve
        RETURNING revision INTO new_revision;
    PERFORM reach_log_registry_change(p_case,p_actor,'reach.membership_granted','reach_membership',p_operator::text,
        jsonb_build_object('target_id',p_target,'profile_id',p_profile,'operator_id',p_operator,
            'right',p_right,'operation',target_operation,'revision',new_revision));
END
$$;

DO $registry_paths$
DECLARE s text := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace AND proname IN
        ('reach_require_registry_admin','reach_log_registry_change','reach_register_case','reach_register_target','reach_grant_membership')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$registry_paths$;

GRANT EXECUTE ON FUNCTION reach_register_case(uuid,uuid), reach_register_target(uuid,uuid,jsonb,uuid),
    reach_grant_membership(uuid,uuid,uuid,text,text,text) TO fartex_api;
