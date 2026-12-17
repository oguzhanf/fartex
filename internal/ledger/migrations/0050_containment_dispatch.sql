-- M6 Task 5. No password, writer, qualification or observer trust is
-- installed here. The isolated login and its limits are provisional.
DO $roles$
DECLARE r text:='fartex_containment_broker';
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

-- This is a one-shot delivery record, including when no reply ever arrives.
-- The immutable admission holds the exact execution, epoch, digests and deadline.
CREATE TABLE containment_dispatches (
    operation_id text PRIMARY KEY REFERENCES containment_admissions(operation_id),
    started_at timestamptz NOT NULL,
    binding jsonb NOT NULL
);
CREATE TABLE containment_dispatch_receipts (
    operation_id text PRIMARY KEY REFERENCES containment_dispatches(operation_id),
    recorded_at timestamptz NOT NULL,
    receipt jsonb NOT NULL
);
CREATE TRIGGER containment_dispatches_immutable BEFORE UPDATE OR DELETE ON containment_dispatches
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER containment_dispatch_receipts_immutable BEFORE UPDATE OR DELETE ON containment_dispatch_receipts
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
REVOKE ALL ON containment_dispatches,containment_dispatch_receipts FROM PUBLIC;

-- Share 0048's full lock order and D4 predicates. Parameterize only the two
-- job-state predicates and allow the broker into this private helper. Keep
-- the original executor entry point limited to queued jobs.
DO $guards$
DECLARE body text; original text; needle text;
BEGIN
    SELECT prosrc INTO STRICT body FROM pg_proc WHERE oid='containment_facts(jsonb)'::regprocedure;
    needle:=$old$<>'fartex_executor'$old$;
    IF array_length(string_to_array(body,needle),1)<>2 OR
        array_length(string_to_array(body,$old$status='queued'$old$),1)<>3 THEN
        RAISE EXCEPTION 'unexpected containment facts';
    END IF;
    body:=replace(body,needle,$new$ NOT IN ('fartex_executor','fartex_containment_broker')$new$);
    body:=replace(body,$old$status='queued'$old$,'status=required_status');
    EXECUTE format('CREATE FUNCTION containment_locked_facts(e jsonb, required_status text)
        RETURNS TABLE(binding jsonb,verification_key bytea,policy jsonb,digest bytea)
        LANGUAGE plpgsql AS %L',body);

    original:=pg_get_functiondef('audit_append(timestamptz,text,text,text,text,jsonb)'::regprocedure);
    needle:=$old$WHEN 'fartex_executor' THEN$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected audit function'; END IF;
    EXECUTE replace(original,needle,$new$WHEN 'fartex_containment_broker' THEN
            p_type='containment_dispatch' AND p_action='containment.dispatch_started'
        WHEN 'fartex_executor' THEN
            (p_type='containment_dispatch' AND p_action='containment.acknowledged') OR$new$);
END
$guards$;

CREATE OR REPLACE FUNCTION containment_facts(e jsonb)
RETURNS TABLE(binding jsonb,verification_key bytea,policy jsonb,digest bytea)
LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF coalesce(nullif(current_setting('role'),'none'),session_user)<>'fartex_executor' THEN
        RAISE EXCEPTION 'executor required' USING ERRCODE='42501';
    END IF;
    RETURN QUERY SELECT * FROM containment_locked_facts(e,'queued');
END
$$;

-- Preflight supplies the signed grant. A queued Windows invitation stays
-- inert. Only final redemption or direct admission supplies AdmittedAt.
CREATE FUNCTION containment_locked_dispatch(e jsonb)
RETURNS TABLE(projection jsonb,policy jsonb,digest bytea)
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE stage text; locked record; j containment_jobs%ROWTYPE; a containment_admissions%ROWTYPE;
    i jsonb; started boolean:=false; observer text;
BEGIN
    IF session_user NOT IN ('fartex_executor','fartex_containment_broker')
        OR current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'dispatch denied' USING ERRCODE='42501';
    END IF;
    SELECT status INTO stage FROM containment_jobs WHERE job_id=(e->>'JobID')::uuid AND status IN ('queued','admitted');
    IF NOT FOUND THEN RETURN; END IF;
    SELECT * INTO locked FROM containment_locked_facts(e,stage);
    IF NOT FOUND THEN RETURN; END IF;
    SELECT * INTO STRICT j FROM containment_jobs WHERE job_id=(e->>'JobID')::uuid;
    PERFORM FROM containment_admission_profiles p WHERE p.receipt=locked.policy->'Receipt'
        AND p.incarnation=e->>'Incarnation' FOR SHARE;
    IF NOT FOUND THEN RETURN; END IF;
    i:=jsonb_build_object('Execution',e,'OperationID',e->'OperationID','Grant',locked.binding);
    IF stage='admitted' THEN
        SELECT ad.* INTO a FROM containment_admissions ad
            JOIN containment_grants g USING(operation_id,job_id)
            JOIN containment_decisions d ON d.request_id=g.request_id AND d.kind='approve'
            WHERE ad.job_id=j.job_id AND ad.execution=e AND ad.operation_id=e->>'OperationID'
            AND ad.tenant_id=j.tenant_id AND ad.case_id::text=locked.binding#>>'{Preview,Input,CaseID}'
            AND ad.target_id=j.target_id AND ad.epoch=j.lease_generation AND ad.epoch=j.epoch
            AND ad.target_digest=j.target_digest AND ad.effect_digest=j.effect_digest
            AND d.authority->'TargetDigest'=ad.target_digest AND d.authority->'EffectDigest'=ad.effect_digest
            AND ad.admitted_at<=clock_timestamp() AND ad.deadline>clock_timestamp()
            AND ad.deadline=ad.admitted_at+(locked.binding#>>'{Preview,Definition,MaxCompletion}')::bigint/1000*interval '1 microsecond'
            FOR UPDATE OF ad;
        IF NOT FOUND THEN RETURN; END IF;
        SELECT d.authority#>>'{Inventory,observer}' INTO STRICT observer FROM containment_decisions d
            WHERE d.request_id=(locked.binding#>>'{Preview,Input,RequestID}')::uuid AND d.kind='approve';
        -- A live handle must still match the currently provisioned writer
        -- and executor. Historical observation below uses the recorded pair.
        SELECT s.operation_id IS NOT NULL INTO started FROM containment_observers r
            LEFT JOIN containment_dispatches s ON s.operation_id=a.operation_id
            WHERE r.tenant_id=a.tenant_id AND r.observer_id=observer
            AND r.incarnation=e->>'Incarnation' AND r.expires_at>clock_timestamp() AND r.executor_key IS NOT NULL
            AND lower(r.observer_id)<>lower(j.worker_id) AND encode(r.verification_key,'hex')<>lower(j.worker_id)
            AND r.verification_key<>locked.verification_key
            AND (s.operation_id IS NULL OR (s.binding->>'WriterID'=r.writer_id
                AND s.binding->>'WriterKey'=encode(r.writer_key,'base64')
                AND s.binding->>'ExecutorKey'=encode(r.executor_key,'base64'))) FOR SHARE OF r;
        IF NOT FOUND THEN RETURN; END IF;
        i:=i||jsonb_build_object('AdmissionEpoch',a.epoch,'TargetDigest',a.target_digest,
            'EffectDigest',a.effect_digest,'SourceDeadline',a.deadline);
    ELSIF j.epoch IS NOT NULL THEN
        IF j.invite_until IS NULL OR j.invite_until<=clock_timestamp() THEN RETURN; END IF;
        i:=i||jsonb_build_object('AdmissionEpoch',j.epoch,'TargetDigest',j.target_digest,
            'EffectDigest',j.effect_digest,'SourceDeadline',j.invite_until);
    END IF;
    projection:=jsonb_build_object('Intent',i,'GrantKey',encode(locked.verification_key,'base64'),
        'LeaseUntil',j.lease_until,'AdmittedAt',a.admitted_at,'Started',started);
    policy:=locked.policy;
    digest:=locked.digest;
    RETURN NEXT;
END
$$;

-- Watchers need the same authority predicates without taking any row
-- locks. Derive the three read-only functions together from the guarded
-- path. STABLE keeps the whole poll on one statement snapshot and makes
-- any surviving SELECT FOR UPDATE/SHARE fail closed. Only the broker's
-- start path may use the locked projection.
DO $snapshot$
DECLARE body text; needle text;
BEGIN
    SELECT prosrc INTO STRICT body FROM pg_proc WHERE oid='containment_participant(uuid,text)'::regprocedure;
    needle:='FOR SHARE OF d,m,s,gm NOWAIT';
    IF array_length(string_to_array(body,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected participant locks'; END IF;
    EXECUTE format('CREATE FUNCTION containment_snapshot_participant(request uuid, capability text)
        RETURNS jsonb LANGUAGE sql STABLE AS %L',replace(body,needle,''));

    SELECT prosrc INTO STRICT body FROM pg_proc WHERE oid='containment_locked_facts(jsonb,text)'::regprocedure;
    IF regexp_count(body,' FOR (UPDATE|SHARE)')<>9 OR regexp_count(body,'containment_participant')<>3 THEN
        RAISE EXCEPTION 'unexpected admission locks';
    END IF;
    body:=replace(body,'containment_participant(','containment_snapshot_participant(');
    body:=regexp_replace(body,' FOR (UPDATE|SHARE)( OF [a-z,]+)?;',';','g');
    EXECUTE format('CREATE FUNCTION containment_snapshot_facts(e jsonb, required_status text)
        RETURNS TABLE(binding jsonb,verification_key bytea,policy jsonb,digest bytea)
        LANGUAGE plpgsql STABLE AS %L',body);

    SELECT prosrc INTO STRICT body FROM pg_proc WHERE oid='containment_locked_dispatch(jsonb)'::regprocedure;
    IF regexp_count(body,' FOR (UPDATE|SHARE)')<>3 OR regexp_count(body,'containment_locked_facts')<>1 THEN
        RAISE EXCEPTION 'unexpected dispatch locks';
    END IF;
    body:=replace(body,'containment_locked_facts(','containment_snapshot_facts(');
    body:=regexp_replace(body,' FOR (UPDATE|SHARE)( OF [a-z,]+)?;',';','g');
    EXECUTE format('CREATE FUNCTION containment_dispatch_facts(e jsonb)
        RETURNS TABLE(projection jsonb,policy jsonb,digest bytea)
        LANGUAGE plpgsql STABLE SECURITY DEFINER SET timezone=''UTC'' AS %L',body);
END
$snapshot$;

-- Re-read under the same locks for raw SQL callers. Identity material
-- comes only from the isolated broker, never an executor acknowledgement.
CREATE FUNCTION containment_dispatch_begin(i jsonb,b jsonb) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE p jsonb; e jsonb:=i->'Execution'; op text:=e->>'OperationID'; stamp timestamptz;
    r containment_observers%ROWTYPE;
BEGIN
    IF session_user<>'fartex_containment_broker' THEN
        RAISE EXCEPTION 'broker required' USING ERRCODE='42501';
    END IF;
    SELECT projection INTO p FROM containment_locked_dispatch(e);
    IF NOT FOUND OR (p->>'AdmittedAt' IS NOT NULL AND p->'Started'='false'::jsonb
        AND i-'SourceDeadline'=(p->'Intent')-'SourceDeadline'
        AND (i->>'SourceDeadline')::timestamptz=(p#>>'{Intent,SourceDeadline}')::timestamptz) IS NOT TRUE THEN
        RAISE EXCEPTION 'dispatch denied' USING ERRCODE='42501';
    END IF;
    SELECT o.* INTO STRICT r FROM containment_observers o
        JOIN containment_decisions d ON d.authority#>>'{Inventory,observer}'=o.observer_id
        WHERE o.tenant_id=i#>>'{Grant,Preview,Input,TenantID}' AND o.incarnation=e->>'Incarnation'
        AND d.request_id=(i#>>'{Grant,Preview,Input,RequestID}')::uuid AND d.kind='approve';
    stamp:=clock_timestamp();
    IF (b=jsonb_build_object('WriterID',r.writer_id,'ExecutorID',e->'WorkerID',
            'WriterKey',encode(r.writer_key,'base64'),'ExecutorKey',encode(r.executor_key,'base64'),
            'CredentialRevision',i#>'{Grant,Preview,Input,CredentialRevision}')
        AND lower(r.writer_id)<>lower(e->>'WorkerID')
        AND r.writer_key<>r.executor_key AND r.verification_key NOT IN (r.writer_key,r.executor_key)
        AND decode(p->>'GrantKey','base64') NOT IN (r.writer_key,r.executor_key)
        AND decode(repeat('00',32),'hex') NOT IN (r.writer_key,r.executor_key)
        AND stamp<least(r.expires_at,(p->>'LeaseUntil')::timestamptz,(i->>'SourceDeadline')::timestamptz,
            (i#>>'{Grant,ExpiresAt}')::timestamptz)) IS NOT TRUE THEN
        RAISE EXCEPTION 'dispatch binding denied' USING ERRCODE='42501';
    END IF;
    INSERT INTO containment_dispatches(operation_id,started_at,binding) VALUES(op,stamp,b);
    PERFORM audit_append(stamp,e->>'WorkerID','containment.dispatch_started','containment_dispatch',op,
        jsonb_build_object('case_id',i#>>'{Grant,Preview,Input,CaseID}','epoch',i->'AdmissionEpoch'));
END
$$;

-- As in admission, do not hold the deployment switch while doing any I/O.
-- A stop that precedes this transaction's final check wins.
CREATE FUNCTION containment_dispatch_fence() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    PERFORM FROM containment_admissions a JOIN containment_jobs j USING(job_id)
        JOIN containment_grants g USING(job_id,operation_id)
        JOIN containment_stop_state s ON s.incarnation=a.execution->>'Incarnation'
        WHERE a.operation_id=NEW.operation_id AND NOT s.active AND s.incarnation=credential_broker_incarnation()
        AND clock_timestamp()<least(a.deadline,j.lease_until,g.expires_at) FOR KEY SHARE OF s NOWAIT;
    IF NOT FOUND THEN RAISE EXCEPTION 'dispatch fenced' USING ERRCODE='42501'; END IF;
    RETURN NEW;
END
$$;
CREATE CONSTRAINT TRIGGER containment_dispatch_commit AFTER INSERT ON containment_dispatches
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION containment_dispatch_fence();

-- Existing admission-only records cannot establish a current effect. Both
-- the attestation path and authenticated poll use the same comparison.
CREATE OR REPLACE FUNCTION containment_observation_snapshot(op text, gen uuid) RETURNS jsonb
LANGUAGE sql STABLE SET timezone='UTC' AS $$
    SELECT jsonb_build_object('Execution',a.execution,'Grant',g.binding,'TargetDigest',a.target_digest,
        'EffectDigest',a.effect_digest,'AdmissionEpoch',a.epoch,'SourceDeadline',a.deadline,'AdmittedAt',a.admitted_at,
        'GrantKey',encode(k.verification_key,'base64'),'ObserverKey',encode(r.verification_key,'base64'),
        'ObserverID',r.observer_id,'WriterID',s.binding->'WriterID','ObserverGeneration',r.generation,
        'DispatchedAt',s.started_at,
        'Reconciliation',a.execution->>'Incarnation'<>r.incarnation OR
            (a.execution->>'StopGeneration')::bigint<=k.restored_through_generation)
    FROM containment_admissions a JOIN containment_grants g USING(operation_id,job_id)
    JOIN containment_dispatches s USING(operation_id)
    JOIN containment_decisions d ON d.request_id=g.request_id AND d.kind='approve'
    JOIN containment_control k ON k.tenant_id=a.tenant_id
    JOIN containment_observers r ON r.tenant_id=a.tenant_id AND r.observer_id=d.authority#>>'{Inventory,observer}'
    WHERE a.operation_id=op AND a.case_id::text=g.binding#>>'{Preview,Input,CaseID}'
        AND a.tenant_id=g.binding#>>'{Preview,Input,TenantID}' AND r.incarnation=credential_broker_incarnation()
        AND r.generation=gen AND r.executor_key IS NOT NULL AND r.verification_key<>k.verification_key
        AND s.started_at>=a.admitted_at AND s.started_at<a.deadline AND s.started_at<g.expires_at
        -- New provisioning can reference rotated credentials. Only the
        -- immutable dispatch identifies the historical participants.
        AND s.binding->'ExecutorID'=a.execution->'WorkerID'
        AND s.binding->'CredentialRevision'=g.binding#>'{Preview,Input,CredentialRevision}'
        AND lower(s.binding->>'WriterID')<>lower(s.binding->>'ExecutorID')
        AND length(decode(s.binding->>'WriterKey','base64'))=32
        AND length(decode(s.binding->>'ExecutorKey','base64'))=32
        AND lower(r.observer_id) NOT IN (lower(s.binding->>'WriterID'),lower(s.binding->>'ExecutorID'))
        AND r.verification_key NOT IN (decode(s.binding->>'WriterKey','base64'),decode(s.binding->>'ExecutorKey','base64'))
        AND encode(r.verification_key,'hex')<>lower(a.execution->>'WorkerID')
        AND d.authority->>'Key'=encode(k.verification_key,'hex')
        AND d.authority->'TargetDigest'=a.target_digest AND d.authority->'EffectDigest'=a.effect_digest
        AND d.authority->>'GrantDigest'=encode(sha256(convert_to(g.binding::text,'UTF8')),'hex')
$$;

DO $attest$
DECLARE original text:=pg_get_functiondef('containment_attest(jsonb,jsonb)'::regprocedure);
    needle text:=$old$facts->>'AdmittedAt'$old$;
BEGIN
    IF array_length(string_to_array(original,needle),1)<>3 THEN RAISE EXCEPTION 'unexpected attestation'; END IF;
    EXECUTE replace(original,needle,$new$facts->>'DispatchedAt'$new$);
END
$attest$;

-- Reconciliation is a read of one historical operation, never a live permit.
-- Exact old lease identity remains obligatory across stop, expiry and restore.
CREATE FUNCTION containment_intent(e jsonb) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE facts jsonb; snapshot jsonb;
BEGIN
    -- The broker only reaches this helper inside the receipt guard.
    IF session_user NOT IN ('fartex_executor','fartex_containment_observer','fartex_containment_broker')
        OR current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'intent denied' USING ERRCODE='42501';
    END IF;
    SELECT jsonb_build_object('Execution',a.execution,'Grant',g.binding,'TargetDigest',a.target_digest,
        'EffectDigest',a.effect_digest,'AdmissionEpoch',a.epoch,'SourceDeadline',a.deadline,
        'AdmittedAt',a.admitted_at,'GrantKey',encode(k.verification_key,'base64'),
        'WriterID',s.binding->'WriterID','DispatchedAt',s.started_at),
        containment_observation_snapshot(a.operation_id,r.generation)
        INTO facts,snapshot
        FROM containment_admissions a JOIN containment_grants g USING(operation_id,job_id)
        JOIN containment_decisions d ON d.request_id=g.request_id AND d.kind='approve'
        JOIN containment_control k ON k.tenant_id=a.tenant_id
        LEFT JOIN containment_dispatches s USING(operation_id)
        LEFT JOIN containment_observers r ON r.tenant_id=a.tenant_id AND r.observer_id=d.authority#>>'{Inventory,observer}'
            AND r.incarnation=credential_broker_incarnation() AND r.expires_at>clock_timestamp()
        WHERE a.operation_id=e->>'OperationID' AND a.execution=e
        AND a.case_id::text=g.binding#>>'{Preview,Input,CaseID}' AND a.tenant_id=g.binding#>>'{Preview,Input,TenantID}'
        AND d.authority->>'Key'=encode(k.verification_key,'hex')
        AND d.authority->'TargetDigest'=a.target_digest AND d.authority->'EffectDigest'=a.effect_digest
        AND d.authority->>'GrantDigest'=encode(sha256(convert_to(g.binding::text,'UTF8')),'hex');
    IF NOT FOUND THEN
        IF session_user='fartex_executor' AND EXISTS(
            SELECT FROM containment_jobs j JOIN containment_grants g USING(job_id)
            WHERE j.job_id=(e->>'JobID')::uuid AND j.status='queued'
            AND e=jsonb_build_object('JobID',j.job_id,'OperationID',g.operation_id,'WorkerID',j.worker_id,
                'LeaseGeneration',j.lease_generation,'Incarnation',g.binding->'Incarnation',
                'StopGeneration',g.binding->'StopGeneration')) THEN
            RETURN NULL;
        END IF;
        RAISE EXCEPTION 'intent denied' USING ERRCODE='42501';
    END IF;
    IF session_user='fartex_containment_observer' AND snapshot IS NULL THEN
        RAISE EXCEPTION 'observer trust unavailable' USING ERRCODE='42501';
    END IF;
    RETURN coalesce(snapshot,facts);
END
$$;

-- A late acknowledgement can neither confer authority nor replace an earlier
-- receipt. Keep the raw references out of model-facing audit projections.
CREATE FUNCTION containment_dispatch_record(e jsonb,r jsonb) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE op text:=e->>'OperationID'; facts jsonb; s containment_dispatches%ROWTYPE;
    source_at timestamptz; stamp timestamptz;
BEGIN
    IF session_user<>'fartex_containment_broker' OR octet_length(r::text)>4096 THEN
        RAISE EXCEPTION 'receipt denied' USING ERRCODE='42501';
    END IF;
    facts:=containment_intent(e);
    SELECT * INTO s FROM containment_dispatches WHERE operation_id=op FOR UPDATE;
    source_at:=(r->>'SourceTime')::timestamptz;
    stamp:=clock_timestamp();
    IF NOT FOUND OR (r=jsonb_build_object('OperationID',op,'AdmissionEpoch',facts->'AdmissionEpoch',
        'PeerID',facts#>'{Grant,Preview,Input,Observed,Identity,PeerID}','TargetDigest',facts->'TargetDigest',
        'EffectDigest',facts->'EffectDigest','Binding',s.binding,'Status','acknowledged',
        'SourceTime',r->'SourceTime','ProviderRef',r->'ProviderRef','EvidenceRef',r->'EvidenceRef')
        AND jsonb_typeof(r->'ProviderRef')='string' AND jsonb_typeof(r->'EvidenceRef')='string'
        AND r->>'ProviderRef' ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$'
        AND r->>'EvidenceRef' ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$'
        AND r->>'SourceTime' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,6})?Z$'
        AND source_at>=s.started_at AND source_at<=stamp AND source_at<(facts->>'SourceDeadline')::timestamptz) IS NOT TRUE THEN
        RAISE EXCEPTION 'receipt denied' USING ERRCODE='42501';
    END IF;
    IF EXISTS(SELECT FROM containment_dispatch_receipts h WHERE h.operation_id=op AND h.receipt=r) THEN RETURN facts; END IF;
    INSERT INTO containment_dispatch_receipts(operation_id,recorded_at,receipt) VALUES(op,stamp,r);
    -- audit_append's broker arm is start-only. Append only this fixed
    -- acknowledgement for the receipt just inserted, in the same transaction.
    INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
        VALUES(stamp,e->>'WorkerID','containment.acknowledged','containment_dispatch',op,
            jsonb_build_object('case_id',facts#>>'{Grant,Preview,Input,CaseID}','source_time',source_at));
    RETURN facts;
END
$$;

DO $paths$
DECLARE s name:=current_schema(); f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY['containment_locked_facts(jsonb,text)'::regprocedure,'containment_facts(jsonb)'::regprocedure,
        'containment_locked_dispatch(jsonb)'::regprocedure,'containment_snapshot_participant(uuid,text)'::regprocedure,
        'containment_snapshot_facts(jsonb,text)'::regprocedure,
        'containment_intent(jsonb)'::regprocedure,'containment_dispatch_facts(jsonb)'::regprocedure,
        'containment_dispatch_begin(jsonb,jsonb)'::regprocedure,'containment_dispatch_record(jsonb,jsonb)'::regprocedure,
        'containment_dispatch_fence()'::regprocedure,'containment_observation_snapshot(text,uuid)'::regprocedure]
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION containment_locked_dispatch(jsonb),containment_dispatch_begin(jsonb,jsonb),
    containment_dispatch_record(jsonb,jsonb) TO fartex_containment_broker;
GRANT EXECUTE ON FUNCTION containment_dispatch_facts(jsonb) TO fartex_executor,fartex_containment_broker;
GRANT EXECUTE ON FUNCTION containment_intent(jsonb) TO fartex_executor,fartex_containment_observer;

-- Reconciliation consumes the existing reservation, never its rate debit.
-- Keep both partial indexes unchanged. A verified apply is already done
-- when a separately authorized recovery can reserve the same target.
ALTER TABLE containment_jobs DROP CONSTRAINT containment_jobs_status_check,
    ADD CHECK (status IN ('queued','cancelled','admitted','failed','done','unresolved_released'));

-- The protected original-evidence feed verifies Ed25519 outside PostgreSQL.
-- The observer login can neither create nor change these commitments.
CREATE TABLE containment_release_proofs (
    operation_id text NOT NULL REFERENCES containment_admissions(operation_id),
    generation uuid NOT NULL REFERENCES containment_observers,
    report_digest bytea NOT NULL CHECK (length(report_digest)=32),
    verdict_digest bytea NOT NULL CHECK (length(verdict_digest)=32),
    terminal text NOT NULL CHECK (terminal IN ('done','failed')),
    PRIMARY KEY(operation_id,generation,report_digest)
);
CREATE TRIGGER containment_release_proofs_immutable BEFORE UPDATE OR DELETE ON containment_release_proofs
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();

-- Append both decisions. A proposal never releases a reservation and is
-- bound to the latest observation (including the absence of a report).
CREATE TABLE containment_release_proposals (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    operation_id text NOT NULL REFERENCES containment_admissions(operation_id),
    generation bigint NOT NULL REFERENCES containment_reviews,
    incarnation text NOT NULL, operator_id uuid NOT NULL REFERENCES operators,
    human_id uuid NOT NULL, session_id uuid NOT NULL,
    decided_at timestamptz NOT NULL, expires_at timestamptz NOT NULL CHECK (expires_at>decided_at),
    observation_id uuid REFERENCES containment_observations,
    proposal_id uuid UNIQUE REFERENCES containment_release_proposals
);
CREATE TRIGGER containment_release_proposals_immutable BEFORE UPDATE OR DELETE ON containment_release_proposals
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
REVOKE ALL ON containment_release_proofs,containment_release_proposals FROM PUBLIC;

DO $release_guards$
DECLARE original text:=pg_get_functiondef('containment_job_guard()'::regprocedure);
    needle text:=$old$'failed','done'$old$;
BEGIN
    IF array_length(string_to_array(original,needle),1)<>3 THEN RAISE EXCEPTION 'unexpected job guard'; END IF;
    original:=replace(original,needle,needle||$add$,'unresolved_released'$add$);
    needle:=$old$IF OLD.status IN$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected job transition'; END IF;
    EXECUTE replace(original,needle,$add$IF (NEW.status='unresolved_released' AND OLD.status<>'admitted')
           OR OLD.status IN$add$);

    original:=pg_get_functiondef('audit_append(timestamptz,text,text,text,text,jsonb)'::regprocedure);
    needle:=$old$WHEN 'fartex_containment_observer' THEN$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected observer audit'; END IF;
    original:=replace(original,needle,needle||$add$
            (p_type='containment_job' AND p_action IN ('containment.done','containment.failed')) OR$add$);
    needle:=$old$WHEN 'fartex_api' THEN$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected release audit'; END IF;
    EXECUTE replace(original,needle,needle||$add$
            (pg_trigger_depth()>0 AND p_type='containment_release' AND EXISTS (
                SELECT FROM containment_release_proposals r WHERE r.id::text=p_id
                AND r.operator_id::text=p_actor AND r.xmin=pg_current_xact_id()::xid
                AND p_action=CASE WHEN r.proposal_id IS NULL THEN 'containment.propose_release'
                    ELSE 'containment.unresolved_released' END)) OR$add$);
END
$release_guards$;

-- Only the newest observation under lock qualifies. Acquire the
-- same admission and observer locks as attestation even for direct callers.
CREATE FUNCTION containment_release_verified(op text, digest bytea, terminal_state text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE facts jsonb; report_id uuid; job uuid;
BEGIN
    IF session_user<>'fartex_containment_observer' THEN
        RAISE EXCEPTION 'observer required' USING ERRCODE='42501';
    END IF;
    facts:=containment_observation_facts(op);
    SELECT h.id INTO report_id FROM containment_observations h
        JOIN containment_release_proofs p USING(operation_id,generation,verdict_digest)
        WHERE h.operation_id=op
        AND h.ordinal=(facts->>'Ordinal')::bigint-1 AND h.generation=(facts->>'ObserverGeneration')::uuid
        AND h.reconciliation=(facts->>'Reconciliation')::boolean AND h.lower_us>h.prior_upper
        AND h.lower_us+300000000>extract(epoch FROM clock_timestamp())*1000000
        AND h.verdict_digest=digest AND p.terminal=terminal_state
        AND p.report_digest=sha256(convert_to(h.report::text,'UTF8'));
    IF NOT FOUND THEN
        -- A historical retry still returns its original assessment. Never
        -- let it consume an admission after expiry or a superseding report.
        IF EXISTS (SELECT FROM containment_observations h WHERE h.operation_id=op AND h.verdict_digest=digest
            AND h.generation=(facts->>'ObserverGeneration')::uuid AND h.xmin<>pg_current_xact_id()::xid
            AND (h.ordinal<(facts->>'Ordinal')::bigint-1 OR
                h.lower_us+300000000<=extract(epoch FROM clock_timestamp())*1000000)) THEN RETURN; END IF;
        RAISE EXCEPTION 'release proof required' USING ERRCODE='42501';
    END IF;
    UPDATE containment_jobs j SET status=terminal_state FROM containment_admissions a
        WHERE a.operation_id=op AND a.job_id=j.job_id AND j.status='admitted'
        RETURNING j.job_id INTO job;
    -- A later signed observation may change the case verdict, but a
    -- terminal reservation is immutable and never produces a second audit.
    IF FOUND THEN
        PERFORM audit_append(clock_timestamp(),facts->>'ObserverID','containment.'||terminal_state,
            'containment_job',job::text,jsonb_build_object('operation_id',op,'observation_id',report_id,
                'case_id',facts#>>'{Grant,Preview,Input,CaseID}'));
    END IF;
END
$$;

CREATE FUNCTION containment_release_audit() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE proposer uuid;
BEGIN
    SELECT operator_id INTO proposer FROM containment_release_proposals WHERE id=NEW.proposal_id;
    PERFORM audit_append(NEW.decided_at,NEW.operator_id::text,
        CASE WHEN NEW.proposal_id IS NULL THEN 'containment.propose_release' ELSE 'containment.unresolved_released' END,
        'containment_release',NEW.id::text,jsonb_build_object('operation_id',NEW.operation_id,
            'generation',NEW.generation,'proposer',proposer,'proposal_id',NEW.proposal_id,
            'gap','unresolved','observation_id',NEW.observation_id));
    RETURN NEW;
END
$$;
CREATE TRIGGER containment_release_receipt AFTER INSERT ON containment_release_proposals
    FOR EACH ROW EXECUTE FUNCTION containment_release_audit();

-- No pending source call can be released by human review inside its
-- bounded completion window. Require the stopped generation, a current
-- protection/uncertainty review and Task 4's two fresh human sessions.
CREATE FUNCTION containment_release_unresolved(actor uuid, token bytea, reauth timestamptz,
    op text, expected bigint, proposal uuid) RETURNS uuid LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE live text:=credential_broker_incarnation(); prior containment_release_proposals%ROWTYPE;
    job uuid; latest uuid; person record; first_person record; review_until timestamptz;
    stamp timestamptz; receipt uuid;
BEGIN
    IF session_user<>'fartex_api' OR current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'release denied' USING ERRCODE='42501';
    END IF;
    PERFORM FROM containment_stop_state WHERE active AND generation=expected AND incarnation=live FOR SHARE;
    IF NOT FOUND THEN RAISE EXCEPTION 'stopped generation required' USING ERRCODE='42501'; END IF;
    PERFORM FROM containment_control k JOIN containment_admissions a USING(tenant_id)
        WHERE a.operation_id=op FOR UPDATE OF k;
    SELECT v.expires_at INTO STRICT review_until FROM containment_reviews v WHERE v.generation=expected
        AND v.incarnation=live AND v.protection_current AND v.uncertain_reviewed FOR SHARE;
    IF proposal IS NOT NULL THEN
        SELECT * INTO STRICT prior FROM containment_release_proposals r
            WHERE r.id=proposal AND r.operation_id=op AND r.generation=expected AND r.incarnation=live
            AND r.operator_id<>actor AND r.proposal_id IS NULL;
    END IF;
    PERFORM FROM operators WHERE id IN (actor,prior.operator_id) ORDER BY id FOR SHARE;
    SELECT d.human_id,d.owner_delegate,s.id sid,s.created_at,lower(btrim(o.name,E' \t\n\r\f\013')) display_name,
           least(d.expires_at,s.expires_at,s.created_at+interval '5 minutes',review_until) valid_until
        INTO STRICT person FROM containment_stop_operators d JOIN operators o ON o.id=d.operator_id
        JOIN sessions s ON s.operator_id=o.id WHERE o.id=actor AND o.disabled_at IS NULL
        AND d.incarnation=live AND d.can_rearm AND s.token_hash=token AND s.revoked_at IS NULL
        AND s.created_at=reauth FOR SHARE OF d,s;
    IF proposal IS NOT NULL THEN
        SELECT s.created_at,least(d.expires_at,s.expires_at,s.created_at+interval '5 minutes',prior.expires_at) valid_until
            INTO STRICT first_person FROM containment_stop_operators d JOIN operators o ON o.id=d.operator_id
            JOIN sessions s ON s.operator_id=o.id WHERE o.id=prior.operator_id AND o.disabled_at IS NULL
            AND d.human_id=prior.human_id AND d.human_id<>person.human_id AND d.incarnation=live
            AND lower(btrim(o.name,E' \t\n\r\f\013')) NOT IN ('','operator',person.display_name)
            AND d.can_rearm AND (person.owner_delegate OR d.owner_delegate) AND s.id=prior.session_id
            AND s.revoked_at IS NULL FOR SHARE OF d,s;
        IF first_person.created_at>prior.decided_at OR first_person.valid_until<=clock_timestamp() THEN
            RAISE EXCEPTION 'stale release proposal' USING ERRCODE='42501';
        END IF;
    END IF;
    SELECT a.job_id INTO STRICT job FROM containment_admissions a JOIN containment_jobs j USING(job_id)
        WHERE a.operation_id=op AND a.deadline<=clock_timestamp() AND j.status='admitted' FOR UPDATE OF a,j;
    SELECT id INTO latest FROM containment_observations WHERE operation_id=op ORDER BY ordinal DESC LIMIT 1;
    stamp:=clock_timestamp();
    IF person.display_name IN ('','operator') OR person.created_at>stamp OR person.valid_until<=stamp THEN
        RAISE EXCEPTION 'release authority unavailable' USING ERRCODE='42501';
    END IF;
    IF proposal IS NOT NULL THEN
        IF first_person.valid_until<=stamp OR prior.observation_id IS DISTINCT FROM latest THEN
            RAISE EXCEPTION 'release review changed' USING ERRCODE='42501';
        END IF;
        UPDATE containment_jobs SET status='unresolved_released' WHERE job_id=job AND status='admitted';
        IF NOT FOUND THEN RAISE EXCEPTION 'release fenced' USING ERRCODE='42501'; END IF;
    END IF;
    INSERT INTO containment_release_proposals(operation_id,generation,incarnation,operator_id,human_id,
        session_id,decided_at,expires_at,observation_id,proposal_id)
        VALUES(op,expected,live,actor,person.human_id,person.sid,stamp,person.valid_until,latest,proposal)
        RETURNING id INTO receipt;
    RETURN receipt;
END
$$;

DO $release_paths$
DECLARE s name:=current_schema(); f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY['containment_release_verified(text,bytea,text)'::regprocedure,
        'containment_release_unresolved(uuid,bytea,timestamptz,text,bigint,uuid)'::regprocedure,
        'containment_release_audit()'::regprocedure]
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$release_paths$;
GRANT EXECUTE ON FUNCTION containment_release_verified(text,bytea,text) TO fartex_containment_observer;
GRANT EXECUTE ON FUNCTION containment_release_unresolved(uuid,bytea,timestamptz,text,bigint,uuid) TO fartex_api;
