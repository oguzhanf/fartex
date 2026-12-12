-- M1c: detection, findings, entities and edges.
--
-- findings, finding_evidence and jobs exist since M1a, and M1a code and tests
-- read their columns, so this migration adds to them and does not replace them.
--
-- Everything that an event log says (host names, accounts, paths, command lines)
-- is data from evidence. It is kept as text, bounded, and never used to build a
-- path, a command or a query.

-- event_log is set when the first bytes of a stored file are the event-log magic.
-- kind is an identity column of evidence and does not change, so this separate
-- column carries the fact. It is not in the list that fartex_protect_evidence
-- guards, on purpose.
ALTER TABLE evidence ADD COLUMN event_log boolean NOT NULL DEFAULT false;

-- Finding refs (F-0001) count per case. The writer holds the case lock.
ALTER TABLE cases ADD COLUMN finding_seq bigint NOT NULL DEFAULT 0;

-- One run is one analysis of one evidence item by one engine with one ruleset.
-- The same evidence with the same versions is analysed once; a new ruleset makes
-- a new run, and the findings of the old run stay.
CREATE TABLE detection_runs (
    id              uuid PRIMARY KEY,
    case_id         uuid NOT NULL REFERENCES cases (id),
    evidence_id     uuid NOT NULL REFERENCES evidence (id),
    engine          text NOT NULL,
    engine_version  text NOT NULL,
    ruleset_version text NOT NULL,
    status          text NOT NULL CHECK (status IN ('queued', 'running', 'done', 'partial', 'failed')),
    message         text NOT NULL DEFAULT '',
    matched_events  integer NOT NULL DEFAULT 0,
    stats           jsonb NOT NULL DEFAULT '{}',
    created_at      timestamptz NOT NULL DEFAULT now(),
    started_at      timestamptz,
    finished_at     timestamptz,
    UNIQUE (evidence_id, engine, engine_version, ruleset_version)
);

CREATE INDEX detection_runs_case_idx ON detection_runs (case_id, created_at, id);

-- The keys of what a run has already written. A retry after a crash writes a
-- batch again; a key that exists is skipped, so nothing is written twice. A run
-- holds at most 50,000 events, and so a bounded number of keys.
CREATE TABLE detection_match_keys (
    run_id    uuid NOT NULL REFERENCES detection_runs (id),
    rule_id   text NOT NULL,
    channel   text NOT NULL,
    record_id bigint NOT NULL,
    PRIMARY KEY (run_id, rule_id, channel, record_id)
);

CREATE TABLE entities (
    id         uuid PRIMARY KEY,
    case_id    uuid NOT NULL REFERENCES cases (id),
    kind       text NOT NULL CHECK (kind IN ('host', 'account', 'process', 'file', 'address')),
    key        text NOT NULL,
    display    text NOT NULL,
    attrs      jsonb NOT NULL DEFAULT '{}',
    first_seen timestamptz,
    last_seen  timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (case_id, kind, key)
);

ALTER TABLE findings
    ADD COLUMN ref              text,
    ADD COLUMN kind             text NOT NULL DEFAULT 'manual' CHECK (kind IN ('manual', 'rule_match')),
    ADD COLUMN rule_id          text,
    ADD COLUMN rule_authors     text[] NOT NULL DEFAULT '{}',
    ADD COLUMN rule_refs        text[] NOT NULL DEFAULT '{}',
    ADD COLUMN tactics          text[] NOT NULL DEFAULT '{}',
    ADD COLUMN techniques       text[] NOT NULL DEFAULT '{}',
    ADD COLUMN host_entity_id   uuid REFERENCES entities (id),
    ADD COLUMN evidence_id      uuid REFERENCES evidence (id),
    ADD COLUMN run_id           uuid REFERENCES detection_runs (id),
    ADD COLUMN first_seen       timestamptz,
    ADD COLUMN last_seen        timestamptz,
    ADD COLUMN occurrence_count bigint NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX findings_ref_idx ON findings (case_id, ref) WHERE ref IS NOT NULL;
-- One finding per run, rule and host. A match without a computer name has a null
-- host, and two of those are one finding: nulls are equal here.
CREATE UNIQUE INDEX findings_rule_host_idx ON findings (run_id, rule_id, host_entity_id) NULLS NOT DISTINCT
    WHERE kind = 'rule_match';
CREATE INDEX findings_case_page_idx ON findings (case_id, created_at DESC, id DESC);
CREATE INDEX findings_evidence_idx ON findings (evidence_id) WHERE evidence_id IS NOT NULL;

-- A finding says what a rule matched. Its identity never changes. Only the
-- count and the times grow, and the row is never deleted.
CREATE FUNCTION fartex_protect_findings() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'DELETE on findings is refused: findings are never removed'
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF (NEW.id, NEW.case_id, NEW.ref, NEW.kind, NEW.title, NEW.rule_id, NEW.rule_authors, NEW.rule_refs,
        NEW.tactics, NEW.techniques, NEW.host_entity_id, NEW.evidence_id, NEW.run_id, NEW.severity,
        NEW.certainty, NEW.summary, NEW.source, NEW.created_by, NEW.created_at)
       IS DISTINCT FROM
       (OLD.id, OLD.case_id, OLD.ref, OLD.kind, OLD.title, OLD.rule_id, OLD.rule_authors, OLD.rule_refs,
        OLD.tactics, OLD.techniques, OLD.host_entity_id, OLD.evidence_id, OLD.run_id, OLD.severity,
        OLD.certainty, OLD.summary, OLD.source, OLD.created_by, OLD.created_at) THEN
        RAISE EXCEPTION 'UPDATE on findings is refused: only the count and the times may change'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER findings_protected BEFORE UPDATE OR DELETE ON findings
    FOR EACH ROW EXECUTE FUNCTION fartex_protect_findings();
CREATE TRIGGER findings_no_truncate BEFORE TRUNCATE ON findings
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

-- The events of a finding that are kept: at most 200 per finding. The count on
-- the finding keeps counting. fields holds only allow-listed fields, each cut.
CREATE TABLE finding_occurrences (
    id          bigserial PRIMARY KEY,
    finding_id  uuid NOT NULL REFERENCES findings (id),
    case_id     uuid NOT NULL REFERENCES cases (id),
    evidence_id uuid NOT NULL REFERENCES evidence (id),
    channel     text NOT NULL,
    event_id    integer NOT NULL,
    record_id   bigint NOT NULL,
    happened_at timestamptz,
    fields      jsonb NOT NULL DEFAULT '{}',
    UNIQUE (finding_id, evidence_id, channel, record_id)
);

CREATE INDEX finding_occurrences_time_idx ON finding_occurrences (case_id, happened_at, id);
CREATE INDEX finding_occurrences_finding_idx ON finding_occurrences (finding_id, id);

CREATE TRIGGER finding_occurrences_append_only BEFORE UPDATE OR DELETE ON finding_occurrences
    FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change();
CREATE TRIGGER finding_occurrences_no_truncate BEFORE TRUNCATE ON finding_occurrences
    FOR EACH STATEMENT EXECUTE FUNCTION fartex_refuse_change();

CREATE TABLE finding_entities (
    finding_id uuid NOT NULL REFERENCES findings (id),
    entity_id  uuid NOT NULL REFERENCES entities (id),
    role       text NOT NULL,
    PRIMARY KEY (finding_id, entity_id, role)
);

CREATE INDEX finding_entities_entity_idx ON finding_entities (entity_id);

CREATE TABLE edges (
    id            uuid PRIMARY KEY,
    case_id       uuid NOT NULL REFERENCES cases (id),
    src_entity_id uuid NOT NULL REFERENCES entities (id),
    dst_entity_id uuid NOT NULL REFERENCES entities (id),
    kind          text NOT NULL CHECK (kind IN
                  ('logged_on_to', 'ran_on', 'started', 'ran_as', 'wrote', 'connected_to', 'connected_from')),
    certainty     text NOT NULL DEFAULT 'observed' CHECK (certainty IN ('observed', 'inferred', 'possible')),
    first_seen    timestamptz,
    last_seen     timestamptz,
    count         bigint NOT NULL DEFAULT 0,
    UNIQUE (case_id, src_entity_id, dst_entity_id, kind)
);

CREATE INDEX edges_dst_idx ON edges (dst_entity_id);

-- The events that show an edge: at most 10 per edge. The count keeps counting.
CREATE TABLE edge_sources (
    edge_id     uuid NOT NULL REFERENCES edges (id),
    evidence_id uuid NOT NULL REFERENCES evidence (id),
    channel     text NOT NULL,
    record_id   bigint NOT NULL,
    happened_at timestamptz,
    PRIMARY KEY (edge_id, evidence_id, channel, record_id)
);

-- The events whose entities and edges are already in the graph. An event that
-- matches under two rules, or again in a later run, counts once.
CREATE TABLE graph_events (
    evidence_id uuid NOT NULL REFERENCES evidence (id),
    channel     text NOT NULL,
    record_id   bigint NOT NULL,
    PRIMARY KEY (evidence_id, channel, record_id)
);

CREATE INDEX jobs_detect_evidence_idx ON jobs ((payload ->> 'evidence_id')) WHERE kind = 'detect.evtx';
