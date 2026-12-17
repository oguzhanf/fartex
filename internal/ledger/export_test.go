package ledger

import "github.com/oguzhanf/fartex/internal/reach"

// BuildTimelineSQL lets the tests run EXPLAIN on the text that the timeline runs.
var BuildTimelineSQL = buildTimelineSQL

// Only the test binary admits synthetic receipts. All other checks, including
// the pinned policy and guarded transactions, use the real implementation.
var FixturePrepare = (*DB).prepareContainment
var FixtureDecide = (*DB).decideContainment
var FixtureAdmit = (*DB).admitContainment
var FixtureRedeem = (*DB).redeemContainment
var FixtureDispatchFacts = (*DB).containmentDispatchFacts
var FixtureBeginDispatch = (*DB).beginContainmentDispatch
var FixtureFacts = reach.ValidateContainmentFacts
var FixtureDeadline = containmentDeadline
