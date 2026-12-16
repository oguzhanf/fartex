-- Task 4. No passwords or active profiles installed by migration.
-- Connection limits, login timeouts and one outstanding lease per tenant
-- are provisional, awaiting owner. Login settings are defense in depth,
-- never the mechanism that fences work after stop.
DO $roles$
DECLARE r text;
BEGIN
    FOREACH r IN ARRAY ARRAY['fartex_executor','fartex_containment_observer'] LOOP
        IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname=r) THEN
            BEGIN
                EXECUTE format('CREATE ROLE %I LOGIN NOINHERIT CONNECTION LIMIT 16',r);
            EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
            END;
        END IF;
        IF NOT EXISTS (SELECT FROM pg_roles p WHERE p.rolname=r AND p.rolcanlogin
            AND NOT (p.rolsuper OR p.rolinherit OR p.rolcreatedb OR p.rolcreaterole OR p.rolreplication OR p.rolbypassrls)
            AND NOT EXISTS (SELECT FROM pg_auth_members WHERE member=p.oid OR roleid=p.oid)) THEN
            RAISE EXCEPTION 'unsafe containment role';
        END IF;
        EXECUTE format('ALTER ROLE %I CONNECTION LIMIT 16',r);
        EXECUTE format('ALTER ROLE %I SET lock_timeout TO %L',r,'300ms');
        EXECUTE format('ALTER ROLE %I SET statement_timeout TO %L',r,'2s');
        EXECUTE format('ALTER ROLE %I SET idle_in_transaction_session_timeout TO %L',r,'3s');
        EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I',current_database(),r);
        EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I',current_schema(),r);
    END LOOP;
END
$roles$;

-- Role assignments, review validity, five-minute reauthentication and
-- observation freshness, the five-minute rearm proposal window bounded by
-- reauthentication, and 30s leases are provisional, awaiting owner.
-- D3's five-minute preview cap is adopted.
CREATE TABLE containment_stop_state (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    active boolean NOT NULL DEFAULT true,
    stop_event_id uuid, stopped_by uuid, stopped_at timestamptz,
    cleanup_pending boolean NOT NULL DEFAULT false,
    audit_pending boolean NOT NULL DEFAULT false,
    generation bigint NOT NULL DEFAULT 1 CHECK (generation>0),
    incarnation text NOT NULL DEFAULT credential_broker_incarnation()
);
INSERT INTO containment_stop_state DEFAULT VALUES;
CREATE TABLE containment_stop_operators (
    operator_id uuid PRIMARY KEY REFERENCES operators, human_id uuid NOT NULL UNIQUE,
    can_stop boolean NOT NULL DEFAULT false, can_rearm boolean NOT NULL DEFAULT false,
    owner_delegate boolean NOT NULL DEFAULT false, expires_at timestamptz NOT NULL,
    incarnation text NOT NULL DEFAULT credential_broker_incarnation()
);
CREATE TABLE containment_reviews (
    generation bigint PRIMARY KEY CHECK (generation>0),
    incarnation text NOT NULL DEFAULT credential_broker_incarnation(),
    protection_current boolean NOT NULL, uncertain_reviewed boolean NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE TABLE containment_rearms (
    id uuid PRIMARY KEY, generation bigint NOT NULL REFERENCES containment_reviews,
    operator_id uuid NOT NULL REFERENCES operators, human_id uuid NOT NULL,
    session_id uuid NOT NULL, incarnation text NOT NULL, expires_at timestamptz NOT NULL
);
CREATE TABLE containment_stop_events (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(), at timestamptz NOT NULL,
    actor_id uuid NOT NULL REFERENCES operators, generation bigint NOT NULL,
    phase text NOT NULL CHECK (phase IN ('stop','propose_rearm','rearm')),
    proposal_id uuid REFERENCES containment_rearms, incarnation text NOT NULL
);
-- Empty, incarnation-scoped trust input. Restored receipts cannot qualify.
CREATE TABLE containment_admission_profiles (
    receipt jsonb PRIMARY KEY, incarnation text NOT NULL DEFAULT credential_broker_incarnation()
);
ALTER TABLE containment_decisions ADD COLUMN session_id uuid, ADD COLUMN authority jsonb;
ALTER TABLE containment_jobs
    ADD COLUMN worker_id text, ADD COLUMN lease_generation integer NOT NULL DEFAULT 0 CHECK (lease_generation>=0),
    ADD COLUMN lease_until timestamptz, ADD COLUMN epoch bigint, ADD COLUMN invite_until timestamptz,
    ADD COLUMN target_digest jsonb, ADD COLUMN effect_digest jsonb;
CREATE INDEX containment_claim_queue ON containment_jobs(tenant_id,lease_until) WHERE status='queued';
CREATE UNIQUE INDEX containment_one_active_tenant ON containment_jobs(tenant_id) WHERE status='admitted';
CREATE TABLE containment_admissions (
    job_id uuid PRIMARY KEY REFERENCES containment_jobs, operation_id text NOT NULL UNIQUE REFERENCES containment_grants(operation_id),
    tenant_id text NOT NULL, case_id uuid NOT NULL REFERENCES reach_cases, target_id text NOT NULL,
    direction text NOT NULL CHECK (direction IN ('apply','recover')),
    admitted_at timestamptz NOT NULL, epoch bigint NOT NULL CHECK (epoch>0),
    deadline timestamptz NOT NULL CHECK (deadline>admitted_at),
    execution jsonb NOT NULL, target_digest jsonb NOT NULL, effect_digest jsonb NOT NULL
);
CREATE INDEX containment_recent ON containment_admissions(tenant_id,direction,admitted_at);
CREATE TRIGGER containment_admissions_immutable BEFORE UPDATE OR DELETE ON containment_admissions
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER containment_rearms_immutable BEFORE UPDATE OR DELETE ON containment_rearms
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER containment_stop_events_immutable BEFORE UPDATE OR DELETE ON containment_stop_events
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
REVOKE ALL ON containment_stop_state, containment_stop_operators, containment_reviews, containment_rearms,
    containment_stop_events, containment_admission_profiles, containment_admissions FROM PUBLIC;

-- API can append unrelated case audit directly. Accept stop receipts only
-- from the trigger and only for this transaction's newly inserted event.
DO $audit$
DECLARE original text := pg_get_functiondef('audit_append(timestamptz,text,text,text,text,jsonb)'::regprocedure);
    needle constant text := $old$WHEN 'fartex_api' THEN$old$;
    replacement constant text := $new$WHEN 'fartex_executor' THEN
            p_type='containment_job' AND p_action IN ('containment.claimed','containment.invited',
                'containment.admitted','containment.drift','containment.denied','containment.budget_denied')
        WHEN 'fartex_api' THEN
            (pg_trigger_depth()>0 AND p_type='containment_stop' AND EXISTS (
                SELECT FROM containment_stop_events e WHERE e.id::text=p_id AND e.actor_id::text=p_actor
                AND p_action='containment.'||e.phase AND e.xmin=pg_current_xact_id()::xid)) OR$new$;
BEGIN
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected audit function'; END IF;
    EXECUTE replace(original,needle,replacement);
END
$audit$;

CREATE FUNCTION containment_stop_audit() RETURNS trigger LANGUAGE plpgsql SET lock_timeout='75ms' AS $$
DECLARE pending record; postpone boolean:=false;
BEGIN
    IF NEW.phase='stop' THEN
        -- The deployment fence and receipt are already written. Never queue
        -- behind a stalled tenant, decision or lease. The short cleanup wait
        -- is provisional, awaiting owner. Rearm must finish any deferred work.
        BEGIN
            PERFORM FROM containment_control ORDER BY tenant_id FOR UPDATE NOWAIT;
            PERFORM FROM containment_requests WHERE status IN ('proposed','awaiting_approval','approved')
                ORDER BY id FOR UPDATE NOWAIT;
            PERFORM FROM containment_jobs WHERE status='queued' ORDER BY job_id FOR UPDATE NOWAIT;
        EXCEPTION WHEN lock_not_available THEN
            postpone:=true;
            UPDATE containment_stop_state SET cleanup_pending=true;
        END;
    END IF;
    IF NEW.phase IN ('stop','rearm') AND NOT postpone THEN
        -- Retire both halves before advancing tenant generations. Otherwise
        -- 0047's withdrawal trigger can make the stop depend on audit_append.
        FOR pending IN UPDATE containment_requests r SET status='cancelled'
            WHERE r.status IN ('proposed','awaiting_approval') OR (r.status='approved' AND EXISTS (
                SELECT FROM containment_grants g JOIN containment_jobs j USING(job_id)
                WHERE g.request_id=r.id AND j.status='queued')) RETURNING r.id,r.case_id
        LOOP
            UPDATE containment_jobs j SET status='cancelled' FROM containment_grants g
                WHERE g.request_id=pending.id AND g.job_id=j.job_id AND j.status='queued';
            BEGIN
                PERFORM audit_append(clock_timestamp(),'system','containment.withdrawn','containment_request',
                    pending.id::text,jsonb_build_object('case_id',pending.case_id,'source','containment_stop_state'));
            EXCEPTION WHEN OTHERS THEN
                IF NEW.phase<>'stop' THEN RAISE; END IF;
                UPDATE containment_stop_state SET audit_pending=true;
            END;
        END LOOP;
        UPDATE containment_control k SET generation=k.generation+CASE WHEN s.cleanup_pending THEN 2 ELSE 1 END
            FROM containment_stop_state s;
        UPDATE containment_stop_state SET cleanup_pending=false;
    END IF;
    -- Keep the immutable event and sticky reconciliation marker even if
    -- the general audit stream is unavailable. Rearm remains fail-closed.
    BEGIN
        PERFORM audit_append(NEW.at,NEW.actor_id::text,'containment.'||NEW.phase,'containment_stop',NEW.id::text,
            jsonb_build_object('generation',NEW.generation,'proposal_id',NEW.proposal_id));
    EXCEPTION WHEN OTHERS THEN
        IF NEW.phase<>'stop' THEN RAISE; END IF;
        UPDATE containment_stop_state SET audit_pending=true;
    END;
    RETURN NEW;
END
$$;
CREATE TRIGGER containment_stop_receipt AFTER INSERT ON containment_stop_events
    FOR EACH ROW EXECUTE FUNCTION containment_stop_audit();

-- The deployment switch preserves an independent tenant disarm. Both
-- transitions advance every tenant fence, invalidating old scopes and grants.
CREATE FUNCTION containment_stop(actor uuid, token bytea, reauth timestamptz, expected bigint, phase text, proposal text)
RETURNS TABLE(active boolean,generation bigint,proposal_id text)
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE live text:=credential_broker_incarnation(); prior containment_rearms%ROWTYPE;
    person record; review containment_reviews%ROWTYPE; p uuid; stamp timestamptz; receipt uuid:=gen_random_uuid();
BEGIN
    IF coalesce(nullif(current_setting('role'),'none'),session_user)<>'fartex_api'
        OR current_setting('transaction_isolation')<>'read committed'
        OR (phase IN ('stop','propose_rearm','rearm') AND
            (phase='rearm')=(coalesce(proposal,'')<>'')) IS NOT TRUE THEN
        RAISE EXCEPTION 'invalid stop decision' USING ERRCODE='42501';
    END IF;
    SELECT s.active,s.generation INTO STRICT active,generation FROM containment_stop_state s
        WHERE s.generation=expected AND s.incarnation=live AND s.active=(phase<>'stop') FOR NO KEY UPDATE;
    IF phase<>'stop' THEN
        PERFORM FROM containment_control ORDER BY tenant_id FOR UPDATE;
    END IF;
    IF phase='rearm' THEN
        SELECT * INTO STRICT prior FROM containment_rearms r WHERE r.id::text=proposal
            AND r.generation=expected AND r.incarnation=live AND r.operator_id<>actor;
        p:=prior.id;
    END IF;
    PERFORM FROM operators WHERE id IN (actor,prior.operator_id) ORDER BY id FOR SHARE;
    SELECT d.human_id,d.owner_delegate,d.expires_at,s.id sid,s.created_at,s.expires_at session_until,
           lower(btrim(o.name,E' \t\n\r\f\013')) display_name
        INTO STRICT person FROM containment_stop_operators d JOIN operators o ON o.id=d.operator_id
        JOIN sessions s ON s.operator_id=o.id
        WHERE o.id=actor AND o.disabled_at IS NULL AND d.incarnation=live
          AND s.token_hash=token AND s.revoked_at IS NULL AND s.created_at=reauth
          AND CASE WHEN phase='stop' THEN d.can_stop ELSE d.can_rearm END
        FOR SHARE OF d,s;
    IF phase<>'stop' THEN
        SELECT * INTO STRICT review FROM containment_reviews v WHERE v.generation=expected
            AND v.incarnation=live AND v.protection_current AND v.uncertain_reviewed FOR SHARE;
        IF EXISTS (SELECT FROM containment_jobs WHERE status='admitted') THEN
            RAISE EXCEPTION 'reconciliation required' USING ERRCODE='42501';
        END IF;
    END IF;
    IF phase='rearm' THEN
        PERFORM FROM containment_stop_operators d JOIN operators o ON o.id=d.operator_id
            JOIN sessions s ON s.operator_id=o.id
            WHERE o.id=prior.operator_id AND d.human_id=prior.human_id AND d.human_id<>person.human_id
              AND lower(btrim(o.name,E' \t\n\r\f\013')) NOT IN ('','operator',person.display_name)
              AND s.id=prior.session_id AND s.revoked_at IS NULL AND o.disabled_at IS NULL
              AND d.can_rearm AND (person.owner_delegate OR d.owner_delegate) AND d.incarnation=live
              AND least(d.expires_at,s.expires_at,s.created_at+interval '5 minutes')>clock_timestamp()
            FOR SHARE OF d,s;
        IF NOT FOUND THEN RAISE EXCEPTION 'distinct rearm operators required' USING ERRCODE='42501'; END IF;
    END IF;
    stamp:=clock_timestamp();
    IF person.display_name IN ('','operator') OR person.created_at>stamp
        OR least(person.expires_at,person.session_until)<=stamp
        OR (phase<>'stop' AND (person.created_at+interval '5 minutes'<=stamp OR review.expires_at<=stamp))
        OR (phase='rearm' AND prior.expires_at<=stamp) THEN
        RAISE EXCEPTION 'stop authority unavailable' USING ERRCODE='42501';
    END IF;
    proposal_id:='';
    IF phase='propose_rearm' THEN
        p:=gen_random_uuid();
        INSERT INTO containment_rearms VALUES (p,expected,actor,person.human_id,person.sid,live,
            least(person.expires_at,person.session_until,person.created_at+interval '5 minutes',review.expires_at));
        proposal_id:=p::text;
    ELSE
        active:=phase='stop';
        generation:=expected+1;
        UPDATE containment_stop_state SET active=(phase='stop'),generation=expected+1;
        IF active THEN
            UPDATE containment_stop_state SET stop_event_id=receipt,stopped_by=actor,stopped_at=stamp;
        END IF;
    END IF;
    INSERT INTO containment_stop_events(id,at,actor_id,generation,phase,proposal_id,incarnation)
        VALUES(receipt,stamp,actor,generation,phase,p,live);
    RETURN NEXT;
END
$$;

-- V4. Keep 0047's scoped reconciliation for ordinary startup. Explicit
-- restore must not rely on any incarnation supplied by the archive.
ALTER FUNCTION cancel_restored_approvals() RENAME TO cancel_restored_decisions;
CREATE FUNCTION cancel_restored_approvals() RETURNS bigint LANGUAGE plpgsql AS $$
DECLARE live text:=credential_broker_incarnation(); n bigint; q record;
BEGIN
    INSERT INTO containment_stop_state AS s (singleton,active,incarnation) VALUES (true,true,live)
        ON CONFLICT (singleton) DO UPDATE SET active=true,generation=s.generation+1,incarnation=live,
            cleanup_pending=false;
    PERFORM FROM containment_control ORDER BY tenant_id FOR UPDATE;
    n:=cancel_restored_reach();
    FOR q IN UPDATE containment_requests SET status='cancelled'
        WHERE status IN ('proposed','awaiting_approval','approved') RETURNING id,case_id
    LOOP
        PERFORM audit_append(clock_timestamp(),'system','containment.cancelled_after_restore','containment_request',
            q.id::text,jsonb_build_object('case_id',q.case_id));
        n:=n+1;
    END LOOP;
    UPDATE containment_jobs SET status='cancelled' WHERE status='queued';
    UPDATE containment_control SET armed=false,generation=generation+1,incarnation=live;

    -- Preserve the stop event -> proposal -> review chain. Empty incarnation
    -- cannot match a database. Only the migration owner can alter this trigger,
    -- and the table lock and trigger changes are transactional.
    UPDATE containment_stop_operators SET incarnation='';
    UPDATE containment_reviews SET incarnation='';
    ALTER TABLE containment_rearms DISABLE TRIGGER containment_rearms_immutable;
    UPDATE containment_rearms SET incarnation='';
    ALTER TABLE containment_rearms ENABLE TRIGGER containment_rearms_immutable;
    UPDATE containment_admission_profiles SET incarnation='';
    RETURN n;
END
$$;

-- A claim is a short lease only. Use a fresh snapshot after locking each tenant.
CREATE FUNCTION containment_claim(worker text) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE live text:=credential_broker_incarnation(); tenant record; selected record; result jsonb; stamp timestamptz;
BEGIN
    IF coalesce(nullif(current_setting('role'),'none'),session_user)<>'fartex_executor'
        OR current_setting('transaction_isolation')<>'read committed'
        OR (worker ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$') IS NOT TRUE THEN
        RAISE EXCEPTION 'executor required' USING ERRCODE='42501';
    END IF;
    PERFORM FROM containment_stop_state WHERE NOT active AND incarnation=live;
    IF NOT FOUND THEN RETURN NULL; END IF;
    -- Rank tenants by the best eligible queued work. Recheck each queue
    -- under its own lock so recoveries also take priority within a tenant.
    FOR tenant IN SELECT k.tenant_id,k.generation FROM containment_control k
        JOIN containment_jobs j USING(tenant_id) JOIN containment_grants g USING(job_id)
        JOIN containment_requests q ON q.id=g.request_id
        JOIN containment_decisions d ON d.request_id=q.id AND d.kind='approve'
        WHERE k.armed AND k.incarnation=live AND j.status='queued' AND q.status='approved'
          AND d.authority IS NOT NULL AND d.session_id IS NOT NULL
          AND q.incarnation=live AND q.stop_generation=k.generation AND g.expires_at>clock_timestamp()
          AND g.binding->>'Incarnation'=live AND g.binding->'StopGeneration'=to_jsonb(k.generation)
          AND NOT EXISTS (SELECT FROM containment_admissions a WHERE a.job_id=j.job_id)
        GROUP BY k.tenant_id,k.generation
        ORDER BY bool_or(q.proposal#>>'{definition,direction}'='recover') DESC NULLS LAST,k.tenant_id
    LOOP
      -- A normal CONTINUE would retain all locks until transaction end.
      -- Roll back this candidate's subtransaction on every skipped path.
      BEGIN
        PERFORM FROM containment_control k WHERE k.tenant_id=tenant.tenant_id AND k.armed
            AND k.incarnation=live AND k.generation=tenant.generation FOR UPDATE SKIP LOCKED;
        IF NOT FOUND THEN RAISE SQLSTATE 'P6001'; END IF;
        IF EXISTS (SELECT FROM containment_jobs j WHERE j.tenant_id=tenant.tenant_id AND
            (j.status='admitted' OR (j.status='queued' AND j.lease_until>clock_timestamp()))) THEN RAISE SQLSTATE 'P6001'; END IF;
        SELECT j.job_id,j.lease_generation,g.expires_at,g.operation_id,q.case_id,q.id INTO selected
            FROM containment_jobs j JOIN containment_grants g USING(job_id)
            JOIN containment_requests q ON q.id=g.request_id
            JOIN containment_decisions d ON d.request_id=q.id AND d.kind='approve'
            WHERE j.tenant_id=tenant.tenant_id AND j.status='queued' AND q.status='approved'
              AND d.authority IS NOT NULL AND d.session_id IS NOT NULL
              AND q.incarnation=live AND q.stop_generation=tenant.generation AND g.expires_at>clock_timestamp()
              AND g.binding->>'Incarnation'=live AND g.binding->'StopGeneration'=to_jsonb(tenant.generation)
              AND NOT EXISTS (SELECT FROM containment_admissions a WHERE a.job_id=j.job_id)
            ORDER BY (q.proposal#>>'{definition,direction}'='recover') DESC NULLS LAST,g.expires_at,j.job_id LIMIT 1;
        IF NOT FOUND THEN RAISE SQLSTATE 'P6001'; END IF;
        -- Never hold the job lock while waiting for an authority that
        -- kit_disable_operator locks before it cancels queued work.
        PERFORM FROM operators o JOIN containment_members m ON m.operator_id=o.id
            WHERE m.case_id=selected.case_id ORDER BY o.id FOR SHARE OF o;
        PERFORM FROM cases WHERE id=selected.case_id AND status<>'closed' FOR UPDATE;
        IF NOT FOUND THEN RAISE SQLSTATE 'P6001'; END IF;
        PERFORM FROM containment_requests WHERE id=selected.id AND status='approved' FOR UPDATE;
        IF NOT FOUND THEN RAISE SQLSTATE 'P6001'; END IF;
        stamp:=clock_timestamp();
        IF selected.expires_at<=stamp OR NOT EXISTS (
            SELECT FROM containment_stop_state WHERE NOT active AND incarnation=live) THEN RAISE SQLSTATE 'P6001'; END IF;
        UPDATE containment_jobs SET worker_id=worker,lease_generation=selected.lease_generation+1,
            lease_until=least(stamp+interval '30 seconds',selected.expires_at),
            epoch=NULL,invite_until=NULL,target_digest=NULL,effect_digest=NULL
            WHERE job_id=selected.job_id AND status='queued' AND lease_generation=selected.lease_generation;
        IF NOT FOUND THEN RAISE SQLSTATE 'P6001'; END IF;
        result:=jsonb_build_object('OperationID',selected.operation_id,'JobID',selected.job_id,
            'WorkerID',worker,'LeaseGeneration',selected.lease_generation+1,'Incarnation',live,'StopGeneration',tenant.generation);
        PERFORM audit_append(stamp,worker,'containment.claimed','containment_job',selected.job_id::text,result);
        RETURN result;
      EXCEPTION WHEN SQLSTATE 'P6001' THEN CONTINUE;
      END;
    END LOOP;
    RETURN NULL;
END
$$;

-- A participant must still hold the exact delegation through the signed
-- deadline. Its grantor and the original authenticated session are live.
CREATE FUNCTION containment_participant(request uuid, capability text) RETURNS jsonb LANGUAGE sql AS $$
    SELECT jsonb_build_object(
        'Actor',jsonb_build_object('OperatorID',o.id,'ReauthenticatedAt',agent_utc(s.created_at)),
        'TenantID',j.tenant_id,'CaseID',q.case_id,'Class',d.class,'Permission',d.permission,
        'Definition',d.definition,'Revision',d.revision,'Member',true,'NamedHuman',true,'IndependentGrant',true,
        'ExpiresAt',agent_utc(least(m.expires_at,d.expires_at,gm.expires_at,s.expires_at)))
    FROM containment_requests q JOIN containment_decisions a ON a.request_id=q.id AND a.kind='approve'
    JOIN containment_grants g ON g.request_id=q.id JOIN containment_jobs j USING(job_id)
    JOIN containment_delegations d ON d.case_id=q.case_id AND d.target_id=j.target_id
        AND d.definition=q.proposal->'definition' AND d.permission=capability
    JOIN operators o ON o.id=d.operator_id JOIN operators admin ON admin.id=d.granted_by
    JOIN containment_members m ON m.case_id=q.case_id AND m.operator_id=o.id
    JOIN containment_members gm ON gm.case_id=q.case_id AND gm.operator_id=admin.id
    JOIN sessions s ON s.operator_id=o.id
    WHERE q.id=request AND d.class=a.authority#>>'{Target,class}'
      AND CASE capability
        WHEN 'request' THEN o.id=q.requester_id AND s.id=q.session_id AND d.revision=q.requester_revision
              AND g.binding->'RequesterDelegationRevision'=to_jsonb(d.revision)
        WHEN 'approve' THEN o.id=a.actor_id AND s.id=a.session_id AND g.binding#>>'{Approver,OperatorID}'=o.id::text
              AND (g.binding#>>'{Approver,ReauthenticatedAt}')::timestamptz=s.created_at
              AND g.binding->'ApproverDelegationRevision'=to_jsonb(d.revision)
        WHEN 'clear' THEN o.id::text=q.preview#>>'{Input,Clearance,OwnerID}' AND d.revision=q.owner_revision
              AND g.binding->'OwnerDelegationRevision'=to_jsonb(d.revision)
              AND s.id=(SELECT l.session_id FROM containment_clearances l
                  WHERE l.case_id=q.case_id AND l.operation_id=q.proposal->>'parent_operation_id')
      END
      AND m.named_human AND gm.named_human AND gm.administrator AND gm.human_id<>m.human_id
      AND o.disabled_at IS NULL AND admin.disabled_at IS NULL AND s.revoked_at IS NULL
      AND s.created_at<=clock_timestamp() AND s.created_at+interval '5 minutes'>clock_timestamp()
      AND least(m.expires_at,d.expires_at,gm.expires_at,s.expires_at)>=g.expires_at
      AND lower(btrim(o.name,E' \t\n\r\f\013')) NOT IN ('','operator',lower(btrim(admin.name,E' \t\n\r\f\013')))
      AND lower(btrim(admin.name,E' \t\n\r\f\013')) NOT IN ('','operator')
      AND NOT EXISTS (SELECT FROM containment_members peer JOIN operators po ON po.id=peer.operator_id
          WHERE peer.case_id=q.case_id AND po.id NOT IN (o.id,admin.id)
            AND lower(btrim(po.name,E' \t\n\r\f\013')) IN
                (lower(btrim(o.name,E' \t\n\r\f\013')),lower(btrim(admin.name,E' \t\n\r\f\013'))))
    FOR SHARE OF d,m,s,gm NOWAIT
$$;

-- BuildPreview canonicalizes unused collections to nil. Match Go's
-- slices.Equal for those fields, retaining the order of every nonempty
-- list. Time and evidence may advance and are checked separately.
CREATE FUNCTION containment_precondition(observation jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT jsonb_object_agg(key,CASE WHEN key IN ('ExceptionIDs','ReplicaIDs','RelyingServiceIDs')
        AND value='[]'::jsonb THEN 'null'::jsonb ELSE value END)
    FROM jsonb_each(observation) WHERE key NOT IN ('ObservedAt','EvidenceIDs')
$$;

-- Read only the routing tuple before taking locks. The same function runs
-- again inside SQL admission, even when a caller bypasses the Go checks.
CREATE FUNCTION containment_facts(e jsonb)
RETURNS TABLE(binding jsonb,verification_key bytea,policy jsonb,digest bytea)
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE live text:=credential_broker_incarnation(); route record; q containment_requests%ROWTYPE;
    k containment_control%ROWTYPE; j containment_jobs%ROWTYPE; g containment_grants%ROWTYPE;
    a containment_decisions%ROWTYPE; i containment_inventory%ROWTYPE; t containment_targets%ROWTYPE;
    v jsonb; stamp timestamptz; requester jsonb; approver jsonb; owner_fact jsonb; parent jsonb; clearance jsonb;
BEGIN
    IF coalesce(nullif(current_setting('role'),'none'),session_user)<>'fartex_executor'
        OR current_setting('transaction_isolation')<>'read committed' THEN
        RAISE EXCEPTION 'executor required' USING ERRCODE='42501';
    END IF;
    SELECT job.tenant_id,r.id,r.case_id INTO route FROM containment_jobs job
        JOIN containment_grants grant_row USING(job_id) JOIN containment_requests r ON r.id=grant_row.request_id
        WHERE job.job_id=(e->>'JobID')::uuid AND job.status='queued' AND job.worker_id=e->>'WorkerID'
          AND job.lease_generation=(e->>'LeaseGeneration')::integer AND grant_row.operation_id=e->>'OperationID';
    IF NOT FOUND THEN RETURN; END IF;
    PERFORM FROM containment_stop_state WHERE NOT active AND incarnation=live;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT * INTO k FROM containment_control WHERE tenant_id=route.tenant_id AND armed AND incarnation=live FOR UPDATE;
    IF NOT FOUND THEN RETURN; END IF;
    -- kit_disable_operator locks the operator before case and request. Lock
    -- the same way and in UUID order, including all grantors and peers.
    PERFORM FROM operators o JOIN containment_members m ON m.operator_id=o.id
        WHERE m.case_id=route.case_id ORDER BY o.id FOR SHARE OF o;
    PERFORM FROM cases WHERE id=route.case_id AND status<>'closed' FOR UPDATE;
    IF NOT FOUND THEN RETURN; END IF;
    PERFORM FROM reach_cases WHERE case_id=route.case_id AND tenant_id=k.tenant_id FOR SHARE;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT * INTO q FROM containment_requests WHERE id=route.id AND case_id=route.case_id
        AND status='approved' AND incarnation=live AND stop_generation=k.generation FOR UPDATE;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT * INTO g FROM containment_grants WHERE request_id=q.id;
    SELECT * INTO a FROM containment_decisions WHERE request_id=q.id AND kind='approve';
    SELECT * INTO j FROM containment_jobs WHERE job_id=g.job_id AND status='queued' AND tenant_id=k.tenant_id FOR UPDATE;
    IF NOT FOUND OR j.worker_id IS NULL OR e IS DISTINCT FROM jsonb_build_object(
        'JobID',j.job_id,'OperationID',g.operation_id,'WorkerID',j.worker_id,'LeaseGeneration',j.lease_generation,
        'Incarnation',live,'StopGeneration',k.generation) THEN RETURN; END IF;
    SELECT * INTO t FROM containment_targets WHERE case_id=q.case_id AND target_id=j.target_id
        AND definition=q.proposal->'definition' FOR SHARE;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT * INTO i FROM containment_inventory WHERE case_id=q.case_id AND id=t.receipt_id FOR SHARE;
    IF NOT FOUND THEN RETURN; END IF;
    -- Anchor the complete signed binding, key and registry to the immutable
    -- decision. Go verifies the Ed25519 signature with this same public key.
    v:=q.preview->'Input';
    IF (a.authority-'TargetDigest'-'EffectDigest'=jsonb_build_object('Key',encode(k.verification_key,'hex'),'Target',to_jsonb(t),
            'Inventory',to_jsonb(i)-'observed','GrantDigest',encode(sha256(convert_to(g.binding::text,'UTF8')),'hex'))
        AND a.revision=q.revision AND a.actor_id<>q.requester_id
        AND g.operation_id=encode(sha256(convert_to('containment/operation/v1','UTF8')||decode('00','hex')||a.digest),'hex')
        AND g.binding->'Preview'=q.preview AND g.binding->>'OperationID'=g.operation_id
        AND g.binding->>'JobID'=j.job_id::text AND g.binding->>'Incarnation'=live
        AND g.binding->'StopGeneration'=to_jsonb(k.generation)
        AND v->>'TenantID'=k.tenant_id AND v->>'CaseID'=q.case_id::text
        AND v->>'RequestID'=q.id::text AND v->>'RequesterID'=q.requester_id::text
        AND v->>'ProposalID'=coalesce(q.run_id,q.id)::text AND v->'Revision'=to_jsonb(q.revision)
        AND v->'Proposal'=q.proposal AND j.target_id=q.proposal#>>'{target,id}'
        AND q.proposal#>>'{target,revision}'=t.revision::text AND q.proposal#>>'{definition,direction}' IN ('apply','recover')
        AND i.receipt=t.qualification AND i.observer=t.observer AND i.observed->'Identity'=t.identity_binding
        AND i.scope @> '{"CaseOpen":true,"Connected":true,"ReadAuthorized":true,"Verified":true,"Revoked":false,"Armed":true}'
        AND i.scope->'StopGeneration'=to_jsonb(k.generation)
        AND i.protection @> '{"Independent":true,"OwnerEnrolled":true,"GroupsComplete":true,"DependenciesClear":true,
          "TransitivePrivilege":1,"PrimaryGroupPrivilege":1,"DomainController":1,"FartexHost":1,"ControlPlane":1,
          "EndpointAgent":1,"Responder":1,"EmergencyAccess":1,"Privileged":1,"ServiceIdentity":1}'
        AND containment_precondition(i.observed)=containment_precondition(v->'Observed')
        AND i.receipt->'Digest'=v->'QualificationDigest'
        AND g.expires_at=(v->>'ApprovalExpiresAt')::timestamptz AND g.expires_at=(v->>'DispatchExpiresAt')::timestamptz
        AND g.expires_at=(g.binding->>'ExpiresAt')::timestamptz
        AND g.expires_at<=(v->>'CreatedAt')::timestamptz+interval '5 minutes'
        AND g.expires_at<=least((i.protection->>'ValidUntil')::timestamptz,(i.scope->>'CaseExpiresAt')::timestamptz,
            (i.scope->>'CredentialExpiresAt')::timestamptz,(i.scope->>'IdentityExpiresAt')::timestamptz,
            (i.scope->>'AuthorityExpiresAt')::timestamptz)) IS NOT TRUE THEN RETURN; END IF;
    IF EXISTS (SELECT FROM containment_decisions WHERE request_id=q.id AND kind<>'approve') THEN RETURN; END IF;
    requester:=containment_participant(q.id,'request');
    approver:=containment_participant(q.id,'approve');
    IF requester IS NULL OR approver IS NULL THEN RETURN; END IF;
    policy:=jsonb_build_object('Scope',i.scope,'Current',i.observed,'Inventory',i.protection,'Receipt',i.receipt,
        'Requester',requester,'Approver',approver);
    IF t.definition->>'direction'='recover' THEN
        SELECT p.applied_effect,l.clearance INTO parent,clearance FROM containment_parents p
            JOIN containment_clearances l USING(case_id,operation_id)
            WHERE p.case_id=q.case_id AND p.operation_id=q.proposal->>'parent_operation_id' FOR SHARE OF p,l;
        IF NOT FOUND OR (clearance=v->'Clearance' AND parent->'Applied'='true'::jsonb
            AND clearance->>'OwnerID' NOT IN (q.requester_id::text,a.actor_id::text)
            AND parent->>'OperationID'=clearance->>'ParentOperationID'
            AND parent->>'TenantID'=k.tenant_id AND parent->>'CaseID'=q.case_id::text
            AND parent->'Definition'=jsonb_set(t.definition,'{direction}','"apply"')
            AND parent->'Target'=q.proposal->'target' AND parent->'Identity'=t.identity_binding
            AND parent->'EffectDigest'=clearance->'ParentEffectDigest'
            AND (clearance->>'IssuedAt')::timestamptz<=clock_timestamp()
            AND (clearance->>'ExpiresAt')::timestamptz>=g.expires_at) IS NOT TRUE THEN RETURN; END IF;
        owner_fact:=containment_participant(q.id,'clear');
        IF owner_fact IS NULL THEN RETURN; END IF;
        policy:=policy||jsonb_build_object('Parent',parent,'CurrentClearance',clearance,'Owner',owner_fact);
    END IF;
    stamp:=clock_timestamp();
    IF (stamp<j.lease_until AND stamp<g.expires_at AND stamp>=a.at
        AND (i.observed->>'ObservedAt')::timestamptz BETWEEN (v#>>'{Observed,ObservedAt}')::timestamptz AND stamp
        AND (i.observed->>'ObservedAt')::timestamptz>stamp-interval '5 minutes'
        AND (i.protection->>'ObservedAt')::timestamptz<=stamp
        AND (i.protection->>'ObservedAt')::timestamptz>stamp-interval '5 minutes') IS NOT TRUE THEN RETURN; END IF;
    binding:=g.binding;
    verification_key:=k.verification_key;
    digest:=a.digest;
    RETURN NEXT;
END
$$;

-- A malformed invitation must not consume someone else's lease.
CREATE FUNCTION containment_deny(e jsonb, drift boolean) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE qid uuid; tenant text; live text:=credential_broker_incarnation();
BEGIN
    IF coalesce(nullif(current_setting('role'),'none'),session_user)<>'fartex_executor' THEN
        RAISE EXCEPTION 'executor required' USING ERRCODE='42501';
    END IF;
    IF drift IS NULL OR jsonb_typeof(e) IS DISTINCT FROM 'object' THEN RETURN; END IF;
    PERFORM FROM containment_stop_state WHERE NOT active AND incarnation=live;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT j.tenant_id,g.request_id INTO tenant,qid FROM containment_jobs j JOIN containment_grants g USING(job_id)
        WHERE j.job_id=(e->>'JobID')::uuid AND j.status='queued';
    IF NOT FOUND THEN RETURN; END IF;
    PERFORM FROM containment_control WHERE tenant_id=tenant FOR UPDATE;
    PERFORM FROM containment_requests WHERE id=qid AND status='approved' AND incarnation=live FOR UPDATE;
    IF NOT FOUND THEN RETURN; END IF;
    PERFORM FROM containment_jobs j JOIN containment_grants g USING(job_id)
        WHERE g.request_id=qid AND j.status='queued' AND j.lease_until>clock_timestamp()
          AND e=jsonb_build_object('JobID',j.job_id,'OperationID',g.operation_id,'WorkerID',j.worker_id,
            'LeaseGeneration',j.lease_generation,'Incarnation',live,'StopGeneration',g.binding->'StopGeneration')
        FOR UPDATE OF j;
    IF NOT FOUND THEN RETURN; END IF;
    IF drift THEN
        UPDATE containment_requests SET status='cancelled' WHERE id=qid;
        UPDATE containment_jobs SET status='cancelled' WHERE job_id=(e->>'JobID')::uuid;
    ELSE
        -- Preserve the approval but release this lease immediately. A retry
        -- must compete with any waiting recovery and get a new generation.
        UPDATE containment_jobs SET worker_id=NULL,lease_until=NULL,epoch=NULL,invite_until=NULL,
            target_digest=NULL,effect_digest=NULL WHERE job_id=(e->>'JobID')::uuid;
    END IF;
    PERFORM audit_append(clock_timestamp(),e->>'WorkerID',CASE WHEN drift THEN 'containment.drift' ELSE 'containment.denied' END,
        'containment_job',e->>'JobID',e);
END
$$;

-- The final switch check orders admission against stop. Normally it runs
-- at commit. Even SET CONSTRAINTS IMMEDIATE cannot block stop, since KEY
-- SHARE is compatible with its NO KEY UPDATE. A check that preceded stop
-- remains an uncertain admission. Rearm takes all tenant locks first.
CREATE FUNCTION containment_admission_fence() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    PERFORM FROM containment_stop_state WHERE NOT active AND incarnation=NEW.execution->>'Incarnation'
        AND incarnation=credential_broker_incarnation() FOR KEY SHARE NOWAIT;
    IF NOT FOUND OR clock_timestamp()>=NEW.deadline THEN
        RAISE EXCEPTION 'admission fenced' USING ERRCODE='42501';
    END IF;
    RETURN NEW;
END
$$;
CREATE CONSTRAINT TRIGGER containment_admission_commit AFTER INSERT ON containment_admissions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION containment_admission_fence();

-- Windows gets a single invitation tied to the lease. Only redemption or
-- a direct directory admission consumes the immutable dispatch budget.
CREATE FUNCTION containment_admit(e jsonb, observed jsonb, invitation jsonb, target_hash jsonb, effect_hash jsonb)
RETURNS TABLE(epoch bigint,deadline timestamptz) LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE facts record; j containment_jobs%ROWTYPE; stamp timestamptz; current_state jsonb;
    direct boolean; way text; c uuid; tenant_used bigint; case_used bigint; target_used bigint;
    invitation_limit interval; completion_limit interval;
BEGIN
    SELECT * INTO facts FROM containment_facts(e);
    IF NOT FOUND THEN
        -- Retiring a decision on any failed facts check is provisional,
        -- awaiting owner. containment_deny independently requires a live lease.
        PERFORM containment_deny(e,true);
        RETURN;
    END IF;
    SELECT * INTO STRICT j FROM containment_jobs WHERE job_id=(e->>'JobID')::uuid;
    PERFORM FROM containment_admission_profiles p WHERE p.receipt=facts.policy->'Receipt'
        AND p.incarnation=e->>'Incarnation' FOR SHARE;
    IF NOT FOUND THEN
        PERFORM containment_deny(e,false);
        RETURN;
    END IF;
    current_state:=facts.policy->'Current';
    -- The immutable signed catalogue is the single timing authority. Go
    -- serializes durations as nanoseconds. Round down to SQL microseconds.
    invitation_limit:=(facts.binding#>>'{Preview,Definition,MaxAdmission}')::bigint/1000*interval '1 microsecond';
    completion_limit:=(facts.binding#>>'{Preview,Definition,MaxCompletion}')::bigint/1000*interval '1 microsecond';
    way:=facts.binding#>>'{Preview,Input,Proposal,definition,direction}';
    c:=(facts.binding#>>'{Preview,Input,CaseID}')::uuid;
    direct:=current_state#>>'{Target,kind}'='directory';
    stamp:=clock_timestamp();
    -- Only the recorded observation can establish freshness or evidence.
    IF observed IS DISTINCT FROM current_state OR
        (jsonb_array_length(current_state->'EvidenceIDs') BETWEEN 1 AND 64) IS NOT TRUE THEN
        PERFORM containment_deny(e,true);
        RETURN;
    END IF;
    IF j.invite_until<=stamp THEN
        -- Only the recorded deadline can prove that an invitation has
        -- expired. Release the lease for the next claim, including recovery.
        PERFORM containment_deny(e,false);
        RETURN;
    END IF;
    IF (stamp<j.lease_until AND invitation_limit>interval '0' AND completion_limit>interval '0'
        AND CASE WHEN jsonb_typeof(target_hash)='array' THEN jsonb_array_length(target_hash)=32 ELSE false END
        AND CASE WHEN jsonb_typeof(effect_hash)='array' THEN jsonb_array_length(effect_hash)=32 ELSE false END
        AND EXISTS (SELECT FROM containment_decisions a WHERE a.kind='approve'
            AND a.request_id=(facts.binding#>>'{Preview,Input,RequestID}')::uuid
            AND a.authority->'TargetDigest'=target_hash AND a.authority->'EffectDigest'=effect_hash)
        AND ((invitation IS NULL AND j.epoch IS NULL) OR
             (NOT direct AND j.invite_until>stamp AND invitation->'Execution'=e
                AND invitation->'Grant'=facts.binding AND invitation->'OperationID'=e->'OperationID'
                AND invitation->'AdmissionEpoch'=to_jsonb(j.epoch)
                AND (invitation->>'SourceDeadline')::timestamptz=j.invite_until
                AND invitation->'TargetDigest'=j.target_digest AND j.target_digest=target_hash
                AND invitation->'EffectDigest'=j.effect_digest AND j.effect_digest=effect_hash))) IS NOT TRUE THEN
        -- A malformed or duplicate invitation is not a policy refusal.
        -- Never consume another caller's outstanding invitation.
        PERFORM audit_append(stamp,j.worker_id,'containment.denied','containment_job',j.job_id::text,e);
        RETURN;
    END IF;
    epoch:=j.lease_generation;
    IF NOT direct AND invitation IS NULL THEN
        deadline:=least(stamp+invitation_limit,j.lease_until);
        UPDATE containment_jobs SET epoch=j.lease_generation,invite_until=deadline,
            target_digest=target_hash,effect_digest=effect_hash WHERE job_id=j.job_id;
        PERFORM audit_append(stamp,j.worker_id,'containment.invited','containment_job',j.job_id::text,
            e||jsonb_build_object('epoch',epoch,'deadline',deadline));
        RETURN NEXT;
        RETURN;
    END IF;
    -- The tenant lock is also the mutex for empty windows and concurrent
    -- cases. Never infer completion from elapsed time or an expired lease.
    SELECT count(*),count(*) FILTER (WHERE a.case_id=c),count(*) FILTER (WHERE a.target_id=j.target_id)
        INTO tenant_used,case_used,target_used FROM containment_admissions a
        WHERE a.tenant_id=j.tenant_id AND a.direction=way AND a.admitted_at>stamp-interval '15 minutes';
    IF target_used>0 OR (way='apply' AND (tenant_used>=5 OR case_used>=2))
        OR (way='recover' AND (tenant_used>=2 OR case_used>=1)) THEN
        -- Cancelling both request and job on budget refusal is provisional,
        -- awaiting owner. Never repeatedly reclaim ahead of recovery.
        UPDATE containment_requests SET status='cancelled'
            WHERE id=(facts.binding#>>'{Preview,Input,RequestID}')::uuid AND status='approved';
        UPDATE containment_jobs SET status='cancelled' WHERE job_id=j.job_id AND status='queued';
        PERFORM audit_append(stamp,j.worker_id,'containment.budget_denied','containment_job',j.job_id::text,
            e||jsonb_build_object('case_id',c,'direction',way));
        RETURN;
    END IF;
    IF EXISTS (SELECT FROM containment_jobs other WHERE other.tenant_id=j.tenant_id AND other.status='admitted')
        OR EXISTS (SELECT FROM containment_admissions a WHERE a.job_id=j.job_id) THEN
        PERFORM containment_deny(e,false);
        RETURN;
    END IF;
    deadline:=stamp+completion_limit;
    UPDATE containment_jobs SET status='admitted',epoch=j.lease_generation,
        target_digest=target_hash,effect_digest=effect_hash WHERE job_id=j.job_id;
    INSERT INTO containment_admissions(job_id,operation_id,tenant_id,case_id,target_id,direction,admitted_at,
        epoch,deadline,execution,target_digest,effect_digest)
        VALUES(j.job_id,e->>'OperationID',j.tenant_id,c,j.target_id,way,stamp,epoch,deadline,e,target_hash,effect_hash);
    PERFORM audit_append(stamp,j.worker_id,'containment.admitted','containment_job',j.job_id::text,
        e||jsonb_build_object('case_id',c,'epoch',epoch,'direction',way,'deadline',deadline));
    IF clock_timestamp()>=j.lease_until OR (invitation IS NOT NULL AND clock_timestamp()>=j.invite_until) THEN
        RAISE EXCEPTION 'admission elapsed' USING ERRCODE='42501';
    END IF;
    RETURN NEXT;
END
$$;

DO $paths$
DECLARE s name:=current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace AND proname IN (
        'containment_claim','containment_facts','containment_participant','containment_precondition',
        'containment_admit','containment_deny','containment_admission_fence',
        'containment_stop','containment_stop_audit','cancel_restored_approvals','cancel_restored_decisions','audit_append')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION containment_claim(text),containment_facts(jsonb),
    containment_admit(jsonb,jsonb,jsonb,jsonb,jsonb),containment_deny(jsonb,boolean) TO fartex_executor;
GRANT EXECUTE ON FUNCTION containment_stop(uuid,bytea,timestamptz,bigint,text,text) TO fartex_api;
