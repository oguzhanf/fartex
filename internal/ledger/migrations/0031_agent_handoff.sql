-- Synthetic routes only. Older epochs retain their single route. A second
-- provider requires an explicit owner fixture grant and a fresh worker ID.
ALTER TABLE agent_authorities ADD COLUMN allow_fallback boolean NOT NULL DEFAULT false,
    ADD COLUMN replay_only boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT agent_replay_isolated CHECK (NOT (replay_only AND allow_fallback));
ALTER TABLE agent_workers ADD COLUMN predecessor_id uuid UNIQUE REFERENCES agent_workers(id);
ALTER TABLE agent_workers DROP CONSTRAINT agent_workers_check,
    ADD CONSTRAINT agent_worker_segment CHECK (
        CASE WHEN predecessor_id IS NOT NULL THEN
            predecessor_id=root_id AND id<>root_id AND parent_id IS NULL AND role='lead' AND slot='fallback'
        WHEN parent_id IS NULL THEN id=root_id AND role='lead'
        ELSE id<>root_id AND parent_id=root_id AND role IN ('analysis','bulk_extraction')
            AND max_input<=20000 AND max_output<=4000 AND max_attempts<=16 AND max_spend<=24000 END);

ALTER TABLE agent_permits DROP CONSTRAINT agent_permits_route_id_check,
    DROP CONSTRAINT agent_permits_provider_check, DROP CONSTRAINT agent_permits_model_check,
    ADD COLUMN operation text NOT NULL DEFAULT '',
    ADD COLUMN outcome text NOT NULL DEFAULT '' CHECK (outcome IN
        ('','success','refusal','unavailable','timeout','throttled','authentication',
         'malformed','unsupported','cancelled','budget','policy','unknown')),
    ADD COLUMN reserved_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    ADD CONSTRAINT agent_fixture_identity CHECK (
        (route_id='fixture' AND provider='fixture' AND model='fixture' AND operation='')
        OR (route_id='fixture' AND provider='replay' AND model='replay' AND operation='replay')
        OR (operation IN ('count','generate') AND (
            (route_id='fixture' AND provider='openai_compatible' AND model='fixture')
            OR (route_id='fixture-alt' AND provider='anthropic' AND model='claude-haiku-5-5'))));

CREATE TABLE agent_handoffs (
    root_id uuid PRIMARY KEY REFERENCES agent_workers(id),
    run_id uuid NOT NULL REFERENCES agent_workers(id),
    item jsonb NOT NULL
);

-- As in 0028, enforce the current actor, scope and deadline on every lease.
-- Only the approved successor may outlive its retired predecessor. A tree
-- accounting anomaly (root.paused) still fences the successor immediately.
CREATE OR REPLACE FUNCTION agent_tree_binding(r uuid,g bigint) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    w agent_workers;
    root agent_workers;
    h agent_epochs;
    auth agent_authorities;
    cutoff timestamptz;
BEGIN
    PERFORM agent_lock_tree(r);
    SELECT * INTO STRICT w FROM agent_workers WHERE id=r;
    SELECT * INTO STRICT root FROM agent_workers WHERE id=w.root_id;
    SELECT * INTO STRICT h FROM agent_epochs WHERE id=w.epoch_id;
    SELECT * INTO STRICT auth FROM agent_authorities WHERE epoch_id=h.id FOR SHARE;
    PERFORM FROM operators WHERE id=h.actor_id FOR SHARE;
    PERFORM FROM cases WHERE id=h.case_id AND status='open' FOR SHARE;
    IF NOT FOUND OR NOT graph_visible(h.case_id,h.actor_id,NULL)
        OR EXISTS (SELECT FROM reach_cases WHERE case_id=h.case_id)
        OR auth.revoked OR auth.authority_revision<>(w.scope->>'AuthorityRevision')::bigint
        OR EXISTS (SELECT FROM agent_permits p JOIN agent_workers b ON b.id=p.run_id
            WHERE b.epoch_id=h.id AND (p.operation='replay')<>auth.replay_only)
        OR auth.projection_revision<>(w.scope->>'ProjectionRevision')::bigint
        OR NOT (w.scope->'Sources' <@ to_jsonb(auth.sources)
            AND w.scope->'Entities' <@ to_jsonb(auth.entities)
            AND w.scope->'Tools' <@ to_jsonb(auth.tools)) THEN
        RAISE EXCEPTION 'agent authority denied' USING ERRCODE='42501';
    END IF;
    cutoff := least(w.deadline,root.deadline,h.deadline,(w.scope->>'ExpiresAt')::timestamptz);
    IF g IS DISTINCT FROM w.generation OR NOT w.active OR w.paused OR root.paused
        OR (SELECT count(*) FROM agent_workers WHERE epoch_id=h.id AND active)>h.max_active
        OR (w.predecessor_id IS NULL AND NOT root.active)
        OR (w.predecessor_id IS NOT NULL AND (root.active OR NOT auth.allow_fallback))
        OR cutoff<=clock_timestamp() THEN
        RAISE EXCEPTION 'inactive agent lease';
    END IF;
    RETURN jsonb_build_object('Scope',w.scope,'Lease',jsonb_build_object(
        'RunID',r,'RootID',w.root_id,'ParentID',coalesce(w.parent_id::text,''),
        'EpochID',h.id,'ActorID',h.actor_id,'Role',w.role,'Generation',g,'Deadline',agent_utc(cutoff)));
END
$$;

-- Size the output before serializing the final request. A zero-input probe
-- is useful before measuring the body. This lookup never reserves capacity.
CREATE FUNCTION agent_route_bounds(l jsonb,ni bigint) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    w agent_workers;
    root agent_workers;
    h agent_epochs;
    remaining bigint := 16000;
    totals record;
BEGIN
    IF l IS DISTINCT FROM agent_lease(r,(l->>'Generation')::bigint)->'Lease'
        OR ni IS NULL OR ni NOT BETWEEN 0 AND 100000 THEN
        RAISE EXCEPTION 'invalid route binding';
    END IF;
    SELECT * INTO STRICT w FROM agent_workers WHERE id=r;
    SELECT * INTO STRICT root FROM agent_workers WHERE id=w.root_id;
    SELECT * INTO STRICT h FROM agent_epochs WHERE id=w.epoch_id;
    IF h.exercise_id IS NOT NULL THEN
        SELECT least(remaining,x.max_spend-ni-coalesce(sum(p.spend_micros),0)) INTO remaining
        FROM agent_exercises x JOIN agent_epochs e ON e.exercise_id=x.id
        JOIN agent_workers b ON b.epoch_id=e.id
        LEFT JOIN agent_permits p ON p.run_id=b.id AND p.state NOT IN ('expired','cancelled')
            AND NOT (p.state='reserved' AND (p.deadline<=clock_timestamp() OR p.generation<>b.generation OR NOT b.active))
        WHERE x.id=h.exercise_id GROUP BY x.id;
    END IF;
    FOR totals IN
        SELECT limits.*,coalesce(sum(p.input_tokens),0) used_in,coalesce(sum(p.output_tokens),0) used_out,
            coalesce(sum(p.spend_micros),0) used_cost,count(p.id) attempts,
            bool_or(p.state='unknown' OR (p.state='consumed' AND p.deadline<=clock_timestamp())) unresolved
        FROM (VALUES
            ('epoch',h.max_input,h.max_output,h.max_spend,h.max_attempts),
            ('tree',root.max_input,root.max_output,root.max_spend,root.max_attempts),
            ('run',w.max_input,w.max_output,w.max_spend,w.max_attempts)
        ) limits(level_name,cap_in,cap_out,cap_cost,cap_attempts)
        JOIN agent_workers b ON b.epoch_id=h.id AND
            CASE limits.level_name WHEN 'epoch' THEN true WHEN 'tree' THEN b.root_id=root.id ELSE b.id=r END
        LEFT JOIN agent_permits p ON p.run_id=b.id AND p.state NOT IN ('expired','cancelled')
            AND NOT (p.state='reserved' AND (p.deadline<=clock_timestamp() OR p.generation<>b.generation OR NOT b.active))
        GROUP BY 1,2,3,4,5
    LOOP
        IF totals.used_in+greatest(ni,1)>totals.cap_in OR totals.attempts>=totals.cap_attempts OR totals.unresolved THEN
            remaining := 0;
        END IF;
        remaining := least(remaining,totals.cap_out-totals.used_out,totals.cap_cost-totals.used_cost-ni);
    END LOOP;
    RETURN jsonb_build_object('RouteID',CASE WHEN w.predecessor_id IS NULL THEN 'fixture' ELSE 'fixture-alt' END,
        'RemainingOutput',greatest(remaining,0));
END
$$;

-- Reuse the original debit and reconciliation transactions. Their internal
-- fixture price is identical for both keyless routes. The gateway cannot
-- invoke these helpers directly or choose attribution via a receipt.
ALTER FUNCTION agent_reserve_turn(jsonb) RENAME TO agent_reserve_budget;
ALTER FUNCTION agent_settle_turn(uuid,jsonb) RENAME TO agent_settle_budget;
REVOKE EXECUTE ON FUNCTION agent_reserve_budget(jsonb),agent_settle_budget(uuid,jsonb) FROM fartex_gateway;

CREATE FUNCTION agent_reserve_turn(req jsonb) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (req#>>'{Lease,RunID}')::uuid;
    op text := coalesce(req->>'Operation','');
    route text;
    permit jsonb;
BEGIN
    PERFORM agent_lock_tree(r);
    SELECT CASE WHEN predecessor_id IS NULL THEN 'fixture' ELSE 'fixture-alt' END INTO STRICT route
        FROM agent_workers WHERE id=r;
    IF req->>'RouteID' IS DISTINCT FROM route OR op NOT IN ('','count','generate','replay')
        OR (op='replay') IS DISTINCT FROM (SELECT a.replay_only FROM agent_authorities a
            JOIN agent_workers w ON w.epoch_id=a.epoch_id WHERE w.id=r FOR SHARE OF a)
        OR (op='' AND route<>'fixture') THEN
        RAISE EXCEPTION 'unauthorized route';
    END IF;
    permit := agent_reserve_budget(req || jsonb_build_object('RouteID','fixture'));
    IF op='replay' THEN
        -- Keep deterministic synthetic quota debits, with no served model
        -- attribution or billable provider usage.
        UPDATE agent_permits SET operation=op,provider='replay',model='replay'
            WHERE id=(permit->>'ID')::uuid;
    ELSIF op<>'' THEN
        UPDATE agent_permits SET route_id=route,operation=op,
            provider=CASE route WHEN 'fixture' THEN 'openai_compatible' ELSE 'anthropic' END,
            model=CASE route WHEN 'fixture' THEN 'fixture' ELSE 'claude-haiku-5-5' END
            WHERE id=(permit->>'ID')::uuid;
    END IF;
    RETURN permit || jsonb_build_object('RouteID',route);
END
$$;

CREATE FUNCTION agent_settle_turn(pid uuid,receipt jsonb) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE anomaly boolean;
BEGIN
    anomaly := agent_settle_budget(pid,receipt);
    -- Reconciliation may correct accounting but never reclassify a delivery
    -- that already failed ambiguously or turn it into a new routing decision.
    UPDATE agent_permits SET outcome=coalesce(receipt->>'Outcome','')
        WHERE id=pid AND outcome='';
    RETURN anomaly;
END
$$;

-- Terminal pause stops all outstanding claims and unused permits. The
-- attribution and the item are committed together, with database time.
CREATE FUNCTION agent_route_pause(l jsonb,h jsonb) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    root uuid := (l->>'RootID')::uuid;
    binding jsonb := agent_lease(r,(l->>'Generation')::bigint);
    s jsonb := binding->'Scope';
    reason text := h->>'Reason';
    refs jsonb := h->'Evidence';
    facts jsonb;
    item jsonb;
BEGIN
    IF l IS DISTINCT FROM binding->'Lease' OR NOT coalesce(
        reason IN ('refusal','unavailable','timeout','throttled','authentication','malformed',
            'unsupported','cancelled','budget','policy','unknown','fallback_complete')
        AND h->>'NextAction'='review' AND jsonb_typeof(h->'RetryEligible')='boolean'
        AND jsonb_array_length(refs)<=10,false) THEN
        RAISE EXCEPTION 'invalid handoff';
    END IF;
    -- A successful alternate is terminal for a scoped worker. The closed
    -- acknowledgement lives on its own settled permit, never on the
    -- predecessor's playbook step or a caller-supplied response body.
    IF reason='fallback_complete' AND NOT coalesce((
        SELECT p.route_id='fixture-alt' AND p.operation='generate'
            AND p.generation=(l->>'Generation')::bigint AND p.state='settled' AND p.outcome='success'
            AND NOT EXISTS (SELECT FROM agent_turn_audit a WHERE a.permit_id=p.id AND a.action='unknown')
        FROM agent_permits p WHERE p.run_id=r ORDER BY p.reserved_at DESC,p.id DESC LIMIT 1
    ),false) THEN
        RAISE EXCEPTION 'unverified alternate acknowledgement';
    END IF;
    -- Workers can report a lost gateway without having projection grants.
    -- Attach only the bounded ordinary evidence visible to this exact lease.
    IF refs<>'[]'::jsonb OR s->'Tools' ? 'list_evidence' THEN
        facts := agent_model_projection(l,jsonb_build_object('kind','list_evidence','id','','source_id','',
            'cursor','','family','','code','','predicate','','status','','start',s->>'Start','end',s->>'End',
            'limit',10,'depth',0,'revision',0))->'facts';
        IF refs='[]'::jsonb THEN
            SELECT coalesce(jsonb_agg(jsonb_build_object('kind','evidence','id',fact->>'id') ORDER BY fact->>'id'),'[]'::jsonb)
                INTO refs FROM jsonb_array_elements(facts) fact WHERE fact->>'kind'='evidence';
        ELSIF EXISTS (SELECT FROM jsonb_array_elements(refs) ref WHERE NOT EXISTS (
            SELECT FROM jsonb_array_elements(facts) fact
            WHERE ref=jsonb_build_object('kind','evidence','id',fact->>'id'))) THEN
            RAISE EXCEPTION 'unverified handoff evidence';
        END IF;
    END IF;
    PERFORM agent_tree_stop((s->>'CaseID')::uuid,root,(l->>'ActorID')::uuid);
    UPDATE agent_workers SET paused=true WHERE id IN (root,r);
    item := jsonb_build_object('Reason',reason,'Evidence',refs,'NextAction','review',
        'BlockedAt',agent_utc(clock_timestamp()),'RetryEligible',
        reason IN ('unavailable','throttled') AND (h->>'RetryEligible')::boolean);
    INSERT INTO agent_handoffs(root_id,run_id,item) VALUES(root,r,item);
    INSERT INTO audit_log(actor,action,object_type,object_id,detail)
        VALUES(l->>'ActorID','agent.handoff','agent_run',r::text,jsonb_build_object('reason',reason));
END
$$;

CREATE FUNCTION agent_route_handoff(c uuid,a uuid,r uuid) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    item jsonb;
    origin uuid;
BEGIN
    SELECT x.item,x.run_id INTO STRICT item,origin FROM agent_handoffs x
        JOIN agent_workers w ON w.id=x.run_id JOIN agent_epochs h ON h.id=w.epoch_id
        JOIN agent_authorities auth ON auth.epoch_id=h.id
        WHERE r IN (x.root_id,x.run_id) AND h.case_id=c AND h.actor_id=a
            AND graph_visible(c,a,NULL) AND NOT EXISTS (SELECT FROM reach_cases WHERE case_id=c)
            AND NOT auth.revoked AND auth.authority_revision=(w.scope->>'AuthorityRevision')::bigint
            AND auth.projection_revision=(w.scope->>'ProjectionRevision')::bigint
            AND w.scope->'Sources' <@ to_jsonb(auth.sources)
            AND w.scope->'Entities' <@ to_jsonb(auth.entities)
            AND w.scope->'Tools' <@ to_jsonb(auth.tools);
    IF EXISTS (SELECT FROM jsonb_array_elements(item->'Evidence') ref WHERE NOT EXISTS (
        SELECT FROM analysis_visible_sources(c,a) v
        JOIN analysis_custody k ON k.case_id=c AND k.id=v.id AND k.ordinary_id=v.id
        JOIN agent_model_evidence e ON e.case_id=c AND e.id=k.id
        WHERE agent_model_ref(origin,'evidence',e.id::text)=ref->>'id')) THEN
        RAISE EXCEPTION 'unavailable handoff evidence';
    END IF;
    RETURN item;
END
$$;

-- One lead successor per root. Refusals and definite outages are eligible
-- only on the most recent settled generation. A control call, pending usage
-- or exhausted shared budget must never authorize a route change.
CREATE FUNCTION agent_route_fallback(l jsonb,route text) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    binding jsonb := agent_lease(r,(l->>'Generation')::bigint);
    c uuid := (binding#>>'{Scope,CaseID}')::uuid;
    p agent_permits;
    successor uuid := gen_random_uuid();
    started timestamptz;
BEGIN
    IF l IS DISTINCT FROM binding->'Lease' OR r<>(l->>'RootID')::uuid OR route IS DISTINCT FROM 'fixture-alt'
        OR NOT EXISTS (SELECT FROM agent_authorities WHERE epoch_id=(l->>'EpochID')::uuid AND allow_fallback)
        OR (agent_route_bounds(l,1)->>'RemainingOutput')::bigint<1
        OR EXISTS (SELECT FROM agent_workers w JOIN agent_permits x ON x.run_id=w.id
            WHERE w.root_id=r AND x.state IN ('consumed','unknown')) THEN
        RAISE EXCEPTION 'fallback denied';
    END IF;
    SELECT * INTO STRICT p FROM agent_permits WHERE run_id=r ORDER BY reserved_at DESC,id DESC LIMIT 1;
    IF p.generation<>(l->>'Generation')::bigint OR p.route_id<>'fixture' OR p.state<>'settled'
        OR p.operation<>'generate' OR p.outcome NOT IN ('refusal','unavailable')
        OR EXISTS (SELECT FROM agent_turn_audit WHERE permit_id=p.id AND action='unknown') THEN
        RAISE EXCEPTION 'ineligible attempt';
    END IF;
    PERFORM agent_tree_stop(c,r,(l->>'ActorID')::uuid);
    started := clock_timestamp();
    INSERT INTO agent_workers(id,epoch_id,root_id,predecessor_id,slot,role,deadline,scope,
        max_input,max_output,max_attempts,max_spend)
        SELECT successor,epoch_id,r,r,'fallback',role,(l->>'Deadline')::timestamptz,scope,
            max_input,max_output,max_attempts,max_spend FROM agent_workers WHERE id=r;
    PERFORM agent_lease(successor,1);
    INSERT INTO audit_log(actor,action,object_type,object_id,detail)
        VALUES(l->>'ActorID','agent.fallback','agent_run',successor::text,
            jsonb_build_object('predecessor',r,'route',route,'reason',p.outcome,'permit',p.id));
    RETURN jsonb_build_object('Created',true,'Run',jsonb_build_object('id',successor,
        'case_id',c,'role','lead','status','running','requested_by',l->>'ActorID',
        'model_family','anthropic','model_id','claude-haiku-5-5','created_at',started,'started_at',started));
END
$$;

-- A worker waiting for its in-flight gateway response may continue waiting
-- through the one authorized transition. Never return a replacement lease.
-- The stop transaction increments the predecessor generation exactly once.
CREATE FUNCTION agent_fallback_active(l jsonb) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (l->>'RunID')::uuid;
    successor uuid;
    previous_generation bigint;
    expected jsonb;
BEGIN
    PERFORM agent_lock_tree(r);
    SELECT w.id,p.generation-1 INTO successor,previous_generation
        FROM agent_workers p JOIN agent_workers w ON w.predecessor_id=p.id
        WHERE p.id=r AND p.root_id=r AND NOT p.active AND NOT p.paused
            AND w.active AND w.generation=1 AND w.epoch_id=p.epoch_id AND w.scope=p.scope;
    IF NOT FOUND THEN RETURN false; END IF;
    -- Role, root, actor, epoch, parent and absolute cutoff must match the
    -- current authorized successor. Revocation or expiry fails closed.
    expected := (agent_lease(successor,1)->'Lease') ||
        jsonb_build_object('RunID',r,'Generation',previous_generation);
    RETURN expected=l;
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('agent_tree_binding','agent_route_bounds','agent_route_pause','agent_route_handoff',
            'agent_route_fallback','agent_fallback_active','agent_reserve_turn','agent_reserve_budget',
            'agent_settle_turn','agent_settle_budget')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION agent_route_bounds(jsonb,bigint),agent_reserve_turn(jsonb),
    agent_settle_turn(uuid,jsonb),agent_route_fallback(jsonb,text),agent_fallback_active(jsonb) TO fartex_gateway;
GRANT EXECUTE ON FUNCTION agent_route_pause(jsonb,jsonb) TO fartex_agents,fartex_gateway;
GRANT EXECUTE ON FUNCTION agent_route_handoff(uuid,uuid,uuid) TO fartex_api;
