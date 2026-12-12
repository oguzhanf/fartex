-- M1c security review: one database role for each service, with only the rights
-- that its code needs. Until now every service connected as the owner.
--
-- The owner (the role that created the tables, the superuser of the database
-- container) is used only by the one-shot migration step. It runs this file, so
-- this file is the only place that grants anything. A service role:
--   * can sign in (LOGIN) and has a connection limit, but is not a superuser, does
--     not create databases or roles, does not replicate and does not bypass row
--     security; it inherits nothing (it is a member of no role, so it holds no pg_*
--     rights such as COPY ... PROGRAM);
--   * owns nothing, so it cannot disable a trigger, alter a table or grant rights;
--   * has no password here. The password is set by the migration step (ALTER ROLE
--     with a SCRAM verifier) from a secret file, never from a file of this
--     repository. Without a password the role cannot sign in over the network.
--
-- This file must be the LAST migration that adds a table or a column: a table
-- that it does not name is not reachable by any service role, and
-- roles_db_test.go fails until the table has a decision. It can run again: it
-- takes all rights away and grants them again.
--
-- It works in the schema that is current when it runs (the "public" schema of a
-- real ledger; a schema of its own in the tests).

DO $roles$
DECLARE
    s        text := current_schema();
    r        text;
    g        text;
    parts    text[];
    limits   jsonb := '{"fartex_api": 64, "fartex_collector": 32, "fartex_detect": 32}';
    -- role | table | privileges. A privilege with a column list is a column-level grant.
    grants   text[] := ARRAY[
        -- The services read the schema version (to wait for the migration step) and nothing else of it.
        'fartex_api|schema_migrations|SELECT',
        'fartex_collector|schema_migrations|SELECT',
        'fartex_detect|schema_migrations|SELECT',
        -- ledger_meta: the api reads versions; collector and detect record theirs.
        'fartex_api|ledger_meta|SELECT',
        'fartex_collector|ledger_meta|SELECT, INSERT, UPDATE',
        'fartex_detect|ledger_meta|SELECT, INSERT, UPDATE',
        -- Sign-in belongs to the api alone.
        'fartex_api|operators|SELECT, INSERT, UPDATE (name)',
        'fartex_api|login_links|SELECT, INSERT, UPDATE, DELETE',
        'fartex_api|sessions|SELECT, INSERT, UPDATE, DELETE',
        -- Cases.
        'fartex_api|cases|SELECT, INSERT, UPDATE (updated_at, status, title)',
        'fartex_collector|cases|SELECT (id, updated_at), UPDATE (updated_at)',
        'fartex_detect|cases|SELECT (id, updated_at, finding_seq), UPDATE (updated_at, finding_seq)',
        -- Evidence: its identity columns never change (a trigger also says so); only
        -- event_log may be set, by the services that add evidence.
        'fartex_api|evidence|SELECT, INSERT, UPDATE (event_log)',
        'fartex_collector|evidence|SELECT, INSERT, UPDATE (event_log)',
        'fartex_detect|evidence|SELECT',
        -- Custody, events and audit are append only: INSERT and SELECT, never UPDATE or DELETE.
        'fartex_api|custody_events|SELECT, INSERT',
        'fartex_collector|custody_events|SELECT, INSERT',
        'fartex_detect|custody_events|SELECT, INSERT',
        'fartex_api|case_events|SELECT, INSERT',
        'fartex_collector|case_events|SELECT, INSERT',
        'fartex_detect|case_events|SELECT, INSERT',
        'fartex_api|audit_log|SELECT, INSERT',
        'fartex_collector|audit_log|SELECT, INSERT',
        'fartex_detect|audit_log|SELECT, INSERT',
        -- The job queue: each service enqueues, claims and ends jobs.
        'fartex_api|jobs|SELECT, INSERT, UPDATE',
        'fartex_collector|jobs|SELECT, INSERT, UPDATE, DELETE',
        'fartex_detect|jobs|SELECT, INSERT, UPDATE',
        -- Findings are written by the detection service; the api reads them.
        'fartex_api|findings|SELECT',
        'fartex_detect|findings|SELECT, INSERT, UPDATE (occurrence_count, first_seen, last_seen)',
        'fartex_api|finding_evidence|SELECT',
        'fartex_detect|finding_evidence|SELECT, INSERT',
        -- Collections and endpoints: the api requests, the collector does the work.
        'fartex_api|endpoints|SELECT (id, collector_client_id, hostname, os, first_seen_at, last_seen_at)',
        'fartex_collector|endpoints|SELECT, INSERT, UPDATE (hostname, os, last_seen_at, raw)',
        'fartex_detect|endpoints|SELECT (id, hostname)',
        'fartex_api|collections|SELECT, INSERT, UPDATE (status, flow_id, message, stats, started_at, finished_at)',
        'fartex_collector|collections|SELECT, UPDATE (status, flow_id, stats, message, started_at, finished_at, start_intent_at)',
        'fartex_detect|collections|SELECT (id, case_id, endpoint_id)',
        'fartex_api|collection_files|SELECT',
        'fartex_collector|collection_files|SELECT, INSERT, UPDATE (status, evidence_id, size_bytes, reason, at)',
        'fartex_detect|collection_files|SELECT (collection_id, evidence_id, at)',
        -- Detection: written by the detection service, read by the api.
        'fartex_api|detection_runs|SELECT',
        'fartex_detect|detection_runs|SELECT, INSERT, UPDATE',
        'fartex_detect|detection_match_keys|SELECT, INSERT',
        'fartex_api|entities|SELECT',
        'fartex_detect|entities|SELECT, INSERT, UPDATE (first_seen, last_seen)',
        'fartex_api|finding_occurrences|SELECT',
        'fartex_detect|finding_occurrences|SELECT, INSERT',
        'fartex_api|finding_entities|SELECT',
        'fartex_detect|finding_entities|SELECT, INSERT',
        'fartex_api|edges|SELECT',
        'fartex_detect|edges|SELECT, INSERT, UPDATE (count, first_seen, last_seen, certainty)',
        'fartex_api|edge_sources|SELECT',
        'fartex_detect|edge_sources|SELECT, INSERT',
        'fartex_detect|graph_events|SELECT, INSERT'
    ];
    -- role | sequence. USAGE only: nextval and currval, never setval.
    seqs     text[] := ARRAY[
        'fartex_api|case_ref_seq',
        'fartex_api|custody_events_id_seq', 'fartex_collector|custody_events_id_seq', 'fartex_detect|custody_events_id_seq',
        'fartex_api|case_events_id_seq', 'fartex_collector|case_events_id_seq', 'fartex_detect|case_events_id_seq',
        'fartex_api|audit_log_id_seq', 'fartex_collector|audit_log_id_seq', 'fartex_detect|audit_log_id_seq',
        'fartex_detect|finding_occurrences_id_seq'
    ];
BEGIN
    FOREACH r IN ARRAY ARRAY['fartex_api', 'fartex_collector', 'fartex_detect'] LOOP
        -- Roles belong to the whole database server, not to one database. Two
        -- migrations in two databases of one server (only tests do that) must not
        -- stop each other, so a role that exists is not written again.
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r) THEN
            BEGIN
                EXECUTE format('CREATE ROLE %I', r);
            EXCEPTION WHEN duplicate_object OR unique_violation THEN
                NULL;
            END;
        END IF;
        -- The attributes are put back when a role was changed by hand. The
        -- password is not touched here.
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r AND rolcanlogin AND NOT rolsuper AND NOT rolcreatedb
                       AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls AND NOT rolinherit
                       AND rolconnlimit = (limits ->> r)::int) THEN
            EXECUTE format('ALTER ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT CONNECTION LIMIT %s',
                           r, (limits ->> r)::int);
        END IF;
        EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM %I', s, r);
        EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM %I', s, r);
        EXECUTE format('REVOKE ALL ON SCHEMA %I FROM %I', s, r);
        EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I', s, r);
        EXECUTE format('REVOKE ALL ON DATABASE %I FROM %I', current_database(), r);
        EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), r);
    END LOOP;
    -- No temporary tables and no new objects for anyone but the owner.
    EXECUTE format('REVOKE TEMPORARY ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('REVOKE CREATE ON SCHEMA %I FROM PUBLIC', s);

    FOREACH g IN ARRAY grants LOOP
        parts := string_to_array(g, '|');
        EXECUTE format('GRANT %s ON TABLE %I.%I TO %I', parts[3], s, parts[2], parts[1]);
    END LOOP;
    FOREACH g IN ARRAY seqs LOOP
        parts := string_to_array(g, '|');
        EXECUTE format('GRANT USAGE ON SEQUENCE %I.%I TO %I', s, parts[2], parts[1]);
    END LOOP;
END
$roles$;
