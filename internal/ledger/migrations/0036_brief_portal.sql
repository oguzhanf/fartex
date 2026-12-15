-- Provisional, awaiting owner. Only isolated fixture roles may serve the
-- portal and queue. No login, role membership, audience or job is installed.
DO $role$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='fartex_brief_worker') THEN
        BEGIN
            CREATE ROLE fartex_brief_worker NOLOGIN NOINHERIT;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
    IF EXISTS (SELECT FROM pg_roles r WHERE rolname='fartex_brief_worker' AND
        (rolcanlogin OR rolsuper OR rolinherit OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls
         OR EXISTS (SELECT FROM pg_auth_members WHERE member=r.oid OR roleid=r.oid)))
        THEN RAISE EXCEPTION 'unsafe fixture role'; END IF;
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO fartex_brief_worker',current_schema());
END
$role$;

-- A fixture audience is an explicit case-local assignment. The reviewer
-- also needs case ownership. No delegation into reach-managed cases.
CREATE FUNCTION brief_access(c uuid,a uuid,op text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    PERFORM FROM cases WHERE id=c AND status='open' FOR UPDATE;
    IF NOT FOUND OR EXISTS (SELECT FROM reach_cases WHERE case_id=c) THEN RETURN false; END IF;
    PERFORM FROM operators WHERE id=a AND disabled_at IS NULL AND investigator FOR SHARE;
    IF NOT FOUND THEN RETURN false; END IF;
    PERFORM FROM brief_audiences b WHERE b.case_id=c AND b.expires_at>clock_timestamp()
        AND graph_visible(c,b.proposer,NULL)
        AND CASE op
            WHEN 'read' THEN a IN (b.proposer,b.approver) OR a=ANY(b.recipients)
            WHEN 'review' THEN a=b.proposer
            WHEN 'approve' THEN a=b.approver
            WHEN 'download' THEN a=ANY(b.recipients)
            ELSE false END FOR SHARE;
    RETURN FOUND;
END
$$;

CREATE FUNCTION brief_snapshot(c uuid,a uuid) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE
    review boolean;
    w brief_work;
    b brief_claims;
    items jsonb:='[]';
    streams jsonb;
    rec jsonb;
BEGIN
    IF NOT brief_access(c,a,'read') THEN RAISE EXCEPTION 'unavailable'; END IF;
    review:=brief_access(c,a,'review');
    SELECT jsonb_agg(jsonb_build_object('id',id,'revision',revision,'recipients',recipients,
        'proposer',proposer,'approver',approver) ORDER BY id) INTO streams FROM brief_audiences
        WHERE case_id=c AND expires_at>clock_timestamp() AND graph_visible(c,proposer,NULL)
        AND (a IN (proposer,approver) OR a=ANY(recipients));
    IF review THEN
        SELECT * INTO w FROM brief_work WHERE case_id=c FOR UPDATE;
        SELECT record->'key' INTO rec FROM brief_records WHERE case_id=c AND revision=w.record_revision;
        IF rec IS NOT NULL THEN
            BEGIN
                PERFORM brief_command(c,a,'get',rec);
            EXCEPTION WHEN raise_exception THEN
                rec:=NULL;
            END;
        END IF;
        FOR b IN SELECT * FROM brief_claims WHERE case_id=c ORDER BY id LOOP
            BEGIN
                PERFORM brief_claim(c,b.claim,w.cutoff);
                items:=items||jsonb_build_object('claim',b.claim,'state',b.status);
            EXCEPTION WHEN raise_exception THEN
                -- Revocation hides this item without concealing unrelated work.
                CONTINUE;
            END;
        END LOOP;
    END IF;
    RETURN jsonb_build_object('canreview',review,'workrevision',coalesce(w.revision,0),
        'record',rec,'claims',items,'streams',streams);
END
$$;

-- Only the trusted portal lane resolves private locators. The caller checks
-- the exact visible claim or issue before returning citation content.
CREATE FUNCTION brief_support(c uuid,a uuid,r jsonb) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    body_text text;
    resolved jsonb;
    basis jsonb;
BEGIN
    IF NOT brief_access(c,a,'read') THEN RAISE EXCEPTION 'unavailable'; END IF;
    IF r->>'kind'='judgement' THEN
        SELECT j.ref,j.rationale,j.basis INTO STRICT resolved,body_text,basis
            FROM brief_judgements j WHERE j.case_id=c AND j.ref-'locator'=r-'locator';
        IF EXISTS (SELECT FROM jsonb_array_elements(basis->'support') x
            WHERE NOT brief_ref(c,x,clock_timestamp())) THEN RAISE EXCEPTION 'unavailable'; END IF;
    ELSE
        SELECT r||jsonb_build_object('locator',s.locator),s.body INTO STRICT resolved,body_text
            FROM brief_sources s WHERE s.case_id=c AND s.kind=r->>'kind' AND s.source_id=r->>'id'
            AND s.revision::text=r->>'revision' AND s.digest=r->>'digest' FOR SHARE;
        IF NOT brief_ref(c,resolved,clock_timestamp()) THEN RAISE EXCEPTION 'unavailable'; END IF;
    END IF;
    RETURN jsonb_build_object('ref',resolved,'body',body_text);
END
$$;

-- Only a due, configured stream can expose its scheduled topics and prior
-- scheduled projection to the queue. Do not pass private support locators,
-- signing metadata or release authority into the worker.
CREATE FUNCTION brief_queue(c uuid,stream text) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET timezone='UTC' AS $$
DECLARE
    auth jsonb;
    items jsonb;
    prior jsonb;
BEGIN
    auth:=brief_authority(c,stream,NULL);
    PERFORM FROM brief_schedules s WHERE s.case_id=c AND s.audience=stream
        AND s.operator_id::text=auth->>'proposer' AND s.next_due<=clock_timestamp()
        AND s.config->>'audience_revision'=auth->>'revision'
        AND (s.config->'recipient_ids') @> (auth->'recipients') AND (auth->'recipients') @> (s.config->'recipient_ids')
        FOR SHARE;
    IF NOT FOUND THEN RAISE EXCEPTION 'unavailable'; END IF;
    SELECT coalesce(jsonb_agg(x || jsonb_build_object(
        'support',(SELECT coalesce(jsonb_agg(y||'{"locator":"redacted"}'::jsonb),'[]') FROM jsonb_array_elements(x->'support') y),
        'contrary',(SELECT coalesce(jsonb_agg(y||'{"locator":"redacted"}'::jsonb),'[]') FROM jsonb_array_elements(x->'contrary') y))),'[]')
        INTO items FROM jsonb_array_elements(auth#>'{record,claims}') x
        WHERE x->>'topic_key' IN ('status','blockers') AND auth->'topics' ? (x->>'topic_key')
        AND x->'products' ? 'scheduled_update';
    SELECT jsonb_build_object('id',id,'view',issued->'view') INTO prior FROM brief_releases
        WHERE case_id=c AND audience=stream AND product='scheduled_update' ORDER BY version DESC LIMIT 1;
    IF prior IS NOT NULL AND (prior#>>'{view,audience,revision}'<>auth->>'revision'
        OR NOT ((prior#>'{view,audience,recipient_ids}') @> (auth->'recipients') AND (auth->'recipients') @> (prior#>'{view,audience,recipient_ids}')))
        THEN RAISE EXCEPTION 'unavailable'; END IF;
    RETURN jsonb_set(auth-ARRAY['key','incarnation','approver'],'{record,claims}',items)
        ||jsonb_build_object('previous',prior);
END
$$;

CREATE FUNCTION brief_invalidate() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE c uuid;
BEGIN
    IF TG_TABLE_NAME='brief_delivery' THEN
        SELECT case_id INTO STRICT c FROM brief_releases WHERE id=NEW.release_id;
    ELSE
        c:=NEW.case_id;
    END IF;
    INSERT INTO case_events(case_id,type,payload) VALUES(c,'brief.invalidated','{}');
    RETURN NEW;
END
$$;

DO $setup$
DECLARE f regprocedure; t text;
BEGIN
    FOR f IN SELECT oid::regprocedure FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
        AND proname IN ('brief_access','brief_snapshot','brief_support','brief_queue','brief_invalidate')
    LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp',f,current_schema());
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC',f);
    END LOOP;
    FOREACH t IN ARRAY ARRAY['brief_previews','brief_triggers','brief_deadlines','brief_delivery'] LOOP
        EXECUTE format('CREATE TRIGGER %I AFTER INSERT ON %I FOR EACH ROW EXECUTE FUNCTION brief_invalidate()',t||'_invalidate',t);
    END LOOP;
END
$setup$;
CREATE TRIGGER brief_work_invalidate AFTER UPDATE ON brief_work FOR EACH ROW EXECUTE FUNCTION brief_invalidate();
CREATE TRIGGER brief_schedules_invalidate AFTER INSERT OR UPDATE OF revision,next_due ON brief_schedules
    FOR EACH ROW EXECUTE FUNCTION brief_invalidate();
GRANT EXECUTE ON FUNCTION brief_access(uuid,uuid,text) TO fartex_api,fartex_briefs;
GRANT EXECUTE ON FUNCTION brief_snapshot(uuid,uuid),brief_support(uuid,uuid,jsonb) TO fartex_briefs;
GRANT EXECUTE ON FUNCTION brief_queue(uuid,text) TO fartex_briefs,fartex_brief_worker;
GRANT SELECT,UPDATE(next_due,retry_after) ON brief_schedules TO fartex_brief_worker;
GRANT SELECT,INSERT,UPDATE(generation,worker,lease_until,slot,draft) ON brief_slots TO fartex_brief_worker;
