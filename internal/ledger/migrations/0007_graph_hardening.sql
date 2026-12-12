-- M1c security review (2026-12-13): graph cost, hostile values, run limits.
--
-- No new tables: only indexes, columns and constraints. It runs on a ledger that
-- already holds M1a, M1b and M1c data, and its constraints cannot fail on that data.

-- The graph reads the links of each entity. edges_dst_idx exists since 0006; the
-- unique key (case_id, src, dst, kind) cannot serve a lookup by the source alone.
CREATE INDEX edges_src_idx ON edges (src_entity_id);

-- Record ids are 64-bit unsigned numbers in an event log (EventRecordID). bigint
-- holds only half of that range, so the columns become numeric(20,0), which holds
-- 0 to 18446744073709551615 exactly. The values that exist are kept.
ALTER TABLE detection_match_keys ALTER COLUMN record_id TYPE numeric(20,0);
ALTER TABLE finding_occurrences  ALTER COLUMN record_id TYPE numeric(20,0);
ALTER TABLE edge_sources         ALTER COLUMN record_id TYPE numeric(20,0);
ALTER TABLE graph_events         ALTER COLUMN record_id TYPE numeric(20,0);

ALTER TABLE detection_match_keys ADD CONSTRAINT detection_match_keys_record_id_ck CHECK (record_id >= 0 AND record_id <= 18446744073709551615);
ALTER TABLE finding_occurrences  ADD CONSTRAINT finding_occurrences_record_id_ck  CHECK (record_id >= 0 AND record_id <= 18446744073709551615);
ALTER TABLE edge_sources         ADD CONSTRAINT edge_sources_record_id_ck         CHECK (record_id >= 0 AND record_id <= 18446744073709551615);
ALTER TABLE graph_events         ADD CONSTRAINT graph_events_record_id_ck         CHECK (record_id >= 0 AND record_id <= 18446744073709551615);

-- A Windows event id is 16 bits wide. The check applies to new rows at once and to
-- the rows that exist when they satisfy it (an older row that does not is left as it is).
ALTER TABLE finding_occurrences ADD CONSTRAINT finding_occurrences_event_id_ck CHECK (event_id BETWEEN 0 AND 65535) NOT VALID;
DO $$
BEGIN
    ALTER TABLE finding_occurrences VALIDATE CONSTRAINT finding_occurrences_event_id_ck;
EXCEPTION WHEN check_violation THEN
    NULL;
END
$$;

-- The time of an event as the log wrote it, kept only when it is not believed
-- (before 1990 or more than two days ahead): happened_at is then null.
ALTER TABLE finding_occurrences ADD COLUMN time_as_claimed text;
ALTER TABLE finding_occurrences ADD CONSTRAINT finding_occurrences_time_claimed_ck CHECK (time_as_claimed IS NULL OR length(time_as_claimed) <= 64);

-- What each run has made, so the limits of a run hold across batches and retries,
-- and the endpoint that the evidence came from (empty for an upload).
ALTER TABLE detection_runs
    ADD COLUMN new_entities    integer NOT NULL DEFAULT 0,
    ADD COLUMN new_edges       integer NOT NULL DEFAULT 0,
    ADD COLUMN finding_count   integer NOT NULL DEFAULT 0,
    ADD COLUMN source_endpoint text NOT NULL DEFAULT '';
UPDATE detection_runs r SET finding_count = (SELECT count(*) FROM findings f WHERE f.run_id = r.id);

-- True when the computer named in the event is not the endpoint that the
-- evidence was collected from.
ALTER TABLE findings ADD COLUMN host_mismatch boolean NOT NULL DEFAULT false;

-- A rule match always has its run, and nothing else has one. NOT VALID keeps it
-- from failing on odd old rows; it is validated when the rows allow it.
ALTER TABLE findings ADD CONSTRAINT findings_run_kind_ck CHECK ((run_id IS NOT NULL) = (kind = 'rule_match')) NOT VALID;
DO $$
BEGIN
    ALTER TABLE findings VALIDATE CONSTRAINT findings_run_kind_ck;
EXCEPTION WHEN check_violation THEN
    NULL;
END
$$;

-- The timeline lists the events that have no time after those that have one, in
-- id order. A partial index serves that walk, so a page never sorts the events
-- of the case.
CREATE INDEX finding_occurrences_untimed_idx ON finding_occurrences (case_id, id) WHERE happened_at IS NULL;
