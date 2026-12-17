-- M6 Task 7. No password, endpoint, qualification or observer trust is
-- installed here. The isolated login and its limits are provisional.
DO $roles$
DECLARE r text:='fartex_containment_verifier';
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname=r) THEN
        BEGIN
            EXECUTE format('CREATE ROLE %I LOGIN NOINHERIT CONNECTION LIMIT 16',r);
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles p WHERE p.rolname=r AND p.rolcanlogin
        AND NOT (p.rolsuper OR p.rolinherit OR p.rolcreatedb OR p.rolcreaterole OR p.rolreplication OR p.rolbypassrls)
        AND NOT EXISTS (SELECT FROM pg_auth_members WHERE member=p.oid OR roleid=p.oid)) THEN
        RAISE EXCEPTION 'unsafe containment role';
    END IF;
    EXECUTE format('ALTER ROLE %I CONNECTION LIMIT 16',r);
    EXECUTE format('ALTER ROLE %I SET lock_timeout TO %L',r,'300ms');
    EXECUTE format('ALTER ROLE %I SET statement_timeout TO %L',r,'2s');
    EXECUTE format('ALTER ROLE %I SET idle_in_transaction_session_timeout TO %L',r,'3s');
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I',current_database(),r);
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I',current_schema(),r);
END
$roles$;

-- Only the owner provisions enrolled public keys. A retired and re-issued
-- registration is a new identity even for the same enrolment generation.
CREATE TABLE containment_endpoints (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id text NOT NULL REFERENCES containment_control(tenant_id),
    target_id text NOT NULL CHECK (target_id<>''),
    generation bigint NOT NULL CHECK (generation>0),
    verification_key bytea NOT NULL CHECK (length(verification_key)=32 AND verification_key<>decode(repeat('00',32),'hex')),
    incarnation text NOT NULL DEFAULT credential_broker_incarnation()
);
CREATE UNIQUE INDEX containment_one_endpoint ON containment_endpoints(tenant_id,target_id,incarnation) WHERE incarnation<>'';
CREATE UNIQUE INDEX containment_one_endpoint_key ON containment_endpoints(verification_key,incarnation) WHERE incarnation<>'';
REVOKE ALL ON containment_endpoints FROM PUBLIC;
ALTER TABLE containment_jobs ADD COLUMN endpoint_id uuid REFERENCES containment_endpoints,
    ADD COLUMN endpoint_nonce jsonb CHECK (jsonb_array_length(endpoint_nonce)=32);

-- Serialize provisioning on the tenant. Reject reuse regardless of which
-- credential was provisioned first. The only change is irreversible retirement.
CREATE FUNCTION containment_endpoint_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME='containment_control' THEN
        IF EXISTS (SELECT FROM containment_endpoints r WHERE r.tenant_id=NEW.tenant_id
            AND r.incarnation=NEW.incarnation AND r.verification_key=NEW.verification_key) THEN
            RAISE EXCEPTION 'shared endpoint authority key' USING ERRCODE='42501';
        END IF;
        RETURN NEW;
    END IF;
    IF TG_TABLE_NAME='containment_observers' THEN
        PERFORM FROM containment_control WHERE tenant_id=NEW.tenant_id FOR UPDATE;
        IF EXISTS (SELECT FROM containment_endpoints r WHERE r.tenant_id=NEW.tenant_id
            AND r.incarnation=NEW.incarnation AND r.verification_key IN (NEW.verification_key,NEW.writer_key,NEW.executor_key)) THEN
            RAISE EXCEPTION 'shared endpoint service key' USING ERRCODE='42501';
        END IF;
        RETURN NEW;
    END IF;
    IF TG_OP='UPDATE' AND NEW.incarnation='' AND
       to_jsonb(NEW)-'incarnation'=to_jsonb(OLD)-'incarnation' THEN RETURN NEW; END IF;
    IF TG_OP='INSERT' AND NEW.incarnation=credential_broker_incarnation() THEN
        PERFORM FROM containment_control k WHERE k.tenant_id=NEW.tenant_id
            AND k.incarnation=NEW.incarnation AND k.verification_key<>NEW.verification_key FOR UPDATE;
        IF FOUND AND NOT EXISTS (SELECT FROM containment_observers o WHERE o.tenant_id=NEW.tenant_id
            AND o.incarnation=NEW.incarnation AND NEW.verification_key IN (o.verification_key,o.writer_key,o.executor_key))
        THEN RETURN NEW; END IF;
    END IF;
    RAISE EXCEPTION 'invalid endpoint registration' USING ERRCODE='42501';
END
$$;
CREATE TRIGGER containment_endpoints_guard BEFORE INSERT OR UPDATE OR DELETE ON containment_endpoints
    FOR EACH ROW EXECUTE FUNCTION containment_endpoint_guard();
CREATE TRIGGER containment_endpoint_service_keys BEFORE INSERT ON containment_observers
    FOR EACH ROW EXECUTE FUNCTION containment_endpoint_guard();
CREATE TRIGGER containment_endpoint_authority_key BEFORE UPDATE OF verification_key ON containment_control
    FOR EACH ROW EXECUTE FUNCTION containment_endpoint_guard();

-- Only the verifier login can request this projection. Bind all facts to
-- the existing tenant, job and target locks and keep the key locked too.
CREATE FUNCTION containment_endpoint_facts(e jsonb)
RETURNS TABLE(verification_key bytea,nonce jsonb,generation bigint,incarnation text)
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE facts record;
BEGIN
    IF session_user<>'fartex_containment_verifier' THEN
        RAISE EXCEPTION 'endpoint verifier required' USING ERRCODE='42501';
    END IF;
    SELECT * INTO facts FROM containment_facts(e);
    IF NOT FOUND THEN RETURN; END IF;
    RETURN QUERY SELECT r.verification_key,j.endpoint_nonce,r.generation,r.incarnation
        FROM containment_jobs j JOIN containment_endpoints r ON r.id=j.endpoint_id
        WHERE j.job_id=(e->>'JobID')::uuid AND j.epoch=j.lease_generation AND j.endpoint_nonce IS NOT NULL
        AND r.target_id=j.target_id AND r.tenant_id=j.tenant_id AND r.incarnation=e->>'Incarnation'
        AND r.generation=(facts.policy#>>'{Current,Identity,Endpoint,EnrolmentGeneration}')::bigint
        AND r.verification_key<>facts.verification_key AND NOT EXISTS (
            SELECT FROM containment_observers o WHERE o.tenant_id=r.tenant_id AND o.incarnation=r.incarnation
            AND r.verification_key IN (o.verification_key,o.writer_key,o.executor_key))
        FOR SHARE OF r;
END
$$;

-- Preserve 0048/0050's lock order and policy. Only the trusted verifier
-- may complete a deferred admission. It cannot claim, issue or dispatch.
DO $guards$
DECLARE original text; needle text; f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY['containment_facts(jsonb)'::regprocedure,
        'containment_deny(jsonb,boolean)'::regprocedure]
    LOOP
        original:=pg_get_functiondef(f);
        needle:=$old$<>'fartex_executor'$old$;
        IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected admission role'; END IF;
        EXECUTE replace(original,needle,$new$ NOT IN ('fartex_executor','fartex_containment_verifier')$new$);
    END LOOP;
    original:=pg_get_functiondef('containment_locked_facts(jsonb,text)'::regprocedure);
    needle:=$old$'fartex_executor','fartex_containment_broker'$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected locked facts role'; END IF;
    EXECUTE replace(original,needle,needle||$add$,'fartex_containment_verifier'$add$);

    original:=pg_get_functiondef('audit_append(timestamptz,text,text,text,text,jsonb)'::regprocedure);
    needle:=$old$WHEN 'fartex_executor' THEN$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected audit function'; END IF;
    EXECUTE replace(original,needle,$add$WHEN 'fartex_containment_verifier' THEN
            p_type='containment_job' AND p_action IN ('containment.admitted','containment.drift',
                'containment.denied','containment.budget_denied')
        $add$||needle);

    original:=pg_get_functiondef('cancel_restored_approvals()'::regprocedure);
    needle:=$old$UPDATE containment_observers SET incarnation='';$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected restore'; END IF;
    EXECUTE replace(original,needle,needle||$add$
    UPDATE containment_endpoints SET incarnation='';$add$);

    -- Invalidate the challenge on every lease release, replacement,
    -- cancellation and final admission, atomically with the job transition.
    original:=pg_get_functiondef('containment_job_guard()'::regprocedure);
    needle:=$old$IF (NEW.status='unresolved_released'$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected job guard'; END IF;
    EXECUTE replace(original,needle,$add$IF NEW.status<>'queued' OR NEW.epoch IS NULL THEN
            NEW.endpoint_nonce:=NULL;
        END IF;
        IF NEW.epoch IS NULL THEN NEW.endpoint_id:=NULL; END IF;
        $add$||needle);

    original:=pg_get_functiondef('containment_admit(jsonb,jsonb,jsonb,jsonb,jsonb)'::regprocedure);
    needle:=$old$DECLARE facts record;$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected admission'; END IF;
    original:=replace(original,needle,needle||$add$ enrolled uuid; challenge bytea;$add$);
    needle:=$old$SELECT * INTO facts FROM containment_facts(e);$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected admission facts'; END IF;
    original:=replace(original,needle,$add$IF (invitation IS NULL AND session_user<>'fartex_executor') OR
        (invitation IS NOT NULL AND session_user<>'fartex_containment_verifier') THEN RETURN; END IF;
    $add$||needle);
    needle:=$old$epoch:=j.lease_generation;$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected invitation'; END IF;
    original:=replace(original,needle,$add$IF invitation IS NOT NULL THEN
        PERFORM FROM containment_endpoint_facts(e) ep WHERE ep.nonce=invitation->'EndpointNonce';
        IF NOT FOUND THEN RETURN; END IF;
    END IF;
    $add$||needle);

    -- Hash independent random UUIDs into a 32-byte challenge. The database
    -- supplies every byte, including on lease replacement.
    needle:=$old$UPDATE containment_jobs SET epoch=j.lease_generation,invite_until=deadline,$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected invitation write'; END IF;
    EXECUTE replace(original,needle,$add$SELECT r.id INTO enrolled FROM containment_endpoints r
            WHERE r.tenant_id=j.tenant_id AND r.target_id=j.target_id AND r.incarnation=e->>'Incarnation'
            AND r.generation=(current_state#>>'{Identity,Endpoint,EnrolmentGeneration}')::bigint
            AND r.verification_key<>facts.verification_key FOR SHARE;
        IF NOT FOUND THEN PERFORM containment_deny(e,true); RETURN; END IF;
        challenge:=sha256(uuid_send(gen_random_uuid())||uuid_send(gen_random_uuid())||uuid_send(gen_random_uuid()));
        $add$||needle||$add$
            endpoint_id=enrolled,endpoint_nonce=(SELECT jsonb_agg(get_byte(challenge,n) ORDER BY n) FROM generate_series(0,31) n),$add$);
END
$guards$;

-- Polls and locked dispatch agree on the invitation. A legacy endpoint
-- admission lacking a verifier-bound registration cannot start delivery.
DO $dispatch$
DECLARE original text; needle text; f regprocedure; lock_clause text;
BEGIN
    FOREACH f IN ARRAY ARRAY['containment_locked_dispatch(jsonb)'::regprocedure,
        'containment_dispatch_facts(jsonb)'::regprocedure]
    LOOP
        original:=pg_get_functiondef(f);
        lock_clause:=CASE WHEN f='containment_locked_dispatch(jsonb)'::regprocedure THEN ' FOR SHARE' ELSE '' END;
        needle:=$old$IF stage='admitted' THEN$old$;
        IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected dispatch stage'; END IF;
        original:=replace(original,needle,$add$IF j.epoch IS NOT NULL AND locked.policy#>>'{Current,Target,kind}'<>'directory' THEN
        PERFORM FROM containment_endpoints r WHERE r.id=j.endpoint_id AND r.tenant_id=j.tenant_id
            AND r.target_id=j.target_id AND r.incarnation=e->>'Incarnation'
            AND r.generation=(locked.policy#>>'{Current,Identity,Endpoint,EnrolmentGeneration}')::bigint$add$||lock_clause||$add$;
        IF NOT FOUND THEN RETURN; END IF;
    END IF;
    $add$||needle);
        needle:=$old$'SourceDeadline',j.invite_until$old$;
        IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected invitation projection'; END IF;
        EXECUTE replace(original,needle,needle||$add$,'EndpointNonce',j.endpoint_nonce$add$);
    END LOOP;
END
$dispatch$;

DO $paths$
DECLARE s name:=current_schema(); f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY['containment_endpoint_guard()'::regprocedure,
        'containment_endpoint_facts(jsonb)'::regprocedure]
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION containment_endpoint_facts(jsonb),containment_facts(jsonb),
    containment_deny(jsonb,boolean),containment_admit(jsonb,jsonb,jsonb,jsonb,jsonb)
    TO fartex_containment_verifier;
