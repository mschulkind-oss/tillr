---
title: "The drain closes every fault and sends work to a seat that can finish it"
status: draft
stage: DESIGN
updated: 2026-12-30
next: "Answer OQ-CL1 to unblock Task c3 dispatch or split, then return to DECIDED."
summary: "Check recovery across machines, bound task escalation, and measure both in an isolated rollout."
design-audit:
  content-sha256: "5ea5aac06b75a59a1a660a839ccd9f66ae96f696cc3a221decf3789ecedfad0d"
  open-oqs:
    - OQ-CL1
---

# The drain closes every fault and sends work to a seat that can finish it

**Status:** 2026-12-30. Reopened to `DESIGN` for [`OQ-CL1`](#OQ-CL1) (Task c3 dispatch/split disposition); the target architecture is unbuilt as a whole.

> **In short.** The [drain](../roadmap.md) should prove what happens after it hands off a fault and change course when a task exceeds its seat. Repeating the same brief or asking an operator to clear a hold does neither.

**Reads with:** [Implementation plan](closed-loop-drain-and-seat-contracts-plan.md) (build order and source seams), [statemap liveness](statemap-liveness.md) (local progress rules), and [escalation ladder](escalation-ladder.md) (existing owner authority and question delivery).

---

## Two failures show why local success is insufficient

- A fixture-cost reduction request took 32 attempts across three generations (Case 1, `item-request-7d9c204113`). Two amendments and owner ruling `R-DFD1` made the whole-suite CPU target a separate measurement, yet the raw request brought that objection back in attempts `a29` and `a32`. The designer clarified it in `a30`, but settlement refused the handoff as `missing-output`. Attempt `a31` failed in the Pi runner before a model started. At event `1233704` the breaker reused an older mechanic diagnosis; the earlier retry had no bound authorization. Run reports recorded $26.54 of known spend, with three runs unpriced; the store recorded $0 for the item.
- A generated tooling repair had permission to edit source and its packaged mirror (Case 2, `defect-5dd0e9bf9846`; parent `run-item-request-489657808e-a9-n1`, events `673872`–`673876`). The criterion required a source command to complete, which is weaker than passing the candidate-wide format check. The offer recorded `format=fail` and `pack-sync=fail` (`674296`). Settlement recorded a fence refusal without out-of-scope writes (`674332`). The parent stayed behind a repair that had no executable next move. This is a failed check and a failed handoff, not a write outside the fence.

## Every fault has a checked exit

### The graph proves the handoff, not just a local arrow

A **statemap** is a specification of states, events and allowed transitions. A **composed statemap** is a graph of separately owned state machines with checked links between them. A **recovery episode** is the durable identity of one failed operation: item, generation (the retry lifetime), and refused run or decision; for heavy proof, the tested trunk tip, check, and proof episode. A **child slot** *(coined here)* binds one such episode to one specific child and its result; it is neither an item state nor a queue-order hint.

For strict routers, every reachable active state needs a production automatic path to completed work, a durable failed operation, an idle boundary with no outstanding obligation, or a verified owner wait. A **strict router** is a statemap whose automatic edges and durable effects are both checked. Read-only projections, shutdown, manual commands (including `operator: clear_fault`), and annotations on manual actors cannot seed automatic progress. `human_wait` qualifies only as the recorded, published `needs-owner` state. A cycle requires a checked finite bound with an executable exhaustion edge, or the existing structured proof of monotonic progress. Restart, polling, manual clear, and re-creation of an episode cannot reset its bound. This proves the structure of recovery; uptime, guard behavior, and scheduling require runtime tests.

A `spawns` edge names a machine, entry state, and child slot. It creates or adopts the child, then commits its identity together with the parent handoff. Only committed ingress can enter the matching `awaits` state. Failed admission is a separate checked outcome: record the reason, take a cause-specific automatic exit, or exhaust a durable, finite reconciliation allowance into that exit. A self-loop on refusal cannot discharge the obligation, even when admission success has a winning path. A rolled-back transaction never creates an active await; a retry after restart reconciles the same admission identity.

Use declared machine names, not filenames. Check the full child terminal set, the shared observation outcomes, the matching slot and ingress, and a real automatic local edge for every outcome. Reject duplicate machine names, orphan declarations, unresolved references, conflicting slots, and cyclic spawn dependencies. Runtime also rejects self-links or adoption that makes a child depend on its parent. The composed proof requires **all** outcomes of admission and await to have winning successors, including failure and exhaustion. Ordinary automatic edges still use the local progress rules. A handoff carrying outstanding work is not an idle boundary.

#### Composed `.sm` grammar, slot rules, bounds, and strict enrollment

*Designer's specification (open to owner overturn).* To keep `tools/statemap` standalone, line-oriented, zero-dependency, and additive over existing `.sm` specs (`SM001`–`SM013`), composition and strict enrollment use the following concrete DSL and rule contract:

- **Strict enrollment (separate from legacy `--liveness`).** A router opts into strict checking via a bare `strict` line inside its `machine <name>` body (`Machine.Strict`, mutually exclusive with `storage:`) and/or `"strict": true` on its `SpecConfig` entry in `.statemap.json`. Effective strictness in repository mode is `m.Strict || sc.Strict`. Non-strict machines with no composition directives keep legacy `SM001`–`SM013` behavior unchanged until enrolled. Strict routers must declare at least one `actor` stanza; any machine declaring `slot`, `spawns`, or `awaits` also runs composition checks (`SM014`–`SM017`).
- **Child slot declaration (top-level stanza).** `slot <name> machine=<child_machine> entry=<child_state> [outcomes=<o1,o2,...>] [deadline=<duration>]` declares a machine-scoped child slot (`SlotDecl`). `<name>` is an identifier unique within the declaring machine; `<child_machine>` is a declared `Machine.Name` in the canonical graph; `<child_state>` is a declared non-terminal state in `<child_machine>`. `outcomes=` lists comma-separated non-terminal observation outcome tokens (`[A-Za-z_][A-Za-z0-9_-]*`, no duplicates); `deadline=` is a positive Go duration and implicitly includes `timed-out`. A slot's required outcome set is the union of all `terminal` states of `<child_machine>` reachable from `<child_state>`, `slot.Outcomes`, and `timed-out` when `deadline=` is set.
- **Awaiting state and committed ingress matching.** An awaiting state declares `awaits=<slot_name>` on its `state` stanza (`State.Awaits`) and cannot be `initial`, `terminal`, `role=idle`, or `role=projection`. Every incoming edge into that state from another state (`From != To`) must be an `automatic`, `admission committed` transition carrying `spawns <child_machine> entry=<child_state> slot=<slot_name>`. Every outgoing outcome edge from that state carries `awaits <slot_name> outcome=<o1[,o2,...]>`, where each outcome belongs to the slot's required outcome set.
- **Slot uniqueness and compatibility.** Global slot identity is `(Machine.Name, slot.Name)` (separate parent machines may reuse local slot names). Within one machine, each `slot <name>` is declared once and bound to exactly one `awaits=<name>` state. Multiple `spawns` transitions in the same parent machine (for example, several fault states sharing one repair wait) are **compatible** when every `spawns` referencing `slot=<name>` names the exact same `machine=<child_machine>` and `entry=<child_state>` as `slot <name>` and enters that slot's single `awaits=<name>` state. Any duplicate `slot <name>`, second `awaits=<name>` state, `(machine, entry)` disagreement, `spawns` into a non-matching state, non-`spawns` ingress into an `awaits` state, same-`(from, event)` spawn of two different slots, or `awaits` transition naming another slot is rejected as a **slot conflict** (`SM014`).
- **Orphan declarations and unresolved references (`SM014`).** Reject any declared `slot` with no committed `spawns` edge or no `awaits=<slot>` state, any `awaits=<slot>` state with no incoming committed `spawns` edge, any reference to an undeclared slot, machine, state, or outcome, any duplicate `Machine.Name` across canonical sources, and any `.statemap.json` `specs[]` entry pointing to a missing or excluded path. Single-file `statemap check <spec>` runs local checks and reports `SM014` pointing the caller to repository mode (`statemap verify` / `statemap-repo-check`) when cross-machine `slot`/`spawns` references are present.
- **Acyclic spawn dependencies (`SM015`).** The directed machine graph `parent -> child` induced by `slot`/`spawns` declarations must have no self-loops or cycles.
- **All-outcome winning proof (`SM016`).** Evaluated in reverse topological order of the spawn DAG. Strict winning goals are `(terminal && !held)`, `role=idle` (with no `awaits`), and `role=owner-decision` (`human_wait owner=owner`, whose production publication, queue, and delivery bindings are verified separately). Manual, shutdown, and observation edges never contribute to winning paths. For strict or spawning admission events, legacy `SM011` and `SM012` relax both the forced `admission failed` self-loop (`tr.From != tr.To`) and the single-failed-branch count check (`failed > 1`, plus `admissionPaired` requiring `failed == 1` and `tr.To == from`): an admission event requires `committed == 1` and `failed >= 1` automatic transitions (still rejecting `committed > 1`, `failed == 0`, non-automatic admissions, and unmarked `others > 0` transitions on `(from, event)`), where each `admission failed` may exit directly to a cause-specific automatic state (multiple guarded exits allowed) or be a self-loop **only** with a finite `scope=episode` bound whose escalation exits the cycle; full winning-path verification for both committed ingress and every failed branch (including verified `owner-decision` exits) is enforced by `SM016`–`SM017`. An admission event wins only if `admission committed` enters a winning state **and** at least one automatic `admission failed` exists **and** every automatic `admission failed` branch wins. An `awaits=<slot>` state wins only if every required outcome has at least one automatic `awaits <slot> outcome=...` edge **and** every automatic branch for every outcome wins.
- **Finite non-resetting bounds and deadline-reset loops (`SM017`).** `bounded <Counter> max=<N> escalate=<state> [escalate_effect=<Effect>] [scope=episode]` adds optional `scope=episode` (`BoundedSpec.Scope`) to denote a durable episode-scoped bound that restart, polling, manual clear, and re-entry do not reset. In the active subgraph (excluding strict goal states) over automatic transitions, `wait` timeout edges, and `bounded` escalation edges, every cycle must be broken by either (a) a `bounded ... scope=episode` edge (`Counter` a declared integer input, `max > 0`) whose `escalate` target cannot reach that cycle in the active subgraph and has a winning automatic path, or (b) a structured monotonic witness (`<Field> > prev` or `<Field> != prev`) **only when** the cycle contains no `spawns` edge, no `awaits` state, no `wait` timeout edge, and no `timed-out` outcome edge. Any active cycle through a `spawns` edge, `awaits` state, `wait` timeout, or `timed-out` outcome without an escaping `scope=episode` bound is rejected as a deadline-reset loop.

```text
machine repair_parent
  package repairparent
  strict

actor drain    trigger=automatic
actor operator trigger=manual

slot fixer machine=repair_child entry=queued outcomes=faulted,timed-out deadline=24h

state fault_held initial held role=fault
state awaiting_fixer role=operational awaits=fixer
state verifying role=operational
state failed_settled terminal
state cleared terminal

event admit_fixer
  input { RetryCount int }

event observe_fixer
  input { Outcome string }

event verify_fix
  input {}

from fault_held on admit_fixer -> awaiting_fixer
  guard     AdmitCommitted
  actor     drain
  admission committed
  spawns    repair_child entry=queued slot=fixer

from fault_held on admit_fixer -> fault_held
  guard     AdmitTransientRefusal
  actor     drain
  admission failed
  bounded   RetryCount max=2 escalate=failed_settled scope=episode

from fault_held on admit_fixer -> failed_settled
  guard     AdmitPolicyRefused
  actor     drain
  admission failed

from awaiting_fixer on observe_fixer -> verifying
  guard     ChildLanded
  actor     drain
  awaits    fixer outcome=landed

from awaiting_fixer on observe_fixer -> failed_settled
  guard     ChildUnprovedOrFailed
  actor     drain
  awaits    fixer outcome=closed,faulted,timed-out

from verifying on verify_fix -> cleared
  actor     drain
```

| Observed in the committed child lifetime | Parent reaction |
| :--- | :--- |
| `landed`, with matching receipt | Verify the original requirement before resuming; a heavy proof needs a canonical reproof on the applicable tip. |
| `closed` or `resolved-elsewhere` | Treat repair as unproved unless matching independent evidence satisfies the original requirement. |
| `faulted` or `blocked` | Settle the failed obligation even if the item row still says `in-queue`; a live fault, owner hold, or blocked prerequisite is enough. |
| `unscheduled` or `missing` | Settle unavailable on a durable policy refusal or missing/mismatched identity. Ordinary eligible lane contention is not a refusal. |
| `timed-out` | Settle at the parent's absolute deadline (24 hours from committed admission for fixer waits). Expiry does not kill the child. |

The observer uses a committed snapshot: identity, terminal receipt, live fault, block, policy refusal, then deadline. A matching receipt committed before the deadline wins on a late scan; a late landing does not reverse a settled wait. Match receipts by committed sequence from admission through that child lifetime, not by the admission generation alone: ordinary child updates can advance it. Ignore receipts before adoption or after reopening. A new trunk tip supersedes the old heavy episode. **Heavy proof** is the full verification of a trunk revision. It uses one obligation per check, releases both proof locks before waiting, and re-proves only after all required repairs return usable evidence. No claims or locks survive a wait.

### The writer decides once; observers cannot invent an outcome

The pure side classifies typed facts, evaluates eligibility and chooses the next modeled transition. The effectful side admits children, updates backend health, settles operations, publishes questions, delivers notices, and writes usage. Give each durable fact one writer at its existing transaction boundary. The parent writer commits the episode, slot, child ID and admission sequence, child lifetime and deadline with the handoff. One drain reconciler reads those facts at startup and on each pass; it settles through that writer by comparing the active episode and unconsumed slot in the transaction. Duplicate scans and stale results are no-ops. Item, receipt, and check writers remain authoritative for their own facts. Planner, watcher, and status views read the recorded outcome, not a parallel classification from labels.

A fault describes a failed operation; a refusal explains why a proposed action could not proceed. Both records require a cause and evidence tied to the same episode. A scope escape requires concrete paths outside the effective write fence (the allowed write paths); a check failure carries the exact check result and provenance. A formatting refusal cannot become `boundary-scope-escape` through `RefusalFence`. Preserve legacy display labels, map old active records only where the evidence supports the type, reconcile missing links as failed admission, and isolate unknown records as contract faults with a mechanic alert. Never clear or retry from an old label alone.

| Cause | Bounded recovery and fallback |
| :--- | :--- |
| Scope escape | Preserve the candidate; recheck the fence after a legal split or authorized amendment. If none is possible, record failure or publish a specific owner decision. |
| Command fault | Run one non-mutating preflight of command identity, working directory, policy and environment requirements, without replaying the command or exposing secrets. Admit one diagnosed environment repair if justified; require a passing probe before resume. |
| Settlement or candidate fault | Reconcile the existing run, candidate and receipt before any re-execution. If receipt is missing, attempt one idempotent settlement. Use reason-specific regating (running the gate again), clean restaging, or a diagnosed repair only on the evidence that permits it. |
| Interrupted run, triage or breaker | Preserve partial work; reconcile once or admit one diagnosed repair. Validate the current run, episode and retry authorization before advancing generation. Absence of diagnosis or permission is typed exhaustion, with evidence and a mechanic alert, not a generic breaker fixer. |
| Heavy proof fault | Use tip-scoped repair and reproof. Failed, missing, or unproved evidence leaves proof non-green and settles the failed check obligation. |

Count the named recovery action before effects. Allow one admitted child per slot and no repair-of-repair recursion under the same root episode. A failed operation records cause, consumed obligation, failed requirement, and the evidence that would allow re-entry, in one transaction. The unchanged input cannot redispatch. Surface the result in `why` and waiting views with a deduplicated alert to the **mechanic**, the operator responsible for tooling recovery. A new matching receipt, amended fence, or passing preflight may change eligibility. Closing the operation does not close the user item and does not authorize more spend.

### A generated repair inherits eligibility and the exact check contract

A fixer is structurally attached and inherits its parent's priority, rank, and milestone/cutoff eligibility. The **cutoff** is the policy that parks work beyond the selected milestone. A child cannot be filed as ordinary work at the tail. Attachment does not mint retry authority or bypass credentials: cutoff admission applies the real generated-intake and recognized-repair-kind rules. If the repair qualifies, credential it through that path. Otherwise record the real policy refusal and settle the parent without waiting for the timer. A mechanic retry refusal with no bound authorization stays refused in both branches.

File only with a cause-specific title, evidence, and verifiable completion criterion. For a gate repair, the executable criterion is the same check contract settlement enforces: exact check ID, base and candidate identities and findings, required passing result, and all coupled writable paths (such as source and the `pack-sync` mirror). Compare base and candidate to identify inherited debt versus a new regression; missing base proof remains unknown. Inherited debt is not attributed to the candidate, but attribution does not waive required proof. An exit code from a weaker command cannot satisfy the criterion. A source-only repair with a failing mirror must fail as a check failure; it must also give the parent a next move.

### The offline atlas renders the graph that the checker uses

Repository check and HTML export share a canonical input set: first-party machine sources under `tools/`, subject to configured source exclusions. To keep `tools/statemap` generic across repositories *(designer's decision, open to owner overturn)*, `.statemap.json` adds an optional `"roots"` prefix list alongside `"exclude"`, defaulting to the repository root when omitted; this repository configures `"roots": ["tools"]` and `"exclude": ["yolo-packs/"]`. Tracked distribution mirrors are checked separately for pack drift, never loaded as second declarations. Establish a green source and pack baseline before enforcing composition; fix or rebaseline upstream export drift separately. Keep local single-file checks and existing Markdown, JSON, and Go output compatible. Unresolved composition in a single file points the caller to repository mode.

Native `statemap export --html` produces one deterministic file with searchable per-machine diagrams and a linked composition diagram. Show state paths and outcomes inside the diagrams; every diagram opens in a fullscreen modal with wheel zoom and drag pan. Navigation, filtering and trace selection work offline. Compare bytes without writing in `--check` mode; reject invalid input without replacing output, and treat all input text as data.

An optional read-only overlay shows snapshot counts and sparse observed state paths, not inferred transition history. Bind version, capture time and machine/state identities to a digest of the canonical graph; reject mismatched or malformed snapshots, duplicates, unknown fields and non-increasing event sequences. Absent counts are unavailable, not zero. Keep snapshot production outside the generic exporter: one Tillr read transaction, default item definition, existing mapped events, up to 20 most recently updated items and 50 newest mapped observations per trace, and full-snapshot counts. Reject inputs over 8 MiB. No sensitive event payloads, prompts, commands or environment data are exported.

## A seat gets work that fits its contract

A **seat contract** *(coined here)* describes the work a workflow role can reliably take: input context, task bounds, tool and write access, required deliverables and proof, and what to do if the task does not fit. It is not a model name. The designer sizes tasks for the target seat; admission checks the contract before dispatch. Backend policy can change the model without changing the authority granted to the seat.

| Seat | Task it can take | Output |
| :--- | :--- | :--- |
| `build` | One bounded change with known scope, steps and proof. | One candidate with the named evidence, or a specific obstacle. |
| `tricky` | One bounded change that needs harder reasoning, integration, or diagnosis within the same authority. | The same quality bar as `build`; no license to widen scope or invent a ruling. |
| `spike` | One uncertain fact or measurement with a bounded method and stop condition. | A structured research brief or reproducible measurements, limits and source evidence. |
| `design` | Decompose a task, resolve a specification conflict, or identify a decision that only the owner can make. | Slices with seat contracts, a bounded spike request, or a published question on the forced rung. |
| `review` | Independently judge a candidate against the effective spec and evidence, with read-only access. | Verdict and actionable findings; no candidate edits. |

A **spike** is a first-class child item that answers a question, not an unbounded design turn or a production build. A read-only spike can inspect many files and return a short research brief. A write/run spike can build a profiling tool or prototype and collect measurements inside its own declared boundary; its changes do not land as the parent's implementation. The **Context DAG** (directed acyclic graph) is the dependency graph of versioned context and artifacts passed between items. It records the question, provenance, and compressed spike result, wakes the designer on a matching result, and lets downstream build slices reuse it by reference. A missing, refused, expired or failed spike wakes the designer with that outcome instead of leaving an empty wait or dispatching an unchanged brief. Only a matching result for the active question can discharge the obligation.

The **cold predictability test** *(coined here)* asks whether a classifier can decide ahead of time, from only a versioned seat contract and the task description and context, whether the task fits `build`, needs `tricky`, or must be split or spiked. It sees no historical outcomes, costs, or agent identities. Compare its prediction with observed convergence and independent review under the same contract; use disagreements to revise sizing guidance, not to silently loosen acceptance criteria.

## The ladder changes the work before it spends again

A same-task episode gets up to two `build` tries, then one `tricky` try, then one forced `design` move. A task already sized for `tricky` may enter there without spending two cheap tries. Only attributable, nonconvergent work consumes a try; a successful gate ends the ladder. A real product or priority question can go directly to the owner. There is no routing through the [whale](../glossary.md) (the coordinating session supervising the drain) to decide routine next steps.

On that forced move the designer must `split`, spawn a `spike`, or `escalate-to-owner`. A split creates independently checkable children; a spike resolves a named unknown and returns facts for forming bounded work. Following a spike, the designer may use the result to finish the forced move, not take another unrestricted design turn. A viable new slice gets its own budget only for changed scope, context, or proof requirements recorded in its contract; neither reformatted briefs nor new generations reset the original ledger. Returning the unsliced task is refused. If the forced move cannot produce viable work, or the resulting work still cannot converge within its budget, settle the exhausted ladder and publish the owner's actual options. Measure the time from first attributable failure to a changed plan or an owner question; aim for 1–2 hours under pilot conditions, not the 4.5 days of Case 1. This target is not a shorter worker timeout or the deadline for a linked fixer.

### Only three conditions pull the cord

An **Andon cord** is a signal that a structural failure needs attention and lower-priority intake must slow until it is resolved. It is not a label for every owner wait. Classify at the writer, before dispatch or status projection. Count only currently admitted pilot items toward the broken-item stop cap; faulting updates the item's admitted state cleanly, while older parked backlog faults stay visible separately and do not trip the pilot cord.

| Bucket | Condition | Effect |
| :--- | :--- | :--- |
| A: infrastructure or tooling | Provider timeout or quota closure, runner/resume crash, validator or schema failure, or SQLite lock. | Route provider failures through the existing backend-health ingress and tooling failures to the tooling recovery path. No item try, no cord, and no generic item fixer. Do not dispatch dependent work to the unhealthy backend; resume on health proof or use an eligible healthy backend. |
| B: normal owner question | The designer needs an ordinary product, scope, or priority ruling (`OBSTACLE: owner-decision`). | Publish ranked `needs-owner`; keep unrelated dispatch moving. |
| C: cord pull | The ladder is exhausted, self-healing failed or stalled, or the unresolved broken-item count among admitted pilot items reaches the hard work-in-progress cap (initial threshold: 3 distinct items). | Publish ranked `needs-owner` with line-stop pressure. Pause new lower-priority dispatch; let in-flight lanes finish and admit repairs for the affected item. |

A Bucket A incident only becomes a Bucket C event if the recovery itself fails or stalls or another listed trigger is met. Count each unresolved broken item once, not every failed attempt, diagnostic, or normal owner wait. If several cords are active, dispatch must satisfy every active hold; show the threshold, affected items, rank and reason. Derive the pressure from committed evidence and retain it until the defect is proved fixed, split into admissible work, or explicitly closed; mere acknowledgment or disappearance from an alert list does not release it. The underlying failed operation can settle while pressure remains. Where owner action is required, ask for an actionable disposition (such as authorize a split, restore repair capacity, or close), never for a diagnosis or `clear_fault`.

### An owner wait requires publication and delivery

Publish via the existing owner-question flow. The record names the blocked operation, episode, evidence, concrete choices and required owner action. The owner wait counts as an automatic exit only once its committed question resolves in the ranked waiting queue under an existing allowed reason and evidence pairing. For an active item or its dependents stalled on the owner, commit a notification obligation and deliver an immediate alert through the existing owner channel; nonblocking questions stay batched. Queue visibility alone does not prove notification. Deduplicate delivery and replay its obligation after restart. Compare the answer to the same episode before it advances work. How often the system consults the owner versus making a bounded default call is a **configurable consultation policy** *(coined here)* shaped by owner taste and project risk, rather than one hardcoded threshold across all repositories.

If the publication guard fails, the question is missing, or a required delivery cannot be made, reconcile once through the production path. On failure record a typed failed operation, preserve any published question, alert the mechanic and keep the original dispatch protection; the failed handoff does not qualify as proof of an owner wait. A fault description or watch alert alone cannot make a question answerable. Check the production publisher, durable handoff, independent queue reader and notification consumer, and replay actual delivery for blocking questions.

#### Durable recovery episode and owner-notification contract

*Designer's specification (open to owner overturn).* To give the drain writer, `tillr-watch` foreground delivery (whose module depends only on `tools/tillr`, not `tools/tillr-drain`), and `tillr-view`/`why` read-only projections one additive, zero-coupling SQLite and event contract without changing existing hold reasons or owner authority:

- **Recovery episode storage (`RecoveryEpisodeDDL`, owner `"drain-recovery-episodes"`).** Registered in `tools/tillr-drain/schema/ddl/ddl.go` and `schema/schema.go:init` via `store.RegisterDDL`, table `recovery_episodes` holds: `episode_id TEXT PRIMARY KEY` (deterministic for `(item_id, generation, refused_run_id_or_reason, slot)` so restart reconciles the same identity), `root_id`, `item_id`, `generation`, `refused_run_id`, `slot` (generic `TEXT` so C3 settlement repairs, C6 per-check heavy obligations, and S2 spikes share one schema), `cause`, `state` (`'admitting' | 'awaiting' | 'settled' | 'failed'`), `child_id`, `admission_seq` (committed `events.seq` at handoff), `child_lifetime_gen`, `child_reopen_seq`, `deadline_at` (Unix ms; `admitted_at + 24h` for fixer waits), `action_count` (incremented before effects), `outcome`, `failed_requirement`, `reentry_evidence`, `owner_question_ref`, `owner_conflict_id`, `consumed_at` (Unix ms, `0` while unconsumed), `created_at`, `updated_at`. A partial unique index `recovery_episodes_active_slot ON recovery_episodes(root_id, slot) WHERE state IN ('admitting','awaiting') AND consumed_at = 0` structurally enforces at most one active child per slot.
- **Owner notification obligations (`OwnerNotificationDDL`, owner `"drain-owner-notifications"`).** Table `owner_notification_obligations` holds: `episode_id TEXT PRIMARY KEY`, `item_id`, `conflict_id`, `question_ref`, `blocking INTEGER CHECK (blocking IN (0, 1))`, `state` (`'pending' | 'delivered' | 'failed' | 'batched' | 'cancelled'`), `recipient` (`''` matches any attached foreground owner receiver; a non-empty handle matches that owner), `event_seq`, `attempts`, `reconcile_retries`, `last_error`, `created_at`, `delivered_at`, `updated_at`. Blocking publication (`blocking = 1`, `state = 'pending'`) commits in the same `WriteTx` as `item.RecordConflict` (`Status = "question", WaitingOn = "owner"`) and appends `drain.owner-notification-pending` (`event_seq` recorded on the row). Nonblocking publication (`blocking = 0`, `state = 'batched'`) writes no pending notification event and emits no immediate alert.
- **Registered audit events (`event.Register(..., drainmodel.Utility)`).** `drain.recovery-episode` (admission, settlement, and typed failure), `drain.owner-notification-pending` (blocking notification wake/change signal), and `drain.owner-notification-failed` (post-retry publication or delivery failure). Deduplicated mechanic alerts reuse `invariants.AlertKind` (`"drain.invariant-alert"`, `ObjectType: "invariant"`, keyed by `"recovery-episode:" + episode_id` or `"owner-delivery:" + episode_id`).
- **Attachment validation and pilot slot admission.** Admission rejects self-links (`child_id == item_id` or `child_id == root_id`), child-to-parent/root dependency cycles across `item_edges`, and recursive repairs under the same `root_id`. Child creation, fault/hold/edge writes, `action_count`, and the `'awaiting'` `recovery_episodes` row commit inside the existing `SAVEPOINT item_fault_admit`; any refusal or rollback leaves zero active `'awaiting'` rows. Strict pilot attachment (`tools/tillr-drain/internal/planner/dispatch_pilot.go:pilotDispatchAdmitted`) extends its BFS to active `recovery_episodes` (`state = 'awaiting' AND consumed_at = 0`, guarded by `sqlite_master` existence check) while still requiring real cutoff/generated-repair credentials (`cutoffadmission.ValidRepairKind` or milestone membership).
- **Pure 6-level observation precedence and compare-and-write consumption.** `classifyRecoveryEpisode` evaluates one committed snapshot with zero I/O in order: (1) **identity** (`missing` or `contract-fault` on missing/replaced child, self-link, or cycle); (2) **receipt** (`landings` row for `child_id` with `result = 'landed'`, `landings.event_seq >= admission_seq`, before any post-adoption child reopen, joined to `events` on `events.seq = landings.event_seq` so its recorded commit time `events.ts` (Unix ms; `landings` stores `event_seq`, not a timestamp column) satisfies `events.ts <= deadline_at`, wins as `landed` even on a late scan; `closed` / `resolved-elsewhere` or terminal without matching receipt settles as `closed`); (3) **fault** (live `ReadItemFaults` entry on `child_id` settles `faulted` even when `items.state = 'in-queue'`); (4) **block** (active non-item-fault hold, owner question/conflict, `items.state = 'blocked'`, or `blocked_by` edge on a faulted/blocked/unproved blocker settles `blocked`); (5) **refusal** (durable policy/cutoff refusal settles `policy-refused`, whereas ordinary eligible lane contention such as `ready_step_holds` remains awaiting); (6) **deadline** (`now >= deadline_at` settles `timed-out` without killing or closing the child). Settlement commits via `UPDATE recovery_episodes SET ... WHERE episode_id = ? AND state = 'awaiting' AND consumed_at = 0` (`RowsAffected == 1`); duplicate scans, later child reopens, and late landings are strict no-ops. Pre-C3 linked faults with valid children are preserved; missing links reconcile as `admission-failed`; unknown reasons/kinds isolate as `contract-fault` with a mechanic alert.
- **Cross-module foreground delivery and same-episode answer binding.** `tools/tillr-watch/wait.go` reads `owner_notification_obligations` directly via SQL (checking `sqlite_master` first so older stores stay compatible), adds `"drain.owner-notification-pending"` to `isRelevantEventKind`, renders `[owner-question ...]` entries for `blocking = 1 AND state = 'pending' AND (recipient = '' OR recipient = owner)`, emits `watch.delivery.result` telemetry only after `buf.WriteTo(out)` succeeds, and only then updates `state = 'delivered', attempts = attempts + 1, delivered_at = now` plus `e.Shown`. Transport wake (`tools/tillr-watch/wake.go`) remains hint-only and never marks delivered. On publication refusal or failed delivery, drain reconciles at most once (`reconcile_retries < 1`), then records `owner-publication-failed` or `owner-delivery-failed` with one deduplicated `invariants.AlertKind` alert while preserving any already-published `item.Conflict` and active dispatch hold. `drain/owner_answer.go:settleOwnerAnswers` checks `owner_conflict_id` and `owner_question_ref` against the active unconsumed episode before marking `state = 'settled', outcome = 'owner-answered'`. `tools/tillr-view` and `drain/why.go` project these committed rows read-only without inferring outcomes from labels.

### The next brief and the store retain the evidence

Lead with the amended spec, applicable rulings, proof and next action. Keep superseded request text as provenance, clearly separated from instructions. Invite `LEFT-UNDONE` only with identifiers that the current item can actually submit; a request without filer criteria must have a legal way to report unfinished work. Validate criterion IDs and structured output inside the tool before the session exits so the agent can correct it. Preserve candidates, designer prose and structured answers across parse failures; repair and reconcile the handoff without burning an item try or losing the answer to `missing-output`. Only a validated, committed answer wakes its next actor.

Match mechanic findings and retry authorization to the current episode and evidence. A historical diagnosis can be context, never a current refusal or authorization. Record actual tokens and priced spend in `run.usage` once per attributable run, including failed or abandoned runs where data exists; missing usage stays unknown and visible rather than zero. Status shows the item title, rank, age, attempts, spend or missing usage, and next action so a high-priority stalled item is visible outside the generic fault count.

## Replays test the contract before the backlog is admitted

Run repeatable A/B comparisons (paired control and treatment on the same case inputs) for spikes on/off, designer tool limits on/off, and the seat ladder versus the existing retry policy. Pin case inputs, base, policy and model versions, resource limits and evaluation rubric. Declare treatment differences and sample/repetition rules before running. Record all cases, including invalid outputs, timeouts, missing usage and nonconvergence. Compare tokens and cost, first-pass build rate, attempts and elapsed time to convergence, and independent quality judgments about scope, evidence and retained behavior. Collect **post-experiment agent surveys** after outcome recording: what was useful, awkward, or missing in the contract and tools? Keep survey judgments distinct from measured outcomes and blind quality reviewers to the experimental arm where possible. Apply the cold test before any replay outcomes are available.

Include **human-in-the-loop escalation calibration** *(coined here)* directly in the benchmark suite: surface candidate owner questions and cord pulls produced by these processes to the owner as a human reviewer and record, for each surfaced item, whether the owner should actually have been asked, whether the system should have proceeded with a bounded default, or whether it should have asked earlier. Use those labeled human judgments as a first-class evaluation criterion to dial in the configurable consultation policy across owner tastes and project types.

Clone Case 1 at the proposed `tricky` transition, the forced design split, and the spike decision with the corresponding candidate, base, amendments, and allowed context. Freeze the checkpoint inputs; reset stores and worktrees between arms. Observe what actually happens at each branch, including the resulting child work, without treating a historical outcome as the result of a new run. Separately replay refusal and authorization failures with deterministic inputs, not a live model. Use Case 2 to check the route from inherited format debt through the partial repair and parent outcome.

Use an isolated top milestone for the pilot. Admit only explicitly named machinery, benchmark and replay items and their eligible attached work. Park the existing backlog without rewriting its rank or cutoff history. Ordinary express and generated intake bypasses cannot leak unrelated work into the pilot. Keep the admission boundary fixed during each comparison. Prove exclusion and reversal before a live pilot; once the verified build and explicit pilot admission list are rolled out, enable that verified list and begin live dispatch immediately. On rollback, stop new pilot admissions, preserve evidence and in-flight work, and restore the previous dispatch scope only through explicit activation. Broader intake is a later decision based on the evidence.

## Acceptance requires a red control, a durable replay and a visible result

- The checker rejects a manual-only exit, a successful spawn with an indefinitely refusing admission branch, a missing child outcome, and a deadline reset loop. The same checker and HTML input reject duplicate canonical declarations; pack drift remains checked independently.
- Removing a production progress consumer, question publisher, queue reader or immediate notifier breaks enrollment. The blocking-question replay proves actual delivery and same-episode consumption; the nonblocking replay emits no immediate alert. Failed publication and failed delivery settle without silently dropping the question or releasing dispatch.
- Under the Milestone 2 cutoff, replay missing mechanic authorization with both a diagnosed, qualifying repair and a nonqualifying admission. Only the former dispatches as generated repair; neither authorizes the refused retry. Restart cannot strand the parent if the child faults, closes, disappears, or was never admitted.
- Replay four provider timeouts through backend health ingress. Health and eligibility change; item breaker budget does not, and no generic fixer appears. Replay the Case 1 schema, resume, stale-triage and handoff failures without budget loss or proof loss. Usage reflects real spend and distinguishes missing data.
- Replay Case 2's offered landing from a dirty base through the actual check. The partial repair fails as typed check evidence, not scope escape; the parent settles immediately and after restart. A matching passing result clears only the requirement it proves.
- A deterministic ladder replay proves the rung limits and rejects resending the unsliced brief. Only Bucket C pauses new lower-priority work; in-flight lanes and the necessary repairs still run. Verify cap counting and condition-based release. Verify both spike modes return reusable context and wake the designer on success or failure.
- In an offline browser, open each diagram and the composition diagram, trace states in the diagram, zoom with the wheel and pan by dragging. Confirm that search, filtering and sparse observations still work without a server.
- Stage enforcement: check structure and generated drift in the fast gate; check production bindings in the heavy gate. Enroll hold lifecycle, run recovery and heavy proof once their exits and replay witnesses are green; migrate the remaining routers one at a time, then reject newly discovered unenrolled routers. Keep storage graph writer parity; a permitted storage edge is not a guarantee of live scheduling.
- Publish the paired benchmark results, per-case evidence, post-experiment agent surveys, and human-in-the-loop escalation calibration judgments (including false-positive asks, missed asks, failures, and incomplete runs). Demonstrate that an unrelated express item and an unrelated generated repair stay parked while eligible pilot children can run.

**Alternatives rejected.** A global state machine would duplicate store facts. Generic fixer filing or operator clears hide a missing next move. Increasing the retry ceiling keeps spending against the same task. A live database-backed atlas ties a portable exporter to Tillr and risks exposing records by default.

**Out of scope.** This does not finish the historical fixture-cost item, grant new owner authority, invent new owner hold reasons, change lane timeouts, automatically close user items, or release the existing backlog. Sizing and tool-limit experiments are not permission to switch production models or tool policies globally.

## Decision Ledger

Tier 1 prevents the failure structurally. Tier 2 detects it with a check or makes it visible where it occurs. The table records the settled target as of 2026-12-30; dashes mean the complete target has not been demonstrated.

| ID | Settled design | Where enforced | Built |
| :--- | :--- | :--- | :--- |
| 1 | Tier 1: automatic exit or verified owner wait; no manual clear as proof. | [Graph](#the-graph-proves-the-handoff-not-just-a-local-arrow) | — |
| 2 | Tier 1: check committed spawn, failed admission and all child outcomes. | [Graph](#the-graph-proves-the-handoff-not-just-a-local-arrow) | — |
| 3 | Tier 1: attach fixer and inherit priority, rank and cutoff eligibility. | [Repair](#a-generated-repair-inherits-eligibility-and-the-exact-check-contract) | — |
| 4 | Tier 1: provider failure routes to backend health, outside item budget. | [Buckets](#only-three-conditions-pull-the-cord) | — |
| 5 | Tier 2: native offline diagrams with state paths and fullscreen pan/zoom. | [Atlas](#the-offline-atlas-renders-the-graph-that-the-checker-uses) | — |
| 6 | Tier 1: validate handoff in-tool; harness and schema faults don't consume tries. | [Brief](#the-next-brief-and-the-store-retain-the-evidence) | — |
| 7 | Tier 1: preserve designer answer until committed and consumed. | [Brief](#the-next-brief-and-the-store-retain-the-evidence) | — |
| 8 | Tier 1: escalate after at most two nonconvergent builds. | [Ladder](#the-ladder-changes-the-work-before-it-spends-again) | — |
| 9 | Tier 1: bind mechanic findings and retry authorization to current evidence. | [Brief](#the-next-brief-and-the-store-retain-the-evidence) | — |
| 10 | Tier 1: size by seat contract; Tier 2: test fit cold. | [Seats](#a-seat-gets-work-that-fits-its-contract) | — |
| 11 | Tier 1: first-class research and measurement children with reusable context. | [Seats](#a-seat-gets-work-that-fits-its-contract) | — |
| 12 | Tier 2: paired benchmarks, surveys and Case 1 escalation replay. | [Replays](#replays-test-the-contract-before-the-backlog-is-admitted) | — |
| 13 | Tier 1: deterministic bounded ladder, forced design move, direct owner escalation. | [Ladder](#the-ladder-changes-the-work-before-it-spends-again) | — |
| 14 | Tier 1: only Bucket C restricts lower-priority dispatch. | [Buckets](#only-three-conditions-pull-the-cord) | — |
| 15 | Tier 1: isolated top milestone; existing backlog stays parked. | [Replays](#replays-test-the-contract-before-the-backlog-is-admitted) | — |
| 16 | Tier 1: generated repair binds exact check, provenance and coupled paths. | [Repair](#a-generated-repair-inherits-eligibility-and-the-exact-check-contract) | — |
| 17 | Tier 1: typed refusal and fault evidence at the authoritative writer. | [Writer](#the-writer-decides-once-observers-cannot-invent-an-outcome) | — |
| 18 | Tier 1: count only admitted pilot items toward the Bucket C broken-item cap; faulting updates admitted state cleanly while parked backlog faults stay visible separately. | [Buckets](#only-three-conditions-pull-the-cord) | — |
| 19 | Tier 1: enable the verified pilot admission list and start live dispatch at rollout. | [Replays](#replays-test-the-contract-before-the-backlog-is-admitted) | — |
| 20 | Tier 2: make owner-consultation appetite configurable per owner/project and calibrate it in benchmarks with human reviewer judgments on surfaced asks. | [Replays](#replays-test-the-contract-before-the-backlog-is-admitted) | — |
| 21 | Tier 1 (designer's decision, open to owner overturn): settle additive `.sm` composition grammar (`strict`, `slot`, `awaits=`, `spawns`, `awaits ... outcome=`, `bounded ... scope=episode`), slot uniqueness/compatibility, `SM014`–`SM017`, and `.statemap.json` `roots`/`strict` config. | [Composed `.sm` grammar](#composed-sm-grammar-slot-rules-bounds-and-strict-enrollment) | — |
| 22 | Tier 1 (designer's decision, open to owner overturn): settle additive `recovery_episodes` and `owner_notification_obligations` schemas, event kinds, 6-level observation precedence, pilot child-slot attachment, cross-module `tillr-watch` foreground delivery, and `tillr-view`/`why` read-only projections. | [Episode & notification contract](#durable-recovery-episode-and-owner-notification-contract) | — |

## Open Questions

1. <a id="OQ-CL1"></a>💬 **[`OQ-CL1`](#OQ-CL1)** — How should Task c3 (`item-closed-loop-c3`) be unblocked: keep it as one `tricky`-seat slice by fixing live store/planner dispatch, or split it into four `build`-sized slices?

   `Task c3` in [the companion plan](closed-loop-drain-and-seat-contracts-plan.md#task-c3-settle-one-durable-fault-and-prove-owner-delivery) already specifies `- **Seat:** tricky` and four ordered implementation steps spanning `tools/tillr-drain`, `tools/tillr-watch`, and `tools/tillr-view`. However, repeated dispatches (including after planner conflict-return rebinding updates) have still routed `item-closed-loop-c3` to the `build` seat (`pi-build`), which stops after Step 1 with a seat obstacle. Two non-design causes remain outside the design seat's fence: SQLite `items.seat` (read directly by `tools/tillr-drain/internal/planner/plan.go:itemSelect`) may still hold `build` (for example via `items.seat_override` or a frozen criterion in `tools/tillr-item/item/companion_sync.go`), `workflow_selections` may retain a stale selection, or live backend policy may map `seats.tricky` to `pi-build`; and `tools/tillr-drain/internal/planner/plan.go:planItems` still has un-rebound retention branches (`verifyBuildReturn`, `verifyNoVerdictReturn`, `pieceScopeReturn`, `readOnlyBoundaryReturn`, `runhistory.RefusalNoOp`, `gateBuildReturn`) and a final `rebindWorkThenJudgeSeat` pass that is a no-op on `single-worker`. Adding sibling tasks to the companion plan alone would be parked by strict pilot admission (`tools/tillr-drain/internal/planner/dispatch_pilot.go:pilotDispatchAdmitted`), which admits only explicit pilot roots, persisted `item_splits` descendants, and credentialed generated repairs.

   - **Option A — Keep Task c3 as one `tricky`-seat slice and unblock live dispatch:** Inspect and, if needed, update SQLite `items.seat` (and `workflow_selections` / live `seats.tricky` policy) for `item-closed-loop-c3`, route the remaining retained-workflow fallback branches in `tools/tillr-drain/internal/planner/plan.go` through `rebindRetainedWorkSeat` (including `single-worker` seat rebinding), roll `tillr-drain`, and run `item-closed-loop-c3` on `tricky` (`work-then-judge@v1`).
   - **Option B — File a persisted `item_splits` split on `item-closed-loop-c3`:** Use `item.FileSplit` (`tillr-drain split`) to divide `item-closed-loop-c3` into four `build`-sized parts matching Steps 1–4 (Step 1: DDL and pilot child-slot attachment; Step 2: atomic admission, pure observer, and idempotent reconciler; Step 3: owner publication, `tillr-watch` foreground delivery, and same-episode answer consumption; Step 4: `tillr-view`/`why` projections and docs). Persisted `item_splits` parts inherit strict pilot admission automatically without widening the pilot root list.
   - **Option C — Split Task c3 in the companion plan and explicitly widen pilot admission:** Replace Task c3's single build slice with four companion-plan tasks and add their IDs to the explicit pilot `--only` admission list.

   <!-- vantage: question id=OQ-CL1 leaning="Option A: keep one tricky-seat slice once live store seat and planner retention paths dispatch tricky" -->

   _Leaning:_ Option A: keep one `tricky`-seat slice once live store `items.seat` and planner retention paths dispatch `tricky`.

   **Answer:**
   > _(empty — fill in when decided)_
