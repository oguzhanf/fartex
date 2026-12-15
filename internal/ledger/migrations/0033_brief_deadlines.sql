-- Provisional, awaiting owner. No profile, calendar or authority is seeded.
-- Only isolated fixture provisioning may insert a choice. Each row pins
-- the entire policy revision, explicit branch/trigger and reference result.
CREATE TABLE brief_clock_choices (
    case_id uuid NOT NULL REFERENCES cases,
    actor_id uuid NOT NULL REFERENCES operators,
    choice jsonb NOT NULL,
    profile jsonb NOT NULL,
    calendar jsonb NOT NULL DEFAULT '{}',
    estimate jsonb NOT NULL,
    lane text NOT NULL CHECK(lane ~ '^[a-zA-Z0-9_-]{1,64}$'),
    receipt_id uuid,
    decision_id text GENERATED ALWAYS AS (choice->>'decision_id') STORED,
    PRIMARY KEY(case_id,decision_id),
    CHECK (decision_id ~ '^[a-zA-Z0-9_-]{1,128}$'),
    CHECK ((choice->'rule'=profile->'ref' AND choice->'rule'=estimate->'rule'
        AND choice->>'case_id'=case_id::text AND estimate->>'decision_id'=decision_id
        AND estimate->>'state' IN ('pending','estimate','date_only','exception','does_not_apply')
        AND NOT estimate ? 'receipt') IS TRUE)
);
CREATE TABLE brief_triggers (
    case_id uuid NOT NULL REFERENCES cases,
    id uuid NOT NULL,
    actor_id uuid NOT NULL REFERENCES operators,
    event jsonb NOT NULL,
    prior uuid,
    PRIMARY KEY(case_id,id),
    FOREIGN KEY(case_id,prior) REFERENCES brief_triggers,
    UNIQUE(case_id,prior)
);
CREATE TABLE brief_deadlines (
    case_id uuid NOT NULL REFERENCES cases,
    id uuid NOT NULL,
    actor_id uuid NOT NULL REFERENCES operators,
    decision_id text NOT NULL,
    lane text NOT NULL,
    prior uuid,
    result jsonb NOT NULL,
    recorded_at timestamptz NOT NULL,
    revision bigint NOT NULL,
    PRIMARY KEY(case_id,id),
    FOREIGN KEY(case_id,decision_id) REFERENCES brief_clock_choices,
    FOREIGN KEY(case_id,prior) REFERENCES brief_deadlines,
    UNIQUE(case_id,decision_id),
    UNIQUE(case_id,lane,revision)
);
CREATE TRIGGER brief_clock_choice_frozen BEFORE UPDATE OR DELETE ON brief_clock_choices
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER brief_trigger_frozen BEFORE UPDATE OR DELETE ON brief_triggers
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER brief_deadline_frozen BEFORE UPDATE OR DELETE ON brief_deadlines
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();

-- Every Task 1 lookup, including a frozen cutoff, must still have live
-- access to the observation and any receipt behind a projected clock.
ALTER FUNCTION brief_ref(uuid,jsonb,timestamptz) RENAME TO brief_base_ref;
CREATE FUNCTION brief_ref(c uuid,r jsonb,cutoff timestamptz) RETURNS boolean LANGUAGE plpgsql AS $$
DECLARE d jsonb;
BEGIN
    IF NOT brief_base_ref(c,r,cutoff) THEN RETURN false; END IF;
    IF r->>'kind'<>'deadline' THEN RETURN true; END IF;
    SELECT result INTO d FROM brief_deadlines WHERE case_id=c AND id::text=r->>'id';
    RETURN FOUND AND (d->>'trigger_id'='' OR brief_base_ref(c,d->'basis',clock_timestamp()))
        AND (NOT d ? 'receipt' OR brief_base_ref(c,d#>'{receipt,basis}',clock_timestamp()));
END
$$;

CREATE FUNCTION brief_clock(c uuid,a uuid,op text,p jsonb) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE
    stamp timestamptz;
    key uuid:=gen_random_uuid();
    prior_id uuid;
    observed jsonb;
    receipt jsonb;
    cfg brief_clock_choices;
    previous brief_deadlines;
    result jsonb;
    req jsonb;
    basis jsonb;
    rev bigint:=1;
    summary text;
BEGIN
    PERFORM FROM cases WHERE id=c AND status='open' FOR UPDATE;
    IF NOT FOUND OR octet_length(p::text)>1250000 THEN RAISE EXCEPTION 'unavailable'; END IF;
    PERFORM FROM operators WHERE id=a AND disabled_at IS NULL AND investigator FOR SHARE;
    IF NOT FOUND OR NOT graph_visible(c,a,NULL) THEN RAISE EXCEPTION 'unavailable'; END IF;
    stamp:=clock_timestamp();
    IF op='list' THEN
        SELECT coalesce(jsonb_agg(d.result ORDER BY d.recorded_at,d.revision,d.id),'[]')
        INTO result FROM brief_deadlines d WHERE d.case_id=c
            AND (d.result->>'trigger_id'='' OR brief_base_ref(c,d.result->'basis',stamp))
            AND (NOT d.result ? 'receipt' OR brief_base_ref(c,d.result#>'{receipt,basis}',stamp));
        RETURN result;
    ELSIF op='record' THEN
        basis:=p->'basis';
        IF (p->>'kind' ~ '^[a-z][a-z0-9_]{0,55}$'
            AND basis->>'kind'='event_'||(p->>'kind') AND brief_ref(c,basis,stamp)
            AND length(p#>>'{at,zone}') BETWEEN 1 AND 128
            AND length(p#>>'{at,precision}') BETWEEN 1 AND 32
            AND isfinite((p#>>'{at,earliest}')::timestamptz)
            AND (p#>>'{at,earliest}')::timestamptz <= (p#>>'{at,latest}')::timestamptz
            AND (p#>>'{at,latest}')::timestamptz <= stamp) IS NOT TRUE
            THEN RAISE EXCEPTION 'invalid event'; END IF;
        prior_id:=nullif(p->>'supersedes_id','')::uuid;
        IF prior_id IS NOT NULL THEN
            SELECT event INTO STRICT observed FROM brief_triggers WHERE case_id=c AND id=prior_id;
            IF observed->>'kind'<>p->>'kind' OR NOT brief_base_ref(c,observed->'basis',stamp)
                THEN RAISE EXCEPTION 'unrelated event'; END IF;
            UPDATE brief_sources s SET withdrawn=true FROM brief_deadlines d
                WHERE s.case_id=c AND s.kind='deadline' AND s.source_id=d.id::text AND d.case_id=c
                AND (d.result->>'trigger_id'=prior_id::text OR d.result#>>'{receipt,id}'=prior_id::text);
        END IF;
        IF p ? 'confirmed_due' AND p->>'kind'<>'authority_request' THEN RAISE EXCEPTION 'unexpected due'; END IF;
        result:=jsonb_build_object('id',key,'recorded_at',stamp,'kind',p->>'kind',
            'at',p->'at','basis',basis,'supersedes_id',coalesce(prior_id::text,''));
        IF p ? 'confirmed_due' THEN result:=result||jsonb_build_object('confirmed_due',p->'confirmed_due'); END IF;
        INSERT INTO brief_triggers VALUES(c,key,a,result,prior_id);
    ELSIF op IN ('resolve','save') THEN
        req:=CASE WHEN op='save' THEN p->'choice' ELSE p END;
        SELECT * INTO STRICT cfg FROM brief_clock_choices
            WHERE case_id=c AND actor_id=a AND choice=req FOR SHARE;
        IF EXISTS (SELECT FROM brief_clock_choices other WHERE other.case_id=c
            AND other.profile->'ref'=cfg.profile->'ref' AND other.profile<>cfg.profile)
            THEN RAISE EXCEPTION 'conflicting profile revisions'; END IF;
        IF (stamp >= (cfg.profile->>'effective_from')::timestamptz
            AND (cfg.profile->>'effective_until' IS NULL OR stamp < (cfg.profile->>'effective_until')::timestamptz))
            IS NOT TRUE THEN RAISE EXCEPTION 'inactive revision'; END IF;
        IF req->>'trigger_id'<>'' THEN
            SELECT event INTO STRICT observed FROM brief_triggers t
                WHERE t.case_id=c AND t.id::text=req->>'trigger_id'
                AND t.event->>'kind'=cfg.profile->>'trigger_kind'
                AND (t.event#>>'{at,earliest}')::timestamptz >= (cfg.profile->>'effective_from')::timestamptz
                AND brief_ref(c,t.event->'basis',stamp)
                AND NOT EXISTS(SELECT FROM brief_triggers x WHERE x.case_id=c AND x.prior=t.id);
        END IF;
        IF op='resolve' THEN
            RETURN jsonb_build_object('profile',cfg.profile,'calendar',cfg.calendar,'trigger',observed,'as_of',stamp);
        END IF;
        IF cfg.estimate IS DISTINCT FROM p->'estimate'
            OR cfg.estimate->>'trigger_id' IS DISTINCT FROM req->>'trigger_id'
            OR (observed IS NOT NULL AND cfg.estimate->'basis' IS DISTINCT FROM observed->'basis')
            OR (observed IS NULL AND cfg.estimate->>'state'<>'pending')
            THEN RAISE EXCEPTION 'unverified estimate'; END IF;
        SELECT * INTO previous FROM brief_deadlines WHERE case_id=c AND lane=cfg.lane
            ORDER BY revision DESC LIMIT 1;
        prior_id:=nullif(req->>'supersedes_id','')::uuid;
        IF previous.id IS DISTINCT FROM prior_id THEN RAISE EXCEPTION 'stale choice'; END IF;
        IF prior_id IS NOT NULL THEN
            rev:=previous.revision+1;
            UPDATE brief_sources SET withdrawn=true WHERE case_id=c AND kind='deadline' AND source_id=prior_id::text;
        END IF;
        result:=cfg.estimate||jsonb_build_object('id',key);
        IF cfg.receipt_id IS NOT NULL THEN
            SELECT event INTO STRICT receipt FROM brief_triggers t WHERE t.case_id=c AND t.id=cfg.receipt_id
                AND t.event->>'kind'='submission'
                AND (t.event#>>'{at,latest}')::timestamptz >= (observed#>>'{at,earliest}')::timestamptz
                AND brief_ref(c,t.event->'basis',stamp)
                AND NOT EXISTS(SELECT FROM brief_triggers x WHERE x.case_id=c AND x.prior=t.id);
            IF result->>'state' NOT IN ('estimate','date_only') THEN RAISE EXCEPTION 'invalid receipt'; END IF;
            result:=result||jsonb_build_object('receipt',receipt,'state','fulfilled');
        END IF;
        INSERT INTO brief_deadlines VALUES(c,key,a,cfg.decision_id,cfg.lane,prior_id,result,stamp,rev);
        summary:=concat_ws(' ','Notification tracking aid',req#>>'{rule,id}',result->>'state',
            nullif(result->>'reason_code',''),result#>>'{due,earliest}',result#>>'{due,latest}',
            nullif(result->>'due_date',''),nullif(result->>'latest_due_date',''));
        INSERT INTO brief_sources(case_id,kind,source_id,revision,digest,locator,topic_key,recorded_at,body)
            VALUES(c,'deadline',key::text,rev,encode(sha256(convert_to(
                'brief-clock-v1:'||jsonb_build_array(result,observed,cfg.profile,cfg.calendar,req)::text,'UTF8')),'hex'),
                key::text,'clock_'||cfg.lane,stamp,summary);
    ELSE RAISE EXCEPTION 'unknown operation';
    END IF;
    INSERT INTO audit_log(actor,action,object_type,object_id,detail)
        VALUES(a::text,'brief.clock.'||op,'case',c::text,jsonb_build_object('id',key));
    RETURN result;
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('brief_clock','brief_ref','brief_base_ref')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION brief_clock(uuid,uuid,text,jsonb) TO fartex_api;
