---
title: "Several items hold on one named outside condition and leave it on one answer or probe"
author: "Agent"
date: 2026-11-30
updated: 2026-12-02
status: in-review
stage: DESIGN
stage-since: 2026-11-30
tags: [tillr, drain, item, hold, condition, why, probe]
summary: "Lets several items wait on one short-named outside condition (such as 'models present'), shows them together under that name in tillr drain why and tillr view waiting, and releases all of them into normal queue order from one condition-level answer or one repository-declared probe without per-item retry commands or hand-wired dependencies."
next: "Build Task oc1 in tillr-outside-condition-holds-plan.md (no open-question wait under OQ-PR8); rule OQ-OC1 (worker condition naming, Task oc3), OQ-OC2 (repository probe execution, Task oc4), and OQ-OC3 (unprobed mover routing, Task oc2)."
related:
  - ./landing-principles.md
  - ./operator-decisions-inside-tillr.md
  - ./tillr-per-step-question-holds.md
  - ./tillr-queue-rescue.md
  - ./general-agent-watch.md
  - ./tillr-alert-triage-seat.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# Several items hold on one named outside condition and leave it on one answer or probe

**Status:** 2026-12-02. Proposed; nothing of shared outside-condition holds is built at `2127d3a570d1` (`rg -n 'condition_waits|outside_conditions|ReasonCondition|ObstacleCondition|answer-condition' tools/` returns nothing on 2026-12-02; [`waiting.go`](../../tools/tillr-item/item/waiting.go) accepts only `owner`, `design`, `plan`, or `item:<id>` in `checkWaitingOn`, [`wait_release.go`](../../tools/tillr-item/item/wait_release.go) releases only `item:<id>` when `state == "landed"`, [`obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) including `ObstacleAccess` from `17b6d34e` records one isolated `(item_id, run_id)` hold per item, and [`retries.go`](../../tools/tillr-drain/drain/retries.go) requires one `--item <id> --run <run>` call per held item). Every mechanism, table, CLI face, probe contract, mover mapping, and test specification below ([`D-OC1`](#D-OC1) through [`D-OC9`](#D-OC9) in the [Decision Ledger](#decision-ledger)) is recorded from an operator request as **the designer's decision, not an owner ruling**, which the owner may overturn ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). Standing owner rulings are cited at their home ledgers; choices that touch worker authority, repository command execution, or owner attention stay open for the owner in [`OQ-OC1`](#OQ-OC1) through [`OQ-OC3`](#OQ-OC3). Companion build plan: [`tillr-outside-condition-holds-plan.md`](./tillr-outside-condition-holds-plan.md) (Task `oc1` waits on no open question under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8); Tasks `oc2`–`oc4` wait on [`OQ-OC3`](#OQ-OC3), [`OQ-OC1`](#OQ-OC1), and [`OQ-OC2`](#OQ-OC2)).

**In short.** Multiple items can hold on one normalized short condition name (such as `"models present"`), appear grouped under that name in `tillr drain why` and `tillr view waiting`, and return together to normal queue ordering from one condition-level answer or one passing repository-declared probe.

**Why it matters.** On 2026-11-27 at 01:36 ET in a consumer repository, four independent items stopped on the same missing model files on disk; each held alone with its own obstacle text, forcing the operator to add three artificial item-to-item dependencies by hand and run four separate `tillr drain retry` answers once the files arrived.

**The shape.** Store active `(item_id, condition_key)` edges in `item_condition_waits` inside `tools/tillr-item/item/` ([`D-OC1`](#D-OC1)), accept condition waits from item filing, companion plans, hand CLI commands, and structured worker `condition` obstacles ([`D-OC2`](#D-OC2)), clear all waiters and acquit their held runs in one `item.AnswerCondition` transaction or optional shell-less `.tillr.toml` probe ([`D-OC3`](#D-OC3), [`D-OC4`](#D-OC4)), assign a live mover to every condition state in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) ([`D-OC5`](#D-OC5)), and render grouped condition sections in `tillr drain why` ([`D-OC7`](#D-OC7)).

**Cost.** Two SQLite tables (`outside_conditions`, `item_condition_waits`) and three events in `tools/tillr-item/item/`, `[conditions."<key>"]` parsing in [`settings.go`](../../tools/tillr/settings/settings.go), one `// tillr-arch: layer=0` internal package `tools/tillr-drain/internal/conditionhold/` bridged within [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go) ceilings, three rows in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), and `why` / `waiting` group rendering. Zero LLM calls and zero probe processes when no item waits on a condition.

**Start at.** [§1](#1-the-2026-11-27-incident-and-the-three-waiting-primitives) for the gap and relation to question holds and item dependencies, [§2](#2-named-conditions-store-schema-and-who-declares-them) for naming and declaration, [§3](#3-releasing-every-waiting-item-by-one-answer-or-declared-probe) for one-answer and probe release, [§4](#4-mover-classification-and-watch-routing) for [Landing Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), [§5](#5-grouping-under-the-condition-name-in-why-and-waiting) for `tillr drain why`, and [Open Questions](#open-questions) for [`OQ-OC1`](#OQ-OC1)–[`OQ-OC3`](#OQ-OC3).

**Needs your ruling.** [`OQ-OC1`](#OQ-OC1) (whether a worker obstacle may mint a new condition name or only cite declared/open ones), [`OQ-OC2`](#OQ-OC2) (whether `.tillr.toml` shell-less condition probes run on a bounded interval while items wait, on demand only, or not at all), and [`OQ-OC3`](#OQ-OC3) (who is the named mover when an open condition has no probe).

**Reads with.** [Implementation plan](./tillr-outside-condition-holds-plan.md) (Task `oc1` ready under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8); `oc2`–`oc4` held on [`OQ-OC3`](#OQ-OC3), [`OQ-OC1`](#OQ-OC1), and [`OQ-OC2`](#OQ-OC2)), [Landing principles](./landing-principles.md) ([§7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), [§11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)), [operator decisions inside tillr](./operator-decisions-inside-tillr.md), [per-step question holds](./tillr-per-step-question-holds.md), [queue rescue](./tillr-queue-rescue.md), [general agent watch](./general-agent-watch.md), and [alert triage seat](./tillr-alert-triage-seat.md).

**Words.**
- **Outside condition** *(coined here)* — a named fact about the host machine, local environment, or external world outside the repository's commit graph and Markdown planning ledgers (for example, `"models present"` or `"cuda runtime installed"`) whose absence prevents one or more items from running or finishing and whose arrival lets them proceed. *Excludes:* an unanswered owner question in a tracked document (`<doc>#<OQ>`), a dependency on another stored item (`blocked_by` or `after`), and a broken trunk or repository check (`obstacle-trunk` or `obstacle-tooling`).
- **Condition key** *(coined here)* — the canonical lowercase ASCII key produced by `NormalizeConditionKey`: trimming outer whitespace, collapsing internal whitespace runs to single spaces, lowercasing ASCII letters, and requiring `1..64` runes matching `^[a-z0-9][a-z0-9 _./:-]*$` without starting with `item:` or containing `#`, so `"Models  Present"` and `"models present"` resolve to `"models present"` while keeping the first-recorded display label. *Excludes:* multi-sentence obstacle prose, commit SHAs, and `<doc>#<OQ>` question references.
- **Condition wait** *(coined here)* — one active row in `item_condition_waits` binding an open `item_id` (and optional `held_run_id`) to a `condition_key`, removed for all waiting items together when that `condition_key` is answered or proved true. *Excludes:* `item_deps` item-to-item edges in [`dep.go`](../../tools/tillr-item/item/dep.go) and `item_question_waits` document-question edges in [`question_waits.go`](../../tools/tillr-item/item/question_waits.go).
- **Condition probe** *(coined here)* — an optional, repository-declared, read-only shell-less `argv` command under `[conditions."<key>"]` in [`.tillr.toml`](../../.tillr.toml) whose exit code reports whether the outside condition now holds (`0`), is still absent (`1`), or failed to evaluate (`>= 2` or timeout). *Excludes:* shell command strings, worker-supplied commands, and watch remedy hooks forbidden by [`OQ-TW2`](./tillr-watch.md#OQ-TW2).
- **Clearing fact** ([defined in operator decisions inside tillr](./operator-decisions-inside-tillr.md#54-a-fault-cleared-and-an-item-whose-fault-returned)) — a recorded statement of what changed in the world that ended a hold or fault, rather than a bare command to try again. *Excludes:* unreasoned retries and permanent exemptions if the condition later fails again.
- **Item**, **drain**, and **store** follow [the tillr vocabulary](./tillr-vocabulary.md#1-what-an-item-is); **companion plan** follows [per-step question holds](./tillr-per-step-question-holds.md).

---

## 1. The 2026-11-27 Incident and the Three Waiting Primitives

### 1.1 Why four items needed seven manual commands at `2127d3a570d1`

On 2026-11-27 at 01:36 ET in a consumer repository, four queued items all required local model weight files that had not yet been placed on the machine. Even on `HEAD` (`2127d3a570d1`, including `ObstacleAccess` from `17b6d34e`), four structural gaps turn one shared missing resource into seven per-item manual operations:

1. **No shared outside-target waiter exists in `tools/tillr-item`.** `checkWaitingOn` in [`waiting.go`](../../tools/tillr-item/item/waiting.go) accepts only `"owner"`, `"design"`, `"plan"`, or `"item:<id>"` (refusing everything else as `blocked-waiter-invalid`), and `LandedBlocker` in [`wait_release.go`](../../tools/tillr-item/item/wait_release.go) releases only `"item:<id>"` when that item reaches `"landed"`.
2. **Worker obstacles create isolated per-item holds.** Each worker that hits missing files or host state stops with its own `obstacles.Hold` (`drain.obstacle-hold` in [`read.go`](../../tools/tillr-drain/obstacles/read.go) and [`obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go), including `ObstacleAccess`), carrying free-text `MISSING` / `QUESTION` prose with no shared key.
3. **Releasing obstacle-held runs is strictly per-(item, run).** `AuthorizeRetry` in [`retries.go`](../../tools/tillr-drain/drain/retries.go) requires `--item <id> --run <run>` for each item individually (`blocked-use-retry` in [`blocked_retry.go`](../../tools/tillr-item/item/blocked_retry.go)), so one external change required four `tillr drain retry` invocations.
4. **Ordering released items forced fake `item_deps` edges.** Because releasing the four retries one by one raced the loop's dispatch pass and nothing expressed that all four waited on one shared gate rather than on each other, the operator added three `tillr item dep` edges by hand to keep them from colliding during manual release.

### 1.2 Relation to question holds, item dependencies, and trunk obstacles (`D-OC6`)

Outside condition holds do **not** replace question holds, item dependencies, or trunk check holds; each primitive models a distinct kind of blocker with its own truthful clearing evidence (**designer's decision [`D-OC6`](#D-OC6); owner may overturn**):

| Waiting primitive | Code / design home | What the item waits on | Authoritative clearing evidence | Why it is the wrong tool for `"models present"` |
| :--- | :--- | :--- | :--- | :--- |
| **Per-step question hold** | [`question_waits.go`](../../tools/tillr-item/item/question_waits.go), [`tillr-per-step-question-holds.md`](./tillr-per-step-question-holds.md) | An unanswered owner ruling `<doc>#<OQ>` in a tracked Markdown design ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)) | The owner's answer saved in that Markdown document ([`OQ-PR22`](../tillr/decision-provenance-review.md#OQ-PR22)) | Local model weights are a host environment fact, not a policy question in a tracked design file. |
| **Item dependency** (`blocked_by` / `after`) | [`dep.go`](../../tools/tillr-item/item/dep.go), `dependencyBlocked` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) | Another item in `.tillr/state.db` landing (`blocked_by`) or reaching a terminal state (`after`) | `items.state` of the target item + `item.wait-released` ([`wait_release.go`](../../tools/tillr-item/item/wait_release.go)) | Chaining four independent items with `blocked_by` fabricates false causal edges: if item 1 later fails its gate or hits a design conflict, items 2–4 stay falsely blocked even though the models are present. |
| **Trunk check obstacle** | `releaseTrunkObstacleHolds` in [`obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) | Named gate checks in `tools/gate/checks/*.json` broken on trunk | A green trunk proof past `redCommit` | Outside host resources are neither trunk regressions nor gate check IDs tied to a red commit SHA. |
| **Outside condition hold (this design)** | `tools/tillr-item/item/condition_waits.go`, `tools/tillr-drain/internal/conditionhold/` | A short-named outside fact `condition_key` (e.g., `"models present"`) | One `item.AnswerCondition` clearing fact or one exit-`0` condition probe | Purpose-built: zero false edges between sibling items, one group in `tillr drain why`, and one atomic release into normal queue ordering. |

In `planner.decide` ([`plan.go`](../../tools/tillr-drain/drain/plan.go)), active `item_condition_waits` are checked alongside `questionState` and `dependencyBlocked` — before claiming a worktree, lane slot, or backend quota. If an item simultaneously carries an unsatisfied `blocked_by` edge, an open `<doc>#<OQ>` question, and an open `condition_key`, all active condition waits still appear on the item's `ConditionWaits` metadata and under the condition's group in `tillr drain why`, while primary row reason precedence stays deterministic (`blocked` / `blocked_by` -> `question-open` -> `condition-wait*` -> `obstacle-*`).

### 1.3 Module and `TestArchitecture` boundaries

To keep the module DAG (`tillr` -> `tillr-item` -> `tillr-drain` -> `tillr-view`, checked by `go-edges`) and `TestArchitecture` in [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go) (`drainAllowlist`, `maxLoopFields = 159`, `maxLoopMutexes = 26`) intact:

- `tools/tillr/settings` ([`settings.go`](../../tools/tillr/settings/settings.go)) parses optional `[conditions."<key>"]` blocks from [`.tillr.toml`](../../.tillr.toml).
- `tools/tillr-item/item` (`condition_waits.go`) owns `NormalizeConditionKey`, the `outside_conditions` and `item_condition_waits` tables, and the atomic `WaitCondition`, `DropConditionWait`, and `AnswerCondition` mutations (importing only `tillr`).
- `tools/tillr-drain/internal/conditionhold` (`// tillr-arch: layer=0`) owns planner evaluation, `WhyAnswer` condition grouping, worker `ObstacleCondition` settlement, and optional probe scheduling, wired into `tools/tillr-drain/drain/` solely via `<= 10`-line wrappers in `condition_bridge.go` with **zero** new fields and **zero** new mutexes on `struct Loop`.

---

## 2. Named Conditions, Store Schema, and Who Declares Them

### 2.1 Canonical condition key and store schema (`D-OC1`)

Every condition name passes through `item.NormalizeConditionKey(raw string) (key, label string, err error)` (**designer's decision [`D-OC1`](#D-OC1); owner may overturn**):

1. Trim leading and trailing whitespace and collapse internal runs of spaces to one ASCII space to form `label`.
2. Lowercase ASCII letters of `label` to form `key`.
3. Require `1..64` runes matching `^[a-z0-9][a-z0-9 _./:-]*$`, forbid newlines, tabs, `#`, and `*`, and reject the reserved prefix `item:` so a condition key can never collide with an item dependency waiter (`item:<id>`) or a document question reference (`<doc>#<OQ>`).

Under this rule, `"models present"`, `"Models Present"`, and `"  models   present "` all normalize to `condition_key = "models present"`, while `outside_conditions.label` preserves the first human-written spelling for display. **Rejected alternative:** hashing free-text obstacle `MISSING` strings — two workers phrasing `"missing /opt/models/qwen.gguf"` vs. `"model weights not downloaded"` would hash to different buckets and defeat grouping.

`tools/tillr-item/item/condition_waits.go` registers two tables via `store.RegisterDDL` and three events via `event.Register`:

```sql
CREATE TABLE IF NOT EXISTS outside_conditions (
    condition_key     TEXT PRIMARY KEY,
    label             TEXT NOT NULL,
    probe_declared    INTEGER NOT NULL DEFAULT 0,
    last_probe_status TEXT NOT NULL DEFAULT '', -- '', 'absent', 'ok', 'error'
    last_probe_at     TEXT NOT NULL DEFAULT '',
    last_probe_detail TEXT NOT NULL DEFAULT '',
    cleared_epoch     INTEGER NOT NULL DEFAULT 0,
    cleared_by        TEXT NOT NULL DEFAULT '',
    cleared_reason    TEXT NOT NULL DEFAULT '',
    cleared_at        TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS item_condition_waits (
    item_id       TEXT NOT NULL,
    condition_key TEXT NOT NULL,
    reason        TEXT NOT NULL DEFAULT '',
    source        TEXT NOT NULL CHECK (source IN ('request', 'plan', 'hand', 'worker-obstacle')),
    held_run_id   TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL,
    PRIMARY KEY (item_id, condition_key)
);
```

Registered `tillr-item` events (also listed in [`contract.json`](../../tools/tillr/eventcontract/contract.json)):
- `item.condition-wait.added` (`object_type = "item"`, `object_id = <item_id>`): records `{condition_key, label, reason, source, held_run_id, by}`.
- `item.condition-wait.dropped` (`object_type = "item"`, `object_id = <item_id>`): records `{condition_key, via, cleared_epoch, by, reason}` (`via` in `"answer"`, `"probe"`, `"hand"`, `"plan-sync"`).
- `condition.cleared` (`object_type = "condition"`, `object_id = <condition_key>`): records `{condition_key, label, cleared_epoch, via, by, reason, released_items}`.

Items holding in `item_condition_waits` remain in `items.state = 'queued'` (parallel to `item_question_waits` in [`question_waits.go`](../../tools/tillr-item/item/question_waits.go) and `ObstacleTrunk` in [`obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go)), rather than mutating `items.state` to `'blocked'`. Keeping `items.state = 'queued'` lets one item wait on two conditions at once without overwriting `items.waiting_on`, works before any worker run exists, and avoids `blocked-use-retry` friction in [`blocked_retry.go`](../../tools/tillr-item/item/blocked_retry.go). If a human re-points an already `'blocked'` owner-obstacle item onto a named condition via `tillr item wait-condition`, that transaction transitions the item back to `'queued'` and records its held run in `item_condition_waits.held_run_id`.

### 2.2 Who may declare a condition wait (`D-OC2` and [`OQ-OC1`](#OQ-OC1))

Four callers write into `item_condition_waits`, distinguished by `source` (**designer's decision [`D-OC2`](#D-OC2); owner may overturn**, with worker naming policy open in [`OQ-OC1`](#OQ-OC1)):

1. **At item filing (`source = 'request'`).** `FileRequest` in [`request.go`](../../tools/tillr-item/item/request.go) accepts repeatable condition names and optional reason text in the same `store.WriteTx` that creates the item, so work filed before an outside resource arrives holds cleanly at `attempt = 1` without wasting a worker launch.
2. **From a companion build plan (`source = 'plan'`).** A task in `<topic>-plan.md` may declare `Conditions: models present` alongside `Questions:`; companion-plan sync updates `source = 'plan'` rows idempotently while leaving `'request'`, `'hand'`, and `'worker-obstacle'` rows untouched.
3. **By the owner or operating session (`source = 'hand'`).** `tillr item wait-condition` adds or drops a condition wait on one or more non-terminal items, including consolidating items that previously stopped on separate obstacles onto one shared condition name:

```sh
# Hold one or more filed items on a shared outside condition
tillr item wait-condition --store .tillr/state.db \
  --id item-request-a1b2c3d4e5 --id item-request-f6a7b8c9d0 \
  --condition "models present" \
  --why "needs /opt/models/qwen-7b.gguf on local disk" \
  --by owner

# Drop one item's condition wait if its scope changed and no longer needs the resource
tillr item wait-condition --store .tillr/state.db \
  --id item-request-f6a7b8c9d0 \
  --condition "models present" \
  --drop --why "switched test fixture to synthetic weights" --by owner
```

4. **From a running worker's structured obstacle (`source = 'worker-obstacle'`).** Rather than overloading `ObstacleTooling` (which requires repository-relative `PATHS` and files an in-repo defect item in [`defect.go`](../../tools/tillr-drain/drain/defect.go)), `ObstacleOwner` (which asks for a permanent product ruling), or one-item `ObstacleAccess` (which holds a single run on `owner` with free-text `MISSING` and requires a per-item retry), the closed obstacle kind set in [`obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go) (re-exported via [`triage_bridge.go`](../../tools/tillr-drain/drain/triage_bridge.go)), [`obstacle-kinds.txt`](../../tools/tillr-drain/contract/names/obstacle-kinds.txt), [`fields.txt`](../../tools/tillr-run/contract/obstacle/fields.txt), [`obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts), [`keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), [`landing.go`](../../tools/tillr-run/claude/landing.go), and [`ending.go`](../../tools/tillr-run/native/ending.go) gains `ObstacleCondition = "condition"` with required fields `CONDITION`, `MISSING`, and `EVIDENCE` (and optional `TRIED`):

```text
OBSTACLE: condition
CONDITION: models present
MISSING: /opt/models/qwen-7b.gguf is absent on this host
EVIDENCE: ls -la /opt/models returned ENOENT
RESULT: blocked
```

When `recordObstacleHold` ([`obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go)) settles `ObstacleCondition`, it validates `CONDITION` with `NormalizeConditionKey` (returning a malformed key to the worker via `RefusalNoOp`, matching invalid `ObstacleTrunk` entries) and writes `item_condition_waits` with `held_run_id = runID`. Whether a worker may mint a brand-new `condition_key` ad hoc or may only cite conditions declared in [`.tillr.toml`](../../.tillr.toml) / already open in `outside_conditions` is left for the owner in [`OQ-OC1`](#OQ-OC1).

---

## 3. Releasing Every Waiting Item by One Answer or Declared Probe

### 3.1 One condition-level answer releases all waiting items (`D-OC3`)

Recording one answer for a condition clears every item waiting on that condition in a single `store.WriteTx`, with **zero per-item commands** and **zero `item_deps` mutations** (**designer's decision [`D-OC3`](#D-OC3); owner may overturn**):

```sh
tillr drain answer-condition --store .tillr/state.db \
  --condition "models present" \
  --by owner \
  --why "synced /opt/models/qwen-7b.gguf (sha256 9f86d081) onto workstation"
```

`tillr item answer-condition` exposes the same `item.AnswerCondition(ctx, tx, req)` transaction for scripts operating directly on `tillr-item`. Inside that single `WriteTx`, `AnswerCondition`:

1. Normalizes `--condition` via `NormalizeConditionKey` and requires non-empty `--by` and `--why` (a [clearing fact](./operator-decisions-inside-tillr.md#54-a-fault-cleared-and-an-item-whose-fault-returned) naming what changed).
2. Queries all rows in `item_condition_waits WHERE condition_key = ?` ordered by `item_id`. If zero rows match, it refuses with `record.ExitUsage` (`2`) and lists the currently active `condition_key` values in `item_condition_waits` so a typo such as `"model present"` never succeeds silently (honoring `R-GW3` in [`general-agent-watch.md`](./general-agent-watch.md#R-GW3)).
3. Increments `outside_conditions.cleared_epoch` by `1`, updates `cleared_by`, `cleared_reason`, and `cleared_at`, and appends one `condition.cleared` event listing all `released_items`.
4. Deletes the matching `item_condition_waits` rows, appends `item.condition-wait.dropped` for each item, and — for every row with a non-empty `held_run_id` — appends `item.wait-released` ([`wait_release.go`](../../tools/tillr-item/item/wait_release.go)) with `Blocker: "condition:" + condition_key`, `RunID: held_run_id`, and `Reason: req.Why` (plus `obstacles.ClearedKind` if the item had a pre-existing obstacle hold re-pointed onto the condition).

**Why zero per-item `tillr drain retry` commands are needed.** In [`plan.go`](../../tools/tillr-drain/drain/plan.go), `p.waitReleased(itemID)` (`p.history.waitReleases[itemID] == p.latest[itemID]`) already acquits the held run in `mayBeARetry`, resets `attempt.infrastructureFailure = false`, restores `p.firstBackend(item)`, and bypasses `ReasonRetryUnjudged` without requiring a `retries` row. Items filed with `source = 'request'` or `'plan'` have `held_run_id == ""` and no prior run, so dropping their `item_condition_waits` row makes them immediately ready on `attempt = 1`.

**Queue ordering on release.** On the next planner pass (or immediate `notify` wake of a live `tillr-drain loop`), every released item that has no remaining `item_condition_waits` row re-enters the planner's ordinary dispatch order: `express` ahead of `ordinary`, roadmap / queue rank, item priority, path-claim disjointness, and any real `blocked_by` / `after` edges. If four items leave `"models present"` on a two-lane loop, the top two items in queue order start immediately in parallel and the next two wait on `agent-limit` (`mover = "drain"`), with no hand-built dependency chain.

**Re-arming if the resource disappears again.** Clearing a condition deletes current `item_condition_waits` rows and advances `cleared_epoch`; it grants no permanent exemption. If the disk later unmounts and a worker or probe reports `"models present"` missing again, a new `item_condition_waits` row is inserted above the prior `cleared_epoch`, holding subsequent work until a newer clearing fact or green probe arrives ([Landing Principle 16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)).

### 3.2 Optional repository-declared condition probes (`D-OC4` and [`OQ-OC2`](#OQ-OC2))

When an outside condition can be tested cheaply and deterministically from the host (for example, checking that model files exist and pass a size or header check), [`.tillr.toml`](../../.tillr.toml) may declare a read-only shell-less `argv` probe under `[conditions."<key>"]` (**designer's decision [`D-OC4`](#D-OC4); owner may overturn**, gated on [`OQ-OC2`](#OQ-OC2)):

```toml
[conditions."models present"]
label = "models present"
probe = ["tools/checks/check-models", "--dir", "/opt/models/qwen-7b"]
interval = "60s"
timeout = "10s"
```

Parsed by [`settings.go`](../../tools/tillr/settings/settings.go) and hot-reloaded on trunk landings by [`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go), a declared probe obeys five mechanical rules:

1. **Shell-less `argv` from repository config only.** `probe` must be a non-empty string array executed directly via `exec.CommandContext(ctx, argv[0], argv[1:]...)` with `Dir = root`, `PR_SET_CHILD_SUBREAPER`, no stdin, output capped at `4 KiB`, and shell interpreters (`sh`, `bash`, `zsh`, `dash` with `-c`) rejected by `settings.Read`. Workers and SQLite rows can never supply or alter `probe` commands.
2. **Runs only while `waiters > 0`.** When `SELECT COUNT(*) FROM item_condition_waits WHERE condition_key = ?` is `0`, `tillr-drain` runs **zero** probes for that condition. Cost on an unheld queue is literally zero.
3. **Immediate check on hold entry, bounded cadence while held, plus manual `probe-conditions`.** When the first item enters `item_condition_waits` for a probed condition, `tillr-drain` runs the probe once immediately (so an already-present resource clears in milliseconds rather than waiting an interval), thereafter runs it at most once per `interval` (default `60s`, minimum `10s`) while `waiters > 0`, and also runs it synchronously on `tillr drain probe-conditions --store <path> [--condition <name>]`.
4. **Three-way exit code contract ([Landing Principle 8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)).**
   - **Exit `0` (condition holds):** calls `item.AnswerCondition` with `Via: "probe"`, `By: "tillr-drain/probe"`, and `Why: <first non-empty stdout line or "probe exited 0">`, releasing all waiting items atomically.
   - **Exit `1` (condition still absent):** updates `outside_conditions` (`last_probe_status = "absent"`, `last_probe_at`, `last_probe_detail`) and keeps waiting items quietly held.
   - **Exit `>= 2`, spawn error, or timeout (probe broken):** updates `last_probe_status = "error"`, appends `drain.condition-probe-failed` (registered in [`events.go`](../../tools/tillr-drain/internal/storelog/events.go) and [`contract.json`](../../tools/tillr/eventcontract/contract.json)), pauses periodic polling on that broken probe until settings reload or manual `probe-conditions`, and shifts the items' hold reason to `condition-probe-failed: <key>` so the broken check is diagnosed and repaired rather than polled blindly.
5. **Consistency with [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) and [`OQ-TW2`](./tillr-watch.md#OQ-TW2).** Principle 11 forbids blind worker retry/cooldown loops that re-run failing agents hoping an unmeasured fault clears on its own, and [`OQ-TW2`](./tillr-watch.md#OQ-TW2) forbids watch rules from running hidden remedies. A condition probe never re-runs a worker while the condition is `1` and mutates nothing on the host; it evaluates the exact named predicate and records a `condition.cleared` clearing event once that predicate returns `0`. Whether periodic probes are enabled (`A`), restricted to hold-entry and explicit CLI calls (`B`), or disallowed (`C`) awaits the owner's ruling in [`OQ-OC2`](#OQ-OC2).

---

## 4. Mover Classification and Watch Routing

### 4.1 Mover-true `holdrules` rows under Landing Principles 13 and 16 (`D-OC5` and [`OQ-OC3`](#OQ-OC3))

[Landing Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) requires every held state to name a mover that can actually act without an unscheduled nudge, and [Landing Principle 16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr) requires unattended loops not to strand work on an `"operator"` label when no operating session is watching.

[`constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) (re-exported by `tools/tillr-drain/drain/`) adds three reason constants registered in `GeneralHolds` in [`definition.go`](../../tools/tillr-drain/internal/docintake/definition.go) (bridged via [`docintake_bridge.go`](../../tools/tillr-drain/drain/docintake_bridge.go), usable in both `git-landing` and non-landing definitions), and [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) registers their prefix rules (`For(reason)` already resolves `<prefix>: <detail>` keys) (**designer's decision [`D-OC5`](#D-OC5); owner may overturn**, with the unprobed mover open in [`OQ-OC3`](#OQ-OC3)):

| Hold reason (`WhyRow.Reason`) | When planner selects it | `holdrules.Class` | `holdrules.Where` | `holdrules.Mover` | Why the named mover can act ([Landing Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)) |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `condition-wait-probed: <key>` | Item waits on `<key>`, `[conditions."<key>"].probe` is declared, and `last_probe_status != "error"` | `"waits on the loop"` | `"condition"` | `"drain"` | `tillr-drain` actively runs the declared probe while `waiters > 0` and calls `AnswerCondition` automatically on exit `0`. |
| `condition-wait: <key>` | Item waits on `<key>` and no probe is declared in [`.tillr.toml`](../../.tillr.toml) | `"needs you"` *(under [`OQ-OC3`](#OQ-OC3) leaning A)* | `"condition"` | `"owner"` *(under [`OQ-OC3`](#OQ-OC3) leaning A)* | Paired with one deduplicated `condition-unprobed-open` watch episode per `condition_key` so the owner (or an attached operating session via `answer-condition`) is notified once and can supply the resource and answer. |
| `condition-probe-failed: <key>` | Item waits on `<key>` and its declared probe exited `>= 2`, failed to spawn, or timed out | `"needs a cause"` | `"condition"` | `"triage"` | Opens one `condition-probe-failed` watch episode routed to `triage` ([`tillr-alert-triage-seat.md`](./tillr-alert-triage-seat.md), falling upward via [`D-AT14`](./tillr-alert-triage-seat.md#D-AT14) when `triage` cannot accept) to file/repair the broken probe. |

**Deduplicated watch episodes per condition, never per item.** If ten items stop on `"models present"`, `tools/tillr-watch/rules/` opens **one** episode keyed by `condition_key = "models present"` (not ten episodes), and auto-resolves that episode when `condition.cleared` lands or the last waiting item drops its wait.

---

## 5. Grouping Under the Condition Name in `why` and `waiting`

### 5.1 `tillr drain why` text, single-item, and `--json` faces (`D-OC7`)

[Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report) forbids hiding parked items from the queue table, while the 2026-11-27 incident showed that scattering four items waiting on `"models present"` across unrelated lines hides that one shared condition holds them all. `tillr drain why` ([`why.go`](../../tools/tillr-drain/why.go) and [`drain/why.go`](../../tools/tillr-drain/drain/why.go)) satisfies both requirements together (**designer's decision [`D-OC7`](#D-OC7); owner may overturn**):

1. **Per-item table rows stay complete.** Every held item remains in `WhyAnswer.Rows` at its queue place, with `TableReason()` showing `condition-wait: models present` (or `condition-wait-probed: models present` / `condition-probe-failed: models present`) and `WhyRow.ConditionWaits []ConditionWaitRef` (`json:"condition_waits,omitempty"`).
2. **Condition group section lists all waiting items under each condition's name.** Whenever one or more open items wait on an outside condition, `WhyAnswer.Conditions []ConditionHoldGroup` (`json:"conditions,omitempty"`) carries one group per active `condition_key` (sorted by `condition_key`, with `Items` ordered by queue rank), and `whyFace` prints a `conditions:` section directly below the item table and above `lanes:`:

```text
1	item-request-a1b2c3d4e5	held	condition-wait: models present	owner
2	item-request-f6a7b8c9d0	held	condition-wait: models present	owner
conditions:
  models present (2 waiting; mover: owner; clear: tillr drain answer-condition --store .tillr/state.db --condition "models present" --by <who> --why <fact>)
    1	item-request-a1b2c3d4e5	worker-obstacle	/opt/models/qwen-7b.gguf is absent on this host
    2	item-request-f6a7b8c9d0	request	needs /opt/models/qwen-7b.gguf on local disk
lanes (store): lane-1, lane-2
2 items: 2 held (2 needs you)
```

When a probe is configured, the condition header shows the probe status instead of the manual answer hint (`models present (2 waiting; mover: drain; probe: absent 14s ago, every 60s)`).
3. **Single-item `tillr drain why <item-id>`** prints the item's `condition_waits`, names any sibling items waiting under the same condition (`also waiting on "models present": item-request-f6a7b8c9d0`), and prints the exact one-line `tillr drain answer-condition` command.
4. **`tillr view waiting` and Observatory parity.** Because `tillr view waiting` ([`waiting.go`](../../tools/tillr-view/waiting.go)) reads `tillr drain why --json` stamp-checked via `siblings.go`, `waitingFace` renders the same `Conditions` groups in terminal and HTTP JSON responses without duplicating planner state rules.

```go
type ConditionHoldGroup struct {
	ConditionKey    string            `json:"condition_key"`
	Label           string            `json:"label"`
	HoldReason      string            `json:"hold_reason"`
	Class           string            `json:"class"`
	Mover           string            `json:"mover"`
	ProbeConfigured bool              `json:"probe_configured"`
	LastProbeStatus string            `json:"last_probe_status,omitempty"`
	LastProbeAt     string            `json:"last_probe_at,omitempty"`
	ClearCommand    string            `json:"clear_command"`
	Items           []ConditionWaiter `json:"items"`
}

type ConditionWaiter struct {
	Place      int    `json:"place,omitempty"`
	ItemID     string `json:"item_id"`
	Document   string `json:"document,omitempty"`
	Source     string `json:"source"`
	HeldRunID  string `json:"held_run_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}
```

---

## 6. Failure Modes and Edge Cases

- **One item waiting on two outside conditions.** `item_condition_waits` has `PRIMARY KEY (item_id, condition_key)`. If `item-a` waits on both `"models present"` and `"gpu driver loaded"`, `item-a` appears under **both** condition groups in `tillr drain why`. Answering `"models present"` deletes only the `"models present"` row; `item-a` remains held on `"gpu driver loaded"` until that second condition is also cleared, and `item.wait-released` is emitted once the item's **last** condition wait naming `held_run_id` clears so `p.latest[itemID]` is acquitted at the moment the item actually becomes runnable.
- **Worker committed partial work before stopping on `OBSTACLE: condition`.** When `recordObstacleHold` settles `ObstacleCondition` on a lane whose `headSHA != baseSHA`, it records the lane/head reference alongside `held_run_id` (matching `RetryCandidate` handling in [`plan.go`](../../tools/tillr-drain/drain/plan.go)) so releasing the condition resumes or replays from the worker's saved progress rather than discarding committed work silently.
- **Terminal or closed items.** `WaitCondition` refuses terminal (`landed`, `closed`, `abandoned`, `deleted`) items with `record.ExitUsage`, and `item.SetState` closing or abandoning an item deletes any remaining `item_condition_waits` rows for that item in the same transaction so closed items never linger in `WhyAnswer.Conditions` or keep a condition probe polling (`waiters > 0`).
- **Queue rescue active at the time of release.** If [queue rescue mode](./tillr-queue-rescue.md) is active when `"models present"` clears, `AnswerCondition` still clears the condition waits, and non-admitted items smoothly transition from `condition-wait: models present` to `queue-rescue` hold without losing their release.

---

## 7. Verification and End-to-End Test Specification

Every build slice ships automated Go tests in the same commit ([`D-OC8`](#D-OC8), **designer's decision; owner may overturn**):

1. **`TestOutsideConditionHoldAndSingleAnswerReleasesBothItems` (`tools/tillr-drain/internal/conditionhold/conditionhold_test.go` and planner integration in `tools/tillr-drain/drain/`):**
   - Files two independent open items (`item-a` at rank 1 and `item-b` at rank 2) with **zero** `item_deps` edges between them.
   - Places `item-a` onto `"models present"` via `item.WaitCondition` (`source = "request"`) and settles `item-b` from a finished worker run reporting `OBSTACLE: condition` with `CONDITION: "  Models  Present "` (`source = "worker-obstacle"`, `held_run_id = runB`), pinning canonical key normalization onto `"models present"`.
   - Calls `Why` (`drain.Why`) and asserts:
     - Both `item-a` and `item-b` hold with `Reason == "condition-wait: models present"`,
     - `answer.Conditions` contains exactly one `ConditionHoldGroup` with `ConditionKey == "models present"` and `Items == [item-a, item-b]` in queue order.
   - Records **one** condition answer via `item.AnswerCondition(ctx, tx, AnswerConditionRequest{Condition: "models present", By: "owner", Why: "placed /opt/models/qwen-7b.gguf"})` — running **zero** per-item `AuthorizeRetry`, `SetState`, or `SetDeps` calls.
   - Calls `Plan` and `Why` on the next pass and asserts:
     - `answer.Conditions` is empty,
     - Both `item-a` and `item-b` leave the hold (`ActionDispatch` when two lanes are offered; `item-a` `ActionDispatch` and `item-b` `ActionHold` on `agent-limit` when one lane is offered, proving normal queue ordering and full run acquittal on `runB`).
2. **`TestCLIOutsideConditionWhyAndSingleAnswer` (`tools/tillr-drain/why_condition_test.go`):**
   - Exercises the compiled CLI faces end-to-end: holds two items on `"models present"`, runs `tillr drain why --store <store>` (text and `--json`) asserting both items are listed under `models present`, runs one `tillr drain answer-condition --store <store> --condition "models present" --by owner --why "weights present"`, and asserts a subsequent `tillr drain why` shows both items out of the hold with zero per-item commands.
3. **`TestConditionProbeLifecycle` (`tools/tillr-drain/internal/conditionhold/probe_test.go`, gated on [`OQ-OC2`](#OQ-OC2)):**
   - Verifies zero probe invocations when `waiters == 0`, hold retention on exit `1`, atomic multi-item release on exit `0`, and transition to `condition-probe-failed: <key>` (`mover = "triage"`) with polling paused on exit `2` or timeout.
4. **Architectural and rule-table invariants:**
   - `TestEveryReasonConstantHasAHoldRule` in [`hold_rules_test.go`](../../tools/tillr-drain/drain/hold_rules_test.go) and `TestWaitingEveryDrainReasonHasARule` in [`waiting_internal_test.go`](../../tools/tillr-view/waiting_internal_test.go) pin `ReasonConditionWait`, `ReasonConditionWaitProbed`, and `ReasonConditionProbeFailed`.
   - `TestArchitecture` in [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go) pins zero new non-bridge files in `tools/tillr-drain/drain/` and unchanged `struct Loop` field/mutex ceilings.

---

## 8. Build Slices, Non-Goals, and Alternatives

### 8.1 Build slices (`D-OC9`)

The build splits into four small slices that each compile, pass tests, and land alone (**designer's decision [`D-OC9`](#D-OC9); owner may overturn**):

1. **Slice 1 — Store model, key normalization, hand/filing/plan waits, and single-answer release (`tools/tillr-item`, `tools/tillr-drain/internal/conditionhold/`).** Ships `outside_conditions` and `item_condition_waits` in `tools/tillr-item/item/condition_waits.go`, `NormalizeConditionKey`, `tillr item request --wait-condition`, `tillr item wait-condition`, `item.AnswerCondition` / `tillr drain answer-condition`, planner hold/acquittal mechanics, and the store/planner assertions of `TestOutsideConditionHoldAndSingleAnswerReleasesBothItems`. Pure store and planner engineering detail; waits on no open question once placed on [the roadmap](../tillr/roadmap.md) ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)).
2. **Slice 2 — Grouped `why` / `waiting` output, unprobed mover rule, and deduplicated watch notice (`tools/tillr-drain`, `tools/tillr-view`, `tools/tillr-watch`).** Ships `ReasonConditionWait` in [`constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), `GeneralHolds` in [`definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`hold-reasons.txt`](../../tools/tillr-drain/contract/names/hold-reasons.txt), and [`hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), grouped `Conditions` output in `tillr drain why` and `tillr view waiting`, `TestCLIOutsideConditionWhyAndSingleAnswer`, and the `condition-unprobed-open` watch rule. Waits on [`OQ-OC3`](#OQ-OC3).
3. **Slice 3 — Structured worker `OBSTACLE: condition` (`tools/tillr-run`, `tools/tillr-drain`).** Ships `ObstacleCondition` across `pi`, `claude`, and `native` ending adapters plus `recordObstacleHold` settlement in `tools/tillr-drain/internal/conditionhold/`. Waits on [`OQ-OC1`](#OQ-OC1).
4. **Slice 4 — Repository-declared condition probes (`tools/tillr/settings`, `tools/tillr-drain`, `tools/tillr-watch`).** Ships `[conditions."<key>"]` in [`settings.go`](../../tools/tillr/settings/settings.go), `tillr drain probe-conditions`, loop probe scheduling while `waiters > 0`, `ReasonConditionWaitProbed` / `ReasonConditionProbeFailed`, `condition-probe-failed` watch rule, and `TestConditionProbeLifecycle`. Waits on [`OQ-OC2`](#OQ-OC2).

### 8.2 What this design does not do

- Does **not** execute provisioning or remedy scripts to install missing resources automatically ([`OQ-TW2`](./tillr-watch.md#OQ-TW2)).
- Does **not** replace `<doc>#<OQ>` question holds ([`tillr-per-step-question-holds.md`](./tillr-per-step-question-holds.md)) or `item_deps` (`blocked_by` / `after`) between items whose code changes genuinely depend on one another.
- Does **not** allow lane workers to supply shell commands or probe binaries from inside a worktree.

### 8.3 Alternatives considered and rejected

1. **Auto-creating a synthetic placeholder `item-condition-<slug>` and wiring `blocked_by` edges to it.** *Rejected:* pollutes item counts, roadmap/status rollups, and request provenance with fake items that have no deliverable or commit, and fails to re-arm cleanly if the outside resource disappears again after the synthetic item is closed.
2. **Clustering free-text `OBSTACLE: owner` / `OBSTACLE: tooling` descriptions by substring or LLM similarity.** *Rejected:* non-deterministic, violates the explicit-claim rule (`NormalizeConditionKey`), and mixes repository bugs (`tooling`) or product questions (`owner`) with outside environment waits.
3. **Extending `tillr drain retry` with `--matching <substring>` to batch-create `retries` rows.** *Rejected:* leaves items ungrouped in `tillr drain why` while held, cannot hold newly filed items before their first run, and treats an outside wait release as an operator retry of a failed run rather than a `wait-released` acquittal.

---

## Open Questions

1. 💬 **OQ-OC1: Who may mint a condition name from a worker obstacle?**

   Filing (`tillr item request`), companion plans, and `tillr item wait-condition` are written by the owner or operating session. When a lane worker stops with `OBSTACLE: condition`, should it be allowed to mint a brand-new condition name on its own, or only attach to known ones?

   - **A:** Any valid short key (`NormalizeConditionKey`) from a worker creates or joins that condition immediately.
   - **B:** Workers attach immediately to conditions declared in [`.tillr.toml`](../../.tillr.toml) `[conditions]` or already open in `outside_conditions`; an undeclared worker-proposed key routes to `triage` (escalating if unsure) to confirm or rename before holding.
   - **C:** Workers may cite **only** conditions pre-declared in [`.tillr.toml`](../../.tillr.toml); undeclared names return `RefusalNoOp` to the worker.

   <!-- vantage: question id=OQ-OC1 leaning="B — workers may cite conditions declared in .tillr.toml or already open in outside_conditions, while undeclared names route through triage (or owner) before minting a shared key, preventing worker typos or ordinary code bugs from inventing ad-hoc holds." -->

   _Leaning:_ B — declared and already-open condition names attach with zero friction, while gating brand-new worker-invented names through `triage` catches typos (`"model present"` vs. `"models present"`) and stops a confused worker from parking itself on an imaginary outside resource.

   **Answer:**

   > _(empty — fill in when decided)_

2. 💬 **OQ-OC2: Should `.tillr.toml` allow shell-less condition probes, and when may they run?**

   A repository-declared `argv` probe (for example, checking `/opt/models` on disk) lets an unattended drain resume automatically as soon as an outside download or mount finishes, with zero probes running when `waiters == 0`. How much probe automation do you want?

   - **A:** Allow shell-less `argv` probes in [`.tillr.toml`](../../.tillr.toml) `[conditions."<key>"]`, running once on hold entry, on explicit `tillr drain probe-conditions`, and every `interval` (`>= 10s`, default `60s`) while `waiters > 0`.
   - **B:** Allow declared shell-less `argv` probes only on hold entry and explicit `tillr drain probe-conditions` calls, with no periodic loop timer.
   - **C:** Forbid condition probes; clear outside conditions exclusively via `tillr drain answer-condition`.

   <!-- vantage: question id=OQ-OC2 leaning="A — allow repository-declared shell-less argv probes in .tillr.toml that run once on hold entry and on a bounded interval (>= 10s, default 60s) strictly while at least one open item waits on the condition." -->

   _Leaning:_ A — running a read-only, shell-less `argv` check from tracked [`.tillr.toml`](../../.tillr.toml) strictly while `waiters > 0` eliminates manual babysitting for long downloads or external jobs without violating [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) or [`OQ-TW2`](./tillr-watch.md#OQ-TW2).

   **Answer:**

   > _(empty — fill in when decided)_

3. 💬 **OQ-OC3: Who is the named mover when an open condition has no declared probe?**

   Under [Landing Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) and [Landing Principle 16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr), a probed condition truthfully names `mover = "drain"`, and a broken probe names `mover = "triage"`. When a condition has **no** probe in [`.tillr.toml`](../../.tillr.toml), who should [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) name as mover?

   - **A:** `Mover: "owner"` (`Class: "needs you"`), opening one deduplicated watch notice per `condition_key` (which an attached operating session may also answer via `tillr drain answer-condition` if it placed or verified the outside resource).
   - **B:** `Mover: "triage"` first (`Class: "needs a cause"`), running one read-only `triage` check per newly opened unprobed condition to verify nothing inside the repo can satisfy or probe it, then escalating to `operator-session` / `owner` ([`D-AT8`](./tillr-alert-triage-seat.md#D-AT8)).
   - **C:** `Mover: "operator"` (`Class: "needs a cause"`) while an operating session holds `<store>.watch-attached`, switching to `"owner"` (`Class: "needs you"`) whenever no operating session is attached.

   <!-- vantage: question id=OQ-OC3 leaning="A — record mover 'owner' (class 'needs you') in holdrules and emit one deduplicated watch notice per condition_key, while still allowing an attached operating session to clear the hold via answer-condition when it verifies the resource arrived." -->

   _Leaning:_ A — an unprobed outside resource (missing hardware, credentials, or large host weights) almost always requires human/host action outside the repository, so naming `"owner"` in `holdrules` is honest even on an unattended loop while still letting an attached whale clear it with a [clearing fact](./operator-decisions-inside-tillr.md#54-a-fault-cleared-and-an-item-whose-fault-returned).

   **Answer:**

   > _(empty — fill in when decided)_

---

## Decision Ledger

Every row below is **the designer's decision (from an operator request), not an owner ruling**, and the owner may overturn any of them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

| ID | Decision & Provenance | Date & Actor | Where | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-OC1"></a>[`D-OC1`](#D-OC1) | **Designer's decision (from an operator request); the owner may overturn this.** Normalize short condition names via `item.NormalizeConditionKey` (`1..64` runes, `^[a-z0-9][a-z0-9 _./:-]*$`, collapsed spaces, lowercase key + preserved display label, forbidding `#`, `*`, and `item:`) and store state in `outside_conditions` and `item_condition_waits` inside `tools/tillr-item/item/condition_waits.go` while keeping items in `items.state = 'queued'`. **Rejected:** hashing free-text obstacle prose or creating synthetic blocker items. | 2026-11-30, designer, from an operator request | [§2.1](#21-canonical-condition-key-and-store-schema-d-oc1), [§8.3](#83-alternatives-considered-and-rejected) | No |
| <a id="D-OC2"></a>[`D-OC2`](#D-OC2) | **Designer's decision (from an operator request); the owner may overturn this.** Accept condition waits from four `source` channels (`'request'` on `tillr item request`, `'plan'` in `<topic>-plan.md` sync, `'hand'` via `tillr item wait-condition`, and `'worker-obstacle'` via structured `ObstacleCondition = "condition"` carrying `CONDITION`, `MISSING`, `EVIDENCE`), subject to [`OQ-OC1`](#OQ-OC1) for worker-named keys. **Rejected:** overloading `ObstacleTooling` or parsing condition keys out of free-text `QUESTION` / `MISSING` fields. | 2026-11-30, designer, from an operator request | [§2.2](#22-who-may-declare-a-condition-wait-d-oc2-and-oq-oc1) | No |
| <a id="D-OC3"></a>[`D-OC3`](#D-OC3) | **Designer's decision (from an operator request); the owner may overturn this.** `item.AnswerCondition` (`tillr drain answer-condition` / `tillr item answer-condition`) increments `cleared_epoch`, appends `condition.cleared`, deletes all `item_condition_waits` rows for `condition_key`, and appends `item.wait-released` (`Blocker: "condition:" + key`, `RunID: held_run_id`) in one `store.WriteTx`, releasing every waiting item into normal queue ordering with zero `item_deps` edges and zero per-item `tillr drain retry` calls, while refusing unknown/idle keys by default and re-arming cleanly on recurrence. **Rejected:** `tillr drain retry --matching` batch retries. | 2026-11-30, designer, from an operator request | [§3.1](#31-one-condition-level-answer-releases-all-waiting-items-d-oc3), [§8.3](#83-alternatives-considered-and-rejected) | No |
| <a id="D-OC4"></a>[`D-OC4`](#D-OC4) | **Designer's decision (from an operator request); the owner may overturn this.** Gate optional repository-declared probes on [`OQ-OC2`](#OQ-OC2): `[conditions."<key>"]` in [`.tillr.toml`](../../.tillr.toml) declares a read-only shell-less `argv` command run only while `waiters > 0` (on hold entry, `tillr drain probe-conditions`, and bounded `interval >= 10s`), where exit `0` calls `AnswerCondition`, exit `1` keeps the hold, and exit `>= 2` / timeout pauses polling and marks `condition-probe-failed: <key>`. **Rejected:** shell command strings, worker-supplied probes, and polling when `waiters == 0`. | 2026-11-30, designer, from an operator request | [§3.2](#32-optional-repository-declared-condition-probes-d-oc4-and-oq-oc2) | No |
| <a id="D-OC5"></a>[`D-OC5`](#D-OC5) | **Designer's decision (from an operator request); the owner may overturn this.** Register `ReasonConditionWaitProbed` (`"waits on the loop"` / `"drain"`), `ReasonConditionWait` (mover governed by [`OQ-OC3`](#OQ-OC3), leaning `"needs you"` / `"owner"`), and `ReasonConditionProbeFailed` (`"needs a cause"` / `"triage"`) in [`constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), `GeneralHolds` in [`definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), and [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), paired with one deduplicated `tillr-watch` episode per `condition_key` rather than per item. **Rejected:** naming an un-alerted `"operator"` that may be absent on an unattended loop. | 2026-11-30, designer, from an operator request | [§4.1](#41-mover-true-holdrules-rows-under-landing-principles-13-and-16-d-oc5-and-oq-oc3) | No |
| <a id="D-OC6"></a>[`D-OC6`](#D-OC6) | **Designer's decision (from an operator request); the owner may overturn this.** Keep `item_condition_waits` orthogonal to `item_question_waits` (`<doc>#<OQ>` Markdown rulings) and `item_deps` (`blocked_by` / `after` item edges), evaluating condition waits in `planner.decide` before lane/backend allocation with deterministic primary hold precedence (`blocked_by` -> `question-open` -> `condition-wait*` -> `obstacle-*`) while still listing every waiting item under its condition group in `why`. **Rejected:** encoding shared outside resources as item-to-item `blocked_by` chains. | 2026-11-30, designer, from an operator request | [§1.2](#12-relation-to-question-holds-item-dependencies-and-trunk-obstacles-d-oc6) | No |
| <a id="D-OC7"></a>[`D-OC7`](#D-OC7) | **Designer's decision (from an operator request); the owner may overturn this.** Extend `drain.WhyAnswer` with `Conditions []ConditionHoldGroup` and `WhyRow.ConditionWaits` so `tillr drain why` (text, single-item, and `--json`) and `tillr view waiting` keep every parked item in `Rows` ([Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)) and also list all items waiting on each condition together under that condition's name in queue order with its mover and clear/probe status. **Rejected:** hiding per-item rows or omitting a grouped per-condition section. | 2026-11-30, designer, from an operator request | [§5.1](#51-tillr-drain-why-text-single-item-and---json-faces-d-oc7) | No |
| <a id="D-OC8"></a>[`D-OC8`](#D-OC8) | **Designer's decision (from an operator request); the owner may overturn this.** Pin the two-item shared-condition hold, `tillr drain why` condition-group listing, single-answer multi-item release with zero per-item commands, normal queue dispatch order, probe exit codes, `holdrules` coverage, and `TestArchitecture` ceilings in `TestOutsideConditionHoldAndSingleAnswerReleasesBothItems`, `TestCLIOutsideConditionWhyAndSingleAnswer`, and `TestConditionProbeLifecycle`. **Rejected:** testing store helpers without planner and `why` CLI assertions. | 2026-11-30, designer, from an operator request | [§7](#7-verification-and-end-to-end-test-specification) | No |
| <a id="D-OC9"></a>[`D-OC9`](#D-OC9) | **Designer's decision (from an operator request); the owner may overturn this.** Place Drain-side logic in `tools/tillr-drain/internal/conditionhold/` (`// tillr-arch: layer=0`) bridged through `<= 10`-line wrappers in `condition_bridge.go` with zero new `Loop` fields/mutexes, and deliver in the four slices of [§8.1](#81-build-slices-d-oc9). **Rejected:** adding new domain files or fields directly to `tools/tillr-drain/drain/` (`TestArchitecture`). | 2026-11-30, designer, from an operator request | [§1.3](#13-module-and-testarchitecture-boundaries), [§8.1](#81-build-slices-d-oc9) | No |
