-- Offline workers never inherit legacy model grants. References are stable
-- within a run and namespace. Their shape confers no authority: every lookup
-- below must match an allowed row under the live lease.
CREATE FUNCTION agent_model_ref(r uuid,kind text,object_id text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT encode(sha256(convert_to(r::text||':'||kind||':'||object_id,'UTF8')),'hex')
$$;

CREATE FUNCTION agent_model_projection(l jsonb,q jsonb) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    binding jsonb := agent_lease(r,(l->>'Generation')::bigint);
    scope jsonb := binding->'Scope';
    c uuid := (scope->>'CaseID')::uuid;
    a uuid := (l->>'ActorID')::uuid;
    op text := q->>'kind';
    requested text := q->>'id';
    lo timestamptz := (q->>'start')::timestamptz;
    hi timestamptz := (q->>'end')::timestamptz;
    cap integer := (q->>'limit')::integer;
    rev bigint := (q->>'revision')::bigint;
    after_ref text := q->>'cursor';
    sources uuid[];
    rows_out jsonb;
    page jsonb := jsonb_build_object('projection_revision',1,'coverage','complete','facts','[]'::jsonb);
    event_source uuid;
BEGIN
    IF l IS DISTINCT FROM binding->'Lease' OR NOT coalesce(
        scope->>'TenantID'='fixture' AND scope->>'Purpose'='fixture'
        AND scope->>'Residency'='local' AND scope->>'Retention'='offline'
        AND scope->>'ProjectionRevision'='1'
        AND scope->>'CaseID'=(SELECT case_id::text FROM agent_epochs WHERE id=(l->>'EpochID')::uuid)
        AND q-ARRAY['kind','id','source_id','cursor','family','code','predicate','status',
            'start','end','limit','depth','revision']='{}'::jsonb
        AND q->>'start' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,6})?Z$'
        AND q->>'end' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,6})?Z$'
        AND q->'limit'=to_jsonb(cap) AND q->'revision'=to_jsonb(rev)
        AND jsonb_array_length(scope->'Sources')>0 AND jsonb_array_length(scope->'Entities')>0
        AND scope->'Tools' ? op AND op IN ('case_summary','list_evidence','list_findings','get_finding',
            'list_occurrences','timeline','list_collections','list_collection_targets','search_events',
            'get_event_summary','get_entity','list_assertions','neighbours')
        AND lo>= (scope->>'Start')::timestamptz AND hi<=(scope->>'End')::timestamptz AND lo<hi
        AND cap BETWEEN 1 AND 100 AND requested ~ '^([a-f0-9]{64})?$' AND after_ref ~ '^([a-f0-9]{64})?$'
        AND (op NOT IN ('get_entity','get_finding','neighbours','list_occurrences','get_event_summary') OR requested<>'')
        AND (requested='' OR op IN ('get_entity','get_finding','neighbours','list_occurrences','get_event_summary','list_assertions'))
        AND q->'depth'=to_jsonb(CASE WHEN op='neighbours' THEN 1 ELSE 0 END)
        AND (op IN ('list_assertions','neighbours') OR (q->>'predicate'='' AND q->>'status'=''))
        AND (op IN ('list_assertions','neighbours','get_entity') OR rev=0)
        AND (op NOT IN ('get_event_summary','list_collection_targets') OR after_ref='')
        AND CASE WHEN op IN ('search_events','get_event_summary') THEN
            q->>'source_id' ~ '^[a-f0-9]{64}$' AND q->>'family'='ocsf'
            AND q->>'code' IN ('1001','1006','1007','3002','3006','3007','4001','5010','5012','5015','5016','6002','6003','6008','201004')
            ELSE q->>'source_id'='' AND q->>'family'='' AND q->>'code'='' END
        AND (op<>'list_collection_targets' OR l->>'Role'='lead'),false) THEN
        RAISE EXCEPTION 'projection denied' USING ERRCODE='42501';
    END IF;
    -- An actor's processing permission, the frozen run allowlist, the
    -- ordinary custody link and M2's same-digest veto must all agree.
    SELECT ARRAY(SELECT e.id FROM analysis_visible_sources(c,a) v
        JOIN analysis_custody k ON k.case_id=c AND k.id=v.id AND k.ordinary_id=v.id
        JOIN agent_model_evidence e ON e.case_id=c AND e.id=k.id
        WHERE scope->'Sources' ? e.id::text) INTO sources;

    IF op='list_collection_targets' THEN
        -- 0028 rejects reach cases. An ordinary case cannot infer a target
        -- or mint a proposal from a collection or an endpoint identifier.
        RETURN page || jsonb_build_object('coverage','unavailable');
    ELSIF op IN ('search_events','get_event_summary') THEN
        SELECT id INTO STRICT event_source FROM unnest(sources) id
            WHERE agent_model_ref(r,'evidence',id::text)=q->>'source_id';
        RETURN page || jsonb_build_object('case_id',c,'source',event_source);
    END IF;

    IF op IN ('get_entity','neighbours','list_assertions') AND NOT coalesce(
        rev>0 AND rev<=graph_head(c)
        AND q->>'predicate' IN ('','logged_on_to','ran_on','started','ran_as','runs_as','wrote',
            'connected_to','connects_to','connected_from','is_member_of')
        AND q->>'status' IN ('','unreviewed','accepted','disputed','rejected','superseded'),false) THEN
        RAISE EXCEPTION 'invalid graph selection';
    END IF;

    WITH originals AS MATERIALIZED (
        SELECT e.id,coalesce(e.collected_at,e.added_at) AS at_time,
            agent_model_ref(r,'evidence',e.id::text) AS ref
        FROM agent_model_evidence e WHERE e.case_id=c AND e.id=ANY(sources)
    ), findings_allowed AS MATERIALIZED (
        SELECT f.id,agent_model_ref(r,'finding',f.id::text) AS ref,f.severity,f.certainty,
            coalesce(f.occurred_at,f.first_seen) AS at_time,o.ref AS evidence_ref,
            CASE WHEN base.uncertainty_s>0 THEN make_interval(secs=>base.uncertainty_s) END AS radius
        FROM agent_model_findings f JOIN findings base ON base.case_id=f.case_id AND base.id=f.id
        JOIN originals o ON o.id=f.evidence_id
        WHERE op IN ('list_findings','get_finding','list_occurrences','timeline') AND f.case_id=c
            AND (f.host_entity_id IS NULL OR scope->'Entities' ? f.host_entity_id::text)
            AND NOT EXISTS (SELECT FROM finding_entities n WHERE n.finding_id=f.id
                AND NOT (scope->'Entities' ? n.entity_id::text))
            AND (base.run_id IS NULL OR EXISTS (SELECT FROM detection_runs d WHERE d.id=base.run_id
                AND d.case_id=c AND d.evidence_id=ANY(sources) AND NOT d.lake_derived))
            AND NOT EXISTS (SELECT FROM finding_evidence fe WHERE fe.finding_id=f.id
                AND NOT (fe.evidence_id=ANY(sources)))
            AND NOT EXISTS (SELECT FROM finding_occurrences x WHERE x.finding_id=f.id
                AND (x.case_id<>c OR NOT (x.evidence_id=ANY(sources))))
    ), assertions AS MATERIALIZED (
        SELECT x.body,x.revision,(x.body#>>'{EventTime,BestUTC}')::timestamptz AS at_time,
            (x.body#>>'{EventTime,EarliestUTC}')::timestamptz AS earliest,
            (x.body#>>'{EventTime,LatestUTC}')::timestamptz AS latest,
            agent_model_ref(r,'assertion',x.body->>'ID') AS ref,
            agent_model_ref(r,'entity',x.body->>'SourceID') AS src,
            agent_model_ref(r,'entity',x.body->>'TargetID') AS dst,
            (SELECT min(agent_model_ref(r,'evidence',support->>'EvidenceID')) FROM graph_refs(x.body) support) AS support_ref
        FROM graph_read_assertions(c,a,rev) x
        WHERE op IN ('get_entity','neighbours','list_assertions')
            AND NOT EXISTS (SELECT FROM graph_refs(x.body) support
                WHERE ((support->>'EvidenceID')::uuid=ANY(sources)) IS NOT TRUE OR graph_reference(c,support) IS NOT TRUE)
            AND NOT EXISTS (
                SELECT FROM (VALUES(x.body->>'SourceID'),(x.body->>'TargetID')) endpoints(node)
                LEFT JOIN LATERAL (
                    SELECT h.mutation->'Items'->('node:'||node) AS item FROM graph_revisions h
                    WHERE h.case_id=c AND h.revision<=rev AND (h.mutation->'Items') ? ('node:'||node)
                    ORDER BY h.revision DESC LIMIT 1
                ) hist ON true
                WHERE node NOT LIKE 'entity:%' OR NOT (scope->'Entities' ? split_part(node,':',2))
                    OR hist.item IS NULL OR hist.item='null'
                    OR EXISTS (SELECT FROM jsonb_array_elements_text(hist.item->'sources') s
                        WHERE NOT (s::uuid=ANY(sources))))
    ), graph_rows AS MATERIALIZED (
        SELECT * FROM assertions WHERE at_time BETWEEN lo AND hi AND support_ref IS NOT NULL
            AND ((earliest IS NULL AND latest IS NULL) OR
                (earliest BETWEEN lo AND at_time AND latest BETWEEN at_time AND hi))
    ), facts(fact) AS (
        SELECT jsonb_build_object('kind','case','id',agent_model_ref(r,'case',c::text),'status','open',
            'count',(SELECT count(*) FROM originals WHERE at_time BETWEEN lo AND hi))
        WHERE op='case_summary'
        UNION ALL
        SELECT jsonb_build_object('kind','evidence','id',o.ref,'source_id',o.ref,'at',agent_utc(o.at_time))
        FROM originals o WHERE op='list_evidence' AND o.at_time BETWEEN lo AND hi
        UNION ALL
        SELECT jsonb_build_object('kind','finding','id',f.ref,'evidence_id',f.evidence_ref,'at',agent_utc(f.at_time),
            'severity',f.severity,'certainty',f.certainty,
            'earliest',agent_utc(f.at_time-f.radius),'latest',agent_utc(f.at_time+f.radius))
        FROM findings_allowed f WHERE op IN ('list_findings','get_finding') AND f.at_time BETWEEN lo AND hi
            AND (f.radius IS NULL OR (f.at_time-f.radius>=lo AND f.at_time+f.radius<=hi))
            AND (op='list_findings' OR requested=f.ref)
        UNION ALL
        SELECT jsonb_build_object('kind','occurrence','id',agent_model_ref(r,'occurrence',o.id::text),
            'evidence_id',e.ref,'related_id',f.ref,'at',agent_utc(o.happened_at),'certainty',f.certainty)
        FROM agent_model_occurrences o JOIN findings_allowed f ON f.id=o.finding_id JOIN originals e ON e.id=o.evidence_id
        WHERE op IN ('list_occurrences','timeline') AND o.case_id=c AND o.happened_at BETWEEN lo AND hi
            AND (op='timeline' OR requested=f.ref)
        UNION ALL
        SELECT jsonb_build_object('kind','collection','id',agent_model_ref(r,'collection',col.id::text),
            'at',agent_utc(col.requested_at),'status',col.status)
        FROM agent_model_collections col WHERE op='list_collections' AND col.case_id=c
            AND col.requested_at BETWEEN lo AND hi AND scope->'Entities' ? col.endpoint_id::text
            AND EXISTS (SELECT FROM collection_files cf WHERE cf.collection_id=col.id AND cf.status='stored')
            AND NOT EXISTS (SELECT FROM collection_files cf WHERE cf.collection_id=col.id
                AND (cf.evidence_id IS NULL OR NOT (cf.evidence_id=ANY(sources))))
        UNION ALL
        SELECT jsonb_build_object('kind','entity','id',requested,'revision',rev)
        WHERE op='get_entity' AND EXISTS (SELECT FROM graph_rows WHERE requested IN (src,dst))
        UNION ALL
        SELECT jsonb_build_object('kind','assertion','id',g.ref,'revision',g.revision,
            'entity_id',g.src,'related_id',g.dst,'evidence_id',g.support_ref,'predicate',g.body->>'Predicate',
            'status',g.body->>'Review','certainty',g.body->>'Certainty','at',agent_utc(g.at_time),
            'earliest',agent_utc(g.earliest),'latest',agent_utc(g.latest))
        FROM graph_rows g WHERE op IN ('neighbours','list_assertions')
            AND (CASE WHEN op='neighbours' THEN requested IN (g.src,g.dst) ELSE requested='' OR requested=g.ref END)
            AND (q->>'predicate'='' OR q->>'predicate'=g.body->>'Predicate')
            AND (q->>'status'='' OR q->>'status'=g.body->>'Review')
    ), marked AS MATERIALIZED (
        SELECT jsonb_strip_nulls(fact) AS item,
            CASE WHEN op IN ('timeline','list_occurrences') THEN (fact->>'at')::timestamptz ELSE lo END AS sort_at,
            agent_model_ref(r,'cursor',jsonb_build_array(l,q-'cursor',fact->>'id')::text) AS marker
        FROM facts
    ), bounded AS (
        SELECT item,marker,sort_at FROM marked WHERE after_ref='' OR
            (sort_at,item->>'id')>(SELECT m.sort_at,m.item->>'id' FROM marked m WHERE m.marker=after_ref)
        ORDER BY sort_at,item->>'id' LIMIT cap+1
    )
    SELECT jsonb_agg(jsonb_build_object('item',item,'marker',marker) ORDER BY sort_at,item->>'id') INTO rows_out FROM bounded;

    IF rows_out IS NULL AND (after_ref<>'' OR requested<>'') THEN
        RAISE EXCEPTION 'unavailable projection';
    END IF;
    IF op IN ('list_assertions','neighbours','timeline','list_occurrences','list_findings','get_finding')
        AND (rows_out IS NULL OR EXISTS (SELECT FROM jsonb_array_elements(rows_out) entry
            WHERE entry#>>'{item,earliest}' IS NULL OR entry#>>'{item,latest}' IS NULL)) THEN
        page := page || jsonb_build_object('coverage','partial');
    END IF;
    IF jsonb_array_length(rows_out)>cap THEN
        page := page || jsonb_build_object('next_cursor',rows_out->(cap-1)->>'marker');
        rows_out := rows_out-cap;
    END IF;
    RETURN page || jsonb_build_object('facts',coalesce((SELECT jsonb_agg(value->'item' ORDER BY ord)
        FROM jsonb_array_elements(rows_out) WITH ORDINALITY t(value,ord)),'[]'::jsonb));
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('agent_model_projection','agent_model_ref')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION agent_model_projection(jsonb,jsonb) TO fartex_gateway;
