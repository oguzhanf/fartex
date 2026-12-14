-- A normal restore recreates the database and ledger objects. Their physical
-- identities are excluded from logical dumps, so a retained external credential
-- volume cannot authorize restored grants. The migration owner must be able to
-- read the cluster identifier to distinguish database OIDs across clusters.
CREATE FUNCTION credential_broker_incarnation() RETURNS text
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    cluster_id text;
    database_id oid;
    migration_table oid;
BEGIN
    SELECT system_identifier::text INTO STRICT cluster_id FROM pg_catalog.pg_control_system();
    SELECT oid INTO STRICT database_id FROM pg_catalog.pg_database WHERE datname=current_database();
    migration_table := to_regclass('schema_migrations')::oid;
    IF cluster_id IS NULL OR migration_table IS NULL THEN
        RAISE EXCEPTION 'credential store ledger identity unavailable' USING ERRCODE='42501';
    END IF;
    RETURN concat_ws('-',cluster_id,database_id,migration_table);
END
$$;

-- The caller has execution identifiers only. Derive the case from the approval
-- and use the existing guarded path for the exact active worker lease, current
-- scope, approval/revocation, audit entries and limits. A recorded dispatch
-- intent must still exist for that worker and lease generation.
CREATE FUNCTION credential_broker_open_authority(p_collection uuid,p_job uuid,p_worker text,p_generation int,p_incarnation text)
RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    approved_case uuid;
    live jsonb;
    intent_until timestamptz;
    stop_at timestamptz;
BEGIN
    IF p_incarnation IS DISTINCT FROM credential_broker_incarnation() THEN
        RAISE EXCEPTION 'current credential store required' USING ERRCODE='42501';
    END IF;
    SELECT q.case_id INTO approved_case FROM reach_decisions d JOIN reach_requests q ON q.id=d.request_id
        WHERE d.collection_id=p_collection AND d.job_id=p_job AND d.kind='approved';
    IF NOT FOUND THEN
        RAISE EXCEPTION 'current collection approval required' USING ERRCODE='42501';
    END IF;
    live := brokered_live(approved_case,p_collection,p_job,p_worker,p_generation);
    SELECT access_until INTO intent_until FROM brokered_sessions
        WHERE collection_id=p_collection AND generation=p_generation AND worker=p_worker AND closed_at IS NULL;
    stop_at := LEAST(intent_until,(live->>'deadline')::timestamptz,(live->'scope'->>'expires_at')::timestamptz);
    IF intent_until IS NULL OR (live->>'deadline') IS NULL OR stop_at<=clock_timestamp() THEN
        RAISE EXCEPTION 'current collection session required' USING ERRCODE='42501';
    END IF;
    RETURN jsonb_set(live,'{deadline}',to_jsonb(stop_at));
END
$$;

DO $paths$
DECLARE
    s text := current_schema();
    f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace
        AND proname IN ('credential_broker_incarnation','credential_broker_open_authority')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

GRANT EXECUTE ON FUNCTION credential_broker_incarnation(),credential_broker_open_authority(uuid,uuid,text,int,text) TO fartex_connectors;
