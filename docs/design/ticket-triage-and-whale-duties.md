---
title: "Ticket triage decides what enters the queue, while one whale scheduler owns ongoing duties"
status: draft
stage: DESIGN
updated: 2026-12-20
tags:
  - tillr
  - design
  - tickets
  - triage
  - whale
summary: "Defines ticket-kind intake policy, semantic triage and deduplication, roadmap-backed canonical bug tracking, mechanically driven status sync, and one non-preemptive whale duty scheduler with responsibility-specific cadence and graduated pressure."
next: "Settle OQ-TTW1 (where trust and admission policy lives between Flapboard and tillr, and whether to design for non-Flapboard ticket sources now) before writing the implementation plan."
depends-on:
  - external-ticket-bridge.md
  - tillr-intake-paths.md
  - ../reference/operating-rulings.md
---

# Ticket triage decides what enters the queue, while one whale scheduler owns ongoing duties

**Status:** Revised 2026-12-20 with one open boundary question ([`OQ-TTW1`](#OQ-TTW1)). Core triage, roadmap, outbox, and duty-scheduler rulings are settled; nothing in this document is claimed as built.

> **In short.** Filing a ticket records demand, but does not authorize implementation. A repository's intake policy classifies the ticket, real triage merges and routes it, canonical bugs become ordinary ranked roadmap work, and one non-preemptive duty scheduler applies increasing attention to aging operational responsibilities.

**Why it matters.** A tracker can receive a narrow bug, a product proposal, a question, and an ambiguous symptom in the same inbox. Treating every arrival as build authorization creates unasked features; refusing at filing time with keyword overlap loses real reports; and independent timers make whale operations noisy and easy to forget.

**The shape.** A strict per-repository ticket policy feeds one triage decision; that decision has six concrete terminal paths. Canonical bugs and other admitted work share the roadmap's one ordered list. The bridge outbox is the sole mechanical writer of external status updates. A single duty scheduler reads responsibility records, computes due and pressure from age, and offers work to the named responder without preempting the whale.

**Cost.** Repositories define a small intake policy. The bridge's semantic routing changes from filing-time keyword dispatch to a real triage decision. Roadmap sync must accept canonical bugs in plain Markdown. Watch and audit-loop code must produce duty observations for one scheduler instead of maintaining independent check-in timers.

**Start at [Section 3](#3-one-triage-decision-has-a-concrete-next-step).** The ticket kinds and terminal paths are the governing model; roadmap placement, status sync, and whale pressure follow from it.

**Needs your ruling:** [`OQ-TTW1`](#OQ-TTW1) (where trust and ticket-admission policy lives between Flapboard and `tillr`, and whether non-Flapboard ticket sources need to be modeled now). All other product and authority choices below are settled owner rulings.

**Reads with:** [external ticket bridge](./external-ticket-bridge.md) (adapter and outbox boundary), [intake paths](./tillr-intake-paths.md) (request and idea doors), [operating rulings](../reference/operating-rulings.md) (whale optionality, priority, and no silent waits), [authority, not approval](../reference/authority-not-approval.md) (owner versus whale authority), [whale operating model](../reference/whale-operating-model-and-alert-escalation.md) (existing alert escalation), and [scheduled items](./scheduled-tasks.md) (the non-daemon due-time primitive).

---

## Words this document uses

**Ticket**, **bridge**, **tracker adapter**, **external ticket link**, and **bridge outbox** keep their meanings from the [external ticket bridge](./external-ticket-bridge.md#words-this-document-uses). **Door**, **item**, **request**, and **idea** keep their meanings from [intake paths](./tillr-intake-paths.md#words-this-document-uses). **Whale**, **owner**, **mechanical action**, and **delegated action** keep their meanings from [authority, not approval](../reference/authority-not-approval.md#terms). **Roadmap**, **rank**, and **drain** have the meanings used by the [roadmap](../tillr/roadmap.md) and [operating rulings](../reference/operating-rulings.md).

Four terms are specific to this design:

- **Ticket kind**: the repository-level semantic classification of a ticket as `bug`, `feature`, `question`, or `unclassified`. A tracker's native type, label, and form field are inputs to classification, not proof of it.
- **Canonical bug**: one bug record that represents a real failure, links all duplicate reports, and competes with other admitted work at one roadmap rank.
- **Triage decision**: the recorded pure decision that names one ticket kind, one of the six terminal paths, the rationale, duplicate links, and the next actor. Triage may inspect and frame; it may not mutate the tracker or queue directly.
- **Duty**: one ongoing responsibility with a responder contract, a due rule, an age-based pressure function, and a clear completion predicate. A duty is not an item and does not change queue rank.

## 1. Filing records demand; policy authorizes the next action

A bridge may durably record a newly arrived ticket before anyone decides what to do with it. That record is intake, not implementation authorization. Where trust and admission policy lives (whether Flapboard owns trust and admission before forwarding, passes trust metadata for `tillr` to act on, or `tillr` holds an independent per-repository intake policy in `.tillr.toml`) and whether non-Flapboard ticket sources should be designed for now remain open in [`OQ-TTW1`](#OQ-TTW1). Regardless of which side holds the policy, there is no universal tracker-specific rule in `tillr` core.

The policy must name, at minimum:

| Ticket kind | `tillr` default | Triaged outcome |
| :--- | :--- | :--- |
| **Bug report** | Authorize a fix after real triage and deduplication | Queue a canonical bug when the report is narrow; otherwise create one lightweight investigation idea or frame it for owner judgment |
| **Feature request** | Do not authorize implementation | Frame a lightweight feature proposal and park it awaiting owner judgment. Triage may research and clarify, but may not write a full design document or queue implementation |
| **Question** | Do not convert to work silently | Answer in the tracker and close it, or close it as `wontfix`; if facts are missing, request them through `needs_info` |
| **Unclassified** | No implementation | Run triage, classify it, and use one of the paths above. If classification remains ambiguous, create a lightweight investigation idea |

A consumer repository may choose different routes for the same kinds, including disabling intake for a kind, but the policy must be explicit for every accepted kind. Missing policy is a configuration fault. The bridge must not infer authorization from a title, body keyword overlap, label spelling, or priority.

**Default precedence for `tillr`.** The semantic `kind` supplied by a tracker adapter is an input. The triage seat may correct it after reading the full report and current work. Owner policy outranks the reporter's label, and the recorded triage decision outranks the bridge's provisional classification.

## 2. Semantic deduplication belongs to triage, not filing

Filing-time idempotency and semantic deduplication solve different problems.

- **Idempotency at the bridge boundary remains mechanical:** receiving the same external ticket twice, retrying the same intake transaction, or redelivering the same cursor must not create a second link. The existing exact-link and deterministic intake keys in [Section 4.1](./external-ticket-bridge.md#41-inbound-intake-deduplication-and-door-routing-d-etb3-d-etb4) remain valid for that narrow purpose.
- **Semantic deduplication requires judgment:** two differently worded reports may describe the same failure, while two reports sharing many words may describe different failures. The triage seat compares symptoms, reproductions, affected surfaces, existing roadmap entries, and open items.

When two reports are duplicates, the tracker adapter uses the tracker's merge or duplicate primitive when it offers one. Otherwise, the bridge closes the duplicate through the same update operation and records the canonical ticket or item pointer in the comment. The duplicate is never refused at filing time because a brittle keyword score crossed a threshold.

The pure triage decision names the canonical record. The effectful shell performs the tracker merge and queue or roadmap update. One shell owns each write, and a failed merge does not silently leave two canonical tickets. It records a retryable bridge failure or a named manual hold, while both external links remain visible.

## 3. One triage decision has a concrete next step

A ticket leaves real triage only through one of these six paths:

| Path | Next concrete state | Allowed implementation effect |
| :--- | :--- | :--- |
| **Duplicate** | External ticket merged or closed as duplicate and linked to its canonical report | None; the canonical record alone owns the work |
| **Canonical bug** | One roadmap-backed bug item at a priority position shared with all roadmap work | Build the fix when the bug is narrow and criteria are checkable |
| **Lightweight investigation idea** | One idea item with bounded read-only research or framing criteria | Gather evidence and recommend a route; no feature or refactor is implemented by the investigation itself |
| **Owner judgment** | One feature proposal visibly parked for the owner, with a concise problem, evidence, options, and recommendation | None until the owner admits a design or build item |
| **Needs information** | Ticket is `needs_info`, naming the missing fact and the requester who can supply it | None while the wait is active |
| **Closed** | Tracker is `wontfix` with the reason, or `resolved` with a landed commit SHA after admitted work lands | Answering a question and closing it is bookkeeping, not a queued implementation |

There is no seventh path called `triaged`. `triaged` acknowledges that triage completed and a linked route exists; it is not an orphan state in which a report may wait indefinitely without a next actor or action. A successful triage transaction must therefore write the route and enqueue its matching external status update together.

### 3.1 Narrow bugs become buildable requests

A narrow bug has all four properties: a reproducible or specifically observed failure, a bounded affected surface, an expected versus actual result, and checkable acceptance criteria. Real triage records those facts, deduplicates them, and routes the bug through the canonical roadmap. Narrow bugs are already authorized for `tillr` under the default policy, so after that route is admitted the normal request/build path may implement them without another owner approval.

Priority remains separate from authorization. A bug's severity and the roadmap's ordering basis determine where it ranks; ticket arrival does not jump it above explicitly higher-priority work unless the standing consumer-ticket priority rule applies.

### 3.2 Ambiguous or multi-symptom bugs become investigations

A report that names several unrelated symptoms, lacks a reproducible boundary, or could describe several causes does not become several guesswork build requests. Triage creates one lightweight investigation idea. Its output is a bounded finding, a duplicate match, a narrow bug request, a feature proposal, or a reason to close the report. The investigation must not quietly implement a speculative fix or expand into a full design document.

### 3.3 Features wait for the owner

A feature request is not a bug with softer wording. Triage may verify existing behavior, gather relevant repository context, and frame the proposal in a short owner-visible record. It may not author a full design document, choose a product direction, or queue build work. The proposal waits with the owner as the mover.

If the owner admits the feature, normal idea/design planning begins from the preserved framing. If the owner declines it, the tracker closes as `wontfix` with the reason. If the owner asks for a design, that is a new authorized design step, not implicit authority granted by filing.

### 3.4 Questions close; they do not become hidden work

A question is answered or closed in the tracker. Triage may file an investigation only when answering requires bounded repository research. That investigation is linked to the question, and its result returns as an answer; it is not a route to implement a feature the question happened to suggest.

## 4. Canonical bugs get lightweight bug records linked from the unified roadmap

`docs/tillr/roadmap.md` remains the single priority-ordered source of admitted bugs and features in `tillr`, so bugs and features compete in the same top-to-bottom ordering rather than splitting into two separate queues. To keep detailed bug descriptions from overwhelming the roadmap, each canonical bug gets its own lightweight **bug record** in the repository (`docs/bugs/<slug>.md`), and `docs/tillr/roadmap.md` carries only one concise, rankable entry linking to that file, using the exact same pattern roadmap features use when linking to a design document, without requiring a full design doc for a bug.

The external tracker remains the reporting and conversation surface. The bridge store keeps lineage from each external report to the canonical work. Git keeps both the canonical bug record and its priority rank on the roadmap. `tillr-item sync` reads the roadmap and linked bug record and creates or updates the corresponding item, so the operator can compare and reorder bugs and features in one place without operating a second queue.

A **bug record** (`docs/bugs/<slug>.md`) carries concise, tool-neutral prose:

1. a concise title and summary of the defect;
2. observed and expected behavior, reproduction steps, or a pointer to evidence already preserved in the linked request;
3. affected components or scope and any merged duplicate evidence (in tool-neutral terms);
4. checkable completion criteria; and
5. dependencies or the explicit absence of prerequisites.

Its companion line on `docs/tillr/roadmap.md` holds only the title, one-line summary, priority position, and relative link to `docs/bugs/<slug>.md`. When the fix lands, the roadmap entry closes and the bug record is retired cleanly alongside the fix.

Neither the bug record nor the roadmap entry embeds an external tracker identifier, private tracker URL, bridge name, or scraper metadata. That lineage remains in `external_ticket_links` and in read-only views. Removing or renaming a tracker therefore cannot corrupt the repository's source of truth.

**One writer per source.** A triage-capable workflow or operator command owns the roadmap edit and the associated item transaction. A lane worker does not edit the live roadmap and the store independently, and `tillr-bridge` does not parse or write roadmap text inside the adapter boundary. The write path uses the normal gated Git workflow; `tillr-item sync` applies the landed Markdown to the store idempotently.

This design supersedes the filing-time bug and feature signal table in `D-ETB4` for authorization. The bridge may still ingest every ticket through the generic adapter and may still use a request or idea door after a triage decision, but kind labels alone no longer select a build route.

## 5. The bridge outbox is the lifecycle clock

External status is a projection of durable `tillr` state. It is never a memory of what an agent said it did. The bridge outbox remains the only component that writes `triaged`, `in_progress`, `needs_info`, or `resolved` updates to a tracker.

The required transitions are:

| Durable fact | Outbox transition | Required payload |
| :--- | :--- | :--- |
| Triage wrote a concrete route | `triaged` | Route kind and canonical item or tracker pointer |
| Authorized item dispatched, when configured | `in_progress` | Linked item pointer only; no comment spam |
| Work is waiting for a specific external answer | `needs_info` | The concrete question and the named mover |
| A queued fix landed | `resolved` | The landed commit SHA and concise outcome |
| No implementation is intended | `wontfix` | The recorded reason, including duplicate linkage or question answer |

A `resolved` status without a commit SHA is invalid for this closed loop. If a question is answered, a report is invalid, or a feature is declined, that is `wontfix`, not a misleading implementation resolution. A feature parked for owner judgment remains visibly linked at `triaged`; the route record, not agent memory, names the owner wait.

The outbox and item or route transition commit atomically. Delivery is idempotent and ordered per external ticket exactly as `D-ETB5` specifies. If delivery fails, the record stays pending or dead with a visible bridge fault; no second agent writes the tracker to compensate. A successful retry produces the same transition with the same idempotency key.

## 6. One whale duty scheduler replaces independent check-ins

The repository has one coherent **whale duty scheduler**. It replaces recurring 30-minute check-in timers and ad-hoc watchdogs with responsibility records. A fixed timer is not removed by forgetting it; the scheduler, watch rules, and audit-loop triggers converge on the same due and pressure calculation.

A duty record has these required fields:

| Field | Meaning |
| :--- | :--- |
| `responsibility` | Stable identifier, such as ticket triage, drain health, watch response, or trunk and roll hygiene |
| `responder` | A concrete endpoint that can act: a named triage lease, an attached whale session, a drain repair path, or a machine-local owner channel |
| `cadence` | The normal due interval or event trigger, with units |
| `grace` | Time after a fact first becomes actionable before a nudge |
| `pressure_steps` | Ordered age thresholds and the stronger delivery level at each step |
| `completion` | A deterministic predicate over recorded facts |
| `last_progress` | The latest fact that reset or acknowledged this responsibility |

**No responder means no alarm.** The scheduler refuses a duty without a resolvable responder contract. It may keep the responsibility visible and record that it is unattended, but it must not emit a notification with nowhere to go. A temporary loss of responder attachment is itself a scheduler fact, not permission to page arbitrary sessions.

### 6.1 Cadence belongs to the responsibility

The scheduler starts with these `tillr` duties. Triggers based on recorded events take priority over a periodic fallback; the fallback exists to notice lost events and long silence, not to impose regular noise.

| Responsibility | Trigger and cadence | Concrete responder | Completion predicate |
| :--- | :--- | :--- | :--- |
| Ticket triage and deduplication | Wake on each newly durable ticket; evaluate every 5 minutes while any ticket lacks a concrete triage route | `triage` seat lease, with the attached whale as recovery responder | No untriaged ticket remains and every duplicate or unresolved link has a recorded disposition |
| Drain health and lane starvation | Wake on loop, backend, hold, or capacity events; evaluate every 2 minutes while a loop is expected to run | Attached whale session, with automatic drain repair before wake where that path exists | Loop progress is healthy, ready work is moving, and any idle capacity has an explained reason |
| Watch alerts | Immediate wake on a watch escalation or re-wake event; no periodic duplicate pass | The alert's declared responder or `operator-session` for meta-alarms | The alert episode has a recorded disposition and the underlying condition clears or its linked item is still progressing |
| Trunk proof and roll hygiene | Wake on landing, proof verdict, proof stall, trunk advance, or roll mismatch; evaluate every 15 minutes only while proof or roll work is outstanding | Trunk fixer or attached whale through the existing escalation ladder | The relevant trunk tip is proved, the rolled binary matches current policy, or a named repair owns the gap |

These values are defaults, not promises about exact start time. Like [scheduled items](./scheduled-tasks.md), a scheduler may calculate that work is due; it does not guarantee a session or machine is present at that instant.

### 6.2 Pressure rises with age; the current whale task does not get preempted

Pressure is a non-blocking delivery property. It changes how a duty is presented, grouped, repeated, and escalated. It never cancels a run, takes a lane, marks another item blocked, or interrupts a whale tool call. The whale may finish its current bounded action and then handle the highest-pressure duty.

Each pressure function has four levels:

1. **Observe**: the duty is available in the next unified briefing and no wake is sent.
2. **Nudge**: after one cadence plus grace, offer one coalesced reminder to the concrete responder.
3. **Urgent**: after two pressure steps or repeated non-progress, request immediate attention and include the missing next action plus evidence.
4. **Escalate**: after the responsibility's owner or meta-alarm bound, use the existing authority and alert escalation path. This does not create a new owner channel and does not bypass owner-only rules.

Progress resets pressure only when a new recorded fact advances the completion predicate. Acknowledging a reminder without changing the responsibility's fact state may suppress duplicate delivery for a bounded quiet period, but it cannot close the duty or reset age forever.

For a backlog, pressure uses the oldest actionable fact and the count together. One old untriaged ticket is not hidden by a stream of newer tickets, and one noisy subject cannot create an infinite stream of alarms. The scheduler coalesces same-responsibility nudges while preserving the oldest subject and a count in the payload.

### 6.3 One writer and a pure decision

The duty scheduler has one state writer. `tillr-watch`, `tillr-bridge`, the drain, and proof or roll components emit or expose recorded facts. They do not maintain their own whale reminder clocks.

For each evaluation pass, a pure planner takes the duty definition, current facts, current time, responder availability, and last progress record. It returns one decision: `observe`, `nudge`, `urgent`, `escalate`, or `complete`. The effectful shell records that decision and delivers the notification through the named responder contract. That separation makes age and pressure replayable without network calls.

A notification is not a work transition. The scheduler never edits an item, roadmap, bridge status, or alert condition as proof of delivery. Only the responder's recorded action can advance the completion predicate.

## 7. Failure, restart, and concurrency behavior

| Case | Behavior |
| :--- | :--- |
| Same ticket is delivered twice | The bridge's exact-link and intake idempotency return the existing record; no semantic re-triage or duplicate queue item is created |
| Two triage runs compare the same report | Triage claims are serialized per external ticket, and only the first complete route transaction wins; a stale second result is refused against the recorded route version |
| Tracker merge succeeds but local route write fails | The local transaction remains retriable, the tracker update is idempotent, and no queue item is created without a durable route |
| Local route commits but tracker update fails | The external link remains pending in the outbox; the item or proposal continues according to local authority, and no agent writes a compensating status by memory |
| Request lacks needed information | The route is `needs_info`; a non-self reply resumes the linked item and clears that wait through the bridge, not a duplicate filing |
| Feature stays owner-waiting | It remains a parked proposal and participates only in the duty count for owner waits; pressure never turns it into build work |
| Whale is busy on another task | The scheduler records higher pressure and waits for the next safe boundary; it does not preempt the current action |
| No responder is attached | No alarm is emitted; the unattended fact and relevant durable queue remain visible for the next concrete responder |
| Scheduler restarts | Duty state is reconstructed from durable facts and last progress. Missed periods produce one age-based current pressure level, not a catch-up storm |

## 8. What done looks like

The design is built when an operator can verify these outcomes without reading implementation code:

1. One repository policy visibly maps every accepted ticket kind to an authorized route, and a missing kind mapping fails configuration validation.
2. Repeating the same tracker event creates no second link or item. Two genuinely duplicate reports are merged or closed by real triage, even when their wording differs.
3. A narrow bug from a tracker becomes one canonical roadmap entry and one sync-created item at the roadmap's chosen rank.
4. An ambiguous bug produces a bounded investigation, not an unasked fix. A feature produces an owner-waiting proposal, not implementation or a full unsolicited design document.
5. A question is answered or closed. None of these paths leaves a bare `triaged` ticket with no route or named next actor.
6. `in_progress`, `needs_info`, and `resolved` updates are reproducible from the outbox. Every `resolved` payload contains the landed commit SHA.
7. Bugs and features are ranked in the same ordered roadmap list, and moving an entry changes work priority through `tillr-item sync`.
8. One scheduler reports ticket triage, drain health, watch alerts, and trunk or roll hygiene with distinct cadences and one pressure ladder. No fixed 30-minute wake remains alongside it.
9. A duty without a responder is refused or explicitly visible as unattended; it never emits an alarm to an unspecified receiver.
10. Aging tickets or faults increase pressure in the unified briefing while active whale work continues unblocked.

## 9. Alternatives rejected

- **Filing-time keyword or label deduplication.** Rejected because lexical overlap cannot distinguish the same failure from similar language, and refusal at intake can permanently lose a unique report.
- **Routing every inbound bug and feature directly to `request` or `idea`.** Rejected because a tracker kind does not grant implementation authority, and the practice bypasses owner judgment on features.
- **A separate priority-ordered bug queue or tracker-native issue queue.** Rejected because it creates two competing priority lists and makes bugs impossible to rank against admitted features and design work. By contrast, per-bug detail files (`docs/bugs/<slug>.md`) linked from concise entries on `docs/tillr/roadmap.md` keep one unified priority order while preventing bug details from bloating the roadmap.
- **One fixed 30-minute whale timer for every responsibility.** Rejected because a drain fault, ticket backlog, watch alert, and old trunk proof age at different rates and need different responders.
- **Several independent watchdog timers.** Rejected because reminder clocks drift, duplicate each other, and leave no single place to explain why the whale was interrupted.
- **Hard-blocking the whale on urgent duty.** Rejected by the non-preemption ruling. Pressure can demand earlier attention, but it must not corrupt the action already in progress or make the scheduler a second queue admission system.

## Open questions

### <a id="OQ-TTW1"></a>[`OQ-TTW1`](#OQ-TTW1): Where should ticket trust and admission policy live between Flapboard and `tillr`, and should we design for non-Flapboard ticket sources now?

**Leaning:** Split the boundary cleanly: let Flapboard own cross-workspace trust and admission (and forward structured trust metadata), while `tillr` owns only local execution routing for whatever admitted tickets arrive, deferring non-Flapboard tracker adapters until a second concrete source exists.

Flapboard already carries cross-workspace trust and admission concepts, whereas `tillr` needs to stay usable without Flapboard (though non-Flapboard ticket sources are not yet concrete). Before finalizing how `.tillr.toml` declares intake policy, we need to settle two coupled choices (after discussing the trust model with Flapboard):

- **Option A (Split boundary: Flapboard owns trust/admission, `tillr` owns execution routing):** Flapboard enforces sender trust and admission before or as tickets cross the bridge, passing trust metadata as an input; `tillr` maps admitted tickets by kind to local execution routes (`bug` -> triage/roadmap, `feature` -> owner-waiting proposal, `question` -> answer/close) without duplicating Flapboard's trust engine. Non-Flapboard sources (for example GitHub Issues or manual `tillr-item request`) stay out of scope until a real second source is adopted.
- **Option B (Flapboard-only admission):** Flapboard owns both trust and kind-based admission decisions completely; `tillr` executes whatever Flapboard marks as admitted work and carries no intake policy of its own. Simpler with Flapboard, but leaves `tillr` without an intake policy layer if used standalone.
- **Option C (`tillr`-owned standalone policy):** `.tillr.toml` owns the full kind and admission policy independently of any tracker, treating Flapboard as just one adapter supplying untrusted raw events alongside future trackers (GitHub Issues, Linear, CLI requests). Keeps `tillr` completely self-contained, but risks duplicating Flapboard's trust model unless trust fields are explicitly bridged.

## Decision Ledger

Every row is a settled owner ruling unless noted as a designer decision. Designer decisions are mechanical consequences of those rulings and remain overturnable by the owner.

| ID | Decision | Source |
| :--- | :--- | :--- |
| `R-TTW1` | Filing does not authorize implementation; explicit policy by ticket kind controls the next action. `tillr` authorizes narrow bugs only after triage and deduplication; features wait for owner judgment; questions close or receive an answer. | Owner ruling captured in this task, 2026-12-19 |
| `R-TTW2` | Ambiguous or multi-symptom bugs route to lightweight investigation or framing, not speculative implementation. | Owner ruling captured in this task, 2026-12-19 |
| `R-TTW3` | Semantic deduplication occurs during real triage, using tracker merge or duplicate primitives when available. Filing-time keyword overlap is forbidden as a semantic refusal. | Owner ruling captured in this task, 2026-12-19 |
| `R-TTW4` | Every ticket leaving triage takes one concrete path. A bare `triaged` state without a next route is forbidden. | Owner ruling captured in this task, 2026-12-19 |
| `R-TTW5` | Bridge outbox transitions, not agent memory, drive external lifecycle statuses. `resolved` carries a landed commit SHA. | Owner ruling captured in this task, 2026-12-19 |
| `R-TTW6` | Canonical bugs each get a lightweight, tool-neutral bug record (`docs/bugs/<slug>.md`) in Git and are linked as concise entries on the same `docs/tillr/roadmap.md` priority list as features, keeping one rankable list without bloating the roadmap; the external tracker is not a dumping ground. | Owner ruling captured in this task, 2026-12-19 |
| `R-TTW7` | One whale duty scheduler replaces separate watchers and fixed 30-minute check-ins. Duties have their own cadence and concrete responder and apply graduated, non-blocking pressure. | Owner ruling captured in this task, 2026-12-19 |
| `D-TTW1` | Triage decisions are pure records; tracker, roadmap, item, and outbox changes are owned by named effectful shells and committed with the route. | Designer decision from the one-writer principle |
| `D-TTW2` | Exact bridge idempotency remains at filing time, but semantic deduplication is a triage action. | Designer decision from `R-TTW3` |
| `D-TTW3` | A tracker question closes as `wontfix` after an answer, while landed admitted work closes as `resolved` with a commit SHA. | Designer decision preserving truthful terminal statuses |
| `D-TTW4` | The scheduler uses `observe`, `nudge`, `urgent`, and `escalate` as age-derived, non-preemptive pressure levels. | Designer decision from `R-TTW7` and the no-hard-block rule |
| `D-TTW5` | A duty with no resolvable responder is recorded as unattended but emits no alarm. | Designer decision from the standing no-responder rule |
