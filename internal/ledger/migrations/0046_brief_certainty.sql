-- Brief support policy. Provisional, awaiting owner. Only the owner can
-- provision these scoped sources. An existing finding starts unreviewed.
ALTER TABLE brief_sources ADD COLUMN reviewed boolean NOT NULL DEFAULT false;

-- The single support table for factual claims. Return the strongest level
-- available on this exact topic. A contradictory citation never contributes.
-- brief_claim separately verifies visibility, currency, cutoff, and the
-- recorded rationale and exact basis of the non-factual judgement level.
CREATE FUNCTION brief_certainty(c uuid,x jsonb) RETURNS text
LANGUAGE sql STABLE AS $$
    SELECT CASE
        WHEN bool_or((s.kind='finding' AND s.reviewed) OR
            (s.kind IN ('evidence','observation','effect') AND s.independently_verified))
            THEN 'confirmed'
        WHEN bool_or(s.kind IN ('third_party_statement','observation','finding','evidence',
            'effect','deadline','event_awareness','event_submission'))
            THEN 'reported'
        ELSE 'uncertain' END
    FROM jsonb_array_elements(x->'support') r
    JOIN brief_sources s ON s.case_id=c AND s.topic_key=x->>'topic_key'
        AND s.kind=r->>'kind' AND s.source_id=r->>'id' AND s.revision::text=r->>'revision'
        AND s.digest=r->>'digest' AND s.locator=r->>'locator'
        AND s.readable AND NOT s.restricted AND NOT s.withdrawn
$$;
REVOKE ALL ON FUNCTION brief_certainty(uuid,jsonb) FROM PUBLIC;

-- As in 0038, keep all existing validation and grants. Require a single
-- matching fragment in each installed owner routine before altering it.
DO $patch$
DECLARE
    def text;
    old_project constant text := $old$'text',s.body,'certainty','reported'$old$;
    new_project constant text := $new$'text',s.body,'certainty',
            CASE WHEN brief_certainty(c,jsonb_build_object('topic_key',s.topic_key,
                'support',jsonb_build_array(s.r)))='uncertain' THEN 'uncertain' ELSE 'reported' END$new$;
    check_claim constant text := $new$
    IF (CASE x->>'certainty'
        WHEN 'uncertain' THEN true
        WHEN 'reported' THEN brief_certainty(c,x) IN ('reported','confirmed')
        WHEN 'confirmed' THEN brief_certainty(c,x)='confirmed'
        WHEN 'judgement' THEN j<>''
        ELSE false END) IS NOT TRUE THEN
        RAISE EXCEPTION 'unsupported brief certainty';
    END IF;
    RETURN x;$new$;
    -- Supply the independent Go check with authoritative limits inside the
    -- same transaction. Reuse the exact locked sources, in request order.
    audit_end constant text := $old$jsonb_build_object('revision',rev::text));$old$;
    result_with_limits constant text := $new$
    IF p->'return_limits'='true'::jsonb AND (op='stage' OR (op='review' AND action='edit')) THEN
        RETURN jsonb_build_object('revision',result,'limits',(
            SELECT jsonb_agg(brief_certainty(c,x) ORDER BY n)
            FROM jsonb_array_elements(CASE WHEN op='stage' THEN p->'claims'
                ELSE jsonb_build_array(item) END) WITH ORDINALITY AS inputs(x,n)));
    END IF;$new$;
BEGIN
    SELECT replace(pg_get_functiondef(oid),chr(13),'') INTO STRICT def FROM pg_proc
        WHERE oid='brief_claim(uuid,jsonb,timestamptz)'::regprocedure
        AND pronamespace=current_schema()::regnamespace AND proowner=current_user::regrole;
    IF cardinality(string_to_array(def,'RETURN x;'))<>2 THEN
        RAISE EXCEPTION 'unexpected brief_claim body';
    END IF;
    EXECUTE replace(def,'RETURN x;',check_claim);

    SELECT replace(pg_get_functiondef(oid),chr(13),'') INTO STRICT def FROM pg_proc
        WHERE oid='brief_command(uuid,uuid,text,jsonb)'::regprocedure
        AND pronamespace=current_schema()::regnamespace AND proowner=current_user::regrole AND prosecdef;
    IF cardinality(string_to_array(def,old_project))<>2 OR
        cardinality(string_to_array(def,audit_end))<>2 THEN
        RAISE EXCEPTION 'unexpected brief_command body';
    END IF;
    def:=replace(def,old_project,new_project);
    -- Only the final return, after the audit write, can include limits.
    EXECUTE replace(def,audit_end,audit_end||result_with_limits);
END
$patch$;

-- Reject a non-member before touching any case lock. Hold every matching
-- assignment for a multi-stream snapshot and recheck it under the locks.
CREATE OR REPLACE FUNCTION brief_access(c uuid,a uuid,op text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    audience_ids text[];
BEGIN
    FOR pass IN 1..2 LOOP
        SELECT array_agg(b.id) INTO audience_ids FROM brief_audiences b
            JOIN cases k ON k.id=b.case_id AND k.status='open'
            JOIN operators o ON o.id=a AND o.disabled_at IS NULL AND o.investigator
            WHERE b.case_id=c AND (pass=1 OR b.id=ANY(audience_ids))
            AND NOT EXISTS (SELECT FROM reach_cases WHERE case_id=c)
            AND b.expires_at>clock_timestamp() AND graph_visible(c,b.proposer,NULL)
            AND CASE op
                WHEN 'read' THEN a IN (b.proposer,b.approver) OR a=ANY(b.recipients)
                WHEN 'review' THEN a=b.proposer
                WHEN 'approve' THEN a=b.approver
                WHEN 'download' THEN a=ANY(b.recipients)
                ELSE false END;
        IF audience_ids IS NULL THEN RETURN false; END IF;
        IF pass=1 THEN
            PERFORM FROM cases WHERE id=c AND status='open' FOR UPDATE;
            IF NOT FOUND THEN RETURN false; END IF;
            PERFORM FROM operators WHERE id=a AND disabled_at IS NULL AND investigator FOR SHARE;
            IF NOT FOUND THEN RETURN false; END IF;
            PERFORM FROM brief_audiences WHERE case_id=c AND id=ANY(audience_ids) ORDER BY id FOR SHARE;
            IF NOT FOUND THEN RETURN false; END IF;
        END IF;
    END LOOP;
    RETURN true;
END
$$;

DO $paths$
DECLARE f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY['brief_certainty(uuid,jsonb)'::regprocedure,
        'brief_access(uuid,uuid,text)'::regprocedure,'brief_claim(uuid,jsonb,timestamptz)'::regprocedure,
        'brief_command(uuid,uuid,text,jsonb)'::regprocedure] LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,current_schema());
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

-- Migrate mutable work only. A changed label always needs fresh human review.
-- Keep the exact original decisions, frozen records and issued bytes. The
-- read/release paths call brief_claim again and refuse unsupported history.
WITH limits AS (
    SELECT case_id,id,claim->>'certainty' AS old_level,
        brief_certainty(case_id,claim) AS ceiling FROM brief_claims
), mapped AS (
    SELECT case_id,id,old_level,CASE lower(btrim(old_level))
        WHEN 'judgement' THEN CASE WHEN old_level='judgement' THEN 'judgement' ELSE 'uncertain' END
        WHEN 'confirmed' THEN ceiling
        WHEN 'reported' THEN CASE WHEN ceiling='uncertain' THEN 'uncertain' ELSE 'reported' END
        WHEN 'observed' THEN CASE WHEN ceiling='uncertain' THEN 'uncertain' ELSE 'reported' END
        ELSE 'uncertain' END AS level FROM limits
), changed AS (
    UPDATE brief_claims b SET status='pending',decision=NULL,
        claim=b.claim||jsonb_build_object('certainty',m.level,
            'revision',((b.claim->>'revision')::bigint+1)::text)
    FROM mapped m WHERE b.case_id=m.case_id AND b.id=m.id AND m.old_level IS DISTINCT FROM m.level
    RETURNING b.case_id
)
UPDATE brief_work SET revision=revision+1 WHERE case_id IN (SELECT case_id FROM changed);
