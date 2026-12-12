-- A request can only supply the identity, case, actor and creation time.
-- The table defaults create a queued run with zero totals and no start or finish time.
REVOKE INSERT ON TABLE agent_runs FROM fartex_api;
GRANT INSERT (id, case_id, requested_by, created_at) ON TABLE agent_runs TO fartex_api;
