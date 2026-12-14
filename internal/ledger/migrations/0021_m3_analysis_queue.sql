-- The migration owner provisions the service logins and processing grants.
-- A runtime login cannot grant itself access to another lane or original.
DO $roles$
DECLARE
    r text;
    s name := current_schema();
BEGIN
    FOREACH r IN ARRAY ARRAY['fartex_normalizer','fartex_scanner'] LOOP
        IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname=r) THEN
            BEGIN
                EXECUTE format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT CONNECTION LIMIT 16', r);
            EXCEPTION WHEN duplicate_object OR unique_violation THEN
                NULL;
            END;
        END IF;
        IF EXISTS (SELECT FROM pg_roles u WHERE u.rolname=r
            AND (NOT u.rolcanlogin OR u.rolsuper OR u.rolcreatedb OR u.rolcreaterole OR u.rolreplication
                OR u.rolbypassrls OR u.rolinherit OR EXISTS (SELECT FROM pg_auth_members m WHERE m.member=u.oid))) THEN
            RAISE EXCEPTION 'Unsafe analysis service role %', r;
        END IF;
        EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I',s,r);
        EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I',current_database(),r);
    END LOOP;
END
$roles$;

-- The singleton is also the reservation lock. Every admission, dispatch and
-- worker mutation takes it before source and job locks. Only the owner can
-- change the limits. Existing custody and collection transactions do not
-- acquire this lock.
CREATE TABLE analysis_queue_limits (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    case_jobs integer NOT NULL DEFAULT 128 CHECK (case_jobs > 0),
    global_jobs integer NOT NULL DEFAULT 1000 CHECK (global_jobs >= case_jobs),
    case_job_bytes bigint NOT NULL DEFAULT 8589934592 CHECK (case_job_bytes > 0),
    global_job_bytes bigint NOT NULL DEFAULT 68719476736 CHECK (global_job_bytes >= case_job_bytes),
    case_evidence integer NOT NULL DEFAULT 4096 CHECK (case_evidence > 0),
    global_evidence integer NOT NULL DEFAULT 16384 CHECK (global_evidence >= case_evidence),
    case_evidence_bytes bigint NOT NULL DEFAULT 68719476736 CHECK (case_evidence_bytes > 0),
    global_evidence_bytes bigint NOT NULL DEFAULT 549755813888 CHECK (global_evidence_bytes >= case_evidence_bytes),
    max_revisions integer NOT NULL DEFAULT 8 CHECK (max_revisions > 0),
    normalizers integer NOT NULL DEFAULT 2 CHECK (normalizers > 0),
    scanners integer NOT NULL DEFAULT 1 CHECK (scanners > 0),
    lease_seconds integer NOT NULL DEFAULT 45 CHECK (lease_seconds BETWEEN 1 AND 3600),
    max_attempts integer NOT NULL DEFAULT 20 CHECK (max_attempts > 0),
    min_free_bytes bigint NOT NULL DEFAULT 1073741824 CHECK (min_free_bytes >= 0)
);
INSERT INTO analysis_queue_limits DEFAULT VALUES;

-- Scope is explicit, independent of ordinary case reads or custody access.
-- A scope change advances the generation so re-enabling a grant cannot
-- resurrect a prior attempt. Only committed ordinary evidence is eligible.
CREATE TABLE analysis_sources (
    case_id uuid NOT NULL REFERENCES cases(id),
    evidence_id uuid NOT NULL REFERENCES evidence(id),
    enabled boolean NOT NULL DEFAULT true,
    generation bigint NOT NULL DEFAULT 1 CHECK (generation > 0),
    admitted_bytes bigint CHECK (admitted_bytes >= 0),
    changed_at timestamptz,
    PRIMARY KEY (case_id,evidence_id)
);
CREATE INDEX analysis_sources_admitted_idx ON analysis_sources (case_id) INCLUDE (admitted_bytes)
    WHERE admitted_bytes IS NOT NULL;

CREATE TABLE analysis_readers (
    case_id uuid NOT NULL,
    evidence_id uuid NOT NULL,
    actor_id uuid NOT NULL REFERENCES operators(id),
    PRIMARY KEY (case_id,evidence_id,actor_id),
    FOREIGN KEY (case_id,evidence_id) REFERENCES analysis_sources(case_id,evidence_id)
);
CREATE INDEX analysis_readers_actor_idx ON analysis_readers (case_id,actor_id,evidence_id);

CREATE TABLE analysis_case_queue (
    case_id uuid PRIMARY KEY REFERENCES cases(id),
    last_dispatch_at timestamptz,
    last_normalize_at timestamptz,
    last_scan_at timestamptz
);

CREATE TABLE analysis_revisions (
    case_id uuid NOT NULL REFERENCES analysis_case_queue(case_id),
    revision text NOT NULL CHECK (octet_length(revision) <= 64 AND revision ~ '^[a-zA-Z0-9][a-zA-Z0-9._-]*$'),
    PRIMARY KEY (case_id,revision)
);

ALTER TABLE jobs ADD COLUMN analysis_generation bigint NOT NULL DEFAULT 0 CHECK (analysis_generation >= 0),
    ADD COLUMN analysis_expires_at timestamptz;

CREATE TABLE analysis_intents (
    id uuid PRIMARY KEY,
    case_id uuid NOT NULL,
    evidence_id uuid NOT NULL,
    kind text NOT NULL CHECK (kind IN ('analysis.normalize','analysis.scan')),
    revision text NOT NULL,
    scope_generation bigint NOT NULL,
    reserved_bytes bigint NOT NULL CHECK (reserved_bytes >= 0),
    created_at timestamptz NOT NULL,
    job_id uuid UNIQUE REFERENCES jobs(id),
    finished_at timestamptz,
    UNIQUE (case_id,evidence_id,kind,revision),
    FOREIGN KEY (case_id,evidence_id) REFERENCES analysis_sources(case_id,evidence_id),
    FOREIGN KEY (case_id,revision) REFERENCES analysis_revisions(case_id,revision)
);
CREATE INDEX analysis_deferred_idx ON analysis_intents (case_id,created_at,id)
    WHERE job_id IS NULL AND finished_at IS NULL;
CREATE INDEX analysis_reserved_idx ON analysis_intents (case_id,kind) INCLUDE (job_id,reserved_bytes)
    WHERE job_id IS NOT NULL AND finished_at IS NULL;

-- SECURITY INVOKER is required here to distinguish direct writes from the
-- migration owner's SECURITY DEFINER paths, like the existing reach fence.
CREATE FUNCTION analysis_protect_job() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF current_user <> pg_get_userbyid((SELECT relowner FROM pg_class WHERE oid=TG_RELID))
        AND ((TG_OP <> 'INSERT' AND OLD.kind LIKE 'analysis.%')
            OR (TG_OP <> 'DELETE' AND (NEW.kind LIKE 'analysis.%'
                OR NEW.analysis_generation <> 0 OR NEW.analysis_expires_at IS NOT NULL))) THEN
        RAISE EXCEPTION 'analysis jobs require a fenced queue operation' USING ERRCODE='42501';
    END IF;
    IF TG_OP='DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER analysis_protected_job BEFORE INSERT OR UPDATE OR DELETE ON jobs
    FOR EACH ROW EXECUTE FUNCTION analysis_protect_job();

CREATE FUNCTION analysis_protect_scope() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    IF (NEW.case_id,NEW.evidence_id) IS DISTINCT FROM (OLD.case_id,OLD.evidence_id) THEN
        RAISE EXCEPTION 'analysis scope identity is immutable' USING ERRCODE='22023';
    END IF;
    NEW.generation := OLD.generation + (NEW.enabled IS DISTINCT FROM OLD.enabled)::integer;
    RETURN NEW;
END
$$;
CREATE TRIGGER analysis_source_generation BEFORE UPDATE ON analysis_sources
    FOR EACH ROW EXECUTE FUNCTION analysis_protect_scope();

CREATE FUNCTION analysis_scope_live(p_case uuid,p_evidence uuid,p_generation bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT EXISTS (
        SELECT FROM analysis_sources s JOIN evidence e ON e.case_id=s.case_id AND e.id=s.evidence_id
        WHERE s.case_id=p_case AND s.evidence_id=p_evidence AND s.enabled AND s.generation=p_generation
            AND NOT EXISTS (SELECT FROM brokered_artifacts a WHERE a.case_id=e.case_id AND a.sha256=e.sha256))
$$;

-- Bucket per source, so a hidden source never advances an actor's case
-- watermark. Readers can coalesce all visible changes in the same second.
CREATE FUNCTION analysis_dirty(p_case uuid,p_evidence uuid) RETURNS void LANGUAGE sql SECURITY DEFINER AS $$
    WITH tick AS (SELECT date_trunc('second',clock_timestamp()) AS at)
    UPDATE analysis_sources s SET changed_at=tick.at FROM tick
        WHERE s.case_id=p_case AND s.evidence_id=p_evidence AND (s.changed_at IS NULL OR s.changed_at<tick.at)
$$;

CREATE FUNCTION analysis_check_intake(p_case uuid,p_bytes bigint,p_free bigint,p_reserved bigint,p_healthy boolean)
RETURNS jsonb LANGUAGE plpgsql STABLE SECURITY DEFINER AS $$
DECLARE
    cfg analysis_queue_limits%ROWTYPE;
    n_case bigint;
    n_all bigint;
    bytes_case numeric;
    bytes_all numeric;
    reason text;
BEGIN
    SELECT * INTO STRICT cfg FROM analysis_queue_limits;
    IF NOT COALESCE(p_healthy AND p_bytes>=0 AND p_reserved>=0
        AND p_free::numeric-GREATEST(p_reserved,cfg.min_free_bytes)>=p_bytes,false) THEN
        reason := 'storage_pressure';
    ELSIF NOT EXISTS (SELECT FROM cases WHERE id=p_case AND status<>'closed') THEN
        reason := 'scope_denied';
    ELSE
        SELECT count(*) FILTER (WHERE case_id=p_case),count(*),
            COALESCE(sum(admitted_bytes) FILTER (WHERE case_id=p_case),0),COALESCE(sum(admitted_bytes),0)
            INTO n_case,n_all,bytes_case,bytes_all FROM analysis_sources WHERE admitted_bytes IS NOT NULL;
        IF n_case>=cfg.case_evidence OR n_all>=cfg.global_evidence
            OR bytes_case+p_bytes>cfg.case_evidence_bytes OR bytes_all+p_bytes>cfg.global_evidence_bytes THEN
            reason := 'evidence_capacity';
        END IF;
    END IF;
    IF reason IS NOT NULL THEN
        RETURN jsonb_build_object('state','rejected','reason',reason,
            'retryAt',CASE WHEN reason='storage_pressure' THEN statement_timestamp()+interval '10 seconds' END);
    END IF;
    RETURN jsonb_build_object('state','available');
END
$$;

-- Only indexed deferred intents are considered. Prefer the case least recently
-- admitted, then use the existing job order within that case. One dispatch
-- per call keeps the reservation lock short and makes retries idempotent.
CREATE FUNCTION analysis_dispatch(p_kind text) RETURNS void LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    cfg analysis_queue_limits%ROWTYPE;
    candidate analysis_intents%ROWTYPE;
    n_all bigint;
    bytes_all numeric;
    at_time timestamptz;
BEGIN
    SELECT * INTO STRICT cfg FROM analysis_queue_limits FOR UPDATE;
    SELECT count(*),COALESCE(sum(reserved_bytes),0) INTO n_all,bytes_all
        FROM analysis_intents WHERE job_id IS NOT NULL AND finished_at IS NULL;
    IF n_all>=cfg.global_jobs THEN RETURN; END IF;
    SELECT i.* INTO candidate FROM analysis_intents i
        JOIN analysis_case_queue q USING (case_id)
        JOIN cases c ON c.id=i.case_id AND c.status<>'closed'
        JOIN analysis_sources s USING (case_id,evidence_id)
        LEFT JOIN LATERAL (
            SELECT count(*) AS jobs,COALESCE(sum(a.reserved_bytes),0) AS bytes
            FROM analysis_intents a WHERE a.case_id=i.case_id AND a.job_id IS NOT NULL AND a.finished_at IS NULL
        ) active ON true
        WHERE i.job_id IS NULL AND i.finished_at IS NULL AND (p_kind IS NULL OR i.kind=p_kind)
            AND active.jobs<cfg.case_jobs AND active.bytes+i.reserved_bytes<=cfg.case_job_bytes
            AND bytes_all+i.reserved_bytes<=cfg.global_job_bytes
            AND analysis_scope_live(i.case_id,i.evidence_id,i.scope_generation)
        ORDER BY q.last_dispatch_at NULLS FIRST,i.created_at,i.id
        LIMIT 1 FOR UPDATE OF i,s SKIP LOCKED FOR SHARE OF c SKIP LOCKED;
    IF NOT FOUND OR NOT analysis_scope_live(candidate.case_id,candidate.evidence_id,candidate.scope_generation) THEN RETURN; END IF;
    at_time := clock_timestamp();
    INSERT INTO jobs (id,case_id,kind,payload,run_after,created_at)
        VALUES (candidate.id,candidate.case_id,candidate.kind,
            jsonb_build_object('evidence_id',candidate.evidence_id,'revision',candidate.revision),at_time,candidate.created_at);
    UPDATE analysis_intents SET job_id=candidate.id WHERE id=candidate.id;
    UPDATE analysis_case_queue SET last_dispatch_at=at_time WHERE case_id=candidate.case_id;
    PERFORM analysis_dirty(candidate.case_id,candidate.evidence_id);
END
$$;

CREATE FUNCTION analysis_admit(p_case uuid,p_evidence uuid,p_kind text,p_revision text,p_bytes bigint)
RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    cfg analysis_queue_limits%ROWTYPE;
    source analysis_sources%ROWTYPE;
    existing analysis_intents%ROWTYPE;
    original_bytes bigint;
    eligibility jsonb;
    job uuid;
BEGIN
    IF NOT COALESCE(p_kind IN ('analysis.normalize','analysis.scan') AND p_bytes>=0
        AND octet_length(p_revision)<=64 AND p_revision ~ '^[a-zA-Z0-9][a-zA-Z0-9._-]*$',false) THEN
        RAISE EXCEPTION 'invalid analysis work specification' USING ERRCODE='22023';
    END IF;
    SELECT * INTO STRICT cfg FROM analysis_queue_limits FOR UPDATE;
    SELECT s.* INTO source FROM analysis_sources s JOIN cases c ON c.id=s.case_id AND c.status<>'closed'
        WHERE s.case_id=p_case AND s.evidence_id=p_evidence FOR UPDATE OF s FOR SHARE OF c;
    IF NOT FOUND OR NOT analysis_scope_live(p_case,p_evidence,source.generation) THEN
        RAISE EXCEPTION 'current analysis scope required' USING ERRCODE='42501';
    END IF;
    SELECT * INTO existing FROM analysis_intents
        WHERE case_id=p_case AND evidence_id=p_evidence AND kind=p_kind AND revision=p_revision;
    IF FOUND THEN
        IF existing.scope_generation<>source.generation THEN
            RAISE EXCEPTION 'analysis scope changed; a new revision is required' USING ERRCODE='42501';
        END IF;
        job := existing.job_id;
    ELSE
        SELECT size_bytes INTO STRICT original_bytes FROM evidence WHERE id=p_evidence AND case_id=p_case;
        IF GREATEST(p_bytes,original_bytes)>cfg.case_job_bytes THEN
            RETURN jsonb_build_object('state','rejected','reason','work_too_large');
        END IF;
        IF source.admitted_bytes IS NULL THEN
            -- Physical free space is checked before the caller accepts an
            -- upload. Recheck the original count and bytes under the lock.
            eligibility := analysis_check_intake(p_case,original_bytes,9223372036854775807,0,true);
            IF eligibility->>'state' <> 'available' THEN RETURN eligibility; END IF;
            UPDATE analysis_sources SET admitted_bytes=original_bytes WHERE case_id=p_case AND evidence_id=p_evidence;
        END IF;
        INSERT INTO analysis_case_queue(case_id) VALUES (p_case) ON CONFLICT DO NOTHING;
        IF NOT EXISTS (SELECT FROM analysis_revisions WHERE case_id=p_case AND revision=p_revision) THEN
            IF (SELECT count(*) FROM analysis_revisions WHERE case_id=p_case)>=cfg.max_revisions THEN
                RAISE EXCEPTION 'analysis case revision limit reached' USING ERRCODE='22023';
            END IF;
            INSERT INTO analysis_revisions VALUES (p_case,p_revision);
        END IF;
        INSERT INTO analysis_intents (id,case_id,evidence_id,kind,revision,scope_generation,reserved_bytes,created_at)
            VALUES (gen_random_uuid(),p_case,p_evidence,p_kind,p_revision,source.generation,GREATEST(p_bytes,original_bytes),clock_timestamp())
            RETURNING * INTO existing;
        PERFORM analysis_dirty(p_case,p_evidence);
    END IF;
    IF job IS NULL THEN
        PERFORM analysis_dispatch(NULL);
        SELECT job_id INTO job FROM analysis_intents WHERE id=existing.id;
    END IF;
    IF job IS NOT NULL THEN
        RETURN jsonb_build_object('state','admitted','jobID',job);
    END IF;
    RETURN jsonb_build_object('state','deferred','reason','queue_capacity','retryAt',clock_timestamp()+interval '10 seconds');
END
$$;

CREATE FUNCTION analysis_claim(p_kind text,p_worker text,p_free bigint,p_reserved bigint,p_healthy boolean)
RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    cfg analysis_queue_limits%ROWTYPE;
    candidate record;
    n_running bigint;
    bytes_running numeric;
    lease_until timestamptz;
BEGIN
    IF NOT COALESCE(p_kind IN ('analysis.normalize','analysis.scan') AND octet_length(p_worker) BETWEEN 1 AND 128
        AND p_worker ~ '^[a-zA-Z0-9][a-zA-Z0-9._:-]*$',false) THEN
        RAISE EXCEPTION 'invalid analysis worker or kind' USING ERRCODE='22023';
    END IF;
    IF (session_user='fartex_normalizer' AND p_kind<>'analysis.normalize')
        OR (session_user='fartex_scanner' AND p_kind<>'analysis.scan') THEN
        RAISE EXCEPTION 'analysis role cannot claim this kind' USING ERRCODE='42501';
    END IF;
    SELECT * INTO STRICT cfg FROM analysis_queue_limits FOR UPDATE;
    -- Bound cleanup work. A queued retry at the ceiling is exhausted even
    -- when its delay has yet to elapse.
    FOR candidate IN
        SELECT i.id,i.case_id,i.evidence_id,j.id AS job_id,
            CASE WHEN j.attempts>=cfg.max_attempts THEN 'attempts_exhausted' ELSE 'scope_changed' END AS reason
        FROM analysis_intents i JOIN jobs j ON j.id=i.job_id
        JOIN cases c ON c.id=i.case_id
        WHERE i.finished_at IS NULL AND i.kind=p_kind
            AND (j.status='queued' OR j.status='running' AND j.analysis_expires_at<=clock_timestamp())
            AND (j.attempts>=cfg.max_attempts OR c.status='closed'
                OR NOT analysis_scope_live(i.case_id,i.evidence_id,i.scope_generation))
        ORDER BY j.run_after,j.created_at,j.id
        LIMIT 64 FOR UPDATE OF i,j SKIP LOCKED
    LOOP
        UPDATE jobs SET status='failed',locked_by=NULL,locked_at=NULL,analysis_expires_at=NULL,
            finished_at=clock_timestamp(),error=candidate.reason WHERE id=candidate.job_id;
        UPDATE analysis_intents SET finished_at=clock_timestamp() WHERE id=candidate.id;
        PERFORM analysis_dirty(candidate.case_id,candidate.evidence_id);
    END LOOP;
    IF NOT COALESCE(p_healthy AND p_reserved>=0 AND p_free>=GREATEST(p_reserved,cfg.min_free_bytes),false) THEN RETURN NULL; END IF;
    PERFORM analysis_dispatch(p_kind);

    SELECT count(*) FILTER (WHERE i.kind=p_kind),COALESCE(sum(i.reserved_bytes),0)
        INTO n_running,bytes_running FROM analysis_intents i JOIN jobs j ON j.id=i.job_id
        WHERE i.finished_at IS NULL AND j.status='running' AND j.analysis_expires_at>clock_timestamp();
    IF n_running >= (CASE WHEN p_kind='analysis.normalize' THEN cfg.normalizers ELSE cfg.scanners END) THEN RETURN NULL; END IF;

    SELECT i.id,i.case_id,i.evidence_id,i.revision,i.scope_generation,j.analysis_generation INTO candidate
        FROM analysis_intents i JOIN jobs j ON j.id=i.job_id AND j.case_id=i.case_id AND j.kind=i.kind
        JOIN analysis_case_queue q ON q.case_id=i.case_id JOIN cases c ON c.id=i.case_id AND c.status<>'closed'
        JOIN analysis_sources s ON s.case_id=i.case_id AND s.evidence_id=i.evidence_id
        WHERE i.finished_at IS NULL AND i.kind=p_kind AND j.attempts<cfg.max_attempts
            AND ((j.status='queued' AND j.run_after<=clock_timestamp())
                OR (j.status='running' AND j.analysis_expires_at<=clock_timestamp()))
            AND i.reserved_bytes+bytes_running<=p_free::numeric-GREATEST(p_reserved,cfg.min_free_bytes)
            AND analysis_scope_live(i.case_id,i.evidence_id,i.scope_generation)
        ORDER BY (CASE WHEN p_kind='analysis.normalize' THEN q.last_normalize_at ELSE q.last_scan_at END)
            NULLS FIRST,j.run_after,j.created_at,j.id
        LIMIT 1 FOR UPDATE OF j,s SKIP LOCKED FOR SHARE OF c SKIP LOCKED;
    IF NOT FOUND OR NOT analysis_scope_live(candidate.case_id,candidate.evidence_id,candidate.scope_generation) THEN RETURN NULL; END IF;
    lease_until := clock_timestamp()+make_interval(secs=>cfg.lease_seconds);
    UPDATE jobs SET status='running',locked_by=p_worker,locked_at=clock_timestamp(),
        analysis_generation=analysis_generation+1,analysis_expires_at=lease_until,attempts=attempts+1
        WHERE id=candidate.id;
    UPDATE analysis_case_queue SET
        last_normalize_at=CASE WHEN p_kind='analysis.normalize' THEN clock_timestamp() ELSE last_normalize_at END,
        last_scan_at=CASE WHEN p_kind='analysis.scan' THEN clock_timestamp() ELSE last_scan_at END
        WHERE case_id=candidate.case_id;
    PERFORM analysis_dirty(candidate.case_id,candidate.evidence_id);
    RETURN jsonb_build_object('jobID',candidate.id,'caseID',candidate.case_id,'evidenceID',candidate.evidence_id,
        'kind',p_kind,'worker',p_worker,'revision',candidate.revision,'generation',candidate.analysis_generation+1,'expiresAt',lease_until);
END
$$;

-- Revalidate after acquiring the locks. The DB clock is read after any lock
-- wait, so a transaction that started with a live lease cannot commit later
-- using an expired one. Publication paths can reuse this predicate in their
-- transaction after taking the same reservation lock.
CREATE FUNCTION analysis_live(p_job uuid,p_case uuid,p_evidence uuid,p_kind text,p_worker text,p_revision text,p_generation bigint)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE live record;
BEGIN
    IF (session_user='fartex_normalizer' AND p_kind<>'analysis.normalize')
        OR (session_user='fartex_scanner' AND p_kind<>'analysis.scan') THEN
        RETURN false;
    END IF;
    SELECT i.scope_generation,j.analysis_expires_at INTO live
        FROM analysis_intents i JOIN jobs j ON j.id=i.job_id
        JOIN analysis_sources s ON s.case_id=i.case_id AND s.evidence_id=i.evidence_id
        JOIN cases c ON c.id=i.case_id AND c.status<>'closed'
        WHERE j.id=p_job AND j.case_id=p_case AND i.case_id=p_case AND i.evidence_id=p_evidence
            AND i.kind=p_kind AND j.kind=p_kind AND i.revision=p_revision AND i.finished_at IS NULL
            AND j.status='running' AND j.locked_by=p_worker AND j.analysis_generation=p_generation
        FOR UPDATE OF j,s FOR SHARE OF c;
    RETURN FOUND AND analysis_scope_live(p_case,p_evidence,live.scope_generation)
        AND live.analysis_expires_at>clock_timestamp();
END
$$;

CREATE FUNCTION analysis_renew(p_job uuid,p_case uuid,p_evidence uuid,p_kind text,p_worker text,p_revision text,p_generation bigint)
RETURNS timestamptz LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    cfg analysis_queue_limits%ROWTYPE;
    until_time timestamptz;
BEGIN
    SELECT * INTO STRICT cfg FROM analysis_queue_limits FOR UPDATE;
    IF analysis_live(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_generation) IS NOT TRUE THEN RETURN NULL; END IF;
    UPDATE jobs SET locked_at=clock_timestamp(),analysis_expires_at=clock_timestamp()+make_interval(secs=>cfg.lease_seconds)
        WHERE id=p_job AND analysis_expires_at>clock_timestamp() RETURNING analysis_expires_at INTO until_time;
    RETURN until_time;
END
$$;

CREATE FUNCTION analysis_finish(p_job uuid,p_case uuid,p_evidence uuid,p_kind text,p_worker text,p_revision text,p_generation bigint,
    p_state text,p_reason text,p_retry timestamptz)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    cfg analysis_queue_limits%ROWTYPE;
    n_attempts integer;
    at_time timestamptz;
    next_attempt timestamptz;
    next_state text;
    reason text;
BEGIN
    IF NOT COALESCE(p_state IN ('covered','retry','failed')
        AND p_reason IN ('','processing_failed','unsupported','source_unavailable','storage_pressure','resource_limit','worker_lost')
        AND (p_state<>'covered' OR p_reason='') AND (p_state='retry' OR p_retry IS NULL),false) THEN
        RAISE EXCEPTION 'invalid analysis outcome' USING ERRCODE='22023';
    END IF;
    SELECT * INTO STRICT cfg FROM analysis_queue_limits FOR UPDATE;
    IF analysis_live(p_job,p_case,p_evidence,p_kind,p_worker,p_revision,p_generation) IS NOT TRUE THEN RETURN false; END IF;
    SELECT attempts INTO STRICT n_attempts FROM jobs WHERE id=p_job;
    at_time := clock_timestamp();
    reason := COALESCE(NULLIF(p_reason,''),'processing_failed');
    IF p_state='retry' AND n_attempts<cfg.max_attempts THEN
        next_state := 'queued';
        -- Clamp even an infinite or far-future request before adding jitter.
        next_attempt := LEAST(at_time+interval '297 seconds',
            GREATEST(at_time+make_interval(secs=>LEAST(60,power(2,LEAST(n_attempts,6)))),p_retry))
            + make_interval(secs=>random()*3);
    ELSIF p_state='covered' THEN
        next_state := 'done';
        reason := NULL;
    ELSE
        next_state := 'failed';
        IF p_state='retry' THEN reason := 'attempts_exhausted'; END IF;
    END IF;
    UPDATE jobs SET status=next_state,locked_by=NULL,locked_at=NULL,analysis_expires_at=NULL,error=reason,
        run_after=COALESCE(next_attempt,run_after),finished_at=CASE WHEN next_state<>'queued' THEN at_time END
        WHERE id=p_job AND analysis_expires_at>clock_timestamp();
    IF NOT FOUND THEN RETURN false; END IF;
    PERFORM analysis_dirty(p_case,p_evidence);
    IF next_state<>'queued' THEN
        UPDATE analysis_intents SET finished_at=at_time WHERE job_id=p_job;
        PERFORM analysis_dispatch(NULL);
    END IF;
    RETURN true;
END
$$;

CREATE FUNCTION analysis_progress(p_case uuid,p_actor uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER AS $$
    WITH visible AS MATERIALIZED (
        SELECT s.* FROM analysis_readers r JOIN analysis_sources s USING (case_id,evidence_id)
        WHERE r.case_id=p_case AND r.actor_id=p_actor AND s.admitted_bytes IS NOT NULL
            AND analysis_scope_live(s.case_id,s.evidence_id,s.generation)
    )
    SELECT jsonb_build_object(
        'pending',count(*) FILTER (WHERE j.status='queued' OR j.status='running' AND j.analysis_expires_at<=statement_timestamp()),
        'pendingBytes',LEAST(9223372036854775807,COALESCE(sum(i.reserved_bytes) FILTER (WHERE i.finished_at IS NULL),0)),
        'deferred',count(*) FILTER (WHERE i.job_id IS NULL),
        'active',count(*) FILTER (WHERE j.status='running' AND j.analysis_expires_at>statement_timestamp()),
        'failed',count(*) FILTER (WHERE j.status='failed'), 'covered',count(*) FILTER (WHERE j.status='done'),
        'oldestPendingAt',min(i.created_at) FILTER (WHERE i.job_id IS NULL OR j.status='queued'
            OR j.status='running' AND j.analysis_expires_at<=statement_timestamp()),
        'lastCoveredAt',max(j.finished_at) FILTER (WHERE j.status='done'),
        'invalidatedAt',max(s.changed_at),
        'scopeToken',COALESCE((SELECT encode(sha256(convert_to(string_agg(evidence_id::text || ':' || generation::text,
            ',' ORDER BY evidence_id),'UTF8')),'hex') FROM visible),''),
        'reasons',COALESCE(array_agg(DISTINCT COALESCE(j.error,'queue_capacity') ORDER BY COALESCE(j.error,'queue_capacity'))
            FILTER (WHERE i.job_id IS NULL OR j.error IS NOT NULL),'{}'))
    FROM visible s
    JOIN analysis_intents i ON i.case_id=s.case_id AND i.evidence_id=s.evidence_id AND i.scope_generation=s.generation
    LEFT JOIN jobs j ON j.id=i.job_id
    HAVING EXISTS (SELECT FROM cases c JOIN operators o ON o.id=p_actor
        WHERE c.id=p_case AND o.disabled_at IS NULL AND o.investigator
        AND CASE WHEN EXISTS (SELECT FROM reach_cases rc WHERE rc.case_id=c.id)
            THEN EXISTS (SELECT FROM reach_read_memberships(c.id,o.id)) ELSE c.created_by=o.id END)
$$;

DO $paths$
DECLARE
    s name := current_schema();
    f regprocedure;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=s::regnamespace AND proname LIKE 'analysis\_%'
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,s);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
END
$paths$;

GRANT EXECUTE ON FUNCTION analysis_check_intake(uuid,bigint,bigint,bigint,boolean),
    analysis_admit(uuid,uuid,text,text,bigint),analysis_progress(uuid,uuid) TO fartex_api;
GRANT EXECUTE ON FUNCTION analysis_claim(text,text,bigint,bigint,boolean),
    analysis_renew(uuid,uuid,uuid,text,text,text,bigint),
    analysis_finish(uuid,uuid,uuid,text,text,text,bigint,text,text,timestamptz) TO fartex_normalizer,fartex_scanner;
