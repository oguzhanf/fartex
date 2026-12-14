-- An alias hypothesis is a grounded assertion, never a decision to join.
ALTER TABLE graph_assertions DROP CONSTRAINT graph_assertions_predicate_check,
    ADD CONSTRAINT graph_assertions_predicate_check CHECK (predicate IN (
        'logged_on_to','ran_on','started','ran_as','runs_as','wrote','connected_to','connects_to',
        'connected_from','is_member_of','collected_from','produced','supports','involves')
        OR (predicate='possible_alias' AND body->>'Certainty'='possible'));

CREATE OR REPLACE FUNCTION graph_direction(p text,s text,d text) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT CASE
        WHEN p='possible_alias' THEN s=d AND s IN ('host','account','process','file','address')
        WHEN p='logged_on_to' THEN s='account' AND d='host'
        WHEN p='ran_on' THEN s='process' AND d='host'
        WHEN p='started' THEN s='process' AND d='process'
        WHEN p IN ('ran_as','runs_as') THEN s='process' AND d='account'
        WHEN p='wrote' THEN s='process' AND d='file'
        WHEN p IN ('connected_to','connects_to') THEN s='process' AND d='address'
        WHEN p='connected_from' THEN s='address' AND d IN ('host','process')
        WHEN p='is_member_of' THEN s='account' AND d='account'
        WHEN p='collected_from' THEN s='endpoint' AND d='collection'
        WHEN p='produced' THEN s='collection' AND d='evidence'
        WHEN p='supports' THEN s='evidence' AND d='finding'
        WHEN p='involves' THEN s='finding' AND d IN ('process','host','account','file','address')
        ELSE false END
$$;

CREATE TABLE identity_claims (
    case_id uuid NOT NULL,
    revision bigint NOT NULL,
    actor_id text NOT NULL,
    body jsonb NOT NULL,
    FOREIGN KEY (case_id,revision) REFERENCES graph_revisions(case_id,revision)
);
CREATE INDEX identity_claim_entity ON identity_claims(case_id,(body->>'EntityID'));
CREATE TABLE identity_merges (
    case_id uuid NOT NULL,
    id uuid NOT NULL DEFAULT gen_random_uuid(),
    revision bigint NOT NULL,
    actor_id text NOT NULL,
    canonical_id text NOT NULL,
    input jsonb NOT NULL,
    PRIMARY KEY (case_id,id),
    FOREIGN KEY (case_id,revision) REFERENCES graph_revisions(case_id,revision)
);
CREATE UNIQUE INDEX identity_delivery ON identity_merges(case_id,(input->>'IdempotencyKey'));
CREATE TABLE identity_reversals (
    case_id uuid NOT NULL,
    merge_id uuid NOT NULL,
    revision bigint NOT NULL,
    actor_id text NOT NULL,
    reason text NOT NULL,
    PRIMARY KEY (case_id,merge_id),
    FOREIGN KEY (case_id,merge_id) REFERENCES identity_merges(case_id,id),
    FOREIGN KEY (case_id,revision) REFERENCES graph_revisions(case_id,revision)
);

DO $tables$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['identity_claims','identity_merges','identity_reversals'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY',t);
        EXECUTE format('REVOKE ALL ON %I FROM PUBLIC',t);
        EXECUTE format('CREATE TRIGGER immutable BEFORE UPDATE OR DELETE ON %I
            FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change()',t);
        EXECUTE format('CREATE TRIGGER no_truncate BEFORE TRUNCATE ON %I
            FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change()',t);
    END LOOP;
END
$tables$;

CREATE FUNCTION identity_evidence_visible(c uuid,a text,r jsonb) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT graph_reference(c,r) IS TRUE AND graph_visible(c,a::uuid,(r->>'EvidenceID')::uuid)
$$;

-- Return only individual authorized links. A saved historical canonical ID
-- could disclose an entity reached through a now-revoked intermediate link.
CREATE FUNCTION identity_visible_merges(c uuid,a text,v bigint)
RETURNS TABLE(left_id text,right_id text) LANGUAGE sql STABLE SECURITY DEFINER AS $$
    WITH visible AS MATERIALIZED (
        SELECT n->>'id' id FROM graph_history(c,a::uuid,v) h,
            jsonb_array_elements(nullif(h.document->'Nodes','null')) n
    )
    SELECT m.input->>'LeftID',m.input->>'RightID' FROM identity_merges m
    WHERE m.case_id=c AND m.revision<=v AND NOT EXISTS (
        SELECT FROM identity_reversals u WHERE u.case_id=c AND u.merge_id=m.id AND u.revision<=v)
    AND NOT EXISTS (SELECT FROM jsonb_array_elements(m.input->'Evidence') r
        WHERE NOT identity_evidence_visible(c,a,r))
    AND m.input->>'LeftID' IN (SELECT id FROM visible)
    AND m.input->>'RightID' IN (SELECT id FROM visible)
$$;

CREATE FUNCTION identity_component(c uuid,seed text) RETURNS SETOF text LANGUAGE sql STABLE AS $$
    WITH RECURSIVE links AS MATERIALIZED (
        SELECT m.input->>'LeftID' l,m.input->>'RightID' r FROM identity_merges m
        WHERE m.case_id=c AND NOT EXISTS (
            SELECT FROM identity_reversals u WHERE u.case_id=c AND u.merge_id=m.id)
    ), component(id) AS (
        SELECT seed UNION
        SELECT CASE WHEN l=id THEN r ELSE l END FROM component JOIN links ON id IN (l,r)
    )
    SELECT id FROM component
$$;

-- Claims supplied by an operator are observations. Even matching stable IDs
-- cannot establish a trusted binding without a registered authority.
CREATE FUNCTION identity_check_claim(c uuid,a text,b jsonb) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT identity_evidence_visible(c,a,b->'Evidence')
        AND length(btrim(b->>'Value')) BETWEEN 1 AND 1024
        AND (b->>'ValidUntil' IS NULL OR b->>'ValidFrom' IS NULL
            OR (b->>'ValidFrom')::timestamptz < (b->>'ValidUntil')::timestamptz)
        AND CASE b->>'Kind'
            WHEN 'stable' THEN btrim(b#>>'{Scope,Authority}')<>''
            WHEN 'short' THEN btrim(b#>>'{Scope,ObservationScope}')<>'' AND graph_node_kind(c,b->>'EntityID')='host'
            WHEN 'fqdn' THEN graph_node_kind(c,b->>'EntityID')='host'
            WHEN 'address' THEN btrim(b#>>'{Scope,Vantage}')<>'' AND graph_node_kind(c,b->>'EntityID') IN ('host','address')
                AND host((b->>'Value')::inet)=b->>'Value'
            WHEN 'account' THEN graph_node_kind(c,b->>'EntityID')='account' AND btrim(b#>>'{Scope,Authority}')<>''
            ELSE false END
$$;

-- Only the batch that captured this revision, account and native source
-- may attach names. Derive the stable claim from the authority-scoped key,
-- never from a caller-selected stable value or the first display spelling.
CREATE FUNCTION identity_detect_claims(c uuid,v bigint,b jsonb) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    observation jsonb;
    ref jsonb;
    directory_key text;
    xid_now xid := pg_current_xact_id()::xid;
BEGIN
    IF NOT EXISTS (SELECT FROM graph_revisions g WHERE g.case_id=c AND g.revision=v
        AND g.actor_id='detect' AND g.xmin=xid_now) THEN
        RAISE EXCEPTION 'missing detection revision' USING ERRCODE='42501';
    END IF;
    FOR observation IN SELECT DISTINCT value FROM jsonb_array_elements(b) LOOP
        ref := observation->'Evidence';
        SELECT e.key INTO directory_key FROM entities e
        WHERE e.case_id=c AND e.id=substring(observation->>'EntityID' FROM 8)::uuid
            AND 'entity:'||e.id=observation->>'EntityID' AND e.kind='account' AND e.xmin=xid_now
            AND e.key ~ '^v2:directory:[0-9a-f]{64}$'
            AND e.attrs->>'directory_authority'=observation#>>'{Scope,Authority}';
        IF directory_key IS NULL OR (observation->>'Kind'='account'
            AND length(btrim(observation->>'Value')) BETWEEN 1 AND 512
            AND btrim(observation#>>'{Scope,Authority}')<>''
            AND observation->>'ValidFrom' IS NULL AND observation->>'ValidUntil' IS NULL
            AND graph_reference(c,ref)
            AND CASE ref->>'Kind'
                WHEN 'occurrence' THEN EXISTS (SELECT FROM finding_occurrences o
                    WHERE o.id=(ref->>'ObjectID')::bigint AND o.xmin=xid_now)
                WHEN 'match' THEN EXISTS (SELECT FROM detection_match_keys k
                    WHERE k.run_id=left(ref->>'ObjectID',36)::uuid AND k.rule_id=substring(ref->>'ObjectID' FROM 38)
                        AND k.channel||':'||k.record_id=ref->>'Locator' AND k.xmin=xid_now)
                ELSE false END) IS NOT TRUE THEN
            RAISE EXCEPTION 'invalid directory observation';
        END IF;
        INSERT INTO identity_claims(case_id,revision,actor_id,body) VALUES
            (c,v,'detect',observation),
            (c,v,'detect',observation||jsonb_build_object('Kind','stable','Value',directory_key));
    END LOOP;
END
$$;

CREATE FUNCTION identity_change(c uuid,a text,op text,b jsonb) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    head bigint;
    v bigint;
    stamp timestamptz;
    nodes jsonb;
    pending jsonb;
    decision jsonb;
    m identity_merges%ROWTYPE;
    u identity_reversals%ROWTYPE;
    members text[];
    left_ids text[];
    right_ids text[];
    canonical text;
    result jsonb;
BEGIN
    -- Until another reviewer role is approved, require both current graph
    -- access and case ownership. Serialize with every other graph producer.
    PERFORM FROM cases WHERE id=c AND created_by=a::uuid FOR UPDATE;
    IF NOT FOUND OR NOT graph_visible(c,a::uuid,NULL) THEN
        RAISE EXCEPTION 'identity review denied' USING ERRCODE='42501';
    END IF;
    head := graph_head(c);
    SELECT jsonb_object_agg(n->>'id',n->>'entity_kind') INTO nodes
        FROM graph_history(c,a::uuid,head) h,jsonb_array_elements(nullif(h.document->'Nodes','null')) n
        WHERE n->>'kind'='entity' AND EXISTS (
            SELECT FROM entities e WHERE e.case_id=c AND 'entity:'||e.id=n->>'id'
            AND e.kind=n->>'entity_kind' AND e.attrs->>'legacy_ambiguous' IS DISTINCT FROM 'true');
    IF op='claims' THEN
        IF coalesce(jsonb_array_length(b),0)=0 OR EXISTS (
            SELECT FROM jsonb_array_elements(b) x WHERE (nodes ? (x->>'EntityID')) IS NOT TRUE
                OR identity_check_claim(c,a,x) IS NOT TRUE) THEN
            RAISE EXCEPTION 'invalid identity observation';
        END IF;
        SELECT jsonb_agg(DISTINCT x) INTO pending FROM jsonb_array_elements(b) x
            WHERE NOT EXISTS (SELECT FROM identity_claims k WHERE k.case_id=c
                AND k.body->>'EntityID'=x->>'EntityID' AND k.body=x);
        IF pending IS NULL THEN
            RETURN jsonb_build_object('Revision',(SELECT max(k.revision) FROM identity_claims k
                WHERE k.case_id=c AND b @> jsonb_build_array(k.body)));
        END IF;
    ELSIF op IN ('merge','reverse') THEN
        IF coalesce(length(btrim(b->>'Reason')),0) NOT BETWEEN 1 AND 4096 THEN
            RAISE EXCEPTION 'missing or oversized identity decision reason';
        END IF;
        IF op='merge' THEN
            IF coalesce(length(btrim(b->>'IdempotencyKey')),0) NOT BETWEEN 1 AND 256 THEN
                RAISE EXCEPTION 'missing or oversized identity decision key';
            END IF;
            SELECT * INTO m FROM identity_merges WHERE case_id=c AND input->>'IdempotencyKey'=b->>'IdempotencyKey';
            IF m.id IS NOT NULL AND (m.input<>b OR m.actor_id<>a) THEN
                RAISE EXCEPTION 'conflicting identity delivery';
            END IF;
            decision := b;
        ELSE
            SELECT * INTO STRICT m FROM identity_merges WHERE case_id=c AND id=(b->>'ID')::uuid;
            decision := m.input;
        END IF;
        IF (nodes ? (decision->>'LeftID') AND nodes ? (decision->>'RightID')
            AND nodes->(decision->>'LeftID')=nodes->(decision->>'RightID')
            AND decision->>'LeftID'<>decision->>'RightID') IS NOT TRUE
            OR coalesce(jsonb_array_length(nullif(decision->'Evidence','null')),0)=0
            OR EXISTS (SELECT FROM jsonb_array_elements(decision->'Evidence') r
                WHERE NOT identity_evidence_visible(c,a,r)) THEN
            RAISE EXCEPTION 'identity decision outside review scope';
        END IF;
        IF m.id IS NOT NULL THEN
            -- A transitive canonical ID can depend on a different decision's
            -- evidence. Never return that ID through a retry after revocation.
            canonical := m.canonical_id;
            IF m.canonical_id NOT IN (decision->>'LeftID',decision->>'RightID') THEN
                WITH RECURSIVE links AS MATERIALIZED (
                    SELECT * FROM identity_visible_merges(c,a,m.revision)
                ), component(id) AS (
                    SELECT decision->>'LeftID' UNION
                    SELECT CASE WHEN left_id=id THEN right_id ELSE left_id END
                    FROM component JOIN links ON id IN (left_id,right_id)
                )
                SELECT min(id COLLATE "C") INTO canonical FROM component WHERE nodes ? id;
                -- A reversal can still withdraw the visible decision. Its
                -- response names the scoped component at the original revision.
                IF op='merge' AND canonical IS DISTINCT FROM m.canonical_id THEN
                    RAISE EXCEPTION 'identity review no longer visible';
                END IF;
            END IF;
            SELECT * INTO u FROM identity_reversals WHERE case_id=c AND merge_id=m.id;
            result := jsonb_build_object('ID',m.id,'CanonicalID',canonical,'ActorID',m.actor_id,
                'Input',m.input,'Revision',m.revision,'ReversedAt',u.revision);
            IF op='merge' OR (u.actor_id=a AND u.reason=b->>'Reason' AND u.revision=(b->>'Expected')::bigint+1) THEN
                RETURN result;
            END IF;
            IF u.revision IS NOT NULL THEN RAISE EXCEPTION 'merge already reversed'; END IF;
        END IF;
        IF head IS DISTINCT FROM (b->>'Expected')::bigint THEN
            RAISE EXCEPTION 'stale identity review';
        END IF;
        IF op='merge' THEN
            left_ids := ARRAY(SELECT identity_component(c,b->>'LeftID'));
            right_ids := ARRAY(SELECT identity_component(c,b->>'RightID'));
            members := left_ids||right_ids;
            IF left_ids && right_ids OR NOT (nodes ?& members) OR EXISTS (
                SELECT FROM identity_merges j,jsonb_array_elements(j.input->'Evidence') r
                WHERE j.case_id=c AND j.input->>'LeftID'=ANY(members)
                    AND NOT EXISTS (SELECT FROM identity_reversals z WHERE z.case_id=c AND z.merge_id=j.id)
                    AND NOT identity_evidence_visible(c,a,r)) OR EXISTS (
                SELECT FROM identity_claims k WHERE k.case_id=c AND k.body->>'EntityID'=ANY(members)
                    AND NOT identity_evidence_visible(c,a,k.body->'Evidence')) THEN
                RAISE EXCEPTION 'identity component unavailable';
            END IF;
            IF EXISTS (
                SELECT FROM identity_claims x JOIN identity_claims y ON x.case_id=y.case_id
                WHERE x.case_id=c AND x.body->>'EntityID'=ANY(left_ids) AND y.body->>'EntityID'=ANY(right_ids)
                AND ((x.body->>'Kind'='stable' AND y.body->>'Kind'='stable'
                        AND (x.body#>>'{Scope,Authority}'<>y.body#>>'{Scope,Authority}' OR x.body->>'Value'<>y.body->>'Value'))
                    OR (x.body->>'ValidUntil')::timestamptz <= (y.body->>'ValidFrom')::timestamptz
                    OR (y.body->>'ValidUntil')::timestamptz <= (x.body->>'ValidFrom')::timestamptz)) THEN
                RAISE EXCEPTION 'conflicting identity claims';
            END IF;
            SELECT min(id COLLATE "C") INTO canonical FROM unnest(members) id;
        END IF;
    ELSE
        RAISE EXCEPTION 'unknown identity operation';
    END IF;

    -- Only the overlay changes. Do not resnapshot unrelated physical rows or
    -- put a reviewer, reason, or evidence reference into the invalidation.
    v := head+1;
    stamp := clock_timestamp();
    INSERT INTO graph_revisions(case_id,revision,actor_id,recorded_at,checkpoint,mutation)
        VALUES(c,v,a,stamp,false,'{"Items":{},"Identity":true}');
    INSERT INTO case_events(case_id,at,type,payload) VALUES(c,stamp,'graph.changed','{}');
    IF op='claims' THEN
        INSERT INTO identity_claims(case_id,revision,actor_id,body)
            SELECT c,v,a,x FROM jsonb_array_elements(pending) x;
        RETURN jsonb_build_object('Revision',v);
    ELSIF op='merge' THEN
        INSERT INTO identity_merges(case_id,revision,actor_id,canonical_id,input)
            VALUES(c,v,a,canonical,b) RETURNING * INTO m;
        RETURN jsonb_build_object('ID',m.id,'CanonicalID',canonical,'ActorID',a,'Input',b,'Revision',v);
    ELSE
        INSERT INTO identity_reversals(case_id,merge_id,revision,actor_id,reason) VALUES(c,m.id,v,a,b->>'Reason');
        RETURN result||jsonb_build_object('ReversedAt',v);
    END IF;
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('graph_direction','identity_evidence_visible','identity_visible_merges',
            'identity_component','identity_check_claim','identity_change','identity_detect_claims')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION identity_visible_merges(uuid,text,bigint),identity_change(uuid,text,text,jsonb) TO fartex_api;
GRANT EXECUTE ON FUNCTION identity_detect_claims(uuid,bigint,jsonb) TO fartex_detect;

-- Keep every retained occurrence, including those with no recoverable host.
-- A NULL occurrence is the unsampled balance for that finding.
CREATE TABLE identity_lineage (
    case_id uuid NOT NULL REFERENCES cases(id),
    generation text NOT NULL,
    legacy_id uuid NOT NULL REFERENCES entities(id),
    entity_id uuid REFERENCES entities(id),
    finding_id uuid NOT NULL REFERENCES findings(id),
    occurrence_id bigint REFERENCES finding_occurrences(id),
    evidence_id uuid REFERENCES evidence(id),
    locator text,
    occurrence_count bigint NOT NULL CHECK (occurrence_count > 0),
    PRIMARY KEY (case_id, generation),
    CHECK (entity_id IS NULL OR (entity_id <> legacy_id AND occurrence_id IS NOT NULL
        AND evidence_id IS NOT NULL AND locator IS NOT NULL AND locator <> '')),
    CHECK (occurrence_id IS NULL OR occurrence_count = 1)
);
CREATE INDEX identity_lineage_legacy ON identity_lineage (case_id,legacy_id);
ALTER TABLE identity_lineage ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON identity_lineage FROM PUBLIC;
