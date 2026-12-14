-- Segments and generations derive from a single ordinary evidence grant.
-- Runtime roles manipulate these tables through fenced functions.
CREATE TABLE lake_generations (
    case_id uuid NOT NULL,
    evidence_id uuid NOT NULL,
    id text NOT NULL CHECK (id ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'),
    job_id uuid NOT NULL UNIQUE REFERENCES jobs(id),
    scope_generation bigint NOT NULL CHECK (scope_generation>0),
    scope_revision text NOT NULL,
    versions jsonb,
    active boolean NOT NULL DEFAULT false,
    status text CHECK (status IN ('complete','partial')),
    coverage jsonb,
    activated_at timestamptz,
    activated_by text,
    activated_attempt bigint,
    retired_at timestamptz,
    PRIMARY KEY (case_id,evidence_id,id),
    FOREIGN KEY (case_id,evidence_id) REFERENCES analysis_sources(case_id,evidence_id),
    CHECK (NOT active OR (activated_at IS NOT NULL AND retired_at IS NULL))
);
CREATE UNIQUE INDEX lake_current_generation ON lake_generations (case_id,evidence_id) WHERE active;

CREATE TABLE lake_segments (
    id text PRIMARY KEY CHECK (id ~ '^[0-9a-f]{64}$'),
    case_id uuid NOT NULL,
    evidence_id uuid NOT NULL,
    generation_id text NOT NULL,
    ordinal bigint NOT NULL CHECK (ordinal BETWEEN 0 AND 1023),
    segment jsonb NOT NULL,
    coverage jsonb NOT NULL,
    UNIQUE (case_id,evidence_id,generation_id,ordinal),
    FOREIGN KEY (case_id,evidence_id,generation_id) REFERENCES lake_generations(case_id,evidence_id,id)
);

-- The same grant-generation change invalidates already retained links.
-- A restricted acquisition may bind previously recorded ordinary bytes.
CREATE FUNCTION lake_invalidate_generation() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE source_evidence uuid;
BEGIN
    IF TG_TABLE_NAME='analysis_sources' THEN
        source_evidence := NEW.evidence_id;
    ELSE
        SELECT id INTO source_evidence FROM evidence WHERE case_id=NEW.case_id AND sha256=NEW.sha256;
        PERFORM 1 FROM analysis_sources WHERE case_id=NEW.case_id AND evidence_id=source_evidence FOR UPDATE;
        PERFORM analysis_dirty(NEW.case_id,source_evidence);
    END IF;
    UPDATE lake_generations SET retired_at=clock_timestamp(),active=false
        WHERE case_id=NEW.case_id AND evidence_id=source_evidence AND retired_at IS NULL;
    RETURN NEW;
END
$$;
CREATE TRIGGER lake_scope_retired AFTER UPDATE OF enabled ON analysis_sources FOR EACH ROW
    WHEN (OLD.generation IS DISTINCT FROM NEW.generation) EXECUTE FUNCTION lake_invalidate_generation();
CREATE TRIGGER lake_restricted_evidence AFTER INSERT ON brokered_artifacts FOR EACH ROW
    EXECUTE FUNCTION lake_invalidate_generation();

-- An intent that staged lake data finishes through activation.
CREATE FUNCTION lake_require_activation() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF (session_user='fartex_normalizer' AND NOT EXISTS (
        SELECT FROM lake_generations WHERE job_id=NEW.id AND active AND activated_at IS NOT NULL))
        OR EXISTS (SELECT FROM lake_generations WHERE job_id=NEW.id AND activated_at IS NULL) THEN
        RAISE EXCEPTION 'staged lake generation requires activation' USING ERRCODE='22023';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER lake_finish_fence AFTER UPDATE OF status ON jobs FOR EACH ROW
    WHEN (NEW.kind='analysis.normalize' AND NEW.status='done' AND OLD.status IS DISTINCT FROM NEW.status)
    EXECUTE FUNCTION lake_require_activation();


CREATE FUNCTION lake_valid_coverage(p_coverage jsonb) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER AS $$
DECLARE item jsonb;
BEGIN
    IF NOT COALESCE(jsonb_typeof(p_coverage)='object' AND octet_length(p_coverage::text)<=131072
        AND jsonb_typeof(p_coverage->'Parsed')='number' AND p_coverage->>'Parsed' ~ '^[0-9]{1,19}$'
        AND jsonb_typeof(p_coverage->'Fallback')='number' AND p_coverage->>'Fallback' ~ '^[0-9]{1,19}$'
        AND jsonb_typeof(p_coverage->'Skipped')='number' AND p_coverage->>'Skipped' ~ '^[0-9]{1,19}$'
        AND jsonb_typeof(p_coverage->'Unknown')='boolean'
        AND jsonb_typeof(p_coverage->'VerifiedRanges') IN ('array','null')
        AND jsonb_typeof(p_coverage->'ReasonCodes') IN ('array','null'),false) THEN RETURN false; END IF;
    IF (p_coverage->>'Parsed')::numeric+(p_coverage->>'Fallback')::numeric+
        (p_coverage->>'Skipped')::numeric>9223372036854775807 THEN RETURN false; END IF;

    IF jsonb_typeof(p_coverage->'VerifiedRanges')='array' THEN
        IF jsonb_array_length(p_coverage->'VerifiedRanges')>1024 THEN RETURN false; END IF;
        FOR item IN SELECT jsonb_array_elements(p_coverage->'VerifiedRanges') LOOP
            IF NOT COALESCE(jsonb_typeof(item->'FromUTC')='string' AND jsonb_typeof(item->'ToUTC')='string'
                AND item->>'FromUTC' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T.*Z$'
                AND item->>'ToUTC' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T.*Z$'
                AND (item->>'FromUTC')::timestamptz<=(item->>'ToUTC')::timestamptz,false) THEN RETURN false; END IF;
        END LOOP;
    END IF;
    IF jsonb_typeof(p_coverage->'ReasonCodes')='array' THEN
        IF jsonb_array_length(p_coverage->'ReasonCodes')>32 THEN RETURN false; END IF;
        FOR item IN SELECT jsonb_array_elements(p_coverage->'ReasonCodes') LOOP
            IF NOT COALESCE(jsonb_typeof(item)='string' AND item#>>'{}' ~ '^[a-z][a-z0-9_]{0,63}$',false) THEN RETURN false; END IF;
        END LOOP;
    END IF;
    IF (p_coverage->>'Skipped')::numeric>0 THEN
        RETURN COALESCE(jsonb_typeof(p_coverage->'ReasonCodes')='array'
            AND p_coverage->'ReasonCodes'<>'[]'::jsonb,false);
    END IF;
    RETURN true;
EXCEPTION WHEN invalid_datetime_format OR datetime_field_overflow THEN
    RETURN false;
END
$$;


CREATE FUNCTION lake_publish_segment(p_job uuid,p_case uuid,p_evidence uuid,p_kind text,p_worker text,p_revision text,
    p_attempt bigint,p_segment jsonb,p_coverage jsonb) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    grant_generation bigint;
    entry lake_generations%ROWTYPE;
    prior lake_segments%ROWTYPE;
    generation_id text := p_segment->>'GenerationID';
    segment_id text := p_segment->>'ID';
    segment_ordinal bigint;
    source_size bigint;
    row_count bigint;
    unknown_count bigint;
    segment_versions jsonb;
BEGIN
    IF p_kind IS DISTINCT FROM 'analysis.normalize' THEN RETURN false; END IF;
    IF NOT COALESCE(p_segment->>'StorageKey' ~ '^[0-9a-f]{64}-[0-9a-f]{64}\.parquet$',false) THEN
        RAISE EXCEPTION 'invalid lake storage key' USING ERRCODE='22023';
    END IF;
    -- Keep this key namespace aligned with the file verification and sweeper.
    PERFORM pg_advisory_xact_lock(hashtextextended('fartex/lake-object/v1/'||(p_segment->>'StorageKey'),0));
    PERFORM 1 FROM analysis_queue_limits FOR UPDATE;
    IF analysis_live(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_attempt) IS NOT TRUE THEN RETURN false; END IF;
    IF NOT COALESCE(lake_valid_coverage(p_coverage) AND jsonb_typeof(p_segment)='object' AND octet_length(p_segment::text)<=16384
        AND p_segment->>'CaseID'=p_case::text AND p_segment->>'EvidenceID'=p_evidence::text AND p_segment->>'ScopeRevision'=p_revision
        AND generation_id ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'
        AND p_segment->>'SchemaVersion' ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'
        AND p_segment->>'MappingVersion' ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'
        AND p_segment->>'SourceFormat' ~ '^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$'
        AND p_segment->>'ParserVersion' ~ '^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$'
        AND p_segment->>'SourceSHA256' ~ '^[0-9a-f]{64}$'
        AND p_segment->>'SHA256' ~ '^[0-9a-f]{64}$'
        AND p_segment->>'StorageKey'=segment_id||'-'||(p_segment->>'SHA256')||'.parquet'
        AND p_segment->>'Bytes' ~ '^[1-9][0-9]{0,18}$'
        AND p_segment->>'Rows' ~ '^[1-9][0-9]{0,18}$'
        AND p_segment->>'SourceSize' ~ '^[1-9][0-9]{0,18}$'
        AND p_segment->>'Ordinal' ~ '^(0|[1-9][0-9]{0,3})$'
        AND p_segment->>'UnknownBounds' ~ '^(0|[1-9][0-9]{0,18})$'
        AND octet_length(p_segment->>'FirstLocator') BETWEEN 1 AND 4096
        AND octet_length(p_segment->>'LastLocator') BETWEEN 1 AND 4096
        AND p_segment->>'FirstLocator' ~ '^(record:.+#|offset:(.*#)?)(0|[1-9][0-9]{0,19})$'
        AND p_segment->>'LastLocator' ~ '^(record:.+#|offset:(.*#)?)(0|[1-9][0-9]{0,19})$',false) THEN
        RAISE EXCEPTION 'invalid lake manifest' USING ERRCODE='22023';
    END IF;
    segment_ordinal := (p_segment->>'Ordinal')::bigint;
    source_size := (p_segment->>'SourceSize')::bigint;
    row_count := (p_segment->>'Rows')::bigint;
    unknown_count := (p_segment->>'UnknownBounds')::bigint;
    IF segment_ordinal>1023 OR (p_segment->>'Bytes')::numeric>9223372036854775807
        OR row_count <> (p_coverage->>'Parsed')::numeric+(p_coverage->>'Fallback')::numeric OR unknown_count>row_count
        OR (unknown_count=row_count AND (p_segment->>'EarliestUTC' IS NOT NULL OR p_segment->>'LatestUTC' IS NOT NULL))
        OR (unknown_count<row_count AND NOT COALESCE(
            (p_segment->>'EarliestUTC')::timestamptz<=(p_segment->>'LatestUTC')::timestamptz,false)) THEN
        RAISE EXCEPTION 'invalid lake manifest accounting' USING ERRCODE='22023';
    END IF;
    IF segment_id IS DISTINCT FROM encode(sha256(convert_to(concat_ws(chr(31),'fartex/lake-segment/v1',
        p_case::text,p_evidence::text,generation_id,p_revision,p_segment->>'SourceSHA256',source_size::text,
        p_segment->>'SourceFormat',p_segment->>'ParserVersion',p_segment->>'SchemaVersion',
        p_segment->>'MappingVersion',segment_ordinal::text),'UTF8')),'hex') THEN
        RAISE EXCEPTION 'invalid lake manifest identity' USING ERRCODE='22023';
    END IF;
    IF NOT EXISTS (SELECT FROM evidence WHERE id=p_evidence AND case_id=p_case
        AND sha256=p_segment->>'SourceSHA256' AND size_bytes=source_size) THEN
        RAISE EXCEPTION 'lake source does not match custody' USING ERRCODE='42501';
    END IF;
    SELECT scope_generation INTO STRICT grant_generation FROM analysis_intents WHERE job_id=p_job;
    segment_versions := jsonb_build_array(p_segment->>'SourceFormat',p_segment->>'ParserVersion',
        p_segment->>'SchemaVersion',p_segment->>'MappingVersion');

    BEGIN
        INSERT INTO lake_generations (case_id,evidence_id,id,job_id,scope_generation,scope_revision,versions)
            VALUES (p_case,p_evidence,generation_id,p_job,grant_generation,p_revision,segment_versions)
            ON CONFLICT (case_id,evidence_id,id) DO NOTHING;
        SELECT g.* INTO STRICT entry FROM lake_generations g
            WHERE g.case_id=p_case AND g.evidence_id=p_evidence AND g.id=generation_id;
        IF (entry.job_id,entry.scope_generation,entry.scope_revision,entry.versions)
            IS DISTINCT FROM (p_job,grant_generation,p_revision,segment_versions)
            OR entry.activated_at IS NOT NULL OR entry.retired_at IS NOT NULL THEN
            RAISE EXCEPTION 'lake generation differs from its staged source or versions' USING ERRCODE='22023';
        END IF;
        INSERT INTO lake_segments (id,case_id,evidence_id,generation_id,ordinal,segment,coverage)
            VALUES (segment_id,p_case,p_evidence,generation_id,segment_ordinal,p_segment,p_coverage)
            ON CONFLICT (id) DO NOTHING;
        SELECT s.* INTO STRICT prior FROM lake_segments s WHERE s.id=segment_id;
        IF (prior.segment,prior.coverage) IS DISTINCT FROM (p_segment,p_coverage) THEN
            RAISE EXCEPTION 'lake segment differs from its immutable manifest' USING ERRCODE='22023';
        END IF;
        IF analysis_live(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_attempt) IS NOT TRUE THEN
            RAISE SQLSTATE 'FX001';
        END IF;
    EXCEPTION WHEN SQLSTATE 'FX001' THEN
        RETURN false;
    END;
    RETURN true;
END
$$;


-- Snapshot files under the queue fence, then verify them without holding
-- the reservation lock. Activation compares the same ordered set.
CREATE FUNCTION lake_pending_generation(p_job uuid,p_case uuid,p_evidence uuid,p_kind text,p_worker text,p_revision text,
    p_attempt bigint,p_id text,p_coverage jsonb) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    entry lake_generations%ROWTYPE;
    files jsonb;
    segment_count bigint;
    last_ordinal bigint;
    total_parsed numeric;
    total_fallback numeric;
    total_skipped numeric;
    has_gaps boolean;
BEGIN
    IF p_kind IS DISTINCT FROM 'analysis.normalize' THEN RETURN NULL; END IF;
    IF NOT COALESCE(p_id ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$' AND lake_valid_coverage(p_coverage),false) THEN
        RAISE EXCEPTION 'invalid lake generation or coverage' USING ERRCODE='22023';
    END IF;
    PERFORM 1 FROM analysis_queue_limits FOR UPDATE;
    SELECT g.* INTO entry FROM lake_generations g WHERE g.case_id=p_case AND g.evidence_id=p_evidence AND g.id=p_id;
    IF FOUND AND entry.activated_at IS NOT NULL THEN
        IF (entry.job_id,entry.scope_revision,entry.activated_by,entry.activated_attempt,entry.coverage)
            IS NOT DISTINCT FROM (p_job,p_revision,p_worker,p_attempt,p_coverage) THEN
            RETURN jsonb_build_object('Committed',true);
        END IF;
        RETURN NULL;
    END IF;
    IF analysis_live(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_attempt) IS NOT TRUE THEN RETURN NULL; END IF;
    IF entry.job_id IS NOT NULL AND (entry.job_id<>p_job OR entry.scope_revision<>p_revision OR entry.retired_at IS NOT NULL)
        OR EXISTS (SELECT FROM lake_generations g WHERE g.job_id=p_job AND g.id<>p_id) THEN
        RAISE EXCEPTION 'lake generation differs from the normalization intent' USING ERRCODE='22023';
    END IF;

    SELECT COALESCE(jsonb_agg(s.segment ORDER BY s.ordinal),'[]'),count(*),max(s.ordinal),
        COALESCE(sum((s.coverage->>'Parsed')::numeric),0),
        COALESCE(sum((s.coverage->>'Fallback')::numeric),0),
        COALESCE(sum((s.coverage->>'Skipped')::numeric),0),
        COALESCE(bool_or(
            ((s.coverage->>'Unknown')::boolean AND NOT (p_coverage->>'Unknown')::boolean)
            OR NOT (COALESCE(NULLIF(s.coverage->'ReasonCodes','null'),'[]') <@ COALESCE(NULLIF(p_coverage->'ReasonCodes','null'),'[]'))
            OR NOT (COALESCE(NULLIF(s.coverage->'VerifiedRanges','null'),'[]') <@ COALESCE(NULLIF(p_coverage->'VerifiedRanges','null'),'[]'))
        ),false)
        INTO files,segment_count,last_ordinal,total_parsed,total_fallback,total_skipped,has_gaps
        FROM lake_segments s WHERE s.case_id=p_case AND s.evidence_id=p_evidence AND s.generation_id=p_id;

    IF segment_count<>COALESCE(last_ordinal+1,0) OR total_parsed<>(p_coverage->>'Parsed')::numeric
        OR total_fallback<>(p_coverage->>'Fallback')::numeric OR total_skipped>(p_coverage->>'Skipped')::numeric
        OR has_gaps THEN RAISE EXCEPTION 'lake generation is incomplete' USING ERRCODE='22023'; END IF;
    RETURN jsonb_build_object('Segments',files,'Fingerprint',encode(sha256(convert_to(files::text,'UTF8')),'hex'));
END
$$;


CREATE FUNCTION lake_activate_generation(p_job uuid,p_case uuid,p_evidence uuid,p_kind text,p_worker text,p_revision text,
    p_attempt bigint,p_id text,p_coverage jsonb,p_fingerprint text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    pending jsonb;
    grant_generation bigint;
    result text;
BEGIN
    pending := lake_pending_generation(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_attempt,p_id,p_coverage);
    IF pending IS NULL THEN RETURN false; END IF;
    IF (pending->>'Committed')::boolean THEN RETURN true; END IF;
    IF p_fingerprint IS DISTINCT FROM pending->>'Fingerprint' THEN
        RAISE EXCEPTION 'verified lake manifest set changed' USING ERRCODE='22023';
    END IF;
    SELECT scope_generation INTO STRICT grant_generation FROM analysis_intents WHERE job_id=p_job;
    result := CASE WHEN (p_coverage->>'Skipped')::numeric>0 OR (p_coverage->>'Unknown')::boolean
        OR p_coverage->'ReasonCodes' ?| ARRAY['source_gap','limit','excluded_by_policy'] THEN 'partial' ELSE 'complete' END;

    BEGIN
        INSERT INTO lake_generations (case_id,evidence_id,id,job_id,scope_generation,scope_revision)
            VALUES (p_case,p_evidence,p_id,p_job,grant_generation,p_revision)
            ON CONFLICT (case_id,evidence_id,id) DO NOTHING;
        UPDATE lake_generations SET active=false WHERE case_id=p_case AND evidence_id=p_evidence AND active;
        UPDATE lake_generations SET active=true,status=result,coverage=p_coverage,
            activated_at=clock_timestamp(),activated_by=p_worker,activated_attempt=p_attempt WHERE job_id=p_job;
        -- Finish checks the wall clock again and writes the scoped invalidation
        -- watermark atomically with the active generation.
        IF analysis_finish(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_attempt,'covered','',NULL) IS NOT TRUE THEN
            RAISE SQLSTATE 'FX001';
        END IF;
    EXCEPTION WHEN SQLSTATE 'FX001' THEN
        RETURN false;
    END;
    RETURN true;
END
$$;

CREATE FUNCTION lake_read_generation(p_case uuid,p_evidence uuid,p_actor uuid,p_id text) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT jsonb_build_object('ID',g.id,'Status',g.status,'Coverage',g.coverage,'Segments',
        COALESCE((SELECT jsonb_agg(s.segment ORDER BY s.ordinal) FROM lake_segments s
            WHERE s.case_id=g.case_id AND s.evidence_id=g.evidence_id AND s.generation_id=g.id),'[]'))
    FROM lake_generations g JOIN analysis_readers r USING (case_id,evidence_id)
    JOIN cases c ON c.id=g.case_id JOIN operators o ON o.id=r.actor_id
    WHERE g.case_id=p_case AND g.evidence_id=p_evidence AND r.actor_id=p_actor
        AND o.disabled_at IS NULL AND o.investigator
        AND CASE WHEN EXISTS (SELECT FROM reach_cases rc WHERE rc.case_id=c.id)
            THEN EXISTS (SELECT FROM reach_read_memberships(c.id,o.id)) ELSE c.created_by=o.id END
        AND g.activated_at IS NOT NULL AND g.retired_at IS NULL
        AND analysis_scope_live(g.case_id,g.evidence_id,g.scope_generation)
        AND ((p_id='' AND g.active) OR (p_id<>'' AND g.id=p_id))
$$;

DO $paths$
DECLARE
    s name := current_schema();
    f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace AND proname LIKE 'lake\_%'
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

REVOKE ALL ON lake_generations,lake_segments FROM PUBLIC,fartex_api,fartex_normalizer,fartex_scanner;
GRANT EXECUTE ON FUNCTION lake_publish_segment(uuid,uuid,uuid,text,text,text,bigint,jsonb,jsonb),
    lake_pending_generation(uuid,uuid,uuid,text,text,text,bigint,text,jsonb),
    lake_activate_generation(uuid,uuid,uuid,text,text,text,bigint,text,jsonb,text) TO fartex_normalizer;
GRANT EXECUTE ON FUNCTION lake_read_generation(uuid,uuid,uuid,text) TO fartex_api;

