-- Provisional, awaiting owner. Isolated synthetic portal fixtures only.
-- No service account can assume this trusted ledger role.
DO $role$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='fartex_briefs') THEN
        BEGIN
            CREATE ROLE fartex_briefs NOLOGIN NOINHERIT;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
    IF EXISTS (SELECT FROM pg_roles r WHERE rolname='fartex_briefs' AND
        (rolcanlogin OR rolsuper OR rolinherit OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls
         OR EXISTS (SELECT FROM pg_auth_members WHERE member=r.oid OR roleid=r.oid)))
        THEN RAISE EXCEPTION 'unsafe fixture role'; END IF;
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO fartex_briefs',current_schema());
END
$role$;

CREATE TABLE brief_audiences (
    case_id uuid REFERENCES cases,
    id text NOT NULL,
    proposer uuid NOT NULL REFERENCES operators,
    approver uuid NOT NULL REFERENCES operators CHECK(approver<>proposer),
    recipients uuid[] NOT NULL CHECK(cardinality(recipients) BETWEEN 1 AND 128),
    topics text[] NOT NULL CHECK(cardinality(topics)>0),
    revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
    key_digest text NOT NULL CHECK(key_digest SIMILAR TO '[a-f0-9]{64}'),
    expires_at timestamptz NOT NULL DEFAULT 'infinity',
    PRIMARY KEY(case_id,id)
);

CREATE TABLE brief_previews (
    id uuid PRIMARY KEY,
    case_id uuid NOT NULL,
    audience text NOT NULL,
    preview jsonb NOT NULL,
    artifact jsonb NOT NULL,
    FOREIGN KEY(case_id,audience) REFERENCES brief_audiences
);
CREATE TABLE brief_releases (
    id uuid PRIMARY KEY,
    preview_id uuid NOT NULL UNIQUE REFERENCES brief_previews,
    case_id uuid NOT NULL,
    audience text NOT NULL,
    product text NOT NULL,
    version bigint NOT NULL CHECK(version>0),
    issued jsonb NOT NULL,
    signature bytea NOT NULL CHECK(octet_length(signature)=32),
    FOREIGN KEY(case_id,audience) REFERENCES brief_audiences,
    UNIQUE(case_id,audience,product,version)
);
CREATE TABLE brief_visibility (
    release_id uuid REFERENCES brief_releases,
    recipient uuid REFERENCES operators,
    PRIMARY KEY(release_id,recipient)
);
CREATE TABLE brief_delivery (
    release_id uuid NOT NULL,
    recipient uuid NOT NULL,
    token text NOT NULL,
    status text NOT NULL CHECK(status IN ('available','downloaded','unknown','unavailable')),
    actor uuid NOT NULL REFERENCES operators,
    at timestamptz NOT NULL,
    FOREIGN KEY(release_id,recipient) REFERENCES brief_visibility,
    PRIMARY KEY(release_id,token)
);

-- The case lock serializes decisions with review and promotion. A historical
-- read rechecks support and policy even after a newer promotion.
CREATE FUNCTION brief_authority(c uuid, stream text, historical bigint) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE
    a brief_audiences;
    w brief_work;
    rec jsonb;
    person uuid;
    stamp timestamptz;
BEGIN
    PERFORM FROM cases WHERE id=c AND status='open' FOR UPDATE;
    IF NOT FOUND THEN RAISE EXCEPTION 'unavailable'; END IF;
    IF EXISTS (SELECT FROM reach_cases WHERE case_id=c) THEN RAISE EXCEPTION 'fixture cases only'; END IF;
    SELECT * INTO STRICT a FROM brief_audiences WHERE case_id=c AND id=stream FOR SHARE;
    FOREACH person IN ARRAY a.recipients || ARRAY[a.proposer,a.approver] LOOP
        PERFORM FROM operators WHERE id=person AND disabled_at IS NULL AND investigator FOR SHARE;
        IF NOT FOUND THEN RAISE EXCEPTION 'unavailable'; END IF;
    END LOOP;
    SELECT * INTO STRICT w FROM brief_work WHERE case_id=c FOR UPDATE;
    SELECT record INTO STRICT rec FROM brief_records
        WHERE case_id=c AND revision=coalesce(historical,w.record_revision);
    rec:=brief_command(c,a.proposer,'get',rec->'key');
    IF historical IS NULL AND (
        EXISTS(SELECT FROM jsonb_array_elements(rec->'claims') item WHERE NOT EXISTS
            (SELECT FROM brief_claims x JOIN brief_decisions d ON d.case_id=c AND d.revision=x.decision
             WHERE x.case_id=c AND x.claim=item AND x.status='accepted' AND d.action='accept' AND d.claim=item))
        OR EXISTS(SELECT FROM brief_claims WHERE case_id=c AND status='pending'))
        THEN RAISE EXCEPTION 'stale record'; END IF;
    stamp:=clock_timestamp();
    IF stamp>=a.expires_at THEN RAISE EXCEPTION 'expired'; END IF;
    RETURN jsonb_build_object('record',rec,'work',w.revision,'proposer',a.proposer,'approver',a.approver,
        'recipients',a.recipients,'topics',a.topics,'revision',a.revision,'key',a.key_digest,
        'incarnation',credential_broker_incarnation(),'at',stamp);
END
$$;
REVOKE ALL ON FUNCTION brief_authority(uuid,text,bigint) FROM PUBLIC;
DO $setup$
DECLARE t text;
BEGIN
    EXECUTE format('ALTER FUNCTION brief_authority(uuid,text,bigint) SET search_path TO pg_catalog, %I, pg_temp',current_schema());
    FOREACH t IN ARRAY ARRAY['brief_previews','brief_releases','brief_visibility','brief_delivery'] LOOP
        EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION fartex_refuse_change()',t||'_frozen',t);
    END LOOP;
END
$setup$;
GRANT EXECUTE ON FUNCTION brief_authority(uuid,text,bigint) TO fartex_briefs;
GRANT SELECT,INSERT ON brief_previews,brief_releases,brief_visibility,brief_delivery TO fartex_briefs;
GRANT INSERT ON case_events,audit_log TO fartex_briefs;
GRANT USAGE ON SEQUENCE case_events_id_seq,audit_log_id_seq TO fartex_briefs;
