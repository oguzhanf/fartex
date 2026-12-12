-- M1a security review: append-only tables and the custody payload format.
--
-- custody_format says which rules hash the custody entries of an evidence row.
--   1  legacy: written before the case id joined the hashed payload; the
--      received entry holds no sha256. Rows that exist when this migration runs
--      get 1. They are checked by their own rules and marked legacy; they are
--      not reported as inconsistent.
--   2  current: the hashed payload holds case_id, and the received entry holds
--      sha256, size_bytes, kind and original_name.
-- New rows get 2.
ALTER TABLE evidence ADD COLUMN custody_format smallint NOT NULL DEFAULT 1;
ALTER TABLE evidence ALTER COLUMN custody_format SET DEFAULT 2;

-- custody_events, audit_log and case_events are append only. The refusal is in
-- the database, so a bug in the application cannot edit them. Someone who owns
-- the database can still drop a trigger; the custody chain and the audit tail
-- check are there to show that.
CREATE FUNCTION fartex_refuse_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% on % is refused: the table is append-only', TG_OP, TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER custody_events_append_only BEFORE UPDATE OR DELETE ON custody_events
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER custody_events_no_truncate BEFORE TRUNCATE ON custody_events
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

CREATE TRIGGER audit_log_append_only BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER audit_log_no_truncate BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

CREATE TRIGGER case_events_append_only BEFORE UPDATE OR DELETE ON case_events
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER case_events_no_truncate BEFORE TRUNCATE ON case_events
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

-- evidence is never deleted, and its identity never changes. Every column is
-- part of its identity today. A column that may change later is left out of
-- this list on purpose.
CREATE FUNCTION fartex_protect_evidence() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'DELETE on evidence is refused: evidence is protected and never removed'
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF (NEW.id, NEW.case_id, NEW.sha256, NEW.size_bytes, NEW.kind, NEW.original_name, NEW.source,
        NEW.stored_at, NEW.collected_at, NEW.added_at, NEW.added_by, NEW.custody_format)
       IS DISTINCT FROM
       (OLD.id, OLD.case_id, OLD.sha256, OLD.size_bytes, OLD.kind, OLD.original_name, OLD.source,
        OLD.stored_at, OLD.collected_at, OLD.added_at, OLD.added_by, OLD.custody_format) THEN
        RAISE EXCEPTION 'UPDATE on evidence is refused: its identity columns are protected'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER evidence_protected BEFORE UPDATE OR DELETE ON evidence
    FOR EACH ROW EXECUTE FUNCTION fartex_protect_evidence();
CREATE TRIGGER evidence_no_truncate BEFORE TRUNCATE ON evidence
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();
