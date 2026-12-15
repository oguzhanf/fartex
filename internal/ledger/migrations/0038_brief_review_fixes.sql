-- Preserve the clock's write paths and grants. As in 0027, require exactly
-- one matching fragment in the owner-defined routine before replacing it.
DO $clock$
DECLARE
    definition text;
    original constant text := replace($old$INTO result FROM brief_deadlines d WHERE d.case_id=c
            AND (d.result->>'trigger_id'='' OR brief_base_ref(c,d.result->'basis',stamp))
            AND (NOT d.result ? 'receipt' OR brief_base_ref(c,d.result#>'{receipt,basis}',stamp));$old$, chr(13), '');
    replacement constant text := $new$INTO result FROM (
            SELECT latest.* FROM (
                SELECT DISTINCT ON (lane) id, recorded_at, revision, d.result
                FROM brief_deadlines d WHERE d.case_id=c
                ORDER BY lane, revision DESC
            ) latest
            -- An inaccessible current revision must never reveal its predecessor.
            WHERE (latest.result->>'trigger_id'='' OR brief_base_ref(c,latest.result->'basis',stamp))
              AND (NOT latest.result ? 'receipt' OR brief_base_ref(c,latest.result#>'{receipt,basis}',stamp))
            ORDER BY latest.recorded_at DESC, latest.revision DESC, latest.id
            LIMIT 256
        ) d;$new$;
BEGIN
    SELECT replace(pg_get_functiondef(p.oid),chr(13),'') INTO STRICT definition FROM pg_proc p
        WHERE p.oid='brief_clock(uuid,uuid,text,jsonb)'::regprocedure
          AND p.pronamespace=current_schema()::regnamespace
          AND p.proowner=current_user::regrole AND p.prosecdef;
    IF cardinality(string_to_array(definition,original))<>2 THEN
        RAISE EXCEPTION 'unexpected brief_clock list query';
    END IF;
    EXECUTE replace(definition,original,replacement);
    EXECUTE format('ALTER FUNCTION brief_clock(uuid,uuid,text,jsonb) SET search_path TO pg_catalog, %I, pg_temp',current_schema());
END
$clock$;
REVOKE ALL ON FUNCTION brief_clock(uuid,uuid,text,jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION brief_clock(uuid,uuid,text,jsonb) TO fartex_api;
