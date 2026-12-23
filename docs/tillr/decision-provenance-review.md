---
title: "Who made the decisions recorded in the tillr designs, and which of them the owner should now rule on"
status: in-review
stage: DESIGN
tags: [tillr, review, provenance, decisions, design]
summary: "The owner's rulings on decisions that agents made in the tillr designs without the owner's words, the one question of that kind still open, and the rule for how such decisions are recorded from here on (OQ-PR21 and OQ-PR22)."
next: "The owner answers OQ-PR10, the one remaining question. OQ-PR19 was settled on 2026-12-19: a repeat-retry circuit breaker goes to the whale, not the owner. The ledger tracks the still-unbuilt consequences of settled rulings OQ-PR9, OQ-PR15, OQ-PR16, OQ-PR18, and OQ-PR19."
depends-on:
  - ../design/tillr-queue-mirrors-designs.md
---

# Who made the decisions recorded in the tillr designs, and which of them the owner should now rule on

**Status:** Awaiting the owner's ruling on one open question, [OQ-PR10](#OQ-PR10).
Twenty-one owner rulings are settled in [the ledger](#decision-ledger), whose Built column says
what each ruling still owes. The [Section 6](#6-how-this-stops-happening) provenance check
(`D-PR3`) runs in [`tools/gate/provenance.sh`](../../tools/gate/provenance.sh) and
[`tools/gate/provenance.awk`](../../tools/gate/provenance.awk) (`fb8301ab`, `91d695b5`, migrated
from [`tools/gate/provenance.go`](../../tools/gate/provenance.go) in `6564b02d`, which remains
intact as the `repo-gate provenance` Go subcommand), and `[prose] rewrite = true` is removed from
`.tillr.toml` ([OQ-PR14](#OQ-PR14), `b21feee7`). Several later settled rulings still have
explicit work owed.

> **In short.** A review of 380 recorded decisions in the tillr designs found 303 that carry
> no words of the owner's, 64 of them of high significance. This page puts the ones that
> matter in front of the owner as questions, records the rulings, and states the rule that stops
> an agent's answer from being recorded as the owner's.

**Why it matters.** A decision that changes the owner's documents, repository, spend, models
or what the owner sees is the owner's to make. Several were made by agents and built on.

**The shape.** [One open question](#2-questions-for-the-owner), then the
[settled repeat-stall ruling](#OQ-PR19) and [the rule from here on](#6-how-this-stops-happening).

**Cost.** Reading time. An answer that keeps today's behavior costs nothing more; one that
changes it becomes work.

**Start at:** [OQ-PR10](#OQ-PR10).

**Needs your ruling:** [OQ-PR10](#OQ-PR10) (plus the designer's decisions `D-PR1` to
`D-PR6` in [the ledger](#decision-ledger), which the owner may overturn). [OQ-PR6](#OQ-PR6),
[OQ-PR7](#OQ-PR7), and [OQ-PR9](#OQ-PR9) were settled on 2026-12-07; [OQ-PR11](#OQ-PR11),
[OQ-PR15](#OQ-PR15), [OQ-PR16](#OQ-PR16), and [OQ-PR18](#OQ-PR18) on 2026-12-09; and
[OQ-PR19](#OQ-PR19) on 2026-12-19.

**Reads with:** [the queue mirrors the roadmap's designs](../design/tillr-queue-mirrors-designs.md),
whose [OQ-QM1](../design/tillr-queue-mirrors-designs.md#OQ-QM1) settles the hidden item
comment in design documents; this page does not ask that again.

---

## 1. What the review found

An audit of 380 ledger rows across the tillr designs classed 70 as the owner's, 7 as delegated
by the owner for that row, 293 as an agent's and 10 as naming nobody; 64 of the last two groups
are of high significance. The classing rests on each row's own text: a row is the owner's only
when it says the owner ruled, and "an agent's" means no words of the owner's are recorded, not
that the owner would decide otherwise. The counts are one reading and are not kept current; each
design's own ledger says who made each of its decisions.

The pattern behind the counts: where the owner delegated a method ("apply a principle I have
already recorded"), the principle applied was often the designer's own earlier leaning, a design
another agent wrote, or the fact that the code already did it.

### 1.4. Words used here

- **Loop:** tillr's long-running program that picks the next piece of work, runs an agent on
  it, checks the result and lands one commit on the trunk. **Item:** one piece of work in its
  queue.
- **Seat:** a named role that tillr's settings map to a backend and a model. **Design seat:**
  the seat that writes designs and answers blocked runs.
- **Ledger row:** one line of a design's Decision Ledger.
- **Gate:** the checks a change must pass. **Lander:** the one program that puts a commit on
  the trunk. **Store:** tillr's private database under `.tillr/`, never committed.
- **Pack:** the bundle that installs tillr and its documents into a workspace.
- **Vantage:** the document viewer in which the owner reads designs and answers questions.
- **Observatory:** tillr's web page.

## 2. Questions for the owner

Each question states one situation: what you do, what tillr does today, and the choice that
leaves. Under [OQ-PR22](#OQ-PR22), a question that a dated quotation of yours answers is closed
on that quote, and any other stays open. The open question is listed first; the settled
second-stall question remains as the provenance record that releases its dependent work.

**Asked elsewhere, so not asked here:** the hidden item comment in documents
([OQ-QM1](../design/tillr-queue-mirrors-designs.md#OQ-QM1)), and the pack's second copy of
every tillr program ([OQ-SH2](../design/tillr-selfhosted-build.md#OQ-SH2)).

1. 💬 **OQ-PR10: Should there be a way to queue work that has no document?**

   You think of a small chore and want it in the queue without writing a design. Tracked queue
   files enter only by being written in a document (`tillr item seed` refuses and points at
   `tillr item sync`, while one-off items enter the store via `tillr item request`). You never
   ruled on a tracked document-free list.

   - **A - Documents only.** There is one place to look for where work came from. A chore
     needs at least a line in a document.
   - **B - A tracked list file.** A chore is one line and one command. Work then has two
     sources to keep in step.

   <!-- vantage: question id=OQ-PR10 leaning="A: your goal that state lives in documents and your words of 2026-11-18 on syncing the roadmap both point this way." -->

   _Leaning:_ A: your goal that state lives in documents and your words of 2026-11-18 on syncing the roadmap both point this way.

   **Answer:**

   > _(empty - fill in when decided)_

2. <a id="OQ-PR19"></a>**OQ-PR19: A second check stall goes to the whale, not the owner. (settled 2026-12-19)**

   The owner had ruled that a time budget is a target and only a stall ends a check. The
   earlier loop behavior ran the check once more and handed a second stall to the owner. The
   owner's later circuit-breaker ruling settles the missing policy: the repeat-stall boundary
   may trigger an intervention, but that intervention must resolve the operational fault
   without waiting for the owner.

   **Owner ruling (2026-12-19):**

   > "Not sure what decisions you're asking me before, but in general, yes, circuit breakers
   > for unmitigated spend are a great thing, but it doesn't have to go back to me, the
   > owner, to figure out how to proceed. Like, it should be obvious. Either the judge is
   > being crazy and we need to overrule something, we need to land. And manually, we need to
   > retry, or we need to split and retry. One of those is gonna get through it, and I want
   > you to do that without waiting for me. I never add anything useful to these situations."

   This rejects Option B's owner handoff. It refines Option A: diagnosis and repair are bounded
   by the circuit breaker; the whale, not an indefinite retry loop or the owner, chooses how
   to overrule, land, retry, or split. The stall threshold remains engineering detail. The
   standing form of this ruling is [Operating Rulings Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner).

## 6. How this stops happening

Two rules are the owner's rulings. Three more (`D-PR1` to `D-PR3`) are the designer's
decisions, labeled as such; the owner may overturn any of them.

**Owner's ruling ([OQ-PR21](#OQ-PR21) and [OQ-PR8](#OQ-PR8)): nothing is built on unseen
product or user-facing decisions, and an open question holds only the steps that depend on its
answer.** Any decision that touches the owner's documents, repository, money, models or what
the owner sees is put to the owner as an open question, and no work that depends on that
question is built until the owner answers; steps of the design that do not depend on the
question are built ([per-step question holds](../reference/tillr-per-step-question-holds.md)).
Engineering detail is marked as the agent's decision and may be built on without stopping the
queue.

**Owner's ruling ([OQ-PR22](#OQ-PR22)): an agent closes a question addressed to the owner
only by quoting the owner.** The ledger row carries the exact quote and its date. An agent's own
leaning, another agent's design, an unquoted paraphrase, or the fact that code already
behaves a certain way never closes a question.

**D-PR1, designer's decision: only the owner's quoted, dated words are a ruling.** A
paraphrase is recorded as a paraphrase, with who wrote it.

**D-PR2, designer's decision: a designer's decision always says so, in the row.** The row
begins "Designer's decision; the owner may overturn this". A document that holds one never
says "Needs your ruling: None" without naming how many designer's decisions it holds, and its
title never calls itself a ruling.

**D-PR3, designer's decision: a check enforces these in the gate**, on lines a change adds.
It refuses:

- a ledger row that says "ruled" or "owner" with no quotation and no date;
- a header that says "Needs your ruling: None" over a ledger holding designer's decisions it
  does not count;
- a question closed in a change whose ledger row carries no dated quotation of the owner's
  words.

**What is built:** the gate check of `D-PR3` and its tests (built in `6564b02d` in
[`tools/gate/provenance.go`](../../tools/gate/provenance.go) and
[`tools/gate/checks/provenance.json`](../../tools/gate/checks/provenance.json), and migrated
in `fb8301ab` and `91d695b5` so the declared fast check runs
[`tools/gate/provenance.sh`](../../tools/gate/provenance.sh) and
[`tools/gate/provenance.awk`](../../tools/gate/provenance.awk) without building `repo-gate`,
guarded by [`tools/gate/provenance_test.go`](../../tools/gate/provenance_test.go) while keeping
`tools/gate/provenance.go` intact; designer's engineering choice, open to owner overturn),
turning off `[prose] rewrite` in `.tillr.toml` ([OQ-PR14](#OQ-PR14), `b21feee7`), and the sync
and planner rules for [OQ-PR21](#OQ-PR21) and [OQ-PR8](#OQ-PR8)
([per-step question holds](../reference/tillr-per-step-question-holds.md), `bc481231`, `c3aa9b2a`,
`d1d56756`, `99bdb8cb`). The Built column still names the settled work that is not yet
complete; only [OQ-PR10](#OQ-PR10) waits for a new owner ruling. The companion plan's provenance
gate task is retired because [`docs/reference/gate-check-rules.md`](../reference/gate-check-rules.md)
now names the live `sh`/`awk` check files alongside `tools/gate/provenance.go`.

## Decision Ledger

`D-PR1` to `D-PR6` are designer's decisions, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-PR1 | **Owner ruling:** Every landed commit says what was built in lasting words that make sense without anyone knowing what tillr is, and carries no reference to tillr, tillr items, runs or other ephemeral tillr state: *"Yes, we should obviously say what was built, but I don't want any references to tiller or tiller items. Those are temporarily ephemeral state. I only want references that will persist and make sense without anybody even knowing what tiller is."* | 2026-11-20 | [Section 2](#2-questions-for-the-owner) | Partly: commits omit item ids and trailers; the loop's commits that delete a landed item's block from a document end with [OQ-QM1](../design/tillr-queue-mirrors-designs.md#OQ-QM1) |
| OQ-PR2 | **Owner ruling:** Every code change is reviewed before it lands by a fresh agent with no memory of making the change, and documents-only landings skip review. The owner took option A: *"A, already ruled; confirm: on 2026-11-18 you asked for a fresh agent that reviews every code change before it lands."* | 2026-11-20 | [Diff review](../design/tillr-diff-review.md) | Tracked in [diff review](../design/tillr-diff-review.md) |
| OQ-PR3 | **Owner ruling:** A piece of work may run as a series of steps laid out in workflow files under `config/tillr/workflows/`, with a seat per step and file inclusion. The owner took option A: *"A: your rulings on the item graph, made after this was built, already assume it."* | 2026-11-20 | [Item graphs](../reference/tillr-item-graphs.md) | Yes |
| OQ-PR4 | **Owner ruling:** How the loop steps through the queue is left to the engineers as engineering detail. The owner took option A: *"A: you have said engineering detail is the agent's to decide, and nothing you see changes with it."* | 2026-11-20 | [Drain successor reference](../reference/tillr-drain-successor.md) | Yes |
| OQ-PR5 | **Owner ruling:** The observatory's layout (dedicated linked pages, stepping keys, home-page grouping by who must act, and fixed queue order) stays as the base, with changes requested as the owner uses it. The owner took option A: *"A: you use it daily and already ask for changes directly, which tests it better than rereading the alternatives."* | 2026-11-20 | [Observatory reference](../reference/observatory-redesign.md) | Yes |
| <a id="OQ-PR6"></a>[OQ-PR6](#OQ-PR6) | **Owner ruling:** The `plan` and `verify` seats stay as set in the seat-profile assignments. The owner took option A: *"A: every other seat follows what you said, and these two are the only picks you did not state."* | 2026-12-07 | [Section 2](#2-questions-for-the-owner) | Yes (current policy tiers kept) |
| <a id="OQ-PR7"></a>[OQ-PR7](#OQ-PR7) | **Owner ruling:** When a model provider refuses work on quota, work waits by default rather than failing over unasked, while allowing spillover/failover to be configured via a custom policy: *"by default it waits, but configurable otherwise with a custom policy somehow."* | 2026-12-07 | [Seat profiles](../design/tillr-seat-profiles.md#OQ-DSP2) | Yes (waits by default per [`D-JL26`](../reference/tillr-judge-and-lifecycle.md#quota-exhaustion-is-not-an-exception-d-jl26); configurable via ordered `--profiles` / layered config) |
| <a id="OQ-PR8"></a>[OQ-PR8](#OQ-PR8) | **Owner ruling:** An unanswered question holds only the work that depends on its answer; the other steps of the design are built, and the owner accepts that an answer may cause some of that work to be redone. The owner took option B on 2026-11-27: *"B: today a step waits on a question that is not about it."* (*"B - Only what the question touches waits. The steps that name the question wait, and the other four are built. If your answer changes something they assumed, that work is redone."*) | 2026-11-27 | [Per-step question holds](../reference/tillr-per-step-question-holds.md) | Yes (`bc481231`, `c3aa9b2a`, `d1d56756`, `99bdb8cb` in `companion_plan.go`, `companion_sync.go` and `plan.go`) |
| <a id="OQ-PR9"></a>[OQ-PR9](#OQ-PR9) | **Owner ruling:** Only the `Icebox` heading and a design's `stage` field act as sync switches (retiring `Exploration` as a heading switch), and every `tillr item sync` lists each design it parked or loaded along with the word that triggered it: *"B: your rulings of 2026-11-18 need only Icebox and the stage word, and sync should say what each word made it do."* | 2026-12-07 | [Section 2](#2-questions-for-the-owner) | No (retire `Exploration` from `parkedSections` in [`sync.go`](../../tools/tillr-item/item/sync.go) and report parked/loaded designs and triggering words in `tillr item sync`) |
| <a id="OQ-PR11"></a>[OQ-PR11](#OQ-PR11) | **Owner ruling:** Ideas go straight into the queue after one design turn without a second owner approval step, stopping only when the idea needs the owner: *"A: it does what you asked for, and an idea that needs you already stops for you."* | 2026-12-09 | [Section 2](#2-questions-for-the-owner) | Yes |
| OQ-PR12 | **Owner ruling:** Comments on a design in Vantage become work for that document's design agent, and while that comment work is open, unstarted steps of that design wait. The owner took option A: *"A: comment work closes quickly, and building on a design you have just objected to wastes runs."* | 2026-11-20 | [Designer sessions](../reference/tillr-designer-sessions.md) | Yes |
| OQ-PR13 | **Owner ruling:** *"database only."* The hand-dragged queue order lives only in the store (`.tillr/state.db`), never in a tracked file. | 2026-11-20 | [Observatory actions](../reference/observatory-actions.md) | Yes: no tracked order file or setting remains, and `retired_order.go` in the drain retires an in-flight order record without landing it |
| <a id="OQ-PR14"></a>[OQ-PR14](#OQ-PR14) | **Owner ruling:** No cheap model rewrites wording inside the owner's human-read design documents; prose shaping happens only on tillr's side or inside the agent-only companion `<topic>-plan.md`. The owner took option B: *"B, already settled by [OQ-QM1](../design/tillr-queue-mirrors-designs.md#OQ-QM1); confirm: human-read design documents hold no build steps, so no cheap model rewrites wording inside them."* | 2026-11-20 | [Section 2](#2-questions-for-the-owner) | Yes (`b21feee7` removed `[prose] rewrite = true` from `.tillr.toml`) |
| <a id="OQ-PR15"></a>[OQ-PR15](#OQ-PR15) | **Owner ruling:** Deliver the right consumer-facing documentation (non-landing charters, contracts, and Goldfish self-teaching CLI docs) in the right place so consumers can use tillr effectively: *"We need to make sure that the right information is available at the right place. The idea for the designs is that writing non-landing charters is a thing that consumers do. Consumers need the documentation for that. You can also look at the Goldfish design stuff. We need to make sure that the right things are provided to our consumers so they can use our software effectively."* | 2026-12-09 | [Section 2](#2-questions-for-the-owner) | Partly (audit and align `pack-docs` / consumer charter docs with Goldfish conventions) |
| <a id="OQ-PR16"></a>[OQ-PR16](#OQ-PR16) | **Owner ruling:** Keep the Observatory web page read-only for now and remove unruled write modifications that snuck in: *"let's keep it readonly for now. rwemove any modifications that snuck in."* | 2026-12-09 | [Section 2](#2-questions-for-the-owner) | No (remove unruled `--write` / queue-mutation endpoints from `tools/tillr-view`) |
| OQ-PR17 | **Owner ruling:** An agent judges as the judging step of the work's flow, with that step's instructions and references; no permission is issued to it and nothing about it expires: *"It's not a temporary grant. It's not a thing that will change on a whim. It's encoded for a purpose. ... here is the flow. There is a judge at this point, and they judge based on this."* | 2026-11-20 | [The judge design](../reference/tillr-judge-and-lifecycle.md#6-the-judge-is-a-step-in-the-flow) | Yes for intake: a verdict that cites a grant is rejected as `grant-retired` in [`verdict.go`](../../tools/tillr-item/item/verdict.go) |
| <a id="OQ-PR18"></a>[OQ-PR18](#OQ-PR18) | **Owner ruling:** No hard default run time limit; pair unbounded runs with alarms and check-ins: *"no limit, but alarms and checkins"* | 2026-12-09 | [Run wall ruling](../reference/run-wall-ruling.md) | Partly (confirm alarms and check-ins cover long-running sessions without hard kills) |
| [OQ-PR19](#OQ-PR19) | **Owner ruling (closed on the 2026-12-19 circuit-breaker ruling in [Operating Rulings Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)):** A second/repeated check stall is a repeat-retry circuit breaker, so it routes to the whale rather than the owner; the whale resolves it without waiting by overruling, landing, retrying, or splitting and retrying: *"Not sure what decisions you're asking me before, but in general, yes, circuit breakers for unmitigated spend are a great thing, but it doesn't have to go back to me, the owner, to figure out how to proceed. Like, it should be obvious. Either the judge is being crazy and we need to overrule something, we need to land. And manually, we need to retry, or we need to split and retry. One of those is gonna get through it, and I want you to do that without waiting for me. I never add anything useful to these situations."* | 2026-12-19 | [Section 2](#2-questions-for-the-owner) | No (replace the current second-stall owner handoff with the whale circuit-breaker route; tracked in the [`tillr-fallback-inventory`](../design/tillr-fallback-inventory.md) task for `D7`) |
| OQ-PR20 | **Owner ruling (closed under [OQ-PR22](#OQ-PR22) on the owner's ruling of [OQ-GP7](../design/tillr-graph-is-the-path.md#OQ-GP7)):** There is no cap on landings while a check is failing on the trunk; work that does not touch what the failing check reads keeps landing, and work that touches it waits for the repair. The owner asked *"why does a red check hold a queue?"* and took the stated leaning: *"C, weakly: it lets through exactly the items that cannot have made the red worse, so nothing is hidden and no 20-landing stop is needed; it is weak because a red on one of the eight whole-tree checks still holds the queue, and only B moves it then."* | 2026-11-18 | [Graph is the path](../design/tillr-graph-is-the-path.md#OQ-GP7) | Yes, as a drain rule (`pass-inherited`, `trunk-already-red`; see [OQ-GP7](../design/tillr-graph-is-the-path.md#OQ-GP7)) |
| <a id="OQ-PR21"></a>[OQ-PR21](#OQ-PR21) | **Owner ruling:** A decision that touches the owner's documents, repository, money, models or what the owner sees is put to the owner as a question, and nothing is built on that design until the owner answers; engineering detail is marked as the agent's and may be built on. The owner took option A, the stated leaning: *"A: it matches what you said on 2026-11-18, that you decide product direction and trade-offs and the agent decides engineering detail."* | 2026-11-19 | [Section 6](#6-how-this-stops-happening) | Yes: per-step question holds in sync and planner ([OQ-PR8](#OQ-PR8)) and provenance brief rules in `node_brief.go` |
| <a id="OQ-PR22"></a>[OQ-PR22](#OQ-PR22) | **Owner ruling:** An agent closes a question addressed to the owner only when a dated ruling of the owner's answers it in so many words, and the record carries the quote; everything else stays open for the owner, and an agent's own leaning never counts as a principle. The owner took option A, the stated leaning: *"A: it keeps what you wanted, not being asked the same thing twice, and stops an agent's own leaning from counting as a principle."* | 2026-11-19 | [Section 6](#6-how-this-stops-happening) | Yes (`6564b02d` in [`tools/gate/provenance.go`](../../tools/gate/provenance.go); fast check migrated to [`tools/gate/provenance.sh`](../../tools/gate/provenance.sh) and [`tools/gate/provenance.awk`](../../tools/gate/provenance.awk) in `fb8301ab`, `91d695b5`) |
| D-PR1 | **Designer's decision; the owner may overturn this.** Only the owner's quoted, dated words are recorded as a ruling. | 2026-11-18 | [Section 6](#6-how-this-stops-happening) | Yes (`6564b02d` in [`tools/gate/provenance.go`](../../tools/gate/provenance.go); fast check migrated to [`tools/gate/provenance.sh`](../../tools/gate/provenance.sh) and [`tools/gate/provenance.awk`](../../tools/gate/provenance.awk) in `fb8301ab`, `91d695b5`) |
| D-PR2 | **Designer's decision; the owner may overturn this.** A designer's decision says so in its row, and its document never claims that nothing needs a ruling. | 2026-11-18 | [Section 6](#6-how-this-stops-happening) | Yes (`6564b02d` in [`tools/gate/provenance.go`](../../tools/gate/provenance.go); fast check migrated to [`tools/gate/provenance.sh`](../../tools/gate/provenance.sh) and [`tools/gate/provenance.awk`](../../tools/gate/provenance.awk) in `fb8301ab`, `91d695b5`) |
| D-PR3 | **Designer's decision; the owner may overturn this.** A gate check refuses an unquoted "ruled" row, a question closed without a dated quotation of the owner's words, and a false "Needs your ruling: None", on added lines only. | 2026-11-18 | [Section 6](#6-how-this-stops-happening) | Yes (`6564b02d` in [`tools/gate/provenance.go`](../../tools/gate/provenance.go) and [`tools/gate/checks/provenance.json`](../../tools/gate/checks/provenance.json); fast check migrated to [`tools/gate/provenance.sh`](../../tools/gate/provenance.sh) and [`tools/gate/provenance.awk`](../../tools/gate/provenance.awk) in `fb8301ab`, `91d695b5` without building `repo-gate`) |
| D-PR4 | **Designer's decision; the owner may overturn this.** Where two audits rate a decision differently, this review uses the higher rating. | 2026-11-18 | [Section 6](#6-how-this-stops-happening) | Yes (applied in [Section 2](#2-questions-for-the-owner)) |
| <a id="D-PR5"></a>[`D-PR5`](#D-PR5) | **Designer's decision; the owner may overturn this.** Retire companion-plan task `retire-prose-rewrite-setting` (`item-tillr-decision-provenance-review-retire-prose-rewrite-setting`) from active dispatch in [`decision-provenance-review-plan.md`](./decision-provenance-review-plan.md#task-retire-prose-rewrite-setting-turn-off-prose-rewrite-in-tillrtoml) via `- **Cancelled by ruling:**` because criterion `c1` already landed on trunk in `b21feee7` (`chore: turn off prose rewrite in .tillr.toml`, removing `[prose]` / `rewrite = true` from [`.tillr.toml`](../../.tillr.toml) so `settings.Prose` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), `type Prose struct{ Rewrite bool }`, defaults `Rewrite` to `false`), leaving [`tools/tillr-item/item/prose_rewrite.go`](../../tools/tillr-item/item/prose_rewrite.go), [`tools/tillr-item/item/prose_rewrite_test.go`](../../tools/tillr-item/item/prose_rewrite_test.go), and [`tools/tillr-drain/internal/docintake/prose_rewrite.go`](../../tools/tillr-drain/internal/docintake/prose_rewrite.go) intact until [`tillr-queue-mirrors-designs.md`](../design/tillr-queue-mirrors-designs.md) Slice 5 deletes legacy HTML block support. **Rejected:** leaving `retire-prose-rewrite-setting` uncancelled under `## Tasks`, which re-queues a no-op build whenever the store syncs fresh, or deleting the `### Task retire-prose-rewrite-setting` heading, which drops the task's identity from the plan. | 2026-12-22 | [OQ-PR14](#OQ-PR14), [companion plan](./decision-provenance-review-plan.md#task-retire-prose-rewrite-setting-turn-off-prose-rewrite-in-tillrtoml) | Yes (applied in [companion plan](./decision-provenance-review-plan.md#task-retire-prose-rewrite-setting-turn-off-prose-rewrite-in-tillrtoml); underlying `.tillr.toml` removal landed in `b21feee7`) |
| <a id="D-PR6"></a>[`D-PR6`](#D-PR6) | **Designer's decision; the owner may overturn this.** Retire companion-plan task `provenance-gate-check` from active dispatch after the D-PR3 gate, fast `sh`/`awk` implementation, tests, and reference-document sync have all landed; keep the task heading and mark it `Cancelled by ruling` so sync retains its identity without re-queuing a no-op build. **Rejected:** continuing to describe `docs/reference/gate-check-rules.md` as unbuilt after it names the live check, or deleting the task heading and losing its plan identity. | 2026-12-22 | [`provenance-gate-check`](./decision-provenance-review-plan.md#task-provenance-gate-check-add-the-d-pr3-decision-provenance-change-check-to-toolsgate) | Yes (`19520522` completed the reference sync) |
