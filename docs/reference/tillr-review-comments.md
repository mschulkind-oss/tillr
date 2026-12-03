---
title: "Owner Review Comments: Standing Rule, Fast Track, and Vantage Seam"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: 471643ec6a39107e5c55a58f3025ca7cc52fc1d0
covers:
  - tools/tillr/docquestions/docquestions.go
  - tools/tillr/vantage/review_adapter.go
  - tools/tillr/vantage/vantage.go
  - tools/tillr/settings/settings.go
  - tools/tillr-item/comments.go
  - tools/tillr-item/request.go
  - tools/tillr-item/item/comments.go
  - tools/tillr-item/itemmeta/comment_receipt.go
  - tools/tillr-drain/drain/comments.go
  - tools/tillr-drain/internal/desk/comment_intake.go
  - tools/tillr-drain/internal/desk/comment_observatory.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/drain/workflow_defaults.go
  - tools/tillr-drain/internal/storelog/schema.go
  - tools/tillr-view/designers.go
  - tools/tillr-view/running_work.go
  - tools/tillr-view/web/src/components/Designers.tsx
  - yolo-packs/tillr/skills/tillr-operating/SKILL.md
tags:
  - tillr
  - comments
  - design
  - drain
  - item
  - vantage
  - reference
summary: "How an owner review comment or question ruling on a design document enters tillr through tillr item comment (or a delivered Vantage comment), runs in one design-seat turn at desk-<doc> on a FIFO comment track ahead of rewrites and express work, reads questions and stages natively without Vantage at runtime, and delivers a canonical post-save reply receipt (and .vantage/inbox/ file for Vantage-sourced comments) stating both saved document changes and recorded-versus-built status."
related:
  - ./tillr-designer-sessions.md
  - ./tillr-per-step-question-holds.md
  - ../design/tillr-design-to-planning-transition.md
  - ../design/tillr-early-design-landing.md
  - ../design/tillr-intake-paths.md
  - ../design/tillr-live-drain-config.md
  - ../design/tillr-queue-mirrors-designs.md
  - ../design/tillr-scheduling-and-notifications.md
  - ../design/tillr-vocabulary.md
  - ../design/landing-principles.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# Owner Review Comments: Standing Rule, Fast Track, and Vantage Seam

**Status:** Verified 2026-12-03 against `471643ec6a39107e5c55a58f3025ca7cc52fc1d0` (built across `2127d3a5`, `63022b94`, `0bef1e71`, and `949cf458`). Owner rulings [`OQ-RC1`](#OQ-RC1)–[`OQ-RC4`](#OQ-RC4) and designer decisions [`D-RC1`](#D-RC1)–[`D-RC8`](#D-RC8) (open to owner overturn) are preserved in [Why it's this way](#6-why-its-this-way).

An owner review comment or question ruling on a tracked design document is relayed through `tillr item comment` (or captured from a delivered Vantage comment), edited in a single `design`-seat turn at the document's persistent desk (`desk-<doc>`) on a FIFO `comment` track ahead of rewrites and express work, and answered only after the saved document is on disk, with every reply stating both what changed in the document and whether implied code work is built, queued, or held. tillr works well with Vantage and does not require it at runtime.

| Component | Lives in |
| :--- | :--- |
| Native Markdown question, stage, frontmatter, and ledger reader | [`tools/tillr/docquestions/docquestions.go`](../../tools/tillr/docquestions/docquestions.go), [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go) |
| Vantage-free `[comments]` settings (`EffectivePaths`, `MaxRunning`) | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) |
| Narrow Vantage seam (`ReviewAdapter.DeliverReplies`, `ReviewAdapter.QuestionLink`) | [`tools/tillr/vantage/review_adapter.go`](../../tools/tillr/vantage/review_adapter.go) |
| `tillr item comment` CLI (`--doc`, `--question`, `--anchor`, `--body`, `--batch`, `--wait`, `show`) and `request --question` refusal | [`tools/tillr-item/comments.go`](../../tools/tillr-item/comments.go), [`tools/tillr-item/request.go`](../../tools/tillr-item/request.go) |
| Transport-neutral `CommentBatch`, transactional multi-doc splitting, and `in-queue` coalescing | [`tools/tillr-item/item/comments.go`](../../tools/tillr-item/item/comments.go) (`TakeCommentsWithSource`, `IsCommentItem`) |
| Canonical store reply receipt reader (`CommentReceipt`, `ReadCommentReceipt`) | [`tools/tillr-item/itemmeta/comment_receipt.go`](../../tools/tillr-item/itemmeta/comment_receipt.go) |
| FIFO `comment` track ordering, express-borrowing capacity, `single-worker@v1` pin, and unconditional `desk-<doc>` routing | [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) (`queueOrderSQL`, `borrowExpressSlot`), [`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go), [`tools/tillr-drain/drain/comments.go`](../../tools/tillr-drain/drain/comments.go) (`deskDocument`) |
| Brief document inventory, post-save barrier, source-gated `.vantage/inbox/` write, and `comment_deliveries` schema | [`tools/tillr-drain/drain/comments.go`](../../tools/tillr-drain/drain/comments.go) (`commentInventory`, `commentThreadTask`, `deliverCommentReplies`, `writeCommentDelivery`), [`tools/tillr-drain/internal/storelog/schema.go`](../../tools/tillr-drain/internal/storelog/schema.go) |
| Observatory receipt rendering, `express_running` accounting, and optional Vantage link | [`tools/tillr-view/designers.go`](../../tools/tillr-view/designers.go), [`tools/tillr-view/running_work.go`](../../tools/tillr-view/running_work.go), [`tools/tillr-view/web/src/components/Designers.tsx`](../../tools/tillr-view/web/src/components/Designers.tsx) |
| Operator relay guidance | [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md) |

**Reads with:** [designer sessions](./tillr-designer-sessions.md) (session selection, compaction, and turn-cost measurements at `desk-<doc>`), [design to planning](../design/tillr-design-to-planning-transition.md) (the two-way exit from a comment turn into open questions or `DECIDED` planning), [per-step question holds](./tillr-per-step-question-holds.md) ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)), [the queue mirrors the designs](../design/tillr-queue-mirrors-designs.md) (`item-design-<slug>`), [scheduling and notifications](../design/tillr-scheduling-and-notifications.md) (out-of-pass `examine`, `gate`, and `land` coordinators), and [the decision provenance review](../tillr/decision-provenance-review.md) ([`OQ-PR12`](../tillr/decision-provenance-review.md#OQ-PR12), [`OQ-PR14`](../tillr/decision-provenance-review.md#OQ-PR14), [`OQ-PR21`](../tillr/decision-provenance-review.md#OQ-PR21), [`OQ-PR22`](../tillr/decision-provenance-review.md#OQ-PR22)).

**Terms:**

- **Comment batch (`CommentBatch`):** a transport-neutral record stored in `comment_batches` (`tools/tillr-item/item/comments.go`) capturing the target document path, arrival `source` (`"cli"` or `"vantage"`), and verbatim `ReviewComment` entries for one `item-comments-<doc>-<N>` item.
- **Document desk (`desk-<doc>`):** a persistent lane directory (`<lane-root>/desk-<doc>/`) outside the numbered and express pools where every comment run and every single-document `design`-seat run for `<doc>` executes, preserving the harness session transcript in `durable/`.
- **Reply receipt (`CommentReceipt`):** the canonical store row in `comment_deliveries` (`tools/tillr-item/itemmeta/comment_receipt.go`) recording item ID, run ID, document, arrival source, `delivered` flag, landed commit (empty on a zero-diff `answered` run), delivery timestamp, touched paths, and per-comment reply summaries.
- **`ReviewAdapter`:** the narrow Vantage integration struct in [`tools/tillr/vantage/review_adapter.go`](../../tools/tillr/vantage/review_adapter.go) exposing only `DeliverReplies` (atomic `.vantage/inbox/<item_id>.jsonl` write) and `QuestionLink` (URL formatting from a configured base URL without probing reachability).
- Existing terms (**item**, **criterion**, **seat**, **lane**, **desk**, **last designer**) keep their definitions in [the vocabulary](../design/tillr-vocabulary.md#5-the-words) and [designer sessions](./tillr-designer-sessions.md#the-words-this-design-uses).

---

## 1. The standing rule

When the owner comments on a tracked design or planning document or answers one of its open questions — whether spoken in a session or delivered from Vantage — one standing rule governs who acts, in what order, and how replies are delivered.

### 1.1. Who acts, and what the operator never does

1. **Only a `design`-seat run inside the drain edits a design document.** Neither the interactive coordinator session nor a `build`, `docs`, or `scout` seat edits a design document, its companion `<topic>-plan.md`, or a linking roadmap on the trunk checkout. Every change reaches the trunk through the `git-landing` charter ([`OQ-VO4`](../design/tillr-vocabulary.md#OQ-VO4), [`OQ-VO5`](../design/tillr-vocabulary.md#OQ-VO5)) ahead of any build work that depends on it ([`OQ-EL1`](../design/tillr-early-design-landing.md#OQ-EL1)).
2. **The operator session is a relay, never a drafter or a `request` filer (`D-RC1`).** For a comment or ruling spoken in a session, the operator records the owner's exact words and runs `tillr item comment` immediately with no repository scouting beforehand (`yolo-packs/tillr/skills/tillr-operating/SKILL.md`). `tillr item request` (`tools/tillr-item/request.go`) refuses `--question` with usage error `"tillr item request does not accept --question; use tillr item comment to relay owner comments or question rulings"`.

### 1.2. Event flow from comment arrival to reply

Every owner comment or question ruling follows five steps regardless of arrival source:

1. **Capture and per-document batching.** `TakeCommentsWithSource` (`tools/tillr-item/item/comments.go`) records a `CommentBatch` in `comment_batches` with the target document path, arrival source (`"cli"` or `"vantage"`), verbatim comment entries (ID, round, optional question ID or quoted anchor, body, timestamp), and allowed paths `{<doc>, <doc>-plan.md if present, linking roadmaps}`. Multiple comments on one document fold into one `item-comments-<doc>-<N>`; a multi-document batch creates one item per document in the same transaction ([Section 2.4](#24-multi-document-splitting-and-coalescing)).
2. **Immediate loop wake and `design-under-comment` hold.** Writing the item wakes the drain's wait loop. In `tools/tillr-drain/drain/plan.go`, any open comment item adds its document to `commentHolds`, holding unstarted build or design items for `<doc>` on `design-under-comment` so no worker starts against prose the owner is amending.
3. **Single-turn `design`-seat edit at `desk-<doc>`.** The planner dispatches the comment item ahead of rewrites, express items, and ordinary items onto `desk-<doc>`, resuming the document's last designer session when available ([Section 2.3](#23-seat-workflow-and-session-reuse)). The designer applies the comment, compacts any answered open question into the Decision Ledger with the owner's dated words ([`OQ-PR22`](../tillr/decision-provenance-review.md#OQ-PR22)), updates frontmatter (`status: accepted` and `stage: DECIDED` when zero unanswered questions remain, or `status: in-review` and `stage: DESIGN` when questions remain open per [`R-DT1`](../design/tillr-design-to-planning-transition.md#52-the-binary-exit-outcome-1-more-help-needed-vs-outcome-2-straight-to-planning)) and the companion plan or linking roadmaps as needed, writes one JSON reply per comment to `<lane-dir>/scratch/<run-id>/replies.jsonl`, runs the configured document gate checks on touched files, and commits once — or leaves zero commits when the comment needed only an explanation.
4. **Documents-only gate and squash landing.** On run exit, out-of-pass settlement ([`examine_coordinator.go`](../../tools/tillr-drain/drain/examine_coordinator.go), [scheduling and notifications](../design/tillr-scheduling-and-notifications.md)) settles the run without waiting for unrelated build runs (`D-RC5`), runs only gate checks whose `reads` cover the touched Markdown files (`--scope-to-change` in [`tools/gate/change_gate.go`](../../tools/gate/change_gate.go)), squashes the commit onto the trunk (`Trunk.Squash`), and updates the served checkout.
5. **Post-save reply delivery.** Only after landing is recorded **and** `<root>/<doc>` on disk matches the landed blob — or immediately on a zero-diff `answered` run — does `deliverCommentReplies` / `writeCommentDelivery` (`tools/tillr-drain/drain/comments.go`) mark the store receipt delivered and invoke the origin sink ([Section 4](#4-comment-response-delivery-and-recorded-versus-built-replies)).

### 1.3. Turnaround budget

The target end-to-end turnaround from intake to saved document and delivered reply is **under 60 seconds** on a warm desk and **under 90 seconds** cold (grounded in warm resume costing about half a cold turn in [designer sessions](./tillr-designer-sessions.md#what-a-turn-costs-measured)).

| Step | Actor | Target wall time | Mechanism keeping it inside budget |
| :--- | :--- | :--- | :--- |
| Intake and wake | `tillr item comment` | under 5 s | Direct store write wakes the drain; no operator exploration |
| Dispatch and stage | `tillr-drain` planner | under 2 s | Priority ahead of rewrites and express work (`D-RC2`); persistent `desk-<doc>` worktree |
| Designer turn | `design` seat, `single-worker@v1` | 15–45 s warm, 30–65 s cold/compacted | Single node (`D-RC3`), warm prompt cache, narrow Markdown scope |
| Gate and squash landing | `tillr-gate` and `tillr-land` | 3–10 s | Out-of-pass settlement and `--scope-to-change` documents-only checks (`D-RC5`) |
| Save check and reply | `tillr-drain` | under 1 s | Blob-match check on `<root>/<doc>`, canonical store receipt, and origin sink (`D-RC6`) |

---

## 2. The comment track through the drain

Owner review comments run on their own `comment` track, separate from `ordinary` and ahead of `express`, so a short question ruling never waits behind long design drafts or prose rewrites.

### 2.1. The four tracks compared

| Track | Items | Planner order (`queueOrderSQL`) | Worktree and concurrency | Seat and workflow | Detours skipped | Gate scope |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **Repair** | `fixer-main-*` trunk and tooling repairs | 1st (`CASE` 0) | Trunk fixer desk or free lane | `build`, `single-worker@v1` | Triage, prose rewrite, open-question hold | Touched check scope |
| **Comment** | `item-comments-<doc>-<N>` | 2nd (`CASE` 1), FIFO by `rowid` (`D-RC2`) | `desk-<doc>` (`D-RC8`); borrows idle express capacity first, overflowing up to `comments.max_running` ([`OQ-RC1`](#OQ-RC1)) | `design`, `single-worker@v1` (`D-RC3`) | Triage, prose rewrite, the document's own open-question hold | Documents-only checks (`D-RC5`) |
| **Express** | Ideas, requests by default, express blocks | After `rewrite-item-*` (`CASE` 2), by rank | Express slots, falling back to ordinary lanes | Item's seat and workflow | Triage for ideas and requests | Changed-path scope |
| **Ordinary** | Document blocks, `tillr item request --ordinary` | After `rewrite-item-*` (`CASE` 2), by rank | Ordinary lanes only | Seat's default workflow | None | Full applicable gate |

### 2.2. Precedence, worktrees, and capacity

- **Ahead of rewrites and express work, FIFO by filing order (`D-RC2`).** `queueOrderSQL` (`tools/tillr-drain/drain/plan.go`) orders `fixer-main-*` first (`0`), `item-comments-*` second (`1`), `rewrite-item-*` third (`2`), and all other items fourth (`3`), tie-breaking `item-comments-*` by ascending SQLite `rowid`. `TakeCommentsWithSource` writes no `"0m"` rank string, so a later comment batch never jumps ahead of an earlier waiting batch and queue order does not churn on transient comment items.
- **Unconditional `desk-<doc>` routing, with or without Vantage (`D-RC8`).** `deskDocument` (`tools/tillr-drain/drain/comments.go`) routes every comment item and every single-document `design`-seat run — resolved from `row.DesignDoc` (including mirrored `item-design-<slug>` rows and fenceless single-document `design` requests under `R-VO2`) or a single `.md` entry in `row.Allowed`, regardless of whether `[comments]` is configured — to `<lane-root>/desk-<doc>/worktree`. Because the `pi` adapter resolves `--session <id>` by working directory, staging every single-document `design` run at `desk-<doc>` guarantees a warm transcript exists before the first comment arrives and serializes concurrent edits to `<doc>`.
- **Express-borrowing capacity with overflow ([`OQ-RC1`](#OQ-RC1), Option A).** `borrowExpressSlot` (`tools/tillr-drain/drain/plan.go`) spends one idle `[lanes] express` concurrency slot (an idle `express-*` lane with named lanes, or one of the `[lanes] express` slots in item-worktree mode) for each running or newly dispatched comment desk, and `tools/tillr-view/running_work.go` counts running comment desks in `express_running`. When unrelated express work occupies every express slot, comment desks still start immediately up to `commentsMaxRunning` (`comments.max_running`, defaulting to `3` in `tools/tillr/settings/settings.go`).

### 2.3. Seat, workflow, and session reuse

- **Seat and one-node workflow (`D-RC3`).** Every comment item runs on the `design` seat and `selectWorkflow` / `selectWorkflowFromStored` (`tools/tillr-drain/drain/workflow_defaults.go`) pins `item.IsCommentItem` to `single-worker@v1` ahead of `[workflows.default]`. Repository defaults such as `design = "scouted-design@v1"` still govern multi-file design drafts without splitting a comment turn across multiple nodes. Comment items also bypass prose-rewrite and document triage (`tools/tillr-drain/internal/docintake/document_prerequisite.go`).
- **Session dispatch.** `chooseDesigner` (`tools/tillr-drain/drain/designer.go`) reuses the document's last designer at `desk-<doc>`: warm inside the provider's cache lifetime, compacted above the token threshold, or fresh when no designer exists, the seat changed, or resume fails. [Designer sessions](./tillr-designer-sessions.md#choosing-at-dispatch) documents the selection rules and compaction recovery.

### 2.4. Multi-document splitting and coalescing

Intake splits and coalesces strictly **by target document** (`D-RC4`):

1. **Same-document folding.** Multiple comments on one document in a single intake fold into one `item-comments-<doc>-<N>` so the designer reconciles them in one turn, gate, and landing.
2. **Transactional multi-document splitting.** `tillr item comment --batch` (`tools/tillr-item/comments.go`) groups entries by normalized document path and calls `TakeCommentsWithSource` for each document inside one `store.WriteTx`. Each document's item runs at its own `desk-<doc>` in parallel (up to `comments.max_running`), holds only items touching its own document, and lands and replies independently. Overlapping edits to a shared roadmap reconcile through `Trunk.Squash` and conflict repair ([landing principles §2](../design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch)).
3. **`in-queue` coalescing versus post-dispatch freezing.** In `TakeCommentsWithSource` (`tools/tillr-item/item/comments.go`), if `<doc>` already has a `comment_batches` row whose item is still `in-queue`, the new comments append to that batch in place. Once item `<N>` has dispatched, its batch is frozen and new comments open `item-comments-<doc>-<N+1>`, which waits for `desk-<doc>` until `<N>` lands and then resumes the warm session on top of `<N>`'s commit.

---

## 3. Native question reader and `ReviewAdapter` seam

### 3.1. Supported inputs

- **CLI relay (`tillr item comment`).** `commentFace` (`tools/tillr-item/comments.go`) accepts `--doc`, optional `--question` or `--anchor`, `--body`, optional `--wait` (and `--timeout`), or `--batch <file-or-stdin>` reading newline-delimited JSON `{doc, question?, anchor?, body}` entries. Entries receive `source = "cli"`.
- **Delivered Vantage comments (`tillr item comments take`).** Preserves each comment's Vantage ID and round with `source = "vantage"` so the reply file matches the reviewer's thread.
- **Hand-edited `**Answer:**` blocks are not a supported input ([`OQ-RC3`](#OQ-RC3)).** `tools/tillr/docquestions` tolerates `**Answer:**` blocks without breaking, and tillr builds no intake for them.
- **No runtime Vantage HTTP polling ([`OQ-RC2`](#OQ-RC2), [`OQ-RC4`](#OQ-RC4)).** Runtime Vantage HTTP calls (`intakeComments`, `checkCommentDispatch`, `confirmCommentReplies`) were retired from the drain in `63022b94` (`rg -n 'intakeComments|checkCommentDispatch|confirmCommentReplies' tools/tillr-drain` returns nothing). Fetching pending comments from a Vantage server lives in the [roadmap icebox](../tillr/roadmap.md#icebox).

### 3.2. One named seam: `ReviewAdapter` (`tools/tillr/vantage`)

Only two Vantage-specific operations sit behind `ReviewAdapter` (`tools/tillr/vantage/review_adapter.go`, `D-RC7`):

- **`DeliverReplies(root, itemID, body)`** atomically writes `<root>/.vantage/inbox/<itemID>.jsonl` via temp file, `Sync`, `Rename`, and directory `Sync`, with no network call.
- **`QuestionLink(doc, questionID)`** formats `<BaseURL>/#/<doc>` (or `<BaseURL>/#/<doc>#<anchor>`) for a reader's browser without checking or assuming URL reachability from inside tillr's environment.

| Subsystem | tillr native | Vantage-specific |
| :--- | :--- | :--- |
| **Settings** | `[comments]` is valid without `vantage_url`. `(*Comments).EffectivePaths` defaults `paths` to `["docs/design"]` in a document-fed `git-landing` store (`tools/tillr/settings/settings.go`). | Optional `comments.vantage_url` base URL, used only for `ReviewAdapter.QuestionLink`. |
| **Question and stage reader** | Shared Go package [`tools/tillr/docquestions`](../../tools/tillr/docquestions/docquestions.go), used by `tillr-item`, `tillr-drain`, and `tillr-view`: parses `.vantage.toml` `[planning.stages]` when present (falling back to built-in stage-role defaults), frontmatter (`stage`, `status`, `depends-on`), `## Decision Ledger` IDs, and `## Open Questions` entries (numbered or bulleted, `<!-- vantage: question … -->` HTML comments, and `**Answer:**` blocks). | None at runtime (`vantage-check index` is exercised only in parity tests). |
| **Comment intake** | `TakeCommentsWithSource` records `CommentBatch` with `source = "cli"` or `"vantage"`. | None (no HTTP polling, pre-claim HTTP check, or post-delivery HTTP confirmation). |
| **Item criteria** | `c1`: address every batch comment in `<doc>` (or answer with zero diff) and summarize in `replies.jsonl` with recorded-versus-built status; `c2`: configured document gate checks pass on `<doc>`; `c3`: `replies.jsonl` has one valid JSON line per comment ID. | `vantage-check <doc>` runs under `c2` only when the repository's gate declares it. |
| **Worker prompt and artifacts** | Neutral wording in `commentThreadTask` (`tools/tillr-drain/drain/comments.go`), `<lane-dir>/scratch/<run-id>/replies.jsonl`, and `commentInventory` of remaining open questions and held items. | `.vantage/` path exclusion when present; `.vantage/inbox/<item_id>.jsonl` written by `ReviewAdapter.DeliverReplies` and never by the worker. |
| **Reply delivery and UI** | Save barrier on `<root>/<doc>`, canonical `comment_deliveries` receipt, `tillr item comment --wait` / `show`, and Observatory rendering. | Atomic inbox write only for `source == "vantage"`; optional link via `ReviewAdapter.QuestionLink` when `vantage_url` is set. |

---

## 4. Comment response delivery and recorded-versus-built replies

### 4.1. Delivery waits for the saved document on disk

A reviewer reading `<root>/<doc>` in Vantage or an editor sees the working-tree file on disk when the reply arrives. One save barrier therefore holds for every arrival source (`D-RC6`):

1. **Worker output.** During its turn, the designer writes `<lane-dir>/scratch/<run-id>/replies.jsonl` (`run.ScratchDir` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)): one JSON object per batch comment, `{"id": "<comment_id>", "round": <n>, "summary": "<plain-English reply>"}`.
2. **Save barrier on committed revisions.** `deliverCommentReplies` (`tools/tillr-drain/drain/comments.go`) persists a `comment_deliveries` row (`written = 0`) recording `run_id`, `item_id`, `document`, `blob_id`, `body`, `source`, `landed_commit`, `touched`, and `summaries`. `writeCommentDelivery` compares `<root>/<doc>` in the served checkout against `blob_id`; if local uncommitted bytes differ, `written` stays `0` and later passes retry without losing the reply.
3. **Zero-diff answers.** When the run finished with zero diff because the comment required only an explanation, `<root>/<doc>` already matches the trunk, so delivery completes immediately on settlement with empty `landed_commit`.
4. **Canonical receipt and source-gated sink.** Once the barrier passes, `writeCommentDelivery` invokes `(vantage.ReviewAdapter{}).DeliverReplies` **only when `source == "vantage"`**, then marks `written = 1` and stamps `delivered_at` in `comment_deliveries`:
   - **Source `vantage`:** `.vantage/inbox/<item_id>.jsonl` is written atomically without contacting a server.
   - **Source `cli`:** no `.vantage/inbox/` file is written; `tillr item comment --wait` unblocks on `ReadCommentReceipt` (`tools/tillr-item/itemmeta/comment_receipt.go`) with `Delivered == true` and prints the landed commit, touched paths, and per-comment summaries. `tillr item comment show <item-id>` and the Observatory (`tools/tillr-view/designers.go`, `Designers.tsx`) render the same canonical receipt at any time.

### 4.2. What every reply states about work recorded vs built

A comment turn's write scope is confined to `{<doc>, <doc>-plan.md, linking roadmaps}` — it updates designs and plans and never edits code. At stage time, `commentInventory` (`tools/tillr-drain/drain/comments.go`) appends `<doc>`'s remaining open questions, stored items held on `<doc>`, and companion-plan availability to `commentThreadTask`. Every reply `summary` states **both what changed in the saved document and the build status of any implied implementation work**, covering four cases:

| Case | Required content of `summary` |
| :--- | :--- |
| **1. Answer only (no edit)** | Answers the question from verified tree evidence and states that `<doc>` was not modified. |
| **2. Document-only or already live** | Names the updated section or ledger row and states that no code build is owed. |
| **3. Recorded and queued to build** | Names the compacted ledger row or section (and `stage: DECIDED` transition when the last question closed per [`R-DT1`](../design/tillr-design-to-planning-transition.md#52-the-binary-exit-outcome-1-more-help-needed-vs-outcome-2-straight-to-planning)) plus the companion plan or unblocked item, and states explicitly **that the code is not built yet**. |
| **4. Recorded, still held on other open questions** | Names what was saved, states **not built yet**, and lists the open questions still holding the design or its dependent steps ([`OQ-PR21`](../tillr/decision-provenance-review.md#OQ-PR21), [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)). |

---

## 5. Current defaults and store tables

| Surface | Value / Schema | Defined in |
| :--- | :--- | :--- |
| Default comment desk concurrency cap | `comments.max_running = 3` | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), `commentsMaxRunning` in [`tools/tillr-drain/drain/comments.go`](../../tools/tillr-drain/drain/comments.go) |
| Default comment paths in document-fed `git-landing` | `["docs/design"]` | `(*Comments).EffectivePaths` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) |
| Comment track workflow pin | `"single-worker@v1"` | [`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go) |
| Batch storage | `comment_batches(item_id, document, batch)` | [`tools/tillr-item/item/comments.go`](../../tools/tillr-item/item/comments.go) |
| Canonical reply receipt storage | `comment_deliveries(run_id, item_id, document, blob_id, body, written, source, landed_commit, delivered_at, touched, summaries)` | [`tools/tillr-drain/internal/storelog/schema.go`](../../tools/tillr-drain/internal/storelog/schema.go), [`tools/tillr-item/itemmeta/comment_receipt.go`](../../tools/tillr-item/itemmeta/comment_receipt.go) |
| Wait timeout for `tillr item comment --wait` | `--timeout` default `5m` | [`tools/tillr-item/comments.go`](../../tools/tillr-item/comments.go) |

---

## 6. Why it's this way

The owner's direction of 2026-11-19 (*"there should be a standing rule, and perhaps even a special track for, vantage comments. we 'work well with vantage' but we don't require it."*) and the [`OQ-RC1`](#OQ-RC1) to [`OQ-RC4`](#OQ-RC4) rows below record the owner's dated words; where the operator or designer interpreted a remark ([`OQ-RC2`](#OQ-RC2) to [`OQ-RC4`](#OQ-RC4)), the row names that reading explicitly. [`D-RC1`](#D-RC1) to [`D-RC8`](#D-RC8) are engineering decisions made by the designer, and the owner may overturn any of them. The design also rests on the owner's rulings [`OQ-VO4`](../design/tillr-vocabulary.md#OQ-VO4), [`OQ-VO5`](../design/tillr-vocabulary.md#OQ-VO5), `R-VO2` ([the vocabulary](../design/tillr-vocabulary.md#51-the-work-and-its-statement)), [`OQ-EL1`](../design/tillr-early-design-landing.md#OQ-EL1), [`R-DT1`](../design/tillr-design-to-planning-transition.md#11-the-2026-11-22-ruling), [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8), [`OQ-PR12`](../tillr/decision-provenance-review.md#OQ-PR12), [`OQ-PR14`](../tillr/decision-provenance-review.md#OQ-PR14), [`OQ-PR21`](../tillr/decision-provenance-review.md#OQ-PR21), and [`OQ-PR22`](../tillr/decision-provenance-review.md#OQ-PR22).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-RC1"></a>[`OQ-RC1`](#OQ-RC1) | **Owner ruling: option A.** A comment desk borrows idle express capacity first and overflows past it: *"Option A — keeps lanes.express meaningful and visible on the board while guaranteeing comments never wait behind slow express ideas or requests."* | 2026-11-20 | [Capacity](#22-precedence-worktrees-and-capacity) | Yes (`0bef1e71`) |
| <a id="OQ-RC2"></a>[`OQ-RC2`](#OQ-RC2) | **Owner ruling (with the operator's reading that there is no poller to debounce):** *"I don't understand at all what this is polling for. Vantage never updates documents. It doesn't write to the repo. Other than consuming comments and deleting that one delivered file it doesn't do literally anything so I'm not even sure what you're talking about here."* | 2026-11-20 | [Supported inputs](#31-supported-inputs) | Yes (`63022b94`) |
| <a id="OQ-RC3"></a>[`OQ-RC3`](#OQ-RC3) | **Owner ruling (with the designer's reading to tolerate hand edits to an answer block and build no intake for them):** *"I don't anticipate this being something we have to do. I have never edited these answers myself. I always have agents do it. And at this point, we're agents going to be aware of Tiller. So let's protect ourselves so we don't just get broken from this. But otherwise, let's ignore this as much as possible."* | 2026-11-20 | [Supported inputs](#31-supported-inputs) | Yes (`2127d3a5`) |
| <a id="OQ-RC4"></a>[`OQ-RC4`](#OQ-RC4) | **Owner ruling (with the operator's reading that server comment polling goes to the icebox and tracked settings need no server intake):** *"Not sure what you're talking about here. You talking about we could go ping Vantage and reach out for comments. I don't want to do that yet. It's an interesting idea to put in the icebox, but I don't want to do that. The only Vantage integration here is purely we know about replying to Vantage design comments and putting them through their paces. And other than that, it's just that... We can provide a link from the observatory with the base URL filled in. That's the only thing we do with that base URL. It's not even assumed to be accessible from inside the jail where Tiller is operating."* | 2026-11-20 | [Vantage seam](#32-one-named-seam-reviewadapter-toolstillrvantage), [Roadmap icebox](../tillr/roadmap.md#icebox) | Yes (`63022b94`) |
| <a id="D-RC1"></a>[`D-RC1`](#D-RC1) | **Designer's decision; the owner may overturn this.** Only a `design`-seat run inside the drain edits a design document; an operator relaying an owner comment or question ruling files `tillr item comment` within seconds with no exploration first, and never `tillr item request`, which refuses `--question`. | 2026-11-19 | [Section 1.1](#11-who-acts-and-what-the-operator-never-does) | Yes (`63022b94`) |
| <a id="D-RC2"></a>[`D-RC2`](#D-RC2) | **Designer's decision; the owner may overturn this.** Comment items order after trunk and tooling repairs and ahead of rewrite items and all express and ordinary items, first-in, first-out by batch, without writing rank strings. | 2026-11-19 | [Section 2.2](#22-precedence-worktrees-and-capacity) | Yes (`0bef1e71`) |
| <a id="D-RC3"></a>[`D-RC3`](#D-RC3) | **Designer's decision; the owner may overturn this.** A comment item is pinned to `single-worker@v1` ahead of `[workflows.default]`, and bypasses the prose rewrite and triage. | 2026-11-19 | [Section 2.3](#23-seat-workflow-and-session-reuse) | Yes (`0bef1e71`) |
| <a id="D-RC4"></a>[`D-RC4`](#D-RC4) | **Designer's decision; the owner may overturn this.** A multi-document intake splits into one item per target document in one transaction; a new comment for a document appends to an undispatched batch and opens the next item once the earlier one has dispatched. | 2026-11-19 | [Section 2.4](#24-multi-document-splitting-and-coalescing) | Yes (`63022b94`, `0bef1e71`) |
| <a id="D-RC5"></a>[`D-RC5`](#D-RC5) | **Designer's decision; the owner may overturn this.** A Markdown-only comment run settles on exit without waiting for unrelated runs and executes only gate checks that apply to Markdown documents. | 2026-11-19 | [Section 1.2](#12-event-flow-from-comment-arrival-to-reply) | Yes (`examine_coordinator.go`, `change_gate.go`, `63022b94`) |
| <a id="D-RC6"></a>[`D-RC6`](#D-RC6) | **Designer's decision; the owner may overturn this.** Reply delivery waits until the landing is recorded and `<root>/<doc>` matches the landed blob, or the run was a zero-diff answer; it writes a canonical store receipt, and every reply summary states both the saved document changes and whether implied code work is document-only, queued and not built, or held on open questions. | 2026-11-19 | [Section 4](#4-comment-response-delivery-and-recorded-versus-built-replies) | Yes (`949cf458`) |
| <a id="D-RC7"></a>[`D-RC7`](#D-RC7) | **Designer's decision; the owner may overturn this.** Only inbox reply delivery and Observatory link formatting sit behind `ReviewAdapter` in `tools/tillr/vantage`; question and stage parsing moves to the shared Go package `tools/tillr/docquestions` across `tillr-item`, `tillr-drain`, and `tillr-view`, and `[comments]` requires no Vantage URL. | 2026-11-19, amended 2026-11-27 | [Section 3.2](#32-one-named-seam-reviewadapter-toolstillrvantage) | Yes (`2127d3a5`, `63022b94`) |
| <a id="D-RC8"></a>[`D-RC8`](#D-RC8) | **Designer's decision; the owner may overturn this.** A single-document `design`-seat run in a `git-landing` store (`row.DesignDoc` or a single `.md` entry in `row.Allowed`, including mirrored `item-design-<slug>` rows and fenceless single-document `design` requests) always stages at `desk-<doc>`, with or without `[comments]`, so a warm transcript exists there before the first comment arrives. | 2026-11-19, amended 2026-11-27 | [Section 2.2](#22-precedence-worktrees-and-capacity) | Yes (`2127d3a5`) |
