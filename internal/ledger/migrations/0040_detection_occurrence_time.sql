-- Native rule findings start with occurred_at = first_seen. Preserve that
-- relation when an earlier or first dated event arrives in a later batch,
-- without granting the detector direct writes to occurred_at.
CREATE FUNCTION sync_detection_occurrence_time() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.occurred_at := NEW.first_seen;
    RETURN NEW;
END
$$;
REVOKE ALL ON FUNCTION sync_detection_occurrence_time() FROM PUBLIC;

CREATE TRIGGER detection_occurrence_time BEFORE UPDATE OF first_seen ON findings
    FOR EACH ROW WHEN (OLD.kind = 'rule_match' AND NOT OLD.lake_derived
        AND NEW.first_seen IS NOT NULL AND (OLD.first_seen IS NULL OR NEW.first_seen < OLD.first_seen))
    EXECUTE FUNCTION sync_detection_occurrence_time();
