-- No production keys, feeder or qualified profiles. Provision observer
-- trust and independent originals outside all runtime roles.
CREATE TABLE containment_observers (
    generation uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id text NOT NULL, observer_id text NOT NULL, writer_id text NOT NULL,
    verification_key bytea NOT NULL CHECK (length(verification_key)=32 AND verification_key<>decode(repeat('00',32),'hex')),
    writer_key bytea NOT NULL CHECK (length(writer_key)=32),
    executor_key bytea CHECK (length(executor_key)=32),
    expires_at timestamptz NOT NULL, incarnation text NOT NULL DEFAULT credential_broker_incarnation(),
    CHECK (observer_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$' AND writer_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$'),
    CHECK (lower(observer_id) NOT IN (lower(writer_id),'fartex_executor')),
    CHECK (verification_key<>writer_key AND verification_key<>executor_key)
);
CREATE UNIQUE INDEX containment_one_observer ON containment_observers(tenant_id,observer_id,incarnation) WHERE incarnation<>'';

-- Rotation retires the entire generation. Its identity, expiry and key
-- material cannot be rewritten, and retirement is irreversible.
CREATE FUNCTION containment_observer_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='UPDATE' AND NEW.incarnation='' AND
       to_jsonb(NEW)-'incarnation'=to_jsonb(OLD)-'incarnation' THEN RETURN NEW; END IF;
    RAISE EXCEPTION 'immutable observer generation' USING ERRCODE='42501';
END
$$;
CREATE TRIGGER containment_observers_immutable BEFORE UPDATE OR DELETE ON containment_observers
    FOR EACH ROW EXECUTE FUNCTION containment_observer_guard();

-- Explicit restore can retain the same physical database identity. Remember
-- the last pre-restore generation without modifying any admission.
ALTER TABLE containment_control ADD COLUMN restored_through_generation bigint NOT NULL DEFAULT 0;

CREATE TABLE containment_observation_evidence (
    id uuid PRIMARY KEY, operation_id text NOT NULL REFERENCES containment_admissions(operation_id),
    generation uuid NOT NULL REFERENCES containment_observers, source_time timestamptz NOT NULL,
    original bytea NOT NULL CHECK (length(original)>0)
);

-- These are signed candidate reports and commitments, never authority.
-- Every read verifies the original grant, observer signature and verdict.
CREATE TABLE containment_observations (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    operation_id text NOT NULL REFERENCES containment_admissions(operation_id),
    generation uuid NOT NULL REFERENCES containment_observers,
    source_time timestamptz NOT NULL, observed_at timestamptz NOT NULL,
    assessed_at timestamptz NOT NULL, verdict_digest bytea NOT NULL CHECK (length(verdict_digest)=32),
    report jsonb NOT NULL,
    CHECK (source_time<=observed_at AND observed_at<=assessed_at),
    ordinal bigint NOT NULL, prior_upper bigint NOT NULL,
    lower_us bigint NOT NULL, upper_us bigint NOT NULL CHECK (upper_us>=lower_us),
    evidence_digest bytea NOT NULL, reconciliation boolean NOT NULL,
    UNIQUE(operation_id,ordinal), UNIQUE(operation_id,evidence_digest)
);
CREATE TRIGGER containment_observation_evidence_immutable BEFORE UPDATE OR DELETE ON containment_observation_evidence
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER containment_observations_immutable BEFORE UPDATE OR DELETE ON containment_observations
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
REVOKE ALL ON containment_observers,containment_observation_evidence,containment_observations FROM PUBLIC;

-- Explicit same-incarnation restores must retire every key.
DO $guards$
DECLARE original text := pg_get_functiondef('cancel_restored_approvals()'::regprocedure);
    needle text := $old$UPDATE containment_admission_profiles SET incarnation='';$old$;
BEGIN
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected restore function'; END IF;
    EXECUTE replace(original,needle,needle || $add$
    UPDATE containment_observers SET incarnation='';
    UPDATE containment_control SET restored_through_generation=greatest(restored_through_generation,generation-1);$add$);
    original := pg_get_functiondef('audit_append(timestamptz,text,text,text,text,jsonb)'::regprocedure);
    needle := $old$WHEN 'fartex_executor' THEN$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected audit function'; END IF;
    EXECUTE replace(original,needle,$add$WHEN 'fartex_containment_observer' THEN
            p_type='containment_observation' AND p_action='containment.attested'
        $add$ || needle);
END
$guards$;

-- Private projection shared by a statement-snapshot poll and the locked
-- ingestion path. Historical assessments pin their exact key generation.
CREATE FUNCTION containment_observation_snapshot(op text, gen uuid) RETURNS jsonb
LANGUAGE sql STABLE SET timezone='UTC' AS $$
    SELECT jsonb_build_object('Execution',a.execution,'Grant',g.binding,'TargetDigest',a.target_digest,
        'EffectDigest',a.effect_digest,'AdmissionEpoch',a.epoch,'SourceDeadline',a.deadline,'AdmittedAt',a.admitted_at,
        'GrantKey',encode(k.verification_key,'base64'),'ObserverKey',encode(r.verification_key,'base64'),
        'ObserverID',r.observer_id,'WriterID',r.writer_id,'ObserverGeneration',r.generation,
        'Reconciliation',a.execution->>'Incarnation'<>r.incarnation OR
            (a.execution->>'StopGeneration')::bigint<=k.restored_through_generation)
    FROM containment_admissions a JOIN containment_grants g USING(operation_id,job_id)
    JOIN containment_decisions d ON d.request_id=g.request_id AND d.kind='approve'
    JOIN containment_control k ON k.tenant_id=a.tenant_id
    JOIN containment_observers r ON r.tenant_id=a.tenant_id AND r.observer_id=d.authority#>>'{Inventory,observer}'
    WHERE a.operation_id=op AND a.case_id::text=g.binding#>>'{Preview,Input,CaseID}'
        AND a.tenant_id=g.binding#>>'{Preview,Input,TenantID}' AND r.incarnation=credential_broker_incarnation()
        AND r.generation=gen AND r.executor_key IS NOT NULL AND r.verification_key<>k.verification_key
        AND r.verification_key<>r.executor_key AND r.verification_key<>r.writer_key
        AND lower(r.observer_id)<>lower(a.execution->>'WorkerID')
        AND encode(r.verification_key,'hex')<>lower(a.execution->>'WorkerID')
        AND d.authority->>'Key'=encode(k.verification_key,'hex')
        AND d.authority->'TargetDigest'=a.target_digest AND d.authority->'EffectDigest'=a.effect_digest
        AND d.authority->>'GrantDigest'=encode(sha256(convert_to(g.binding::text,'UTF8')),'hex')
$$;

CREATE FUNCTION containment_observation_facts(op text) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE facts jsonb; tenant text; gen uuid;
BEGIN
    IF session_user<>'fartex_containment_observer'
       OR current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'observation snapshot denied' USING ERRCODE='42501';
    END IF;
    SELECT a.tenant_id INTO tenant FROM containment_admissions a WHERE a.operation_id=op;
    -- As in 0048 the tenant mutex is containment_control. Lock it first,
    -- then the admission and observer before projecting the pinned control
    -- key. Reconciliation never locks the deployment stop switch.
    PERFORM FROM containment_control WHERE tenant_id=tenant FOR SHARE NOWAIT;
    PERFORM FROM containment_admissions WHERE operation_id=op AND tenant_id=tenant FOR UPDATE NOWAIT;
    SELECT r.generation INTO gen FROM containment_observers r
        JOIN containment_grants g ON g.operation_id=op
        JOIN containment_decisions d ON d.request_id=g.request_id AND d.kind='approve'
        WHERE r.tenant_id=tenant AND r.observer_id=d.authority#>>'{Inventory,observer}'
        AND r.incarnation=credential_broker_incarnation() AND r.expires_at>clock_timestamp()
        FOR SHARE OF r NOWAIT;
    facts:=containment_observation_snapshot(op,gen);
    IF facts IS NULL THEN RAISE EXCEPTION 'observation denied' USING ERRCODE='42501'; END IF;
    -- The admission lock serializes this operation. Use a new read-committed
    -- snapshot after acquiring it, including for raw SQL submissions.
    RETURN facts || (SELECT jsonb_build_object('PriorUpper',coalesce(max(h.upper_us),0),
        'PriorLower',coalesce(max(h.lower_us),0),'Ordinal',coalesce(max(h.ordinal),0)+1)
        FROM containment_observations h WHERE h.operation_id=op);
END
$$;

CREATE FUNCTION containment_attest(o jsonb, assessment jsonb) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE op text:=o->>'OperationID'; facts jsonb; ref record; receipt uuid; previous text; replay jsonb;
    source_at timestamptz:=(o->>'SourceTime')::timestamptz;
    observed timestamptz:=(o->>'ObservedAt')::timestamptz;
    assessed timestamptz:=(assessment->>'At')::timestamptz;
    source_us bigint:=(extract(epoch FROM source_at)*1000000)::bigint;
    uncertainty bigint:=(o->>'ClockUncertainty')::bigint/1000;
BEGIN
    IF session_user<>'fartex_containment_observer'
       OR octet_length(o::text)>131072 THEN
        RAISE EXCEPTION 'observation denied' USING ERRCODE='42501';
    END IF;
    facts:=containment_observation_facts(op);
    -- A lost response can be retried even after a later observation.
    -- Return only the commitment to the identical signed report.
    SELECT jsonb_build_object('At',h.assessed_at,'Digest',encode(h.verdict_digest,'hex'),
        'PriorUpper',h.prior_upper,'Reconciliation',h.reconciliation) INTO replay
        FROM containment_observations h WHERE h.operation_id=op AND h.generation=(facts->>'ObserverGeneration')::uuid
        AND h.evidence_digest=sha256(convert_to((o->'EvidenceIDs')::text,'UTF8')) AND h.report=o;
    IF FOUND THEN RETURN replay; END IF;
    IF (o->>'ObserverID'=facts->>'ObserverID' AND o->'ObserverGeneration'=facts->'ObserverGeneration'
        AND o->'TenantID'=facts#>'{Grant,Preview,Input,TenantID}' AND o->'CaseID'=facts#>'{Grant,Preview,Input,CaseID}'
        AND o->'Identity'=facts#>'{Grant,Preview,Input,Observed,Identity}'
        AND o->'PathID'=facts#>'{Grant,Preview,Input,Observed,PathID}'
        AND o->'TargetDigest'=facts->'TargetDigest' AND o->'EffectDigest'=facts->'EffectDigest'
        AND o->'AdmissionEpoch'=facts->'AdmissionEpoch' AND source_at>(facts->>'AdmittedAt')::timestamptz
        AND assessed<=clock_timestamp() AND length(decode(o->>'Signature','base64'))=64
        AND jsonb_array_length(o->'EvidenceIDs') BETWEEN 1 AND 64
        AND jsonb_array_length(o->'EvidenceDigests')=jsonb_array_length(o->'EvidenceIDs')
        AND jsonb_typeof(o->'ClockUncertainty')='number'
        AND uncertainty>=0 AND (o->>'ClockUncertainty')::bigint%1000=0
        AND source_us-uncertainty>extract(epoch FROM (facts->>'AdmittedAt')::timestamptz)*1000000
        AND source_us+uncertainty<=extract(epoch FROM observed)*1000000
        AND source_us+uncertainty>=(facts->>'PriorLower')::bigint) IS NOT TRUE THEN
        RAISE EXCEPTION 'observation denied' USING ERRCODE='42501';
    END IF;
    FOR ref IN SELECT * FROM jsonb_array_elements_text(o->'EvidenceIDs') WITH ORDINALITY ORDER BY ordinality LOOP
        IF previous COLLATE "C">=ref.value THEN RAISE EXCEPTION 'unordered evidence' USING ERRCODE='42501'; END IF;
        previous:=ref.value;
        PERFORM FROM containment_observation_evidence e WHERE e.id=ref.value::uuid
            AND e.id::text=ref.value AND e.operation_id=op AND e.generation::text=o->>'ObserverGeneration'
            AND e.source_time=source_at AND o->'EvidenceDigests'->(ref.ordinality::integer-1)=
                (SELECT jsonb_agg(get_byte(sha256(e.original),n) ORDER BY n) FROM generate_series(0,31) n);
        IF NOT FOUND THEN RAISE EXCEPTION 'missing original' USING ERRCODE='42501'; END IF;
    END LOOP;
    INSERT INTO containment_observations(operation_id,generation,source_time,observed_at,assessed_at,verdict_digest,report,
        ordinal,prior_upper,lower_us,upper_us,evidence_digest,reconciliation)
        VALUES(op,(o->>'ObserverGeneration')::uuid,source_at,observed,assessed,decode(assessment->>'Digest','hex'),o,
            (facts->>'Ordinal')::bigint,(facts->>'PriorUpper')::bigint,source_us-uncertainty,source_us+uncertainty,
            sha256(convert_to((o->'EvidenceIDs')::text,'UTF8')),(facts->>'Reconciliation')::boolean)
        RETURNING id INTO receipt;
    PERFORM audit_append(clock_timestamp(),facts->>'ObserverID','containment.attested','containment_observation',
        receipt::text,jsonb_build_object('operation_id',op,'case_id',o->>'CaseID','source_time',source_at,
            'clock_overlap',source_us-uncertainty<=(facts->>'PriorUpper')::bigint,
            'reconciliation',facts->'Reconciliation','candidate_digest',encode(decode(assessment->>'Digest','hex'),'hex')));
    RETURN NULL;
END
$$;

-- One statement snapshot, without retaining row locks during polling.
CREATE FUNCTION containment_observation_view(c uuid, op text, actor uuid, token bytea)
RETURNS TABLE(facts jsonb, candidate jsonb, assessed timestamptz, digest bytea)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET timezone='UTC' AS $$
BEGIN
    IF session_user<>'fartex_api'
       OR current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'observation view denied' USING ERRCODE='42501';
    END IF;
    PERFORM FROM sessions s JOIN operators p ON p.id=s.operator_id
        JOIN containment_members m ON m.operator_id=p.id AND m.case_id=c
        JOIN reach_cases rc ON rc.case_id=c
        JOIN containment_admissions a ON a.case_id=c AND a.operation_id=op AND a.tenant_id=rc.tenant_id
        WHERE s.token_hash=token AND p.id=actor AND p.disabled_at IS NULL AND m.named_human
        AND s.revoked_at IS NULL AND s.created_at<=clock_timestamp()
        AND least(m.expires_at,s.expires_at)>clock_timestamp();
    IF NOT FOUND THEN RETURN; END IF;
    SELECT h.report,h.assessed_at,h.verdict_digest,containment_observation_snapshot(op,h.generation)
        || jsonb_build_object('PriorUpper',h.prior_upper,'Reconciliation',h.reconciliation)
        INTO candidate,assessed,digest,facts
        FROM containment_observations h WHERE h.operation_id=op ORDER BY h.ordinal DESC LIMIT 1;
    IF FOUND AND facts IS NULL THEN RETURN; END IF;
    IF NOT FOUND THEN facts:='{}'::jsonb; END IF;
    RETURN NEXT;
END
$$;

DO $paths$
DECLARE s name:=current_schema(); f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY['containment_observation_facts(text)'::regprocedure,
        'containment_observation_snapshot(text,uuid)'::regprocedure,'containment_observer_guard()'::regprocedure,
        'containment_attest(jsonb,jsonb)'::regprocedure,'containment_observation_view(uuid,text,uuid,bytea)'::regprocedure]
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION containment_observation_facts(text),containment_attest(jsonb,jsonb) TO fartex_containment_observer;
GRANT EXECUTE ON FUNCTION containment_observation_view(uuid,text,uuid,bytea) TO fartex_api;
