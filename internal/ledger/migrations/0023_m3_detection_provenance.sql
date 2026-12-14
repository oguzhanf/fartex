-- Reviewed rule provenance is installation-owned. Scanners may claim installed
-- pins, but neither a rule nor a worker can declare detector equivalence.
CREATE TABLE lake_detection_rules (
    scan_revision text NOT NULL CHECK (scan_revision ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'),
    engine text NOT NULL CHECK (engine IN ('sigma','yara-x','chainsaw')),
    engine_version text NOT NULL CHECK (engine_version ~ '^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$'),
    rule_id text NOT NULL CHECK (rule_id ~ '^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$'),
    rule_version text NOT NULL CHECK (rule_version ~ '^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$'),
    rule_digest text NOT NULL CHECK (rule_digest ~ '^[0-9a-f]{64}$'),
    pack_digest text NOT NULL DEFAULT '' CHECK (pack_digest ~ '^([0-9a-f]{64})?$'),
    compiler_version text NOT NULL DEFAULT '' CHECK (compiler_version ~ '^([A-Za-z0-9][A-Za-z0-9._/-]{0,127})?$'),
    field_map_version text NOT NULL DEFAULT '' CHECK (field_map_version ~ '^([A-Za-z0-9][A-Za-z0-9._/-]{0,127})?$'),
    canonical_detector_id text NOT NULL DEFAULT '' CHECK (canonical_detector_id ~ '^([A-Za-z0-9][A-Za-z0-9._/-]{0,127})?$'),
    authors text[] NOT NULL CHECK (cardinality(authors)<=16 AND octet_length(authors::text)<=4096 AND array_position(authors,NULL) IS NULL),
    PRIMARY KEY (scan_revision,engine,engine_version,rule_id)
);
CREATE TRIGGER lake_detection_rules_immutable BEFORE UPDATE OR DELETE ON lake_detection_rules
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER lake_detection_rules_no_truncate BEFORE TRUNCATE ON lake_detection_rules
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

-- Native M1 records keep their original logical keys. A reviewed EVTX decode
-- can associate a retained M1 occurrence with a physical offset. The caller
-- may not infer this association from timestamps, rule titles or record IDs.
CREATE TABLE lake_detection_legacy_refs (
    occurrence_id bigint PRIMARY KEY REFERENCES finding_occurrences(id),
    locator text NOT NULL CHECK (locator ~ '^offset:(0|[1-9][0-9]{0,18})$'),
    source_format text NOT NULL CHECK (source_format='evtx')
);
CREATE TRIGGER lake_detection_legacy_refs_immutable BEFORE UPDATE OR DELETE ON lake_detection_legacy_refs
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER lake_detection_legacy_refs_no_truncate BEFORE TRUNCATE ON lake_detection_legacy_refs
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

CREATE TABLE lake_detection_receipts (
    job_id uuid NOT NULL REFERENCES jobs(id),
    scope_generation bigint NOT NULL,
    lease_generation bigint NOT NULL,
    case_id uuid NOT NULL REFERENCES cases(id),
    evidence_id uuid NOT NULL REFERENCES evidence(id),
    run_id uuid NOT NULL REFERENCES detection_runs(id),
    occurrence_id bigint NOT NULL REFERENCES finding_occurrences(id),
    engine text NOT NULL,
    rule_digest text NOT NULL,
    rule_id text NOT NULL,
    rule_version text NOT NULL,
    event_id text NOT NULL,
    locator text NOT NULL,
    canonical_detector_id text NOT NULL,
    match_record jsonb NOT NULL,
    PRIMARY KEY (job_id,run_id,rule_id,rule_version,rule_digest,event_id),
    FOREIGN KEY (case_id,evidence_id) REFERENCES analysis_sources(case_id,evidence_id)
);
CREATE INDEX lake_detection_receipts_scope_idx ON lake_detection_receipts (case_id,evidence_id,scope_generation,occurrence_id);
CREATE INDEX lake_detection_receipts_equivalence_idx ON lake_detection_receipts (case_id,evidence_id,event_id,canonical_detector_id)
    WHERE canonical_detector_id<>'';
CREATE INDEX lake_detection_receipts_run_event_idx ON lake_detection_receipts (run_id,event_id);
CREATE TRIGGER lake_detection_receipts_immutable BEFORE UPDATE OR DELETE ON lake_detection_receipts
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER lake_detection_receipts_no_truncate BEFORE TRUNCATE ON lake_detection_receipts
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

-- Owner-authorized compatibility projections use the existing readers. Legacy
-- route and model queries lack actor/source context, so they must not return
-- new derived rows, counts or links. Task 8 consumes the scoped reader below.
ALTER TABLE detection_runs ADD COLUMN lake_derived boolean NOT NULL DEFAULT false;
ALTER TABLE findings ADD COLUMN lake_derived boolean NOT NULL DEFAULT false;
ALTER TABLE finding_evidence ADD COLUMN lake_derived boolean NOT NULL DEFAULT false;
ALTER TABLE finding_occurrences ADD COLUMN lake_locator text;
ALTER TABLE finding_occurrences DROP CONSTRAINT finding_occurrences_finding_id_evidence_id_channel_record_i_key;
CREATE UNIQUE INDEX finding_occurrences_legacy_key ON finding_occurrences(finding_id,evidence_id,channel,record_id) WHERE lake_locator IS NULL;
CREATE UNIQUE INDEX finding_occurrences_lake_key ON finding_occurrences(finding_id,evidence_id,lake_locator) WHERE lake_locator IS NOT NULL;

ALTER TABLE detection_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE findings ENABLE ROW LEVEL SECURITY;
ALTER TABLE finding_evidence ENABLE ROW LEVEL SECURITY;
ALTER TABLE finding_occurrences ENABLE ROW LEVEL SECURITY;
CREATE POLICY lake_legacy_scope ON detection_runs USING (NOT lake_derived);
CREATE POLICY lake_legacy_scope ON findings USING (NOT lake_derived);
CREATE POLICY lake_legacy_scope ON finding_evidence USING (NOT lake_derived);
CREATE POLICY lake_legacy_scope ON finding_occurrences USING (lake_locator IS NULL);

-- The existing model views run with view-owner access, so repeat the same
-- exclusion in their definitions. The occurrence view joins the finding view.
CREATE OR REPLACE VIEW agent_model_findings AS
    SELECT f.id,f.case_id,CASE WHEN c.case_id IS NULL THEN f.ref END AS ref,f.kind,f.severity,f.certainty,f.occurred_at,f.host_entity_id,f.evidence_id,
        f.first_seen,f.last_seen,f.occurrence_count,f.host_mismatch,f.created_at,
        CASE WHEN c.case_id IS NULL THEN f.title ELSE '' END AS title,
        CASE WHEN c.case_id IS NULL THEN f.summary ELSE '' END AS summary,
        CASE WHEN c.case_id IS NULL THEN f.rule_id END AS rule_id,
        CASE WHEN c.case_id IS NULL THEN f.tactics ELSE '{}'::text[] END AS tactics,
        CASE WHEN c.case_id IS NULL THEN f.techniques ELSE '{}'::text[] END AS techniques
    FROM findings f LEFT JOIN reach_cases c ON c.case_id=f.case_id
    WHERE NOT f.lake_derived
        AND (f.evidence_id IS NULL OR EXISTS (SELECT 1 FROM agent_model_evidence e WHERE e.id=f.evidence_id AND e.case_id=f.case_id))
        AND (f.run_id IS NULL OR EXISTS (SELECT 1 FROM detection_runs d JOIN agent_model_evidence e ON e.id=d.evidence_id
            WHERE d.id=f.run_id AND d.case_id=f.case_id AND e.case_id=f.case_id))
        AND NOT EXISTS (SELECT 1 FROM finding_evidence fe WHERE fe.finding_id=f.id AND NOT EXISTS
            (SELECT 1 FROM agent_model_evidence e WHERE e.id=fe.evidence_id AND e.case_id=f.case_id))
        AND NOT EXISTS (SELECT 1 FROM finding_occurrences o WHERE o.finding_id=f.id AND NOT EXISTS
            (SELECT 1 FROM agent_model_evidence e WHERE e.id=o.evidence_id AND e.case_id=f.case_id));

CREATE OR REPLACE VIEW agent_model_analyses AS
    SELECT d.case_id,d.status FROM detection_runs d JOIN agent_model_evidence e ON e.id=d.evidence_id AND e.case_id=d.case_id
    WHERE NOT d.lake_derived;

-- Match analysis.EventID's binary encoding. Service users can bypass the Go
-- adapter, so the definer writer verifies every event ID again in PostgreSQL.
CREATE FUNCTION lake_match_event_id(p_case uuid,p_evidence uuid,p_digest text,p_locator text) RETURNS text
LANGUAGE plpgsql IMMUTABLE STRICT AS $$
DECLARE
    payload bytea := convert_to('fartex/analysis/event-id/v1','UTF8')||decode('00','hex');
    part bytea;
    n integer;
BEGIN
    FOREACH part IN ARRAY ARRAY[convert_to(p_case::text,'UTF8'),convert_to(p_evidence::text,'UTF8'),
        convert_to(p_digest,'UTF8'),convert_to(p_locator,'UTF8')]
    LOOP
        n := octet_length(part);
        WHILE n>=128 LOOP
            payload := payload||set_byte(decode('00','hex'),0,(n & 127) | 128);
            n := n >> 7;
        END LOOP;
        payload := payload||set_byte(decode('00','hex'),0,n)||part;
    END LOOP;
    RETURN encode(sha256(payload),'hex');
END
$$;

-- Match analysis.CompareLocators, including the numeric order of ordinals.
CREATE FUNCTION lake_locator_order(p_locator text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT regexp_replace(p_locator, '(:|#)[0-9]+$', '')||chr(1)||lpad(substring(p_locator FROM '[0-9]+$'),20,'0')
$$;

-- Match RawRef.Validate at the SQL boundary. The manifest separately bounds
-- a segment's locator range. Only the Parquet reader checks actual row membership.
CREATE FUNCTION lake_valid_match_locator(p_locator text,p_size bigint) RETURNS boolean
LANGUAGE plpgsql IMMUTABLE STRICT AS $$
DECLARE
    kind text := split_part(p_locator,':',1);
    position_text text;
    path text;
    component text;
    token text;
    octet int;
    decoded bytea;
    plain text;
    first_component boolean := true;
BEGIN
    IF p_size<=0 OR octet_length(p_locator) NOT BETWEEN 1 AND 4096
        OR (p_locator COLLATE "C") !~ '^(record:[^#[:cntrl:]]+#|offset:([^#[:cntrl:]]+#)?)(0|[1-9][0-9]{0,19})$' THEN
        RETURN false;
    END IF;
    position_text := substring(p_locator FROM '[0-9]+$');
    IF position_text::numeric>18446744073709551615 THEN RETURN false; END IF;
    IF strpos(p_locator,'#')=0 THEN RETURN kind='offset' AND position_text::numeric<p_size; END IF;

    path := split_part(substr(p_locator,length(kind)+2),'#',1);
    FOREACH component IN ARRAY string_to_array(path,'/') LOOP
        IF (component COLLATE "C") !~ '^([-A-Za-z0-9_.~$&+:=@]|%[0-9A-F]{2})+$' THEN RETURN false; END IF;
        decoded := ''::bytea;
        FOR token IN SELECT parts[1] FROM regexp_matches(component,'(%[0-9A-F]{2}|.)','g') AS t(parts) LOOP
            IF left(token,1)='%' THEN
                octet := get_byte(decode(right(token,2),'hex'),0);
                IF octet IN (0,47,92) THEN RETURN false; END IF;
                IF octet<128 AND (chr(octet) COLLATE "C") ~ '^[-A-Za-z0-9_.~$&+:=@]$' THEN RETURN false; END IF;
                decoded := decoded||decode(right(token,2),'hex');
            ELSE
                decoded := decoded||convert_to(token,'UTF8');
            END IF;
        END LOOP;
        plain := convert_from(decoded,'UTF8');
        IF plain IN ('','.','..') OR (plain COLLATE "C") ~ U&'[\0001-\001F\007F-\009F]'
            OR (first_component AND (plain COLLATE "C") ~ '^[A-Za-z]:') THEN RETURN false; END IF;
        first_component := false;
    END LOOP;
    RETURN true;
EXCEPTION WHEN character_not_in_repertoire OR untranslatable_character THEN
    RETURN false;
END
$$;

CREATE FUNCTION lake_add_matches(p_job uuid,p_case uuid,p_evidence uuid,p_kind text,p_worker text,p_revision text,p_attempt bigint,p_matches jsonb)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    original evidence%ROWTYPE;
    pin lake_detection_rules%ROWTYPE;
    incoming jsonb;
    raw_ref jsonb;
    event_time jsonb;
    instant text;
    instant_key text;
    earliest_utc timestamptz;
    latest_utc timestamptz;
    raw_locator text;
    event_key text;
    matched_utc timestamptz;
    projection_utc timestamptz;
    projection_uncertainty numeric;
    projection_claim text;
    grant_version bigint;
    engine_run uuid;
    finding uuid;
    occurrence bigint;
    legacy_pin lake_detection_rules%ROWTYPE;
    legacy_link record;
    legacy_occurrence bigint;
    legacy_run uuid;
    legacy_data jsonb;
    run_revision text;
    file_offsets jsonb;
    file_range jsonb;
    offsets jsonb;
    ranges integer;
    previous_file_offset bigint;
    is_new_event boolean;
BEGIN
    IF p_kind IS DISTINCT FROM 'analysis.scan' THEN RETURN false; END IF;
    IF jsonb_typeof(p_matches) IS DISTINCT FROM 'array' OR octet_length(p_matches::text)>1048576 THEN
        RAISE EXCEPTION 'invalid lake detection batch' USING ERRCODE='22023';
    END IF;
    IF jsonb_array_length(p_matches)>128 THEN
        RAISE EXCEPTION 'lake detection batch exceeds its limit' USING ERRCODE='54000';
    END IF;

    PERFORM 1 FROM analysis_queue_limits FOR UPDATE;
    IF analysis_live(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_attempt) IS NOT TRUE THEN RETURN false; END IF;
    SELECT * INTO STRICT original FROM evidence WHERE id=p_evidence AND case_id=p_case;
    SELECT i.scope_generation INTO STRICT grant_version FROM analysis_intents i WHERE i.job_id=p_job;

    FOR incoming IN SELECT value FROM jsonb_array_elements(p_matches) LOOP
        raw_ref := incoming->'Ref';
        raw_locator := raw_ref->>'Locator';
        event_key := incoming->>'EventID';
        IF NOT COALESCE(jsonb_typeof(incoming)='object' AND jsonb_typeof(raw_ref)='object'
            AND incoming->>'Engine' IN ('sigma','yara-x')
            AND raw_ref->>'CaseID'=p_case::text AND raw_ref->>'EvidenceID'=p_evidence::text
            AND raw_ref->>'SHA256'=original.sha256 AND raw_ref->>'Size'=original.size_bytes::text
            AND raw_ref->>'Format' ~ '^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$'
            AND lake_valid_match_locator(raw_locator,original.size_bytes)
            AND event_key=lake_match_event_id(p_case,p_evidence,original.sha256,raw_locator),false) THEN
            RAISE EXCEPTION 'lake match does not identify authorized custody' USING ERRCODE='22023';
        END IF;
        raw_ref := jsonb_build_object('CaseID',p_case,'EvidenceID',p_evidence,'SHA256',original.sha256,'Size',original.size_bytes,
            'Format',raw_ref->>'Format','Locator',raw_locator);
        SELECT r.* INTO pin FROM lake_detection_rules r WHERE r.scan_revision=p_revision AND r.engine=incoming->>'Engine'
            AND r.engine_version=incoming->>'EngineVersion' AND r.rule_id=incoming->>'RuleID'
            AND r.rule_version=incoming->>'RuleVersion' AND r.rule_digest=incoming->>'RuleDigest'
            AND r.pack_digest=COALESCE(incoming->>'PackDigest','') AND r.compiler_version=COALESCE(incoming->>'CompilerVersion','')
            AND r.field_map_version=COALESCE(incoming->>'FieldMapVersion','')
            AND r.canonical_detector_id=COALESCE(incoming->>'CanonicalDetectorID','')
            AND to_jsonb(r.authors)=COALESCE(NULLIF(incoming->'Authors','null'::jsonb),'[]'::jsonb);
        IF NOT FOUND THEN
            RAISE EXCEPTION 'lake match does not match an installed rule pin' USING ERRCODE='42501';
        END IF;

        file_offsets := COALESCE(NULLIF(incoming->'FileOffsets','null'::jsonb),'[]'::jsonb);
        IF jsonb_typeof(file_offsets)<>'array' OR jsonb_array_length(file_offsets)>128 THEN
            RAISE EXCEPTION 'invalid lake match byte ranges' USING ERRCODE='22023';
        END IF;
        ranges := jsonb_array_length(file_offsets);
        offsets := '[]'::jsonb;
        IF pin.engine='sigma' THEN
            PERFORM 1 FROM lake_generations g JOIN lake_segments s ON s.case_id=g.case_id AND s.evidence_id=g.evidence_id AND s.generation_id=g.id
                WHERE g.case_id=p_case AND g.evidence_id=p_evidence AND g.active AND s.id=incoming->>'SegmentID'
                AND g.id=incoming->>'GenerationID' AND g.scope_generation=grant_version
                AND g.versions=jsonb_build_array(raw_ref->>'Format',incoming->>'ParserVersion',incoming->>'SchemaVersion',incoming->>'MappingVersion')
                AND (lake_locator_order(raw_locator) COLLATE "C") BETWEEN
                    (lake_locator_order(s.segment->>'FirstLocator') COLLATE "C") AND (lake_locator_order(s.segment->>'LastLocator') COLLATE "C")
                AND g.retired_at IS NULL;
            IF NOT FOUND OR ranges<>0 THEN
                RAISE EXCEPTION 'lake match does not match an active normalization generation' USING ERRCODE='42501';
            END IF;
        ELSE
            IF raw_locator<>'offset:0' OR ranges=0 OR COALESCE(incoming->>'GenerationID','')<>'' OR COALESCE(incoming->>'SegmentID','')<>''
                OR COALESCE(incoming->>'MappingVersion','')<>'' OR COALESCE(incoming->>'ParserVersion','')<>''
                OR COALESCE(incoming->>'SchemaVersion','')<>'' THEN
                RAISE EXCEPTION 'file match has no exact byte ranges or declares a normalization generation' USING ERRCODE='22023';
            END IF;
            previous_file_offset := -1;
            FOR file_range IN SELECT value FROM jsonb_array_elements(file_offsets) LOOP
                IF NOT COALESCE(jsonb_typeof(file_range)='object' AND file_range->>'Offset' ~ '^(0|[1-9][0-9]{0,18})$'
                    AND file_range->>'Length' ~ '^[1-9][0-9]{0,18}$',false) THEN
                    RAISE EXCEPTION 'file match has an invalid byte range' USING ERRCODE='22023';
                END IF;
                IF (file_range->>'Offset')::numeric+(file_range->>'Length')::numeric>original.size_bytes THEN
                    RAISE EXCEPTION 'file match exceeds custody size' USING ERRCODE='22023';
                END IF;
                IF (file_range->>'Offset')::bigint<=previous_file_offset THEN
                    RAISE EXCEPTION 'file match byte offsets are not strictly increasing' USING ERRCODE='22023';
                END IF;
                previous_file_offset := (file_range->>'Offset')::bigint;
                offsets := offsets||jsonb_build_array(jsonb_build_object('Offset',(file_range->>'Offset')::bigint,
                    'Length',(file_range->>'Length')::bigint));
            END LOOP;
        END IF;

        event_time := incoming->'Time';
        IF NOT COALESCE(jsonb_typeof(event_time)='object' AND octet_length(event_time::text)<=2048
            AND jsonb_typeof(event_time->'Claimed')='string' AND octet_length(event_time->>'Claimed')<=512
            AND jsonb_typeof(event_time->'Zone')='string' AND octet_length(event_time->>'Zone')<=128
            AND jsonb_typeof(event_time->'Basis')='string' AND octet_length(event_time->>'Basis')<=128
            AND event_time->>'Precision' ~ '^(0|[1-9][0-9]{0,18})$',false) THEN
            RAISE EXCEPTION 'lake match has invalid time provenance' USING ERRCODE='22023';
        END IF;
        FOREACH instant_key IN ARRAY ARRAY['BestUTC','EarliestUTC','LatestUTC','ObservedAt','IngestedAt'] LOOP
            instant := event_time->>instant_key;
            IF (instant IS NULL AND instant_key IN ('ObservedAt','IngestedAt')) OR (instant IS NOT NULL AND NOT COALESCE(
                jsonb_typeof(event_time->instant_key)='string' AND instant ~
                '^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$',false)) THEN
                RAISE EXCEPTION 'lake match has an invalid UTC instant' USING ERRCODE='22023';
            END IF;
            IF instant IS NOT NULL THEN PERFORM instant::timestamptz; END IF;
        END LOOP;
        matched_utc := (event_time->>'BestUTC')::timestamptz;
        earliest_utc := (event_time->>'EarliestUTC')::timestamptz;
        latest_utc := (event_time->>'LatestUTC')::timestamptz;
        IF (earliest_utc IS NULL)<>(latest_utc IS NULL) OR (earliest_utc IS NOT NULL
            AND NOT COALESCE(earliest_utc<=matched_utc AND matched_utc<=latest_utc,false)) THEN
            RAISE EXCEPTION 'lake match has inconsistent UTC bounds' USING ERRCODE='22023';
        END IF;
        projection_utc := NULL;
        projection_uncertainty := 0;
        projection_claim := NULLIF(left(event_time->>'Claimed',64),'');
        IF earliest_utc IS NOT NULL THEN
            -- Legacy timestamp storage rounds to microseconds and measures
            -- symmetric uncertainty in whole seconds. Round outward.
            projection_uncertainty := ceil(GREATEST(extract(epoch FROM matched_utc-earliest_utc),
                extract(epoch FROM latest_utc-matched_utc))+0.000001);
            IF projection_uncertainty<=2147483647 THEN
                projection_utc := matched_utc;
                projection_claim := NULL;
            ELSE
                projection_uncertainty := 0;
            END IF;
        END IF;
        event_time := jsonb_build_object('Claimed',event_time->>'Claimed','Zone',event_time->>'Zone','Basis',event_time->>'Basis',
            'Precision',(event_time->>'Precision')::bigint,'BestUTC',event_time->>'BestUTC','EarliestUTC',event_time->>'EarliestUTC',
            'LatestUTC',event_time->>'LatestUTC','ObservedAt',event_time->>'ObservedAt','IngestedAt',event_time->>'IngestedAt');

        -- These runs report persisted matches. Full-source status belongs to the
        -- scanner and lease outcome, so the legacy run cannot imply complete coverage.
        run_revision := 'lake/'||p_job::text||'/'||COALESCE(incoming->>'GenerationID','');
        SELECT d.id INTO engine_run FROM detection_runs d WHERE d.case_id=p_case AND d.evidence_id=p_evidence AND d.engine=pin.engine
            AND d.engine_version=pin.engine_version AND d.ruleset_version=run_revision AND d.lake_derived;
        IF NOT FOUND THEN
            INSERT INTO detection_runs(id,case_id,evidence_id,engine,engine_version,ruleset_version,status,lake_derived,started_at)
                VALUES (gen_random_uuid(),p_case,p_evidence,pin.engine,pin.engine_version,run_revision,'partial',true,clock_timestamp())
                RETURNING id INTO engine_run;
        END IF;
        IF EXISTS (SELECT 1 FROM lake_detection_receipts r WHERE r.job_id=p_job AND r.run_id=engine_run
            AND r.rule_digest=pin.rule_digest AND r.rule_id=pin.rule_id AND r.rule_version=pin.rule_version AND r.event_id=event_key) THEN
            CONTINUE;
        END IF;
        is_new_event := NOT EXISTS (SELECT 1 FROM lake_detection_receipts r WHERE r.run_id=engine_run AND r.event_id=event_key);
        occurrence := NULL;
        legacy_occurrence := NULL;
        IF pin.canonical_detector_id<>'' THEN
            SELECT r.occurrence_id INTO occurrence FROM lake_detection_receipts r
                WHERE r.case_id=p_case AND r.evidence_id=p_evidence AND r.event_id=event_key AND r.locator=raw_locator
                AND r.canonical_detector_id=pin.canonical_detector_id
                AND COALESCE(r.match_record->'FileOffsets','[]'::jsonb)=offsets
                ORDER BY r.occurrence_id LIMIT 1;

            IF occurrence IS NULL AND pin.engine='sigma' AND raw_ref->>'Format'='evtx' THEN
                BEGIN
                    SELECT o.id AS occurrence_id,d.id AS run_id,r AS rule_pin INTO STRICT legacy_link
                    FROM lake_detection_legacy_refs bridge JOIN finding_occurrences o ON o.id=bridge.occurrence_id
                    JOIN findings f ON f.id=o.finding_id AND f.case_id=o.case_id AND f.evidence_id=o.evidence_id
                    JOIN detection_runs d ON d.id=f.run_id AND d.case_id=f.case_id AND d.evidence_id=f.evidence_id
                    JOIN lake_detection_rules r ON r.scan_revision=p_revision AND r.engine=d.engine AND r.engine_version=d.engine_version
                        AND r.rule_id=f.rule_id AND r.rule_version=d.ruleset_version AND r.authors=f.rule_authors
                    WHERE bridge.locator=raw_locator AND bridge.source_format=raw_ref->>'Format' AND o.case_id=p_case AND o.evidence_id=p_evidence
                        AND NOT d.lake_derived AND NOT f.lake_derived AND o.lake_locator IS NULL
                        AND r.engine='chainsaw' AND r.canonical_detector_id=pin.canonical_detector_id;
                    legacy_occurrence := legacy_link.occurrence_id;
                    legacy_run := legacy_link.run_id;
                    legacy_pin := legacy_link.rule_pin;
                EXCEPTION WHEN NO_DATA_FOUND THEN
                    legacy_occurrence := NULL;
                WHEN TOO_MANY_ROWS THEN
                    RAISE EXCEPTION 'ambiguous legacy detector equivalence' USING ERRCODE='22023';
                END;
                occurrence := legacy_occurrence;
            END IF;
        END IF;

        IF occurrence IS NULL THEN
            -- Qualify distinct revisions independently, even when their public rule IDs coincide.
            SELECT f.id INTO finding FROM findings f WHERE f.run_id=engine_run AND f.rule_id=pin.rule_id AND f.lake_derived
                AND f.source->>'rule_digest'=pin.rule_digest AND f.source->>'rule_version'=pin.rule_version;
            IF NOT FOUND THEN
                finding := gen_random_uuid();
                INSERT INTO findings(id,case_id,ref,kind,title,severity,certainty,summary,occurred_at,uncertainty_s,source,created_by,
                    rule_id,rule_authors,evidence_id,run_id,first_seen,last_seen,lake_derived)
                    VALUES (finding,p_case,'L-'||finding::text,'rule_match',pin.rule_id,'info','observed','Rule matched: '||pin.rule_id,projection_utc,projection_uncertainty,
                        jsonb_build_object('engine',pin.engine,'engine_version',pin.engine_version,'rule_digest',pin.rule_digest,'rule_version',pin.rule_version),
                        'detect',pin.rule_id,pin.authors,p_evidence,engine_run,projection_utc,projection_utc,true);
                INSERT INTO finding_evidence(finding_id,evidence_id,locator,lake_derived)
                    VALUES (finding,p_evidence,jsonb_build_object('type','lake_match'),true);
            END IF;
            INSERT INTO finding_occurrences(finding_id,case_id,evidence_id,channel,event_id,record_id,happened_at,fields,lake_locator,time_as_claimed)
                VALUES (finding,p_case,p_evidence,'',0,0,projection_utc,jsonb_build_object('locator',raw_locator,'event_id',event_key),raw_locator,projection_claim)
                RETURNING id INTO occurrence;
            UPDATE findings SET occurrence_count=occurrence_count+1,first_seen=LEAST(first_seen,projection_utc),
                last_seen=GREATEST(last_seen,projection_utc) WHERE id=finding;
        END IF;

        IF (SELECT count(*) FROM lake_detection_receipts r WHERE r.case_id=p_case AND r.evidence_id=p_evidence
            AND r.scope_generation=grant_version AND r.occurrence_id=occurrence)>=127 THEN
            RAISE EXCEPTION 'lake occurrence receipt limit reached' USING ERRCODE='54000';
        END IF;
        IF legacy_occurrence IS NOT NULL THEN
            legacy_data := jsonb_build_object('RuleID',legacy_pin.rule_id,'RuleDigest',legacy_pin.rule_digest,'RuleVersion',legacy_pin.rule_version,
                'Engine',legacy_pin.engine,'EngineVersion',legacy_pin.engine_version,'CanonicalDetectorID',legacy_pin.canonical_detector_id,
                'Authors',legacy_pin.authors,'EventID',event_key,'Ref',raw_ref);
            INSERT INTO lake_detection_receipts VALUES (p_job,grant_version,p_attempt,p_case,p_evidence,legacy_run,occurrence,
                legacy_pin.engine,legacy_pin.rule_digest,legacy_pin.rule_id,legacy_pin.rule_version,event_key,raw_locator,legacy_pin.canonical_detector_id,legacy_data);
        END IF;
        INSERT INTO lake_detection_receipts VALUES (p_job,grant_version,p_attempt,p_case,p_evidence,engine_run,occurrence,
            pin.engine,pin.rule_digest,pin.rule_id,pin.rule_version,event_key,raw_locator,pin.canonical_detector_id,
            jsonb_build_object('RuleID',pin.rule_id,'RuleDigest',pin.rule_digest,'RuleVersion',pin.rule_version,'Engine',pin.engine,
                'EngineVersion',pin.engine_version,'CanonicalDetectorID',pin.canonical_detector_id,'Authors',pin.authors,
                'PackDigest',pin.pack_digest,'CompilerVersion',pin.compiler_version,'FieldMapVersion',pin.field_map_version,
                'ParserVersion',COALESCE(incoming->>'ParserVersion',''),'SchemaVersion',COALESCE(incoming->>'SchemaVersion',''),
                'MappingVersion',COALESCE(incoming->>'MappingVersion',''),'GenerationID',COALESCE(incoming->>'GenerationID',''),
                'SegmentID',COALESCE(incoming->>'SegmentID',''),'Ref',raw_ref,'EventID',event_key,'FileOffsets',offsets,'Time',event_time));
        IF is_new_event THEN
            UPDATE detection_runs SET matched_events=matched_events+1 WHERE id=engine_run;
        END IF;
    END LOOP;

    -- A long batch must roll back if its authority expires before completion.
    IF analysis_live(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_attempt) IS NOT TRUE THEN RAISE SQLSTATE 'FX002'; END IF;
    IF jsonb_array_length(p_matches)>0 THEN PERFORM analysis_dirty(p_case,p_evidence); END IF;
    RETURN true;
EXCEPTION WHEN SQLSTATE 'FX002' THEN
    RETURN false;
END
$$;

CREATE FUNCTION lake_detection_read_scope(p_case uuid,p_evidence uuid,p_actor uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT s.generation FROM analysis_sources s JOIN analysis_readers reader USING (case_id,evidence_id)
    JOIN cases c ON c.id=s.case_id JOIN operators o ON o.id=reader.actor_id
    WHERE s.case_id=p_case AND s.evidence_id=p_evidence AND reader.actor_id=p_actor
        AND o.disabled_at IS NULL AND o.investigator
        AND CASE WHEN EXISTS (SELECT FROM reach_cases rc WHERE rc.case_id=c.id)
            THEN EXISTS (SELECT FROM reach_read_memberships(c.id,o.id)) ELSE c.created_by=o.id END
        AND analysis_scope_live(s.case_id,s.evidence_id,s.generation)
$$;

CREATE FUNCTION lake_read_match_receipts(p_case uuid,p_evidence uuid,p_actor uuid,p_occurrence bigint) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT jsonb_agg(r.match_record||jsonb_build_object('OccurrenceID',r.occurrence_id,'JobID',r.job_id,
        'RunID',r.run_id,'LeaseGeneration',r.lease_generation) ORDER BY r.engine,r.rule_id,r.job_id)
    FROM lake_detection_receipts r
    WHERE r.case_id=p_case AND r.evidence_id=p_evidence AND r.occurrence_id=p_occurrence
        AND r.scope_generation=lake_detection_read_scope(p_case,p_evidence,p_actor)
$$;

CREATE FUNCTION lake_find_occurrences(p_case uuid,p_evidence uuid,p_actor uuid,p_after bigint,p_limit integer) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    WITH scope AS MATERIALIZED (SELECT lake_detection_read_scope(p_case,p_evidence,p_actor) AS generation),
    page AS (
        SELECT DISTINCT r.occurrence_id FROM lake_detection_receipts r,scope
        WHERE r.case_id=p_case AND r.evidence_id=p_evidence AND r.scope_generation=scope.generation
            AND r.occurrence_id>p_after
        ORDER BY r.occurrence_id LIMIT LEAST(GREATEST(p_limit,0),200)+1
    )
    SELECT COALESCE((SELECT jsonb_agg(jsonb_build_object('OccurrenceID',o.id,'FindingID',o.finding_id) ORDER BY o.id)
        FROM page JOIN finding_occurrences o ON o.id=page.occurrence_id AND o.case_id=p_case AND o.evidence_id=p_evidence),'[]'::jsonb)
    FROM scope WHERE scope.generation IS NOT NULL AND p_after>=0 AND p_limit BETWEEN 1 AND 200
$$;

DO $paths$
DECLARE
    s name := current_schema();
    f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('lake_match_event_id','lake_locator_order','lake_valid_match_locator','lake_add_matches',
            'lake_detection_read_scope','lake_read_match_receipts','lake_find_occurrences')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

REVOKE ALL ON lake_detection_rules,lake_detection_legacy_refs,lake_detection_receipts
    FROM PUBLIC,fartex_api,fartex_agents,fartex_detect,fartex_collector,fartex_normalizer,fartex_scanner;
GRANT EXECUTE ON FUNCTION lake_add_matches(uuid,uuid,uuid,text,text,text,bigint,jsonb) TO fartex_scanner;
GRANT EXECUTE ON FUNCTION lake_read_match_receipts(uuid,uuid,uuid,bigint),lake_find_occurrences(uuid,uuid,uuid,bigint,integer) TO fartex_api;
