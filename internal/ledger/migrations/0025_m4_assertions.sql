-- The case lock orders commits. No runtime role can read raw snapshots or
-- assertion bodies, even if granted table access by a future migration.
CREATE TABLE graph_revisions (
    case_id uuid NOT NULL REFERENCES cases(id),
    revision bigint NOT NULL CHECK (revision > 0),
    actor_id text NOT NULL,
    recorded_at timestamptz NOT NULL,
    checkpoint boolean NOT NULL,
    mutation jsonb NOT NULL,
    PRIMARY KEY(case_id,revision)
);
ALTER TABLE graph_revisions ENABLE ROW LEVEL SECURITY;
CREATE TRIGGER graph_revisions_immutable BEFORE UPDATE OR DELETE ON graph_revisions
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER graph_revisions_no_truncate BEFORE TRUNCATE ON graph_revisions
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

CREATE FUNCTION graph_visible(p_case uuid,p_actor uuid,p_evidence uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT EXISTS (SELECT FROM cases c JOIN operators o ON o.id=p_actor
        WHERE c.id=p_case AND o.disabled_at IS NULL AND o.investigator
        AND CASE WHEN EXISTS (SELECT FROM reach_cases rc WHERE rc.case_id=c.id)
            THEN EXISTS (SELECT FROM reach_read_memberships(c.id,o.id)) ELSE c.created_by=o.id END)
    AND (p_evidence IS NULL OR EXISTS (
        SELECT FROM evidence e WHERE e.id=p_evidence AND e.case_id=p_case
        AND NOT EXISTS (SELECT FROM brokered_artifacts b WHERE b.case_id=e.case_id AND b.sha256=e.sha256 AND b.restricted)
        AND (NOT EXISTS (SELECT FROM analysis_sources s WHERE s.case_id=p_case AND s.evidence_id=p_evidence)
            OR lake_detection_read_scope(p_case,p_evidence,p_actor) IS NOT NULL)))
$$;

-- Entity identifiers carry an outer node type and a case-local subtype.
CREATE FUNCTION graph_node_kind(c uuid,n text) RETURNS text
LANGUAGE sql STABLE AS $$
    SELECT CASE split_part(n,':',1)
        WHEN 'entity' THEN (SELECT kind FROM entities WHERE case_id=c AND id=split_part(n,':',2)::uuid)
        WHEN 'finding' THEN (SELECT 'finding' FROM findings WHERE case_id=c AND id=split_part(n,':',2)::uuid)
        WHEN 'evidence' THEN (SELECT 'evidence' FROM evidence WHERE case_id=c AND id=split_part(n,':',2)::uuid)
        WHEN 'collection' THEN (SELECT 'collection' FROM collections WHERE case_id=c AND id=split_part(n,':',2)::uuid)
        WHEN 'endpoint' THEN (SELECT 'endpoint' FROM collections WHERE case_id=c AND endpoint_id=split_part(n,':',2)::uuid LIMIT 1)
    END WHERE n ~ '^[a-z]+:[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$'
$$;

CREATE FUNCTION graph_direction(p text,s text,d text) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT CASE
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

CREATE TABLE graph_assertions (
    case_id uuid NOT NULL,
    revision bigint NOT NULL,
    actor_id text NOT NULL,
    assertion_id text NOT NULL CHECK (btrim(assertion_id)<>''),
    idempotency_key text NOT NULL CHECK (btrim(idempotency_key)<>''),
    predicate text NOT NULL CHECK (predicate IN ('logged_on_to','ran_on','started','ran_as','runs_as',
        'wrote','connected_to','connects_to','connected_from','is_member_of','collected_from',
        'produced','supports','involves')),
    body jsonb NOT NULL,
    PRIMARY KEY(case_id,assertion_id,revision),
    UNIQUE(case_id,idempotency_key),
    FOREIGN KEY(case_id,revision) REFERENCES graph_revisions(case_id,revision),
    CHECK ((body->>'ID'=assertion_id AND body->>'IdempotencyKey'=idempotency_key
        AND body->>'Predicate'=predicate AND body->>'SourceID'<>body->>'TargetID') IS TRUE),
    CHECK ((body->>'Certainty' IN ('observed','inferred','possible')
        AND body->>'Review' IN ('unreviewed','accepted','disputed','rejected','superseded')) IS TRUE)
);
ALTER TABLE graph_assertions ENABLE ROW LEVEL SECURITY;
-- A cross-table CHECK would depend on pg_restore data order.
CREATE FUNCTION graph_assertion_direction() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF graph_direction(NEW.predicate,graph_node_kind(NEW.case_id,NEW.body->>'SourceID'),
            graph_node_kind(NEW.case_id,NEW.body->>'TargetID')) IS NOT TRUE THEN
        RAISE check_violation USING MESSAGE='invalid assertion direction';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER graph_assertion_direction BEFORE INSERT ON graph_assertions
    FOR EACH ROW EXECUTE FUNCTION graph_assertion_direction();
CREATE TRIGGER graph_assertions_immutable BEFORE UPDATE OR DELETE ON graph_assertions
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER graph_assertions_no_truncate BEFORE TRUNCATE ON graph_assertions
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

CREATE FUNCTION graph_refs(b jsonb) RETURNS SETOF jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT jsonb_array_elements(coalesce(nullif(b->'Evidence','null'),'[]') ||
        coalesce(nullif(b#>'{Reason,Premises}','null'),'[]'))
$$;

-- A locator must come from the same original as the cited object. A record
-- outside the bounded occurrence sample still has its exact match key.
CREATE FUNCTION graph_reference(c uuid,r jsonb) RETURNS boolean LANGUAGE plpgsql STABLE AS $$
DECLARE
    eid uuid := (r->>'EvidenceID')::uuid;
    obj text := r->>'ObjectID';
    loc text := r->>'Locator';
    rec text;
BEGIN
    IF eid IS NULL OR eid::text<>r->>'EvidenceID' OR NOT EXISTS (
        SELECT FROM evidence e WHERE e.id=eid AND e.case_id=c) THEN
        RETURN false;
    END IF;
    CASE r->>'Kind'
    WHEN 'evidence' THEN
        RETURN EXISTS (SELECT FROM evidence e WHERE e.id=eid AND obj=e.id::text AND loc='sha256:'||e.sha256);
    WHEN 'occurrence' THEN
        RETURN EXISTS (SELECT FROM finding_occurrences o
            WHERE o.id=obj::bigint AND o.case_id=c AND o.evidence_id=eid
                AND ((o.lake_locator IS NULL AND loc=o.channel||':'||o.record_id::text)
                    OR EXISTS (SELECT FROM lake_detection_receipts m
                        WHERE m.case_id=c AND m.evidence_id=eid AND m.occurrence_id=o.id
                            AND m.locator=loc AND analysis_scope_live(c,eid,m.scope_generation))));
    WHEN 'match' THEN
        -- The exact match key survives occurrence sampling. Parse only the
        -- UUID prefix and final record suffix; rules and channels may contain ':'.
        rec := split_part(loc,':',-1);
        IF substring(obj,37,1) IS DISTINCT FROM ':' OR rec !~ '^(0|[1-9][0-9]{0,19})$'
            OR position(':' IN loc)=0 THEN RETURN false; END IF;
        RETURN EXISTS (SELECT FROM detection_runs d JOIN detection_match_keys k ON k.run_id=d.id
            WHERE d.id=left(obj,36)::uuid AND d.case_id=c AND d.evidence_id=eid
                AND k.rule_id=substring(obj FROM 38) AND k.channel=left(loc,-length(rec)-1)
                AND k.record_id=rec::numeric);
    WHEN 'edge_source' THEN
        RETURN EXISTS (SELECT FROM edges x JOIN edge_sources s ON s.edge_id=x.id
            WHERE x.case_id=c AND x.id=obj::uuid AND s.evidence_id=eid
                AND loc=s.channel||':'||s.record_id::text);
    ELSE RETURN false;
    END CASE;
END
$$;

CREATE FUNCTION graph_assertion_visible(c uuid,a uuid,b jsonb) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT graph_visible(c,a,NULL) AND NOT EXISTS (SELECT FROM graph_refs(b) r
        WHERE NOT graph_visible(c,a,(r->>'EvidenceID')::uuid)
            OR (r->>'Kind'='occurrence' AND NOT graph_reference(c,r)))
    AND NOT EXISTS (SELECT FROM (VALUES (b->>'SourceID'),(b->>'TargetID')) AS nodes(n)
        CROSS JOIN LATERAL (
            SELECT e.id FROM evidence e WHERE e.case_id=c AND n='evidence:'||e.id::text
            UNION SELECT f.evidence_id FROM findings f WHERE f.case_id=c AND n='finding:'||f.id::text
            UNION SELECT fe.evidence_id FROM finding_evidence fe JOIN findings f ON f.id=fe.finding_id
                WHERE f.case_id=c AND n='finding:'||f.id::text
        ) AS original(id) WHERE NOT graph_visible(c,a,original.id))
$$;

CREATE FUNCTION graph_store_assertion(c uuid,v bigint,a text,b jsonb) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE prior graph_assertions%ROWTYPE;
BEGIN
    IF NOT EXISTS (SELECT FROM graph_revisions g WHERE g.case_id=c AND g.revision=v
        AND g.actor_id=a AND g.xmin=pg_current_xact_id()::xid) THEN
        RAISE EXCEPTION 'assertion requires its own revision';
    END IF;
    IF a IN ('detect','migration') THEN
        IF session_user='fartex_api' OR (session_user='fartex_detect' AND a<>'detect') THEN
            RAISE EXCEPTION 'assertion writer denied';
        END IF;
    ELSIF session_user='fartex_detect' OR NOT graph_assertion_visible(c,a::uuid,b) THEN
        RAISE EXCEPTION 'assertion scope denied';
    -- Operator writes must see the same endpoints as replay. A tombstone
    -- overrides a surviving source row until a newer revision restores it.
    ELSIF EXISTS (SELECT FROM (VALUES (b->>'SourceID'),(b->>'TargetID')) nodes(n)
        LEFT JOIN LATERAL (
            SELECT h.mutation->'Items'->('node:'||n) AS item
            FROM graph_revisions h WHERE h.case_id=c AND h.revision<=v
                AND (h.mutation->'Items') ? ('node:'||n)
            ORDER BY h.revision DESC LIMIT 1
        ) g ON true
        WHERE g.item IS NULL OR g.item='null' OR EXISTS (SELECT FROM jsonb_array_elements_text(g.item->'sources') src
            WHERE NOT graph_visible(c,a::uuid,src::uuid))) THEN
        RAISE EXCEPTION 'assertion endpoint denied';
    END IF;
    IF NOT EXISTS (SELECT FROM graph_refs(b)) OR EXISTS (SELECT FROM graph_refs(b) r WHERE NOT graph_reference(c,r))
        OR (CASE WHEN b->>'Certainty'='observed' THEN coalesce(jsonb_array_length(nullif(b->'Evidence','null')),0)=0
            ELSE coalesce(btrim(b#>>'{Reason,RuleID}'),'')='' OR coalesce(btrim(b#>>'{Reason,Version}'),'')=''
                OR coalesce(btrim(b#>>'{Reason,Explanation}'),'')='' END) THEN
        RAISE EXCEPTION 'invalid assertion grounding';
    END IF;
    SELECT * INTO prior FROM graph_assertions WHERE case_id=c AND assertion_id=b->>'ID' ORDER BY revision DESC LIMIT 1;
    IF coalesce(prior.revision,0) IS DISTINCT FROM (b->>'Expected')::bigint
        OR (prior.revision IS NOT NULL AND (prior.body->>'SourceID'<>b->>'SourceID'
            OR prior.body->>'TargetID'<>b->>'TargetID' OR prior.predicate<>b->>'Predicate'
            OR (prior.body->>'Certainty'<>'observed' AND b->>'Certainty'='observed' AND b->>'Review'='accepted'))) THEN
        RAISE EXCEPTION 'stale or inconsistent correction';
    END IF;
    IF prior.revision IS NOT NULL THEN
        IF a IN ('detect','migration') OR NOT graph_assertion_visible(c,a::uuid,prior.body) THEN
            RAISE EXCEPTION 'correction scope denied';
        END IF;
    END IF;
    INSERT INTO graph_assertions VALUES (c,v,a,b->>'ID',b->>'IdempotencyKey',b->>'Predicate',b);
END
$$;

CREATE FUNCTION graph_retry(c uuid,a uuid,b jsonb) RETURNS bigint LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT revision FROM graph_assertions WHERE case_id=c AND actor_id=a::text
        AND idempotency_key=b->>'IdempotencyKey' AND body=b AND graph_assertion_visible(c,a,body)
$$;

CREATE FUNCTION graph_read_assertions(c uuid,a uuid,v bigint)
RETURNS TABLE(body jsonb,actor_id text,revision bigint,recorded_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    WITH latest AS (
        SELECT DISTINCT ON (x.assertion_id) x.* FROM graph_assertions x
        WHERE x.case_id=c AND x.revision<=v ORDER BY x.assertion_id,x.revision DESC
    ), endpoints AS MATERIALIZED (
        SELECT DISTINCT ON (item.key) item.key,item.value FROM graph_revisions h,
            jsonb_each(h.mutation->'Items') item
        WHERE h.case_id=c AND h.revision<=v AND item.key LIKE 'node:%'
        ORDER BY item.key,h.revision DESC
    ), allowed AS MATERIALIZED (
        SELECT e.key FROM endpoints e WHERE e.value<>'null'
        AND NOT EXISTS (SELECT FROM jsonb_array_elements_text(e.value->'sources') src
            WHERE NOT graph_visible(c,a,src::uuid))
    )
    SELECT x.body,x.actor_id,x.revision,g.recorded_at FROM latest x JOIN graph_revisions g USING(case_id,revision)
    JOIN allowed s ON s.key='node:'||(x.body->>'SourceID')
    JOIN allowed d ON d.key='node:'||(x.body->>'TargetID')
    WHERE graph_assertion_visible(c,a,x.body)
        AND EXISTS (SELECT FROM graph_revisions h WHERE h.case_id=c AND h.revision=v)
        AND NOT EXISTS (SELECT FROM graph_revisions t WHERE t.case_id=c AND t.revision BETWEEN x.revision AND v
            AND (t.mutation->'RemoveAssertionIDs') ? x.assertion_id)
    ORDER BY x.assertion_id
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('graph_visible','graph_node_kind','graph_direction','graph_refs','graph_reference','graph_assertion_direction',
            'graph_assertion_visible','graph_store_assertion','graph_retry','graph_read_assertions')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION graph_visible(uuid,uuid,uuid),graph_retry(uuid,uuid,jsonb),
    graph_read_assertions(uuid,uuid,bigint) TO fartex_api;
GRANT EXECUTE ON FUNCTION graph_store_assertion(uuid,bigint,text,jsonb) TO fartex_api,fartex_detect;

-- The cache is reconstructible. Only changed objects enter immutable history.
CREATE TABLE graph_current (
    case_id uuid NOT NULL REFERENCES cases(id),
    key text NOT NULL,
    item jsonb NOT NULL,
    PRIMARY KEY(case_id,key)
);
ALTER TABLE graph_current ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON graph_current,graph_revisions FROM PUBLIC;

CREATE FUNCTION graph_head(p_case uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT COALESCE(max(revision),0) FROM graph_revisions WHERE case_id=p_case
$$;

-- Capture with owner privileges so source writers need no additional read grants.
-- Heartbeat, transfer statistics, and restricted custody data never enter history.
CREATE FUNCTION graph_capture(p_case uuid,p_actor text,p_at timestamptz,p_change jsonb)
RETURNS bigint LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    head bigint;
    delta jsonb;
    status_now text;
    node_input jsonb;
    original jsonb;
    node_key text;
    caller text := COALESCE(NULLIF(current_setting('role'),'none'),session_user::text);
BEGIN
    p_change := jsonb_strip_nulls(p_change-'Assertions');
    -- Services can trigger a projection of durable rows. Only the detection
    -- writer also supplies a bounded graph-limit notice and pending assertions.
    IF caller='fartex_collector' AND p_change-'HasAssertions'<>'{}'
        OR caller='fartex_collector' AND (p_change->>'HasAssertions')::boolean
        OR caller='fartex_detect' AND (p_actor<>'detect' OR p_change-'HasAssertions'-'Coverage'<>'{}'
            OR EXISTS (SELECT FROM jsonb_array_elements(p_change->'Coverage') c
                WHERE c IS DISTINCT FROM jsonb_build_object('SourceID',c->>'SourceID','State','partial','ReasonCode','graph_limit')
                    OR NOT EXISTS (SELECT FROM evidence e WHERE e.case_id=p_case AND 'evidence:'||e.id=c->>'SourceID')))
        OR caller='fartex_api' AND p_change-'HasAssertions'-'CaseStatus'<>'{}' THEN
        RAISE EXCEPTION 'graph writer scope denied' USING ERRCODE='42501';
    END IF;
    SELECT status INTO STRICT status_now FROM cases WHERE id=p_case FOR UPDATE;
    SELECT COALESCE(max(revision),0) INTO head FROM graph_revisions WHERE case_id=p_case;
    IF p_change->>'CaseStatus' IS NOT NULL AND p_change->>'CaseStatus'<>status_now THEN
        RAISE EXCEPTION 'graph status disagrees with case';
    END IF;

    WITH links AS MATERIALIZED (
        SELECT f.id AS finding_id,fe.evidence_id FROM findings f
            JOIN finding_evidence fe ON fe.finding_id=f.id WHERE f.case_id=p_case
        UNION SELECT id,evidence_id FROM findings WHERE case_id=p_case AND evidence_id IS NOT NULL
    ), by_finding AS MATERIALIZED (
        SELECT finding_id,array_agg(evidence_id ORDER BY evidence_id) refs FROM links GROUP BY finding_id
    ), entity_sources AS (
        SELECT fe.entity_id,l.evidence_id FROM links l JOIN finding_entities fe USING (finding_id)
        UNION ALL
        SELECT e.src_entity_id,s.evidence_id FROM edges e JOIN edge_sources s ON s.edge_id=e.id WHERE e.case_id=p_case
        UNION ALL
        SELECT e.dst_entity_id,s.evidence_id FROM edges e JOIN edge_sources s ON s.edge_id=e.id WHERE e.case_id=p_case
    ), broker AS MATERIALIZED (
        SELECT d.collection_id id, r.at, o.status,
            COALESCE((convert_from(decode(o.receipt->>'payload','base64'),'UTF8')::jsonb)->'coverage',
                (SELECT b.checkpoint->'coverage' FROM brokered_checkpoints b
                 WHERE b.collection_id=d.collection_id ORDER BY b.id DESC LIMIT 1)) coverage
        FROM reach_requests r JOIN reach_decisions d ON d.request_id=r.id AND d.kind='approved'
        JOIN brokered_execution be ON be.collection_id=d.collection_id
        LEFT JOIN brokered_outcomes o ON o.collection_id=d.collection_id WHERE r.case_id=p_case
    ), objects(kind,body,sources,authority) AS (
        SELECT 'status',jsonb_build_object('id','case','status',status_now),NULL::uuid[],NULL::uuid
        UNION ALL
        SELECT 'node',jsonb_build_object('id','endpoint:'||e.id,'kind','endpoint','label',e.hostname,
            'os',e.os,'first_seen',e.first_seen_at),NULL,NULL
        FROM endpoints e WHERE EXISTS (SELECT FROM collections c WHERE c.case_id=p_case AND c.endpoint_id=e.id)
        UNION ALL
        SELECT 'node',jsonb_build_object('id','collection:'||id,'kind','collection','label',profile,
            'status',status,'message',message,'at',requested_at),NULL,NULL FROM collections WHERE case_id=p_case
        UNION ALL
        SELECT 'coverage',jsonb_build_object('SourceID','collection:'||id,'State',status),NULL,NULL
            FROM collections WHERE case_id=p_case
        UNION ALL
        SELECT 'node',jsonb_build_object('id','collection:'||id,'kind','collection','label','Brokered collection',
            'status',COALESCE(status,'unknown'),'at',at),NULL,id FROM broker
        UNION ALL
        SELECT 'coverage',jsonb_build_object('SourceID','collection:'||id,'State',COALESCE(coverage->>'state','unknown'),
            'Detail',jsonb_build_object('window_start',coverage->'window_start','window_end',coverage->'window_end',
                'gaps',coverage->'gaps')),NULL,id FROM broker
        UNION ALL
        SELECT 'node',jsonb_build_object('id','evidence:'||bo.id,'kind','evidence','label','Collected object',
            'size_bytes',ba.size_bytes),NULL,b.id
        FROM broker b JOIN brokered_objects bo ON bo.collection_id=b.id
            JOIN brokered_artifacts ba ON ba.id=bo.artifact_id AND ba.case_id=p_case AND NOT ba.restricted
        UNION ALL
        SELECT 'edge',jsonb_build_object('id','produced:'||b.id||'>'||bo.id,'kind','produced',
            'source','collection:'||b.id,'target','evidence:'||bo.id),NULL,b.id
        FROM broker b JOIN brokered_objects bo ON bo.collection_id=b.id
            JOIN brokered_artifacts ba ON ba.id=bo.artifact_id AND ba.case_id=p_case AND NOT ba.restricted
        UNION ALL
        SELECT 'node',jsonb_build_object('id','evidence:'||e.id,'kind','evidence','label',e.original_name,
            'size_bytes',e.size_bytes,'sha256',e.sha256,'event_log',e.event_log,'at',e.added_at,
            'status',(SELECT r.status FROM detection_runs r WHERE r.evidence_id=e.id AND r.case_id=p_case AND NOT r.lake_derived
                ORDER BY (r.status='running') DESC,(r.status='queued') DESC,r.created_at DESC,r.id DESC LIMIT 1)),ARRAY[e.id],NULL
        FROM evidence e WHERE e.case_id=p_case
        UNION ALL
        -- A retry reuses the original run id and creation time. Keep its
        -- transition even if another run already determines the node status.
        SELECT 'coverage',jsonb_build_object('SourceID','detection:'||r.id,'State',r.status,
            'Detail',jsonb_build_object('engine',r.engine,'engine_version',r.engine_version,
                'ruleset_version',r.ruleset_version,'started_at',r.started_at,'finished_at',r.finished_at),
            'Evidence',jsonb_build_array(jsonb_build_object('Kind','evidence','ObjectID',e.id,'EvidenceID',e.id,
                'Locator','sha256:'||e.sha256))),ARRAY[e.id],NULL
        FROM detection_runs r JOIN evidence e ON e.id=r.evidence_id AND e.case_id=r.case_id
        WHERE r.case_id=p_case AND NOT r.lake_derived
        UNION ALL
        SELECT 'coverage',jsonb_build_object('SourceID','lake:'||g.evidence_id,'State',g.status,'Detail',g.coverage,
            'scope_generation',g.scope_generation,
            'Evidence',jsonb_build_array(jsonb_build_object('Kind','evidence','ObjectID',e.id,'EvidenceID',e.id,
                'Locator','sha256:'||e.sha256))),ARRAY[e.id],NULL
        FROM lake_generations g JOIN evidence e ON e.id=g.evidence_id AND e.case_id=g.case_id
        WHERE g.case_id=p_case AND g.active
        UNION ALL
        SELECT 'receipt',jsonb_build_object('id',jsonb_build_array(r.job_id,r.run_id,r.rule_id,r.rule_version,r.rule_digest,r.event_id),
            'FindingID','finding:'||o.finding_id,'RuleID',r.rule_id,'RuleVersion',r.rule_version,'RuleDigest',r.rule_digest,
            'Engine',r.engine,'JobID',r.job_id,'RunID',r.run_id,'scope_generation',r.scope_generation,
            'Source',jsonb_build_object('Kind','occurrence','ObjectID',r.occurrence_id::text,
                'EvidenceID',r.evidence_id,'Locator',r.locator)),ARRAY[r.evidence_id],NULL
        FROM lake_detection_receipts r JOIN finding_occurrences o ON o.id=r.occurrence_id
            AND o.case_id=r.case_id AND o.evidence_id=r.evidence_id WHERE r.case_id=p_case
        UNION ALL
        SELECT 'node',jsonb_build_object('id','finding:'||f.id,'kind','finding','label',f.title,'severity',f.severity,
            'certainty',f.certainty,'count',f.occurrence_count,'ref',f.ref,'at',f.created_at,'first_seen',f.first_seen,
            'last_seen',f.last_seen,'host_mismatch',f.host_mismatch,'lake_derived',f.lake_derived),s.refs,NULL
        FROM findings f LEFT JOIN by_finding s ON s.finding_id=f.id WHERE f.case_id=p_case
        UNION ALL
        SELECT 'node',jsonb_build_object('id','entity:'||e.id,'kind','entity','label',e.display,'entity_kind',e.kind,
            'attrs',e.attrs,'first_seen',e.first_seen,'last_seen',e.last_seen),s.refs,NULL
        FROM entities e LEFT JOIN (SELECT entity_id,array_agg(DISTINCT evidence_id ORDER BY evidence_id) refs
            FROM entity_sources GROUP BY entity_id) s ON s.entity_id=e.id WHERE e.case_id=p_case
        UNION ALL
        SELECT 'edge',jsonb_build_object('id','collected_from:'||endpoint_id||'>'||id,'kind','collected_from',
            'source','endpoint:'||endpoint_id,'target','collection:'||id),NULL,NULL FROM collections WHERE case_id=p_case
        UNION ALL
        SELECT DISTINCT 'edge',jsonb_build_object('id','produced:'||c.id||'>'||cf.evidence_id,'kind','produced',
            'source','collection:'||c.id,'target','evidence:'||cf.evidence_id),ARRAY[cf.evidence_id],NULL::uuid
        FROM collection_files cf JOIN collections c ON c.id=cf.collection_id
        WHERE c.case_id=p_case AND cf.evidence_id IS NOT NULL
        UNION ALL
        SELECT 'edge',jsonb_build_object('id','supports:'||evidence_id||'>'||finding_id,'kind','supports',
            'source','evidence:'||evidence_id,'target','finding:'||finding_id),ARRAY[evidence_id],NULL FROM links
        UNION ALL
        SELECT 'edge',jsonb_build_object('id','involves:'||fe.finding_id||'>'||fe.entity_id||':'||fe.role,
            'kind','involves','source','finding:'||fe.finding_id,'target','entity:'||fe.entity_id,'role',fe.role),
            s.refs,NULL
        FROM finding_entities fe JOIN findings f ON f.id=fe.finding_id
            LEFT JOIN by_finding s ON s.finding_id=f.id WHERE f.case_id=p_case
    ), snapshot AS MATERIALIZED (
        SELECT kind||':'||COALESCE(body->>'id',body->>'SourceID') key,
            jsonb_strip_nulls(jsonb_build_object('kind',kind,'body',body,'sources',sources,'authority',authority)) item
        FROM objects
    ), updated AS (
        INSERT INTO graph_current AS g(case_id,key,item)
        SELECT p_case,s.key,s.item FROM snapshot s
        ON CONFLICT(case_id,key) DO UPDATE SET item=excluded.item WHERE g.item<>excluded.item
        RETURNING key,item
    ), removed AS (
        DELETE FROM graph_current g WHERE g.case_id=p_case AND NOT EXISTS (SELECT FROM snapshot s WHERE s.key=g.key)
        RETURNING key
    )
    SELECT COALESCE(jsonb_object_agg(d.key,d.item),'{}') INTO delta
    FROM (SELECT key,item FROM updated UNION ALL SELECT key,NULL::jsonb FROM removed) d;

    -- Put overlays in the same revision stream as source rows. The cache
    -- tracks source facts only, so a later source change supersedes an overlay.
    FOR node_input IN SELECT value FROM jsonb_array_elements(p_change->'Nodes') LOOP
        node_key := 'node:'||(node_input->>'id');
        SELECT item INTO original FROM graph_current WHERE case_id=p_case AND key=node_key;
        IF original IS NULL THEN
            -- An identity created without a source row is local to this case.
            -- Custody, findings, collections and real entities must inherit
            -- visibility from the matching source row, never caller metadata.
            IF node_input->>'kind' IS DISTINCT FROM 'entity' OR node_key IS NULL
                OR node_key !~ '^node:entity:[0-9a-f-]{36}$'
                OR EXISTS (SELECT FROM entities e WHERE e.id=split_part(node_key,':',3)::uuid) THEN
                RAISE EXCEPTION 'unbound graph overlay';
            END IF;
            original := jsonb_build_object('kind','node','body',jsonb_build_object('case_local',true));
        ELSIF original#>>'{body,kind}' IS DISTINCT FROM node_input->>'kind' THEN
            RAISE EXCEPTION 'graph overlay kind mismatch';
        END IF;
        node_input := node_input-ARRAY['progress','connected','case_local','lake_derived','scope_generation'];
        IF node_input->>'kind'='endpoint' THEN node_input := node_input-'last_seen'; END IF;
        delta := delta||jsonb_build_object(node_key,jsonb_set(original,'{body}',(original->'body')||node_input));
    END LOOP;
    SELECT delta||COALESCE(jsonb_object_agg('node:'||d,NULL::jsonb),'{}') INTO delta
        FROM jsonb_array_elements_text(p_change->'RemoveNodeIDs') d;
    p_change := p_change-'CaseStatus'-'Nodes'-'RemoveNodeIDs';
    IF delta='{}' AND NOT COALESCE((p_change->>'HasAssertions')::boolean,false)
        AND p_change-'HasAssertions'='{}' THEN RETURN head; END IF;

    INSERT INTO graph_revisions(case_id,revision,actor_id,recorded_at,checkpoint,mutation)
        VALUES(p_case,head+1,p_actor,p_at,head=0,p_change||jsonb_build_object('Items',delta));
    INSERT INTO case_events(case_id,at,type,payload) VALUES(p_case,p_at,'graph.changed','{}');
    RETURN head+1;
END
$$;

-- Resolve the last value (including deletion) BEFORE filtering. A hidden
-- correction must never cause a previous, visible value to reappear.
CREATE FUNCTION graph_history(p_case uuid,p_actor uuid,p_at bigint)
RETURNS TABLE(revision bigint,recorded_at timestamptz,reconstructed boolean,document jsonb)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    WITH target AS MATERIALIZED (
        SELECT g.* FROM graph_revisions g WHERE g.case_id=p_case
            AND g.revision=CASE WHEN p_at=0 THEN graph_head(p_case) ELSE p_at END
            AND graph_visible(p_case,p_actor,NULL)
    ), baseline AS (
        SELECT g.revision,g.actor_id FROM graph_revisions g,target t WHERE g.case_id=p_case
            AND g.checkpoint AND g.revision<=t.revision ORDER BY g.revision DESC LIMIT 1
    ), history AS MATERIALIZED (
        SELECT g.revision,g.mutation FROM graph_revisions g,target t,baseline b
        WHERE g.case_id=p_case AND g.revision BETWEEN b.revision AND t.revision
    ), latest AS (
        SELECT DISTINCT ON (i.key) i.key,i.value FROM history h,jsonb_each(h.mutation->'Items') i
        ORDER BY i.key,h.revision DESC
    ), coverage AS (
        SELECT DISTINCT ON (c->>'SourceID',c->>'ReasonCode') c FROM history h,
            jsonb_array_elements(h.mutation->'Coverage') c
        ORDER BY c->>'SourceID',c->>'ReasonCode',h.revision DESC
    ), allowed AS MATERIALIZED (
        SELECT l.value->>'kind' kind,l.value->'body' body FROM latest l
        WHERE l.value<>'null' AND NOT EXISTS (
            SELECT FROM jsonb_array_elements_text(l.value->'sources') eid
            WHERE NOT graph_visible(p_case,p_actor,eid::uuid)
                OR (l.value->'body' ? 'scope_generation' AND
                    lake_detection_read_scope(p_case,eid::uuid,p_actor) IS DISTINCT FROM
                    (l.value#>>'{body,scope_generation}')::bigint))
        AND (l.value->>'authority' IS NULL OR EXISTS (
            SELECT FROM reach_read_requests(p_case,p_actor,NULL,(l.value->>'authority')::uuid)))
        UNION ALL SELECT 'coverage',c FROM coverage
            WHERE NOT EXISTS (SELECT FROM jsonb_array_elements(c->'Evidence') ref
                WHERE ref->>'EvidenceID' IS NULL OR NOT graph_visible(p_case,p_actor,(ref->>'EvidenceID')::uuid))
            AND CASE WHEN c->>'SourceID' LIKE 'evidence:%'
                THEN graph_visible(p_case,p_actor,split_part(c->>'SourceID',':',2)::uuid) ELSE true END
    ), linked AS (
        SELECT body->>'target' id FROM allowed WHERE kind='edge' AND body->>'kind'='involves'
        UNION ALL
        SELECT n.id FROM target t,graph_read_assertions(p_case,p_actor,t.revision) x,
            LATERAL (VALUES(x.body->>'SourceID'),(x.body->>'TargetID')) n(id)
    ), nodes AS MATERIALIZED (
        SELECT a.body->>'id' id,a.body FROM allowed a
        WHERE a.kind='node'
        AND (a.body->>'kind'<>'entity' OR a.body->>'case_local'='true' OR a.body->>'id' IN (SELECT id FROM linked))
        AND (a.body->>'lake_derived' IS DISTINCT FROM 'true'
            OR a.body->>'id' IN (SELECT body->>'FindingID' FROM allowed WHERE kind='receipt'))
    )
    SELECT t.revision,t.recorded_at,b.actor_id='migration',jsonb_build_object(
        'CaseStatus',(SELECT body->>'status' FROM allowed WHERE kind='status'),
        'Nodes',(SELECT jsonb_agg(body ORDER BY id) FROM nodes),
        'Receipts',(SELECT jsonb_agg(r.body ORDER BY r.body->>'id') FROM allowed r
            JOIN nodes n ON n.id=r.body->>'FindingID' WHERE r.kind='receipt'),
        'Edges',(SELECT jsonb_agg(e.body ORDER BY e.body->>'id') FROM allowed e
            JOIN nodes s ON s.id=e.body->>'source' JOIN nodes d ON d.id=e.body->>'target' WHERE e.kind='edge'),
        'Coverage',(SELECT jsonb_agg(body ORDER BY body->>'SourceID',body->>'ReasonCode')
            FROM allowed WHERE kind='coverage'))
    FROM target t,baseline b
$$;

-- A scanner may write many receipts per call. Defer projection until all
-- receipts exist, then process the case once per committing transaction.
CREATE FUNCTION graph_capture_source() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    c uuid;
BEGIN
    IF TG_TABLE_NAME='brokered_audit' THEN
        SELECT q.case_id INTO STRICT c FROM reach_decisions d JOIN reach_requests q ON q.id=d.request_id
            WHERE d.collection_id=NEW.collection_id AND d.kind='approved';
    ELSE
        c := NEW.case_id;
    END IF;
    IF NOT EXISTS (SELECT FROM graph_revisions g WHERE g.case_id=c AND g.xmin=pg_current_xact_id()::xid
                   AND g.revision=graph_head(c)) THEN
        PERFORM graph_capture(c,TG_TABLE_NAME,clock_timestamp(),'{}');
    END IF;
    RETURN NULL;
END
$$;

CREATE CONSTRAINT TRIGGER graph_brokered AFTER INSERT ON brokered_audit
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION graph_capture_source();
CREATE CONSTRAINT TRIGGER graph_receipts AFTER INSERT ON lake_detection_receipts
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION graph_capture_source();
CREATE CONSTRAINT TRIGGER graph_coverage AFTER INSERT OR UPDATE ON lake_generations
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION graph_capture_source();

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('graph_head','graph_capture','graph_history','graph_capture_source')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION graph_head(uuid),graph_history(uuid,uuid,bigint) TO fartex_api;
GRANT EXECUTE ON FUNCTION graph_capture(uuid,text,timestamptz,jsonb) TO fartex_api,fartex_detect,fartex_collector;
