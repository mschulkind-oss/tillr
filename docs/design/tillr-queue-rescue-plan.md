---
title: "One clean way to run only the rescue work, hold the rest, and put it all back - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - tillr-queue-rescue.md
summary: "Seven-task implementation plan (qr1–qr7) for docs/design/tillr-queue-rescue.md: post-filing tillr item class edits (qr7, OQ-QR3) are built on main (ef2b8519); remaining tasks qr1–qr6 - non-closing single-item holds and pause retention (qr1), queue rescue overlay and exact state restoration (qr2), mechanical --until trunk-green and set-finished auto-exit (qr3), rescue status read face and Observatory banners (qr4), drain-native automatic red-trunk stall entry plus .tillr.toml overrides and mechanic-mediated entry (qr5, OQ-QR1), and scope-based non-interfering hold policy (qr6, OQ-QR2) - carry zero open-question waits."
vantage:
  status-chip: true
---

# One clean way to run only the rescue work, hold the rest, and put it all back - implementation plan

**Design:** [`tillr-queue-rescue.md`](./tillr-queue-rescue.md)
**Dependency review:** `a20b8b53b2039dd8c20850b64f8a2189c37f9d18` (2026-12-22)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`qr1` through `qr7`), seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-QR1`](./tillr-queue-rescue.md#D-QR1)–[`D-QR7`](./tillr-queue-rescue.md#D-QR7)) translating [Section 9 of the parent design](./tillr-queue-rescue.md#9-build-slices), reconciled with the owner's 2026-12-02 rulings on [`OQ-QR1`](./tillr-queue-rescue.md#OQ-QR1), [`OQ-QR2`](./tillr-queue-rescue.md#OQ-QR2), and [`OQ-QR3`](./tillr-queue-rescue.md#OQ-QR3). **Task `qr7` (`tillr item class`, [`OQ-QR3`](./tillr-queue-rescue.md#OQ-QR3)) is built on `main` (`ef2b8519`).** Remaining tasks (`qr1` through `qr6`) carry zero open-question waits (`Waits on questions: none`).

Sequential `After:` edges (`qr1 -> qr2`, `qr2 -> qr3`, `qr2 -> qr4`, `qr3 -> qr5`, `qr2 -> qr6`, plus independent `qr7`) keep each landing small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and avoid concurrent-lane collisions across `tools/tillr-drain/`, `tools/tillr-item/`, `tools/tillr-view/`, and `tools/tillr/`.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `qr1` through `qr6` touch `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` file directly in `tools/tillr-drain/drain/` (place new rescue/hold domain logic under `tools/tillr-drain/internal/rescue/` with a `// tillr-arch:` header in `doc.go`), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings.
2. **Module boundary (`go-edges`).** [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) imports only `tools/tillr` and must never import `tools/tillr-drain` or `tools/tillr-run`. Any shared rescue admission contract needed by `tillr item request --rescue` stays in `tools/tillr` or `tools/tillr-cli` orchestration rather than adding a `tillr-item -> tillr-drain` edge.
3. **Event contract, pack mirror, Go formatting, and `tillrdocs`.** Register every new `drain.*` event kind in both [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json). Stage new Go files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md`.
4. **General-advice plan, update in place.** Implementers may refine the companion plan and parent design in the same change when the tree invalidates an implementation detail ([operating ruling 2.4](../reference/operating-rulings.md#24-companion-plans-are-general-advice-no-design-blob-restamping)). There is no design blob stamp to refresh, and implementation tasks must not re-decide the owner's settled [`OQ-QR1`](./tillr-queue-rescue.md#OQ-QR1)–[`OQ-QR3`](./tillr-queue-rescue.md#OQ-QR3) policy.

## Tasks

### Task qr1: Non-closing single-item holds (generic `holds`, `tillr drain hold` / `unhold`, worker + `verify` pause retention, and `why` / `waiting` rules)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Creates:** `tools/tillr-drain/internal/rescue/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./eventcontract && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/rescue ./internal/storelog ./drain -run 'Hold|Pause|TestEveryReasonConstantHasAHoldRule' && go -C tools/tillr-view test . -run 'TestWaitingEveryDrainReasonHasARule|Waiting' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) and [`tools/tillr-item/item/hold.go`](../../tools/tillr-item/item/hold.go) compatibly extend the existing generic `holds` state machine with the typed `item-hold` cause and nullable `why`, `until_kind`, `until_target`, `paused_run_id`, and `evidence_json` fields (preserving all seeded pre-migration rows), and [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) plus [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) register `drain.item-held` and `drain.item-unheld`; no parallel `item_holds` table is introduced ([Section 5.1](./tillr-queue-rescue.md#51-store-tables-and-registered-events-d-qr6), [`D-QR6`](./tillr-queue-rescue.md#D-QR6)).
  - **c2:** [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) and the new internal package under `tools/tillr-drain/internal/rescue/` implement `tillr drain hold --item <id> --why <text> [--by <actor>] [--until manual|item:<id>|check:<id>]` and `tillr drain unhold --item <id> [--by <actor>] [--why <text>]`: record or transition the generic `item-hold` row and `evidence_json` atomically in `WriteTx` before signaling `run.RequestPause` ([`tools/tillr-run/run/pause.go`](../../tools/tillr-run/run/pause.go)), refuse terminal items with exit `2`, treat duplicate holds idempotently, and auto-clear `item:<id>` / `check:<id>` holds at pass start ([Section 3.1](./tillr-queue-rescue.md#31-standalone-single-item-hold-and-unhold-commands-d-qr4), [`D-QR4`](./tillr-queue-rescue.md#D-QR4)).
  - **c3:** [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go), [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), and [`tools/tillr-drain/drain/refs.go`](../../tools/tillr-drain/drain/refs.go) keep held items out of `runContinuation` and new node/judge/land dispatch without closing `items.state`, preserve `judge.json` (`errJudgePaused`), `gate.verdict`, item worktrees, and `refs/tillr/runs/<run_id>` untouched, release concurrency slots once child processes exit, and resume the saved node and candidate with zero charged attempts on `unhold` ([Section 3.2](./tillr-queue-rescue.md#32-what-happens-to-a-started-items-live-run-lane-and-candidate-across-all-six-in-flight-sub-states-d-qr4), [`D-QR4`](./tillr-queue-rescue.md#D-QR4)).
  - **c4:** `ReasonItemHeld` (`"item-held"`) and `ReasonItemPaused` (`"item-paused"`) are exported in `tools/tillr-drain/drain` and registered in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), surfaced with dynamic mover accuracy in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), and documented in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) (no flag table) and [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md).
  - **c5:** Targeted tests cover holding a live worker run, holding a live `verify` run (`judge.json` preserved and resumed without re-running `build`), holding a gated candidate before `Land`, automatic `--until item:<id>` clearing, `TestEveryReasonConstantHasAHoldRule`, `TestWaitingEveryDrainReasonHasARule`, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task qr2: Queue rescue overlay (`drain_rescue`, `tillr drain rescue` enter / `--add` / `--remove` / `--end`, `tillr item request --rescue`, and exact state restoration)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qr1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./eventcontract && go -C tools/tillr-item test ./item . -run 'Request|Rescue' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/rescue ./internal/storelog ./drain -run 'Rescue|Hold|TestEveryReasonConstantHasAHoldRule' && go -C tools/tillr-view test . -run 'TestWaitingEveryDrainReasonHasARule|Waiting' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/storelog/schema.go`](../../tools/tillr-drain/internal/storelog/schema.go) registers `drain_rescue` with the `drain_rescue_one_active` unique partial index (`WHERE ended_at IS NULL`) and widens `drain_runtime_config`'s `source` check to allow `'rescue'` (including migration of pre-existing stores), and [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) plus [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) register `drain.rescue-entered`, `drain.rescue-updated`, and `drain.rescue-ended` ([Section 5.1](./tillr-queue-rescue.md#51-store-tables-and-registered-events-d-qr6), [`D-QR6`](./tillr-queue-rescue.md#D-QR6)).
  - **c2:** [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) and `tools/tillr-drain/internal/rescue/` implement `tillr drain rescue` entry (`--why`, `--by`, `--trunk-red`, repeatable `--item`, `--lanes`, `--keep-running`, `--hold-express` / `--allow-express`, `--until`), `--add` / `--remove`, and `--end`, with exit `2` usage validation and `allow-non-interfering` as the default express/scope policy per [`OQ-QR2`](./tillr-queue-rescue.md#OQ-QR2) ([Section 2.1](./tillr-queue-rescue.md#21-commands-to-enter-adjust-inspect-and-leave-d-qr1), [`D-QR1`](./tillr-queue-rescue.md#D-QR1)).
  - **c3:** [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go), and [`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go) compute transitive rescue admission (`--trunk-red` matching `TrunkFixerPrefix` / `FlakyRepairPrefix` / `IsRemoteSyncItem`, explicit `--item` IDs, and open `item_splits` / `blocked_by` children minus `--remove`), evaluate it as an additional predicate after ordinary dispatch scope and before `ordinaryAgentSlotOpen` ([`D-QR5`](./tillr-queue-rescue.md#D-QR5)), pause non-admitted live runs via `qr1`'s mechanism (with crash-recovery `reconcileHeldRuns`), snapshot `prior_lanes_json`, and on `--end` restore `ordinary_lanes` only if `source == 'rescue'` while leaving `items.*`, all generic `item-hold` rows (including newer mid-rescue holds), and `dispatch_intake_sources` untouched. Exit releases only the rescue cause for `paused_runs_json`; it resumes a run at its saved attempt only after every independent hold and planner guard clears, and `restored_json` separates released rescue pauses from runs that remain paused ([Section 2.2](./tillr-queue-rescue.md#22-how-the-admitted-set-is-named-and-what-happens-to-newly-filed-items-d-qr2), [Section 2.3](./tillr-queue-rescue.md#23-proof-that-leaving-restores-exactly-what-entering-changed-d-qr3), [`D-QR2`](./tillr-queue-rescue.md#D-QR2), [`D-QR3`](./tillr-queue-rescue.md#D-QR3)).
  - **c4:** [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) and [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) (preserving `go-edges`) support `tillr item request --rescue` to append a newly filed repair into the active rescue's `admitted_json.explicit_items` (refusing with exit `2` when no rescue is active).
  - **c5:** `ReasonRescueHeld` (`"rescue-held"`) and `ReasonRescuePaused` (`"rescue-paused"`) are exported in `tools/tillr-drain/drain`, registered in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), and rendered in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) with dynamic mover escalation to `"needs you"` when admitted repairs block on `owner` or `until_kind == 'manual'` has zero active work ([Section 5.2](./tillr-queue-rescue.md#52-what-tillr-drain-why-and-tillr-view-waiting-show-d-qr7), [`D-QR7`](./tillr-queue-rescue.md#D-QR7)).
  - **c6:** Targeted tests verify exact pre/post-rescue restoration (including mid-rescue `scale` override, pre-existing generic `item-hold` rows, and the sequence “rescue pauses run -> operator adds `item-hold` -> rescue ends -> run stays paused with its attempt/evidence -> standalone unhold -> run resumes”), `restored_json` distinguishes that still-held run from released rescue pauses, and non-mutation and composition with `dispatch_intake_sources`; they also cover transitive split/blocker admission, `--rescue` filing, `reconcileHeldRuns`, dynamic mover escalation, `TestEveryReasonConstantHasAHoldRule`, `TestWaitingEveryDrainReasonHasARule`, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task qr3: Mechanical `--until trunk-green` and `--until set-finished` auto-exit on pass start

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qr2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/rescue ./drain -run 'RescueUntil|RescueAutoExit|RescueTrunkGreen|RescueSetFinished' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) and `tools/tillr-drain/internal/rescue/` evaluate the active rescue's `until_kind` at the start of every drain pass: `trunk-green` clears automatically when `refs/tillr/green == refs/heads/<trunk>`, no active trunk proof is still running on an older commit, and every explicit `--item`-admitted item plus open `fixer-main-*` has reached `landed`, `resolved-elsewhere`, or `closed`; `set-finished` clears automatically when every admitted item and transitive split child is terminal ([Section 2.1](./tillr-queue-rescue.md#21-commands-to-enter-adjust-inspect-and-leave-d-qr1), [Section 7.1](./tillr-queue-rescue.md#71-check-against-all-eighteen-principles-in-docsdesignlanding-principlesmd)).
  - **c2:** Auto-exit ignores `disabled` flaky checks ([`D-GR21`](../reference/gate.md#D-GR21)), runs the exact same restoration path as `tillr drain rescue --end` (`restored_json`, `drain.rescue-ended` with `ended_by = "loop"`), and wakes dispatch without an operator session attached; only paused runs and held items with no remaining independent hold or planner guard become eligible immediately, while `restored_json` names those that remain paused.
  - **c3:** Targeted tests in `tools/tillr-drain` prove unattended auto-restoration on `trunk-green` and `set-finished`, prove `disabled` flaky checks do not trap a `trunk-green` rescue open, and pass `TestArchitecture`, `just format`, and `just pack-sync`.

### Task qr4: Read face `tillr drain rescue [--status] [--json]` and rescue banners in `why`, `status`, and Observatory

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qr2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/rescue ./drain . -run 'RescueStatus|Why|Rescue' && go -C tools/tillr-view test . -run 'Status|Waiting|Rescue' && npm --prefix tools/tillr-view/web test -- --run && npm --prefix tools/tillr-view/web run typecheck && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) implements read-only `tillr drain rescue` (bare invocation aliases `--status`) and `tillr drain rescue --status [--json]`, reporting `"rescue: none active"` when idle and, when active, intervention metadata, `evidence_json`, admitted running/queued/landed counts, mid-flight paused runs (node, candidate SHA, resume mode), held queue counts (separating `rescue-held` from pre-existing `item-held`), and the exact restore diff ([Section 5.3](./tillr-queue-rescue.md#53-the-dedicated-rescue-read-face-and-observatory-banner-d-qr7), [`D-QR7`](./tillr-queue-rescue.md#D-QR7)).
  - **c2:** [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go), [`tools/tillr-view/status_store.go`](../../tools/tillr-view/status_store.go), [`tools/tillr-view/payloads.go`](../../tools/tillr-view/payloads.go), and [`tools/tillr-view/web/src/components/ObservatoryHeaderBar.tsx`](../../tools/tillr-view/web/src/components/ObservatoryHeaderBar.tsx) surface a top rescue banner whenever an active `drain_rescue` row exists (`ended_at IS NULL`), with zero mutations on any read face.
  - **c3:** Targeted Go CLI/JSON/view tests and Vitest tests cover active and idle rescue status output and banners; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task qr5: Drain-native automatic red-trunk stall entry, `.tillr.toml` `[rescue]` overrides, and mechanic-mediated entry

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qr3
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Per [`OQ-QR1`](./tillr-queue-rescue.md#OQ-QR1) (2026-12-02 owner ruling, combination: automatic + per-project overridable + drain-native under Principle Zero / `R-OD1`), add `[rescue]` settings (`auto_entry`, `auto_unproved_landings`, `auto_repair_refusals`, `auto_proof_deferrals`, `express_policy`) in `tools/tillr/settings` so every threshold and policy is overridable per project in `.tillr.toml`, implement drain-native `trigger_kind = 'auto-threshold'` rescue entry (`--trunk-red --until trunk-green`) in `tools/tillr-drain` without requiring an operator/whale session, and grant `tools/tillr-drain/internal/mechanic/` mediated `tillr drain rescue --trunk-red --until trunk-green` invocation with `trigger_kind = 'mechanic'` ([Section 6](./tillr-queue-rescue.md#6-whether-the-loop-should-enter-rescue-mode-itself)).
  - **c2:** Targeted tests verify automatic compound-threshold entry (including non-firing on a healthy busy trunk and per-project `.tillr.toml` overrides / disabling), mechanic-mediated entry, `TestArchitecture`, `just format`, and `just pack-sync`.
- **Verify:** `go -C tools/tillr test ./settings && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/rescue ./internal/mechanic ./drain -run 'RescueAuto|RescueMechanic' && tools/gate/repo-gate pack-sync`

### Task qr6: Scope-based non-interfering rescue hold policy

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qr2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/rescue ./drain -run 'RescueExpress|RescueScope' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Implement the scope-based hold default settled by [`OQ-QR2`](./tillr-queue-rescue.md#OQ-QR2) (2026-12-02 owner ruling: *"we should only hold things that benefit the rescue. obviously designs are irrelevant so should not be held, but I'm sure there are other things as well"*): under the default `allow-non-interfering` policy (overridable per project in `[rescue]` and per episode via `--hold-express` / `--allow-express`), keep `item-design-*`, `item-idea-*`, Vantage design-comment items, and check-disjoint doc-only items unheld while holding non-admitted code/build items that contend with the failing check or advance the broken trunk ([Section 2.2](./tillr-queue-rescue.md#22-how-the-admitted-set-is-named-and-what-happens-to-newly-filed-items-d-qr2)).
  - **c2:** Update [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) and [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md) to document the scope-based default and overrides, and verify with targeted `RescueExpress|RescueScope` tests, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task qr7: Post-filing `tillr item class` convenience command

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item . -run 'Class|Express' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Per [`OQ-QR3`](./tillr-queue-rescue.md#OQ-QR3) (2026-12-02 owner ruling, Option B), add `tillr item class --id <id> --express|--ordinary --why <text>` in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go) and [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go) to update `items.express` in place on non-terminal items, record an `item.update` event with `why`, and preserve all prior runs, attempts, and criteria ([Section 4.2](./tillr-queue-rescue.md#42-post-filing-class-edits-outside-rescues-oq-qr3)).
  - **c2:** Refuse terminal items (`landed`, `resolved-elsewhere`, `closed`) or missing/conflicting `--express`/`--ordinary` flags with exit `2`, document the subcommand in [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) (no flag table), and verify with targeted `tools/tillr-item` tests, `just format`, and `just pack-sync`.
