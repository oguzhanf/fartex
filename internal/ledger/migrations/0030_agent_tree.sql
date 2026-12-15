-- Offline only. Keep the M5 queue separate from legacy agent_runs and
-- general-purpose jobs. Nothing here grants a connector or a model route.
CREATE TABLE agent_tree_pins (
    root_id uuid PRIMARY KEY REFERENCES agent_workers(id),
    playbook text NOT NULL DEFAULT 'triage' CHECK (playbook='triage'),
    version integer NOT NULL DEFAULT 1 CHECK (version=1),
    digest text NOT NULL CHECK (digest='73611c38bc3e18bfcff753fe4b54b2b0e56963d4f22332afc945596f98262ca0')
);
CREATE TABLE agent_tree_jobs (
    run_id uuid PRIMARY KEY REFERENCES agent_workers(id),
    request jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','done','stopped')),
    claim_until timestamptz,
    CHECK ((status='running')=(claim_until IS NOT NULL))
);
CREATE TABLE agent_tree_results (
    root_id uuid NOT NULL REFERENCES agent_tree_pins(root_id),
    step_id text NOT NULL,
    run_id uuid NOT NULL REFERENCES agent_workers(id),
    generation bigint NOT NULL,
    result jsonb NOT NULL,
    saved_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(root_id,step_id)
);

-- Keep one shared gate for gateway reserve, consume, projection and local
-- commits. A queued child and an expired claim are both ineligible, even
-- before the parent has noticed the interruption and advanced generation.
ALTER FUNCTION agent_lease(uuid,bigint) RENAME TO agent_tree_binding;
REVOKE EXECUTE ON FUNCTION agent_tree_binding(uuid,bigint) FROM fartex_gateway;
CREATE FUNCTION agent_lease(r uuid,g bigint) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE binding jsonb := agent_tree_binding(r,g);
BEGIN
    IF EXISTS (SELECT FROM agent_tree_jobs WHERE run_id=r
        AND (status<>'running' OR claim_until<=clock_timestamp())) THEN
        RAISE EXCEPTION 'inactive child claim';
    END IF;
    RETURN binding;
END
$$;

CREATE FUNCTION agent_tree_pin(l jsonb,d text) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    root uuid := (l->>'RootID')::uuid;
BEGIN
    IF l IS DISTINCT FROM agent_lease(r,(l->>'Generation')::bigint)->'Lease' THEN
        RAISE EXCEPTION 'playbook lease mismatch';
    END IF;
    IF r=root THEN
        INSERT INTO agent_tree_pins(root_id,digest) VALUES(root,d) ON CONFLICT DO NOTHING;
    END IF;
    IF NOT EXISTS (SELECT FROM agent_tree_pins WHERE root_id=root AND digest=d) THEN
        RAISE EXCEPTION 'unreviewed playbook';
    END IF;
END
$$;

CREATE FUNCTION agent_tree_spawn(l jsonb,req jsonb) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    binding jsonb := agent_lease(r,(l->>'Generation')::bigint);
    original jsonb := binding->'Scope';
    s jsonb := req->'Scope';
    step text := req->>'PlaybookStep';
    ni bigint := (req->>'InputTokens')::bigint;
    no_tokens bigint := (req->>'OutputTokens')::bigint;
    spend bigint := (req->>'SpendMicros')::bigint;
    attempts bigint := (req->>'Attempts')::bigint;
    cutoff timestamptz := (req->>'Deadline')::timestamptz;
    mutable text[] := ARRAY['Sources','Entities','Tools','Start','End','ExpiresAt'];
    lead agent_workers;
    h agent_epochs;
    job agent_tree_jobs;
    created boolean := false;
    child uuid;
BEGIN
    IF l IS DISTINCT FROM binding->'Lease' OR r<>(l->>'RootID')::uuid
        OR NOT EXISTS (SELECT FROM agent_tree_pins WHERE root_id=r) THEN
        RAISE EXCEPTION 'pinned lead required';
    END IF;
    SELECT * INTO STRICT lead FROM agent_workers WHERE id=r AND parent_id IS NULL;
    SELECT * INTO STRICT h FROM agent_epochs WHERE id=lead.epoch_id;
    IF NOT coalesce(
        req-ARRAY['Scope','Slot','PlaybookStep','Role','InputTokens','OutputTokens','SpendMicros','Attempts','Deadline']='{}'::jsonb
        AND req->'Slot'=to_jsonb(step) AND req->'PlaybookStep'=to_jsonb(step)
        AND CASE step
            WHEN 'identity' THEN req->'Role'='"analysis"'::jsonb AND
                s->'Tools' <@ '["get_entity","neighbours","list_assertions","list_evidence"]'::jsonb
            WHEN 'chronology' THEN req->'Role'='"bulk_extraction"'::jsonb AND
                s->'Tools' <@ '["timeline","get_event_summary","search_events","list_evidence"]'::jsonb
            ELSE false END
        AND s-mutable=original-mutable
        AND jsonb_array_length(s->'Sources')>0 AND s->'Sources' <@ (original->'Sources')
        AND jsonb_array_length(s->'Entities')>0 AND s->'Entities' <@ (original->'Entities')
        AND jsonb_array_length(s->'Tools')>0 AND s->'Tools' <@ (original->'Tools')
        AND s->>'Start'=agent_utc((s->>'Start')::timestamptz)
        AND s->>'End'=agent_utc((s->>'End')::timestamptz)
        AND s->>'ExpiresAt'=agent_utc((s->>'ExpiresAt')::timestamptz)
        AND (s->>'Start')::timestamptz >= (original->>'Start')::timestamptz
        AND (s->>'End')::timestamptz <= (original->>'End')::timestamptz
        AND (s->>'Start')::timestamptz < (s->>'End')::timestamptz
        AND (s->>'ExpiresAt')::timestamptz <= (original->>'ExpiresAt')::timestamptz
        AND (s->>'ExpiresAt')::timestamptz > clock_timestamp()
        AND cutoff <= (l->>'Deadline')::timestamptz AND cutoff>clock_timestamp()
        AND ni BETWEEN 1 AND least(20000,lead.max_input,h.max_input)
        AND no_tokens BETWEEN 1 AND least(4000,lead.max_output,h.max_output)
        AND attempts BETWEEN 1 AND least(4,lead.max_attempts,h.max_attempts)
        AND spend BETWEEN ni+no_tokens AND least(24000,lead.max_spend,h.max_spend),false) THEN
        RAISE EXCEPTION 'invalid child scope or limits';
    END IF;
    SELECT j.* INTO job FROM agent_workers w JOIN agent_tree_jobs j ON j.run_id=w.id
        WHERE w.parent_id=r AND w.slot=step;
    IF FOUND THEN
        IF req IS DISTINCT FROM job.request THEN RAISE EXCEPTION 'conflicting spawn'; END IF;
    ELSE
        IF (SELECT count(*) FROM agent_workers WHERE parent_id=r)>=2
            OR (SELECT count(*) FROM agent_workers WHERE epoch_id=h.id AND active)>=h.max_active THEN
            RAISE EXCEPTION 'child capacity exhausted';
        END IF;
        child := gen_random_uuid();
        INSERT INTO agent_workers(id,epoch_id,root_id,parent_id,slot,role,deadline,scope,
            max_input,max_output,max_attempts,max_spend)
        VALUES(child,h.id,r,r,step,req->>'Role',
            least(cutoff,(s->>'ExpiresAt')::timestamptz,clock_timestamp()+interval '50 seconds'),
            s,ni,no_tokens,attempts,spend);
        INSERT INTO agent_tree_jobs(run_id,request) VALUES(child,req) RETURNING * INTO job;
        INSERT INTO audit_log(actor,action,object_type,object_id,detail)
            VALUES(l->>'ActorID','agent.tree_spawn','agent_run',child::text,jsonb_build_object('root',r,'step',step));
        created := true;
    END IF;
    RETURN jsonb_build_object('Created',created,'Run',jsonb_build_object('id',job.run_id,
        'case_id',h.case_id,'role',req->>'Role','status',job.status,'requested_by',h.actor_id,
        'created_at',agent_utc(job.created_at)));
END
$$;

CREATE FUNCTION agent_tree_claim(l jsonb,child uuid) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    w agent_workers;
BEGIN
    IF l IS DISTINCT FROM agent_lease(r,(l->>'Generation')::bigint)->'Lease' OR r<>(l->>'RootID')::uuid THEN
        RAISE EXCEPTION 'parent lease required';
    END IF;
    SELECT * INTO STRICT w FROM agent_workers WHERE id=child AND parent_id=r FOR UPDATE;
    UPDATE agent_tree_jobs SET status='running',claim_until=least(w.deadline,clock_timestamp()+interval '15 seconds')
        WHERE run_id=child AND (status='queued' OR (status='running' AND claim_until<=clock_timestamp()));
    IF NOT FOUND THEN RAISE EXCEPTION 'child not claimable'; END IF;
    UPDATE agent_workers SET generation=generation+1 WHERE id=child RETURNING * INTO w;
    INSERT INTO audit_log(actor,action,object_type,object_id,detail)
        VALUES(l->>'ActorID','agent.tree_claim','agent_run',child::text,jsonb_build_object('generation',w.generation));
    RETURN agent_lease(child,w.generation);
END
$$;

CREATE FUNCTION agent_tree_save(l jsonb,res jsonb) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    root uuid := (l->>'RootID')::uuid;
    g bigint := (l->>'Generation')::bigint;
    binding jsonb := agent_lease(r,g);
    s jsonb := binding->'Scope';
    step text := res->>'Step';
    code text := res->>'Code';
    refs jsonb := res->'Citations';
    children jsonb := res->'Children';
    gaps jsonb := res->'Gaps';
    facts jsonb;
    joined jsonb;
    previous jsonb;
BEGIN
    IF l IS DISTINCT FROM binding->'Lease'
        OR NOT EXISTS (SELECT FROM agent_tree_pins WHERE root_id=root)
        OR EXISTS (SELECT FROM agent_permits WHERE run_id=r AND state IN ('reserved','consumed','unknown','anomaly'))
        OR NOT coalesce(
            res=jsonb_build_object('RunID',r,'Step',step,'Code',code,'Citations',refs,'Children',children,'Gaps',gaps)
            AND jsonb_array_length(gaps)<=10 AND gaps <@ '["source_gap","clock_uncertain","visibility_gap",
                "preservation_gap","review_blocked","identity_uncertain","evidence_gap","human_decision",
                "verify_response_and_recovery"]'::jsonb
            AND jsonb_array_length(refs)<=10 AND jsonb_array_length(children)<=2
            AND CASE WHEN r=root THEN step NOT IN ('identity','chronology')
                ELSE EXISTS (SELECT FROM agent_workers w JOIN agent_tree_jobs j ON j.run_id=w.id
                    WHERE w.id=r AND w.slot=step AND j.status='running') END
            AND CASE step
                WHEN 'intake' THEN code IN ('gaps_recorded','visibility_gap')
                WHEN 'preserve' THEN code IN ('custody_checked','preservation_gap')
                WHEN 'identity' THEN code IN ('identity_reviewed','identity_uncertain')
                WHEN 'chronology' THEN code IN ('chronology_reviewed','clock_uncertain')
                WHEN 'review' THEN code IN ('reviews_joined','review_blocked')
                WHEN 'findings' THEN code IN ('citations_checked','evidence_gap')
                WHEN 'recommend' THEN code IN ('recommendation_pending','human_decision')
                WHEN 'handoff' THEN code IN ('handoff_ready','verify_response_and_recovery')
                ELSE false END,false) THEN
        RAISE EXCEPTION 'invalid step binding';
    END IF;
    IF step='review' THEN
        IF jsonb_array_length(children)<>2 OR (SELECT count(*) FROM agent_tree_results x
            WHERE x.root_id=root AND x.step_id IN ('identity','chronology')
                AND children ? x.run_id::text AND gaps @> (x.result->'Gaps'))<>2 THEN
            RAISE EXCEPTION 'missing child results';
        END IF;
        SELECT coalesce(jsonb_agg(DISTINCT jsonb_build_object('kind','evidence',
            'id',agent_model_ref(root,'evidence',src))),'[]'::jsonb) INTO joined
            FROM agent_tree_results x, jsonb_array_elements_text(s->'Sources') src
            WHERE x.root_id=root AND x.step_id IN ('identity','chronology')
                AND (x.result->'Citations') @> jsonb_build_array(jsonb_build_object(
                    'kind','evidence','id',agent_model_ref(x.run_id,'evidence',src)));
        IF NOT (joined @> refs AND refs @> joined) OR (code='reviews_joined' AND refs='[]'::jsonb) THEN
            RAISE EXCEPTION 'unlinked child evidence';
        END IF;
    ELSIF children<>'[]'::jsonb THEN
        RAISE EXCEPTION 'unexpected child references';
    END IF;
    -- Verify the same bounded page under this run. A citation from a sibling,
    -- stale grant or another case cannot become a lead citation by copying it.
    IF refs<>'[]'::jsonb THEN
        facts := agent_model_projection(l,jsonb_build_object('kind','list_evidence','id','','source_id','',
            'cursor','','family','','code','','predicate','','status','','start',s->>'Start','end',s->>'End',
            'limit',10,'depth',0,'revision',0))->'facts';
        IF EXISTS (SELECT FROM jsonb_array_elements(refs) ref WHERE NOT EXISTS (
            SELECT FROM jsonb_array_elements(facts) fact
            WHERE ref=jsonb_build_object('kind','evidence','id',fact->>'id'))) THEN
            RAISE EXCEPTION 'unverified evidence';
        END IF;
    END IF;
    SELECT result INTO previous FROM agent_tree_results WHERE root_id=root AND step_id=step;
    IF FOUND THEN
        IF previous IS DISTINCT FROM res THEN RAISE EXCEPTION 'conflicting result'; END IF;
        RETURN;
    END IF;
    PERFORM agent_lease(r,g);
    INSERT INTO agent_tree_results(root_id,step_id,run_id,generation,result) VALUES(root,step,r,g,res);
    IF r<>root THEN
        UPDATE agent_tree_jobs SET status='done',claim_until=NULL WHERE run_id=r;
        UPDATE agent_workers SET active=false WHERE id=r;
    END IF;
    INSERT INTO audit_log(actor,action,object_type,object_id,detail)
        VALUES(l->>'ActorID','agent.tree_step','agent_run',r::text,jsonb_build_object('step',step,'code',code));
END
$$;

CREATE FUNCTION agent_tree_steps(l jsonb) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    binding jsonb := agent_lease(r,(l->>'Generation')::bigint);
    s jsonb := binding->'Scope';
    facts jsonb;
BEGIN
    IF l IS DISTINCT FROM binding->'Lease' OR r<>(l->>'RootID')::uuid
        OR NOT EXISTS (SELECT FROM agent_tree_pins WHERE root_id=r) THEN
        RAISE EXCEPTION 'pinned lead required';
    END IF;
    -- Recheck ordinary custody and source permissions even after a child
    -- has completed and its own lease has been retired.
    IF EXISTS (SELECT FROM agent_tree_results WHERE root_id=r AND result->'Citations'<>'[]'::jsonb) THEN
        facts := agent_model_projection(l,jsonb_build_object('kind','list_evidence','id','','source_id','',
            'cursor','','family','','code','','predicate','','status','','start',s->>'Start','end',s->>'End',
            'limit',100,'depth',0,'revision',0))->'facts';
        IF EXISTS (SELECT FROM agent_tree_results x, jsonb_array_elements(x.result->'Citations') ref
            WHERE x.root_id=r AND NOT EXISTS (SELECT FROM jsonb_array_elements_text(s->'Sources') src
                WHERE agent_model_ref(x.run_id,'evidence',src)=ref->>'id'
                AND facts @> jsonb_build_array(jsonb_build_object('id',agent_model_ref(r,'evidence',src))))) THEN
            RAISE EXCEPTION 'unavailable step evidence';
        END IF;
    END IF;
    RETURN coalesce((SELECT jsonb_agg(result ORDER BY saved_at,step_id) FROM agent_tree_results
        WHERE root_id=r),'[]'::jsonb);
END
$$;

CREATE FUNCTION agent_tree_stop(c uuid,r uuid,a uuid) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    PERFORM agent_lock_tree(r);
    PERFORM FROM operators WHERE id=a FOR SHARE;
    PERFORM FROM cases WHERE id=c FOR SHARE;
    IF NOT EXISTS (SELECT FROM agent_workers w JOIN agent_epochs h ON h.id=w.epoch_id
        WHERE w.id=r AND w.root_id=r AND h.case_id=c AND h.actor_id=a)
        OR NOT graph_visible(c,a,NULL) THEN
        RAISE EXCEPTION 'tree stop denied';
    END IF;
    UPDATE agent_workers SET active=false,generation=generation+1 WHERE root_id=r AND active;
    IF NOT FOUND THEN RETURN; END IF;
    UPDATE agent_tree_jobs SET status='stopped',claim_until=NULL
        WHERE run_id IN (SELECT id FROM agent_workers WHERE root_id=r) AND status IN ('queued','running');
    WITH cancelled AS (
        UPDATE agent_permits SET state='cancelled' WHERE state='reserved'
            AND run_id IN (SELECT id FROM agent_workers WHERE root_id=r) RETURNING id
    ) INSERT INTO agent_turn_audit(permit_id,action) SELECT id,'cancelled' FROM cancelled;
    INSERT INTO audit_log(actor,action,object_type,object_id)
        VALUES(a::text,'agent.tree_stop','agent_run',r::text);
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('agent_lease','agent_tree_binding','agent_tree_pin','agent_tree_spawn',
            'agent_tree_claim','agent_tree_save','agent_tree_steps','agent_tree_stop')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION agent_lease(uuid,bigint) TO fartex_gateway;
GRANT EXECUTE ON FUNCTION agent_tree_pin(jsonb,text),agent_tree_spawn(jsonb,jsonb),
    agent_tree_claim(jsonb,uuid),agent_tree_save(jsonb,jsonb),agent_tree_steps(jsonb) TO fartex_agents;
GRANT EXECUTE ON FUNCTION agent_tree_stop(uuid,uuid,uuid) TO fartex_api;
