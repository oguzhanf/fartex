-- Provisional offline accounting only. No login, route configuration, real
-- source grants or network capability. A fixture micro-unit prices one token.
DO $role$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='fartex_gateway') THEN
        BEGIN
            CREATE ROLE fartex_gateway NOLOGIN NOINHERIT;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
    IF EXISTS (SELECT FROM pg_roles r WHERE r.rolname='fartex_gateway' AND
        (r.rolcanlogin OR r.rolsuper OR r.rolinherit OR r.rolcreatedb OR r.rolcreaterole
        OR r.rolreplication OR r.rolbypassrls OR EXISTS (SELECT FROM pg_auth_members WHERE member=r.oid))) THEN
        RAISE EXCEPTION 'unsafe gateway role';
    END IF;
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO fartex_gateway',current_schema());
END
$role$;

CREATE TABLE agent_exercises (
    id uuid PRIMARY KEY,
    max_spend bigint NOT NULL CHECK (max_spend>0)
);
CREATE TABLE agent_epochs (
    id uuid PRIMARY KEY,
    case_id uuid NOT NULL UNIQUE REFERENCES cases(id),
    actor_id uuid NOT NULL REFERENCES operators(id),
    exercise_id uuid REFERENCES agent_exercises(id),
    deadline timestamptz NOT NULL,
    max_input bigint NOT NULL DEFAULT 150000 CHECK (max_input BETWEEN 1 AND 150000),
    max_output bigint NOT NULL DEFAULT 24000 CHECK (max_output BETWEEN 1 AND 24000),
    max_attempts bigint NOT NULL DEFAULT 128 CHECK (max_attempts BETWEEN 1 AND 128),
    max_spend bigint NOT NULL DEFAULT 174000 CHECK (max_spend BETWEEN 1 AND 174000),
    max_active int NOT NULL DEFAULT 2 CHECK (max_active BETWEEN 1 AND 2)
);
CREATE INDEX agent_exercise_epochs ON agent_epochs(exercise_id);

-- Only synthetic selectors. Scope snapshots retain the original grant even
-- when an administrator later revokes or narrows access.
CREATE TABLE agent_authorities (
    epoch_id uuid PRIMARY KEY REFERENCES agent_epochs(id),
    revoked boolean NOT NULL DEFAULT false,
    sources text[] NOT NULL DEFAULT '{fixture_source}',
    entities text[] NOT NULL DEFAULT '{fixture_entity}',
    tools text[] NOT NULL DEFAULT '{fixture_read}',
    authority_revision bigint NOT NULL DEFAULT 1,
    projection_revision bigint NOT NULL DEFAULT 1
);
CREATE TABLE agent_workers (
    id uuid PRIMARY KEY,
    epoch_id uuid NOT NULL REFERENCES agent_epochs(id),
    root_id uuid NOT NULL,
    parent_id uuid,
    slot text NOT NULL CHECK (slot ~ '^[a-z][a-z0-9_-]{0,39}$'),
    role text NOT NULL,
    generation bigint NOT NULL DEFAULT 1 CHECK (generation>0),
    deadline timestamptz NOT NULL,
    active boolean NOT NULL DEFAULT true,
    paused boolean NOT NULL DEFAULT false,
    scope jsonb NOT NULL,
    max_input bigint NOT NULL DEFAULT 100000 CHECK (max_input BETWEEN 1 AND 100000),
    max_output bigint NOT NULL DEFAULT 16000 CHECK (max_output BETWEEN 1 AND 16000),
    max_attempts bigint NOT NULL DEFAULT 64 CHECK (max_attempts BETWEEN 1 AND 64),
    max_spend bigint NOT NULL DEFAULT 116000 CHECK (max_spend BETWEEN 1 AND 116000),
    UNIQUE(epoch_id,id),
    FOREIGN KEY(epoch_id,root_id) REFERENCES agent_workers(epoch_id,id),
    UNIQUE(root_id,slot),
    CHECK (CASE WHEN parent_id IS NULL THEN id=root_id AND role='lead'
        ELSE id<>root_id AND parent_id=root_id AND role IN ('analysis','bulk_extraction')
        AND max_input<=20000 AND max_output<=4000 AND max_attempts<=16 AND max_spend<=24000 END)
);

-- Generations advance monotonically. Neither a restart nor a stop can restore
-- elapsed time, old authority or a replaced worker.
CREATE FUNCTION agent_guard_limits() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF NEW.deadline>OLD.deadline OR NEW.id<>OLD.id THEN
        RAISE EXCEPTION 'agent identity and time limits are frozen';
    END IF;
    IF TG_TABLE_NAME='agent_workers' THEN
        IF (NEW.epoch_id,NEW.root_id,NEW.parent_id,NEW.slot,NEW.role,NEW.scope)
            IS DISTINCT FROM (OLD.epoch_id,OLD.root_id,OLD.parent_id,OLD.slot,OLD.role,OLD.scope)
            OR NEW.generation<OLD.generation OR (NEW.active AND NOT OLD.active)
            OR (OLD.paused AND NOT NEW.paused) THEN
            RAISE EXCEPTION 'invalid agent transition';
        END IF;
    ELSIF (NEW.case_id,NEW.actor_id,NEW.exercise_id) IS DISTINCT FROM
          (OLD.case_id,OLD.actor_id,OLD.exercise_id) THEN
        RAISE EXCEPTION 'epoch binding is frozen';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER agent_worker_limits BEFORE UPDATE ON agent_workers
    FOR EACH ROW EXECUTE FUNCTION agent_guard_limits();
CREATE TRIGGER agent_epoch_limits BEFORE UPDATE ON agent_epochs
    FOR EACH ROW EXECUTE FUNCTION agent_guard_limits();

-- Keep original bounds alongside effective charges. No receipt can alter
-- attribution. The append-only journal shares each transition's transaction.
CREATE TABLE agent_permits (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id uuid NOT NULL REFERENCES agent_workers(id),
    generation bigint NOT NULL,
    route_id text NOT NULL CHECK (route_id='fixture'),
    provider text NOT NULL DEFAULT 'fixture' CHECK (provider='fixture'),
    model text NOT NULL DEFAULT 'fixture' CHECK (model='fixture'),
    turn_id uuid NOT NULL,
    attempt bigint NOT NULL CHECK (attempt>0),
    digest bytea NOT NULL CHECK (octet_length(digest)=32),
    deadline timestamptz NOT NULL,
    reserved_input bigint NOT NULL CHECK (reserved_input>0),
    reserved_output bigint NOT NULL CHECK (reserved_output>0),
    reserved_spend bigint NOT NULL CHECK (reserved_spend>=reserved_input+reserved_output),
    input_tokens bigint NOT NULL CHECK (input_tokens>=0),
    output_tokens bigint NOT NULL CHECK (output_tokens>=0),
    spend_micros bigint NOT NULL CHECK (spend_micros>=0),
    state text NOT NULL DEFAULT 'reserved' CHECK (state IN
        ('reserved','consumed','unknown','settled','expired','cancelled','anomaly')),
    UNIQUE(run_id,turn_id,attempt)
);
CREATE UNIQUE INDEX agent_pending_per_run ON agent_permits(run_id)
    WHERE state IN ('reserved','consumed','unknown');
CREATE TABLE agent_turn_audit (
    permit_id uuid NOT NULL REFERENCES agent_permits(id),
    action text NOT NULL,
    at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(permit_id,action)
);
CREATE TRIGGER agent_audit_immutable BEFORE UPDATE OR DELETE ON agent_turn_audit
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER agent_audit_no_truncate BEFORE TRUNCATE ON agent_turn_audit
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

-- Use Go's UTC timestamp spelling for exact equality of frozen JSON records.
CREATE FUNCTION agent_utc(timestamptz) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT (to_jsonb($1 AT TIME ZONE 'UTC') #>> '{}') || 'Z'
$$;

-- Upgrading does not switch any case. Only an explicit owner fixture switch
-- drains legacy work, without inferring a single grant from it.
CREATE FUNCTION agent_fixture_epoch(e uuid,c uuid,a uuid,x uuid,r uuid) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    at_time timestamptz;
    grant_row agent_authorities;
    stopped uuid;
BEGIN
    PERFORM FROM cases WHERE id=c AND status='open' FOR UPDATE;
    IF NOT FOUND OR NOT graph_visible(c,a,NULL) OR EXISTS (SELECT FROM reach_cases WHERE case_id=c)
        OR EXISTS (SELECT FROM agent_runs WHERE id=r) THEN
        RAISE EXCEPTION 'ordinary fixture case required';
    END IF;
    at_time := clock_timestamp();
    FOR stopped IN UPDATE agent_runs SET status='stopped',stop_reason='interrupted',
        message='Stopped for offline fixture admission.',finished_at=at_time
        WHERE case_id=c AND status IN ('queued','running') RETURNING id
    LOOP
        INSERT INTO audit_log(at,actor,action,object_type,object_id)
            VALUES(at_time,a::text,'agent.fixture_stop','agent_run',stopped::text);
        INSERT INTO case_events(case_id,at,type,payload) VALUES(c,at_time,'agent.run',
            jsonb_build_object('run_id',stopped,'status','stopped','stop_reason','interrupted'));
    END LOOP;
    INSERT INTO agent_epochs(id,case_id,actor_id,exercise_id,deadline)
        VALUES(e,c,a,x,at_time+interval '20 minutes');
    INSERT INTO agent_authorities(epoch_id) VALUES(e) RETURNING * INTO grant_row;
    INSERT INTO agent_workers(id,epoch_id,root_id,slot,role,deadline,scope)
        VALUES(r,e,r,'lead','lead',at_time+interval '10 minutes',jsonb_build_object(
            'TenantID','fixture','CaseID',c,'Sources',grant_row.sources,'Entities',grant_row.entities,
            'Tools',grant_row.tools,'AuthorityRevision',grant_row.authority_revision,
            'ProjectionRevision',grant_row.projection_revision,'Start',agent_utc(at_time-interval '1 hour'),
            'End',agent_utc(at_time),'ExpiresAt',agent_utc(at_time+interval '20 minutes'),
            'Purpose','fixture','Residency','local','Retention','offline'));
END
$$;

CREATE FUNCTION agent_legacy_fence() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    PERFORM FROM cases WHERE id=NEW.case_id FOR SHARE;
    IF EXISTS (SELECT FROM agent_epochs WHERE case_id=NEW.case_id)
        OR EXISTS (SELECT FROM agent_workers WHERE id=NEW.id) THEN
        RAISE EXCEPTION 'legacy run cannot enter an offline fixture';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER agent_legacy_insert BEFORE INSERT ON agent_runs
    FOR EACH ROW EXECUTE FUNCTION agent_legacy_fence();

-- Resolve immutable IDs before taking locks. All changes to the permit ledger
-- follow this order, including reconciliation after revocation or timeout.
CREATE FUNCTION agent_lock_tree(r uuid) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE e uuid; x uuid; root uuid;
BEGIN
    -- Each statement after lock acquisition must see the previous holder's
    -- committed reservations. A transaction snapshot could predate that lock.
    IF current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'agent accounting requires read committed';
    END IF;
    SELECT w.epoch_id,h.exercise_id,w.root_id INTO STRICT e,x,root
        FROM agent_workers w JOIN agent_epochs h ON h.id=w.epoch_id WHERE w.id=r;
    IF x IS NOT NULL THEN
        PERFORM FROM agent_exercises WHERE id=x FOR UPDATE;
    END IF;
    PERFORM FROM agent_epochs WHERE id=e FOR UPDATE;
    PERFORM FROM agent_workers WHERE id=root FOR UPDATE;
    IF r<>root THEN
        PERFORM FROM agent_workers WHERE id=r FOR UPDATE;
    END IF;
END
$$;

CREATE FUNCTION agent_lease(r uuid,g bigint) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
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
        OR auth.projection_revision<>(w.scope->>'ProjectionRevision')::bigint
        OR NOT (w.scope->'Sources' <@ to_jsonb(auth.sources)
            AND w.scope->'Entities' <@ to_jsonb(auth.entities)
            AND w.scope->'Tools' <@ to_jsonb(auth.tools)) THEN
        RAISE EXCEPTION 'agent authority denied' USING ERRCODE='42501';
    END IF;
    cutoff := least(w.deadline,root.deadline,h.deadline,(w.scope->>'ExpiresAt')::timestamptz);
    IF g IS DISTINCT FROM w.generation OR NOT w.active OR w.paused OR NOT root.active OR root.paused
        OR cutoff<=clock_timestamp() THEN
        RAISE EXCEPTION 'inactive agent lease';
    END IF;
    RETURN jsonb_build_object('Scope',w.scope,'Lease',jsonb_build_object(
        'RunID',r,'RootID',w.root_id,'ParentID',coalesce(w.parent_id::text,''),
        'EpochID',h.id,'ActorID',h.actor_id,'Role',w.role,'Generation',g,'Deadline',agent_utc(cutoff)));
END
$$;

CREATE FUNCTION agent_fixture_spawn(r uuid,g bigint,child uuid,step text) RETURNS uuid
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE h agent_epochs; lead agent_workers; existing uuid;
BEGIN
    PERFORM agent_lease(r,g);
    SELECT * INTO STRICT lead FROM agent_workers WHERE id=r AND parent_id IS NULL;
    SELECT * INTO STRICT h FROM agent_epochs WHERE id=lead.epoch_id;
    SELECT id INTO existing FROM agent_workers WHERE parent_id=r AND slot=step;
    IF existing=child THEN RETURN existing; END IF;
    IF (SELECT count(*) FROM agent_workers WHERE parent_id=r)>=2
        OR (SELECT count(*) FROM agent_workers WHERE epoch_id=h.id AND active)>=h.max_active
        OR EXISTS (SELECT FROM agent_runs WHERE id=child) THEN
        RAISE EXCEPTION 'agent fan-out denied';
    END IF;
    INSERT INTO agent_workers(id,epoch_id,root_id,parent_id,slot,role,deadline,scope,
        max_input,max_output,max_attempts,max_spend)
    VALUES(child,h.id,r,r,step,'analysis',least(lead.deadline,h.deadline,clock_timestamp()+interval '5 minutes'),
        lead.scope,20000,4000,16,24000);
    RETURN child;
END
$$;

CREATE FUNCTION agent_reserve_turn(req jsonb) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid := (req#>>'{Lease,RunID}')::uuid;
    g bigint := (req#>>'{Lease,Generation}')::bigint;
    turn uuid := (req->>'TurnID')::uuid;
    seq bigint := (req->>'Attempt')::bigint;
    ni bigint := (req->>'InputTokens')::bigint;
    no_tokens bigint := (req->>'OutputTokens')::bigint;
    cost bigint := (req->>'SpendMicros')::bigint;
    expires timestamptz := (req->>'Deadline')::timestamptz;
    binding jsonb;
    h agent_epochs;
    lead agent_workers;
    w agent_workers;
    p agent_permits;
    totals record;
BEGIN
    binding := agent_lease(r,g);
    IF req->'Lease' IS DISTINCT FROM binding->'Lease' OR req->'Scope' IS DISTINCT FROM binding->'Scope'
        OR req->>'RouteID' IS DISTINCT FROM 'fixture'
        OR (req->>'Digest') !~ '^[0-9a-f]{64}$' OR req->>'Digest'=repeat('0',64)
        OR (req->>'Deadline') !~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,9})?Z$'
        OR expires>(binding#>>'{Lease,Deadline}')::timestamptz OR expires<=clock_timestamp()
        OR seq<>(SELECT coalesce(max(attempt),0)+1 FROM agent_permits WHERE run_id=r AND turn_id=turn) THEN
        RAISE EXCEPTION 'invalid turn binding';
    END IF;
    SELECT * INTO STRICT w FROM agent_workers WHERE id=r;
    SELECT * INTO STRICT lead FROM agent_workers WHERE id=w.root_id;
    SELECT * INTO STRICT h FROM agent_epochs WHERE id=w.epoch_id;

    -- Reclaim only undispatched attempts. The exercise lock also covers
    -- expiration in other cases sharing the same spend ceiling.
    WITH expired AS (
        UPDATE agent_permits a SET state='expired' FROM agent_workers b JOIN agent_epochs e ON b.epoch_id=e.id
        WHERE a.run_id=b.id AND (e.id=h.id OR e.exercise_id=h.exercise_id)
            AND a.state='reserved' AND (a.deadline<=clock_timestamp() OR a.generation<>b.generation OR NOT b.active)
        RETURNING a.id
    ) INSERT INTO agent_turn_audit(permit_id,action) SELECT id,'expired' FROM expired;

    IF h.exercise_id IS NOT NULL AND
        (SELECT coalesce(sum(a.spend_micros),0) FROM agent_permits a JOIN agent_workers b ON a.run_id=b.id
            JOIN agent_epochs e ON e.id=b.epoch_id WHERE e.exercise_id=h.exercise_id
            AND a.state NOT IN ('expired','cancelled')) + cost >
        (SELECT max_spend FROM agent_exercises WHERE id=h.exercise_id) THEN
        RAISE EXCEPTION 'exercise spend exhausted';
    END IF;

    -- Check the same effective charges at each level, even if the lead is
    -- the requesting worker. No counter updates can get out of sync.
    FOR totals IN
        SELECT limits.*,coalesce(sum(a.input_tokens),0) used_in,coalesce(sum(a.output_tokens),0) used_out,
            coalesce(sum(a.spend_micros),0) used_cost,count(a.id) attempts,
            count(a.id) FILTER (WHERE a.state IN ('reserved','consumed','unknown')) pending,
            bool_or(a.state='unknown' OR (a.state='consumed' AND a.deadline<=clock_timestamp())) unresolved
        FROM (VALUES
            ('epoch',h.max_input,h.max_output,h.max_spend,h.max_attempts,h.max_active),
            ('tree',lead.max_input,lead.max_output,lead.max_spend,lead.max_attempts,2),
            ('run',w.max_input,w.max_output,w.max_spend,w.max_attempts,1)
        ) limits(level_name,cap_in,cap_out,cap_cost,cap_attempts,cap_pending)
        JOIN agent_workers b ON b.epoch_id=h.id AND
            CASE limits.level_name WHEN 'epoch' THEN true WHEN 'tree' THEN b.root_id=lead.id ELSE b.id=r END
        LEFT JOIN agent_permits a ON a.run_id=b.id AND a.state NOT IN ('expired','cancelled')
        GROUP BY 1,2,3,4,5,6
    LOOP
        IF totals.used_in+ni>totals.cap_in OR totals.used_out+no_tokens>totals.cap_out
            OR totals.used_cost+cost>totals.cap_cost OR totals.attempts>=totals.cap_attempts
            OR totals.pending>=totals.cap_pending OR totals.unresolved THEN
            RAISE EXCEPTION 'agent budget unavailable';
        END IF;
    END LOOP;
    INSERT INTO agent_permits(run_id,generation,route_id,turn_id,attempt,digest,deadline,
        reserved_input,reserved_output,reserved_spend,input_tokens,output_tokens,spend_micros)
        VALUES(r,g,'fixture',turn,seq,decode(req->>'Digest','hex'),expires,ni,no_tokens,cost,ni,no_tokens,cost)
        RETURNING * INTO p;
    INSERT INTO agent_turn_audit(permit_id,action) VALUES(p.id,'reserved');
    RETURN jsonb_build_object('ID',p.id,'RouteID',p.route_id,'Generation',p.generation,
        'InputTokens',ni,'OutputTokens',no_tokens,'SpendMicros',cost,'Deadline',agent_utc(expires));
END
$$;

CREATE FUNCTION agent_consume_turn(pid uuid,d bytea) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE p agent_permits;
BEGIN
    SELECT * INTO STRICT p FROM agent_permits WHERE id=pid;
    PERFORM agent_lease(p.run_id,p.generation);
    IF EXISTS (
        SELECT FROM agent_workers requester JOIN agent_workers sibling ON sibling.epoch_id=requester.epoch_id
        JOIN agent_permits other ON other.run_id=sibling.id
        WHERE requester.id=p.run_id AND (other.state='unknown'
            OR (other.state='consumed' AND other.deadline<=clock_timestamp()))
    ) THEN
        RAISE EXCEPTION 'agent usage unresolved';
    END IF;
    UPDATE agent_permits SET state='consumed'
        WHERE id=pid AND state='reserved' AND digest=d AND deadline>clock_timestamp();
    IF NOT FOUND THEN RAISE EXCEPTION 'invalid dispatch permit'; END IF;
    INSERT INTO agent_turn_audit(permit_id,action) VALUES(pid,'consumed');
END
$$;

CREATE FUNCTION agent_settle_turn(pid uuid,receipt jsonb) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    r uuid;
    p agent_permits;
    disposition text := receipt->>'Disposition';
    ni bigint := (receipt->>'InputTokens')::bigint;
    no_tokens bigint := (receipt->>'OutputTokens')::bigint;
    cost bigint := (receipt->>'SpendMicros')::bigint;
BEGIN
    SELECT run_id INTO STRICT r FROM agent_permits WHERE id=pid;
    PERFORM agent_lock_tree(r);
    SELECT * INTO STRICT p FROM agent_permits WHERE id=pid FOR UPDATE;
    IF coalesce(receipt->>'Provider','') NOT IN ('',p.provider)
        OR coalesce(receipt->>'Model','') NOT IN ('',p.model) THEN
        RAISE EXCEPTION 'receipt attribution mismatch';
    END IF;
    IF disposition='settled' AND p.state IN ('consumed','unknown') THEN
        -- Never let an understated price hide excess usage or roll back the
        -- pause. Saturate at the largest charge (above every fixture cap).
        IF ni>p.reserved_input OR no_tokens>p.reserved_output THEN
            cost := greatest(cost,least(ni::numeric+no_tokens,9223372036854775807)::bigint);
        ELSIF cost::numeric<ni::numeric+no_tokens THEN
            RAISE EXCEPTION 'fixture charge below usage';
        END IF;
        IF ni>p.reserved_input OR no_tokens>p.reserved_output OR cost>p.reserved_spend THEN
            disposition := 'anomaly';
            UPDATE agent_workers SET paused=true WHERE id=(SELECT root_id FROM agent_workers WHERE id=r);
        END IF;
        UPDATE agent_permits SET state=disposition,input_tokens=ni,output_tokens=no_tokens,spend_micros=cost
            WHERE id=pid;
    ELSIF (disposition='unknown' AND p.state='consumed')
        OR (disposition='cancelled' AND p.state='reserved') THEN
        UPDATE agent_permits SET state=disposition WHERE id=pid;
    ELSE
        RAISE EXCEPTION 'invalid receipt transition';
    END IF;
    INSERT INTO agent_turn_audit(permit_id,action) VALUES(pid,disposition);
    RETURN disposition='anomaly';
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace AND
        proname IN ('agent_fixture_epoch','agent_fixture_spawn','agent_utc','agent_guard_limits',
        'agent_lock_tree','agent_lease','agent_reserve_turn','agent_consume_turn','agent_settle_turn','agent_legacy_fence')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION agent_lease(uuid,bigint),agent_reserve_turn(jsonb),
    agent_consume_turn(uuid,bytea),agent_settle_turn(uuid,jsonb) TO fartex_gateway;
