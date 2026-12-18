package launcher

// The target has just been migrated by ledger-init. All identifiers below
// come from that fresh catalog. Keep schema_migrations and replace any other
// seeded rows, including receipts that are normally protected from truncation.
// Suppress application side effects while copying their already-recorded
// results. Foreign keys stay active, with checks deferred across COPY order.
const beginRestoreSQL = `BEGIN;
SET LOCAL search_path = pg_catalog, public;
SET LOCAL client_encoding = 'UTF8';
SET LOCAL row_security = off;
SET LOCAL log_error_verbosity = terse;
CREATE TEMP TABLE restore_fks ON COMMIT DROP AS
    SELECT conrelid::regclass AS relation, conname
    FROM pg_constraint
    WHERE connamespace = 'public'::regnamespace AND contype = 'f' AND NOT condeferrable;
DO $prepare$
DECLARE
    fk record;
    target regclass;
    targets text;
BEGIN
    FOR fk IN TABLE pg_temp.restore_fks LOOP
        EXECUTE format('ALTER TABLE %s ALTER CONSTRAINT %I DEFERRABLE', fk.relation, fk.conname);
    END LOOP;
    FOR target IN
        SELECT oid::regclass FROM pg_class
        WHERE relnamespace = 'public'::regnamespace AND relkind = 'r' AND relname <> 'schema_migrations'
    LOOP
        EXECUTE format('ALTER TABLE %s DISABLE TRIGGER USER', target);
        targets := concat_ws(', ', targets, target);
    END LOOP;
    EXECUTE 'TRUNCATE TABLE ' || targets;
END
$prepare$;
SET CONSTRAINTS ALL DEFERRED;
`

// Force every pending check before changing table metadata. Only reverse
// changes made above, preserving originally deferrable keys. Transactional
// RESTART uses the loaded rows, never sequence commands from the archive.
const finishRestoreSQL = `SET CONSTRAINTS ALL IMMEDIATE;
DO $finish$
DECLARE
    fk record;
    target regclass;
    owned record;
    next_id bigint;
BEGIN
    -- COPY loads the original links with user triggers disabled. Validate
    -- them before any new receipt can advance either imported head.
    IF public.containment_audit_valid() IS NOT TRUE THEN
        RAISE EXCEPTION 'invalid containment audit chain';
    END IF;
    FOR fk IN TABLE pg_temp.restore_fks LOOP
        EXECUTE format('ALTER TABLE %s ALTER CONSTRAINT %I NOT DEFERRABLE', fk.relation, fk.conname);
    END LOOP;
    FOR target IN
        SELECT oid::regclass FROM pg_class
        WHERE relnamespace = 'public'::regnamespace AND relkind = 'r' AND relname <> 'schema_migrations'
    LOOP
        EXECUTE format('ALTER TABLE %s ENABLE TRIGGER USER', target);
    END LOOP;
    -- Include trigger-allocated IDs. Their owned sequences have no column default.
    FOR owned IN
        SELECT c.oid::regclass AS relation, a.attname,
               pg_get_serial_sequence(c.oid::regclass::text, a.attname)::regclass AS seq
        FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
        WHERE c.relnamespace = 'public'::regnamespace AND c.relkind = 'r'
          AND a.attnum > 0 AND NOT a.attisdropped
    LOOP
        IF owned.seq IS NOT NULL THEN
            EXECUTE format('SELECT greatest(max(%I), 0) + 1 FROM %s', owned.attname, owned.relation) INTO next_id;
            EXECUTE format('ALTER SEQUENCE %s RESTART WITH %s', owned.seq, next_id);
        END IF;
    END LOOP;
    SELECT greatest(max(substring(ref FROM '^C-([0-9]+)$')::bigint), 0) + 1 INTO next_id FROM public.cases;
    EXECUTE format('ALTER SEQUENCE public.case_ref_seq RESTART WITH %s', next_id);
END
$finish$;
SELECT public.cancel_restored_approvals();
COMMIT;
`
