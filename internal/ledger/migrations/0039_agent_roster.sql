-- Fixture-only analyst controls. Redirects use distinct worker identities.
-- Do not overload predecessor_id, which is a gateway route authorization.
ALTER TABLE agent_workers ADD COLUMN roster_at timestamptz,
    ADD COLUMN redirected_from uuid UNIQUE REFERENCES agent_workers(id),
    ADD COLUMN retired_slot boolean NOT NULL DEFAULT false,
    DROP CONSTRAINT agent_workers_root_id_slot_key;
UPDATE agent_workers w SET roster_at=CASE WHEN w.id=w.root_id
    THEN (w.scope->>'End')::timestamptz
    ELSE coalesce((SELECT created_at FROM agent_tree_jobs WHERE run_id=w.id),clock_timestamp()) END;
ALTER TABLE agent_workers ALTER COLUMN roster_at SET NOT NULL,
    ALTER COLUMN roster_at SET DEFAULT clock_timestamp();
CREATE UNIQUE INDEX agent_current_slot ON agent_workers(root_id,slot) WHERE NOT retired_slot;
CREATE INDEX agent_roster_order ON agent_workers(epoch_id,roster_at,id);

-- Existing trees have at most two cumulative child starts. Preserve this
-- ceiling across root forks, including starts in a retired tree.
CREATE FUNCTION agent_roster_fanout() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF NEW.parent_id IS NOT NULL AND (SELECT count(*) FROM agent_workers
        WHERE epoch_id=NEW.epoch_id AND parent_id IS NOT NULL)>=2 THEN
        RAISE EXCEPTION 'child capacity exhausted';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER agent_roster_fanout BEFORE INSERT ON agent_workers
    FOR EACH ROW EXECUTE FUNCTION agent_roster_fanout();

-- On an idempotent spawn retry, resolve the original request to the
-- replacement job. Only the replacement's narrower lease can be claimed.
ALTER FUNCTION agent_tree_spawn(jsonb,jsonb) RENAME TO agent_roster_base_spawn;
REVOKE EXECUTE ON FUNCTION agent_roster_base_spawn(jsonb,jsonb) FROM fartex_agents;
CREATE FUNCTION agent_tree_spawn(l jsonb,req jsonb) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE r uuid := (l->>'RunID')::uuid; binding jsonb; job agent_tree_jobs; original jsonb;
BEGIN
    binding := agent_lease(r,(l->>'Generation')::bigint);
    IF l IS DISTINCT FROM binding->'Lease' OR r<>(l->>'RootID')::uuid THEN
        RAISE EXCEPTION 'parent lease required';
    END IF;
    SELECT j.* INTO job FROM agent_workers w JOIN agent_tree_jobs j ON j.run_id=w.id
        WHERE w.parent_id=r AND w.slot=req->>'PlaybookStep' AND NOT w.retired_slot
            AND w.redirected_from IS NOT NULL;
    IF FOUND THEN
        SELECT j.request INTO STRICT original FROM agent_workers w
            JOIN agent_tree_jobs j ON j.run_id=w.redirected_from WHERE w.id=job.run_id;
        IF req IS DISTINCT FROM original AND req IS DISTINCT FROM job.request THEN
            RAISE EXCEPTION 'conflicting spawn';
        END IF;
        RETURN jsonb_build_object('Created',false,'Run',jsonb_build_object('id',job.run_id,
            'case_id',binding#>>'{Scope,CaseID}','role',req->>'Role','status',job.status,
            'requested_by',l->>'ActorID','created_at',agent_utc(job.created_at)));
    END IF;
    RETURN agent_roster_base_spawn(l,req);
END
$$;

-- No epoch means the existing case stream has no additional M5 gate.
CREATE FUNCTION agent_roster_access(c uuid,a uuid) RETURNS boolean LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT NOT EXISTS (SELECT FROM agent_epochs WHERE case_id=c) OR EXISTS (
        SELECT FROM agent_epochs h JOIN agent_authorities auth ON auth.epoch_id=h.id
        WHERE h.case_id=c AND h.actor_id=a AND NOT auth.revoked AND graph_visible(c,a,NULL)
        AND EXISTS (SELECT FROM agent_workers w WHERE w.epoch_id=h.id
            AND auth.authority_revision=(w.scope->>'AuthorityRevision')::bigint
            AND auth.projection_revision=(w.scope->>'ProjectionRevision')::bigint
            AND w.scope->'Sources' <@ to_jsonb(auth.sources)
            AND w.scope->'Entities' <@ to_jsonb(auth.entities)
            AND w.scope->'Tools' <@ to_jsonb(auth.tools))
        AND NOT EXISTS (SELECT FROM reach_cases WHERE case_id=c))
$$;

-- Bind a revision to the entire branch, including claims, accounting and
-- saved work. Recompute under the same epoch lock used for admission.
CREATE FUNCTION agent_roster_revision(r uuid) RETURNS text LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT md5(jsonb_agg(jsonb_build_array(w.id,w.xmin::text,j.xmin::text,
        (SELECT jsonb_agg(jsonb_build_array(p.id,p.xmin::text) ORDER BY p.id)
            FROM agent_permits p WHERE p.run_id=w.id),
        (SELECT jsonb_agg(t.step_id ORDER BY t.step_id) FROM agent_tree_results t WHERE t.run_id=w.id))
        ORDER BY w.id)::text || r::text)
    FROM agent_workers w LEFT JOIN agent_tree_jobs j ON j.run_id=w.id
    WHERE w.root_id=(SELECT root_id FROM agent_workers WHERE id=r)
$$;

CREATE FUNCTION agent_roster_page(c uuid,a uuid,r uuid,after_at timestamptz,after_id uuid,n integer)
RETURNS SETOF jsonb LANGUAGE plpgsql STABLE SECURITY DEFINER AS $$
BEGIN
    IF r IS NOT NULL AND c IS NULL THEN
        SELECT h.case_id INTO c FROM agent_workers w JOIN agent_epochs h ON h.id=w.epoch_id WHERE w.id=r;
        IF NOT FOUND THEN RETURN; END IF;
    END IF;
    IF NOT graph_visible(c,a,NULL) OR NOT agent_roster_access(c,a) THEN
        RAISE EXCEPTION 'roster denied' USING ERRCODE='42501';
    END IF;
    RETURN QUERY
    WITH page AS MATERIALIZED (
        SELECT w.*,h.deadline AS epoch_deadline FROM agent_epochs h
        JOIN agent_workers w ON w.epoch_id=h.id JOIN agent_authorities auth ON auth.epoch_id=h.id
        WHERE h.case_id=c AND h.actor_id=a AND NOT auth.revoked AND (r IS NULL OR w.id=r)
            AND auth.authority_revision=(w.scope->>'AuthorityRevision')::bigint
            AND auth.projection_revision=(w.scope->>'ProjectionRevision')::bigint
            AND w.scope->'Sources' <@ to_jsonb(auth.sources)
            AND w.scope->'Entities' <@ to_jsonb(auth.entities)
            AND w.scope->'Tools' <@ to_jsonb(auth.tools)
            AND (after_at IS NULL OR (w.roster_at,w.id)>(after_at,after_id))
        ORDER BY w.roster_at,w.id LIMIT least(101,greatest(1,n)))
    SELECT jsonb_build_object(
        'ID',w.id,'CaseID',c,'RootID',w.root_id,'ParentID',w.parent_id,
        'PredecessorID',coalesce(w.redirected_from,w.predecessor_id),
        'Role',w.role,'Objective',CASE WHEN w.role='lead' THEN 'triage'
            WHEN w.role='analysis' THEN 'identity' ELSE 'chronology' END,
        'Status',CASE WHEN successor.redirected_from IS NOT NULL THEN 'redirected'
            WHEN successor.predecessor_id IS NOT NULL THEN 'superseded'
            WHEN w.paused THEN 'paused'
            WHEN j.status='done' OR result.step_id='handoff' THEN 'done'
            WHEN NOT w.active THEN 'stopped'
            WHEN cutoff.at_time<=statement_timestamp() THEN 'expired'
            ELSE coalesce(j.status,'running') END,
        'Why',CASE w.role WHEN 'lead' THEN 'Review case evidence and gaps.'
            WHEN 'analysis' THEN 'Check identity evidence.' ELSE 'Check the order of events.' END,
        'Found',result.result->>'Code','CreatedAt',agent_utc(w.roster_at),'Deadline',agent_utc(cutoff.at_time),
        'Revision',agent_roster_revision(w.id),'TokensIn',usage.ni,'TokensOut',usage.no_tokens,
        'Attempts',usage.attempts,'Provider',served.provider,'Model',served.model,
        'Qualification',CASE WHEN auth.replay_only THEN 'replay' ELSE 'unverified' END,
        'Citations',links.refs,'Handoff',CASE WHEN hand.run_id IS NOT NULL THEN jsonb_build_object(
            'Reason',hand.item->'Reason','NextAction','review','BlockedAt',hand.item->'BlockedAt',
            'RetryEligible',hand.item->'RetryEligible','Evidence',links.refs) END)
    FROM page w JOIN agent_authorities auth ON auth.epoch_id=w.epoch_id
    JOIN agent_workers root ON root.id=w.root_id
    LEFT JOIN agent_workers successor ON successor.predecessor_id=w.id OR successor.redirected_from=w.id
    LEFT JOIN agent_tree_jobs j ON j.run_id=w.id
    LEFT JOIN agent_handoffs hand ON hand.run_id=w.id
    CROSS JOIN LATERAL (SELECT least(w.deadline,w.epoch_deadline,root.deadline,
        (w.scope->>'ExpiresAt')::timestamptz) AS at_time) cutoff
    LEFT JOIN LATERAL (SELECT x.step_id,x.result FROM agent_tree_results x WHERE x.run_id=w.id
        ORDER BY x.saved_at DESC,x.step_id DESC LIMIT 1) result ON true
    CROSS JOIN LATERAL (SELECT sum(p.input_tokens) ni,sum(p.output_tokens) no_tokens,count(*) attempts
        FROM agent_permits p WHERE p.run_id=w.id AND p.state NOT IN ('cancelled','expired')) usage
    LEFT JOIN LATERAL (SELECT p.provider,p.model FROM agent_permits p
        WHERE p.run_id=w.id AND p.operation='generate' AND p.state='settled'
        ORDER BY p.reserved_at DESC,p.id DESC LIMIT 1) served ON true
    CROSS JOIN LATERAL (
        SELECT coalesce(jsonb_agg(jsonb_build_object('kind','evidence','id',e.id) ORDER BY e.id),'[]') refs
        FROM analysis_visible_sources(c,a) v
        JOIN analysis_custody k ON k.case_id=c AND k.id=v.id AND k.ordinary_id=v.id
        JOIN agent_model_evidence e ON e.case_id=c AND e.id=k.id
        WHERE w.scope->'Sources' ? e.id::text AND graph_visible(c,a,e.id)
            AND coalesce(hand.item->'Evidence',result.result->'Citations','[]'::jsonb) @>
                jsonb_build_array(jsonb_build_object('kind','evidence','id',agent_model_ref(w.id,'evidence',e.id::text)))
    ) links
    ORDER BY w.roster_at,w.id;
END
$$;

CREATE FUNCTION agent_roster_stop(c uuid,r uuid,a uuid) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE w agent_workers; current_status text;
BEGIN
    PERFORM agent_lock_tree(r);
    SELECT * INTO STRICT w FROM agent_workers WHERE id=r;
    PERFORM FROM agent_authorities WHERE epoch_id=w.epoch_id FOR SHARE;
    PERFORM FROM operators WHERE id=a FOR SHARE;
    PERFORM FROM cases WHERE id=c FOR SHARE;
    SELECT item->>'Status' INTO current_status FROM agent_roster_page(c,a,r,NULL,NULL,1) item;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'stop denied' USING ERRCODE='42501';
    END IF;
    IF current_status NOT IN ('queued','running') THEN
        RAISE EXCEPTION 'worker already terminal';
    END IF;
    IF w.id=w.root_id THEN
        PERFORM agent_tree_stop(c,r,a);
        RETURN;
    END IF;
    UPDATE agent_workers SET active=false,generation=generation+1 WHERE id=r AND active;
    IF NOT FOUND THEN RETURN; END IF;
    UPDATE agent_tree_jobs SET status='stopped',claim_until=NULL
        WHERE run_id=r AND status IN ('queued','running');
    WITH cancelled AS (
        UPDATE agent_permits SET state='cancelled' WHERE state='reserved' AND run_id=r RETURNING id
    ) INSERT INTO agent_turn_audit(permit_id,action) SELECT id,'cancelled' FROM cancelled;
    INSERT INTO audit_log(actor,action,object_type,object_id)
        VALUES(a::text,'agent.branch_stop','agent_run',r::text);
END
$$;

CREATE FUNCTION agent_roster_redirect(c uuid,r uuid,a uuid,req jsonb) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    w agent_workers;
    fork agent_workers;
    binding jsonb;
    scope_next jsonb;
    field text;
    selected jsonb;
    usage record;
    job agent_tree_jobs;
    next_id uuid := gen_random_uuid();
    step text := req->>'PlaybookStep';
BEGIN
    PERFORM agent_lock_tree(r);
    SELECT * INTO STRICT w FROM agent_workers WHERE id=r;
    IF NOT EXISTS (SELECT FROM agent_epochs WHERE id=w.epoch_id AND case_id=c AND actor_id=a)
        OR NOT agent_roster_access(c,a) THEN
        RAISE EXCEPTION 'redirect denied' USING ERRCODE='42501';
    END IF;
    IF req->>'ExpectedRevision' IS DISTINCT FROM agent_roster_revision(r) THEN
        RAISE EXCEPTION 'stale revision' USING ERRCODE='FX409';
    END IF;
    -- Queued children have no claim yet. This checks the underlying
    -- immutable authority without issuing a lease to the analyst.
    binding := agent_tree_binding(r,w.generation);
    IF w.predecessor_id IS NOT NULL OR EXISTS (
        SELECT FROM agent_tree_results WHERE run_id=r AND step_id='handoff') OR EXISTS (
        SELECT FROM agent_workers b JOIN agent_permits p ON p.run_id=b.id
        WHERE b.epoch_id=w.epoch_id AND p.state IN ('consumed','unknown','anomaly')) THEN
        RAISE EXCEPTION 'redirect unavailable';
    END IF;
    IF step IS DISTINCT FROM (CASE WHEN w.parent_id IS NULL THEN 'triage' ELSE w.slot END)
        OR step NOT IN ('triage','identity','chronology')
        OR req-ARRAY['PlaybookStep','ExpectedRevision','Sources','Entities','Tools']<>'{}'::jsonb THEN
        RAISE EXCEPTION 'invalid redirect step' USING ERRCODE='22023';
    END IF;
    scope_next := w.scope;
    FOREACH field IN ARRAY ARRAY['Sources','Entities','Tools'] LOOP
        selected := coalesce(nullif(req->field,'null'::jsonb),w.scope->field);
        IF NOT coalesce(jsonb_typeof(selected)='array' AND jsonb_array_length(selected) BETWEEN 1 AND 100
            AND selected <@ (w.scope->field)
            AND jsonb_array_length(selected)=(SELECT count(DISTINCT val) FROM jsonb_array_elements_text(selected) val),false) THEN
            RAISE EXCEPTION 'invalid redirect selector' USING ERRCODE='22023';
        END IF;
        scope_next := jsonb_set(scope_next,ARRAY[field],selected);
    END LOOP;
    -- Synthetic scope tokens need not refer to an artifact. Every selector
    -- that does identify evidence must still pass the model projection gate.
    IF EXISTS (SELECT FROM jsonb_array_elements_text(scope_next->'Sources') src
        JOIN evidence ev ON ev.id::text=src
        WHERE ev.case_id<>c OR NOT graph_visible(c,a,ev.id) OR NOT EXISTS (
            SELECT FROM analysis_visible_sources(c,a) v
            JOIN analysis_custody k ON k.case_id=c AND k.id=v.id AND k.ordinary_id=v.id
            JOIN agent_model_evidence e ON e.case_id=c AND e.id=k.id
            WHERE e.id=ev.id)) THEN
        RAISE EXCEPTION 'redirect source denied' USING ERRCODE='42501';
    END IF;
    SELECT * INTO job FROM agent_tree_jobs WHERE run_id=r;
    IF w.parent_id IS NOT NULL AND job.run_id IS NULL THEN
        RAISE EXCEPTION 'missing playbook job';
    END IF;
    PERFORM agent_roster_stop(c,r,a);
    -- A new root inherits the unused tree allowance. Child replacements
    -- keep the same root and subtract their own settled work. Epoch and
    -- exercise charges remain in the original ledger in both cases.
    SELECT coalesce(sum(p.input_tokens),0) ni,coalesce(sum(p.output_tokens),0) no_tokens,
        coalesce(sum(p.spend_micros),0) cost,count(*) attempts INTO usage
        FROM agent_workers b JOIN agent_permits p ON p.run_id=b.id
        WHERE (b.root_id=r OR b.id=r) AND p.state NOT IN ('cancelled','expired');
    IF w.max_input<=usage.ni OR w.max_output<=usage.no_tokens OR w.max_attempts<=usage.attempts
        OR w.max_spend<usage.cost+2 THEN
        RAISE EXCEPTION 'redirect budget exhausted';
    END IF;
    IF w.parent_id IS NOT NULL THEN
        UPDATE agent_workers SET retired_slot=true WHERE id=r;
    END IF;
    INSERT INTO agent_workers(id,epoch_id,root_id,parent_id,redirected_from,slot,role,deadline,scope,
        max_input,max_output,max_attempts,max_spend)
    VALUES(next_id,w.epoch_id,coalesce(w.parent_id,next_id),w.parent_id,r,w.slot,w.role,
        (binding#>>'{Lease,Deadline}')::timestamptz,scope_next,w.max_input-usage.ni,
        w.max_output-usage.no_tokens,w.max_attempts-usage.attempts,w.max_spend-usage.cost)
    RETURNING * INTO fork;
    IF (agent_route_bounds(agent_lease(next_id,1)->'Lease',1)->>'RemainingOutput')::bigint<1 THEN
        RAISE EXCEPTION 'redirect budget exhausted';
    END IF;
    IF w.parent_id IS NULL THEN
        INSERT INTO agent_tree_pins(root_id,digest)
            SELECT next_id,digest FROM agent_tree_pins WHERE root_id=r;
    ELSE
        INSERT INTO agent_tree_jobs(run_id,request) VALUES(next_id,job.request || jsonb_build_object(
            'Scope',scope_next,'Deadline',agent_utc(fork.deadline),'InputTokens',fork.max_input,
            'OutputTokens',fork.max_output,'SpendMicros',fork.max_spend,'Attempts',fork.max_attempts));
    END IF;
    INSERT INTO audit_log(actor,action,object_type,object_id,detail)
        VALUES(a::text,'agent.redirect','agent_run',next_id::text,jsonb_build_object('predecessor',r,'step',step));
    RETURN jsonb_build_object('id',next_id,'case_id',c,'role',w.role,
        'status',CASE WHEN w.parent_id IS NULL THEN 'running' ELSE 'queued' END,
        'requested_by',a,'created_at',agent_utc(fork.roster_at));
END
$$;

-- One opaque invalidation per case transaction, including non-API work.
CREATE FUNCTION agent_roster_event() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE c uuid; r uuid;
BEGIN
    IF TG_TABLE_NAME='agent_workers' THEN r := NEW.id;
    ELSE r := NEW.run_id; END IF;
    SELECT h.case_id INTO STRICT c FROM agent_epochs h JOIN agent_workers w ON w.epoch_id=h.id WHERE w.id=r;
    IF NOT coalesce((SELECT xmin=pg_current_xact_id()::xid AND type='agent.run'
        FROM case_events WHERE case_id=c ORDER BY id DESC LIMIT 1),false) THEN
        INSERT INTO case_events(case_id,at,type,payload)
            VALUES(c,clock_timestamp(),'agent.run',jsonb_build_object('run_id',r));
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER agent_roster_change AFTER INSERT OR UPDATE ON agent_workers
    FOR EACH ROW EXECUTE FUNCTION agent_roster_event();
CREATE TRIGGER agent_roster_step AFTER INSERT ON agent_tree_results
    FOR EACH ROW EXECUTE FUNCTION agent_roster_event();
CREATE TRIGGER agent_roster_usage AFTER INSERT OR UPDATE ON agent_permits
    FOR EACH ROW EXECUTE FUNCTION agent_roster_event();

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND (proname LIKE 'agent\_roster\_%' OR proname='agent_tree_spawn')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION agent_tree_spawn(jsonb,jsonb) TO fartex_agents;
GRANT EXECUTE ON FUNCTION agent_roster_access(uuid,uuid),
    agent_roster_page(uuid,uuid,uuid,timestamptz,uuid,integer),
    agent_roster_stop(uuid,uuid,uuid),agent_roster_redirect(uuid,uuid,uuid,jsonb) TO fartex_api;
