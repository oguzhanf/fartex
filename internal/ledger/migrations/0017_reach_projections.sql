-- Task 7 reads do not grant either service access to the source registry or
-- brokered custody tables. Owner-managed delegation remains the authority.
CREATE FUNCTION reach_read_memberships(p_case uuid, p_actor uuid)
RETURNS SETOF reach_memberships LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT m.* FROM reach_memberships m
    JOIN reach_targets t USING (case_id,target_id,profile_id)
    JOIN reach_cases c USING (case_id)
    WHERE m.case_id=p_case AND m.actor_id=p_actor AND (m.can_request OR m.can_approve)
        AND t.authority->'scope'->>'case_id'=c.case_id::text
        AND t.authority->'scope'->>'tenant_id'=c.tenant_id
        AND t.authority->'scope'->'policy_revision'=to_jsonb(c.policy_revision)
        AND t.authority->'scope'->'target'->>'id'=t.target_id
        AND t.authority->'scope'->'target'->>'profile_id'=t.profile_id
        AND m.operation=t.authority->'scope'->'target'->>'operation'
$$;

CREATE FUNCTION reach_case_access(p_case uuid, p_actor uuid)
RETURNS TABLE(registered boolean, fingerprint text) LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT EXISTS (SELECT 1 FROM reach_cases WHERE case_id=p_case),
        COALESCE(encode(sha256(convert_to((SELECT jsonb_agg(jsonb_build_array(m,t.authority) ORDER BY m.target_id,m.profile_id)::text
            FROM reach_read_memberships(p_case,p_actor) m JOIN reach_targets t USING (case_id,target_id,profile_id))
            || (SELECT to_jsonb(c)::text FROM reach_cases c WHERE case_id=p_case),'UTF8')),'hex'),'')
$$;

CREATE FUNCTION reach_read_targets(p_case uuid, p_actor uuid)
RETURNS TABLE(tenant_id text, policy_revision bigint, authority jsonb, can_request boolean, can_approve boolean)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT c.tenant_id,c.policy_revision,t.authority,m.can_request,m.can_approve
    FROM reach_read_memberships(p_case,p_actor) m
    JOIN reach_targets t USING (case_id,target_id,profile_id)
    JOIN reach_cases c USING (case_id)
    ORDER BY m.target_id,m.profile_id
    LIMIT 100
$$;

CREATE FUNCTION reach_agent_lease(p_run uuid, p_actor uuid, p_worker text, p_generation integer)
RETURNS TABLE(case_id uuid, actor_id uuid, worker text, generation integer)
LANGUAGE sql VOLATILE SECURITY DEFINER AS $$
    SELECT r.case_id,r.reach_requester_id,j.locked_by,j.attempts
    FROM agent_runs r JOIN jobs j ON j.case_id=r.case_id AND j.kind='agents.investigate'
        AND j.payload->>'run_id'=r.id::text
    WHERE r.id=p_run AND r.reach_requester_id IS NOT NULL
        AND r.status IN ('queued','running') AND r.stop_requested_at IS NULL
        AND j.status='running' AND j.locked_by<>'' AND j.attempts=1
        AND j.locked_at>clock_timestamp()-interval '45 seconds'
        AND (p_actor IS NULL OR (r.status='running' AND r.reach_requester_id=p_actor AND j.locked_by=p_worker AND j.attempts=p_generation))
    ORDER BY j.id
    LIMIT 1
$$;

CREATE FUNCTION reach_read_agent_targets(p_run uuid, p_actor uuid, p_worker text, p_generation integer,
    p_target text, p_profile text)
RETURNS TABLE(tenant_id text, policy_revision bigint, authority jsonb, can_request boolean, can_approve boolean)
LANGUAGE sql VOLATILE SECURITY DEFINER AS $$
    SELECT c.tenant_id,c.policy_revision,
        CASE WHEN p_target IS NOT NULL THEN t.authority
            ELSE jsonb_build_object('scope',jsonb_build_object('target',jsonb_build_object('id',m.target_id,'profile_id',m.profile_id,
                'revision',t.authority->'scope'->'target'->'revision','profile_revision',t.authority->'scope'->'target'->'profile_revision',
                'credential_revision',t.authority->'scope'->'target'->'credential_revision'))) END,
        true,false
    FROM reach_agent_lease(p_run,p_actor,p_worker,p_generation) live
    JOIN cases k ON k.id=live.case_id AND k.status<>'closed'
    JOIN reach_cases c ON c.case_id=live.case_id
    CROSS JOIN LATERAL reach_read_memberships(live.case_id,live.actor_id) m
    JOIN reach_targets t ON t.case_id=m.case_id AND t.target_id=m.target_id AND t.profile_id=m.profile_id
    WHERE p_actor IS NOT NULL AND m.can_request AND c.policy_revision=1
        AND t.authority->'identity_verified'='true'::jsonb
        AND (t.authority->'scope'->>'expires_at')::timestamptz>clock_timestamp()
        AND m.target_id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$'
        AND m.profile_id ~ '^brokered:[a-z0-9][a-z0-9_-]{0,63}$'
        AND (p_target IS NULL OR (m.target_id=p_target AND m.profile_id=p_profile))
    ORDER BY m.target_id,m.profile_id
    LIMIT 100
$$;

CREATE FUNCTION reach_read_requests(p_case uuid, p_actor uuid, p_request uuid, p_collection uuid)
RETURNS TABLE(id uuid,revision bigint,scope jsonb,requester_id uuid,run_id uuid,reason text,source_owner text,at timestamptz,
    state text,collection_id uuid,job_status text,outcome_status text,coverage jsonb,evidence jsonb,
    can_request boolean, can_approve boolean)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT q.id,q.revision,(q.scope - 'target'::text) || jsonb_build_object('target',
        (q.scope->'target') - ARRAY['destination','peer','credential_binding','credential_revision']::text[]),
        q.requester_id,q.run_id,q.reason,q.source_owner,q.at,COALESCE(stopped.kind,d.kind,'pending'),d.collection_id,
        CASE WHEN j.status IN ('queued','running','done','failed') THEN j.status ELSE '' END,
        COALESCE(o.status,''),
        CASE WHEN projection.coverage->>'state' IN ('unknown','partial','verified') THEN jsonb_build_object(
            'state',projection.coverage->>'state','window_start',projection.coverage->'window_start',
            'window_end',projection.coverage->'window_end','gaps',projection.coverage->'gaps') END,
        COALESCE((SELECT jsonb_agg(receipts ORDER BY receipts.id) FROM (
            SELECT bo.id,ba.size_bytes FROM brokered_objects bo JOIN brokered_artifacts ba ON ba.id=bo.artifact_id
            WHERE bo.collection_id=d.collection_id AND ba.case_id=q.case_id AND NOT ba.restricted
            ORDER BY bo.id LIMIT 100) receipts),'[]'::jsonb),m.can_request,m.can_approve
    FROM reach_requests q
    JOIN reach_cases c ON c.case_id=q.case_id AND c.tenant_id=q.scope->>'tenant_id'
    JOIN reach_read_memberships(p_case,p_actor) m ON m.case_id=q.case_id
        AND m.target_id=q.scope->'target'->>'id' AND m.profile_id=q.scope->'target'->>'profile_id'
        AND m.operation=q.scope->'target'->>'operation'
    LEFT JOIN reach_decisions d ON d.request_id=q.id AND d.kind IN ('approved','denied')
    LEFT JOIN reach_decisions stopped ON stopped.request_id=q.id AND stopped.kind='revoked'
    LEFT JOIN jobs j ON j.id=d.job_id AND j.case_id=q.case_id
    LEFT JOIN brokered_outcomes o ON o.collection_id=d.collection_id
    LEFT JOIN LATERAL (SELECT COALESCE(
        (convert_from(decode(o.receipt->>'payload','base64'),'UTF8')::jsonb)->'coverage',
        (SELECT b.checkpoint->'coverage' FROM brokered_checkpoints b
          WHERE b.collection_id=d.collection_id ORDER BY b.id DESC LIMIT 1)) AS coverage) projection ON true
    WHERE q.case_id=p_case AND (p_request IS NULL OR q.id=p_request)
        AND (p_collection IS NULL OR d.collection_id=p_collection)
    ORDER BY q.at DESC,q.id DESC
    LIMIT 100
$$;

CREATE FUNCTION reach_emit_pending() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    INSERT INTO case_events(case_id,at,type,payload)
        VALUES (NEW.case_id,NEW.at,'reach.pending',jsonb_build_object('request_id',NEW.id));
    RETURN NEW;
END
$$;

CREATE TRIGGER reach_request_pending AFTER INSERT ON reach_requests
    FOR EACH ROW EXECUTE FUNCTION reach_emit_pending();

-- None of the brokered originals currently has model-processing permission.
-- An existing legacy copy of the same bytes inherits that exclusion in this
-- case. Keep excluded lineage out of both direct reads and aggregate results.
CREATE VIEW agent_model_evidence AS
    SELECT e.id,e.case_id,e.event_log,e.added_at,e.collected_at,
        CASE WHEN c.case_id IS NULL THEN e.sha256 ELSE '' END AS sha256,e.size_bytes,
        CASE WHEN c.case_id IS NULL THEN e.kind ELSE 'file' END AS kind,
        CASE WHEN c.case_id IS NULL THEN e.original_name ELSE '' END AS original_name
    FROM evidence e LEFT JOIN reach_cases c ON c.case_id=e.case_id
    WHERE NOT EXISTS (SELECT 1 FROM brokered_artifacts a WHERE a.case_id=e.case_id AND a.sha256=e.sha256);

CREATE FUNCTION reach_evidence_visible(p_case uuid, p_ids uuid[]) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT e.id FROM agent_model_evidence e WHERE e.case_id=p_case AND e.id=ANY(p_ids)
$$;

CREATE VIEW agent_model_findings AS
    SELECT f.id,f.case_id,CASE WHEN c.case_id IS NULL THEN f.ref END AS ref,f.kind,f.severity,f.certainty,f.occurred_at,f.host_entity_id,f.evidence_id,
        f.first_seen,f.last_seen,f.occurrence_count,f.host_mismatch,f.created_at,
        CASE WHEN c.case_id IS NULL THEN f.title ELSE '' END AS title,
        CASE WHEN c.case_id IS NULL THEN f.summary ELSE '' END AS summary,
        CASE WHEN c.case_id IS NULL THEN f.rule_id END AS rule_id,
        CASE WHEN c.case_id IS NULL THEN f.tactics ELSE '{}'::text[] END AS tactics,
        CASE WHEN c.case_id IS NULL THEN f.techniques ELSE '{}'::text[] END AS techniques
    FROM findings f LEFT JOIN reach_cases c ON c.case_id=f.case_id
    WHERE (f.evidence_id IS NULL OR EXISTS (SELECT 1 FROM agent_model_evidence e WHERE e.id=f.evidence_id AND e.case_id=f.case_id))
        AND (f.run_id IS NULL OR EXISTS (SELECT 1 FROM detection_runs d JOIN agent_model_evidence e ON e.id=d.evidence_id
            WHERE d.id=f.run_id AND d.case_id=f.case_id AND e.case_id=f.case_id))
        AND NOT EXISTS (SELECT 1 FROM finding_evidence fe WHERE fe.finding_id=f.id AND NOT EXISTS
            (SELECT 1 FROM agent_model_evidence e WHERE e.id=fe.evidence_id AND e.case_id=f.case_id))
        AND NOT EXISTS (SELECT 1 FROM finding_occurrences o WHERE o.finding_id=f.id AND NOT EXISTS
            (SELECT 1 FROM agent_model_evidence e WHERE e.id=o.evidence_id AND e.case_id=f.case_id));

CREATE VIEW agent_model_occurrences AS
    SELECT o.id,o.finding_id,o.case_id,o.evidence_id,o.event_id,o.record_id,o.happened_at,
        CASE WHEN c.case_id IS NULL THEN o.channel ELSE '' END AS channel,
        CASE WHEN c.case_id IS NULL THEN o.time_as_claimed END AS time_as_claimed,
        CASE WHEN c.case_id IS NULL THEN o.fields ELSE '{}'::jsonb END AS fields
    FROM finding_occurrences o LEFT JOIN reach_cases c ON c.case_id=o.case_id
    JOIN agent_model_findings f ON f.id=o.finding_id AND f.case_id=o.case_id
    JOIN agent_model_evidence e ON e.id=o.evidence_id AND e.case_id=o.case_id;

CREATE VIEW agent_model_entities AS
    SELECT n.id,n.case_id,n.kind,n.first_seen,n.last_seen,
        CASE WHEN c.case_id IS NULL THEN n.display ELSE '' END AS display,
        CASE WHEN c.case_id IS NULL THEN n.attrs ELSE '{}'::jsonb END AS attrs
    FROM entities n LEFT JOIN reach_cases c ON c.case_id=n.case_id
    WHERE NOT EXISTS (SELECT 1 FROM findings f WHERE f.case_id=n.case_id
        AND (f.host_entity_id=n.id OR EXISTS (SELECT 1 FROM finding_entities fe WHERE fe.finding_id=f.id AND fe.entity_id=n.id))
        AND NOT EXISTS (SELECT 1 FROM agent_model_findings permitted WHERE permitted.id=f.id))
        AND NOT EXISTS (SELECT 1 FROM edges edge JOIN edge_sources s ON s.edge_id=edge.id
            WHERE edge.case_id=n.case_id AND (edge.src_entity_id=n.id OR edge.dst_entity_id=n.id)
                AND NOT EXISTS (SELECT 1 FROM agent_model_evidence e WHERE e.id=s.evidence_id AND e.case_id=n.case_id));

CREATE VIEW agent_model_edges AS
    SELECT edge.id,edge.case_id,edge.src_entity_id,edge.dst_entity_id,edge.kind,edge.certainty,edge.count,edge.first_seen,edge.last_seen
    FROM edges edge JOIN agent_model_entities src ON src.id=edge.src_entity_id AND src.case_id=edge.case_id
    JOIN agent_model_entities dst ON dst.id=edge.dst_entity_id AND dst.case_id=edge.case_id;

CREATE VIEW agent_model_analyses AS
    SELECT d.case_id,d.status FROM detection_runs d JOIN agent_model_evidence e ON e.id=d.evidence_id AND e.case_id=d.case_id;

CREATE VIEW agent_model_collections AS
    SELECT c.id,c.case_id,c.endpoint_id,c.status,c.requested_at,c.started_at,c.finished_at,
        CASE WHEN r.case_id IS NULL THEN c.profile ELSE '' END AS profile,
        CASE WHEN r.case_id IS NULL THEN e.hostname ELSE '' END AS hostname,
        CASE WHEN r.case_id IS NULL THEN e.os ELSE '' END AS os,
        CASE WHEN r.case_id IS NULL THEN c.message ELSE '' END AS message,
        CASE WHEN r.case_id IS NULL THEN c.stats ELSE '{}'::jsonb END AS stats
    FROM collections c JOIN endpoints e ON e.id=c.endpoint_id
    LEFT JOIN reach_cases r ON r.case_id=c.case_id
    WHERE NOT EXISTS (SELECT 1 FROM reach_targets t WHERE t.enrolled_endpoint_id=c.endpoint_id)
        AND NOT EXISTS (SELECT 1 FROM collection_files f WHERE f.collection_id=c.id AND f.evidence_id IS NOT NULL
            AND NOT EXISTS (SELECT 1 FROM agent_model_evidence permitted WHERE permitted.id=f.evidence_id AND permitted.case_id=c.case_id));

CREATE VIEW agent_model_cases AS
    SELECT c.id,c.ref,c.status,c.created_at,(r.case_id IS NOT NULL) AS model_restricted,
        CASE WHEN r.case_id IS NULL THEN c.title ELSE '' END AS title,
        encode(sha256(convert_to(jsonb_build_array(r.case_id IS NOT NULL,
            (SELECT count(*) FROM brokered_artifacts a WHERE a.case_id=c.id),
            (SELECT string_agg(DISTINCT t.enrolled_endpoint_id::text,',' ORDER BY t.enrolled_endpoint_id::text)
             FROM collections col JOIN reach_targets t ON t.enrolled_endpoint_id=col.endpoint_id WHERE col.case_id=c.id)
        )::text,'UTF8')),'hex') AS projection_epoch
    FROM cases c LEFT JOIN reach_cases r ON r.case_id=c.id;

-- The existing trigger still validates note shape and same-case ownership.
-- Validate here too so a direct runtime INSERT cannot cite excluded lineage.
CREATE FUNCTION agent_model_check_citations() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    item jsonb;
    permitted boolean;
BEGIN
    IF session_user <> 'fartex_agents' THEN
        RETURN NEW;
    END IF;
    FOR item IN SELECT value FROM jsonb_array_elements(NEW.citations) LOOP
        permitted := CASE item->>'kind'
            WHEN 'evidence' THEN EXISTS (SELECT 1 FROM agent_model_evidence WHERE case_id=NEW.case_id AND id=(item->>'id')::uuid)
            WHEN 'finding' THEN EXISTS (SELECT 1 FROM agent_model_findings WHERE case_id=NEW.case_id AND id=(item->>'id')::uuid)
            WHEN 'occurrence' THEN EXISTS (SELECT 1 FROM agent_model_occurrences WHERE case_id=NEW.case_id AND id=(item->>'id')::bigint)
            WHEN 'entity' THEN EXISTS (SELECT 1 FROM agent_model_entities WHERE case_id=NEW.case_id AND id=(item->>'id')::uuid)
            ELSE false END;
        IF NOT permitted THEN
            RAISE EXCEPTION 'citation is unavailable' USING ERRCODE='check_violation', CONSTRAINT='agent_model_citation_visible';
        END IF;
    END LOOP;
    RETURN NEW;
END
$$;

CREATE TRIGGER agent_notes_projection BEFORE INSERT ON agent_notes
    FOR EACH ROW EXECUTE FUNCTION agent_model_check_citations();

DO $paths$
DECLARE s text := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace AND proname IN
        ('reach_read_memberships','reach_case_access','reach_read_targets','reach_agent_lease',
         'reach_read_agent_targets','reach_read_requests','reach_emit_pending','reach_evidence_visible','agent_model_check_citations')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

GRANT EXECUTE ON FUNCTION reach_case_access(uuid,uuid),reach_read_targets(uuid,uuid),
    reach_read_requests(uuid,uuid,uuid,uuid),reach_evidence_visible(uuid,uuid[]) TO fartex_api;
GRANT EXECUTE ON FUNCTION reach_agent_lease(uuid,uuid,text,integer),
    reach_read_agent_targets(uuid,uuid,text,integer,text,text) TO fartex_agents;
GRANT SELECT ON agent_model_cases,agent_model_evidence,agent_model_findings,agent_model_occurrences,agent_model_entities,
    agent_model_edges,agent_model_analyses,agent_model_collections TO fartex_agents;
