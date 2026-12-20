---
title: "An item names a tracked checklist, and each required step becomes a criterion at filing"
status: accepted
stage: DECIDED
updated: 2026-12-19
tags:
  - tillr
  - item
  - request
  - criteria
  - verify
  - design
summary: "Lets a filed item name one or more tracked checklists under config/tillr/checklists/<name>.json. Each checklist is a harness-independent JSON list of checkable statements read before the store transaction opens, refused deterministically if missing or invalid, and copied at filing into item_criteria under a bounded checklist budget separate from the four filer --criterion slots so tillr item show and the verify seat judge each step like any other criterion."
next: "Build remaining tasks ic3–ic4 of tillr-item-checklists-plan.md (ic1 landed in ba9b8cd4, ic2 in 08eb9f5b, and ic5 landed in 3841c332 and is cancelled as already built in the companion plan; all remaining tasks are unblocked after OQ-IC1 was settled as Option A under the open-question gate)."
depends-on:
  - ../reference/criterion-repair.md
  - ../reference/criterion-repair.md#1-the-invariant-the-freeze-protects
  - ../reference/tillr-request-amendment.md
  - ../reference/tillr-request-amendment.md#13-what-an-amendment-may-not-do
  - ./tillr-intake-paths.md
  - ./tillr-intake-paths.md#1-the-shape-every-door-ends-in
  - ../reference/tillr-worker-outside-work.md
  - ../reference/tillr-per-step-question-holds.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ./landing-principles.md
  - ../reference/authority-not-approval.md
  - ../reference/tillr-store-contention.md
  - ../tillr/decision-provenance-review.md#OQ-PR8
  - ../tillr/decision-provenance-review.md#6-how-this-stops-happening
vantage:
  status-chip: true
---

# An item names a tracked checklist, and each required step becomes a criterion at filing

**Status:** 2026-12-03. Partially built on `main`: Slice 1 landed in `ba9b8cd4` (`tools/tillr-item`: `ReadChecklists`, `item_checklist_criteria` DDL, `4 + 8 + 4` criteria budget, `CriterionOrderSQL`/`SortCriteria`, `--checklist` on `tillr item request`, initial `apply` checklists, `show` provenance, fail-closed `criterion-checklist` guard in `RecordAmendment`) and `08eb9f5b` (`tools/gate/workflows.go`: validation of committed `config/tillr/checklists/*.json`), and Slice 3 (`ic5`) landed in `3841c332` (`tools/tillr-item`: permanent `criterion-checklist` lock wording in `amendment.go` and `replace`/`move`/`keep` tests in `checklist_test.go` per [`OQ-IC1`](#OQ-IC1) Option A). Remaining work (`ic3`–`ic4` in [`tillr-item-checklists-plan.md`](./tillr-item-checklists-plan.md)): natural `c<N>` ordering in `tools/tillr-drain` and `tools/tillr-view` (with the helpers in the schema-free `itemmeta` package per [`D-IC6`](#D-IC6)) plus `TestRequestChecklistShowsThreeStepsAndVerifyRefusesUnmetStep` (`ic3`), and worker `OutsideWorkEntry.Checklists` wiring (`ic4`). Every mechanism, file format, copy-at-filing rule, criteria-limit rule, missing-file refusal, named test, and amendment lock below ([`D-IC1`](#D-IC1) through [`D-IC6`](#D-IC6) plus [`OQ-IC1`](#OQ-IC1) in the [Decision Ledger](#decision-ledger)) is recorded as **the designer's decision, not an owner ruling**, which the owner may overturn ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). No open question blocks build.

> **In short.** A repository declares reusable deliverable procedures as tracked JSON files under `config/tillr/checklists/<name>.json`, each holding a list of harness-neutral checkable statements. Naming a checklist when filing an item validates the file before `store.WriteTx`, refuses a missing or malformed file without touching the store, and copies each step into `item_criteria` so `tillr item show` displays it and the `verify` seat refuses any candidate that leaves a step unmet.

**Why it matters.** Observed on 2026-11-27 at 18:37 ET in a consumer repository: a worker filed a follow-up item for a deliverable whose written procedure required two reproduction runs and one scenario run, omitted those runs from the item's criteria, and the deliverable landed with none of the three runs made because the verifier had no criterion to refuse it on.

**The shape.** Tracked checklist declarations under `config/tillr/checklists/<name>.json` ([§2](#2-file-location-naming-and-harness-independent-format)), pre-transaction loading and copy-at-filing into `item_criteria` with recorded checklist provenance ([§3](#3-copy-at-filing-into-item_criteria-versus-read-at-judgment)), separate bounded checklist and filer slots with numeric `c<N>` ordering ([§4](#4-interaction-with-maxrequestcriteria-and-criterion-ordering)), and deterministic pre-lock `checklist-missing` refusal ([§5](#5-refusal-for-a-missing-or-invalid-checklist-file)).

**Cost.** One loader and provenance table (`item_checklist_criteria`) in `tools/tillr-item/item/`, `--checklist <name>` on [`request.go`](../../tools/tillr-item/internal/cli/request.go) plus `checklists` on initial `item.record` and worker follow-up filings, numeric `c<N>` ordering across `item_criteria` readers, and checklist validation under [`workflows.json`](../../tools/gate/checks/workflows.json). Zero extra model turns and zero filesystem reads during `tillr item show` or `verify`.

**Start at** [§2](#2-file-location-naming-and-harness-independent-format) for the file contract and [§3](#3-copy-at-filing-into-item_criteria-versus-read-at-judgment) through [§5](#5-refusal-for-a-missing-or-invalid-checklist-file) for copy-at-filing, `MaxRequestCriteria`, and missing-file refusal.

**Needs your ruling:** None blocking build ([`OQ-IC1`](#OQ-IC1) was pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) to Option A alongside five designer's decisions [`D-IC1`](#D-IC1) to [`D-IC5`](#D-IC5) in the [Decision Ledger](#decision-ledger), any of which the owner may overturn).

**Reads with:** [`tillr-item-checklists-plan.md`](./tillr-item-checklists-plan.md) (companion build plan: `ic1` built in `ba9b8cd4`, `ic2` built in `08eb9f5b`, `ic5` built in `3841c332` and cancelled as already built, `ic3`–`ic4` unblocked with zero open questions), [criterion repair](../reference/criterion-repair.md) (the `P1` freeze invariant and criterion hash binding), [request amendment](../reference/tillr-request-amendment.md) (amendment rules on request criteria), [intake paths](./tillr-intake-paths.md) (one stored item shape across all doors), [worker outside-work filing](../reference/tillr-worker-outside-work.md) (how lane workers name follow-up items), [owed live proof](../reference/tillr-owed-live-proof.md) (live-environment claim classes), and [store contention](../reference/tillr-store-contention.md) (no filesystem I/O inside `WriteTx`).

**Words.** **Item**, **criterion**, **candidate**, **seat**, **verdict**, and **charter** (`definition` in code) keep their definitions in [the vocabulary](./tillr-vocabulary.md#5-the-words) and [authority, not approval](../reference/authority-not-approval.md#terms). **Filed request** and **amendment** keep their definitions in [request amendment](../reference/tillr-request-amendment.md). **Freeze** keeps its definition in [criterion repair](../reference/criterion-repair.md). Three terms are coined here:

- **Checklist** *(coined here)*: a tracked JSON file at `config/tillr/checklists/<name>.json` declaring an ordered list of required, harness-independent checkable statements for a class of deliverable. It is not an agent prompt, skill file, or harness instruction file.
- **Checklist step** *(coined here)*: one entry in a checklist's `steps` array stating an observable outcome and optional `claim_class` that becomes one `item_criteria` row at filing. It is not a shell command or workflow stage.
- **Checklist-derived criterion** *(coined here)*: a stored row in `item_criteria` copied from a checklist step when the item was filed and linked to its source `(checklist_name, checklist_sha256, step_index)` in `item_checklist_criteria`. It is neither one of the four fixed `requestCriteria` nor an ad-hoc `--criterion` typed by the filer.

---

## 1. The 2026-11-27 Gap and Why Existing Inherited Criteria Miss It

On 2026-11-27 at 18:37 ET in a consumer repository, a worker filed a follow-up item for a deliverable whose written procedure requires two reproduction runs and one scenario run. Because the filing worker did not retype those three steps as `--criterion` flags, the item entered the store carrying only the four standard request criteria (`c1`–`c4`) and the filer's summary criterion. The builder skipped all three runs, the `verify` seat judged only the stored `item_criteria` rows (`Loop.judgeCandidate` in [`judge.go`](../../tools/tillr-drain/drain/judge.go)), and the incomplete deliverable landed cleanly.

Neither of today's criterion-supplying paths covers deliverable-specific procedures (`2127d3a570d1`):

| Existing mechanism | Where it lives | What it supplies | Why it misses deliverable procedures |
| :--- | :--- | :--- | :--- |
| **Charter `default_criteria`** | `Definition.DefaultCriteria` in [`definition.go`](../../tools/tillr/definition/definition.go); `ApplyWithReceipt` in [`apply.go`](../../tools/tillr-item/item/apply.go) | Store-wide fallback criteria copied only when `len(payload.Criteria) == 0` | Store-wide rather than per deliverable kind, and skipped on every request because `insertRequest` always supplies `requestCriteria` (`len == 4`) |
| **Fixed `requestCriteria` + `--criterion`** | `requestFace` in [`request.go`](../../tools/tillr-item/internal/cli/request.go); `normalizeRequest` and `insertRequest` in [`item/request.go`](../../tools/tillr-item/item/request.go) | Four universal request rules (`c1`–`c4`) plus up to four strings typed per call | Relies on every human, operator, triage run, or worker follow-up remembering and retyping every procedural step verbatim on each filing |
| **Named tracked checklists (this design)** | `config/tillr/checklists/<name>.json` + `ReadChecklists` in `tools/tillr-item/item/` | Reusable, repository-tracked lists of checkable statements named by slug (`--checklist <name>`) and copied into `item_criteria` at filing | One short name attaches every required step of the procedure, and `verify` judges each step with no harness-specific coupling |

---

## 2. File Location, Naming, and Harness-Independent Format

*Designer's decision ([`D-IC1`](#D-IC1), from an operator request); the owner may overturn this.*

### 2.1 Location and identifier grammar

1. **Repository-relative directory:** Every checklist lives at `config/tillr/checklists/<name>.json` under the operated repository root, beside [`commands.json`](../../config/tillr/commands.json), [`deny-list.json`](../../config/tillr/deny-list.json), [`gate-policy.json`](../../config/tillr/gate-policy.json), and [`request-flaws.json`](../../config/tillr/request-flaws.json).
2. **Slug-only naming (`<name>`):** Callers pass the bare checklist name `<name>`, never a filesystem path or `.json` filename. `<name>` must match `^[a-z][a-z0-9-]{0,62}$` (`1..63` ASCII bytes, matching the `<name>` half of `workflowRefShape` in [`workflow.go`](../../tools/tillr-item/item/workflow.go)). Slashes, backslashes, `..`, leading dots, uppercase letters, whitespace, and `.json` suffixes are rejected as `checklist-name`.
3. **Repository-only resolution and symlink containment:** Unlike `ResolveWorkflowFile` in [`workflow.go`](../../tools/tillr-item/item/workflow.go) (which falls back to `$TILLR_INSTALL_ROOT/workflows` for built-in workflows), `ReadChecklists(root, names)` resolves **only** inside `root` (`<root>/config/tillr/checklists/<name>.json`) and verifies via `filepath.EvalSymlinks` that the resolved file is a regular file inside `root`. When `tillr-drain` settles a filing on behalf of an alert-triage run ([`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)) or a worker outside-work report ([`tillr-worker-outside-work.md` §2.1](../reference/tillr-worker-outside-work.md#21-single-writer-boundary-d-ow2)), `root` is always `l.cfg.Root` (the main repository checkout on trunk), never a lane worktree, so a worker cannot invent an unlanded checklist in its own lane.

### 2.2 Strict JSON schema

Each `config/tillr/checklists/<name>.json` file contains one strict UTF-8 JSON object decoded with case-exact key checking, duplicate-key rejection, unknown-key rejection, and trailing-token rejection (reusing the strict decoding discipline of `Read` and `checkJSONKeys` in [`definition.go`](../../tools/tillr/definition/definition.go)):

```json
{
  "checklist": "deliverable-procedure",
  "version": 1,
  "summary": "Reproduction and scenario runs required before landing this deliverable.",
  "steps": [
    {
      "id": "repro-base",
      "text": "First reproduction run is executed and its command, inputs, and observed result are recorded."
    },
    {
      "id": "repro-repeat",
      "text": "Second independent reproduction run is executed and its command and observed result are recorded."
    },
    {
      "id": "scenario-e2e",
      "text": "One end-to-end scenario run exercising the deliverable passes and its command and output are recorded.",
      "claim_class": "verification-only"
    }
  ]
}
```

Field validation rules:

- **`checklist`** (`string`, required): must equal `<name>` byte-for-byte, so renaming a file without updating its declaration fails loudly rather than silently attaching the wrong procedure.
- **`version`** (`int`, required): must equal `1`.
- **`summary`** (`string`, optional): trimmed single-line human description (`0..300` UTF-8 bytes, no `\r` or `\n`). Stored for display only; never added as a criterion.
- **`steps`** (`[]ChecklistStep`, required): non-empty array of `1..8` entries (`MaxChecklistSteps = 8`). Each entry is an object with:
  - **`id`** (`string`, optional): `^[a-z][a-z0-9-]{0,31}$`, unique within the file when present. Recorded in `item_checklist_criteria.step_id` for auditability while `item_criteria.criterion_id` uses sequential `c<N>` numbering ([§4](#4-interaction-with-maxrequestcriteria-and-criterion-ordering)).
  - **`text`** (`string`, required): trimmed single-line checkable statement, `1..500` UTF-8 bytes, containing no `\r` or `\n` and no literal `{{` template placeholder (matching `normalizeRequest` in [`item/request.go`](../../tools/tillr-item/item/request.go)), and unique after `strings.TrimSpace` within the file.
  - **`claim_class`** (`string`, optional, defaults to `"verification-only"`): validated by `validateClaimClass` in [`claim_class.go`](../../tools/tillr-item/item/claim_class.go) (`"verification-only"`, `"red-gate-triage"`, `"direction"`, `"owner-only"`, and `"live-run"` from [owed live proof](../reference/tillr-owed-live-proof.md)) and checked against `ownerCriterion` in [`claim.go`](../../tools/tillr-item/item/claim.go) so an untyped owner decision fails validation immediately (`owner-criterion-untyped`).

The [`workflows.json`](../../tools/gate/checks/workflows.json) gate check ([`workflows.go`](../../tools/gate/workflows.go), which already triggers on `config/tillr/`) validates every committed `config/tillr/checklists/*.json` file so a malformed checklist cannot land on trunk.

### 2.3 Harness independence and rejected file shapes

| Candidate format / location | Why it was considered | Verdict |
| :--- | :--- | :--- |
| **`config/tillr/checklists/<name>.json` (strict JSON)** | Matches [`commands.json`](../../config/tillr/commands.json), [`deny-list.json`](../../config/tillr/deny-list.json), [`request-flaws.json`](../../config/tillr/request-flaws.json), and [`definition.go`](../../tools/tillr/definition/definition.go); parsed with Go's standard library; carries declarative checkable outcomes and typed `claim_class` readable by any worker or verifier harness (`pi`, `claude`, `codex`, `muse`, `native`). | **Chosen ([`D-IC1`](#D-IC1)).** |
| **Harness instruction files (`AGENTS.md`, `CLAUDE.md`, `.cursor/rules`, `SKILL.md`)** | Already hold prose procedures in some repositories. | **Rejected.** Coupled to specific agent harnesses; mixes imperative prompt coaching, tool names, and context rules with acceptance outcomes, giving `verify` no bounded list of checkable claims. |
| **Tracked Markdown task lists (`docs/checklists/<name>.md` with `- [ ]`)** | Familiar to human readers. | **Rejected.** Nested bullets, multi-line continuations, fenced examples, and prose commentary make step boundaries ambiguous without inventing a custom Markdown subset, and leave no typed field for `version` or `claim_class`. |
| **Arbitrary repository file paths (`--checklist-file path/to/file`)** | Avoids fixing one directory. | **Rejected.** Invites path-traversal checks, accidental references to harness docs or scratch files, and scattered checklist locations across a repository. |

### 2.4 How filing doors name checklists

1. **CLI request door ([`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go)):** `tillr item request` gains repeatable `--checklist <name>`. Repeated names on the same command are deduplicated in first-seen order (matching `--blocked-by`, `--after-item`, and `--alert` in `normalizeRequest` of [`item/request.go`](../../tools/tillr-item/item/request.go)).
2. **Go request struct ([`item/request.go`](../../tools/tillr-item/item/request.go)):** `RequestFiling` gains `Checklists []Checklist` populated by `item.ReadChecklists(root, names)` before `store.WriteTx` opens. Internal callers that construct `RequestFiling` — alert triage ([`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)) and worker `OutsideWorkEntry` (`checklists?: string[]` on [`followups.go`](../../tools/tillr-item/item/followups.go), [`report.go`](../../tools/tillr-run/extract/report.go), [`landing.go`](../../tools/tillr-run/claude/landing.go), [`outside_work.ts`](../../tools/tillr-run/backends/pi/outside_work.ts), and [`settle.go`](../../tools/tillr-drain/internal/outsidework/settle.go); see [`tillr-worker-outside-work.md` §1.1](../reference/tillr-worker-outside-work.md#11-structured-entry-shape-outsideworkentry)) — share the exact same pre-transaction loader and `FileRequest` insertion path, closing the 2026-11-27 worker-followup gap directly.
3. **Structured record door (`applyFace` in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go) and [`apply.go`](../../tools/tillr-item/item/apply.go)):** `tillr item apply` gains `--root <dir>` (default `"."`) and optional `"checklists": ["<name>", ...]` on `item.record` for initial item creation (`!existing`), expanding checklist steps before `DefaultCriteria` fallback runs so non-request items can name the same tracked files ([intake paths §1](./tillr-intake-paths.md#1-the-shape-every-door-ends-in)). Passing `"checklists"` when updating an already-stored item is refused unless its expanded criteria match the stored checklist provenance, preserving [`carryCriteria`](../../tools/tillr-item/item/apply.go).

---

## 3. Copy-at-Filing into `item_criteria` Versus Read-at-Judgment

*Designer's decision ([`D-IC2`](#D-IC2), from an operator request); the owner may overturn this.*

### 3.1 Copy at filing with stored provenance (`D-IC2`)

Checklist steps are **copied into `item_criteria` at filing** and never re-read from the filesystem at judgment or display time:

1. **Materialization in `item_criteria`:** Inside `store.WriteTx`, `insertRequest` (and `ApplyWithReceipt` on initial `item.record` creation) writes every expanded checklist step as a standard row in `item_criteria(item_id, criterion_id, text, state, claim_class)` with `state = ""`.
2. **Recorded provenance (`item_checklist_criteria`):** A companion table registered via `store.RegisterDDL` in `tools/tillr-item/item/checklist.go` records where each checklist-derived criterion came from:

   ```sql
   CREATE TABLE IF NOT EXISTS item_checklist_criteria (
       item_id          TEXT NOT NULL REFERENCES items(item_id),
       criterion_id     TEXT NOT NULL,
       checklist_name   TEXT NOT NULL,
       checklist_sha256 TEXT NOT NULL,
       step_index       INTEGER NOT NULL,
       step_id          TEXT NOT NULL DEFAULT '',
       PRIMARY KEY (item_id, criterion_id),
       FOREIGN KEY (item_id, criterion_id) REFERENCES item_criteria(item_id, criterion_id) ON DELETE CASCADE
   );
   ```

3. **Request idempotency and drift detection (`requestInputHash`):** `requestInputHash` in [`item/request.go`](../../tools/tillr-item/item/request.go) includes the normalized list of `(checklist_name, checklist_sha256)` pairs alongside `Criteria`. Re-filing the identical `Words` and `--checklist` while the checklist file is unchanged returns the existing item idempotently; re-filing the identical `Words` with a different `--checklist` or after `config/tillr/checklists/<name>.json` changed on disk returns `Rejectionf("request-differs", id, ...)`.
4. **Visibility on `tillr item show`:** Because the steps live in `item_criteria`, `readCriteria` in [`show.go`](../../tools/tillr-item/item/show.go) returns them in `criteria` automatically, and `itemPayload` adds `Checklists []AppliedChecklist` (`name`, `sha256`, `criterion_ids`) when `item_checklist_criteria` holds rows for the item (omitted when empty so legacy items stay byte-identical).

### 3.2 Why read-at-judgment is rejected

| Property | Copy-at-filing into `item_criteria` (chosen) | Read-at-judgment from worktree or trunk (rejected) |
| :--- | :--- | :--- |
| **`P1` criterion freeze ([`criterion-repair.md` §1](../reference/criterion-repair.md#1-the-invariant-the-freeze-protects))** | **Preserved.** Once a criterion is stored and later graded, `carryCriteria` in [`apply.go`](../../tools/tillr-item/item/apply.go) freezes `text` and `checkClaimMoves` in [`claim.go`](../../tools/tillr-item/item/claim.go) prevents claim-class weakening. | **Broken.** Editing or deleting `config/tillr/checklists/<name>.json` on trunk (or inside a candidate branch!) changes the bar under a running worker or after verdicts were recorded. |
| **Verdict hash binding (`frozenCriterion` in [`verdict.go`](../../tools/tillr-item/item/verdict.go))** | **Preserved.** `Loop.judgeCandidate` ([`judge.go`](../../tools/tillr-drain/drain/judge.go)) and `RecordVerdict` bind `criterion_hash = CriterionHash(text)` against `item_criteria`. | **Broken.** A trunk edit landing while `verify` is running invalidates `criterion_hash` on `eval.output` or leaves `RecordVerdict` with no stored row to bind against. |
| **Store-self-contained reads (`tillr item show`, `tillr-view`)** | **Preserved.** `show --store <db>` and Observatory read SQLite only, with no `--root` checkout required ([`tillr-store-contention.md`](../reference/tillr-store-contention.md)). | **Broken.** Every `show`, `list`, `why`, and `verify` call would need a Git tree lookup and a fallback rule for renamed or deleted files. |
| **Candidate self-tampering** | **Impossible.** A lane worker cannot alter `item_criteria` in `.tillr/state.db` by editing `config/tillr/checklists/<name>.json` in its candidate commit. | **Vulnerable unless special-cased.** Reading from the candidate worktree would let a worker delete steps from its own checklist; reading from trunk still shifts mid-flight. |

**Consequence of copy-at-filing:** Items already in the queue keep the checklist snapshot copied when they were filed. Edits to `config/tillr/checklists/<name>.json` govern items filed afterwards.

### 3.3 Interaction with request amendment

After a verdict is recorded on a criterion (`state != ""`), `carryCriteria` freezes it regardless of origin, and only [criterion supersession](../reference/criterion-repair.md#2-criterion-supersession-record-and-cli) ([`OQ-CR7`](../reference/criterion-repair.md#OQ-CR7)) may replace it. *Before* any verdict is recorded, `RecordAmendment` in [`amendment.go`](../../tools/tillr-item/item/amendment.go) distinguishes the four standard criteria (`c1`–`c4`, locked to `AmendActionKeep` via `criterion-standard`) from `c5+` filer criteria (which `design` may `replace` or `move`). Under [`OQ-IC1`](#OQ-IC1) (Option A, designer's decision pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn), `RecordAmendment` locks checklist-derived criteria like `c1`–`c4` — consulting `item_checklist_criteria` and refusing non-`keep` actions with `criterion-checklist` — so waiving a tracked checklist step requires editing the checklist on trunk or an owner release.

---

## 4. Interaction with `MaxRequestCriteria` and Criterion Ordering

*Designer's decision ([`D-IC3`](#D-IC3), from an operator request); the owner may overturn this.*

### 4.1 Why sharing the 4-slot filer ceiling fails in practice

In [`item/request.go`](../../tools/tillr-item/item/request.go) today, `len(requestCriteria) == 4` and `MaxRequestCriteria == 8`, leaving at most **four** slots (`MaxRequestCriteria - len(requestCriteria) = 4`) for non-standard criteria, enforced in both `normalizeRequest` and `RecordAmendment` ([`amendment.go`](../../tools/tillr-item/item/amendment.go)).

A 3-step checklist such as `deliverable-procedure` (`4 + 3 = 7 <= 8`) fits inside `8` when filed with zero or one `--criterion`, **but** leaves only **one** `--criterion` slot (`0` slots for a 4-step checklist). A filer naming `deliverable-procedure` plus two task-specific acceptance criteria (`4 + 3 + 2 = 9`) would be rejected as `too-many-criteria`, pushing filers either to pack multiple clauses into one `--criterion` (violating flaw `F6` in [`request-flaws.json`](../../config/tillr/request-flaws.json): *"one criterion holds several testable clauses"*) or to omit `--checklist`. Conversely, exempting checklists with no cap at all would let stacked `--checklist` flags attach dozens of criteria to one item.

### 4.2 Separate bounded budgets (`4` fixed + `8` checklist + `4` filer = `16`)

`normalizeRequest` in [`item/request.go`](../../tools/tillr-item/item/request.go) enforces three explicit bounds:

| Tier | Constant | Bound | Rejection code when exceeded | Purpose |
| :--- | :--- | ---: | :--- | :--- |
| **Standard request criteria** | `len(requestCriteria)` | `4` (`c1`–`c4`) | Fixed in code | Universal scope, verification, no-block, and owner-decision rules |
| **Checklist-derived steps** | `MaxRequestChecklistSteps` | `<= 8` steps across all `--checklist` flags on the request (`MaxChecklistSteps = 8` per file) | `too-many-criteria` (naming `MaxRequestChecklistSteps = 8` and the step count) | Bounds total verifier work while letting a request name one 3–8 step procedure or two concise checklists |
| **Filer `--criterion` flags** | `MaxRequestFilerCriteria` | `<= 4` explicit `--criterion` flags | `too-many-criteria` (unchanged for checklist-free requests: `5` `--criterion` flags still fail) | Preserves the 4-criterion guard against multi-behavior laundry-list requests (`F5`) |
| **Total request criteria** | `MaxRequestCriteria` | `16` (`4 + 8 + 4`) in [`item/request.go`](../../tools/tillr-item/item/request.go) and [`amendment.go`](../../tools/tillr-item/item/amendment.go) | `too-many-criteria` | Hard upper bound on `len(stored)` per request |

**Expansion order and exact-duplicate collapsing:**

1. `insertRequest` orders criteria deterministically as:
   - `c1`–`c4`: the four standard `requestCriteria`;
   - `c5`..`c(4+K)`: the `K` checklist steps, in `--checklist` flag order and each file's `steps` array order, preserving each step's `claim_class`;
   - `c(5+K)`..`c(4+K+M)`: the `M` explicit filer `--criterion` entries (`claim_class = "verification-only"`).
2. If a second checklist step or a filer `--criterion` has trimmed `text` byte-identical to an earlier criterion in the same filing:
   - When one `claim_class` is at least as strict as the other under `checkClaimMove` in [`claim.go`](../../tools/tillr-item/item/claim.go), the duplicate collapses onto the earlier criterion (keeping the stricter `claim_class` and not consuming a second slot).
   - When the two carry incomparable authority classes (`"red-gate-triage"` versus `"direction"` in [`claim.go`](../../tools/tillr-item/item/claim.go)), filing is rejected as `checklist-claim-conflict`.

| Alternative budget rule | Trade-off | Verdict |
| :--- | :--- | :--- |
| **Separate caps: `4` fixed + `<= 8` checklist + `<= 4` filer (`MaxRequestCriteria = 16`)** | Preserves existing 4-flag `--criterion` discipline on every request while giving checklists room without starving task-specific criteria; requires natural `c<N>` ordering for `c10`–`c16`. | **Chosen ([`D-IC3`](#D-IC3)).** |
| **Share unchanged `MaxRequestCriteria = 8` across checklist + filer criteria** | Zero `c10` ordering change, and fits 3 checklist steps + 0–1 `--criterion`, **but** leaves 0–1 task-specific criterion slots whenever a 3–4 step checklist is named, encouraging compound `F6` criteria or skipped checklists. | **Rejected.** |
| **Exempt checklists from `MaxRequestCriteria` with no checklist ceiling** | Never rejects stacked checklists, **but** allows unbounded criterion counts per item, inflating `verify` token spend and refusal loops. | **Rejected.** |

### 4.3 Natural `c<N>` ordering across `item_criteria` readers

When a request carries `10..16` criteria (`c1`..`c10+`), plain SQLite `ORDER BY criterion_id` sorts `"c10"` lexically before `"c2"`. Keeping unpadded `"c1"`..`"c9"` strings preserves backward compatibility with existing stores and tests, while replacing bare `ORDER BY criterion_id` with shared numeric `c<N>` ordering (`item.CriterionOrderSQL` / `item.SortCriteria`: `c<digits>` ordered by integer suffix, followed by non-`c<digits>` IDs such as `"trunk-green"` in lexical order) keeps `c1`..`c16` in exact filing order across `tools/tillr-item` ([`show.go`](../../tools/tillr-item/item/show.go), [`amendment.go`](../../tools/tillr-item/item/amendment.go), [`withdraw.go`](../../tools/tillr-item/item/withdraw.go), [`sync_disabled.go`](../../tools/tillr-item/item/sync_disabled.go)), `tools/tillr-drain` ([`judge.go`](../../tools/tillr-drain/drain/judge.go), [`judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go), [`blocked.go`](../../tools/tillr-drain/drain/blocked.go), [`definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go), [`test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go), [`readmit.go`](../../tools/tillr-drain/internal/runhistory/readmit.go), [`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go), [`settle.go`](../../tools/tillr-drain/internal/amendment/settle.go), [`start_version.go`](../../tools/tillr-drain/internal/docintake/start_version.go), [`icebox.go`](../../tools/tillr-drain/internal/docintake/icebox.go), [`criteria.go`](../../tools/tillr-drain/ownercriteria/criteria.go)), and `tools/tillr-view` ([`serveread.go`](../../tools/tillr-view/serveread.go), [`status_store.go`](../../tools/tillr-view/status_store.go), [`disabled_tests.go`](../../tools/tillr-view/disabled_tests.go), [`serve.go`](../../tools/tillr-view/serve.go)).

#### 4.3.1 Where the ordering helpers live so `tools/tillr-view` can link them

*Designer's decision ([`D-IC6`](#D-IC6), answering an `ic3` build conflict raised on 2026-12-19); the owner may overturn this.*

`tools/tillr-view` reads the item store as an observatory. Every `tools/tillr-item` symbol its production code calls comes from a leaf package (`itemmeta`, `rollup`, `requestmeta`, `docshare`, `intakemeta`, `workflowmeta`), and `TestContractItemExpectations` in [`tools/tillr-view/contract_test.go`](../../tools/tillr-view/contract_test.go) pins those selector uses against the `item-symbol` lines of [`tools/tillr-view/contract/expects`](../../tools/tillr-view/contract/expects) and the lists under [`tools/tillr-item/contract/readers/`](../../tools/tillr-item/contract/readers/). `tools/tillr-view` does also link one schema-registering package: [`watch_tables.go`](../../tools/tillr-view/watch_tables.go) blank-imports `tillr-item/schema`, whose `init()` in [`schema.go`](../../tools/tillr-item/schema/schema.go) registers `ItemDDL` (`store.RegisterDDL("item", ItemDDL)`) and added columns (`store.RegisterColumn`). `ItemDDL` holds the item tables and one migration trigger, `item_owner_claim_migration`, which backfills `item_criteria.claim_class` when a row is inserted into `schema_migrations`. It registers no state machine and no state triggers. It does not link `tillr-item/item`. The package comment of [`itemmeta.go`](../../tools/tillr-item/itemmeta/itemmeta.go) states the leaf rule: *"without registering any schema. Observatory readers must remain safe to link when opening legacy stores."*

What importing `tillr-item/item` would add is its state-machine registration. Its `init()` functions call `statemachine.RegisterMachine("item", "item", …)` in [`item/schema.go`](../../tools/tillr-item/item/schema.go) and `statemachine.RegisterMachine("item-holds", "hold", …)` in [`hold.go`](../../tools/tillr-item/item/hold.go). The generated state triggers (the copy in [`item-store.sql`](../../tools/tillr-item/item/item-store.sql)) raise *"items: a row in a non-reclaimable state cannot be deleted"*. The first `ic3` build that imported `tillr-item/item` into `tools/tillr-view` reported that `TestOwedProofOrderingWatermarkAndLegacyStore` in [`owed_proof_test.go`](../../tools/tillr-view/owed_proof_test.go) passes on its base but then failed on that trigger (the worker's conflict report of 2026-12-19). The DDL that `tillr-item/schema` already registers, including the `item_owner_claim_migration` trigger, is not the cause; the state triggers are.

So the numeric ordering helpers are pure code with no store dependency and move into `itemmeta`:

- `itemmeta.CriterionOrderSQL(col string) string`, `itemmeta.CompareCriterionID(a, b string) int` and `itemmeta.SortCriteria[T any](items []T, id func(T) string)` hold the single implementation, with the same behavior described above.
- `item.CriterionOrderSQL`, `item.CompareCriterionID` and `item.SortCriteria` in [`checklist.go`](../../tools/tillr-item/item/checklist.go) stay as one-line forwarders to the `itemmeta` functions, so existing `tools/tillr-item` and `tools/tillr-drain` callers (which already link `item`) keep calling `item.*` unchanged.
- `tools/tillr-view` calls the `itemmeta` names and never imports `tillr-item/item` in production code. The build adds `CriterionOrderSQL`, `CompareCriterionID` and `SortCriteria` to [`tools/tillr-item/contract/readers/itemmeta.txt`](../../tools/tillr-item/contract/readers/itemmeta.txt) and an `item-symbol itemmeta <Name>` line to [`tools/tillr-view/contract/expects`](../../tools/tillr-view/contract/expects) for each name `tools/tillr-view` uses.
- `tools/tillr-view` tests that pass on the base stay unedited: no test reworks raw inserts or deletes to fit triggers that only a new `item` import would bring.

| Alternative | Trade-off | Verdict |
| :--- | :--- | :--- |
| **Move the helpers into the schema-free `itemmeta` leaf, forward from `item`** | One implementation; `tools/tillr-view` keeps its observatory boundary; `tools/tillr-drain` call sites unchanged. | **Chosen ([`D-IC6`](#D-IC6)).** |
| **Import `tillr-item/item` into `tools/tillr-view`** | Matches the literal `item.*` spelling, **but** links `item`'s `init()` state-machine registration (the `items` and `holds` state triggers) into the observatory, beyond the `tillr-item/schema` DDL it already links (tables, columns and the `item_owner_claim_migration` backfill trigger, with no state triggers), and breaks the base-green `TestOwedProofOrderingWatermarkAndLegacyStore`. | **Rejected.** |
| **Copy the SQL expression into `tools/tillr-view`** | No new export, **but** two copies of one ordering rule that can drift. | **Rejected.** |

---

## 5. Refusal for a Missing or Invalid Checklist File

*Designer's decision ([`D-IC4`](#D-IC4), from an operator request); the owner may overturn this.*

### 5.1 Pre-transaction fail-closed validation (`D-IC4`)

Following `requestFace` in [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) (`ReadDenyList` and `RequestWorkflowCheck` run before `store.Open` and `s.WriteTx`) and [the store contention reference](../reference/tillr-store-contention.md#the-landers-write-boundary):

1. `item.ReadChecklists(*root, checklistNames)` runs **before** opening `.tillr/state.db` or acquiring `s.WriteTx` (`BEGIN IMMEDIATE`).
2. If **any** named checklist is missing, has an invalid name, escapes `root`, or fails schema validation, the command aborts immediately: **no SQLite connection or writer transaction is opened, no item or event is written, and no partial subset of checklists is applied**.
3. Errors are returned through `rejectionOrFailure` in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go), emitting a structured `item.rejected` JSON envelope on stdout and exiting with `record.ExitNegative` (`1`).

| Failure condition | Rejection `code` | Exit code | Required detail in message |
| :--- | :--- | ---: | :--- |
| `<root>/config/tillr/checklists/<name>.json` does not exist (`os.ErrNotExist`) | `checklist-missing` | `1` (`record.ExitNegative`) | Names `<name>` and the exact expected path `config/tillr/checklists/<name>.json` under `root` |
| `<name>` fails `^[a-z][a-z0-9-]{0,62}$`, or the path is a directory or symlink escaping `root` | `checklist-name` | `1` (`record.ExitNegative`) | Names the offending `<name>` and required slug grammar |
| Invalid UTF-8, bad JSON, unknown/duplicate key, `version != 1`, `"checklist" != <name>`, `0` or `> 8` steps, blank/multiline/`{{` `text`, duplicate step, or invalid `claim_class` | `checklist-invalid` (or `owner-criterion-untyped` when `ownerCriterion` matches an untyped step) | `1` (`record.ExitNegative`) | Names `config/tillr/checklists/<name>.json` and the offending field or step index |

**Rejected alternatives for missing files:**

- **Warn on stderr and file the item with only `c1`–`c4`:** Silently recreates the 2026-11-27 defect on any typo in `--checklist`.
- **File the item as `blocked` waiting on a missing checklist:** Pollutes `.tillr/state.db` for a command-line typo that the caller can fix immediately before filing (the same reason `RequestWorkflowCheck` rejects `workflow-missing` before `WriteTx` rather than queuing a broken item).
- **Fall back to `$TILLR_INSTALL_ROOT`:** Checklists encode repository-specific deliverable procedures, not tillr runtime internals; a missing file in `config/tillr/checklists/` is always a refusal.

### 5.2 Behavior when a worker follow-up names a missing checklist

With [worker outside-work filing](../reference/tillr-worker-outside-work.md) built (`OutsideWorkEntry` in [`followups.go`](../../tools/tillr-item/item/followups.go) and [`settle.go`](../../tools/tillr-drain/internal/outsidework/settle.go)) and extended with `checklists?: string[]`:

- On **suspending ending tools** (`land` and `no_change`), pre-park validation runs `item.ReadChecklists(repoRoot, entry.Checklists)` before writing `landing-offer.json` and returns a synchronous tool error (`checklist-missing` / `checklist-name` / `checklist-invalid`) in-turn so the worker corrects the checklist slug immediately without parking.
- On **non-suspending footer runs** (`OUTSIDE-WORK:` before `RESULT: done`, where the worker process has already exited), `tillr-drain` validates against `l.cfg.Root` before `store.WriteTx`; a missing checklist logs `item.outside-work-malformed` and skips that follow-up entry without failing the finished item's own candidate ([Landing Principle 5](./landing-principles.md#5-only-verdicts-charge)).

---

## 6. Verification, Named Tests, and Build Slices

*Designer's decision ([`D-IC5`](#D-IC5), from an operator request); the owner may overturn this.*

### 6.1 Named end-to-end and CLI tests (`D-IC5`)

1. **`TestRequestChecklistShowsThreeStepsAndVerifyRefusesUnmetStep` (`tools/tillr-drain/drain/request_checklist_test.go`, modelled on `TestRequestPlannedVerifyFailReturnsToBuilderSessionAndLands` in [`tools/tillr-drain/drain/request_test.go`](../../tools/tillr-drain/drain/request_test.go)):**
   - **Setup:** Write a tracked 3-step checklist at `<root>/config/tillr/checklists/deliverable-procedure.json` declaring two reproduction-run steps and one scenario-run step. Load it with `item.ReadChecklists(f.root, []string{"deliverable-procedure"})` and file a request via `item.FileRequest` with zero extra `--criterion` flags.
   - **Assertion 1 (`tillr item show` surfaces all three steps as criteria):** Call `item.Show` (and exercise `tillr-item show` in the companion CLI test below). Assert the returned `criteria` slice has `7` entries in exact order: `c1`–`c4` equal `requestCriteria`, and `c5`, `c6`, `c7` carry the exact `text` of the three checklist steps with `state == ""` and `claim_class == "verification-only"`, while `checklists` reports `deliverable-procedure` and its SHA-256 digest covering `["c5","c6","c7"]`.
   - **Assertion 2 (`verify` refuses the candidate when one checklist step is unmet):** Run the loop through the worker step (which commits a candidate on the lane branch) and into the `verify` step. Have the `verify` step read `item_criteria` (verifying `c5`–`c7` appear in the judge brief with their `criterion_hash` values) and write `eval.output` (`JudgeOutput`) with `outcome: "fail"`, marking `c1`–`c6` `"done"` and `c7` (the scenario-run checklist step) `"not-done"` with a structured `gap` finding (`VerdictFinding{Kind: "gap", Case: "scenario run was not executed", Paths: []string{"file:tools/item-a/result.txt"}}`). Assert that:
     1. `tillr-drain` refuses the candidate and appends a `drain.refusal` event with `step == "verify-not-done"` (`RefusalVerifyNotDone` in [`refusal.go`](../../tools/tillr-drain/internal/runhistory/refusal.go));
     2. the candidate does **not** enter the landing gate and `TrunkRef` does **not** advance;
     3. `c7` remains unretired in `item_criteria` (`state == ""`, unfrozen because a refused attempt writes no final criterion verdict) and the unmet `c7` finding is returned to the builder's next turn;
     4. when the resumed builder satisfies `c7` and the next `verify` run marks `c1`–`c7` `"done"` (`outcome: "pass"`), the candidate passes the gate and lands on `TrunkRef` with all seven `item_criteria` rows (`c1`–`c7`) recorded `"done"`.
2. **`TestRequestFaceChecklistShowsStepsAndRejectsMissingFile` ([`tools/tillr-item/request_test.go`](../../tools/tillr-item/request_test.go)):**
   - Runs `tillr-item request --store <db> --root <root> --title "..." --checklist deliverable-procedure` over a 3-step `config/tillr/checklists/deliverable-procedure.json`, then runs `tillr-item show --store <db> <item_id>` and asserts the JSON output lists all three steps in `criteria` (`c5`, `c6`, `c7`).
   - Runs `tillr-item request --store <db> --root <root> --title "..." --checklist missing-procedure`, asserting exit code `1` (`record.ExitNegative`), stdout envelope `"kind":"item.rejected"` with `"code":"checklist-missing"` naming `config/tillr/checklists/missing-procedure.json`, and zero added rows in `items`, `item_criteria`, `request_words`, or `events`.
3. **`TestChecklistValidationAndCriteriaBudget` (`tools/tillr-item/item/checklist_test.go`):**
   - Covers `checklist-name` (`../escape`, `BadUpper`, `foo.json`, symlink outside `root`), `checklist-invalid` (unknown key, duplicate key, `"checklist"` mismatch, `0` steps, `9` steps, multiline `text`, literal `{{` in `text`, invalid `claim_class`, `owner-criterion-untyped`), `requestInputHash` `request-differs` when a checklist's steps change between identical-words filings, `4` fixed + `8` checklist + `4` filer = `16` ordered `c1`..`c16` via `item.Show`, `5` `--criterion` flags without checklists still rejected as `too-many-criteria`, and `RecordAmendment` refusing `replace` and `move` on checklist-derived criteria with `criterion-checklist` while allowing `keep` (locked like `c1`–`c4` per [`OQ-IC1`](#OQ-IC1) Option A).

### 6.2 Build slices under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)

- **Slice 1 (`tools/tillr-item`, `tools/gate`) — built (`ba9b8cd4`, `08eb9f5b`):** Added `ReadChecklists`, `Checklist`, `item_checklist_criteria` DDL, `CriterionOrderSQL` / `SortCriteria`, `MaxRequestChecklistSteps = 8` / `MaxRequestFilerCriteria = 4` / `MaxRequestCriteria = 16`, `--checklist` on `tillr item request`, `"checklists"` on initial `tillr item apply`, `Checklists` provenance on `tillr item show`, fail-closed `criterion-checklist` guard in `RecordAmendment`, [`workflows.go`](../../tools/gate/workflows.go) validation of `config/tillr/checklists/*.json`, `TestRequestFaceChecklistShowsStepsAndRejectsMissingFile`, and `TestChecklistValidationAndCriteriaBudget`.
- **Slice 2 (`tools/tillr-drain`, `tools/tillr-view`, `tools/tillr-run`) — unblocked (`ic3`, `ic4`):** Switch `item_criteria` SQL readers to `item.CriterionOrderSQL` / `item.SortCriteria` in `tools/tillr-drain` and to `itemmeta.CriterionOrderSQL` / `itemmeta.SortCriteria` in `tools/tillr-view` ([`D-IC6`](#D-IC6)), add `TestRequestChecklistShowsThreeStepsAndVerifyRefusesUnmetStep` in `tools/tillr-drain/drain/request_checklist_test.go`, wire `OutsideWorkEntry.Checklists` through [`followups.go`](../../tools/tillr-item/item/followups.go), [`report.go`](../../tools/tillr-run/extract/report.go), [`landing.go`](../../tools/tillr-run/claude/landing.go), [`outside_work.ts`](../../tools/tillr-run/backends/pi/outside_work.ts), and [`settle.go`](../../tools/tillr-drain/internal/outsidework/settle.go) against `l.cfg.Root`, and verify `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes with zero new domain `.go` files in `drain/` and unchanged `struct Loop` ceilings.
- **Slice 3 (`tools/tillr-item`) — built (`3841c332`, `ic5`):** Kept the fail-closed `criterion-checklist` lock in [`amendment.go`](../../tools/tillr-item/item/amendment.go) permanent per [`OQ-IC1`](#OQ-IC1) Option A, replaced its provisional open-question rejection wording, and added `replace`/`move`/`keep` tests in [`checklist_test.go`](../../tools/tillr-item/item/checklist_test.go).

---

## Decision Ledger

Per [`decision-provenance-review.md` Section 6](../tillr/decision-provenance-review.md#6-how-this-stops-happening), zero new owner rulings are claimed in this document, and every row `D-IC1`–`D-IC6` plus [`OQ-IC1`](#OQ-IC1) (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) as standard amendment-invariant engineering) is **the designer's decision (from an operator request), not an owner ruling**, which the owner may overturn.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-IC1"></a>[`OQ-IC1`](#OQ-IC1) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard amendment-invariant engineering; owner may overturn).** Lock checklist-derived criteria like `c1`–`c4` in `RecordAmendment` (`AmendActionKeep` only); waiving a tracked checklist step requires editing the checklist on trunk or an owner release (Option A). | 2026-12-02, designer | [§3](#3-copy-at-filing-into-item_criteria-versus-read-at-judgment) | Built (`ba9b8cd4`: fail-closed `criterion-checklist` lock in `amendment.go`; `3841c332`: permanent lock wording and `replace`/`move`/`keep` tests) |
| <a id="D-IC1"></a>[`D-IC1`](#D-IC1) | **Designer's decision (from an operator request); the owner may overturn this.** Store checklists as repository-tracked, harness-independent strict version-1 JSON files at `config/tillr/checklists/<name>.json` (`<name>` matching `^[a-z][a-z0-9-]{0,62}$`, resolved strictly inside `root` without symlink escape or `$TILLR_INSTALL_ROOT` fallback), containing `"checklist": "<name>"`, `"version": 1`, optional single-line `"summary"`, and `1..8` `"steps"` entries (`"text"` single-line without `{{`, optional `"id"`, optional `"claim_class"` defaulting to `"verification-only"`), named via repeatable `--checklist <name>` on `tillr item request`, `RequestFiling.Checklists`, and initial `item.record` `"checklists"`. **Rejected:** harness instruction files (`AGENTS.md`, `CLAUDE.md`, `SKILL.md`), free-form Markdown `- [ ]` files, and arbitrary file paths. | 2026-11-30, designer, from an operator request | [§2](#2-file-location-naming-and-harness-independent-format) | Partial (`ba9b8cd4`: `ReadChecklists`, CLI `--checklist`, initial `apply`; `08eb9f5b`: `tools/gate/workflows.go` validation; worker `OutsideWorkEntry` remains in `ic4`) |
| <a id="D-IC2"></a>[`D-IC2`](#D-IC2) | **Designer's decision (from an operator request); the owner may overturn this.** Copy checklist steps into `item_criteria` at filing inside `store.WriteTx` (after reading files before `WriteTx`), record per-criterion origin `(checklist_name, checklist_sha256, step_index, step_id)` in `item_checklist_criteria`, include `(checklist_name, checklist_sha256)` in `requestInputHash`, surface `checklists` beside `criteria` on `tillr item show`, and keep `RecordAmendment` fail-closed (`AmendActionKeep` only, `criterion-checklist`; made permanent under [`OQ-IC1`](#OQ-IC1) Option A). **Rejected:** reading checklist files from the worktree or trunk at judgment or `show` time. | 2026-11-30, designer, from an operator request | [§3](#3-copy-at-filing-into-item_criteria-versus-read-at-judgment) | Built (`ba9b8cd4`: `item_checklist_criteria`, copy-at-filing, `requestInputHash`, `show.go`, `amendment.go`; `3841c332`: permanent `criterion-checklist` lock wording and tests) |
| <a id="D-IC3"></a>[`D-IC3`](#D-IC3) | **Designer's decision (from an operator request); the owner may overturn this.** Bound request criteria in three separate tiers — `4` fixed `requestCriteria` (`c1`–`c4`), `MaxRequestChecklistSteps = 8` across named checklists, and `MaxRequestFilerCriteria = 4` explicit `--criterion` flags (`MaxRequestCriteria = 16` total in `request.go` and `amendment.go`) — collapsing exact-duplicate texts with compatible `claim_class` and ordering `c<N>` criteria numerically (`CriterionOrderSQL` / `SortCriteria`) so `c10`–`c16` never sort before `c2` while `c1`–`c9` IDs stay unchanged. **Rejected:** crowding checklist steps into the 4-slot filer `--criterion` cap or leaving checklist criteria unbounded. | 2026-11-30, designer, from an operator request | [§4](#4-interaction-with-maxrequestcriteria-and-criterion-ordering) | Partial (`ba9b8cd4`: `4 + 8 + 4` budget and `tools/tillr-item` `CriterionOrderSQL`/`SortCriteria`; `tools/tillr-drain` and `tools/tillr-view` readers remain in `ic3`) |
| <a id="D-IC6"></a>[`D-IC6`](#D-IC6) | **Designer's decision (answering an `ic3` build conflict); the owner may overturn this.** The pure `c<N>` ordering helpers (`CriterionOrderSQL`, `CompareCriterionID`, `SortCriteria`) live in the schema-free leaf package `tools/tillr-item/itemmeta`, with `item.*` one-line forwarders kept for `tools/tillr-item` and `tools/tillr-drain`; `tools/tillr-view` calls the `itemmeta` names, lists them in its `item-symbol` contract and `readers/itemmeta.txt`, and never links `tillr-item/item` in production code. **Rejected:** importing `tillr-item/item` into `tools/tillr-view` (links the `item` and `item-holds` state-machine triggers registered in `init()`, beyond the `tillr-item/schema` DDL `tools/tillr-view` already links (tables, columns and the `item_owner_claim_migration` backfill trigger), and breaks base-green `TestOwedProofOrderingWatermarkAndLegacyStore`) and copying the SQL expression into `tools/tillr-view`. | 2026-12-19, designer | [§4.3.1](#431-where-the-ordering-helpers-live-so-toolstillr-view-can-link-them) | Not built (`ic3`) |
| <a id="D-IC4"></a>[`D-IC4`](#D-IC4) | **Designer's decision (from an operator request); the owner may overturn this.** Validate all named checklists in `item.ReadChecklists(root, names)` before opening `.tillr/state.db` or `store.WriteTx`, refusing a missing file with `item.rejected` code `checklist-missing` (`record.ExitNegative = 1`) naming `config/tillr/checklists/<name>.json`, an invalid slug or escaping symlink with `checklist-name`, and malformed JSON or step fields with `checklist-invalid`, writing nothing to the store. **Rejected:** warning and dropping missing checklists, queuing blocked items on typos, or falling back to `$TILLR_INSTALL_ROOT`. | 2026-11-30, designer, from an operator request | [§5](#5-refusal-for-a-missing-or-invalid-checklist-file) | Partial (`ba9b8cd4`: pre-transaction `ReadChecklists` and CLI rejections; worker outside-work refusal remains in `ic4`) |
| <a id="D-IC5"></a>[`D-IC5`](#D-IC5) | **Designer's decision (from an operator request); the owner may overturn this.** Pin end-to-end checklist behavior in `TestRequestChecklistShowsThreeStepsAndVerifyRefusesUnmetStep` (`tools/tillr-drain/drain/request_checklist_test.go`), `TestRequestFaceChecklistShowsStepsAndRejectsMissingFile` ([`tools/tillr-item/request_test.go`](../../tools/tillr-item/request_test.go)), and `TestChecklistValidationAndCriteriaBudget` (`tools/tillr-item/item/checklist_test.go`), verifying 3-step `tillr item show` materialization, `verify-not-done` candidate refusal when one checklist step is unmet, and pre-transaction `checklist-missing` rejection. | 2026-11-30, designer, from an operator request | [§6](#6-verification-named-tests-and-build-slices) | Partial (`ba9b8cd4`: `tools/tillr-item` tests; `08eb9f5b`: `tools/gate` tests; `TestRequestChecklistShowsThreeStepsAndVerifyRefusesUnmetStep` remains in `ic3`) |
