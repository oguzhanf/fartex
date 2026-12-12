-- M1b security review: a collection records that it is about to start a flow
-- before it asks Velociraptor to start one. If the collector stops between the
-- start and the write of the flow id, the next attempt knows that a flow may
-- exist (and since when) and looks for it instead of starting a second one.
ALTER TABLE collections ADD COLUMN start_intent_at timestamptz;
