-- Only owner-granted ordinary sources enter the deployment's default revision.
ALTER TABLE analysis_sources ADD COLUMN fleet_reconciled_generation bigint NOT NULL DEFAULT 0,
    ADD COLUMN fleet_rejection text CHECK (fleet_rejection IN ('evidence_capacity','work_too_large','revision_capacity',
        'revision_required','scope_denied','storage_pressure'));
CREATE INDEX analysis_sources_fleet_pending ON analysis_sources(case_id,evidence_id)
    WHERE enabled AND fleet_reconciled_generation<>generation;
ALTER TABLE analysis_queue_limits ADD COLUMN normalization_storage_paused boolean NOT NULL DEFAULT false,
    ADD COLUMN scan_storage_paused boolean NOT NULL DEFAULT false;

INSERT INTO lake_detection_rules(scan_revision,engine,engine_version,rule_id,rule_version,rule_digest,
    pack_digest,compiler_version,field_map_version,authors) VALUES
    ('m3-fleet-v1','yara-x','1.25.0','fartex_m3_fixture','1',
        '593fd7512a2585350da0c4567ed4ae0b424c75dcd7a6105692de942668e9a76e',
        '593fd7512a2585350da0c4567ed4ae0b424c75dcd7a6105692de942668e9a76e','','',ARRAY['fartex contributors']),
    ('m3-fleet-v1','sigma','duckdb/v2.0.1','fartex_m3_sigma_marker','1',
        'fd6b454d78580ab7106c0235ae4a285a59206f619b469dfdd49f8010ca9edcb2',
        'f62697cb8eab42c9ec11e0bdd87814e10efcebacc127cb28ea4269405114f1bd','fartex-sigma/v1',
        'm3-qualification/v1',ARRAY['fartex contributors']);

CREATE FUNCTION analysis_fleet_ready() RETURNS boolean LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT EXISTS (SELECT FROM schema_migrations WHERE version=24)
$$;

-- A brokered object may name bytes already in ordinary custody. An explicit
-- grant can cover that existing original. A later restriction overrides it.
-- Brokered-only objects stay in their separate protected store and namespace.
CREATE OR REPLACE FUNCTION analysis_scope_live(p_case uuid,p_evidence uuid,p_generation bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT EXISTS (
        SELECT FROM analysis_sources s JOIN evidence e ON e.case_id=s.case_id AND e.id=s.evidence_id
        WHERE s.case_id=p_case AND s.evidence_id=p_evidence AND s.enabled AND s.generation=p_generation
            AND NOT EXISTS (SELECT FROM brokered_artifacts a WHERE a.case_id=e.case_id AND a.sha256=e.sha256 AND a.restricted))
$$;

CREATE OR REPLACE FUNCTION lake_invalidate_generation() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE source_evidence uuid;
BEGIN
    IF TG_TABLE_NAME='analysis_sources' THEN
        source_evidence := NEW.evidence_id;
    ELSE
        IF NOT NEW.restricted THEN RETURN NEW; END IF;
        SELECT id INTO source_evidence FROM evidence WHERE case_id=NEW.case_id AND sha256=NEW.sha256;
        PERFORM 1 FROM analysis_sources WHERE case_id=NEW.case_id AND evidence_id=source_evidence FOR UPDATE;
        PERFORM analysis_dirty(NEW.case_id,source_evidence);
    END IF;
    UPDATE lake_generations SET retired_at=clock_timestamp(),active=false
        WHERE case_id=NEW.case_id AND evidence_id=source_evidence AND retired_at IS NULL;
    RETURN NEW;
END
$$;

-- Never provide raw paths or metadata from unrelated evidence. The scanner's
-- active generation is bound to the same case, original and grant as its lease.
CREATE FUNCTION analysis_work_source(p_job uuid,p_case uuid,p_evidence uuid,p_kind text,p_worker text,p_revision text,
    p_attempt bigint) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    original evidence%ROWTYPE;
    active_generation jsonb;
    normalization_pending boolean;
BEGIN
    PERFORM 1 FROM analysis_queue_limits FOR UPDATE;
    IF analysis_live(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_attempt) IS NOT TRUE THEN RETURN NULL; END IF;
    SELECT * INTO STRICT original FROM evidence WHERE id=p_evidence AND case_id=p_case;
    IF p_kind='analysis.scan' THEN
        SELECT jsonb_build_object('ID',g.id,'Status',g.status,'Coverage',g.coverage,'Segments',
            COALESCE((SELECT jsonb_agg(s.segment ORDER BY s.ordinal) FROM lake_segments s
                WHERE (s.case_id,s.evidence_id,s.generation_id)=(g.case_id,g.evidence_id,g.id)), '[]'::jsonb))
            INTO active_generation FROM lake_generations g
            WHERE g.case_id=p_case AND g.evidence_id=p_evidence AND g.active AND g.retired_at IS NULL
            AND analysis_scope_live(g.case_id,g.evidence_id,g.scope_generation);
        SELECT EXISTS (SELECT FROM analysis_intents i WHERE i.case_id=p_case AND i.evidence_id=p_evidence
            AND i.kind='analysis.normalize' AND i.finished_at IS NULL
            AND analysis_scope_live(i.case_id,i.evidence_id,i.scope_generation)) INTO normalization_pending;
    END IF;
    RETURN jsonb_build_object('SHA256',original.sha256,'Size',original.size_bytes,
        'Profile',left(original.source->>'profile',128),'Format',left(original.source->>'format',128),
        'SourceID',left(original.source->>'endpoint_id',128),'ObservedAt',original.collected_at,'IngestedAt',original.added_at,
        'ResultSource',left(original.source->>'result_source',256),'EventLog',original.event_log,
        'ManifestSHA256',encode(sha256(convert_to(original.source::text,'UTF8')),'hex'),
        'Generation',active_generation,'NormalizationPending',COALESCE(normalization_pending,false));
END
$$;

CREATE FUNCTION analysis_reconcile_brokered(p_case uuid,p_collection uuid,p_sha text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE target uuid;
BEGIN
    SELECT e.id INTO target FROM evidence e
    JOIN brokered_artifacts a ON (a.case_id,a.sha256,a.size_bytes)=(e.case_id,e.sha256,e.size_bytes) AND NOT a.restricted
    JOIN brokered_objects o ON o.artifact_id=a.id AND o.collection_id=p_collection
    WHERE e.case_id=p_case AND e.sha256=p_sha;
    IF target IS NOT NULL THEN PERFORM analysis_reconcile(1,p_case,target); END IF;
END
$$;

-- Take the queue lock before source and case locks, as in analysis_admit.
-- Reconciliation is retryable across collectors, restarts and offline restore.
CREATE FUNCTION analysis_reconcile(p_limit integer,p_case uuid,p_evidence uuid) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    source_row record;
    fleet_revision constant text := 'm3-fleet-v1';
    admitted jsonb;
    rejection text;
    processed integer := 0;
BEGIN
    IF NOT COALESCE(p_limit BETWEEN 1 AND 32,false) OR (p_case IS NULL)<>(p_evidence IS NULL)
        OR (p_case IS NULL AND session_user NOT IN ('fartex_normalizer',current_user)) THEN
        RAISE EXCEPTION 'invalid analysis reconciliation bounds' USING ERRCODE='22023';
    END IF;
    PERFORM 1 FROM analysis_queue_limits FOR UPDATE;
    FOR source_row IN
        SELECT s.case_id,s.evidence_id,s.generation,e.size_bytes
        FROM analysis_sources s JOIN evidence e ON (e.case_id,e.id)=(s.case_id,s.evidence_id)
        JOIN cases c ON c.id=s.case_id AND c.status<>'closed'
        WHERE s.enabled AND s.fleet_reconciled_generation<>s.generation
            AND (p_case IS NULL OR (s.case_id,s.evidence_id)=(p_case,p_evidence))
            AND analysis_scope_live(s.case_id,s.evidence_id,s.generation)
        ORDER BY s.case_id,s.evidence_id LIMIT p_limit FOR UPDATE OF s SKIP LOCKED FOR SHARE OF c SKIP LOCKED
    LOOP
        -- An authority generation change requires a separately reviewed work
        -- revision. The installation default never resurrects a retired job.
        rejection := NULL;
        IF EXISTS (SELECT FROM analysis_intents i WHERE i.case_id=source_row.case_id AND i.evidence_id=source_row.evidence_id
            AND i.revision=fleet_revision AND i.scope_generation<>source_row.generation) THEN
            rejection := 'revision_required';
        ELSIF NOT EXISTS (SELECT FROM analysis_revisions r WHERE r.case_id=source_row.case_id AND r.revision=fleet_revision)
            AND (SELECT count(*) FROM analysis_revisions r WHERE r.case_id=source_row.case_id)
                >= (SELECT max_revisions FROM analysis_queue_limits) THEN
            rejection := 'revision_capacity';
        ELSE
            admitted := analysis_admit(source_row.case_id,source_row.evidence_id,'analysis.normalize',fleet_revision,source_row.size_bytes);
            IF admitted->>'state'='rejected' THEN
                rejection := admitted->>'reason';
            ELSE
                PERFORM analysis_admit(source_row.case_id,source_row.evidence_id,'analysis.scan',fleet_revision,source_row.size_bytes);
            END IF;
        END IF;
        UPDATE analysis_sources SET fleet_reconciled_generation=source_row.generation,fleet_rejection=rejection
            WHERE (case_id,evidence_id)=(source_row.case_id,source_row.evidence_id);
        IF rejection IS NOT NULL THEN PERFORM analysis_dirty(source_row.case_id,source_row.evidence_id); END IF;
        processed := processed+1;
    END LOOP;
    RETURN processed;
END
$$;

-- Hold the queue and object locks until the worker's guarded removal ends.
-- A running writer can still seal an object, so postpone the entire sweep
-- while an active writer is present. Retain every manifested path.
CREATE FUNCTION analysis_orphan_guard(p_key text) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF NOT COALESCE(p_key ~ '^[0-9a-f]{64}-([0-9a-f]{64}\.parquet|[a-z2-7]{26}\.pending)$',false) THEN RETURN false; END IF;
    PERFORM 1 FROM analysis_queue_limits FOR UPDATE;
    IF EXISTS (SELECT FROM jobs WHERE kind='analysis.normalize' AND status='running'
        AND analysis_expires_at>clock_timestamp()) THEN RETURN false; END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended('fartex/lake-object/v1/'||p_key,0));
    RETURN NOT EXISTS (SELECT FROM lake_segments WHERE id=split_part(p_key,'-',1) AND segment->>'StorageKey'=p_key);
END
$$;

-- Pausing before claim preserves the retry checkpoint and attempt count.
CREATE FUNCTION analysis_fleet_pressure(p_kind text,p_paused boolean) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF p_paused IS NULL OR NOT COALESCE(p_kind IN ('analysis.normalize','analysis.scan'),false)
        OR (session_user='fartex_normalizer' AND p_kind<>'analysis.normalize')
        OR (session_user='fartex_scanner' AND p_kind<>'analysis.scan') THEN
        RAISE EXCEPTION 'invalid analysis pressure lane' USING ERRCODE='42501';
    END IF;
    IF p_kind='analysis.normalize' THEN
        UPDATE analysis_queue_limits SET normalization_storage_paused=p_paused WHERE normalization_storage_paused<>p_paused;
    ELSE
        UPDATE analysis_queue_limits SET scan_storage_paused=p_paused WHERE scan_storage_paused<>p_paused;
    END IF;
    IF FOUND THEN
        UPDATE analysis_sources s SET changed_at=date_trunc('second',clock_timestamp()) WHERE EXISTS (
            SELECT FROM analysis_intents i WHERE i.case_id=s.case_id AND i.evidence_id=s.evidence_id
                AND i.kind=p_kind AND i.scope_generation=s.generation AND i.finished_at IS NULL);
    END IF;
END
$$;

CREATE OR REPLACE FUNCTION analysis_progress(p_case uuid,p_actor uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    WITH visible AS MATERIALIZED (
        SELECT s.* FROM analysis_readers r JOIN analysis_sources s USING (case_id,evidence_id)
        WHERE r.case_id=p_case AND r.actor_id=p_actor
            AND (s.admitted_bytes IS NOT NULL OR s.fleet_reconciled_generation=s.generation AND s.fleet_rejection IS NOT NULL)
            AND analysis_scope_live(s.case_id,s.evidence_id,s.generation)
    ), current_jobs AS (
        SELECT s.changed_at,i.*,j.status,j.analysis_expires_at,j.error,j.finished_at AS job_finished_at,
            i.finished_at IS NULL AND ((i.kind='analysis.normalize' AND cfg.normalization_storage_paused)
                OR (i.kind='analysis.scan' AND cfg.scan_storage_paused)) AS storage_paused
        FROM visible s JOIN analysis_intents i ON i.case_id=s.case_id AND i.evidence_id=s.evidence_id AND i.scope_generation=s.generation
        LEFT JOIN jobs j ON j.id=i.job_id CROSS JOIN analysis_queue_limits cfg
    )
    SELECT jsonb_build_object(
        'pending',count(*) FILTER (WHERE j.status='queued' OR j.status='running' AND j.analysis_expires_at<=statement_timestamp()),
        'pendingBytes',LEAST(9223372036854775807,COALESCE(sum(j.reserved_bytes) FILTER (WHERE j.finished_at IS NULL),0)),
        'deferred',count(*) FILTER (WHERE j.job_id IS NULL),
        'active',count(*) FILTER (WHERE j.status='running' AND j.analysis_expires_at>statement_timestamp()),
        'failed',count(*) FILTER (WHERE j.status='failed') + (SELECT count(*) FROM visible v
            WHERE v.fleet_reconciled_generation=v.generation AND v.fleet_rejection IS NOT NULL),
        'covered',count(*) FILTER (WHERE j.status='done'),
        'oldestPendingAt',min(j.created_at) FILTER (WHERE j.job_id IS NULL OR j.status='queued'
            OR j.status='running' AND j.analysis_expires_at<=statement_timestamp()),
        'lastCoveredAt',max(j.job_finished_at) FILTER (WHERE j.status='done'),
        'invalidatedAt',(SELECT max(v.changed_at) FROM visible v),
        'scopeToken',COALESCE((SELECT encode(sha256(convert_to(string_agg(evidence_id::text || ':' || generation::text,
            ',' ORDER BY evidence_id),'UTF8')),'hex') FROM visible),''),
        'reasons',ARRAY(SELECT DISTINCT reason FROM (
            SELECT COALESCE(active.error,'queue_capacity') AS reason FROM current_jobs active WHERE active.job_id IS NULL OR active.error IS NOT NULL
            UNION ALL SELECT 'storage_pressure' FROM current_jobs active WHERE active.storage_paused
            UNION ALL SELECT v.fleet_rejection FROM visible v WHERE v.fleet_reconciled_generation=v.generation AND v.fleet_rejection IS NOT NULL
        ) reasons ORDER BY reason))
    FROM current_jobs j
    HAVING EXISTS (SELECT FROM cases c JOIN operators o ON o.id=p_actor
        WHERE c.id=p_case AND o.disabled_at IS NULL AND o.investigator
        AND CASE WHEN EXISTS (SELECT FROM reach_cases rc WHERE rc.case_id=c.id)
            THEN EXISTS (SELECT FROM reach_read_memberships(c.id,o.id)) ELSE c.created_by=o.id END)
$$;

DO $paths$
DECLARE
    s name := current_schema();
    f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('analysis_work_source','analysis_reconcile','analysis_reconcile_brokered','analysis_orphan_guard',
            'analysis_fleet_ready','analysis_fleet_pressure','analysis_progress','analysis_scope_live','lake_invalidate_generation')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

GRANT EXECUTE ON FUNCTION analysis_fleet_ready(),analysis_work_source(uuid,uuid,uuid,text,text,text,bigint)
    TO fartex_normalizer,fartex_scanner;
GRANT EXECUTE ON FUNCTION analysis_fleet_pressure(text,boolean) TO fartex_normalizer,fartex_scanner;
GRANT EXECUTE ON FUNCTION analysis_reconcile(integer,uuid,uuid) TO fartex_normalizer,fartex_api,fartex_collector;
GRANT EXECUTE ON FUNCTION analysis_reconcile_brokered(uuid,uuid,text) TO fartex_custody;
GRANT EXECUTE ON FUNCTION analysis_orphan_guard(text) TO fartex_normalizer;
