-- Provisional synthetic grants awaiting owner review. No runtime role may
-- authorize its own export. Unknown retention state defaults to retain.
CREATE TABLE custody_grants (
    deployment text NOT NULL CHECK (length(deployment) BETWEEN 1 AND 128),
    case_id uuid NOT NULL REFERENCES cases,
    operator_id uuid NOT NULL REFERENCES operators,
    policy_digest text NOT NULL CHECK (policy_digest ~ '^[a-f0-9]{64}$'),
    expires_at timestamptz NOT NULL,
    holds boolean NOT NULL DEFAULT true,
    pending_recovery boolean NOT NULL DEFAULT true,
    PRIMARY KEY (deployment,case_id,operator_id)
);
REVOKE ALL ON custody_grants FROM PUBLIC;
