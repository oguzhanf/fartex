-- Task 9. Only a protected owner feed may stage a clearance receipt.
-- The existing current-clearance row can be withdrawn or superseded.
CREATE TABLE containment_recovery_receipts (
    id uuid PRIMARY KEY, case_id uuid NOT NULL, operation_id text NOT NULL,
    receipt jsonb NOT NULL,
    FOREIGN KEY(case_id,operation_id) REFERENCES containment_parents
);
CREATE TRIGGER containment_recovery_receipts_immutable BEFORE UPDATE OR DELETE ON containment_recovery_receipts
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
REVOKE ALL ON containment_recovery_receipts FROM PUBLIC;

-- An owner may withdraw an earlier receipt without changing the base
-- clearance fields. Only the explicitly selected receipt is current.
ALTER TABLE containment_clearances
    ADD COLUMN recovery_receipt_id uuid REFERENCES containment_recovery_receipts;

-- Keep only opaque references. NULL on either side marks selection or
-- withdrawal. Two non-NULL references record supersession in one event.
CREATE TABLE containment_clearance_audit (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    case_id uuid NOT NULL, operation_id text NOT NULL,
    old_receipt_id uuid REFERENCES containment_recovery_receipts,
    new_receipt_id uuid REFERENCES containment_recovery_receipts,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (old_receipt_id IS DISTINCT FROM new_receipt_id),
    FOREIGN KEY(case_id,operation_id) REFERENCES containment_parents
);
REVOKE ALL ON containment_clearance_audit FROM PUBLIC;
REVOKE ALL ON SEQUENCE containment_clearance_audit_id_seq FROM PUBLIC;
CREATE TRIGGER containment_clearance_audit_immutable BEFORE UPDATE OR DELETE ON containment_clearance_audit
    FOR EACH ROW EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER containment_clearance_audit_no_truncate BEFORE TRUNCATE ON containment_clearance_audit
    FOR EACH STATEMENT EXECUTE FUNCTION reach_immutable();
CREATE TRIGGER containment_clearances_no_truncate BEFORE TRUNCATE ON containment_clearances
    FOR EACH STATEMENT EXECUTE FUNCTION reach_immutable();

CREATE FUNCTION containment_record_clearance() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.recovery_receipt_id IS DISTINCT FROM NEW.recovery_receipt_id THEN
        INSERT INTO containment_clearance_audit(case_id,operation_id,old_receipt_id,new_receipt_id)
        VALUES (coalesce(NEW.case_id,OLD.case_id),coalesce(NEW.operation_id,OLD.operation_id),
                OLD.recovery_receipt_id,NEW.recovery_receipt_id);
    END IF;
    RETURN NULL;
END
$$;
REVOKE ALL ON FUNCTION containment_record_clearance() FROM PUBLIC;
CREATE TRIGGER containment_clearance_changed AFTER INSERT OR UPDATE OR DELETE ON containment_clearances
    FOR EACH ROW EXECUTE FUNCTION containment_record_clearance();

-- Avoid a circular restore dependency from requests back to observations.
-- Check the immutable observation ID and the exact operation together below.
ALTER TABLE containment_requests
    ADD COLUMN recovery_receipt_id uuid REFERENCES containment_recovery_receipts,
    ADD COLUMN recovery_observation_id uuid,
    ADD COLUMN recovery_retired_at timestamptz;
CREATE UNIQUE INDEX containment_one_recovery ON containment_requests ((proposal->>'parent_operation_id'))
    WHERE recovery_receipt_id IS NOT NULL AND recovery_retired_at IS NULL
        AND status IN ('proposed','awaiting_approval','approved');

-- Keep the approval and its admission charge. Only a terminal unsuccessful
-- recovery frees this reservation. A successful recovery consumes the parent.
CREATE FUNCTION containment_release_recovery_reservation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE containment_requests q SET recovery_retired_at=clock_timestamp()
        FROM containment_grants g JOIN containment_admissions a USING(job_id,operation_id)
        WHERE g.job_id=NEW.job_id AND a.direction='recover' AND q.id=g.request_id
          AND q.recovery_receipt_id IS NOT NULL AND q.recovery_retired_at IS NULL;
    RETURN NEW;
END
$$;
REVOKE ALL ON FUNCTION containment_release_recovery_reservation() FROM PUBLIC;
CREATE TRIGGER containment_recovery_retirement AFTER UPDATE OF status ON containment_jobs
    FOR EACH ROW WHEN (OLD.status='admitted' AND NEW.status IN ('failed','unresolved_released'))
    EXECUTE FUNCTION containment_release_recovery_reservation();

-- The decision authority verifies both signatures and recomputes the verdict.
-- Admission and broker start recheck the same pinned, append-only evidence
-- and current owner state. A superseding observation requires fresh review.
CREATE FUNCTION containment_recovery_check(request uuid) RETURNS boolean
LANGUAGE sql STABLE SET timezone='UTC' AS $$
    SELECT EXISTS (
        SELECT FROM containment_requests q
        JOIN containment_recovery_receipts r ON r.id=q.recovery_receipt_id AND r.case_id=q.case_id
            AND r.operation_id=q.proposal->>'parent_operation_id'
        JOIN containment_clearances l ON l.case_id=r.case_id AND l.operation_id=r.operation_id
            AND l.recovery_receipt_id=r.id
        JOIN containment_admissions a ON a.operation_id=r.operation_id AND a.case_id=r.case_id
        JOIN reach_cases rc ON rc.case_id=q.case_id AND rc.tenant_id=a.tenant_id
        JOIN containment_grants g ON g.job_id=a.job_id AND g.operation_id=a.operation_id
        JOIN containment_jobs j ON j.job_id=a.job_id AND j.target_id=a.target_id AND j.tenant_id=a.tenant_id
        JOIN containment_targets t ON t.case_id=q.case_id AND t.target_id=a.target_id AND t.definition=q.proposal->'definition'
        JOIN containment_inventory i ON i.id=t.receipt_id
        JOIN containment_observations h ON h.id=q.recovery_observation_id AND h.operation_id=a.operation_id
        JOIN containment_observers o ON o.generation=h.generation
        WHERE q.id=request AND q.run_id IS NULL AND q.requester_id IS NOT NULL
          AND a.direction='apply' AND t.definition->>'direction'='recover'
          AND g.binding#>'{Preview,Input,Proposal,definition}'=jsonb_set(t.definition,'{direction}','"apply"')
          AND g.binding#>'{Preview,Input,Proposal,target}'=q.proposal->'target'
          AND g.binding#>'{Preview,Input,Observed,Identity}'=t.identity_binding
          AND r.receipt->>'OwnerReceiptID'=r.id::text AND r.receipt @> l.clearance
          AND r.receipt->'CleanupDigest'=i.observed->'StateDigest'
          AND h.report->'PostStateDigest'=r.receipt->'CleanupDigest'
          AND r.receipt->'ParentEffectDigest'=a.effect_digest
          AND r.receipt @> '{"Owned":true,"RemoteFenced":true,"NoExternalHold":true,"Remediated":true,"Unchanged":true}'
          AND (i.observed->>'ObservedAt')::timestamptz>=h.observed_at
          AND (l.clearance->>'IssuedAt')::timestamptz>=h.assessed_at
          AND (l.clearance->>'ExpiresAt')::timestamptz>clock_timestamp()
          AND NOT EXISTS (SELECT FROM containment_grants used
              WHERE used.request_id<>q.id AND used.binding#>>'{Preview,Input,Proposal,definition,direction}'='recover'
                AND used.binding#>>'{Preview,Input,CaseID}'=q.case_id::text
                AND used.binding#>>'{Preview,Input,Clearance,ParentOperationID}'=a.operation_id
                AND used.binding#>>'{Preview,Input,Clearance,OwnerID}'=l.clearance->>'OwnerID'
                AND (used.binding#>>'{Preview,Input,Clearance,IssuedAt}')::timestamptz=(l.clearance->>'IssuedAt')::timestamptz)
          AND o.expires_at>clock_timestamp() AND containment_observation_snapshot(a.operation_id,h.generation) IS NOT NULL
          AND h.lower_us>h.prior_upper AND h.lower_us+300000000>extract(epoch FROM clock_timestamp())*1000000
          AND NOT EXISTS (SELECT FROM containment_observations later
              WHERE later.operation_id=h.operation_id AND later.ordinal>h.ordinal)
          AND ((j.status='done' AND EXISTS (
                SELECT FROM containment_release_proofs p WHERE p.operation_id=h.operation_id AND p.generation=h.generation
                    AND p.terminal='done' AND p.verdict_digest=h.verdict_digest
                    AND p.report_digest=sha256(convert_to(h.report::text,'UTF8'))))
            OR (j.status='unresolved_released' AND EXISTS (
                -- Two-person release alone establishes no effect. Require a
                -- new independent assessment strictly after the release.
                SELECT FROM containment_release_proposals b WHERE b.operation_id=a.operation_id
                    AND b.proposal_id IS NOT NULL
                    AND h.lower_us>extract(epoch FROM b.decided_at)*1000000)))
          AND NOT EXISTS (
              SELECT FROM containment_jobs other JOIN containment_grants og USING(job_id)
              JOIN containment_requests oq ON oq.id=og.request_id
              LEFT JOIN containment_admissions oa ON oa.job_id=other.job_id
              WHERE other.tenant_id=a.tenant_id AND other.target_id=a.target_id AND og.request_id<>q.id
                AND other.job_id<>a.job_id AND (other.status IN ('queued','admitted')
                  -- Every intervening admission fences the original effect,
                  -- except an unsuccessful attempt to recover that very
                  -- effect reviewed anew after its terminal transition.
                  OR (oa.admitted_at>=a.admitted_at AND (
                      oa.direction='recover' AND oa.case_id=q.case_id
                      AND other.status IN ('failed','unresolved_released')
                      AND og.binding#>>'{Preview,Input,Proposal,parent_operation_id}'=a.operation_id
                      AND (l.clearance->>'IssuedAt')::timestamptz>oq.recovery_retired_at
                  ) IS NOT TRUE)))
    )
$$;
REVOKE ALL ON FUNCTION containment_recovery_check(uuid) FROM PUBLIC;

DO $guards$
DECLARE f regprocedure; original text; needle text; locks text;
BEGIN
    EXECUTE format('ALTER FUNCTION containment_recovery_check(uuid) SET search_path TO pg_catalog, %I, pg_temp',current_schema());
    EXECUTE format('ALTER FUNCTION containment_release_recovery_reservation() SET search_path TO pg_catalog, %I, pg_temp',current_schema());
    EXECUTE format('ALTER FUNCTION containment_record_clearance() SET search_path TO pg_catalog, %I, pg_temp',current_schema());

    -- An agent cannot mint a recovery request through the proposal entry point.
    original:=pg_get_functiondef('containment_propose(uuid,uuid,uuid,text,integer,jsonb)'::regprocedure);
    needle:=$old$AND (t.definition->>'direction'='apply' OR proposal ? 'parent_operation_id')$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected proposal guard'; END IF;
    EXECUTE replace(original,needle,$new$AND t.definition->>'direction'='apply'$new$);

    -- Keep the non-locking poll on one statement snapshot. Final admission,
    -- endpoint redemption and broker start all use the locked variant.
    FOREACH f IN ARRAY ARRAY['containment_locked_facts(jsonb,text)'::regprocedure,
        'containment_snapshot_facts(jsonb,text)'::regprocedure]
    LOOP
        original:=pg_get_functiondef(f);
        needle:=$old$IF t.definition->>'direction'='recover' THEN$old$;
        IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected recovery guard'; END IF;
        locks:=CASE WHEN f='containment_locked_facts(jsonb,text)'::regprocedure THEN $lock$
        PERFORM FROM containment_admissions ad JOIN containment_observations h USING(operation_id)
            JOIN containment_observers o USING(generation)
            JOIN containment_clearances l ON l.case_id=q.case_id AND l.operation_id=ad.operation_id
            WHERE h.id=q.recovery_observation_id AND ad.operation_id=q.proposal->>'parent_operation_id'
            FOR SHARE OF ad,o,l;
        IF NOT FOUND THEN RETURN; END IF;$lock$ ELSE '' END;
        EXECUTE replace(original,needle,needle||locks||$new$
        IF NOT containment_recovery_check(q.id) THEN RETURN; END IF;$new$);
    END LOOP;

    -- A3 clearance is read-only. Its acknowledgement must identify exactly
    -- the applied revocation reviewed by the two humans.
    original:=pg_get_functiondef('containment_dispatch_record(jsonb,jsonb)'::regprocedure);
    needle:=$old$facts:=containment_intent(e);$old$;
    IF array_length(string_to_array(original,needle),1)<>2 THEN RAISE EXCEPTION 'unexpected receipt guard'; END IF;
    EXECUTE replace(original,needle,needle||$new$
    IF facts#>'{Grant,Preview,Input,Proposal,definition}' @> '{"kind":"revoke_sessions","direction":"recover"}'
        AND (r->>'EvidenceRef' IS DISTINCT FROM facts#>>'{Grant,Preview,Input,Proposal,parent_operation_id}'
          OR NOT EXISTS (
            SELECT FROM containment_admissions parent
            WHERE parent.operation_id=r->>'EvidenceRef' AND parent.direction='apply'
              AND parent.case_id::text=facts#>>'{Grant,Preview,Input,CaseID}'
              AND parent.tenant_id=facts#>>'{Grant,Preview,Input,TenantID}'
              AND parent.target_id=facts#>>'{Grant,Preview,Input,Proposal,target,id}')) THEN
        RAISE EXCEPTION 'receipt denied' USING ERRCODE='42501';
    END IF;$new$);
END
$guards$;
