---
title: "In-doc audit tracking for designs waiting on owner OQs, and strict non-design folder routing"
status: accepted
stage: DECIDED
updated: 2026-12-03
tags:
  - tillr
  - item
  - drain
  - sync
  - design
  - vantage
  - ephemeral-store
summary: "Adds a mechanical, Vantage-compatible top-level `design-audit` frontmatter stamp (canonical content SHA-256 plus sorted open-question set) so a fresh `tillr item sync` against an empty `.tillr/state.db` creates already-audited `DESIGN` and `PROVISIONAL` documents directly in `blocked` (`waiting_on: owner`) instead of re-dispatching `seat: design`, re-activates automatically when any OQ is answered or the document changes substantively, and tightens `collectRoutedDesigns` to an allowlist-or-`stage:` rule so unstaged `docs/research/`, `docs/examples/`, and `docs/plans/` links do not spawn `item-design-*` items."
next: "Plan and build Slices DA-B1 through DA-B4 (canonical `design-audit` reader/writer, `planDesignMirror` and `SyncDesignLanding` audit-blocked state machine, `tillr-drain` mechanical stamping and `tillr item stamp-audit` backfill CLI, and strict non-design folder routing)."
depends-on:
  - tillr-queue-mirrors-designs.md
  - ../reference/tillr-per-step-question-holds.md
  - provisional-design-docs.md
vantage:
  status-chip: true
---

# In-doc audit tracking for designs waiting on owner OQs, and strict non-design folder routing

**Status:** 2026-12-03. Nothing built yet (verified at `2c5001d4f19c`). `R-DA1` records the owner's 2026-12-02 ruling from the request; `D-DA1` through `D-DA5` in [the Decision Ledger](#decision-ledger) are designer's decisions that the owner may overturn.

> **In short.** Because `.tillr/state.db` is ephemeral, the fact that a `design` audit already ran and parked a `DESIGN` or `PROVISIONAL` document on owner open questions must live in Git, not in the store. A mechanical top-level `design-audit` frontmatter stamp (`content-sha256` plus sorted `open-oqs`) lets a cold `tillr item sync` create already-audited items directly in `blocked` (`waiting_on: owner`) and re-activate them automatically the moment any OQ is answered or the document changes, while an allowlist-or-`stage:` routing rule keeps unstaged `docs/research/`, `docs/examples/`, and `docs/plans/` links out of the `design` queue.

**Why it matters.** Today, clearing `.tillr/state.db` and running `tillr item sync` puts every unparked `DESIGN`, `PROVISIONAL`, `SKETCH`, or unstaged document with open OQs back into `in-queue` on `seat = "design"` — duplicating expensive `design`-seat runs across the whole backlog — and sweeps unstaged `docs/research/`, `docs/examples/`, and `docs/plans/` roadmap links into `item-design-*` items as well.

**The shape.** Three parts:
- a **canonical `design-audit` frontmatter stamp** (`content-sha256`, `open-oqs`, optional `status`) written mechanically by `tillr` and verified by a pure function in [`tools/tillr/docquestions`](../../tools/tillr/docquestions/);
- a **pure sync state transition** in `planDesignMirror` and `SyncDesignLanding` ([`sync_design.go`](../../tools/tillr-item/item/sync_design.go)) that parks fresh-audit items directly in `blocked` (`waiting_on: owner`, `source: "design-audit"`) and unparks them automatically when `content-sha256` or `open-oqs` changes or zero OQs remain;
- a **generic allowlist-or-`stage:` routing rule** in `collectRoutedDesigns` (`[sync] design_dirs` defaulting to `["docs/design/"]`, explicit `stage:` opt-in, `"reference"` link titles, `## Reference` sections, and `planning-actions: none`).

**Cost.** Adds one compact top-level frontmatter key (`design-audit`) to audited frontmatter-bearing designs waiting on owner OQs, one mechanical stamp step in `tillr-drain` and `tillr item stamp-audit`, and requires consumer repositories that keep unstaged RFCs outside `docs/design/` (such as `docs/plans/`) to list those directories in `[sync] design_dirs` or declare `stage:`.

**Start at [§2](#2-the-in-doc-design-audit-stamp-d-da1).**

**Needs your ruling:** None (zero open questions under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); `D-DA1` through `D-DA5` in [the Decision Ledger](#decision-ledger) are designer's decisions that the owner may overturn).

**Reads with:** [the queue mirrors the roadmap's designs](./tillr-queue-mirrors-designs.md) (`item-design-<slug>` mirror invariant), [per-step question holds](../reference/tillr-per-step-question-holds.md) ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) Option B companion-plan task holds and the 2026-12-01 `D-PSH3` routing amendment), [provisional design documents](./provisional-design-docs.md) (`PROVISIONAL` stage and `design-provisional` hold), [landing principles](./landing-principles.md) (why codebase commits do not trigger re-audits), and [queue persistence](../reference/tillr-queue-persistence.md) (what lives in Git versus `.tillr/state.db`).

---

## 1. The 2026-12-02 ruling and what fails on `HEAD`

### 1.1 The owner's ruling (`R-DA1`)

On 2026-12-02, the owner ruled (`R-DA1`):

> *"tillr's store (.tillr/state.db) is supposed to be ephemeral, and re-syncing docs into a fresh store must not re-run the design seat on DESIGN / PROVISIONAL docs that were already audited and are only waiting on owner OQs."*

Standing rulings that constrain the mechanism:
- **Generic, markup-light core ([§2.2 of the operating rulings](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), `D-QM3`):** no hidden `<!-- tillr: … -->` comments in design documents, no language- or repository-specific folder blocklists, and full compatibility with Vantage frontmatter conventions (`vantage:` is reserved for Vantage chrome; top-level frontmatter holds document facts; every changed document passes `uvx vantage-check check --strict`).
- **Per-step question holds ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) Option B):** independent slices of a `DESIGN` document may still plan and build through `<topic>-plan.md` while dependent slices wait on specific open questions.
- **No trunk-proportional re-work ([Landing principles](./landing-principles.md)):** a mechanism whose cost rises with unrelated trunk activity is pointed the wrong way.

### 1.2 What happens on `HEAD` (`2c5001d4f19c`)

Three behaviors in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) and [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) cause the duplicate `design`-seat dispatches and spurious non-design items:

1. **Cold sync always starts open-OQ designs in `in-queue` on `seat: design`.** In `planDesignMirror` (`!exists` branch) and `SyncDesignLanding`, every unparked routed design whose stage role is `open` (`DESIGN`, `PROVISIONAL`, `SKETCH`) or `""` (unstaged) is created in `d.Ready` (`in-queue`) with `Seat: "design"`. Only `parkedOnly` (`## Icebox`) creates a row in `d.Blocked`.
2. **Audit-parked state lives only in `.tillr/state.db`.** When a `design` run finishes auditing a document and parks `item-design-<slug>` waiting on owner OQs (via `blocked` + `waiting_on`, obstacle holds, or prior run state), nothing in Git records that audit. On a fresh store, `openDesignState` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) returns an empty hold whenever `companionPlanCurrent` is `false` (no `DECIDED` companion plan stamped at `<doc>`'s exact blob SHA), so the drain immediately dispatches `seat: design` again across every audited open-OQ document.
3. **Unstaged non-design folders fall through `collectRoutedDesigns`.** Today `collectRoutedDesigns` skips only roadmaps, paired `*-plan.md` files, and unstaged `docs/reference/` pages. Any unstaged document under `docs/research/`, `docs/examples/`, `docs/plans/`, or another consumer folder linked from a mirrored roadmap spawns an `item-design-*` row on `seat: design`.

---

## 2. The in-doc `design-audit` stamp (`D-DA1`)

*Designer's decision; the owner may overturn this.*

### 2.1 Candidate homes evaluated

| Candidate home | Survives cold store rebuild? | Respects `D-QM3` & Vantage frontmatter? | Covers docs without a `DECIDED` `-plan.md` (e.g. `PROVISIONAL`, framing OQs)? | Verdict |
| :--- | :--- | :--- | :--- | :--- |
| **Store-only (`.tillr/state.db`)** | **No** — lost on `rm -rf .tillr` | Yes | Yes | **Rejected:** violates `R-DA1`. |
| **Hidden HTML comment (`<!-- tillr: … -->`)** | Yes | **No** — rejected by `D-QM3` | Yes | **Rejected.** |
| **Companion plan (`<topic>-plan.md`) alone** | Yes | Yes | **No** — forces dummy `-plan.md` files for `PROVISIONAL` docs and framing-OQ designs | **Rejected as sole mechanism** (still honored when present and current; [§3.2](#32-interaction-with-companion-plans-and-per-step-question-holds)). |
| **Top-level YAML frontmatter key `design-audit:` on `<topic>.md`** | **Yes** | **Yes** — passes `vantage-check check --strict` with zero findings; never uses reserved `vantage:` | **Yes** | **Selected (`D-DA1`).** |

### 2.2 Frontmatter schema and canonical digest

A **design-audit stamp** *(coined here)* is an optional top-level YAML mapping named `design-audit` in a frontmatter-bearing design document:

```yaml
---
title: "Example feature design"
status: in-review
stage: DESIGN
design-audit:
  content-sha256: "9b4f2a7c81e04d3a7c1e5b9a2d4f6e8c0a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d"
  open-oqs:
    - OQ-EX1
    - ./upstream.md#OQ-UP1
---
```

The mapping has three fields:

| Field | Required | Type | Meaning |
| :--- | :--- | :--- | :--- |
| `content-sha256` | Yes | 64-character lowercase hex string | SHA-256 of the document's **canonical audit bytes** *(coined here)*: the file with `\r\n` normalized to `\n` and the top-level `design-audit:` key (plus its indented child lines) stripped from the opening YAML frontmatter block, leaving every other frontmatter key and the entire Markdown body byte-for-byte intact. |
| `open-oqs` | Yes | Non-empty sorted list of strings | Canonical keys of every unanswered question reported by `index.DesignUnansweredQuestions(docPath)` at audit time: bare `<OQ-ID>` for a question defined in `docPath` itself, and `<repo-relative-target>#<OQ-ID>` for an unanswered question inherited through `depends-on`. |
| `status` | No | `"waiting-on-owner"` (default when omitted) or `"plan-ready"` | `"waiting-on-owner"` means the `design` audit is complete and nothing remains until the owner answers OQs; `"plan-ready"` means the `design` audit is complete and independent slices remain for `seat: plan` to cut into `<topic>-plan.md` under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) Option B without re-running `seat: design`. |

**Why stripping `design-audit:` before hashing is essential:**
- **Fixed point:** stamping or reformatting `design-audit:` (for example, flow list vs. block list) never changes `content-sha256`, so re-stamping an unchanged document is strictly idempotent with zero diff.
- **No AST fragility:** any edit to any body line, OQ text, leaning, or other frontmatter key (`stage`, `status`, `depends-on`, `next`) changes `content-sha256` deterministically without fragile Markdown-similarity heuristics.
- **Upstream OQ visibility:** storing `open-oqs` catches an answered `depends-on` `#OQ-*` in another file even when `<topic>.md`'s own bytes did not change.

### 2.3 Pure verification function (`EvaluateDesignAudit`)

A pure function in [`tools/tillr/docquestions`](../../tools/tillr/docquestions/) (shared by `tillr-item` and `tillr-drain`, so both always agree) evaluates a document's bytes and live unanswered questions from `vantage.VantageIndex`:

- **Inputs:** `docPath string`, `content []byte`, `liveUnanswered []docquestions.Question` (preserving each question's source document path when inherited via `depends-on`).
- **Output:** `AuditEval{Present bool, Fresh bool, Status string, Reason string, OpenKeys []string}`:
  1. If `len(liveUnanswered) == 0`: return `Fresh: false, Reason: "no-open-oqs"` (live zero-OQ state **always** overrides any `design-audit` key, even if the owner answered the last OQ without removing `design-audit:`).
  2. If `design-audit:` is absent, malformed, has an invalid `content-sha256` (not 64 lowercase hex), has an unknown `status`, or has an empty `open-oqs`: return `Fresh: false, Reason: "missing-or-invalid"`.
  3. Compute `CanonicalDesignAuditSHA256(content)`. If it differs from `design-audit.content-sha256`: return `Fresh: false, Reason: "content-changed"`.
  4. Canonicalize, deduplicate, and sort `liveUnanswered` into `liveKeys` and `design-audit.open-oqs` into `stampedKeys`. If `liveKeys != stampedKeys`: return `Fresh: false, Reason: "open-oqs-changed"`.
  5. Otherwise: return `Present: true, Fresh: true, Status: normalizedStatus, OpenKeys: liveKeys`.

**Frontmatter-free designs (`R-PSH1`):** A plain Markdown design without opening `---` YAML frontmatter has `Present: false, Fresh: false`. `tillr` **never** injects YAML frontmatter into a frontmatter-free design; as specified in [`D-PSH3`](../reference/tillr-per-step-question-holds.md#21-roadmap-discovery-design-directories-and-reference-only-links), a frontmatter-free design records its planned/audited state in its companion `<topic>-plan.md` (`**Design stamped at:** <git-blob-sha>`), which [§3.2](#32-interaction-with-companion-plans-and-per-step-question-holds) honors directly.

---

## 3. Sync state machine, re-activation, and per-step holds (`D-DA2`)

*Designer's decision; the owner may overturn this.*

### 3.1 Pure state decision in `planDesignMirror` and `SyncDesignLanding`

Both `planDesignMirror` (for roadmap-routed designs) and `SyncDesignLanding` (for standalone unrouted designs touched by a `design` request) call one shared pure helper, `desiredDesignMirrorState`, which computes `(state, seat, waitingOn, auditParked)` from live inputs (never from stored run history):

| Precedence | Condition | Desired `state` | Desired `seat` | Desired `waiting_on` |
| :--- | :--- | :--- | :--- | :--- |
| 1 | `role` is `built` or `done` | Terminal (`resolved-elsewhere` if existing; omitted on cold sync) | — | — |
| 2 | `parkedOnly` (linked only under `## Icebox`) | `blocked` | `design` (or `plan` if `ready` + 0 OQs) | `{waiter: "owner", reason: "icebox"}` (`rank = ""`) |
| 3 | `len(unanswered) == 0` and `role == ready` (`DECIDED`) | `in-queue` | `plan` | `nil` |
| 4 | `len(unanswered) == 0` and `role` is `open` or `""` | `in-queue` | `design` | `nil` |
| 5 | `len(unanswered) > 0` and **current `DECIDED` companion plan** has ≥ 1 unfinished unheld task | `in-queue` | `plan` | `nil` (held on `waits-on-pieces` in `plan.go`; `design` never runs) |
| 6 | `len(unanswered) > 0` and (`audit.Fresh && audit.Status == "waiting-on-owner"` **or** current `DECIDED` companion plan has 0 unheld unfinished tasks) | **`blocked`** | `design` | `{waiter: "owner", reason: "open-questions: <id>, …", source: "design-audit"}` (`rank = ""`) |
| 7 | `len(unanswered) > 0` and `audit.Fresh && audit.Status == "plan-ready"` (and not `PROVISIONAL`) | `in-queue` | `plan` | `nil` (dispatches `plan` to cut `<topic>-plan.md`, never `design`) |
| 8 | `len(unanswered) > 0` and `audit.Fresh == false` (no stamp, content edited, or OQ set changed) | `in-queue` | `design` | `nil` |

```mermaid
flowchart TD
    S["tillr item sync reads doc + VantageIndex"] --> P{"Parked only in ## Icebox?"}
    P -->|Yes| ICE["blocked (owner / icebox)"]
    P -->|No| OQ{"len(unanswered) == 0?"}
    OQ -->|Yes| RDY{"role == ready?"}
    RDY -->|Yes| PLAN["in-queue (seat: plan)"]
    RDY -->|No| DES["in-queue (seat: design)"]
    OQ -->|No| CP{"Current DECIDED -plan.md<br/>with unheld tasks?"}
    CP -->|Yes| WPI["in-queue (seat: plan)<br/>plan.go holds waits-on-pieces"]
    CP -->|No| AF{"design-audit fresh<br/>or current DECIDED -plan.md<br/>all tasks OQ-held?"}
    AF -->|"Yes (waiting-on-owner)"| BLK["blocked (owner / open-questions:<br/>source = design-audit)"]
    AF -->|"Yes (plan-ready, not PROVISIONAL)"| PLAN
    AF -->|"No (missing / edited / OQ changed)"| DES
```

**Transitions on existing rows in `planDesignMirror` and `SyncDesignLanding`:**
- **Cold create (`!exists`):** creates the row directly in the table's desired `state`, `seat`, `waiting_on`, and `rank` (`""` when `blocked`, interleaved roadmap order when `in-queue`). A fresh sync on an empty `.tillr/state.db` never creates an already-audited open-OQ design in `in-queue`.
- **Automatic park (`in-queue` -> `blocked`):** when an existing `in-queue` `item-design-*` row transitions to row 6 (for example, after `tillr-drain` lands a `design` audit commit with `design-audit:`), sync moves it to `blocked` with `WaitingOn{Waiter: "owner", Reason: "open-questions: ...", Source: "design-audit"}` and clears `rank`.
- **Automatic unpark (`blocked` -> `in-queue`):** when an existing `blocked` `item-design-*` row has `waiting_on.source == "design-audit"` and its desired state becomes `in-queue` (rows 3, 4, 5, 7, or 8 — because an OQ was answered, an upstream `depends-on` OQ was answered, or `<topic>.md` was edited substantively), sync unparks it to `in-queue`, updates `seat` (when no criterion is judged), clears `waiting_on`, and assigns a fresh rank — **with zero manual intervention**.
- **Respecting other holds:** sync **never** unparks a `blocked` row whose `waiting_on.source` is neither `"design-audit"` nor `"icebox"` (for example, an operator's manual `tillr item state blocked` hold or an active conflict hold).
- **Icebox precedence:** moving an audited doc into `## Icebox` overwrites `waiting_on` to `icebox`; moving it back out of `## Icebox` while `design-audit` is still fresh transitions `waiting_on` to `source: "design-audit"` (staying `blocked`, never spuriously dispatching `seat: design`).

### 3.2 Interaction with companion plans and per-step question holds

- **Existing stamped companion plans work immediately on cold sync:** Row 6 treats a current `DECIDED` companion plan (`**Design stamped at:**` matching `<topic>.md`'s git blob SHA-1) whose unfinished tasks all wait on open OQs as audit-parked even before `<topic>.md` carries `design-audit:`, so existing designs like [`provisional-design-docs.md`](./provisional-design-docs.md) (whose tasks `pd1`–`pd4` all wait on [`OQ-PD1`](./provisional-design-docs.md#OQ-PD1)–[`OQ-PD4`](./provisional-design-docs.md#OQ-PD4)) also land in `blocked` (`waiting_on: owner`) on a cold sync.
- **Independent slices still build:** Row 5 keeps `item-design-<slug>` in `in-queue` on `seat: plan` (held by `openDesignState` on `waits-on-pieces`) whenever `<topic>-plan.md` is current and has at least one unheld unfinished task, while `companion_sync.go` imports and dispatches those unheld tasks as usual.
- **`PROVISIONAL` documents:** A `PROVISIONAL` document ([`provisional-design-docs.md`](./provisional-design-docs.md)) cannot run `seat: plan` (`ReasonDesignProvisional`), so row 7 never applies to `PROVISIONAL`; a fresh `design-audit` on a `PROVISIONAL` doc with open OQs always parks in row 6 (`blocked`, `waiting_on: owner`).

### 3.3 Why codebase commits do not auto-re-activate OQ-blocked designs (`D-DA3`)

*Designer's decision; the owner may overturn this.*

Ordinary codebase commits on `main` **do not** invalidate `design-audit` or re-activate an OQ-blocked design:
- Re-running `seat: design` on OQ-blocked documents whenever trunk files move violates [Landing principles](./landing-principles.md) (*"a mechanism whose cost rises with trunk activity is pointed the wrong way"*).
- Even if a cited code file moves while the owner has not answered the OQs, a re-audit cannot settle the OQs and will only burn `design`-seat quota to re-park on the same questions.
- When the owner answers an OQ or edits `<topic>.md`, the resulting `design` pass reads current `HEAD` and refreshes any stale tree claims in the same turn.
- If an operator explicitly wants to force a re-audit before the owner answers, removing `design-audit:` from frontmatter (or running `tillr item stamp-audit --clear <doc>`) triggers re-activation on the next sync.

---

## 4. One writer: mechanical stamping and backfill (`D-DA4`)

*Designer's decision; the owner may overturn this.*

**LLMs never hand-compute `content-sha256`.** One shared pure formatter/writer in [`tools/tillr/docquestions`](../../tools/tillr/docquestions/) (`StampDesignAudit` / `ClearDesignAudit`) computes the digest and edits only the `design-audit:` key in YAML frontmatter, preserving all other frontmatter keys, ordering, and body bytes. Two effectful shells invoke it:

1. **Automatic mechanical stamping in `tillr-drain` (single runtime writer):**
   - **On a `design`-seat or `item-comment-*` candidate touching a frontmatter-bearing `<doc>` before gate/landing:**
     - If live `len(unanswered) == 0`: call `ClearDesignAudit` on `<doc>` in the lane worktree (amending the lane's single commit before gate) so `DECIDED` / `BUILT` documents never carry a stale `design-audit:` key.
     - If live `len(unanswered) > 0` and `<doc>` has `stage` role `open` (including `DESIGN`, `PROVISIONAL`, `SKETCH`): call `StampDesignAudit` in the lane worktree before gate so `design-audit:` lands in the **same commit** as the design edit (zero extra maintenance commits). Default `status` is `"waiting-on-owner"` (omitted in YAML for compactness); `status: "plan-ready"` is written only if the candidate did not touch `<doc>-plan.md` at `DECIDED`, `<doc>` is not `PROVISIONAL`, and the run's structured handoff explicitly requests `plan` slicing.
   - **On a `design`-seat run on `item-design-<slug>` ending `no_change` or `OBSTACLE: owner` citing an open OQ in `<doc>`:**
     - Mirroring `stampMirroredDesignBuiltOnNoChange` in [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go), if `<doc>` carries YAML frontmatter, has `len(unanswered) > 0`, and its `design-audit` is absent or stale, `tillr-drain` calls `StampDesignAudit` in the lane worktree, commits `docs: record design audit for <doc>`, gates and lands it through the normal fast-tier `documents` path, and `syncPostLanding` moves `item-design-<slug>` to `blocked` (`waiting_on: owner`, `source: "design-audit"`).
2. **Deterministic CLI helper for operator backfill and clearing (`tillr item stamp-audit`):**
   - `tillr item stamp-audit <doc>...` stamps `design-audit:` on each named frontmatter-bearing document with `len(unanswered) > 0` (refusing documents with zero unanswered questions or no frontmatter, with a clear message).
   - `tillr item stamp-audit --all-open-oqs` finds all routed `open`-stage documents with `len(unanswered) > 0` and stamps them idempotently (`--dry-run` prints the planned list without writing).
   - `tillr item stamp-audit --clear <doc>...` removes `design-audit:` cleanly to force a re-audit.

---

## 5. Tightening non-design folder routing in `collectRoutedDesigns` (`D-DA5`)

*Designer's decision (reconciling and completing the unbuilt 2026-12-01 `D-PSH3` amendment in [`tillr-per-step-question-holds.md`](../reference/tillr-per-step-question-holds.md#21-roadmap-discovery-design-directories-and-reference-only-links)); the owner may overturn this.*

### 5.1 The generic allowlist-or-`stage:` rule

`tillr` stays generic across consumer repositories by **never** hardcoding a repository-specific denylist of folder names (`docs/research/`, `docs/examples/`, `docs/bugs/`, `docs/packets/`). Instead, `collectRoutedDesigns` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) routes a tracked Markdown link `target` under `docs/` from a mirrored roadmap **if and only if all of the following hold**:

1. `target` is not a roadmap (`isRoadmap`) and not a paired companion plan (`isPairedCompanionPlan`).
2. The roadmap link does not carry the CommonMark link title `"reference"` (case-insensitive, single- or double-quoted) and does not sit under an excluded roadmap section (`## What this page does not cover`, `## What this file does not cover`, or `## Reference` / `## References`).
3. `target` does not declare `planning-actions: none` in frontmatter (matching Vantage 0.12.0's documented planning opt-out).
4. **At least one of the two inclusion rules holds:**
   - **Explicit `stage:` opt-in:** `target` declares a top-level frontmatter `stage:` key (with `planDesignMirror` skipping terminal roles `built` and `done`), **OR**
   - **Configured design directory:** `target` has no `stage:` key and lies under a path prefix in `SyncInput.DesignDirs` (read from `[sync] design_dirs` in `.tillr.toml`, defaulting to `["docs/design/"]` when unset).

`graduationCandidates` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go) also skips any document declaring `planning-actions: none`, aligning `tillr-item` with Vantage's graduation exclusion rule.

### 5.2 Exact outcome for non-design folders linked from a roadmap

| Folder linked from roadmap | Unstaged (no `stage:`) | Staged (`stage: DESIGN` / `PROVISIONAL` / `DECIDED`) | Terminal (`CURRENT` / `BUILT` / `GRADUATED` / `SUPERSEDED`) or `planning-actions: none` |
| :--- | :--- | :--- | :--- |
| **`docs/design/`** (default `design_dirs`) | **Spawns `item-design-*`** (preserves frontmatter-free plain designs, `R-PSH1`) | **Spawns `item-design-*`** (parked in `blocked` if `design-audit` is fresh) | **Never spawns `item-design-*`** |
| **`docs/research/`** | **Never spawns** (research notes and surveys are evidence, not designs) | **Spawns only on explicit opt-in** (and suppressed by `"reference"` title or `planning-actions: none`) | **Never spawns** |
| **`docs/examples/`** | **Never spawns** (examples and specimens are not designs) | **Spawns only on explicit opt-in** (and suppressed by `"reference"` title or `planning-actions: none`) | **Never spawns** |
| **`docs/plans/`** | **Never spawns by default**; a repository that puts unstaged RFCs in `docs/plans/` opts in via `[sync] design_dirs = ["docs/design/", "docs/plans/"]` | **Spawns** for standalone staged RFCs (never for paired `*-plan.md` companion plans or `planning-actions: none`) | **Never spawns** |
| **`docs/reference/`** | **Never spawns** | **Never spawns** (`CURRENT` is `done`; `"reference"` title suppresses any link) | **Never spawns** |
| **Any other consumer folder** (e.g. `docs/bugs/`, `docs/packets/`, `docs/*.md`) | **Never spawns** unless added to `[sync] design_dirs` | **Spawns only on explicit opt-in** | **Never spawns** |

**Existing store rows on upgrade:** When `tillr item sync` runs after this rule ships, any unfinished `item-design-*` row whose `design_doc` is no longer routed (for example, an unstaged `docs/research/*.md` or `docs/examples/*.md` row created before the fix) is closed automatically by `planDesignMirror`'s existing `unroutedIDs` close path with reason `"design no longer routed by mirrored roadmap"`.

---

## 6. Edge cases, failure modes, and invariants

- **Degenerate inputs:**
  - Empty `open-oqs: []`, missing `content-sha256`, non-hex `content-sha256`, or unknown `status` -> `EvaluateDesignAudit` returns `Fresh: false` (fails safe to re-audit, never silently blocks an unverified doc).
  - Duplicate IDs or unsorted order in `open-oqs` -> canonicalized (deduplicated and sorted) before set comparison; `StampDesignAudit` always writes sorted, deduplicated keys.
  - Document without frontmatter or with malformed YAML frontmatter -> `EvaluateDesignAudit` returns `Present: false, Fresh: false`; `StampDesignAudit` refuses with an explicit usage error rather than corrupting the file.
  - `[sync] design_dirs = []` (explicitly empty) -> only staged documents route; unset `design_dirs` defaults to `["docs/design/"]`. Trailing slashes on `design_dirs` entries are normalized.
- **Failure paths:**
  - Unreadable Vantage index (`index-unreadable`) -> `planDesignMirror` and `SyncDesignLanding` fail closed (create nothing, park nothing, unpark nothing), matching [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md#3-the-invariant).
  - `StampDesignAudit` failure in `tillr-drain` (disk error or malformed frontmatter) -> logs warning and leaves the candidate un-stamped rather than corrupting `<doc>`; the worst case is one redundant audit on a future cold sync, never lost data.
- **Concurrency and ordering:**
  - `tillr item sync` runs inside a single SQLite write transaction (`WriteTx`), and `tillr-drain` serializes post-landing syncs under `l.actors.SyncMu`.
  - Concurrent human edit on `main` while a `design` lane is in flight: if `tillr-land` squashes cleanly, `syncPostLanding` re-reads the landed `HEAD`; if the human edit changed `<doc>` after the lane's `content-sha256` was computed, `EvaluateDesignAudit` sees `content-sha256` mismatch on `HEAD` and cleanly re-activates `seat: design` instead of falsely parking on a stale stamp.
- **Forbidden behaviors:**
  - Never write `design-audit:` under the `vantage:` frontmatter namespace.
  - Never add hidden HTML item-directive comments to design documents (`D-QM3`).
  - Never inject YAML frontmatter into a frontmatter-free plain Markdown design.
  - Never unpark a `blocked` item whose `waiting_on.source` is not `"design-audit"` (or `"icebox"` when moving out of `## Icebox`).
  - Never hardcode repo-specific folder denylists (`docs/research/`, `docs/examples/`, `docs/plans/`) in `collectRoutedDesigns`.
- **What done looks like (observable operator evidence):**
  1. Running `rm -rf .tillr && tillr item sync` on a tree with stamped open-OQ `DESIGN` / `PROVISIONAL` documents creates their `item-design-*` items directly in `state = blocked` with `waiting_on.waiter = "owner"`, `waiting_on.source = "design-audit"`, and `waiting_on.reason` naming the open OQs; `tillr drain why` lists them under `needs you` (`mover: owner`), and `tillr-drain` dispatches zero `design`-seat runs on them.
  2. Answering one OQ (in `<doc>` or in an upstream `depends-on` target) or editing `<doc>`'s body causes the next `tillr item sync` to transition `item-design-*` from `blocked` to `in-queue` automatically (`seat = "plan"` if `DECIDED` with zero OQs, else `seat = "design"`), clearing `waiting_on`.
  3. Linking unstaged `docs/research/*.md`, `docs/examples/*.md`, and `docs/plans/*.md` from a mirrored roadmap creates zero `item-design-*` items on `tillr item sync`, while unstaged `docs/design/*.md` and explicitly staged documents continue to route.

---

## 7. Build sequence

All four slices are trunk-green and wait on zero open questions. Every slice touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` (new code in `internal/<pkg>`, no new domain `.go` file in `drain/`).

1. **Slice DA-B1 — Canonical `design-audit` reader, evaluator, and writer (`tools/tillr/docquestions`):**
   - Implement `CanonicalDesignAuditSHA256`, `EvaluateDesignAudit`, `StampDesignAudit`, and `ClearDesignAudit` in `tools/tillr/docquestions` (and re-export via `tools/tillr/vantage` if needed).
   - Parse `planning-actions` into `docquestions.DocumentInfo` / `Index`.
   - Unit tests covering CRLF normalization, fixed-point idempotency, malformed/empty stamps, upstream `depends-on` OQ key canonicalization, frontmatter-free refusal, and `vantage-check check --strict` compatibility.
2. **Slice DA-B2 — Sync state machine and `tillr item stamp-audit` CLI (`tools/tillr-item`):**
   - Wire `desiredDesignMirrorState` into `planDesignMirror` and `SyncDesignLanding` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) for cold create (`blocked` + `source: "design-audit"`), automatic park, automatic unpark on content or OQ change, `icebox` precedence, and current `DECIDED` companion-plan parity.
   - Add `tillr item stamp-audit` (`<doc>...`, `--all-open-oqs`, `--clear`, `--dry-run`).
   - Targeted tests pinning cold sync on an empty store (zero `in-queue` / `seat: design` rows for audited open-OQ docs), partial OQ answer unpark, full OQ answer unpark to `plan`, upstream `depends-on` OQ answer unpark, substantive doc edit unpark, and preservation of unrelated manual `blocked` holds.
3. **Slice DA-B3 — Strict non-design folder routing (`tools/tillr/settings`, `tools/tillr-item`):**
   - Add `[sync] design_dirs` (default `["docs/design/"]`) in [`tools/tillr/settings`](../../tools/tillr/settings/).
   - Update `collectRoutedDesigns`, `roadmapSections` (`## Reference` / `## References` + CommonMark `"reference"` link title), and `graduationCandidates` (`planning-actions: none`) in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) and [`sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go).
   - Pin all branches (unstaged `docs/research/`, `docs/examples/`, `docs/plans/`, `docs/reference/` skipped; unstaged `docs/design/` and configured `design_dirs` routed; staged opt-in routed; `"reference"`, `## Reference`, and `planning-actions: none` skipped; previously created unrouted rows closed cleanly on sync).
4. **Slice DA-B4 — Mechanical stamping in `tillr-drain` (`tools/tillr-drain/internal/designsettle`, `tools/tillr-drain/drain`):**
   - Add a mechanical stamp helper in `tools/tillr-drain/internal/designsettle` invoked before gate/landing on `design`-seat and `item-comment-*` candidates (stamping `design-audit:` when open OQs remain, clearing it when zero OQs remain) and on `no_change` / `OBSTACLE: owner` exits for open-OQ `item-design-*` runs.
   - Verify with targeted drain tests (cold store rebuild after a landed `design` audit dispatches zero `design` runs; answering an OQ wakes the item) and `TestArchitecture`.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| R-DA1 | **Owner ruling (2026-12-02):** *"tillr's store (.tillr/state.db) is supposed to be ephemeral, and re-syncing docs into a fresh store must not re-run the design seat on DESIGN / PROVISIONAL docs that were already audited and are only waiting on owner OQs."* | 2026-12-02 | [§1.1](#11-the-owners-ruling-r-da1) | No |
| D-DA1 | **Designer's decision (owner may overturn):** Store the audit stamp in top-level YAML frontmatter `design-audit:` (`content-sha256`, sorted `open-oqs`, optional `status`), hashed over normalized bytes with `design-audit:` stripped; frontmatter-free designs rely on `<topic>-plan.md` without frontmatter injection. | 2026-12-03 | [§2](#2-the-in-doc-design-audit-stamp-d-da1) | No |
| D-DA2 | **Designer's decision (owner may overturn):** `planDesignMirror` and `SyncDesignLanding` create/park fresh-audit open-OQ items directly in `blocked` (`waiting_on: {waiter: "owner", source: "design-audit"}`) and auto-unpark them to `in-queue` on content change, OQ-set change, or zero OQs, while preserving [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) Option B independent-slice planning and `icebox` precedence. | 2026-12-03 | [§3](#3-sync-state-machine-re-activation-and-per-step-holds-d-da2) | No |
| D-DA3 | **Designer's decision (owner may overturn):** Codebase commits on `main` do not auto-re-activate OQ-blocked designs; re-activation happens on OQ answers, substantive doc edits, or explicit `--clear`. | 2026-12-03 | [§3.3](#33-why-codebase-commits-do-not-auto-re-activate-oq-blocked-designs-d-da3) | No |
| D-DA4 | **Designer's decision (owner may overturn):** `design-audit:` is written only mechanically (by `tillr-drain` on design/comment completion and `no_change`/`OBSTACLE: owner` exits, plus `tillr item stamp-audit` for backfill/clearing) and never hand-computed by an LLM. | 2026-12-03 | [§4](#4-one-writer-mechanical-stamping-and-backfill-d-da4) | No |
| D-DA5 | **Designer's decision (owner may overturn):** `collectRoutedDesigns` uses a generic allowlist-or-`stage:` rule (`[sync] design_dirs` defaulting to `["docs/design/"]`, explicit `stage:` opt-in, `"reference"` link title, `## Reference` exclusion, and `planning-actions: none`), keeping unstaged `docs/research/`, `docs/examples/`, and `docs/plans/` links out of `item-design-*`. | 2026-12-03 | [§5](#5-tightening-non-design-folder-routing-in-collectrouteddesigns-d-da5) | No |
