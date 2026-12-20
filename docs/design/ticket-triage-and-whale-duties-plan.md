---
title: "Plan: ticket triage and unified whale duties"
status: accepted
stage: DECIDED
next: "Build Slice 1: strict ticket execution-routing policy and trusted origin metadata."
depends-on:
  - ticket-triage-and-whale-duties.md
  - external-ticket-bridge.md
  - scheduled-tasks.md
  - ../reference/composable-audit-loops.md
tags: [tillr, implementation-plan, tickets, triage, whale]
summary: "Five ordered, independently gated implementation slices for trusted ticket routing, semantic triage, outbox lifecycle closure, roadmap-backed bug records, and one whale duty scheduler."
---

# Plan: ticket triage and unified whale duties

**Status:** 2026-12-20. Written against `d73ae026c7d7a89e3cc3105849099d6e7ddff803`.

**Design:** [Ticket triage and whale duties](./ticket-triage-and-whale-duties.md).
Precedence: the design wins on behavior; the current tree wins on facts; this plan is advice and
is the first thing to be wrong. If a test does not fail as predicted, a named file is dirty, a
named symbol is gone, the change needs a file outside the slice fence, or a gate fails outside
its scope, stop and report without committing. Do not twist the tree to preserve this map.

## Current tree

- [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) already parses
  `[[tickets.bridge]]` and validates its existing transport keys. It has no ticket routing table.
- [`tools/tillr-bridge/contract/contract.go`](../../tools/tillr-bridge/contract/contract.go) carries
  tracker-neutral tickets, comments, and canonical statuses. `ExternalTicket` carries no passed
  trust or origin fields.
- [`tools/tillr-bridge/intake/routing.go`](../../tools/tillr-bridge/intake/routing.go) still maps labels
  and kinds directly to `request`, `idea`, or `triage`. Its use for authorization is superseded.
- [`tools/tillr-bridge/intake/intake.go`](../../tools/tillr-bridge/intake/intake.go) accepts a
  four-action read-only triage result. It creates an item for `request` or `idea` and otherwise
  enqueues `declined`.
- [`tools/tillr-item/item/sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go) and
  [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) order linked
  design documents and explicit item blocks. They do not synthesize an item from a plain
  `docs/bugs/` record.
- [`tools/tillr-drain/internal/auditsched/schedule.go`](../../tools/tillr-drain/internal/auditsched/schedule.go)
  schedules only `bug-class-audit`. The separate `periodic-checkin` loop remains a fixed 30-minute
  timer in [`config/tillr/loops/periodic-checkin.json`](../../config/tillr/loops/periodic-checkin.json),
  and the whale skill still contains its own re-arming instructions.

## Map

| Path | Change |
| :--- | :--- |
| `.tillr.toml` | Add this repository's explicit ticket route rows for all four kinds. |
| `tools/tillr/settings/settings.go` and ticket settings tests | Parse and validate strict `[[tickets.route]]` rows. |
| `tools/tillr/drainstate/` (new) | Project active drain mode from `drain_runtime_config` without importing `tillr-drain/internal`. |
| `tools/tillr-bridge/contract/contract.go` and fixtures | Add passed trust/origin metadata and `wontfix`; enforce resolved payload evidence. |
| `tools/tillr-bridge/adapters/flapboard/main.go` and tests | Preserve structured trust/origin fields from the adapter payload. |
| `tools/tillr-bridge/intake/` | Replace filing-time door authorization with six-path triage resolution, pure policy matching, durable route storage, and duplicate disposition. |
| `tools/tillr-item/schema/schema.go` | Add generic route and whale-duty state tables plus migrations through registered DDL. |
| `tools/tillr-item/item/lifecycle.go` and `tools/tillr-drain/internal/ticketbridge/bridge.go` | Enqueue lifecycle transitions atomically from durable route and item facts. |
| `tools/tillr-bridge/outbox/` | Enforce legal transition order and reject invalid closed-loop payloads. |
| `docs/bugs/<slug>.md` and `docs/tillr/roadmap.md` | Add canonical bug records and concise ranked links; no example is created by the plan slice itself. |
| `tools/tillr-item/item/sync_bug.go` (new) and sync tests | Parse plain bug records, create or update deterministic bug items, and rank them with roadmap entries. |
| `tools/tillr-drain/internal/dutysched/` (new) and tests | Generalize scheduling into one pure duty planner and one state writer. |
| `tools/tillr-drain/drain/post_landing.go`, `internal/bgactors/state.go`, and loop tests | Replace the bug-class-only actor with the unified duty actor. |
| `config/tillr/loops/*.json` | Declare responder, completion, grace, and pressure data on responsibility loops. |
| `tools/tillr-watch/` | Expose watch facts to the duty scheduler; remove independent reminder decisions from the whale path. |
| `yolo-packs/tillr/skills/whale/SKILL.md`, `checkin-playbook.md`, and `alert-playbook.md` | Retire the fixed timer and describe the scheduler's non-preemptive briefing. |
| `tools/tillr/eventcontract/contract.json` and contract tests | Register route, outbox, and duty facts with their owning modules. |

## Reuse before writing

- `settings.parseTicketBridge` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)
  is the strict TOML pattern. Reuse its path-qualified errors and unknown-key refusal for ticket routes.
- `intake.New` already injects `Now`, `Sleep`, and fake adapter clients. Keep route and scheduler tests
  clock-driven through those seams; no elapsed-time assertions or sleeps.
- `item.FileRequest`, `item.IdeaWithDenyList`, and `item.ApplyWithReceipt` are the item write boundary.
  New effects transact through these functions rather than issuing parallel ad hoc item inserts.
- `roadmapLink`, `roadmapBlocks`, and `planRoadmapRanks` in
  [`sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go) already define roadmap-link ordering
  and interleaving. Bug records join that ordering; do not build a second priority list.
- `loops.StartCycle`, `loops.RecordEvidence`, and `loops.CloseCycle` in
  [`tools/tillr/loops/verifier.go`](../../tools/tillr/loops/verifier.go) already provide durable cycle
  evidence. Reuse them for responder work when a duty is answered by an audit loop.
- `watch.Evaluator.UnsettledReminders` and the existing foreground owner status expose alert age,
  settlement, and attachment. The scheduler consumes those facts; it does not replace the watch rules.

## Traps

- **Constraint:** `triaged` is not a route. Do not persist triage success without one of the six terminal
  paths, a next actor, and an outbox update in the same transaction.
- **Constraint:** a tracker `kind` or label is input, not build authority. The pure route decision uses the
  repository policy plus passed trust/origin metadata and the active mode.
- **Constraint:** `tools/tillr-bridge` cannot import `tools/tillr-drain/internal`. The read-only active-mode
  projection belongs in `tools/tillr`, or is passed through a versioned bridge request, not leaked through
  an internal import.
- **Constraint:** `resolved` requires a landed commit SHA. A question answer, duplicate, invalid report,
  or declined feature uses `wontfix` with the reason.
- **Constraint:** a bug record and roadmap line are repository truth, but tracker IDs, private URLs,
  bridge names, and scraper details stay in `external_ticket_links` and read-only views.
- **Constraint:** schedule evaluation does not promise an exact wake time. The drain's existing event and
  poll loops calculate due state when present; the scheduler must not add a daemon or host timer.
- **Constraint:** higher pressure is delivery only. It must never preempt a running lane, change item
  rank, or mutate a tracker, item, or alert as evidence of notification delivery.

## Slice 1: execution routing, trust, origin, and active mode

**Independent.** This slice owns config and routing only; it does not change triage effects.

**Settled.** Do not re-open [Option A](./ticket-triage-and-whale-duties.md#OQ-TTW1). Flapboard owns
cross-workspace trust and admission. It passes structured trust and origin metadata. `tillr` owns local
execution routing from ticket kind, passed metadata, and active drain mode. Every accepted kind needs an
explicit route, and a missing route is a configuration fault.

**Preconditions.** Run the existing settings and bridge tests before editing. Stop and report if
`parseTicketBridge`, `ExternalTicket`, `ResolveDoor`, or the Flapboard adapter normalization are absent.

**Tests first.** Add these red cases before production code:

```text
tools/tillr/settings/tickets_bridge_test.go
- accepts one strict route for each kind using trust, origin, drain_modes, and execution
- refuses a duplicate matcher, unknown kind, unknown trust/origin token, and unknown drain mode
- refuses a bridge whose accepted kinds do not all have a route

tools/tillr-bridge/contract/contract_test.go
- decodes trust: "trusted" and origin: "local-agent" from the record-v1 fixture
- preserves untrusted metadata instead of inferring a trusted default

tools/tillr-bridge/intake/routing_test.go
- bug + trusted + local-agent + mode all returns execution=immediate
- the same bug under mode only returns execution=roadmap
- feature + trusted + local-agent is execution=hold, never immediate
- an unmatched policy returns configuration-fault rather than a default door
```

Red command:

```bash
go test ./tools/tillr/settings ./tools/tillr-bridge/contract ./tools/tillr-bridge/intake ./tools/tillr-bridge/adapters/flapboard
```

**Change.**

- Add `TicketRoute` to `Settings`; parse `[[tickets.route]]` with exact keys `kind`, `trust`, `origin`,
  `drain_modes`, and `execution`. Route tokens are exact matches or the explicit wildcard `*`.
- Add `trust` and `origin` to `ExternalTicket`; update the golden adapter fixtures. The Flapboard
  adapter copies these fields but never decides their value.
- Add `drainstate.ActiveMode` with modes `all`, `scoped`, `only`, and `none`, projected from the
  existing `drain_runtime_config` dispatch rows. `none` is an explicit active mode, not absence.
- Add a pure matcher in `intake/routing.go`. Keep `ResolveDoor` only as a compatibility reader during
  the migration; remove its direct-label authorization from the effectful intake path.
- In `.tillr.toml`, add one route row per accepted kind for this repository. Use no unclassified bridge
  route unless the bridge declares that kind accepted.

**Gates.** Run the red command above, then each touched module's full `go test ./...`, and run
`uvx vantage-check docs/design/ticket-triage-and-whale-duties-plan.md` after the plan edit.

**Fences.** No triage outcome schema, external outbox behavior, bug parser, or whale scheduler change in
this slice. Do not add tracker-specific trust fields or logic outside the Flapboard adapter.

**Commit:** `feat(tickets): add trust-aware execution routing`.

**Report:** Include the red output, green module tests, and whether the current dispatch rows matched
all four `drainstate.ActiveMode` values without adapter-specific code.

## Slice 2: semantic deduplication and six terminal routes

**After Slice 1.** Routing metadata must exist before the triage outcome shell uses it.

**Settled.** Do not re-open the six-path model in [Section 3](./ticket-triage-and-whale-duties.md#3-one-triage-decision-has-a-concrete-next-step).
A triage run produces `duplicate`, `canonical_bug`, `investigation`, `owner_judgment`, `needs_info`, or
`closed`. It records rationale, duplicate links, canonical pointer, next actor, and a route version.
Semantic duplicate judgment happens here, not at filing time. The shell may issue effects only after the
pure decision validates.

**Preconditions.** Run `go test ./tools/tillr-bridge/intake` and verify the external link table and
`TriageRunner` still exist. Stop if Slice 1 did not land or if an existing path named differently in
`intake/intake.go` has already taken over triage mutation.

**Tests first.** Add the following cases to `tools/tillr-bridge/intake/`:

```text
TestTriageDecisionSixRoutesRejectsBareTriaged
- a decision with route="" fails with triage-route-required
- every accepted route requires a next_actor
- canonical_bug requires a canonical pointer and checkable criteria
- needs_info requires one concrete question

TestSemanticDuplicateUsesCurrentWork
- two differently worded tickets with matching symptoms and same affected component return duplicate
- the fake tracker records one duplicate update; no request or idea row is added
- a shared keyword with different reproduction and component returns canonical_bug, not duplicate

TestTriageClaimIsSerializable
- two runners decide the same external ticket at route version 1
- the first route commits
- the second fails stale-route-version and creates no second route, item, or outbox update

TestTriageRoutesAtomically
- for each non-duplicate route, inject failure at the outbox insert
- the route, item or proposal, and link write all roll back
```

Red command:

```bash
go test ./tools/tillr-bridge/intake -run 'TestTriage'
```

**Change.**

- Expand `TriageDecision` in `intake/intake.go` to a versioned record with `route`, `kind`, `reason`,
  `canonical_ref`, `duplicate_refs`, `next_actor`, `question`, `title`, `criteria`, and `execution` from
  Slice 1. Keep the seat read-only; it writes one JSON decision in its scratch output.
- Add `external_ticket_triage` in `ExternalTicketsDDL`. Store one current route per active link,
  `route_version`, and serialized duplicate/canonical pointers. Use a claim token so the complete
  route transaction wins once; a stale result cannot overwrite it.
- Add a pure validator and planner in `tools/tillr-bridge/intake/triage.go` (new). It validates shape and
  resolves the item, bug-record, investigation, owner-judgment, needs-info, or closed effects.
- Add one effectful settlement function in `store_ops.go`. Within one transaction it applies the route,
  creates the admitted item through the normal door, inserts lineage, and inserts the outbox update.
- Compare duplicate candidates against active roadmap items, linked bug records, and open items exposed
  through read-only store readers. Do not score titles or reject at filing time.
- Enqueue a bounded retryable hold or named manual hold when the tracker reports that a merge succeeded
  but the local route cannot commit. Preserve both external links throughout the retry.

**Gates.** Run the focused red command, then `go test ./tools/tillr-bridge/...` and the bridge intake
integration tests. Run `go test ./tools/tillr-item/...` because this slice creates items through its APIs.

**Fences.** Do not edit roadmap Markdown or implement `docs/bugs/` parsing. Those effects stay placeholders
only as a route kind and canonical pointer in the transaction; Slice 4 adds the Git-backed bug write.
Do not teach adapters tracker-specific duplicate semantics beyond invoking their canonical update.

**Commit:** `feat(bridge): persist semantic triage routes`.

**Report:** Include all six route cases, the stale-route result, and whether the transaction stayed atomic
on an injected outbox failure.

## Slice 3: closed-loop outbox transitions and status enforcement

**After Slice 2.** The lifecycle clock now has durable route facts to project.

**Settled.** Do not re-open [Section 5](./ticket-triage-and-whale-duties.md#5-the-bridge-outbox-is-the-lifecycle-clock).
The outbox is the only tracker writer. `resolved` carries a landed commit SHA; no implementation intent
uses `wontfix`; `triaged` carries a concrete route; and retries preserve order and idempotency per link.

**Preconditions.** Run `go test ./tools/tillr-bridge/outbox ./tools/tillr-drain/drain`. Stop if
`external_ticket_outbox`, `enqueueResolvedOnLanded`, or `EnqueueInProgress` are missing or if an outbox
transition is currently written outside `tools/tillr-drain/internal/ticketbridge` and `tools/tillr-item`.

**Tests first.** Add exact contract and integration cases:

```text
tools/tillr-bridge/contract/contract_test.go
- status=wontfix is valid
- status=resolved with commit_sha="" is rejected with missing-commit-sha
- status=resolved with commit_sha="abc123" is valid
- status=triaged with route="" is rejected with missing-route

tools/tillr-bridge/outbox/outbox_test.go
- triaged, in_progress, needs_info, resolved are delivered in order per link
- a retry has the same idempotency key and payload
- a wontfix answer follows a needs_info reply without a resolved event
- a canonical_bug route linked to a bug item does not resolve on a no_change run

tools/tillr-drain/drain/ticketbridge_lifecycle_test.go
- landing inserts resolved and the landed SHA in the same item transaction
- a closed feature inserts wontfix with the recorded reason
- an item transition commits even when delivery is unavailable; only the pending outbox remains
```

Red command:

```bash
go test ./tools/tillr-bridge/contract ./tools/tillr-bridge/outbox ./tools/tillr-drain/drain -run 'Test.*(Outbox|TicketBridge|Canonical)'
```

**Change.**

- Replace the canonical `declined` status with `wontfix` in the adapter contract and migrate the old
  value only at the serialization boundary for installed stores. Keep adapter mapping generic.
- Add `UpdateRequest.Route` and enforce legal payload shape in `contract.ValidateUpdateRequest`.
- Add a route-transition projector in `tools/tillr-bridge/intake/transitions.go` (new). It derives the
  next tracker transition only from a committed route, item state, hold, or landing record.
- Keep enqueueing inside item lifecycle and drain transaction boundaries. Make each idempotency key
  include bridge, link, item, and transition evidence, fixing the existing multi-link collision class.
- Keep `tillr-bridge/outbox.Drainer` the sole delivery shell. Refuse order inversion; dead-letter only
  after the configured bound, and emit the existing outbox-stalled event.
- Update Flapboard's generic status mapping from `declined` to `wontfix`; no direct Flapboard lifecycle
  calls appear in core packages.

**Gates.** Run the focused tests, then `go test ./tools/tillr-bridge/... ./tools/tillr-drain/...`.
Run the adapter conformance fixture suite after changing the wire contract.

**Fences.** No manual linking or harness turn-end hooks. No direct tracker compensation path in drain or
item code. No changes to external tracker-native state names beyond the adapter mapping table.

**Commit:** `fix(bridge): enforce closed-loop ticket transitions`.

**Report:** Include the resolved-without-SHA refusal, the multi-link idempotency result, and the observed
pending-row behavior when the adapter is unavailable.

## Slice 4: lightweight bug records and roadmap sync

**After Slice 2.** Slice 2 supplies a canonical-bug route. This slice supplies its Git-backed record and
store projection. It may land after Slice 3 independently because the schema and outbox do not depend on
its Markdown parser.

**Settled.** Do not re-open [Section 4](./ticket-triage-and-whale-duties.md#4-canonical-bugs-get-lightweight-bug-records-linked-from-the-unified-roadmap).
One canonical `docs/bugs/<slug>.md` record links all duplicate evidence in tool-neutral prose. One concise
roadmap line ranks it alongside features. `tillr-item sync` creates or updates one ordinary build item.

**Preconditions.** Run the existing roadmap sync tests. Stop if `planRoadmapRanks`, `ReadSyncDocuments`, or
`ApplyWithReceipt` no longer exist in their named modules, or if `docs/bugs/` already contains a format
owned by another active design.

**Tests first.** Add a complete fixture with this record and roadmap line:

```markdown
---
title: "Gate loses a diagnostic on retry"
status: accepted
stage: DECIDED
kind: bug
---

# Gate loses a diagnostic on retry

## Summary

A retry discards the first failing diagnostic.

## Evidence

Run the reproduction from the linked request and compare the retained diagnostic.

## Affected scope

`tools/tillr-drain/drain/`.

## Completion criteria

- **c1:** A retry retains the first failure diagnostic.
- **c2:** The final report cites the successful reproduction command.

## Dependencies

None.
```

```markdown
- [Gate loses a diagnostic on retry](../bugs/gate-loses-diagnostic.md): retry retention for gate diagnostics.
```

Pin these cases in `tools/tillr-item/item/sync_bug_test.go`:

```text
- first sync creates one item-bug-gate-loses-diagnostic request item with two criteria
- moving the roadmap line changes the rank through the existing roadmap rank plan
- a second sync with identical bytes writes nothing
- changing only the title or criteria updates the item while preserving the external link lineage
- a missing required heading, external URL, bridge name, or scraper metadata is a sync finding
- removing the roadmap link or retiring the record resolves the item; it is not silently orphaned
```

Red command:

```bash
go test ./tools/tillr-item/item -run 'TestSyncBugRecord'
```

**Change.**

- Add `sync_bug.go` with a pure parser for the six required fields. Require frontmatter `kind: bug`,
  `status: accepted`, and `stage: DECIDED`; do not require a full design or implementation plan.
- Derive `item-bug-<slug>` from the repository path. Read body prose into the request item and synthesize
  criteria from the `Completion criteria` list; no item directive is added to the bug record.
- Extend `roadmapBlocks` and `planRoadmapRanks` to treat a linked `docs/bugs/*.md` document as one entry,
  preserving interleaving with linked design and explicit roadmap blocks.
- Apply created and changed bug items through `ApplyWithReceipt` in the same sync transaction. Record
  `roadmap_file` and `design_doc` as the bug-record path so rank and source remain discoverable.
- Add a sync finding for any tracker-specific identifier or URL in a bug record. Lineage remains in
  SQLite; the Markdown stays portable.
- Retire the roadmap entry and bug record in the normal landing workflow. The sync parser resolves the
  corresponding item when the record disappears after a verified landing.

**Gates.** Run the focused test, then `go test ./tools/tillr-item/...`, and run
`uvx vantage-check docs/bugs/<slug>.md docs/tillr/roadmap.md` in any fixture commit that adds both files.

**Fences.** Do not add a bug-only queue or modify rank outside the shared roadmap plan. Do not parse
tracker comments, external status, or private metadata into Markdown.

**Commit:** `feat(item): sync canonical bug records from roadmap`.

**Report:** Include first-sync, replay, reorder, invalid-field, and retirement results.

## Slice 5: unified non-preemptive whale duty scheduler

**After Slices 1 and 3.** The scheduler can observe durable ticket routes and outbox state, but its pure
planner remains independent of adapters. It may land after Slice 4 because bug records are one input only.

**Settled.** Do not re-open [Section 6](./ticket-triage-and-whale-duties.md#6-one-whale-duty-scheduler-replaces-independent-check-ins).
One scheduler evaluates ticket triage, drain health, watch alerts, and trunk or roll hygiene with distinct
cadences. It returns `observe`, `nudge`, `urgent`, `escalate`, or `complete`. No responder means no alarm.
No notification preempts current whale work or mutates queue state.

**Preconditions.** Run the current audit-loop and watch tests. Stop if `loops.StartCycle`,
`audit_cycles`, `alert_episodes`, the drain background-actor state, or owner attachment status are missing.
The migration must preserve the existing `bug-class-audit` trigger behavior until its replacement passes.

**Tests first.** Add pure planner tests under `tools/tillr-drain/internal/dutysched/`:

```text
TestPlanDutyCadenceAndPressure
- at action age 0, ticket-triage returns observe
- at cadence plus grace, it returns nudge to triage
- at the next pressure step with no new progress, it returns urgent
- at the owner bound, it returns escalate through the existing escalation path
- recorded progress that advances completion resets age; acknowledgement alone does not

TestPlanDutyCoalescesBacklog
- ten tickets with one old actionable ticket return one nudge
- the payload names the oldest subject and count=10, not ten notifications

TestPlanDutyWithoutResponder
- a resolvable duty with no attached responder is observe and unattended
- delivery emits no alert, mail row, or watch notice

TestPlanDutyRestart
- two missed periods reconstruct one current pressure decision, not a catch-up storm
- a loop replay on identical durable facts and time returns byte-identical planner output
```

Add shell integration cases:

```text
- ticket.ingested wakes duty evaluation without waiting for a fixed timer
- drain health at 2 minutes uses the attached whale when ordinary progress is stalled
- watch escalation wakes immediately and suppresses its old periodic pass
- trunk proof or roll work evaluates every 15 minutes only while outstanding
- completing the active whale action before delivery changes no running item or lane
```

Red command:

```bash
go test ./tools/tillr-drain/internal/dutysched ./tools/tillr-drain/drain ./tools/tillr-watch -run 'Test.*Duty'
```

**Change.**

- Extend the loop config schema with `responsibility`, `responder`, `cadence`, `grace`,
  `pressure_steps`, and `completion`. Preserve the existing `trigger` event fields. A missing or
  unresolved responder is valid as `unattended`, but it is never deliverable.
- Add `whale_duties` and `whale_duty_progress` rows to registered item or loop DDL. The tables record
  last progress, last decision, pressure, delivery quiet period, and oldest actionable subject. They do
  not hold item rank or tracker status.
- Add pure `dutysched.Plan` input and output types. Inputs are duty definition, durable facts, injected
  current time, responder attachment, and last progress. The output contains one decision and one
  coalesced payload. It performs no SQL or network I/O.
- Add an effectful scheduler shell that is the only writer for duty state and is also the only delivery
  caller. It reads bridge route counts, drain pass facts, watch alert episodes, heavy proof and roll
  state, and existing loop audit state.
- Replace `internal/auditsched` and the `bug-class-audit` actor with the generalized duty actor in
  `drain/post_landing.go` and `internal/bgactors/state.go`. Preserve bug-class-audit as one duty with
  its existing landing trigger.
- Rework `periodic-checkin.json` and `watch-alert-response.json` as duties, then add ticket-triage,
  drain-health, and trunk-roll duty definitions with the settled default cadences from the design.
- Make `tillr-watch wait` an event source and foreground delivery reader, not a second reminder
  scheduler. Remove the fixed 30-minute re-arm prose from the whale skill and retire the independent
  `timer_rearmed` check from the old periodic loop.
- Package duty JSON and hook updates with the existing pack sync. Update `eventcontract.json` and the
  shipped-rule tests for every new fact consumed by the scheduler.

**Gates.** Run the focused planner and integration tests, then
`go test ./tools/tillr/... ./tools/tillr-drain/... ./tools/tillr-watch/...`. Run the full
`go test ./tools/tillr-bridge/...` to prove bridge wake fact compatibility. Validate every changed loop
JSON through `tillr-audit` config tests and run `uvx vantage-check` on the changed whale playbooks.

**Fences.** Do not add a new top-level queue, a host cron timer, exact-time guarantee, or scheduler-owned
item. Do not preempt, cancel, or rank running work. Do not make `tillr-watch` write item, bridge, or route
state; it remains observational and exposes facts to the scheduler.

**Commit:** `feat(drain): unify whale duty scheduling`.

**Report:** Include the five pure decisions, no-responder delivery count, restart replay equivalence, and a
repository search confirming that the old fixed 30-minute whale timer is gone from active config and
playbook instructions.

## Ships with

- Unit tests: route matching, six-route validation, transition validation, bug-record parsing, pressure
  thresholds, coalescing, responder absence, and restart replay.
- Integration tests: tracker event to concrete route and outbox, linked item landing to `resolved` with
  SHA, roadmap bug to ranked item, and each duty event to one coalesced non-preemptive decision.
- Contract fixtures: version 1 `ExternalTicket` fixtures with trust/origin, update payloads with route and
  terminal evidence, and adapter conformance replay.
- Docs: the design's status remains unbuilt until all slices land; the external bridge design and the
  whale playbooks must stop describing filing-time authorization, `declined`, and a fixed 30-minute timer.
- Config: strict `[[tickets.route]]` in tracked settings, active drain-mode projection, and expanded
  `config/tillr/loops/*.json` duty fields.
- Observable output: route kind and next actor in bridge JSON, outbox status and landed SHA in lineage
  views, bug source path in sync output, and one duty pressure decision with responsibility, responder,
  oldest subject, count, and due age.
- Cheap and implementer-owned: concrete helper factoring, map order, and test fixture location, provided
  each remains within the named slice and one-writer boundaries.
- **Stop and ask:** a new tracker-native trust vocabulary, an externally visible route name, a mode other
  than the existing dispatch modes, or a hard-deadline duty would change behavior outside the design.

## Don't

- Do not route features or questions to build work because a label or kind matched a keyword.
- Do not perform semantic duplicate refusal in the filing-time adapter path.
- Do not store private tracker IDs, URLs, bridge names, or scraper details in `docs/bugs/`.
- Do not give bugs and features separate rank lists.
- Do not write tracker status from a model report, worker result, or notification receipt.
- Do not add a scheduler daemon, system timer, or catch-up queue.
- Do not leave the old 30-minute check-in alongside the unified duty scheduler as a fallback.

## Build order and rollback

1. Slice 1 establishes route vocabulary and evidence before any triage behavior depends on it.
2. Slice 2 establishes durable six-path decisions and serial claims.
3. Slice 3 closes lifecycle projection; it may follow Slice 2 while Slice 4 is independently prepared.
4. Slice 4 adds bug Markdown projection once canonical-bug routes exist.
5. Slice 5 consumes all durable facts and removes the old reminder clocks last, after its replay and no-
   responder tests pass.

Each slice ends green and lands as its own commit. If a later slice is red, revert only that commit; do
not leave the old filing-time route, direct lifecycle write, or fixed timer restored alongside new state
readers.

## Blockers

None in the settled design. [Option A](./ticket-triage-and-whale-duties.md#OQ-TTW1) is ruled. Any new
product or authority question is a stop-and-ask condition, not work to settle in this plan.
