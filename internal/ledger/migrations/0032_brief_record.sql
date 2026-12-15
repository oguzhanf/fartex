-- Provisional, awaiting owner. Only the migration owner can provision the
-- synthetic, release-safe source projection. No live M6 adapters or issuance.
CREATE TABLE brief_sources (
    case_id uuid NOT NULL REFERENCES cases,
    kind text NOT NULL CHECK (kind ~ '^[a-z][a-z0-9_]{0,63}$' AND kind <> 'judgement'),
    source_id text NOT NULL CHECK (source_id ~ '^[a-zA-Z0-9_-]{1,128}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    digest text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    locator text NOT NULL CHECK (locator ~ '^[a-zA-Z0-9_-]{1,128}$'),
    topic_key text NOT NULL CHECK (topic_key ~ '^[a-zA-Z0-9_-]{1,128}$'),
    recorded_at timestamptz NOT NULL,
    body text NOT NULL CHECK (length(body) BETWEEN 1 AND 4096),
    readable boolean NOT NULL DEFAULT true,
    restricted boolean NOT NULL DEFAULT false,
    withdrawn boolean NOT NULL DEFAULT false,
    independently_verified boolean NOT NULL DEFAULT false,
    claim_id uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE,
    PRIMARY KEY(case_id,kind,source_id,revision)
);
CREATE TABLE brief_work (
    case_id uuid PRIMARY KEY REFERENCES cases,
    revision bigint NOT NULL DEFAULT 0 CHECK (revision BETWEEN 0 AND 1000000000),
    record_revision bigint NOT NULL DEFAULT 0,
    cutoff timestamptz,
    policy_revision bigint NOT NULL DEFAULT 1 CHECK (policy_revision>0)
);
CREATE TABLE brief_claims (
    case_id uuid REFERENCES brief_work,
    id uuid NOT NULL,
    claim jsonb NOT NULL,
    status text NOT NULL CHECK(status IN ('pending','accepted','rejected')),
    decision bigint,
    PRIMARY KEY(case_id,id)
);
CREATE TABLE brief_decisions (
    case_id uuid REFERENCES brief_work,
    revision bigint NOT NULL,
    actor_id uuid NOT NULL REFERENCES operators,
    action text NOT NULL,
    reason text NOT NULL,
    claim jsonb NOT NULL,
    at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(case_id,revision)
);
CREATE TABLE brief_judgements (
    case_id uuid REFERENCES brief_work,
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES operators,
    rationale text NOT NULL,
    basis jsonb NOT NULL,
    ref jsonb NOT NULL,
    at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE brief_records (
    case_id uuid REFERENCES brief_work,
    revision bigint NOT NULL,
    record jsonb NOT NULL,
    decisions jsonb NOT NULL,
    PRIMARY KEY(case_id,revision)
);
CREATE TRIGGER brief_decision_frozen BEFORE UPDATE OR DELETE ON brief_decisions
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER brief_judgement_frozen BEFORE UPDATE OR DELETE ON brief_judgements
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER brief_record_frozen BEFORE UPDATE OR DELETE ON brief_records
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();

-- Use the same predicate for projection, review, promotion and retrieval.
CREATE FUNCTION brief_ref(c uuid,r jsonb,cutoff timestamptz) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN
    PERFORM FROM brief_sources s WHERE s.case_id=c AND s.kind=r->>'kind'
        AND s.source_id=r->>'id' AND s.revision::text=r->>'revision'
        AND s.digest=r->>'digest' AND s.locator=r->>'locator'
        AND s.recorded_at<=cutoff AND s.readable AND NOT s.restricted AND NOT s.withdrawn
        AND (s.kind<>'effect' OR s.independently_verified)
        AND NOT EXISTS (SELECT FROM brief_sources n WHERE n.case_id=c AND n.kind=s.kind
            AND n.source_id=s.source_id AND n.revision>s.revision AND n.recorded_at<=cutoff)
        FOR SHARE;
    RETURN FOUND;
END
$$;

-- Canonicalize unordered sets before storing or attesting a revision. The
-- primary fixture assigns both the immutable claim ID and scoped topic.
CREATE FUNCTION brief_claim(c uuid,x jsonb,cutoff timestamptz) RETURNS jsonb LANGUAGE plpgsql AS $$
DECLARE
    k text;
    r jsonb;
    refs jsonb;
    j text := x->>'judgement_id';
    instant jsonb := x->'when';
    bound timestamptz;
BEGIN
    IF (length(btrim(x->>'text')) BETWEEN 1 AND 4096
        AND length(x->>'certainty') BETWEEN 1 AND 64
        AND j IS NOT NULL AND (j<>'')=(x->>'certainty'='judgement')
        AND jsonb_array_length(x->'support') BETWEEN 1 AND 32
        AND jsonb_array_length(x->'products') BETWEEN 1 AND 5
        AND x->'products' <@ '["executive_briefing","scheduled_update","executive_outbrief","medium_outbrief","extreme_outbrief"]'
        AND (instant='null' OR (length(instant->>'zone')>0 AND length(instant->>'precision')>0
            AND coalesce(instant->>'earliest',instant->>'latest') IS NOT NULL
            AND coalesce((instant->>'earliest')::timestamptz <= (instant->>'latest')::timestamptz,true)))
        ) IS NOT TRUE THEN RAISE EXCEPTION 'invalid claim'; END IF;
    -- PostgreSQL rounds excess fractional digits. Truncate first to match
    -- the ledger clock and keep the original zone/offset on the interval.
    FOREACH k IN ARRAY ARRAY['earliest','latest'] LOOP
        IF instant->>k IS NOT NULL THEN
            bound:=regexp_replace(instant->>k,'([.][0-9]{6})[0-9]+','\1')::timestamptz;
            IF NOT isfinite(bound) THEN RAISE EXCEPTION 'invalid instant'; END IF;
            x:=jsonb_set(x,ARRAY['when',k],to_jsonb(to_char(bound AT TIME ZONE 'UTC',
                'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')));
        END IF;
    END LOOP;
    FOREACH k IN ARRAY ARRAY['support','contrary','qualifiers','products'] LOOP
        SELECT coalesce(jsonb_agg(DISTINCT value ORDER BY value),'[]') INTO refs
            FROM jsonb_array_elements(nullif(x->k,'null'));
        IF jsonb_array_length(refs)>32 THEN RAISE EXCEPTION 'claim too large'; END IF;
        x:=jsonb_set(x,ARRAY[k],refs);
    END LOOP;
    IF x->'contrary'<>'[]' AND NOT EXISTS
        (SELECT FROM jsonb_array_elements_text(x->'qualifiers') q WHERE length(btrim(q))>0)
        THEN RAISE EXCEPTION 'unqualified conflict'; END IF;
    IF NOT EXISTS (SELECT FROM brief_sources s JOIN jsonb_array_elements(x->'support') r1
        ON s.kind=r1->>'kind' AND s.source_id=r1->>'id' AND s.revision::text=r1->>'revision'
        WHERE s.case_id=c AND s.claim_id::text=x->>'id' AND s.topic_key=x->>'topic_key')
        THEN RAISE EXCEPTION 'invalid identity'; END IF;
    FOR r IN SELECT value FROM jsonb_array_elements((x->'support')||(x->'contrary')) LOOP
        IF r->>'kind'='judgement' THEN
            IF j IS DISTINCT FROM r->>'id' OR NOT EXISTS (SELECT FROM brief_judgements b
                WHERE b.case_id=c AND b.ref=r AND b.basis->>'claim_id'=x->>'id'
                AND b.basis->>'text'=x->>'text' AND (x->'support') @> (b.basis->'support'))
                THEN RAISE EXCEPTION 'invalid judgement'; END IF;
        ELSIF NOT brief_ref(c,r,cutoff) THEN RAISE EXCEPTION 'invalid reference';
        END IF;
    END LOOP;
    IF j<>'' AND NOT EXISTS (SELECT FROM jsonb_array_elements(x->'support') v
        WHERE v->>'kind'='judgement' AND v->>'id'=j) THEN RAISE EXCEPTION 'missing judgement'; END IF;
    RETURN x;
END
$$;

CREATE FUNCTION brief_command(c uuid,a uuid,op text,p jsonb) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE
    w brief_work;
    cur brief_claims;
    item jsonb;
    claims jsonb;
    decisions jsonb;
    result jsonb;
    checked jsonb;
    action text := p->>'action';
    reason text := p->>'reason_code';
    jid uuid;
    ref jsonb;
    cutoff_at timestamptz;
    rev bigint;
BEGIN
    PERFORM FROM cases WHERE id=c AND status='open' FOR UPDATE;
    IF NOT FOUND OR c::text IS DISTINCT FROM p->>'case_id' OR octet_length(p::text)>1250000
        THEN RAISE EXCEPTION 'unavailable'; END IF;
    PERFORM FROM operators WHERE id=a AND disabled_at IS NULL AND investigator FOR SHARE;
    IF NOT FOUND OR NOT graph_visible(c,a,NULL) THEN RAISE EXCEPTION 'unavailable'; END IF;
    INSERT INTO brief_work(case_id) VALUES(c) ON CONFLICT DO NOTHING;
    SELECT * INTO STRICT w FROM brief_work WHERE case_id=c FOR UPDATE;
    rev:=w.revision+1;

    IF op='get' THEN
        SELECT record INTO STRICT result FROM brief_records
            WHERE case_id=c AND revision=(p->>'revision')::bigint AND record->'key'=p;
        IF result->>'support_policy_revision' IS DISTINCT FROM w.policy_revision::text
            THEN RAISE EXCEPTION 'policy changed'; END IF;
        FOR item IN SELECT value FROM jsonb_array_elements(result->'claims') LOOP
            PERFORM brief_claim(c,item,(result->>'cutoff')::timestamptz);
        END LOOP;
        RETURN result;
    END IF;

    IF op IN ('project','stage') THEN
        cutoff_at:=(p->>'cutoff')::timestamptz;
        IF p->>'base_revision' IS DISTINCT FROM w.revision::text OR cutoff_at IS NULL
            OR NOT isfinite(cutoff_at) OR cutoff_at>clock_timestamp() OR cutoff_at<w.cutoff
            THEN RAISE EXCEPTION 'invalid window'; END IF;
    ELSIF p->>'expected_work_revision' IS DISTINCT FROM w.revision::text
        THEN RAISE EXCEPTION 'stale work';
    END IF;

    IF op='project' THEN
        SELECT coalesce(jsonb_agg(jsonb_build_object(
            'id',s.claim_id,'topic_key',s.topic_key,'revision',rev::text,
            'text',s.body,'certainty','reported','judgement_id','','when',null,
            'qualifiers','[]'::jsonb,'support',jsonb_build_array(s.r),'contrary','[]'::jsonb,
            'products','["executive_briefing","scheduled_update","executive_outbrief","medium_outbrief","extreme_outbrief"]'::jsonb)
            ORDER BY s.source_id,s.kind),'[]') INTO claims
        FROM (SELECT b.*,jsonb_build_object('kind',kind,'id',source_id,'digest',digest,
            'revision',revision::text,'locator',locator) r FROM brief_sources b WHERE case_id=c) s
        WHERE brief_ref(c,s.r,cutoff_at);
        IF jsonb_array_length(claims)>128 THEN RAISE EXCEPTION 'window too large'; END IF;
        RETURN p||jsonb_build_object('claims',claims,'cutoff',cutoff_at);
    ELSIF op='stage' THEN
        IF (jsonb_array_length(p->'claims') BETWEEN 1 AND 128) IS NOT TRUE
            THEN RAISE EXCEPTION 'invalid work size'; END IF;
        DELETE FROM brief_claims WHERE case_id=c;
        FOR item IN SELECT value FROM jsonb_array_elements(p->'claims') LOOP
            IF item->>'revision' IS DISTINCT FROM rev::text OR item->>'judgement_id' IS DISTINCT FROM ''
                THEN RAISE EXCEPTION 'invalid revision'; END IF;
            item:=brief_claim(c,item,cutoff_at);
            INSERT INTO brief_claims VALUES(c,(item->>'id')::uuid,item,'pending',NULL);
        END LOOP;
        w.cutoff:=cutoff_at;
        result:=to_jsonb(rev);
    ELSIF op IN ('review','judge') THEN
        SELECT * INTO STRICT cur FROM brief_claims WHERE case_id=c AND id=(p->>'claim_id')::uuid;
        IF cur.claim->>'revision' IS DISTINCT FROM
            (CASE WHEN op='judge' THEN p->>'claim_revision' ELSE p->>'expected_claim_revision' END)
            THEN RAISE EXCEPTION 'stale claim'; END IF;
        item:=cur.claim;
        IF op='judge' THEN
            SELECT jsonb_agg(value ORDER BY value) INTO checked FROM jsonb_array_elements(p->'support');
            IF (length(btrim(p->>'rationale')) BETWEEN 1 AND 4096
                AND p->>'certainty'='judgement' AND checked=item->'support'
                AND item->>'judgement_id'='') IS NOT TRUE THEN RAISE EXCEPTION 'invalid judgement'; END IF;
            jid:=gen_random_uuid();
            p:=p||jsonb_build_object('support',checked,'actor',a,'text',item->>'text','id',jid);
            ref:=jsonb_build_object('kind','judgement','id',jid,'revision','1','locator',jid,
                'digest',encode(sha256(convert_to('brief-judgement-v1:'||p::text,'UTF8')),'hex'));
            INSERT INTO brief_judgements(case_id,id,actor_id,rationale,basis,ref)
                VALUES(c,jid,a,p->>'rationale',p,ref);
            item:=item||jsonb_build_object('certainty','judgement','judgement_id',jid,
                'support',(item->'support')||ref);
            action:='judge';
            reason:='judgement';
            result:=ref;
        ELSE
            IF (action IN ('accept','reject','edit') AND reason ~ '^[a-zA-Z0-9_-]{1,64}$'
                AND (action='edit')=(p->'replacement'<>'null')) IS NOT TRUE
                THEN RAISE EXCEPTION 'invalid decision'; END IF;
            IF action='edit' THEN
                item:=p->'replacement';
                IF item->>'id' IS DISTINCT FROM cur.id::text
                    OR item->>'topic_key' IS DISTINCT FROM cur.claim->>'topic_key'
                    OR item->>'judgement_id' IS DISTINCT FROM ''
                    THEN RAISE EXCEPTION 'identity changed'; END IF;
            ELSIF action='accept' THEN
                SELECT jsonb_agg(value ORDER BY value) INTO checked FROM jsonb_array_elements(p->'checked_support');
                IF checked IS DISTINCT FROM (SELECT jsonb_agg(value ORDER BY value)
                    FROM jsonb_array_elements((item->'support')||(item->'contrary')))
                    THEN RAISE EXCEPTION 'attestation mismatch'; END IF;
            END IF;
            result:=to_jsonb(rev);
        END IF;
        IF action IN ('edit','judge') THEN
            item:=item||jsonb_build_object('revision',((cur.claim->>'revision')::bigint+1)::text);
        END IF;
        IF action<>'reject' THEN item:=brief_claim(c,item,w.cutoff); END IF;
        INSERT INTO brief_decisions(case_id,revision,actor_id,action,reason,claim)
            VALUES(c,rev,a,action,reason,item);
        UPDATE brief_claims SET claim=item,decision=rev,
            status=CASE action WHEN 'accept' THEN 'accepted' WHEN 'reject' THEN 'rejected' ELSE 'pending' END
            WHERE case_id=c AND id=cur.id;
    ELSIF op='promote' THEN
        IF p->>'expected_record_revision' IS DISTINCT FROM w.record_revision::text
            OR EXISTS (SELECT FROM brief_claims WHERE case_id=c AND status='pending')
            THEN RAISE EXCEPTION 'unresolved work'; END IF;
        SELECT jsonb_agg(b.claim ORDER BY b.id),
            jsonb_agg(jsonb_build_object('actor',d.actor_id,'decision',d.revision::text,'reason',d.reason) ORDER BY b.id)
            INTO claims,decisions
            FROM brief_claims b JOIN brief_decisions d ON d.case_id=b.case_id AND b.decision=d.revision
            WHERE b.case_id=c AND b.status='accepted' AND d.action='accept' AND d.claim=b.claim;
        IF claims IS NULL OR EXISTS (SELECT FROM jsonb_array_elements(claims) x
            GROUP BY x->>'topic_key' HAVING count(*)>1)
            THEN RAISE EXCEPTION 'missing or incompatible claims'; END IF;
        FOR item IN SELECT value FROM jsonb_array_elements(claims) LOOP
            PERFORM brief_claim(c,item,w.cutoff);
            -- Consider every readable alternative at cutoff, even if the
            -- candidate set omitted it. A secondary citation cannot stand
            -- in for the conflicting observation's own reference.
            IF EXISTS (SELECT FROM brief_sources origin
                JOIN brief_sources other ON other.case_id=origin.case_id
                    AND other.topic_key=origin.topic_key AND other.body<>origin.body
                CROSS JOIN LATERAL (SELECT jsonb_build_object('kind',other.kind,'id',other.source_id,
                    'revision',other.revision::text,'digest',other.digest,'locator',other.locator) r) alt
                WHERE origin.case_id=c AND origin.claim_id=(item->>'id')::uuid
                    AND brief_ref(c,alt.r,w.cutoff)
                    AND NOT EXISTS (SELECT FROM jsonb_array_elements(item->'contrary') link WHERE link=alt.r))
                THEN RAISE EXCEPTION 'unlinked alternative'; END IF;
        END LOOP;
        w.record_revision:=w.record_revision+1;
        result:=jsonb_build_object('key',jsonb_build_object('case_id',c,'revision',w.record_revision::text),
            'cutoff',w.cutoff,'claims',claims,'support_policy_revision',w.policy_revision::text);
        result:=jsonb_set(result,'{key,digest}',to_jsonb(encode(sha256(convert_to(
            'brief-record-v1:'||jsonb_build_array(result,decisions)::text,'UTF8')),'hex')));
        INSERT INTO brief_records VALUES(c,w.record_revision,result,decisions);
    ELSE RAISE EXCEPTION 'unknown operation';
    END IF;

    UPDATE brief_work SET cutoff=w.cutoff,revision=rev,record_revision=w.record_revision WHERE case_id=c;
    INSERT INTO audit_log(actor,action,object_type,object_id,detail)
        VALUES(a::text,'brief.'||op,'case',c::text,jsonb_build_object('revision',rev::text));
    RETURN result;
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('brief_command','brief_ref','brief_claim')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION brief_command(uuid,uuid,text,jsonb) TO fartex_api;
