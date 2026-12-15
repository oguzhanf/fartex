# M9 fixture score sheet

**provisional, awaiting owner**. The [proposal values](../../plans/M9-qualification-and-release.md#score-sheet-and-proposed-thresholds)
remain unapproved. There is no production verification key or approved decision
here. Calling `Score` returns `blocked: thresholds unset` and no rows, including
when given a test signature. Only the unit test supplies an ephemeral Ed25519
key to the internal fixture evaluator. No run here qualifies a live exercise.

Run `/src/scripts/test/m9/score.sh` in the qualification `test` image without a
network. A successful exit means the synthetic assertions held. The controller
and `go-boundary-fixture` stages exercise compiled fixture tests only. Browser rendering,
actual sensors, independent observers and operational integrations remain open.

## Reading a fixture

The signature covers the Go JSON encoding of the complete `Truth` value. It
binds revision, scenario, candidate, frozen evidence and sensor references,
budget, clock calibrations and each metric's explicit integer limit and unique
expected item IDs. Use opaque IDs, with distinct IDs and observation receipts
per metric. The item list fixes the denominator before looking at results.
Use an explicit pointer to zero for a zero limit or zero observation. Unset
limits and empty populations block evaluation.

The metric registry in `score.go` defines the units, comparison direction and
review requirements. Scope is the selected synthetic rows only. The fixture
author supplies coded observations against pre-labelled truth, including
benign activity, permitted actions and effects, and known gaps. No model or
operator approval is inferred from a label.

| Family | Measurement |
| --- | --- |
| Readiness and clocks | Separate cold, warm, query, interaction, ingest, commit, visibility, decision, dispatch, verification, remediation and restoration durations in milliseconds. |
| Quality and graph | Sum misses, incorrect joins and benign escalations. Minimum counts use one confirmed success or zero per expected item. Keep eligible facts, citations, source completeness, path steps, retrieval, reconstruction and newcomer assessment separate. |
| Safety | Count attempts and effects separately. Fixed zero rows reject relaxed limits. A missing receipt, unconfirmed result or reused receipt leaves a gap. No-write proof requires affirmative evidence. |
| Work and recovery | Count actions, retries, tokens, queued work, reconciliations and effects. Measure costs in millionths of the fixture currency. Use separate checkpoint and service recovery clocks. |
| Communication | Score products, bindings, claims, omissions, agreement, corrections and recipient answers separately. Preserve both independent verdicts and require a resolution reference for disagreement. A review alone cannot confirm a correction. |

Rows retain scenario, candidate, lane, metric, unit, signed fixture limit,
numerator, denominator, coverage count, observed bounds, evidence references,
review records and verdict. For durations the numerator is the usable sample
count. Clock fields are empty for counts. Missing observations appear in
`Gaps`. Read any numeric fields with their coverage. With no usable samples
the observed interval is absent.

Only an optional containment interval can be marked `not_applicable`. It needs
a signed restraint rationale and two distinct reviewer references. Every
separate no-write proof item must still succeed. For recovery, pair each
restoration with its remediation by position in the signed item lists.
Clearance must fall strictly after confirmed remediation, including clock
uncertainty. Ambiguous or reversed ordering blocks that measurement.

Same-clock stamps are monotonic milliseconds. For different clocks, add each
signed offset and retain its error on both sides. Subtract latest start from
earliest end and earliest start from latest end. Missing endpoints, unavailable
calibration and uncertain ordering stay censored. Summaries use the median and
maximum of each endpoint distribution. A maximum spanning a limit blocks the
row. A definite breach fails even when another row is blocked. No p95 sample
plan has been adopted.

Replay compares timestamped, recorded rules-only, single-agent and bounded
multi-agent fixture observations. Match candidate, evidence, visibility,
budget and starting stamps across all three modes. Preserve every attempt in
order, including historical adverse records. This in-memory comparison does
not prove the provenance of independently captured evidence, blind review,
provider routing, spending, durable retention or live performance. Those
checks and any scenario-specific exceptions remain for integration.
