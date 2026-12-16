# M6 containment rules

**Adopted by the owner 2026-12-16 · B1–B5, D1–D6 and V1–V4**

The M6 build may start. A1–A4 may enter qualification. All start disabled. A3 remains fixture-only until Entra is qualified. The [lab hold](2026-12-16-owner-decisions.md) blocks live trials. Each trial still needs separate owner approval.

Sources are [owner requirements](../owner-requirements.md) (R), [design goals](../design-goals.md) (DG) and the [M6 plan](../plans/M6-containment.md) (M6). Task numbers refer to M6. The adopted limits below come from the plan. R6 establishes the need for containment without prescribing those limits.

## What can run

| Rule | Boundary | Source |
|---|---|---|
| B1 · Never offer | Exclude offensive capabilities, hack-back and any operation outside explicitly authorized defensive scope. No approval can override this boundary. | R1–3, R6, M6 Global Constraints |
| B2 · Read only | Within existing read authority, allow observation, analysis and proposals without a new containment approval. A model may propose only. Evidence cannot issue instructions. Collection access never authorizes a change. | R3–4, R8–9, M6 Baseline and authority, Tasks 3 and 12 |
| B3 · Human decision | Every application, release and recovery in the catalogue needs its own two-person decision. No standing write grant, automatic response, emergency exception or model approval. Only the isolated executor may perform an approved change. | R6, DG-12, M6 Owner decisions, Tasks 3 and 12 |
| B4 · Block by default | Refuse bulk requests, arbitrary commands, unknown actions, inferred ownership, unenrolled or unauthorized targets and unqualified variants. Deny on missing or conflicting policy facts. | R1, R6, M6 Tasks 0–2 |
| B5 · Protected targets | Refuse domain controllers, the fartex host and control plane, endpoint agents, responder processes, emergency access accounts, privileged and service identities, and unknown classifications. Check indirect membership and dependencies. Operators cannot waive protection. | R1, R6, M6 Owner decisions, Task 2 |

## Candidate catalogue

All rows start disabled. Each direction requires B3 independently. An owner-approved isolated trial and independent evidence must qualify each exact action, platform, permissions, adapter, observer and recovery path. Fixture results alone cannot qualify live use. Requalify changed profiles. **Sources** R6, R18–19, DG-10, M6 Tasks 0 and 13.

| Rule and candidate | Scope and effect to verify | Separately approved recovery | Source |
|---|---|---|---|
| A1 · Isolate host | First candidate is one enrolled Windows endpoint. Verify the named harmful path is blocked while management and evidence collection still work. Linux and macOS remain disabled. | Remove only the isolation applied by this operation. Verify intended connectivity and existing protections. | R6, DG-10, M6 Tasks 6, 7, 9 and 13 |
| A2 · Disable account | One eligible directory object. Qualify AD DS separately. Keep Entra fixture-only. Check the changed state, replication where applicable, sign-in effect and any surviving access. | Re-enable only if this operation disabled it and no later hold or change conflicts. Verify intended access and preservation of unrelated settings. | R6, DG-10, M6 Tasks 6, 8 and 9 |
| A3 · Revoke sessions | Entra fixture-only. AD DS unsupported. Show that all affected issuer sessions for one principal are in scope. Verify issuer effect and remaining application access separately. | Irreversible. Authorize and verify fresh authentication after clearance. Never recreate old sessions. | R6, DG-10, M6 Conflicts and resolution, Tasks 6, 8 and 9 |
| A4 · Stop process | One verified instance of an eligible Windows workload. Verify that instance ended and check for continuing harmful activity. A replacement instance is a different target. | Irreversible. Approve a clean restart of the qualified workload and verify health. Lost runtime state stays lost. | R6, DG-10, M6 Conflicts and resolution, Tasks 6, 7 and 9 |

## Decision and execution

| Rule | Requirement | Source |
|---|---|---|
| D1 · Two people | A named requester submits or adopts the proposal. A different named approver reviews it. Require current case membership, explicit action and target-class delegation, and recent reauthentication. Reject shared or service identities, self-approval and self-assigned complementary rights. | R6, DG-12, M6 Tasks 2–3 |
| D2 · One preview | In one case panel show exact target identity, action, before and after, affected scope, dependencies, disruption, surviving paths, evidence, recovery limits and absolute UTC deadline. One deliberate approval signs only this revision and its exact contents. Preview is read-only. | R11, R21, DG-5, DG-9, DG-12, DG-18, M6 Tasks 1, 3 and 11 |
| D3 · Expiry | Set a fixed deadline at preview creation, at most five minutes later and no later than any relevant case, authority, identity or credential expiry. Deny at or after that instant using database UTC. Bound already admitted work separately. Expiry never releases an applied control. | R6, DG-12, M6 Owner decisions, Tasks 1 and 3–4 |
| D4 · Recheck | Invalidate disconnected or stale previews. Recheck scope, identity, preconditions, delegation, protection, policy, qualification, stop state and deadline at approval and final admission. A changed binding means zero writes to either target and a fresh preview and decision. | R6, DG-12, M6 Review Focus 2, Tasks 2–5 and 11 |
| D5 · Limits | Allow one target per decision and one change in flight per target across cases and per tenant. In each rolling 15 minutes allow two new dispatches per case and five per tenant, with one per target in the same direction. Reserve separate recovery capacity of one per case and two per tenant with the same concurrency controls. | R6, DG-12, M6 Owner decisions, Task 4 |
| D6 · Stop and rearm | One designated operator can stop immediately. Cancel undispatched changes and recoveries, retain applied controls and reconcile admitted work that may still complete. Allow read-only review while stopped. Require two distinct operators including an owner delegate to review uncertain effects and protections before rearming. Old approvals never resume. | R6, DG-10, DG-12, M6 Tasks 4–5 and 9 |

## Proof and recovery

| Rule | Requirement | Source |
|---|---|---|
| V1 · Evidence | Show **Contained** only for a named harmful path with fresh independent post-action evidence of effect, residual access checks and surviving management control. A receipt, model claim or unreachable target is insufficient. Show partial, unknown or contradictory results with evidence links. Preserve an append-only record of decisions, refusals, actions, observations and recovery. | R6, R11, DG-9–10, M6 Tasks 6 and 10–11 |
| V2 · Uncertainty | Require proof that retries cannot add another effect. After lost replies or crashes, reconcile independently. Block repeats and conflicting changes while the outcome remains unknown. Keep variants without a proven single effect disabled pending an explicit owner decision. | R6, DG-10, M6 Shared execution rules, Task 5 |
| V3 · Recovery | Link a new request to the original action. Require current recovery delegation, asset or directory owner clearance, a fresh preview and separate two-person approval even after the original expires. Verify ownership and preserve later changes or external holds. Report recovered only after independent verification. Keep failures visible. | R6, DG-10, DG-12, M6 Tasks 6 and 9 |

## Backup restore

**Separate owner decision of 2026-12-16.** Cancel every restored pending or approved request, including recovery requests. An analyst must request the action again and obtain approval again against a fresh preview. No restored approval is reusable. D1 applies to the new request. Implementation is separate.

**V4.** Start stopped. Preserve historical evidence, invalidate old execution authority and queued work, and reconcile possible effects independently before rearming. Cancellation does not undo an external change. **Sources** R6, DG-10, DG-12, M6 Tasks 4, 5 and 12.

## Owner questions and answers

1. Which candidate rows may enter qualification, and in what order? Should Windows isolation be the only initial candidate?
   **Selected.** All four may enter qualification. No order was specified.
2. For A3 and A4, is verified fresh authentication or clean restart acceptable, or must every action be literally reversible?
   **Answered.** Selection accepts the irreversible effects and verified recovery by fresh authentication for A3 and clean restart for A4.
3. Which roles may request, approve, clear recovery, stop and rearm? What reauthentication interval should apply?
   **Open.** D1, D6 and V3 set separation, delegation and clearance requirements. The specific role assignments and reauthentication interval remain open. D3 limits preview lifetime.
4. Are the protected classes, five-minute maximum and rate limits acceptable? Which additional classes need protection?
   **Answered.** B5, D3 and D5 accepted as written. No additional classes specified.
5. Must each profile prove exactly one effect, or may a named variant allow a single dispatch with an unresolved outcome and blocked retries?
   **Settled by V2.** Each profile must prove retries cannot add a second effect. Unproven variants stay disabled pending an explicit owner decision. No exception was granted.
6. Does the owner accept the proposed rules and the M6 plan's versioned Go policy evaluator for review before implementation? Live qualification and approval of each exercise remain separate decisions.
   **Answered.** Yes. The M6 build may start with the versioned Go policy evaluator. Live trials remain blocked.
