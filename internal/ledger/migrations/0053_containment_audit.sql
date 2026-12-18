-- Keep decision and executor evidence in the transaction which already
-- records each transition. No login can append or select raw receipts.
CREATE TABLE containment_audit (
    id bigint PRIMARY KEY,
    at timestamptz NOT NULL DEFAULT clock_timestamp(),
    source_at timestamptz NOT NULL, source_id bigint UNIQUE,
    event text NOT NULL CHECK (event IN ('registered','delegated','revoked','proposed','adopted',
        'preview','preview_retired','drift','approved','refused','cancelled','expired','disabled','withdrawn',
        'cancelled_after_restore','claimed','invited','admitted','denied','budget_denied',
        'stop','propose_rearm','rearm','propose_audit_repair','audit_repair','dispatch_started','acknowledged','attested',
        'propose_release','unresolved_released','done','failed','clearance','scope_denied',
        'session','gap_opened','gap_updated','gap_closed','verified','reconciled','recovery_requested')),
    actor text NOT NULL, actor_role text NOT NULL, outcome text NOT NULL,
    cause text NOT NULL, case_id uuid, request_id uuid, proposal_id uuid,
    operation_id text, parent_operation_id text, job_id uuid, session_id uuid,
    target_id text, definition jsonb, target_revision bigint, revision bigint,
    digest text, policy_digest text, authority_revision bigint, delegation_revision bigint,
    stop_generation bigint, lease_generation bigint, evidence_ids jsonb, observation_id uuid,
    reconciliation boolean NOT NULL DEFAULT false
);
CREATE SEQUENCE containment_audit_id_seq OWNED BY containment_audit.id;
CREATE INDEX containment_audit_history ON containment_audit(case_id,request_id,id);
CREATE INDEX containment_audit_refusals ON containment_audit(case_id,actor,event,source_at)
    WHERE event IN ('scope_denied','drift');
CREATE TRIGGER containment_audit_immutable BEFORE UPDATE OR DELETE ON containment_audit
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER containment_audit_no_truncate BEFORE TRUNCATE ON containment_audit
    FOR EACH STATEMENT EXECUTE FUNCTION reach_immutable();
REVOKE ALL ON containment_audit FROM PUBLIC;
REVOKE ALL ON SEQUENCE containment_audit_id_seq FROM PUBLIC;

CREATE FUNCTION containment_capture() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET lock_timeout='75ms' AS $$
DECLARE
    kind text; op text; who text; role_name text; previous_digest text;
    q containment_requests%ROWTYPE; g containment_grants%ROWTYPE; j containment_jobs%ROWTYPE;
    d containment_decisions%ROWTYPE; o containment_observations%ROWTYPE;
    p jsonb; sid uuid; cid uuid; refs jsonb; rev bigint; target text; def jsonb;
    canonical text; tenant text; proof text; assessment text; latest_gap text;
BEGIN
    IF TG_TABLE_NAME='containment_stop_events' THEN
        -- Keep the deployment fence and original switch receipt even when
        -- this journal is unavailable. A pending repair blocks both votes.
        IF NEW.phase IN ('propose_rearm','rearm') AND EXISTS(SELECT FROM containment_stop_state WHERE audit_pending) THEN
            RAISE EXCEPTION 'audit reconciliation required' USING ERRCODE='42501';
        END IF;
        BEGIN
            INSERT INTO containment_audit(source_at,event,actor,actor_role,outcome,cause,stop_generation)
                VALUES(NEW.at,NEW.phase,NEW.actor_id::text,'operator',NEW.phase,NEW.id::text,NEW.generation);
        EXCEPTION WHEN OTHERS THEN
            IF NEW.phase<>'stop' THEN RAISE; END IF;
            UPDATE containment_stop_state SET audit_pending=true;
        END;
        RETURN NULL;
    ELSIF TG_TABLE_NAME='containment_clearance_audit' THEN
        SELECT r.* INTO q FROM containment_grants b JOIN containment_requests r ON r.id=b.request_id
            WHERE b.operation_id=NEW.operation_id AND r.case_id=NEW.case_id;
        SELECT receipt->>'OwnerID' INTO who FROM containment_recovery_receipts
            WHERE id=coalesce(NEW.new_receipt_id,NEW.old_receipt_id);
        INSERT INTO containment_audit(source_at,event,actor,actor_role,outcome,cause,case_id,operation_id,request_id,
            target_id,target_revision,definition,revision,authority_revision)
            VALUES(NEW.recorded_at,'clearance',coalesce(who,'system'),'owner',
                CASE WHEN NEW.new_receipt_id IS NULL THEN 'withdrawn' ELSE 'selected' END,
                NEW.id::text,NEW.case_id,NEW.operation_id,q.id,q.proposal#>>'{target,id}',
                (q.proposal#>>'{target,revision}')::bigint,q.proposal->'definition',q.revision,
                (q.preview#>>'{Input,AuthorityRevision}')::bigint);
        IF q.id IS NOT NULL THEN
            PERFORM FROM cases WHERE id=NEW.case_id FOR UPDATE NOWAIT;
            INSERT INTO case_events(case_id,type,payload) VALUES(NEW.case_id,'containment.updated',jsonb_build_object('request_id',q.id));
        END IF;
        RETURN NULL;
    END IF;
    kind:=substr(NEW.action,13);
    cid:=(NEW.detail->>'case_id')::uuid;
    CASE NEW.object_type
        WHEN 'containment_job' THEN SELECT * INTO g FROM containment_grants WHERE job_id=NEW.object_id::uuid;
        WHEN 'containment_dispatch' THEN
            op:=NEW.object_id;
            -- The legacy audit actor is the initiating executor. Keep that
            -- source link, but attribute broker activity to the bound writer.
            SELECT b.binding->>'WriterID' INTO who FROM containment_dispatches b
                WHERE b.operation_id=op AND b.binding->>'ExecutorID'=NEW.actor;
            IF who IS NULL THEN RETURN NULL; END IF;
        WHEN 'containment_observation' THEN
            SELECT * INTO o FROM containment_observations WHERE id=NEW.object_id::uuid;
            op:=o.operation_id;
        WHEN 'containment_release' THEN
            SELECT operation_id,session_id INTO op,sid FROM containment_release_proposals WHERE id=NEW.object_id::uuid;
        WHEN 'containment_request' THEN
            SELECT * INTO q FROM containment_requests WHERE id=NEW.object_id::uuid AND case_id=cid;
            IF kind='registered' THEN
                SELECT target_id,definition,revision INTO target,def,rev FROM containment_targets
                    WHERE receipt_id=NEW.object_id::uuid AND case_id=cid;
            END IF;
        ELSE NULL;
    END CASE;
    IF op IS NOT NULL THEN SELECT * INTO g FROM containment_grants WHERE operation_id=op; END IF;
    IF g.request_id IS NOT NULL THEN
        SELECT * INTO q FROM containment_requests WHERE id=g.request_id;
    ELSIF q.id IS NOT NULL THEN
        SELECT * INTO g FROM containment_grants WHERE request_id=q.id;
    END IF;
    IF q.id IS NOT NULL THEN
        cid:=q.case_id;
        -- Match lockCase before allocating a replay ID. Some paths already
        -- hold admission or dispatch locks. Never wait in reverse order.
        PERFORM FROM cases WHERE id=cid FOR UPDATE NOWAIT;
        -- Serialize gap transitions with case publication. A later report
        -- can change evidence or reconfirm an outcome without changing
        -- whether the operation has an open gap.
        IF kind IN ('attested','done','failed') THEN
            SELECT event INTO latest_gap FROM containment_audit
                WHERE case_id=cid AND request_id=q.id AND operation_id=g.operation_id
                    AND event IN ('gap_opened','gap_closed')
                ORDER BY id DESC LIMIT 1;
        END IF;
        SELECT * INTO j FROM containment_jobs WHERE job_id=g.job_id;
        SELECT * INTO d FROM containment_decisions WHERE request_id=q.id ORDER BY at DESC LIMIT 1;
        IF kind IN ('done','failed') THEN
            SELECT * INTO STRICT o FROM containment_observations
                WHERE id=(NEW.detail->>'observation_id')::uuid AND operation_id=g.operation_id;
        END IF;
        p:=q.preview->'Input';
        SELECT digest INTO previous_digest FROM containment_audit
            WHERE request_id=q.id AND case_id=cid AND digest IS NOT NULL AND revision=q.revision ORDER BY id DESC LIMIT 1;
        refs:=coalesce(o.report->'EvidenceIDs',q.proposal->'evidence_ids');
        target:=q.proposal#>>'{target,id}';
        rev:=(q.proposal#>>'{target,revision}')::bigint;
        def:=q.proposal->'definition';
        IF kind='proposed' AND q.run_id IS NOT NULL THEN
            -- The leased agent cannot supply its own commitment. Reproduce
            -- ProposalDigest v1 from the locked routing tuple, preserving
            -- Go's field order and the C byte order of the opaque refs.
            SELECT tenant_id INTO STRICT tenant FROM reach_cases WHERE case_id=cid;
            canonical:=format('{"TenantID":%s,"CaseID":"%s","RequestID":"%s","ProposalID":"%s","Revision":%s,"ProposalRevision":1,"Proposal":{"definition":{"kind":%s,"direction":%s,"platform":%s,"version":%s},"target":{"id":%s,"revision":%s,"kind":%s},"reason":%s,"evidence_ids":[%s]%s}}',
                to_json(tenant),cid,q.id,q.run_id,q.revision,def->'kind',def->'direction',def->'platform',def->'version',
                q.proposal#>'{target,id}',rev,q.proposal#>'{target,kind}',q.proposal->'reason',
                (SELECT string_agg(to_json(ref)::text,',' ORDER BY ref COLLATE "C") FROM jsonb_array_elements_text(refs) ref),
                CASE WHEN q.proposal ? 'parent_operation_id' THEN ',"parent_operation_id":'||(q.proposal->'parent_operation_id')::text ELSE '' END);
            previous_digest:=encode(sha256(convert_to('fartex/containment/proposal/v1','UTF8')||
                decode('00','hex')||convert_to(canonical,'UTF8')),'hex');
        END IF;
        IF kind='attested' THEN
            -- A candidate alone establishes nothing. Match the protected
            -- feed's signed report and verdict commitments plus the
            -- ordering and freshness checks used by release_verified.
            SELECT b.terminal INTO proof FROM containment_release_proofs b
                WHERE b.operation_id=o.operation_id AND b.generation=o.generation
                AND b.verdict_digest=o.verdict_digest AND b.report_digest=sha256(convert_to(o.report::text,'UTF8'))
                AND o.lower_us>o.prior_upper AND o.lower_us+300000000>extract(epoch FROM clock_timestamp())*1000000;
            assessment:=CASE
                WHEN o.lower_us<=o.prior_upper THEN 'clock_overlap'
                WHEN o.lower_us+300000000<=extract(epoch FROM clock_timestamp())*1000000 THEN 'stale'
                WHEN proof IS NULL THEN 'verification_incomplete'
                WHEN def->>'direction'='recover' THEN CASE WHEN proof='done' THEN 'recovered' ELSE 'recovery_failed' END
                WHEN proof='done' THEN 'verified' ELSE 'failed' END;
        END IF;
    END IF;
    role_name:=CASE
        WHEN NEW.object_type='containment_dispatch' THEN 'broker'
        WHEN NEW.actor='system' THEN 'system'
        WHEN NEW.object_type='containment_stop' OR NEW.object_type='containment_release' THEN 'operator'
        WHEN kind IN ('done','failed','attested') THEN 'observer'
        WHEN NEW.object_type='containment_job' THEN 'executor'
        WHEN kind IN ('registered','delegated','revoked') THEN 'administrator'
        WHEN NEW.actor=q.run_id::text THEN 'agent'
        WHEN NEW.actor=q.requester_id::text THEN 'requester'
        WHEN kind IN ('approved','refused','cancelled','drift','preview_retired') THEN 'approver'
        ELSE 'operator' END;
    INSERT INTO containment_audit(source_at,source_id,event,actor,actor_role,outcome,cause,
        case_id,request_id,proposal_id,operation_id,parent_operation_id,job_id,session_id,
        target_id,definition,target_revision,revision,digest,policy_digest,authority_revision,
        delegation_revision,stop_generation,lease_generation,evidence_ids,observation_id,reconciliation)
    VALUES(NEW.at,NEW.id,kind,coalesce(who,NEW.actor),role_name,
        CASE WHEN kind IN ('denied','drift','preview_retired','budget_denied') THEN 'refused'
             WHEN kind='done' AND def->>'direction'='recover' THEN 'recovered'
             WHEN kind='failed' AND def->>'direction'='recover' THEN 'recovery_failed'
             WHEN kind='done' THEN 'verified'
             WHEN kind='attested' THEN 'candidate'
             ELSE kind END, NEW.object_id,
        cid,q.id,coalesce(q.run_id,q.id),g.operation_id,q.proposal->>'parent_operation_id',g.job_id,
        CASE WHEN role_name<>'broker' THEN coalesce(sid,(NEW.detail->>'session_id')::uuid,d.session_id,q.session_id) END,
        coalesce(target,NEW.detail->>'target_id'),coalesce(def,NEW.detail->'definition'),rev,q.revision,
        coalesce(encode(d.digest,'hex'),NEW.detail->>'digest',previous_digest),
        (SELECT string_agg(lpad(to_hex(v::integer),2,'0'),'' ORDER BY n)
            FROM jsonb_array_elements_text(p->'PolicyDigest') WITH ORDINALITY AS valueset(v,n)),
        (p->>'AuthorityRevision')::bigint,coalesce((g.binding->>'ApproverDelegationRevision')::bigint,
            q.requester_revision,(NEW.detail->>'revision')::bigint),
        coalesce((NEW.detail->>'generation')::bigint,q.stop_generation),coalesce(nullif(j.lease_generation,0),q.lease_generation),
        refs,coalesce(o.id,(NEW.detail->>'observation_id')::uuid,q.recovery_observation_id),coalesce(o.reconciliation,false));
    IF q.id IS NOT NULL THEN
        -- A broker session opens an independent evidence gap. An acknowledgement,
        -- raw candidate or human release cannot close that gap.
        INSERT INTO containment_audit(source_at,event,actor,actor_role,outcome,cause,case_id,request_id,
            proposal_id,operation_id,parent_operation_id,job_id,session_id,target_id,definition,target_revision,
            revision,digest,policy_digest,authority_revision,delegation_revision,stop_generation,lease_generation,
            evidence_ids,observation_id,reconciliation)
        SELECT h.source_at,e.extra,h.actor,h.actor_role,
            CASE WHEN kind='attested' THEN assessment
                 WHEN e.extra='gap_opened' THEN 'awaiting_independent_observation' ELSE h.outcome END,
            h.source_id::text,cid,q.id,h.proposal_id,g.operation_id,h.parent_operation_id,g.job_id,
            h.session_id,target,def,rev,q.revision,h.digest,h.policy_digest,h.authority_revision,
            h.delegation_revision,h.stop_generation,h.lease_generation,refs,h.observation_id,
            h.reconciliation
        FROM containment_audit h CROSS JOIN LATERAL unnest(CASE
            WHEN kind='dispatch_started' THEN ARRAY['session','gap_opened']
            WHEN kind='attested' AND proof IS NULL AND latest_gap='gap_opened' THEN ARRAY['gap_updated']
            WHEN kind='attested' AND proof IS NULL THEN ARRAY['gap_opened']
            WHEN kind='attested' THEN ARRAY['verified'] ||
                CASE WHEN o.reconciliation THEN ARRAY['reconciled'] ELSE ARRAY[]::text[] END ||
                CASE WHEN latest_gap='gap_opened' AND j.status IN ('done','failed','unresolved_released')
                    THEN ARRAY['gap_closed'] ELSE ARRAY[]::text[] END
            WHEN kind IN ('done','failed') AND latest_gap='gap_opened' THEN ARRAY['gap_closed']
            WHEN kind='proposed' AND def->>'direction'='recover' THEN ARRAY['recovery_requested']
            ELSE ARRAY[]::text[] END) e(extra) WHERE h.source_id=NEW.id;
        INSERT INTO case_events(case_id,type,payload) VALUES(cid,'containment.updated',jsonb_build_object('request_id',q.id));
        -- A reader may see the application but have no recovery right.
        -- Invalidate only the parent ID on changes to its current effect.
        IF def->>'direction'='recover' AND kind IN ('admitted','done','failed','unresolved_released') THEN
            INSERT INTO case_events(case_id,type,payload)
                SELECT cid,'containment.updated',jsonb_build_object('request_id',parent.id)
                FROM containment_grants original JOIN containment_requests parent ON parent.id=original.request_id
                WHERE original.operation_id=q.proposal->>'parent_operation_id' AND parent.case_id=cid;
        END IF;
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER containment_audit_receipt AFTER INSERT ON audit_log
    FOR EACH ROW WHEN (NEW.action LIKE 'containment.%' AND NEW.object_type<>'containment_stop') EXECUTE FUNCTION containment_capture();
CREATE TRIGGER containment_switch_receipt AFTER INSERT ON containment_stop_events
    FOR EACH ROW EXECUTE FUNCTION containment_capture();
CREATE TRIGGER containment_clearance_receipt AFTER INSERT ON containment_clearance_audit
    FOR EACH ROW EXECUTE FUNCTION containment_capture();

-- Keep the original observation and its signed verdict intact. Only the
-- authenticated current-effect read considers a later recovery admission.
-- This check must not depend on the reader's child rights or page boundary.
DO $current_effect$
DECLARE original text:=pg_get_functiondef('containment_observation_view(uuid,text,uuid,bytea)'::regprocedure);
    needle text:=$old$'Reconciliation',h.reconciliation)$old$;
BEGIN
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected observation view'; END IF;
    EXECUTE replace(original,needle,$new$'Reconciliation',h.reconciliation,
        'Superseded',EXISTS(SELECT FROM containment_admissions later
            JOIN containment_grants recovery USING(operation_id,job_id)
            WHERE later.case_id=c AND later.direction='recover'
                AND recovery.binding#>>'{Preview,Input,Proposal,parent_operation_id}'=op))$new$);
END
$current_effect$;

-- Resolve the same session, named membership and grantor as the decision
-- guard. Reading a closed case remains possible. A withdrawn read scope or
-- an unrelated target never grants history or even an event invalidation.
CREATE FUNCTION containment_rights(c uuid,a uuid,token bytea)
RETURNS TABLE(target text,def jsonb,rev bigint,permission text,stamp jsonb)
LANGUAGE sql STABLE AS $$
    SELECT t.target_id,t.definition,t.revision,d.permission,
        jsonb_build_array(ra.fingerprint,s.id,m.human_id,m.expires_at,d,t.revision,t.receipt_id,
            i.scope->'AuthorityRevision',gm.human_id,gm.expires_at)
    FROM sessions s JOIN operators u ON u.id=s.operator_id
    JOIN containment_members m ON m.operator_id=u.id AND m.case_id=c
    JOIN containment_delegations d ON d.case_id=c AND d.operator_id=a
    JOIN containment_targets t ON t.case_id=c AND t.target_id=d.target_id
        AND t.definition=d.definition AND t.class=d.class
    JOIN containment_inventory i ON i.case_id=c AND i.id=t.receipt_id
    JOIN reach_cases rc ON rc.case_id=c AND i.scope->>'TenantID'=rc.tenant_id
    JOIN operators admin ON admin.id=d.granted_by
    JOIN containment_members gm ON gm.case_id=c AND gm.operator_id=d.granted_by
    CROSS JOIN reach_case_access(c,a) ra
    WHERE a=u.id AND s.token_hash=token AND s.revoked_at IS NULL AND u.disabled_at IS NULL
        AND s.created_at<=statement_timestamp() AND ra.registered AND ra.fingerprint<>''
        AND m.named_human AND gm.named_human AND gm.administrator AND admin.disabled_at IS NULL
        AND lower(btrim(u.name,E' \t\n\r\f\013')) NOT IN ('','operator')
        AND lower(btrim(admin.name,E' \t\n\r\f\013')) NOT IN ('','operator',lower(btrim(u.name,E' \t\n\r\f\013')))
        AND NOT EXISTS(SELECT FROM containment_members peer JOIN operators po ON po.id=peer.operator_id
            WHERE peer.case_id=c AND po.id<>a AND lower(btrim(po.name,E' \t\n\r\f\013'))=lower(btrim(u.name,E' \t\n\r\f\013')))
        AND least(s.expires_at,m.expires_at,d.expires_at,gm.expires_at)>statement_timestamp()
        AND i.scope->>'CaseID'=c::text AND i.scope->>'ReadAuthorized'='true' AND i.scope->>'Revoked'='false'
        AND (i.scope->>'AuthorityExpiresAt')::timestamptz>statement_timestamp()
        AND (i.scope->>'CaseExpiresAt')::timestamptz>statement_timestamp()
$$;

-- Opaque inventory and independent custody references do not by themselves
-- grant access to evidence. Ignore malformed and non-UUID references.
CREATE FUNCTION containment_visible_evidence(c uuid, refs jsonb) RETURNS jsonb
LANGUAGE sql STABLE AS $$
    WITH ids AS (
        SELECT CASE WHEN ref ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            THEN ref::uuid END AS id, ord
        FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(refs)='array' THEN refs ELSE '[]' END)
            WITH ORDINALITY AS input(ref,ord)
    )
    SELECT coalesce(jsonb_agg(id ORDER BY ord),'[]'::jsonb)
    FROM ids WHERE id IN (SELECT * FROM reach_evidence_visible(c,ARRAY(SELECT id FROM ids WHERE id IS NOT NULL)))
$$;

-- The only read capability exposed to the API. Each call is one snapshot.
-- The selector is a request ID (or operation ID for history), never a target
-- label. The fingerprint includes all currently effective delegation rows.
CREATE FUNCTION containment_read(c uuid,a uuid,token bytea,mode text,selector text,position_key text,n integer)
RETURNS jsonb LANGUAGE plpgsql STABLE SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE fp text; payload jsonb; rid uuid; login timestamptz;
BEGIN
    IF n NOT BETWEEN 1 AND 101 OR n IS NULL OR token IS NULL OR length(token)<>32 THEN RETURN NULL; END IF;
    SELECT s.created_at INTO login FROM sessions s JOIN operators u ON u.id=s.operator_id
        WHERE s.operator_id=a AND u.disabled_at IS NULL AND s.token_hash=token AND s.revoked_at IS NULL
        AND s.created_at<=statement_timestamp() AND s.expires_at>statement_timestamp()
        AND lower(btrim(u.name,E' \t\n\r\f\013')) NOT IN ('','operator');
    IF login IS NULL THEN RETURN NULL; END IF;
    IF mode='stop' THEN
        IF EXISTS(SELECT FROM containment_stop_operators WHERE operator_id=a AND expires_at>statement_timestamp()
            AND incarnation=credential_broker_incarnation() AND (can_stop OR can_rearm)) THEN
            RETURN jsonb_build_object('Login',login);
        END IF;
        RETURN NULL;
    ELSIF mode='admin' THEN
        IF EXISTS(SELECT FROM containment_members m CROSS JOIN reach_case_access(c,a) ra
            WHERE m.case_id=c AND m.operator_id=a AND m.named_human AND m.administrator
            AND m.expires_at>statement_timestamp() AND ra.registered AND ra.fingerprint<>'') THEN
            RETURN jsonb_build_object('Login',login);
        END IF;
        RETURN NULL;
    END IF;
    SELECT encode(sha256(convert_to(jsonb_agg(r.stamp ORDER BY r.target,r.def,r.permission)::text,'UTF8')),'hex')
        INTO fp FROM containment_rights(c,a,token) r;
    IF fp IS NULL THEN RETURN NULL; END IF;
    IF mode='scope' THEN
        RETURN jsonb_build_object('Login',login,'Scope',fp);
    ELSIF mode='proposal' THEN
        IF NOT EXISTS(SELECT FROM containment_rights(c,a,token) r
            WHERE r.permission='request' AND r.target=selector::jsonb->>'id'
                AND r.def=selector::jsonb->'definition') THEN RETURN NULL; END IF;
    ELSIF mode='choices' THEN
        SELECT jsonb_agg(x ORDER BY x."Key") INTO payload FROM (
            SELECT DISTINCT i.id::text AS "Key",i.scope->'Target' AS "Target",r.def AS "Definition",
                containment_visible_evidence(c,i.observed->'EvidenceIDs') AS "EvidenceIDs"
            FROM containment_rights(c,a,token) r JOIN containment_targets t
                ON t.case_id=c AND t.target_id=r.target AND t.definition=r.def
            JOIN containment_inventory i ON t.receipt_id=i.id
            JOIN containment_admission_profiles ap ON ap.receipt=i.receipt AND ap.incarnation=credential_broker_incarnation()
            WHERE r.permission='request' AND i.id::text>position_key AND t.qualification=i.receipt
                AND t.observer=i.observer AND t.identity_binding=i.observed->'Identity'
                AND i.scope->>'Verified'='true' AND i.scope->>'Connected'='true'
                AND i.scope->'Definition'=r.def AND i.scope#>>'{Target,id}'=r.target
                AND (i.scope#>>'{Target,revision}')::bigint=r.rev
                AND least((i.scope->>'IdentityExpiresAt')::timestamptz,(i.scope->>'CredentialExpiresAt')::timestamptz,
                    (i.protection->>'ValidUntil')::timestamptz)>statement_timestamp()
            ORDER BY "Key" LIMIT n
        ) x;
    ELSIF mode IN ('history','event') THEN
        SELECT q.id INTO rid FROM containment_requests q LEFT JOIN containment_grants g ON g.request_id=q.id
        WHERE q.case_id=c AND (q.id::text=selector OR (mode='history' AND g.operation_id=selector))
            AND EXISTS(SELECT FROM containment_rights(c,a,token) r WHERE r.target=q.proposal#>>'{target,id}'
                AND r.def=q.proposal->'definition' AND r.rev=(q.proposal#>>'{target,revision}')::bigint);
        IF rid IS NULL THEN RETURN NULL; END IF;
        IF mode='history' THEN
            SELECT jsonb_agg(jsonb_build_object('ID',h.id,'At',h.at,'Event',h.event,
                'Actor',CASE WHEN h.actor_role IN ('executor','observer','broker') THEN h.actor_role ELSE h.actor END,
                'Role',h.actor_role,'Outcome',h.outcome,'RequestID',h.request_id,'OperationID',h.operation_id,
                'ParentOperationID',h.parent_operation_id,'Revision',h.revision,'TargetRevision',h.target_revision,
                'AuthorityRevision',h.authority_revision,'Digest',h.digest,'PolicyDigest',h.policy_digest,
                'EvidenceIDs',containment_visible_evidence(c,h.evidence_ids),'Reconciliation',h.reconciliation) ORDER BY h.id)
                INTO payload FROM containment_audit h WHERE h.case_id=c AND h.request_id=rid;
        END IF;
    ELSIF mode IN ('views','request') THEN
        -- Resolve only this bounded, already-authorized page. The current
        -- effect and the parent/child relationship use the same snapshot.
        SELECT jsonb_agg(to_jsonb(x)||jsonb_build_object('Observation',
            CASE WHEN mode='views' AND x."HasObservation" THEN (
                SELECT jsonb_build_object('Facts',o.facts,'Raw',o.candidate,'At',o.assessed,'Digest',encode(o.digest,'hex'))
                FROM containment_observation_view(c,x."OperationID",a,token) o
            ) END) ORDER BY x."Key") INTO payload FROM (
            SELECT q.id::text AS "Key",q.proposal AS "Proposal",q.preview AS "Preview",
                q.requester_id AS "Requester",coalesce(q.run_id,q.id) AS "ProposalID",
                q.revision AS "Revision",rc.tenant_id AS "Tenant",g.operation_id AS "OperationID",
                auth.permissions AS "Permissions",CASE WHEN mode='request' AND q.requester_id=a
                    AND 'request'=ANY(auth.permissions) THEN i.observed END AS "Observed",
                CASE WHEN j.status='unresolved_released' THEN 'unknown'
                     WHEN dr.operation_id IS NOT NULL THEN 'acknowledged'
                     WHEN ds.operation_id IS NOT NULL THEN 'dispatched'
                     WHEN j.status='admitted' THEN 'verifying'
                     WHEN q.status='cancelled' AND EXISTS(SELECT FROM containment_audit h WHERE h.request_id=q.id AND h.event='expired') THEN 'expired'
                     WHEN q.status='cancelled' THEN 'stopped'
                     WHEN q.status IN ('approved','awaiting_approval') AND
                         (q.preview#>>'{Input,ApprovalExpiresAt}')::timestamptz<=statement_timestamp() THEN 'expired'
                     ELSE q.status END AS "State",
                EXISTS(SELECT FROM containment_observations o WHERE o.operation_id=g.operation_id) AS "HasObservation",
                EXISTS(SELECT FROM containment_rights(c,a,token) rr WHERE rr.target=t.target_id AND rr.permission='request'
                    AND rr.def=jsonb_set(t.definition,'{direction}','"recover"') AND t.definition->>'direction'='apply'
                    AND EXISTS(SELECT FROM containment_clearances l WHERE l.case_id=c AND l.operation_id=g.operation_id
                        AND l.recovery_receipt_id IS NOT NULL
                        AND NOT EXISTS(SELECT FROM containment_requests child
                            WHERE child.case_id=c AND child.proposal->>'parent_operation_id'=g.operation_id
                                AND child.recovery_receipt_id IS NOT NULL AND (
                                    (child.recovery_retired_at IS NULL AND child.status IN ('proposed','awaiting_approval','approved')
                                        -- Task 9 retires an expired queued grant when a fresh receipt is presented.
                                        AND NOT (child.status='approved' AND EXISTS(
                                            SELECT FROM containment_grants prior JOIN containment_jobs pending USING(job_id)
                                            WHERE prior.request_id=child.id AND pending.status='queued'
                                                AND prior.expires_at<=statement_timestamp())))
                                    OR (child.recovery_receipt_id=l.recovery_receipt_id AND EXISTS(
                                        SELECT FROM containment_grants used WHERE used.request_id=child.id)))))) AS "CanRecover"
            FROM containment_requests q JOIN reach_cases rc ON rc.case_id=q.case_id
            JOIN containment_targets t ON t.case_id=q.case_id AND t.target_id=q.proposal#>>'{target,id}'
                AND t.definition=q.proposal->'definition' AND t.revision=(q.proposal#>>'{target,revision}')::bigint
            JOIN containment_inventory i ON i.id=t.receipt_id
            JOIN LATERAL (SELECT array_agg(r.permission) permissions FROM containment_rights(c,a,token) r
                WHERE r.target=t.target_id AND r.def=t.definition) auth ON auth.permissions IS NOT NULL
            LEFT JOIN containment_grants g ON g.request_id=q.id LEFT JOIN containment_jobs j USING(job_id)
            LEFT JOIN containment_dispatches ds ON ds.operation_id=g.operation_id
            LEFT JOIN containment_dispatch_receipts dr ON dr.operation_id=g.operation_id
            WHERE q.case_id=c AND q.id::text>position_key AND (mode='views' OR q.id::text=selector)
            ORDER BY q.id::text LIMIT n
        ) x;
        IF mode='request' AND payload IS NULL THEN RETURN NULL; END IF;
    ELSE RETURN NULL;
    END IF;
    RETURN jsonb_build_object('Scope',fp,'Login',login,'Rows',coalesce(payload,'[]'::jsonb));
END
$$;

-- One rotating counter per known operator. Unknown or out-of-scope case
-- identifiers must never be persisted, even as a cause or counter key.
CREATE TABLE containment_refusal_counts (
    operator_id uuid PRIMARY KEY REFERENCES operators,
    bucket timestamptz NOT NULL, attempts bigint NOT NULL CHECK (attempts>0)
);
REVOKE ALL ON containment_refusal_counts FROM PUBLIC;
CREATE FUNCTION containment_refusal(c uuid,a uuid,token bytea) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE sid uuid; stamp timestamptz; minute_start timestamptz;
BEGIN
    IF current_setting('transaction_isolation')<>'read committed' THEN RETURN; END IF;
    -- Serialize the existence check and insert for concurrent sessions of
    -- the same operator without taking a lock on an arbitrary URL's case.
    SELECT s.id INTO sid FROM sessions s JOIN operators u ON u.id=s.operator_id
        WHERE s.operator_id=a AND s.token_hash=token AND s.revoked_at IS NULL AND u.disabled_at IS NULL
            AND s.expires_at>clock_timestamp() AND s.created_at<=clock_timestamp() AND c IS NOT NULL
        FOR NO KEY UPDATE OF u FOR SHARE OF s;
    IF NOT FOUND THEN RETURN; END IF;
    stamp:=clock_timestamp();
    minute_start:=date_trunc('minute',stamp);
    IF NOT EXISTS(SELECT FROM containment_members m WHERE m.case_id=c AND m.operator_id=a
        AND m.named_human AND m.expires_at>stamp FOR SHARE) THEN
        INSERT INTO containment_refusal_counts AS r VALUES(a,minute_start,1)
        ON CONFLICT(operator_id) DO UPDATE SET bucket=excluded.bucket,
            attempts=CASE WHEN r.bucket=excluded.bucket THEN least(r.attempts,2147483646)+1 ELSE 1 END;
        RETURN;
    END IF;
    IF NOT EXISTS(SELECT FROM containment_audit WHERE event='scope_denied' AND case_id=c
        AND actor=a::text AND source_at>=minute_start) THEN
        INSERT INTO containment_audit(source_at,event,actor,actor_role,outcome,cause,session_id,case_id)
            VALUES(stamp,'scope_denied',a::text,'operator','refused',c::text,sid,c);
    END IF;
END
$$;
-- Repair uses the switch's existing, generation-bound two-person review.
-- It never executes the rearm branch or advances a fence. A proposal is
-- valid only for the phase recorded in its immutable switch receipt.
ALTER TABLE containment_stop_events DROP CONSTRAINT containment_stop_events_phase_check,
    ADD CHECK (phase IN ('stop','propose_rearm','rearm','propose_audit_repair','audit_repair'));
CREATE UNIQUE INDEX containment_audit_stop_cause ON containment_audit(cause) WHERE event='stop';
CREATE OR REPLACE FUNCTION containment_stop(actor uuid, token bytea, reauth timestamptz, expected bigint, phase text, proposal text)
RETURNS TABLE(active boolean,generation bigint,proposal_id text)
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE live text:=credential_broker_incarnation(); prior containment_rearms%ROWTYPE;
    person record; review containment_reviews%ROWTYPE; p uuid; stamp timestamptz; receipt uuid:=gen_random_uuid();
    confirming boolean:=phase IN ('rearm','audit_repair');
    repair boolean:=phase IN ('propose_audit_repair','audit_repair');
BEGIN
    IF coalesce(nullif(current_setting('role'),'none'),session_user)<>'fartex_api'
        OR current_setting('transaction_isolation')<>'read committed'
        OR (phase IN ('stop','propose_rearm','rearm','propose_audit_repair','audit_repair') AND
            confirming=(coalesce(proposal,'')<>'')) IS NOT TRUE THEN
        RAISE EXCEPTION 'invalid stop decision' USING ERRCODE='42501';
    END IF;
    SELECT s.active,s.generation INTO STRICT active,generation FROM containment_stop_state s
        WHERE s.generation=expected AND s.incarnation=live AND s.active=(phase<>'stop')
            AND (phase='stop' OR s.audit_pending=repair) FOR NO KEY UPDATE;
    IF phase<>'stop' THEN
        PERFORM FROM containment_control ORDER BY tenant_id FOR UPDATE;
    END IF;
    IF confirming THEN
        SELECT * INTO STRICT prior FROM containment_rearms r WHERE r.id::text=proposal
            AND r.generation=expected AND r.incarnation=live AND r.operator_id<>actor
            AND EXISTS (SELECT FROM containment_stop_events e WHERE e.proposal_id=r.id
                AND e.actor_id=r.operator_id AND e.generation=expected AND e.incarnation=live
                AND e.phase=CASE WHEN repair THEN 'propose_audit_repair' ELSE 'propose_rearm' END);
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
    IF confirming THEN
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
        OR (confirming AND prior.expires_at<=stamp) THEN
        RAISE EXCEPTION 'stop authority unavailable' USING ERRCODE='42501';
    END IF;
    proposal_id:='';
    IF phase IN ('propose_rearm','propose_audit_repair') THEN
        p:=gen_random_uuid();
        INSERT INTO containment_rearms VALUES (p,expected,actor,person.human_id,person.sid,live,
            least(person.expires_at,person.session_until,person.created_at+interval '5 minutes',review.expires_at));
        proposal_id:=p::text;
    ELSIF repair THEN
        -- Replay every missing stop from the immutable switch ledger,
        -- preserving original attribution and occurrence time. A failed
        -- replay or vote receipt rolls back the marker change as well.
        INSERT INTO containment_audit(source_at,event,actor,actor_role,outcome,cause,stop_generation,reconciliation)
            SELECT e.at,'stop',e.actor_id::text,'operator','stop',e.id::text,e.generation,true
            FROM containment_stop_events e WHERE e.phase='stop' AND NOT EXISTS (
                SELECT FROM containment_audit h WHERE h.event='stop' AND h.cause=e.id::text)
            ORDER BY e.at,e.id;
        IF EXISTS (SELECT FROM containment_stop_events e WHERE e.phase='stop' AND NOT EXISTS (
            SELECT FROM containment_audit h WHERE h.event='stop' AND h.cause=e.id::text
                AND h.actor=e.actor_id::text AND h.source_at=e.at AND h.stop_generation=e.generation)) THEN
            RAISE EXCEPTION 'stop receipt reconciliation incomplete' USING ERRCODE='42501';
        END IF;
        UPDATE containment_stop_state SET audit_pending=false;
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

DO $paths$
DECLARE s name:=current_schema(); f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY['containment_capture()'::regprocedure,'containment_rights(uuid,uuid,bytea)'::regprocedure,
        'containment_read(uuid,uuid,bytea,text,text,text,integer)'::regprocedure,
        'containment_visible_evidence(uuid,jsonb)'::regprocedure,
        'containment_stop(uuid,bytea,timestamptz,bigint,text,text)'::regprocedure,
        'containment_refusal(uuid,uuid,bytea)'::regprocedure]
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;
GRANT EXECUTE ON FUNCTION containment_read(uuid,uuid,bytea,text,text,text,integer),
    containment_refusal(uuid,uuid,bytea) TO fartex_api;

-- Neither the initial investigator version nor its subsequent change feed
-- should reveal a restricted invalidation. Keep the existing run checks.
CREATE OR REPLACE FUNCTION legacy_events(run uuid) RETURNS TABLE(id bigint,case_id uuid,changed boolean)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT e.id,e.case_id,e.type NOT LIKE 'agent.%' FROM case_events e JOIN legacy_cases(run) c ON c.id=e.case_id
    WHERE NOT c.model_restricted AND e.type NOT LIKE 'containment.%'
$$;

CREATE OR REPLACE FUNCTION legacy_lock_case(run uuid, target uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    PERFORM 1 FROM cases c JOIN agent_runs r ON r.case_id=c.id
        WHERE r.id=run AND c.id=target FOR UPDATE OF c;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'run does not belong to case' USING ERRCODE='insufficient_privilege';
    END IF;
    RETURN (SELECT COALESCE(max(e.id),0) FROM case_events e JOIN agent_runs r ON r.case_id=e.case_id
        WHERE r.id=run AND r.status='queued' AND e.case_id=target AND e.type NOT LIKE 'containment.%');
END
$$;

-- An idle executor must never hold the switch's journal lock. Each of the
-- two chains has a head to serialize appends and detect missing tails.
-- A hash chain checks consistency. Backup authentication remains separate.
ALTER TABLE containment_audit
    ADD COLUMN is_switch boolean NOT NULL,
    ADD COLUMN prev_hash bytea NOT NULL CHECK (octet_length(prev_hash)=32),
    ADD COLUMN row_hash bytea NOT NULL CHECK (octet_length(row_hash)=32);
CREATE TABLE containment_audit_head (
    is_switch boolean PRIMARY KEY,
    tip bytea NOT NULL CHECK (octet_length(tip)=32)
);
INSERT INTO containment_audit_head VALUES
    (false,decode(repeat('00',32),'hex')), (true,decode(repeat('00',32),'hex'));
REVOKE ALL ON containment_audit_head FROM PUBLIC;

-- Canonical row bytes are PostgreSQL 17 JSONB text in UTF-8, with both
-- timestamps rendered in UTC. Include nulls and every non-link column.
CREATE FUNCTION containment_audit_digest(receipt jsonb, prior bytea) RETURNS bytea
LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT sha256(prior || convert_to((receipt-'prev_hash'-'row_hash')::text,'UTF8'))
$$;

CREATE FUNCTION containment_audit_link() RETURNS trigger
LANGUAGE plpgsql SET timezone='UTC' AS $$
BEGIN
    NEW.is_switch:=NEW.event IN ('stop','propose_rearm','rearm','propose_audit_repair','audit_repair');
    -- Allocate the shared ID only after locking this chain. IDs order
    -- links within a chain, independently of commits on the other chain.
    SELECT tip INTO STRICT NEW.prev_hash FROM containment_audit_head WHERE is_switch=NEW.is_switch FOR UPDATE;
    NEW.id:=nextval('containment_audit_id_seq');
    NEW.row_hash:=containment_audit_digest(to_jsonb(NEW),NEW.prev_hash);
    UPDATE containment_audit_head SET tip=NEW.row_hash WHERE is_switch=NEW.is_switch;
    RETURN NEW;
END
$$;
CREATE TRIGGER containment_audit_chain BEFORE INSERT ON containment_audit
    FOR EACH ROW EXECUTE FUNCTION containment_audit_link();

CREATE FUNCTION containment_audit_valid() RETURNS boolean
LANGUAGE sql STABLE SET timezone='UTC' AS $$
    SELECT (
        SELECT count(*)=2 FROM containment_audit_head h WHERE h.tip=coalesce(
            (SELECT a.row_hash FROM containment_audit a WHERE a.is_switch=h.is_switch ORDER BY a.id DESC LIMIT 1),
            decode(repeat('00',32),'hex'))
    ) AND NOT EXISTS (
        SELECT FROM (
            SELECT a.prev_hash,a.row_hash,containment_audit_digest(to_jsonb(a),a.prev_hash) AS expected,
                lag(a.row_hash,1,decode(repeat('00',32),'hex')) OVER (PARTITION BY a.is_switch ORDER BY a.id) AS prior
            FROM containment_audit a
        ) links WHERE prev_hash IS DISTINCT FROM prior OR row_hash IS DISTINCT FROM expected
    )
$$;

DO $chain_paths$
DECLARE s name:=current_schema(); f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY['legacy_events(uuid)'::regprocedure,'legacy_lock_case(uuid,uuid)'::regprocedure,
        'containment_audit_digest(jsonb,bytea)'::regprocedure,'containment_audit_link()'::regprocedure,
        'containment_audit_valid()'::regprocedure]
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$chain_paths$;
