-- The collection service keeps one periodic sync job queued and removes its own
-- finished sync jobs after an hour (EnsurePeriodicJob). Migration 0008 gave it no
-- DELETE on jobs, so the first real start found "permission denied for table jobs"
-- and the endpoint list was never refreshed from Velociraptor.
--
-- 0008 now grants this too (a new ledger and a second run of 0008 keep it). This
-- file is for a ledger that already holds 0008. Only the collection service gets
-- the right, and only on the job queue; nobody can delete custody, case events
-- or the audit log.
GRANT DELETE ON TABLE jobs TO fartex_collector;
