-- Match evidence.HashEntry over stored jsonb. Go sorts UTF-8 keys by byte,
-- escapes HTML and the JS line separators, and emits no insignificant spaces.
CREATE FUNCTION custody_json(v jsonb) RETURNS text
LANGUAGE plpgsql IMMUTABLE STRICT AS $$
BEGIN
    CASE jsonb_typeof(v)
    WHEN 'object' THEN
        RETURN (SELECT '{' || coalesce(string_agg(custody_json(to_jsonb(key)) || ':' ||
            custody_json(value), ',' ORDER BY key COLLATE "C"), '') || '}' FROM jsonb_each(v));
    WHEN 'array' THEN
        RETURN (SELECT '[' || coalesce(string_agg(custody_json(value), ',' ORDER BY ordinality), '') ||
            ']' FROM jsonb_array_elements(v) WITH ORDINALITY);
    WHEN 'string' THEN
        RETURN replace(replace(replace(replace(replace(v::text,
            '<', E'\\u003c'), '>', E'\\u003e'), '&', E'\\u0026'),
            chr(8232), E'\\u2028'), chr(8233), E'\\u2029');
    ELSE
        RETURN v::text;
    END CASE;
END
$$;

-- Keep the audit anchor in the same operation even for direct SQL callers.
CREATE FUNCTION custody_append(p_id uuid, p_at timestamptz, p_actor text, p_action text, p_detail jsonb)
RETURNS TABLE(id bigint, prev_hash text, entry_hash text)
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    caller name := coalesce(nullif(current_setting('role'), 'none'), session_user);
    item evidence%ROWTYPE;
    payload jsonb;
    stamp text;
BEGIN
    IF (CASE caller
        WHEN 'fartex_api' THEN p_action IN ('received','duplicate_add','read','verify_failed')
            AND EXISTS (SELECT FROM operators WHERE name=p_actor)
        WHEN 'fartex_collector' THEN p_actor='collector' AND p_action IN ('received','duplicate_add')
        WHEN 'fartex_detect' THEN p_actor='detect' AND p_action='verify_failed'
        ELSE caller=current_user
    END) IS NOT TRUE THEN
        RAISE EXCEPTION 'custody action denied' USING ERRCODE='42501';
    END IF;

    -- A transaction-wide snapshot could still see a stale tail after waiting.
    IF current_setting('transaction_isolation') NOT IN ('read committed','read uncommitted') THEN
        RAISE EXCEPTION 'custody append requires read committed';
    END IF;
    SELECT e.* INTO STRICT item FROM evidence e JOIN cases c ON c.id=e.case_id
        WHERE e.id=p_id FOR UPDATE OF c;
    SELECT ce.entry_hash INTO prev_hash FROM custody_events ce
        WHERE ce.evidence_id=p_id ORDER BY ce.id DESC LIMIT 1;
    IF (prev_hash IS NULL) <> (p_action='received') THEN
        RAISE EXCEPTION 'invalid initial custody event' USING ERRCODE='42501';
    END IF;
    prev_hash := coalesce(prev_hash, item.sha256);
    stamp := rtrim(rtrim(to_char(p_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US'),'0'),'.') || 'Z';
    payload := jsonb_build_object('evidence_id',p_id,'at',stamp,'actor',p_actor,
        'action',p_action,'detail',p_detail);
    IF item.custody_format >= 2 THEN
        payload := payload || jsonb_build_object('case_id',item.case_id);
    END IF;
    entry_hash := encode(sha256(convert_to(prev_hash || custody_json(payload),'UTF8')),'hex');
    INSERT INTO custody_events AS ce(evidence_id,at,actor,action,detail,prev_hash,entry_hash)
        VALUES(p_id,p_at,p_actor,p_action,p_detail,prev_hash,entry_hash) RETURNING ce.id INTO id;
    INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
        VALUES(p_at,p_actor,CASE WHEN p_action='received' THEN 'evidence.added' ELSE 'custody.'||p_action END,
            'evidence',p_id::text,jsonb_build_object('case_id',item.case_id,'custody_id',id,
                'entry_hash',entry_hash,'sha256',item.sha256));
    RETURN NEXT;
END
$$;

-- A definer runs as the owner, so the reach_protect_receipt trigger alone
-- would not protect reach.*. Admit only actions from ledger.writeAudit and
-- reserve evidence entry_hash receipts exclusively for custody_append.
CREATE FUNCTION audit_append(p_at timestamptz, p_actor text, p_action text, p_type text, p_id text, p_detail jsonb)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    caller name := coalesce(nullif(current_setting('role'), 'none'), session_user);
BEGIN
    IF p_detail ? 'entry_hash' OR (CASE caller
        WHEN 'fartex_api' THEN
            (p_action='session.login_failed' AND p_actor='anonymous') OR
            (p_action='auth.purged' AND p_actor='system') OR
            (p_action IN ('case.created','case.status','collection.requested','collection.cancelled',
                'custody.checkpoint','detection.requested','lake.query_refused','session.logout')
             AND EXISTS (SELECT FROM operators WHERE name=p_actor OR id::text=p_actor))
        WHEN 'fartex_detect' THEN p_actor='detect' AND p_action IN
            ('detection.done','detection.partial','detection.failed')
        WHEN 'fartex_collector' THEN p_actor='collector' AND p_action IN
            ('collection.queued','collection.waiting_endpoint','collection.running','collection.transferring',
             'collection.done','collection.partial','collection.failed','collection.cancelled',
             'collection.expired','collection.flow_attached')
        WHEN 'fartex_briefs' THEN p_action IN ('brief.schedule','brief.issue','brief.download')
            AND EXISTS (SELECT FROM operators WHERE id::text=p_actor)
        ELSE caller=current_user
    END) IS NOT TRUE THEN
        RAISE EXCEPTION 'audit action denied' USING ERRCODE='42501';
    END IF;
    INSERT INTO audit_log(at,actor,action,object_type,object_id,detail)
        VALUES(p_at,p_actor,p_action,p_type,p_id,p_detail);
END
$$;

DO $paths$
DECLARE s name := current_schema(); f regprocedure;
BEGIN
    FOREACH f IN ARRAY ARRAY['custody_json(jsonb)'::regprocedure,
        'custody_append(uuid,timestamptz,text,text,jsonb)'::regprocedure,
        'audit_append(timestamptz,text,text,text,text,jsonb)'::regprocedure]
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

REVOKE INSERT ON custody_events, audit_log FROM fartex_api, fartex_collector, fartex_detect;
REVOKE USAGE ON SEQUENCE custody_events_id_seq, audit_log_id_seq FROM fartex_api, fartex_collector, fartex_detect;
REVOKE INSERT ON audit_log FROM fartex_briefs;
REVOKE USAGE ON SEQUENCE audit_log_id_seq FROM fartex_briefs;
GRANT EXECUTE ON FUNCTION custody_append(uuid,timestamptz,text,text,jsonb)
    TO fartex_api, fartex_collector, fartex_detect;
GRANT EXECUTE ON FUNCTION audit_append(timestamptz,text,text,text,text,jsonb)
    TO fartex_api, fartex_collector, fartex_detect, fartex_briefs;
