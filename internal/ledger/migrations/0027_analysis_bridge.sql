-- A reference to one authoritative original. No bytes, receipts or duplicate
-- custody events live here. An object UUID can never alias a legacy UUID.
CREATE TABLE analysis_custody (
    id uuid PRIMARY KEY,
    case_id uuid NOT NULL REFERENCES cases(id),
    ordinary_id uuid REFERENCES evidence(id),
    object_id uuid REFERENCES brokered_objects(id),
    CHECK (num_nonnulls(ordinary_id,object_id)=1 AND id=COALESCE(ordinary_id,object_id)),
    UNIQUE (case_id,id)
);
INSERT INTO analysis_custody(id,case_id,ordinary_id)
    SELECT id,case_id,id FROM evidence;
INSERT INTO analysis_custody(id,case_id,object_id)
    SELECT o.id,a.case_id,o.id FROM brokered_objects o JOIN brokered_artifacts a ON a.id=o.artifact_id
    WHERE NOT a.restricted;

ALTER TABLE analysis_sources DROP CONSTRAINT analysis_sources_evidence_id_fkey,
    ADD FOREIGN KEY (case_id,evidence_id) REFERENCES analysis_custody(case_id,id),
    ADD COLUMN policy_source text;
-- Receipts already require a same-case source. Keep the native projections
-- limited to original evidence, even for a direct write by a legacy service.
ALTER TABLE lake_detection_receipts DROP CONSTRAINT lake_detection_receipts_evidence_id_fkey;
ALTER TABLE detection_runs DROP CONSTRAINT detection_runs_evidence_id_fkey,
    ADD FOREIGN KEY (evidence_id) REFERENCES analysis_custody(id);
ALTER TABLE findings DROP CONSTRAINT findings_evidence_id_fkey,
    ADD FOREIGN KEY (evidence_id) REFERENCES analysis_custody(id);
ALTER TABLE finding_evidence DROP CONSTRAINT finding_evidence_evidence_id_fkey,
    ADD FOREIGN KEY (evidence_id) REFERENCES analysis_custody(id);
ALTER TABLE finding_occurrences DROP CONSTRAINT finding_occurrences_evidence_id_fkey,
    ADD FOREIGN KEY (evidence_id) REFERENCES analysis_custody(id);

CREATE FUNCTION analysis_check_legacy() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF NEW.evidence_id IS NOT NULL AND NOT EXISTS (SELECT FROM evidence WHERE id=NEW.evidence_id) THEN
        RAISE EXCEPTION 'ordinary evidence required' USING ERRCODE='23503';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER analysis_native_run BEFORE INSERT OR UPDATE OF evidence_id,lake_derived ON detection_runs
    FOR EACH ROW WHEN (NOT NEW.lake_derived) EXECUTE FUNCTION analysis_check_legacy();
CREATE TRIGGER analysis_native_finding BEFORE INSERT OR UPDATE OF evidence_id,lake_derived ON findings
    FOR EACH ROW WHEN (NOT NEW.lake_derived) EXECUTE FUNCTION analysis_check_legacy();
CREATE TRIGGER analysis_native_link BEFORE INSERT OR UPDATE OF evidence_id,lake_derived ON finding_evidence
    FOR EACH ROW WHEN (NOT NEW.lake_derived) EXECUTE FUNCTION analysis_check_legacy();
CREATE TRIGGER analysis_native_occurrence BEFORE INSERT OR UPDATE OF evidence_id,lake_locator ON finding_occurrences
    FOR EACH ROW WHEN (NEW.lake_locator IS NULL) EXECUTE FUNCTION analysis_check_legacy();

-- The custody writer verifies the signature before calling brokered_record.
-- Historic receipts with missing or undecodable payloads confer no authority.
CREATE FUNCTION analysis_brokered_manifest(receipt jsonb) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER AS $$
BEGIN
    IF receipt->>'kind'='acquisition-manifest' THEN
        RETURN convert_from(decode(receipt->>'payload','base64'),'UTF8')::jsonb;
    END IF;
    RETURN NULL;
EXCEPTION WHEN data_exception THEN
    RETURN NULL;
END
$$;

-- Private projection used by the existing grant, work and publication fences.
-- A restricted digest vetoes both stores, including later classifications.
CREATE VIEW analysis_originals AS
    SELECT e.id,e.case_id,e.sha256,e.size_bytes,false AS brokered,
        CASE WHEN e.source->>'type'='upload' THEN 'upload' END AS policy_source,
        e.source,e.collected_at,e.added_at,e.event_log,
        encode(sha256(convert_to(e.source::text,'UTF8')),'hex') AS manifest_sha256
    FROM evidence e WHERE NOT EXISTS (SELECT FROM brokered_artifacts r
        WHERE r.case_id=e.case_id AND r.sha256=e.sha256 AND r.restricted)
    UNION ALL
    SELECT o.id,a.case_id,a.sha256,a.size_bytes,true,
        CASE m.body->>'profile_id' WHEN 'brokered:linux-ssh' THEN 'ssh'
            WHEN 'brokered:kubernetes-workloads' THEN 'kubernetes'
            WHEN 'brokered:import-native-export' THEN 'import' END,
        jsonb_build_object('profile',m.body->>'profile_id','endpoint_id',o.source,
            'format',CASE m.body->>'profile_id'
                WHEN 'brokered:linux-ssh' THEN CASE o.object_key WHEN 'journal' THEN 'journal.export'
                    WHEN 'audit' THEN 'audit.log' WHEN 'state' THEN 'live-state.tsv' END
                WHEN 'brokered:kubernetes-workloads' THEN 'fartex/kubernetes-evidence/v1' END),
        (m.body->'object'->>'source_time')::timestamptz,(m.body->>'received_at')::timestamptz,false,
        encode(sha256(decode(o.receipt->>'payload','base64')),'hex')
    FROM brokered_objects o JOIN brokered_artifacts a ON a.id=o.artifact_id
    CROSS JOIN LATERAL (SELECT analysis_brokered_manifest(o.receipt) AS body OFFSET 0) m
    WHERE NOT a.restricted AND NOT EXISTS (SELECT FROM brokered_artifacts r
        WHERE r.case_id=a.case_id AND r.sha256=a.sha256 AND r.restricted)
        AND m.body->>'case_id'=a.case_id::text AND m.body->>'collection_id'=o.collection_id::text
        AND m.body->>'source'=o.source AND m.body->>'status'='received' AND m.body->>'profile_revision'='1'
        AND m.body->'object'->>'restricted' IS NULL AND m.body->'object'->>'object_key'=o.object_key
        AND m.body->'object'->>'version'=o.object_version AND m.body->'object'->>'sha256'=a.sha256
        AND m.body->'object'->>'size'=a.size_bytes::text;

CREATE TABLE analysis_policies (
    case_id uuid PRIMARY KEY REFERENCES cases(id),
    sources text[] NOT NULL,
    readers uuid[] NOT NULL
);

-- Migration never treats a manually seeded fixture as an owner policy.
-- Preserve original custody, derived provenance and historical job IDs.
UPDATE analysis_sources SET enabled=false WHERE enabled;
DELETE FROM analysis_readers;
UPDATE jobs SET status='failed',locked_by=NULL,locked_at=NULL,analysis_expires_at=NULL,
    finished_at=clock_timestamp(),error='scope_changed'
    WHERE kind IN ('analysis.normalize','analysis.scan') AND status IN ('queued','running');
UPDATE analysis_intents SET finished_at=clock_timestamp() WHERE finished_at IS NULL;

CREATE FUNCTION analysis_policy_owner(p_case uuid,p_actor uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT EXISTS (SELECT FROM cases c JOIN operators o ON o.id=c.created_by
        WHERE c.id=p_case AND c.created_by=p_actor AND c.status<>'closed'
            AND o.investigator AND o.disabled_at IS NULL
            AND (NOT EXISTS (SELECT FROM reach_cases WHERE case_id=c.id)
                 OR EXISTS (SELECT FROM reach_read_memberships(c.id,p_actor))))
$$;

CREATE FUNCTION analysis_policy_get(p_case uuid,p_actor uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER AS $$
BEGIN
    IF NOT analysis_policy_owner(p_case,p_actor) THEN
        RAISE EXCEPTION 'case owner required' USING ERRCODE='42501';
    END IF;
    RETURN COALESCE((SELECT jsonb_build_object('sources',sources,'readers',readers)
        FROM analysis_policies WHERE case_id=p_case),'{"sources":[],"readers":[]}'::jsonb);
END
$$;

-- Both custody paths already lock the case. Grant in that transaction, never
-- acquire the global queue lock from custody, and let the indexed reconciler
-- consume this durable intent even if the post-commit wakeup is missed.
CREATE FUNCTION analysis_apply_policy(p_case uuid,p_id uuid,p_backfill boolean) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    kind text;
    actors uuid[];
BEGIN
    SELECT e.policy_source,p.readers INTO kind,actors
        FROM analysis_policies p JOIN cases c ON c.id=p.case_id AND c.status<>'closed'
        JOIN analysis_originals e ON e.case_id=p.case_id AND e.id=p_id
        WHERE p.case_id=p_case AND e.policy_source=ANY(p.sources);
    IF NOT FOUND THEN RETURN false; END IF;
    INSERT INTO analysis_sources(case_id,evidence_id,policy_source) VALUES (p_case,p_id,kind)
        ON CONFLICT (case_id,evidence_id) DO UPDATE SET enabled=true,policy_source=excluded.policy_source
        WHERE p_backfill AND NOT analysis_sources.enabled;
    IF FOUND THEN
        INSERT INTO analysis_readers(case_id,evidence_id,actor_id)
            SELECT p_case,p_id,unnest(actors) ON CONFLICT DO NOTHING;
    END IF;
    RETURN true;
END
$$;

CREATE FUNCTION analysis_commit_source() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE c uuid;
BEGIN
    IF TG_TABLE_NAME='evidence' THEN
        c := NEW.case_id;
        INSERT INTO analysis_custody(id,case_id,ordinary_id) VALUES (NEW.id,c,NEW.id);
    ELSE
        SELECT case_id INTO c FROM brokered_artifacts WHERE id=NEW.artifact_id AND NOT restricted;
        IF NOT FOUND THEN RETURN NEW; END IF;
        INSERT INTO analysis_custody(id,case_id,object_id) VALUES (NEW.id,c,NEW.id);
    END IF;
    PERFORM 1 FROM cases WHERE id=c FOR SHARE;
    PERFORM analysis_apply_policy(c,NEW.id,false);
    RETURN NEW;
END
$$;
CREATE TRIGGER analysis_evidence_commit AFTER INSERT ON evidence
    FOR EACH ROW EXECUTE FUNCTION analysis_commit_source();
CREATE TRIGGER analysis_brokered_commit AFTER INSERT ON brokered_objects
    FOR EACH ROW EXECUTE FUNCTION analysis_commit_source();

CREATE FUNCTION analysis_policy_set(p_case uuid,p_actor uuid,p_sources text[],p_readers uuid[]) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE prior jsonb;
BEGIN
    PERFORM 1 FROM analysis_queue_limits FOR UPDATE;
    PERFORM 1 FROM cases WHERE id=p_case FOR UPDATE;
    prior := analysis_policy_get(p_case,p_actor);
    IF NOT COALESCE(cardinality(p_sources)<=4 AND cardinality(p_readers)<=64
        AND COALESCE(array_ndims(p_sources),1)=1 AND COALESCE(array_ndims(p_readers),1)=1
        AND p_sources <@ ARRAY['upload','ssh','kubernetes','import']
        AND cardinality(p_sources)=(SELECT count(DISTINCT v) FROM unnest(p_sources) v)
        AND cardinality(p_readers)=(SELECT count(DISTINCT v) FROM unnest(p_readers) v)
        AND NOT EXISTS (SELECT FROM unnest(p_readers) r WHERE NOT EXISTS (
            SELECT FROM operators o WHERE o.id=r AND o.disabled_at IS NULL AND o.investigator
                AND CASE WHEN EXISTS (SELECT FROM reach_cases WHERE case_id=p_case)
                    THEN EXISTS (SELECT FROM reach_read_memberships(p_case,o.id)) ELSE o.id=p_actor END)),false) THEN
        RAISE EXCEPTION 'invalid sources or readers' USING ERRCODE='22023';
    END IF;
    INSERT INTO analysis_policies VALUES (p_case,p_sources,p_readers)
        ON CONFLICT (case_id) DO UPDATE SET sources=excluded.sources,readers=excluded.readers;

    -- The first owner policy supersedes manual grants. Existing manual
    -- originals require the same explicit approval as other prior evidence.
    UPDATE analysis_sources SET enabled=false WHERE case_id=p_case AND enabled
        AND (policy_source IS NULL OR NOT policy_source=ANY(p_sources));
    -- Free reservations immediately, including deferred work with no job.
    UPDATE jobs j SET status='failed',locked_by=NULL,locked_at=NULL,analysis_expires_at=NULL,
        finished_at=clock_timestamp(),error='scope_changed'
        FROM analysis_intents i JOIN analysis_sources s USING (case_id,evidence_id)
        WHERE i.case_id=p_case AND NOT s.enabled AND i.finished_at IS NULL AND j.id=i.job_id;
    UPDATE analysis_intents i SET finished_at=clock_timestamp() FROM analysis_sources s
        WHERE (i.case_id,i.evidence_id)=(s.case_id,s.evidence_id)
            AND i.case_id=p_case AND NOT s.enabled AND i.finished_at IS NULL;
    DELETE FROM analysis_readers WHERE case_id=p_case;
    INSERT INTO analysis_readers(case_id,evidence_id,actor_id)
        SELECT p_case,s.evidence_id,unnest(p_readers) FROM analysis_sources s
        WHERE s.case_id=p_case AND s.enabled AND analysis_scope_live(s.case_id,s.evidence_id,s.generation);
    INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
        VALUES (clock_timestamp(),p_actor::text,'analysis.policy.set','case',p_case::text,
            jsonb_build_object('case_id',p_case,'previous',prior,'sources',p_sources,'readers',p_readers));
    RETURN analysis_policy_get(p_case,p_actor);
END
$$;

CREATE FUNCTION analysis_policy_backfill(p_case uuid,p_actor uuid,p_evidence_ids uuid[]) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE target uuid;
BEGIN
    PERFORM 1 FROM analysis_queue_limits FOR UPDATE;
    PERFORM 1 FROM cases WHERE id=p_case FOR UPDATE;
    IF NOT analysis_policy_owner(p_case,p_actor) THEN
        RAISE EXCEPTION 'case owner required' USING ERRCODE='42501';
    END IF;
    IF NOT COALESCE(cardinality(p_evidence_ids) BETWEEN 1 AND 32 AND array_ndims(p_evidence_ids)=1
        AND cardinality(p_evidence_ids)=(SELECT count(DISTINCT v) FROM unnest(p_evidence_ids) v),false) THEN
        RAISE EXCEPTION 'invalid evidence selection' USING ERRCODE='22023';
    END IF;
    FOREACH target IN ARRAY p_evidence_ids LOOP
        IF NOT analysis_apply_policy(p_case,target,true) THEN
            RAISE EXCEPTION 'evidence outside policy' USING ERRCODE='22023';
        END IF;
        PERFORM analysis_reconcile(1,p_case,target);
    END LOOP;
    INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
        VALUES (clock_timestamp(),p_actor::text,'analysis.policy.backfill','case',p_case::text,
            jsonb_build_object('case_id',p_case,'evidence_ids',p_evidence_ids));
    RETURN jsonb_build_object('approved',cardinality(p_evidence_ids));
END
$$;

CREATE OR REPLACE FUNCTION analysis_scope_live(p_case uuid,p_evidence uuid,p_generation bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT EXISTS (
        SELECT FROM analysis_sources s JOIN analysis_originals e ON e.case_id=s.case_id AND e.id=s.evidence_id
        JOIN analysis_policies p ON p.case_id=s.case_id
        WHERE s.case_id=p_case AND s.evidence_id=p_evidence AND s.enabled AND s.generation=p_generation
            AND s.policy_source=e.policy_source AND s.policy_source=ANY(p.sources))
$$;

CREATE FUNCTION analysis_visible_sources(p_case uuid,p_actor uuid) RETURNS TABLE(case_id uuid,id uuid)
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT r.case_id,r.evidence_id FROM analysis_readers r
        WHERE r.case_id=p_case AND r.actor_id=p_actor
            AND lake_detection_read_scope(r.case_id,r.evidence_id,p_actor) IS NOT NULL
$$;

CREATE OR REPLACE FUNCTION lake_invalidate_generation() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF TG_TABLE_NAME='analysis_sources' THEN
        UPDATE lake_generations SET retired_at=clock_timestamp(),active=false
            WHERE case_id=NEW.case_id AND evidence_id=NEW.evidence_id AND retired_at IS NULL;
    ELSIF NEW.restricted THEN
        -- Disabling a grant advances its generation and retires staged as
        -- well as active output via the existing scope trigger.
        UPDATE analysis_sources SET enabled=false WHERE case_id=NEW.case_id AND enabled AND evidence_id IN (
            SELECT id FROM evidence WHERE case_id=NEW.case_id AND sha256=NEW.sha256
            UNION ALL
            SELECT o.id FROM brokered_objects o JOIN brokered_artifacts a ON a.id=o.artifact_id
                WHERE a.case_id=NEW.case_id AND a.sha256=NEW.sha256);
    END IF;
    RETURN NEW;
END
$$;

-- Policy backfill creates new work, never a new lease on a revoked job.
ALTER TABLE analysis_intents DROP CONSTRAINT analysis_intents_case_id_evidence_id_kind_revision_key,
    ADD UNIQUE (case_id,evidence_id,kind,revision,scope_generation);

CREATE OR REPLACE FUNCTION analysis_admit(p_case uuid,p_evidence uuid,p_kind text,p_revision text,p_bytes bigint)
RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    cfg analysis_queue_limits%ROWTYPE;
    source analysis_sources%ROWTYPE;
    existing analysis_intents%ROWTYPE;
    original_bytes bigint;
    eligibility jsonb;
    job uuid;
BEGIN
    IF NOT COALESCE(p_kind IN ('analysis.normalize','analysis.scan') AND p_bytes>=0
        AND octet_length(p_revision)<=64 AND p_revision ~ '^[a-zA-Z0-9][a-zA-Z0-9._-]*$',false) THEN
        RAISE EXCEPTION 'invalid analysis work specification' USING ERRCODE='22023';
    END IF;
    SELECT * INTO STRICT cfg FROM analysis_queue_limits FOR UPDATE;
    SELECT s.* INTO source FROM analysis_sources s JOIN cases c ON c.id=s.case_id AND c.status<>'closed'
        WHERE s.case_id=p_case AND s.evidence_id=p_evidence FOR UPDATE OF s FOR SHARE OF c;
    IF NOT FOUND OR NOT analysis_scope_live(p_case,p_evidence,source.generation) THEN
        RAISE EXCEPTION 'current analysis scope required' USING ERRCODE='42501';
    END IF;
    SELECT * INTO existing FROM analysis_intents
        WHERE case_id=p_case AND evidence_id=p_evidence AND kind=p_kind AND revision=p_revision
            AND scope_generation=source.generation;
    IF FOUND THEN
        job := existing.job_id;
    ELSE
        SELECT size_bytes INTO STRICT original_bytes FROM analysis_originals WHERE id=p_evidence AND case_id=p_case;
        IF GREATEST(p_bytes,original_bytes)>cfg.case_job_bytes THEN
            RETURN jsonb_build_object('state','rejected','reason','work_too_large');
        END IF;
        IF source.admitted_bytes IS NULL THEN
            -- Physical free space is checked before the caller accepts an
            -- upload. Recheck the original count and bytes under the lock.
            eligibility := analysis_check_intake(p_case,original_bytes,9223372036854775807,0,true);
            IF eligibility->>'state' <> 'available' THEN RETURN eligibility; END IF;
            UPDATE analysis_sources SET admitted_bytes=original_bytes WHERE case_id=p_case AND evidence_id=p_evidence;
        END IF;
        INSERT INTO analysis_case_queue(case_id) VALUES (p_case) ON CONFLICT DO NOTHING;
        IF NOT EXISTS (SELECT FROM analysis_revisions WHERE case_id=p_case AND revision=p_revision) THEN
            IF (SELECT count(*) FROM analysis_revisions WHERE case_id=p_case)>=cfg.max_revisions THEN
                RAISE EXCEPTION 'analysis case revision limit reached' USING ERRCODE='22023';
            END IF;
            INSERT INTO analysis_revisions VALUES (p_case,p_revision);
        END IF;
        INSERT INTO analysis_intents (id,case_id,evidence_id,kind,revision,scope_generation,reserved_bytes,created_at)
            VALUES (gen_random_uuid(),p_case,p_evidence,p_kind,p_revision,source.generation,GREATEST(p_bytes,original_bytes),clock_timestamp())
            RETURNING * INTO existing;
        PERFORM analysis_dirty(p_case,p_evidence);
    END IF;
    IF job IS NULL THEN
        PERFORM analysis_dispatch(NULL);
        SELECT job_id INTO job FROM analysis_intents WHERE id=existing.id;
    END IF;
    IF job IS NOT NULL THEN
        RETURN jsonb_build_object('state','admitted','jobID',job);
    END IF;
    RETURN jsonb_build_object('state','deferred','reason','queue_capacity','retryAt',clock_timestamp()+interval '10 seconds');
END
$$;

CREATE OR REPLACE FUNCTION analysis_reconcile(p_limit integer,p_case uuid,p_evidence uuid) RETURNS integer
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
        FROM analysis_sources s JOIN analysis_originals e ON (e.case_id,e.id)=(s.case_id,s.evidence_id)
        JOIN cases c ON c.id=s.case_id AND c.status<>'closed'
        WHERE s.enabled AND s.fleet_reconciled_generation<>s.generation
            AND (p_case IS NULL OR (s.case_id,s.evidence_id)=(p_case,p_evidence))
            AND analysis_scope_live(s.case_id,s.evidence_id,s.generation)
        ORDER BY s.case_id,s.evidence_id LIMIT p_limit FOR UPDATE OF s SKIP LOCKED FOR SHARE OF c SKIP LOCKED
    LOOP
        -- Explicit reapproval receives a fresh scope generation and job ID.
        rejection := NULL;
        IF NOT EXISTS (SELECT FROM analysis_revisions r WHERE r.case_id=source_row.case_id AND r.revision=fleet_revision)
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

CREATE OR REPLACE FUNCTION analysis_work_source(p_job uuid,p_case uuid,p_evidence uuid,p_kind text,p_worker text,p_revision text,
    p_attempt bigint) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    original analysis_originals%ROWTYPE;
    active_generation jsonb;
    normalization_pending boolean;
BEGIN
    PERFORM 1 FROM analysis_queue_limits FOR UPDATE;
    IF analysis_live(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_attempt) IS NOT TRUE THEN RETURN NULL; END IF;
    SELECT * INTO STRICT original FROM analysis_originals WHERE id=p_evidence AND case_id=p_case;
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
    RETURN jsonb_build_object('Brokered',original.brokered,'ObjectID',CASE WHEN original.brokered THEN original.id END,
        'SHA256',original.sha256,'Size',original.size_bytes,
        'Profile',left(original.source->>'profile',128),'Format',left(original.source->>'format',128),
        'SourceID',left(original.source->>'endpoint_id',128),'ObservedAt',original.collected_at,'IngestedAt',original.added_at,
        'ResultSource',left(original.source->>'result_source',256),'EventLog',original.event_log,
        'ManifestSHA256',original.manifest_sha256,
        'Generation',active_generation,'NormalizationPending',COALESCE(normalization_pending,false));
END
$$;

CREATE OR REPLACE FUNCTION analysis_reconcile_brokered(p_case uuid,p_collection uuid,p_sha text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE target uuid;
BEGIN
    -- Prefer the exact brokered object(s). Retain the existing independent
    -- wakeup for explicitly granted legacy originals of the same size.
    FOR target IN
        SELECT s.evidence_id FROM brokered_artifacts a JOIN brokered_objects o ON o.artifact_id=a.id
        JOIN analysis_sources s ON s.case_id=a.case_id AND s.evidence_id=o.id
        WHERE a.case_id=p_case AND o.collection_id=p_collection AND a.sha256=p_sha AND NOT a.restricted
            AND s.enabled AND s.fleet_reconciled_generation<>s.generation
        ORDER BY s.evidence_id LIMIT 32
    LOOP
        PERFORM analysis_reconcile(1,p_case,target);
    END LOOP;
    SELECT e.id INTO target FROM evidence e
    JOIN brokered_artifacts a ON (a.case_id,a.sha256,a.size_bytes)=(e.case_id,e.sha256,e.size_bytes) AND NOT a.restricted
    JOIN brokered_objects o ON o.artifact_id=a.id AND o.collection_id=p_collection
    WHERE e.case_id=p_case AND e.sha256=p_sha;
    IF target IS NOT NULL THEN PERFORM analysis_reconcile(1,p_case,target); END IF;
END
$$;

-- Avoid forking hundreds of lines of reviewed validation in 0022 and 0023.
-- Change only their custody lookups and the matching detection row type.
-- Resolve the exact owner-defined routines inside this schema, abort on
-- unexpected substitutions and pin their paths again before commit.
DO $writers$
DECLARE
    routine regprocedure;
    definition text;
    lookup constant text := 'FROM evidence WHERE id=p_evidence AND case_id=p_case';
    declaration constant text := 'original evidence%ROWTYPE';
    writer name;
BEGIN
    FOREACH routine IN ARRAY ARRAY[
        'lake_publish_segment(uuid,uuid,uuid,text,text,text,bigint,jsonb,jsonb)'::regprocedure,
        'lake_add_matches(uuid,uuid,uuid,text,text,text,bigint,jsonb)'::regprocedure]
    LOOP
        SELECT pg_get_functiondef(p.oid),p.proname INTO STRICT definition,writer FROM pg_proc p
            WHERE p.oid=routine AND p.pronamespace=current_schema()::regnamespace
                AND p.proowner=current_user::regrole AND p.prosecdef;
        IF cardinality(string_to_array(definition,lookup))<>2 OR
            cardinality(string_to_array(definition,declaration))<>(CASE WHEN writer='lake_add_matches' THEN 2 ELSE 1 END) THEN
            RAISE EXCEPTION 'unexpected custody lookup in %',routine;
        END IF;
        definition := replace(definition,lookup,'FROM analysis_originals WHERE id=p_evidence AND case_id=p_case');
        EXECUTE replace(definition,declaration,'original analysis_originals%ROWTYPE');
    END LOOP;
END
$writers$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND (proname LIKE 'analysis\_%' OR proname IN ('lake_invalidate_generation','lake_publish_segment','lake_add_matches'))
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

GRANT EXECUTE ON FUNCTION analysis_policy_get(uuid,uuid),analysis_policy_set(uuid,uuid,text[],uuid[]),
    analysis_policy_backfill(uuid,uuid,uuid[]),analysis_visible_sources(uuid,uuid) TO fartex_api;
