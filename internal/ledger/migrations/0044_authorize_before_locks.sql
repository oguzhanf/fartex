-- Reject unbound calls without joining the case or tree lock queue.
-- Preserve the locked checks from 0018 and 0039 to catch concurrent revocation.
CREATE OR REPLACE FUNCTION reach_current(p_scope jsonb, p_requester uuid, p_approver uuid,
    p_run uuid, p_worker text, p_generation int) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    c uuid := (p_scope->>'case_id')::uuid;
    target text := p_scope->'target'->>'id';
    profile text := p_scope->'target'->>'profile_id';
    requested_operation text := p_scope->'target'->>'operation';
    case_status text;
    registry reach_cases%ROWTYPE;
    registered jsonb;
    staged reach_staged_imports%ROWTYPE;
    membership_target text := target;
    requester jsonb;
    approver jsonb;
BEGIN
    IF session_user = 'fartex_agents' OR p_run IS NOT NULL THEN
        PERFORM 1 FROM agent_runs r JOIN jobs j ON j.case_id = r.case_id
                AND j.kind = 'agents.investigate' AND j.payload->>'run_id' = r.id::text
            WHERE r.id = p_run AND r.case_id = c AND r.reach_requester_id = p_requester
                AND r.status = 'running' AND r.stop_requested_at IS NULL
                AND j.status = 'running' AND j.locked_by = p_worker AND j.attempts = p_generation
                AND j.locked_at > clock_timestamp() - interval '45 seconds';
        IF NOT FOUND OR p_approver IS NOT NULL THEN
            RAISE EXCEPTION 'active investigator lease required' USING ERRCODE = '42501';
        END IF;
    END IF;
    SELECT status INTO case_status FROM cases WHERE id = c FOR UPDATE;
    IF session_user = 'fartex_agents' OR p_run IS NOT NULL THEN
        PERFORM 1 FROM agent_runs r JOIN jobs j ON j.case_id = r.case_id
                AND j.kind = 'agents.investigate' AND j.payload->>'run_id' = r.id::text
            WHERE r.id = p_run AND r.case_id = c AND r.reach_requester_id = p_requester
                AND r.status = 'running' AND r.stop_requested_at IS NULL
                AND j.status = 'running' AND j.locked_by = p_worker AND j.attempts = p_generation
                AND j.locked_at > clock_timestamp() - interval '45 seconds'
            FOR SHARE OF r, j;
        IF NOT FOUND OR p_approver IS NOT NULL THEN
            RAISE EXCEPTION 'active investigator lease required' USING ERRCODE = '42501';
        END IF;
    END IF;

    SELECT * INTO registry FROM reach_cases WHERE case_id = c FOR SHARE;
    IF registry.tenant_id IS DISTINCT FROM (p_scope->>'tenant_id')
        OR registry.policy_revision IS DISTINCT FROM (p_scope->>'policy_revision')::bigint THEN
        RAISE EXCEPTION 'collection case authority mismatch' USING ERRCODE = '42501';
    END IF;

    IF profile='brokered:import-native-export' THEN
        IF session_user='fartex_agents' OR p_run IS NOT NULL THEN
            RAISE EXCEPTION 'operator required' USING ERRCODE='42501';
        END IF;
        SELECT * INTO staged FROM reach_staged_imports i
            WHERE i.case_id=c AND i.stage_id=target AND i.stager_id=p_requester
                AND i.expires_at>clock_timestamp() AND i.authority->'scope'=p_scope
            FOR SHARE;
        IF NOT FOUND OR reach_import_source(c,p_requester,staged.source_id,
            ARRAY(SELECT jsonb_array_elements_text(staged.receipt->'classes')),
            (staged.receipt->>'window_start')::timestamptz,(staged.receipt->>'window_end')::timestamptz,
            (staged.receipt->>'stage_size')::bigint) IS DISTINCT FROM staged.source_authority THEN
            RAISE EXCEPTION 'staging scope unavailable' USING ERRCODE='42501';
        END IF;
        registered := staged.authority;
        membership_target := staged.source_id;
    ELSE
        SELECT authority INTO registered FROM reach_targets
            WHERE case_id = c AND target_id = target AND profile_id = profile FOR SHARE;
    END IF;
    SELECT jsonb_build_object('id', actor_id, 'revision', revision,
            'can_request', can_request, 'can_approve', can_approve) INTO requester
        FROM reach_memberships
        WHERE case_id = c AND target_id = membership_target AND profile_id = profile AND actor_id = p_requester
            AND operation = requested_operation FOR SHARE;
    SELECT jsonb_build_object('id', actor_id, 'revision', revision,
            'can_request', can_request, 'can_approve', can_approve) INTO approver
        FROM reach_memberships
        WHERE case_id = c AND target_id = membership_target AND profile_id = profile AND actor_id = p_approver
            AND operation = requested_operation FOR SHARE;

    IF session_user = 'fartex_agents' AND (requester->>'can_request')::boolean IS DISTINCT FROM true THEN
        RAISE EXCEPTION 'current source delegation required' USING ERRCODE = '42501';
    END IF;

    RETURN jsonb_build_object('now', clock_timestamp(), 'case_open', COALESCE(case_status <> 'closed', false),
        'authority', registered, 'requester', requester, 'approver', approver,
        'authority_digest', encode(sha256(convert_to(registered::text, 'UTF8')), 'hex'));
END
$$;

CREATE OR REPLACE FUNCTION agent_roster_stop(c uuid,r uuid,a uuid) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE w agent_workers; current_status text;
BEGIN
    IF c IS NULL OR r IS NULL OR NOT EXISTS (SELECT FROM agent_roster_page(c,a,r,NULL,NULL,1)) THEN
        RAISE EXCEPTION 'stop denied' USING ERRCODE='42501';
    END IF;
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

CREATE OR REPLACE FUNCTION agent_roster_redirect(c uuid,r uuid,a uuid,req jsonb) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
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
    IF c IS NULL OR r IS NULL OR NOT EXISTS (SELECT FROM agent_roster_page(c,a,r,NULL,NULL,1)) THEN
        RAISE EXCEPTION 'redirect denied' USING ERRCODE='42501';
    END IF;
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

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('reach_current','agent_roster_stop','agent_roster_redirect')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
