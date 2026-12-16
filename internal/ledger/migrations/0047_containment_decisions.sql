-- No runtime writer for policy inputs or decision records. The decision
-- authority is not provisioned here. Agents can only leave pending proposals.
CREATE TABLE containment_control (
    tenant_id text PRIMARY KEY, armed boolean NOT NULL DEFAULT false,
    generation bigint NOT NULL CHECK (generation>0),
    verification_key bytea NOT NULL CHECK (length(verification_key)=32),
    incarnation text NOT NULL DEFAULT credential_broker_incarnation()
);
CREATE TABLE containment_members (
    case_id uuid REFERENCES reach_cases, operator_id uuid REFERENCES operators,
    human_id uuid, UNIQUE(case_id,human_id), CHECK (NOT named_human OR human_id IS NOT NULL),
    named_human boolean NOT NULL DEFAULT false, administrator boolean NOT NULL DEFAULT false,
    can_propose boolean NOT NULL DEFAULT false, expires_at timestamptz NOT NULL,
    PRIMARY KEY(case_id,operator_id)
);
CREATE TABLE containment_inventory (
    id uuid PRIMARY KEY, case_id uuid NOT NULL REFERENCES reach_cases,
    scope jsonb NOT NULL, observed jsonb NOT NULL, protection jsonb NOT NULL,
    receipt jsonb NOT NULL, observer text NOT NULL CHECK (observer ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$'),
    UNIQUE(case_id,id)
);
CREATE TABLE containment_targets (
    case_id uuid, target_id text, definition jsonb, revision bigint NOT NULL CHECK (revision>0),
    receipt_id uuid NOT NULL, class text NOT NULL,
    identity_binding jsonb NOT NULL, qualification jsonb NOT NULL, observer text NOT NULL,
    PRIMARY KEY(case_id,target_id,definition),
    FOREIGN KEY(case_id,receipt_id) REFERENCES containment_inventory(case_id,id)
);
CREATE TABLE containment_delegations (
    case_id uuid, target_id text, definition jsonb, operator_id uuid,
    permission text CHECK (permission IN ('request','approve','clear')),
    class text NOT NULL, revision bigint NOT NULL CHECK (revision>0),
    granted_by uuid NOT NULL REFERENCES operators, expires_at timestamptz NOT NULL,
    CHECK (operator_id<>granted_by),
    PRIMARY KEY(case_id,target_id,definition,operator_id,permission),
    FOREIGN KEY(case_id,target_id,definition) REFERENCES containment_targets,
    FOREIGN KEY(case_id,operator_id) REFERENCES containment_members ON DELETE CASCADE
);
-- Independent application proof and owner clearance. Never trust a proposal
-- or old decision as evidence that the original effect was applied.
CREATE TABLE containment_parents (
    case_id uuid REFERENCES reach_cases, operation_id text, applied_effect jsonb NOT NULL,
    PRIMARY KEY(case_id,operation_id)
);
CREATE TABLE containment_clearances (
    case_id uuid, operation_id text, clearance jsonb NOT NULL, session_id uuid NOT NULL,
    PRIMARY KEY(case_id,operation_id),
    FOREIGN KEY(case_id,operation_id) REFERENCES containment_parents
);
CREATE TABLE containment_requests (
    id uuid PRIMARY KEY, case_id uuid NOT NULL REFERENCES reach_cases,
    proposal jsonb NOT NULL, run_id uuid REFERENCES agent_runs, lease_generation integer CHECK (lease_generation>0),
    requester_id uuid REFERENCES operators, session_id uuid,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision>0),
    incarnation text NOT NULL DEFAULT credential_broker_incarnation(),
    status text NOT NULL CHECK (status IN ('proposed','awaiting_approval','approved','refused','cancelled')),
    preview jsonb, requester_revision bigint, owner_revision bigint, stop_generation bigint,
    CHECK ((requester_id IS NULL)=(session_id IS NULL)),
    CHECK (run_id IS NOT NULL OR requester_id IS NOT NULL),
    CHECK ((run_id IS NULL)=(lease_generation IS NULL)),
    CHECK (status NOT IN ('awaiting_approval','approved') OR
        (preview IS NOT NULL AND requester_id IS NOT NULL AND requester_revision>0 AND stop_generation>0) IS TRUE)
);
-- Keep the budget spent even after adoption, refusal or cancellation.
CREATE UNIQUE INDEX containment_pending_run ON containment_requests(run_id) WHERE status='proposed';
CREATE UNIQUE INDEX containment_lease_cap ON containment_requests(run_id,lease_generation);
CREATE TABLE containment_decisions (
    request_id uuid REFERENCES containment_requests, kind text CHECK (kind IN ('approve','refuse','cancel')),
    actor_id uuid NOT NULL REFERENCES operators, at timestamptz NOT NULL,
    revision bigint NOT NULL CHECK (revision>0), digest bytea NOT NULL CHECK (length(digest)=32),
    PRIMARY KEY(request_id,kind)
);
CREATE UNIQUE INDEX containment_one_decision ON containment_decisions(request_id) WHERE kind<>'cancel';
CREATE TABLE containment_grants (
    request_id uuid PRIMARY KEY, kind text NOT NULL DEFAULT 'approve' CHECK (kind='approve'),
    operation_id text NOT NULL UNIQUE, job_id uuid NOT NULL UNIQUE,
    binding jsonb NOT NULL, expires_at timestamptz NOT NULL,
    FOREIGN KEY(request_id,kind) REFERENCES containment_decisions
);
-- An independently issued owner clearance is consumed by the first grant,
-- including if that grant is subsequently cancelled or restored.
CREATE UNIQUE INDEX containment_one_clearance ON containment_grants
    ((binding#>>'{Preview,Input,CaseID}'), (binding#>>'{Preview,Input,Clearance,ParentOperationID}'),
     (binding#>>'{Preview,Input,Clearance,OwnerID}'), (binding#>>'{Preview,Input,Clearance,IssuedAt}'))
    WHERE binding#>>'{Preview,Input,Proposal,definition,direction}'='recover';
-- Outside the collection/agent queues. No service can claim it.
CREATE TABLE containment_jobs (
    job_id uuid PRIMARY KEY REFERENCES containment_grants(job_id),
    tenant_id text NOT NULL, target_id text NOT NULL,
    status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','cancelled','admitted','failed','done'))
);
CREATE UNIQUE INDEX containment_one_live_target ON containment_jobs(tenant_id,target_id)
    WHERE status IN ('queued','admitted');
CREATE FUNCTION containment_job_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE expired record;
BEGIN
    IF TG_OP='INSERT' THEN
        SELECT binding#>>'{Preview,Input,TenantID}',binding#>>'{Preview,Input,Proposal,target,id}'
            INTO STRICT NEW.tenant_id,NEW.target_id FROM containment_grants WHERE job_id=NEW.job_id;
        IF NEW.status<>'queued' THEN
            RAISE EXCEPTION 'initial containment job status denied' USING ERRCODE='42501';
        END IF;
        -- The signed deadline caps membership and delegation lifetimes.
        -- Passage of time fires no trigger. Retire an elapsed reservation
        -- on replacement, locking request before job just as cancellation
        -- does. Never release an admitted operation on expiry.
        FOR expired IN
            UPDATE containment_requests r SET status='cancelled'
            FROM containment_jobs j JOIN containment_grants g USING(job_id)
            WHERE j.tenant_id=NEW.tenant_id AND j.target_id=NEW.target_id AND j.status='queued'
              AND r.id=g.request_id AND r.status='approved' AND g.expires_at<=clock_timestamp()
            RETURNING r.id,r.case_id,j.job_id
        LOOP
            UPDATE containment_jobs SET status='cancelled' WHERE job_id=expired.job_id AND status='queued';
            IF NOT FOUND THEN RAISE EXCEPTION 'containment job changed' USING ERRCODE='42501'; END IF;
            PERFORM audit_append(clock_timestamp(),'system','containment.expired','containment_request',
                expired.id::text,jsonb_build_object('case_id',expired.case_id));
        END LOOP;
        RETURN NEW;
    ELSIF TG_OP='UPDATE' AND (OLD.job_id,OLD.tenant_id,OLD.target_id)=(NEW.job_id,NEW.tenant_id,NEW.target_id) THEN
        IF OLD.status IN ('cancelled','failed','done') OR
           (OLD.status='admitted' AND NEW.status NOT IN ('failed','done')) THEN
            RAISE EXCEPTION 'containment job fenced' USING ERRCODE='42501';
        END IF;
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'containment job transition denied' USING ERRCODE='42501';
END
$$;
CREATE TRIGGER containment_job_fence BEFORE INSERT OR UPDATE OR DELETE ON containment_jobs
    FOR EACH ROW EXECUTE FUNCTION containment_job_guard();
CREATE TRIGGER containment_grants_immutable BEFORE UPDATE OR DELETE ON containment_grants
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER containment_decisions_immutable BEFORE UPDATE OR DELETE ON containment_decisions
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
REVOKE ALL ON containment_control, containment_members, containment_inventory, containment_targets,
    containment_delegations, containment_parents, containment_clearances, containment_requests,
    containment_decisions, containment_grants, containment_jobs FROM PUBLIC;

-- Serialize membership changes for one case. The human key is independent
-- of the operator login. An ambiguous display name also fails closed.
CREATE FUNCTION containment_member_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE normalized text;
BEGIN
    IF TG_OP='UPDATE' AND (OLD.case_id,OLD.operator_id,OLD.human_id)
        IS DISTINCT FROM (NEW.case_id,NEW.operator_id,NEW.human_id) THEN
        RAISE EXCEPTION 'replace membership explicitly' USING ERRCODE='42501';
    END IF;
    SELECT lower(btrim(name,E' \t\n\r\f\013')) INTO STRICT normalized FROM operators
        WHERE id=NEW.operator_id FOR SHARE NOWAIT;
    PERFORM FROM cases WHERE id=NEW.case_id FOR UPDATE NOWAIT;
    IF normalized='' OR (NEW.named_human AND normalized='operator') OR EXISTS (
        SELECT FROM containment_members m JOIN operators o ON o.id=m.operator_id
        WHERE m.case_id=NEW.case_id AND m.operator_id<>NEW.operator_id
            AND lower(btrim(o.name,E' \t\n\r\f\013'))=normalized) THEN
        RAISE EXCEPTION 'ambiguous containment member' USING ERRCODE='42501';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER containment_member_identity BEFORE INSERT OR UPDATE OF case_id,operator_id,human_id,named_human
    ON containment_members FOR EACH ROW EXECUTE FUNCTION containment_member_guard();

-- Invoker only. The private decision authority supplies a session hash and
-- the provisional reauthentication interval. Recheck after acquiring locks.
CREATE FUNCTION containment_guard(c uuid, a uuid, token bytea, capability text, target text, args jsonb)
RETURNS TABLE(session_id uuid, tenant text, authenticated timestamptz, valid_until timestamptz)
LANGUAGE plpgsql AS $$
BEGIN
    FOR pass IN 1..2 LOOP
        SELECT s.id,rc.tenant_id,s.created_at,least(s.expires_at,m.expires_at)
          INTO session_id,tenant,authenticated,valid_until
          FROM sessions s JOIN operators o ON o.id=s.operator_id
          JOIN containment_members m ON m.operator_id=o.id AND m.case_id=c
          JOIN reach_cases rc ON rc.case_id=c JOIN cases k ON k.id=c
          WHERE s.token_hash=token AND o.id=a AND o.disabled_at IS NULL
            AND lower(btrim(o.name,E' \t\n\r\f\013')) NOT IN ('','operator')
            AND NOT EXISTS (SELECT FROM containment_members peer JOIN operators po ON po.id=peer.operator_id
                WHERE peer.case_id=c AND po.id<>a
                    AND lower(btrim(po.name,E' \t\n\r\f\013'))=lower(btrim(o.name,E' \t\n\r\f\013')))
            AND s.revoked_at IS NULL AND s.created_at=(args->>'At')::timestamptz
            AND s.created_at<=clock_timestamp() AND s.created_at+make_interval(secs=>(args->>'Age')::int)>clock_timestamp()
            AND least(s.expires_at,m.expires_at)>clock_timestamp() AND m.named_human
            AND (k.status<>'closed' OR capability='cancel')
            AND (CASE WHEN capability='admin' THEN m.administrator
                ELSE EXISTS (SELECT FROM containment_delegations d JOIN containment_targets t
                  USING (case_id,target_id,definition)
                  JOIN operators admin ON admin.id=d.granted_by AND admin.disabled_at IS NULL
                  JOIN containment_members gm ON gm.case_id=d.case_id AND gm.operator_id=admin.id
                  WHERE d.case_id=c AND d.operator_id=a AND d.target_id=target AND d.definition=args->'Definition'
                    AND gm.named_human AND gm.administrator AND gm.expires_at>clock_timestamp()
                    AND lower(btrim(admin.name,E' \t\n\r\f\013')) NOT IN ('','operator',lower(btrim(o.name,E' \t\n\r\f\013')))
                    AND d.class=t.class AND d.expires_at>clock_timestamp()
                    AND (d.permission=capability OR (capability='cancel' AND d.permission IN ('request','approve'))))
                END);
        IF NOT FOUND THEN RAISE EXCEPTION 'containment authority unavailable' USING ERRCODE='42501'; END IF;
        IF pass=1 THEN
            -- kit_disable_operator takes the operator before any case.
            PERFORM FROM operators WHERE id=a FOR SHARE;
            PERFORM FROM cases WHERE id=c FOR UPDATE;
            PERFORM FROM reach_cases WHERE case_id=c FOR SHARE;
            PERFORM FROM sessions WHERE id=session_id FOR SHARE;
            PERFORM FROM containment_members WHERE case_id=c AND operator_id=a FOR SHARE;
            PERFORM FROM containment_delegations d JOIN operators admin ON admin.id=d.granted_by
                JOIN containment_members gm ON gm.case_id=d.case_id AND gm.operator_id=d.granted_by
                WHERE d.case_id=c AND d.operator_id=a AND d.target_id=target AND d.definition=args->'Definition'
                FOR SHARE OF d,admin,gm NOWAIT;
        END IF;
    END LOOP;
    RETURN NEXT;
END
$$;

-- Preserve 0045's checks. Agents have no direct audit_append grant and can
-- append only for their new proposal. Disable runs inside kit_disable_operator.
DO $patch$
DECLARE
    original text := pg_get_functiondef('audit_append(timestamptz,text,text,text,text,jsonb)'::regprocedure);
    needle constant text := $old$WHEN 'fartex_api' THEN$old$;
    replacement constant text := $new$WHEN 'fartex_agents' THEN
            p_action='containment.proposed' AND p_type='containment_request' AND EXISTS (
                SELECT FROM containment_requests q WHERE q.id::text=p_id AND q.run_id::text=p_actor
                  AND q.status='proposed' AND q.requester_id IS NULL AND q.xmin=pg_current_xact_id()::xid)
        WHEN 'fartex_api' THEN
            (p_action IN ('containment.disabled','containment.withdrawn') AND pg_trigger_depth()>0 AND p_actor='system'
             AND p_type='containment_request' AND EXISTS (SELECT FROM containment_requests q
                WHERE q.id::text=p_id AND q.status='cancelled' AND q.xmin=pg_current_xact_id()::xid)) OR$new$;
BEGIN
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected audit function'; END IF;
    EXECUTE replace(original,needle,replacement);
END
$patch$;

-- A leased investigator can refer only to a registered, read-authorized tuple
-- and its exact safe evidence. It cannot select a human or enter review.
CREATE FUNCTION containment_propose(c uuid, q uuid, r uuid, worker_id text, lease int, proposal jsonb)
RETURNS text LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE tenant text; stamp timestamptz;
BEGIN
    IF coalesce(nullif(current_setting('role'),'none'),session_user)<>'fartex_agents'
        OR worker_id IS NULL OR lease IS NULL OR length(proposal::text)>16384 THEN
        RAISE EXCEPTION 'agent lease required' USING ERRCODE='42501';
    END IF;
    FOR pass IN 1..2 LOOP
        SELECT rc.tenant_id INTO tenant FROM reach_agent_lease(r,NULL,NULL,NULL) l
            JOIN agent_runs ar ON ar.id=r AND ar.status='running'
            JOIN containment_members m ON m.case_id=l.case_id AND m.operator_id=l.actor_id
            JOIN operators o ON o.id=m.operator_id AND o.disabled_at IS NULL
            JOIN cases k ON k.id=l.case_id AND k.status<>'closed'
            JOIN reach_cases rc ON rc.case_id=k.id
            JOIN containment_targets t ON t.case_id=k.id AND t.target_id=proposal->'target'->>'id'
                AND t.definition=proposal->'definition'
            JOIN containment_inventory i ON i.case_id=k.id AND i.id=t.receipt_id
            WHERE l.case_id=c AND l.worker=worker_id AND l.generation=lease AND m.can_propose
              AND m.expires_at>clock_timestamp() AND i.scope->>'TenantID'=rc.tenant_id
              AND i.observer=t.observer AND i.receipt=t.qualification AND i.observed->'Identity'=t.identity_binding
              AND i.scope->>'CaseID'=c::text AND i.scope->>'CaseOpen'='true'
              AND i.scope->>'ReadAuthorized'='true' AND i.scope->>'Revoked'='false'
              AND i.scope->>'Verified'='true' AND i.scope->>'Connected'='true'
              AND (i.scope->>'CaseExpiresAt')::timestamptz>clock_timestamp()
              AND (i.scope->>'AuthorityExpiresAt')::timestamptz>clock_timestamp()
              AND (i.scope->>'IdentityExpiresAt')::timestamptz>clock_timestamp()
              AND (i.scope->>'CredentialExpiresAt')::timestamptz>clock_timestamp()
              AND (i.protection->>'ValidUntil')::timestamptz>clock_timestamp()
              AND i.scope->'Target'=proposal->'target' AND i.scope->'Definition'=proposal->'definition'
              AND proposal=jsonb_strip_nulls(jsonb_build_object('definition',t.definition,'target',i.scope->'Target',
                'evidence_ids',i.observed->'EvidenceIDs','reason',CASE WHEN t.definition->>'direction'='apply'
                THEN 'harmful_path' ELSE 'owner_clearance' END,'parent_operation_id',
                CASE WHEN t.definition->>'direction'='recover' THEN
                    (SELECT operation_id FROM containment_parents WHERE case_id=c AND operation_id=proposal->>'parent_operation_id')
                END))
              AND (t.definition->>'direction'='apply' OR proposal ? 'parent_operation_id');
        IF NOT FOUND THEN RAISE EXCEPTION 'agent proposal denied' USING ERRCODE='42501'; END IF;
        IF pass=1 THEN
            PERFORM FROM operators o JOIN agent_runs ar ON ar.reach_requester_id=o.id
                WHERE ar.id=r FOR SHARE OF o;
            PERFORM FROM cases WHERE id=c FOR UPDATE;
            PERFORM FROM reach_cases WHERE case_id=c FOR SHARE;
            PERFORM FROM agent_runs ar JOIN jobs j ON j.case_id=c AND j.kind='agents.investigate'
                AND j.payload->>'run_id'=ar.id::text WHERE ar.id=r FOR SHARE OF ar,j;
            PERFORM FROM containment_members m JOIN operators o ON o.id=m.operator_id
                JOIN agent_runs ar ON ar.reach_requester_id=o.id WHERE m.case_id=c AND ar.id=r FOR SHARE OF m,o;
            PERFORM FROM containment_targets t JOIN containment_inventory i ON i.id=t.receipt_id
                WHERE t.case_id=c AND t.target_id=proposal->'target'->>'id' AND t.definition=proposal->'definition'
                FOR SHARE OF t,i;
        END IF;
    END LOOP;
    stamp:=clock_timestamp();
    INSERT INTO containment_requests(id,case_id,proposal,run_id,lease_generation,status)
        VALUES(q,c,proposal,r,lease,'proposed') ON CONFLICT DO NOTHING;
    IF NOT FOUND THEN RAISE EXCEPTION 'agent proposal denied' USING ERRCODE='42501'; END IF;
    PERFORM audit_append(stamp,r::text,'containment.proposed','containment_request',q::text,jsonb_build_object('case_id',c));
    RETURN tenant;
END
$$;

-- The API can close a case but cannot touch containment tables. Run only
-- as a pinned trigger, deriving scope and actor from the affected row.
-- The immutable grant remains evidence. Its request and queued job are
-- cancelled together. Admitted operations still need reconciliation.
CREATE FUNCTION containment_disable() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    q record;
    affected_case uuid;
    affected_tenant text;
    subject uuid;
    only_target text;
    only_definition jsonb;
    only_permission text;
    action text := 'containment.withdrawn';
BEGIN
    CASE TG_TABLE_NAME
        WHEN 'operators' THEN subject:=OLD.id; action:='containment.disabled';
        WHEN 'cases' THEN affected_case:=OLD.id;
        WHEN 'containment_control' THEN affected_tenant:=OLD.tenant_id;
        WHEN 'containment_members' THEN affected_case:=OLD.case_id; subject:=OLD.operator_id;
        WHEN 'containment_delegations' THEN
            affected_case:=OLD.case_id; subject:=OLD.operator_id; only_target:=OLD.target_id;
            only_definition:=OLD.definition; only_permission:=OLD.permission;
        ELSE RAISE EXCEPTION 'unexpected authority change';
    END CASE;
    FOR q IN
        UPDATE containment_requests r SET status='cancelled'
        FROM reach_cases rc
        WHERE rc.case_id=r.case_id AND (affected_case IS NULL OR r.case_id=affected_case)
          AND (affected_tenant IS NULL OR rc.tenant_id=affected_tenant)
          AND ((r.status='approved' AND EXISTS (
                SELECT FROM containment_grants g JOIN containment_jobs j USING(job_id)
                WHERE g.request_id=r.id AND j.status='queued'))
            OR (r.status IN ('proposed','awaiting_approval') AND TG_TABLE_NAME='operators'))
          AND (only_target IS NULL OR (r.proposal#>>'{target,id}'=only_target AND r.proposal->'definition'=only_definition))
          AND (subject IS NULL OR EXISTS (
              SELECT FROM (VALUES
                ('request',r.requester_id),
                ('approve',(SELECT actor_id FROM containment_decisions WHERE request_id=r.id AND kind='approve')),
                ('clear',nullif(r.preview#>>'{Input,Clearance,OwnerID}','')::uuid)
              ) participant(permission,id)
              WHERE (participant.id=subject AND (only_permission IS NULL OR only_permission=participant.permission))
                 OR (only_permission IS NULL AND EXISTS (
                    SELECT FROM containment_delegations d
                    WHERE d.case_id=r.case_id AND d.target_id=r.proposal#>>'{target,id}'
                      AND d.definition=r.proposal->'definition' AND d.permission=participant.permission
                      AND d.operator_id=participant.id AND d.granted_by=subject))))
        RETURNING r.id,r.case_id
    LOOP
        UPDATE containment_jobs j SET status='cancelled' FROM containment_grants g
            WHERE g.request_id=q.id AND j.job_id=g.job_id AND j.status='queued';
        PERFORM audit_append(clock_timestamp(),'system',action,'containment_request',q.id::text,
            jsonb_build_object('case_id',q.case_id,'operator_id',subject,'source',TG_TABLE_NAME));
    END LOOP;
    RETURN NEW;
END
$$;
CREATE TRIGGER containment_operator_disabled AFTER UPDATE OF disabled_at ON operators
    FOR EACH ROW WHEN (OLD.disabled_at IS NULL AND NEW.disabled_at IS NOT NULL) EXECUTE FUNCTION containment_disable();
CREATE TRIGGER containment_case_closed AFTER UPDATE OF status ON cases
    FOR EACH ROW WHEN (OLD.status<>'closed' AND NEW.status='closed') EXECUTE FUNCTION containment_disable();
CREATE TRIGGER containment_stopped AFTER UPDATE OF armed,generation ON containment_control
    FOR EACH ROW WHEN (NOT NEW.armed OR NEW.generation<>OLD.generation) EXECUTE FUNCTION containment_disable();
CREATE TRIGGER containment_delegation_removed AFTER DELETE ON containment_delegations
    FOR EACH ROW EXECUTE FUNCTION containment_disable();
CREATE TRIGGER containment_delegation_changed AFTER UPDATE ON containment_delegations
    FOR EACH ROW WHEN (OLD IS DISTINCT FROM NEW) EXECUTE FUNCTION containment_disable();
CREATE TRIGGER containment_member_removed AFTER DELETE ON containment_members
    FOR EACH ROW EXECUTE FUNCTION containment_disable();
CREATE TRIGGER containment_member_withdrawn AFTER UPDATE ON containment_members
    FOR EACH ROW WHEN (NEW.expires_at<OLD.expires_at OR (OLD.named_human AND NOT NEW.named_human)
        OR (OLD.administrator AND NOT NEW.administrator)) EXECUTE FUNCTION containment_disable();

ALTER FUNCTION cancel_restored_approvals() RENAME TO cancel_restored_reach;
CREATE FUNCTION cancel_restored_approvals() RETURNS bigint LANGUAGE plpgsql AS $$
DECLARE n bigint := cancel_restored_reach(); q record; live text := credential_broker_incarnation();
BEGIN
    FOR q IN UPDATE containment_requests SET status='cancelled'
        WHERE incarnation IS DISTINCT FROM live AND status IN ('proposed','awaiting_approval','approved')
        RETURNING id,case_id
    LOOP
        UPDATE containment_jobs j SET status='cancelled' FROM containment_grants g
            WHERE g.request_id=q.id AND j.job_id=g.job_id AND j.status='queued';
        PERFORM audit_append(clock_timestamp(),'system','containment.cancelled_after_restore','containment_request',
            q.id::text,jsonb_build_object('case_id',q.case_id));
        n:=n+1;
    END LOOP;
    UPDATE containment_control SET armed=false,generation=generation+1,incarnation=live
        WHERE incarnation IS DISTINCT FROM live;
    RETURN n;
END
$$;
DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('containment_guard','containment_propose','containment_disable',
            'containment_member_guard','containment_job_guard',
            'cancel_restored_approvals','cancel_restored_reach','audit_append')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION containment_propose(uuid,uuid,uuid,text,integer,jsonb) TO fartex_agents;
