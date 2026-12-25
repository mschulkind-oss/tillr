---
title: "Handle read-only classify output write failures as mechanical runtime faults"
status: accepted
stage: DECIDED
stage-since: 2026-12-25
updated: 2026-12-25
tags:
  - tillr
  - tillr-drain
  - tillr-run
  - classify
  - confinement
  - obstacles
  - design
summary: "Confirm current-run TILLR_OUTPUTS_DIR writability under read-only lane confinement, settle classify-seat declared-output write failures and invalid obstacle kinds as mechanical runtime faults with one writability-verified retry before routing to conflict-whale, and document the closed obstacle vocabulary in classifyBrief."
vantage:
  status-chip: true
---

# Handle read-only classify output write failures as mechanical runtime faults

**Status:** 2026-12-25. Decided; not built. [`D-COR1`](#D-COR1) through [`D-COR4`](#D-COR4) in the [Decision Ledger](#4-decision-ledger) are the designer's decisions, made in answer to an operator-filed request, and the owner may overturn any of them. No new owner ruling is needed; standing owner rulings already forbid owner holds for mechanical runtime faults.

> **In short.** On `11c124a1` (following `63a44cba` and `5a928068`), `tools/tillr-run` already derives `TILLR_OUTPUTS_DIR` from `TILLR_REPO_ROOT` when set, creates the current run's `TILLR_OUTPUTS_DIR` before installing shims or namespaces, and carves `OutputDir` out as writable (`ReadOnly: false`) from the read-only `.tillr` bind mount. What remains broken in `tools/tillr-drain` is settlement when a read-only `classify` node ends `RESULT: blocked` with an invented obstacle kind (such as `OBSTACLE: delivery-output-read-only`) or an output-writability complaint: `settleNodeFormat` delegates `single-worker` blocks to outer settlement where `workerContract` returns `false` for `classify`, skipping obstacle validation (`workerEndingProblem`) and passing the report straight to `reportedBlock` (and multi-stage workflows call `reportedBlock` directly), which can raise spurious conflicts or hold the item repeatedly. This design keeps current-run confinement as built, treats `classify`-seat declared-output writability failures as mechanical runtime faults with one writability-verified retry before escalating to `conflict-whale` (never `obstacle-owner` or `conflict-owner`), and adds the closed obstacle vocabulary to `classifyBrief`.

**Why it matters.** A build run stopped with `OBSTACLE: definition` on 2026-12-22 because the filed request asked the worker to reproduce a read-only failure from a live drain-confined `classify` run and left an unresolved `or` choice between changing confinement in `tools/tillr-run` and classifying the write failure as an infrastructure fault in `tools/tillr-drain`.

**Needs your ruling:** None. [Conflict and obstacle routing without owner holds](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) and [The whale is optional: abolish `operator_next`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) already settle that mechanical runtime failures never become owner decisions (`conflict-owner` and `obstacle-owner` are retired) and should recover inside `tillr` before waking the whale.

---

## 1. Diagnosis on `11c124a1`

Checked directly on `11c124a1` on 2026-12-25:

1. **Current-run `TILLR_OUTPUTS_DIR` is already writable for read-only `classify` runs.**
   - `PlanDelivery` in [`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go) inserts the read-only `classify` node (`Access: "read_only"`, `Seat: "classify"`, `Outputs: map[string]string{DeliveryOutput: "json"}`).
   - `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) resolves `AccessReadOnly`, sets `TILLR_OUTPUTS_DIR` to `<repo>/.tillr/loop/<run-id>/artifacts` (deriving `<repo>/.tillr` from `TILLR_REPO_ROOT` when set, landed in `5a928068`), calls `os.MkdirAll(outputsDir, 0o755)` before `InstallLaneShims` and `confineLaneRun`, and passes `OutputDir` into both.
   - `laneMountOps` in [`tools/tillr-run/run/lane_confine.go`](../../tools/tillr-run/run/lane_confine.go) (updated in `63a44cba`, implementing [`D-RRO3`](./resumed-review-output-path-confinement.md#D-RRO3)) bind-mounts `<repo>/.tillr` read-only and carves out `OutputDir` with `canonicalPathWithMissing` and `ReadOnly: false` (`ro := c.ReadOnly && dir == targetCanon && targetCanon != artifactCanon`), executed by `bindReadOnly` and `bindWritable` in [`tools/tillr-run/run/triage_guard_linux.go`](../../tools/tillr-run/run/triage_guard_linux.go). When namespaces are unavailable (`laneNSUnavailable` in [`tools/tillr-run/run/lane_confine_linux.go`](../../tools/tillr-run/run/lane_confine_linux.go)), `confineLaneRun` falls back to shims and writes `confinement.jsonl` via `recordConfinementFallback`.
   - `shim__in_allowed` in [`tools/tillr-run/shims/lib/paths.sh`](../../tools/tillr-run/shims/lib/paths.sh) permits writes within `TILLR_OUTPUT_DIR` (pinned by `InstallLaneShims` in [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go)) before `shim_protected_path` refuses writes inside a read-only `TILLR_TARGET_DIR`.
   - `ContinuationOutputsNotice` in [`tools/tillr-drain/internal/flowgraph/continuation_outputs.go`](../../tools/tillr-drain/internal/flowgraph/continuation_outputs.go) (also landed in `63a44cba`) refreshes `TILLR_OUTPUTS_DIR` and declared output paths on retained-session continuations whenever `stage.Access == "read_only" || len(stage.Outputs) > 0`, which includes `classify`.
   - `pi-scout` is an operator backend-policy alias mapped to the generic `run-pi` adapter (illustrated in the example [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json)); no production code in `tools/tillr-run` strips write tools on `AccessReadOnly`.
2. **`OBSTACLE: delivery-output-read-only` is outside the closed obstacle contract, and `classify` bypasses obstacle validation.**
   - `rg -n 'delivery-output-read-only' tools/ config/ docs/` on `11c124a1` returned zero matches.
   - `ObstacleRequired` in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go) defines six closed obstacle kinds (`access`, `definition`, `owner`, `seat`, `tooling`, `trunk`). `ParseObstacle` and `ValidateProblem` reject `delivery-output-read-only` (and `delivery`) as unknown kinds.
   - `classifyBrief` in [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) instructs the seat to end with `RESULT: blocked` and `OBSTACLE: <kind>` with its required fields, without listing the six allowed kinds or their required fields, inviting scouts to invent kinds such as `delivery-output-read-only`.
   - When a `classify` node on `single-worker` ends `RESULT: blocked`, `settleNodeFormat` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) returns `false, nil` to outer settlement in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go). Because `workerContract` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) returns `true` only for `d.Seat == "" || d.Seat == "build"`, `loop.go` skips both `workerEndingProblem` and `routeObstacle` and falls straight into `reportedBlock` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go). Multi-stage workflows with a prepended `classify` node likewise call `reportedBlock` directly in `settleNodeFormat` without validating the obstacle or checking output-path writability.
   - As a result, a `classify` run that fails to write its declared `delivery` output — whether it emits an invented kind (`OBSTACLE: delivery-output-read-only`) or misclassifies the fault as `OBSTACLE: owner` — bypasses writability recovery and escalates into `reportedBlock` / `RouteEscalation` (`conflict-whale`), repeating on re-dispatch and triggering fifth-attempt alerts.

---

## 2. Settled contract

### 2.1 Preserve read-only confinement and current-run writable output carving (`D-COR1`)

`tools/tillr-run` keeps `.tillr/` mounted read-only, `TargetDir` mounted read-only for `AccessReadOnly` runs, prior runs' `.tillr/loop/<prior-run-id>/artifacts` directories immutable ([`D-RRO1`](./resumed-review-output-path-confinement.md#D-RRO1)), and the current run's `OutputDir` (`TILLR_OUTPUTS_DIR`) created via `os.MkdirAll` and carved out writable (`ReadOnly: false`) via `laneMountOps` and `shim__in_allowed` ([`D-RRO3`](./resumed-review-output-path-confinement.md#D-RRO3), [`OQ-LS3`](../reference/tillr-lane-shims.md#OQ-LS3)). No broadening of `.tillr/` write mounts is permitted.

### 2.2 Settle `classify` declared-output writability failures as mechanical runtime faults with one verified retry (`D-COR2`)

In [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) (`settleNodeFormat`), intercept `footer == "blocked"` when `classificationNode(stage) && stage.Seat == "classify"` holds — for both `single-worker` and multi-stage workflows — before delegating to outer `loop.go` settlement or `reportedBlock`. Because `boundary.ClassificationNode` ([`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go)) also matches read-only `plan`-seat stages that declare a JSON `delivery` output, narrowing with `stage.Seat == "classify"` keeps this settlement strictly scoped to `classify`-seat runs without altering `plan`-seat blocked handling:

1. **Detect classify declared-output writability faults.** Treat a blocked `classify` report as a mechanical output-writability fault when any of the following holds:
   - The report names an output-read-only obstacle kind (such as `OBSTACLE: delivery-output-read-only`) or fails `ValidateProblem` while describing a read-only / `EROFS` / permission-denied / unwritable failure on its declared output path (`.tillr/loop/`, `TILLR_OUTPUTS_DIR`, or `delivery`).
   - The report uses a valid obstacle kind (`tooling`, `access`, or `owner`) whose evidence reports inability to write the declared `delivery` output file in its output directory.
   - Probing `nodeOutputsDir(l.cfg.Root, rec.RunID)` fails a write check when the `classify` node ended blocked without producing `delivery`.
2. **Verify writability and retry once as a mechanical runtime fault.**
   - Run a small writability probe helper on the output directory (`os.MkdirAll(dir, 0o755)` followed by creating, closing, and removing a temporary probe file inside `dir`).
   - Never record `obstacle-owner`, `conflict-owner`, or a `design` conflict for a classify output-writability fault.
   - Record the fault through the existing infrastructure-failure / node-failover path ([`tools/tillr-drain/drain/workflow_failover.go`](../../tools/tillr-drain/drain/workflow_failover.go) and [`tools/tillr-drain/drain/infrastructure_hold.go`](../../tools/tillr-drain/drain/infrastructure_hold.go)):
     - **First occurrence with a writable output directory:** retry the `classify` node **once** via `restartWorkflowNode` (with a fresh run ID so its own `TILLR_OUTPUTS_DIR` is freshly staged and carved out, carrying a notice that the output directory was verified writable and naming the current run's `TILLR_OUTPUTS_DIR` and `delivery` path).
     - **Unwritable output directory (probe failed) or repeat occurrence after the single retry:** stop retrying and hold/route the item as an infrastructure/machinery fault to `conflict-whale` (`ReasonInfrastructureRepeat` / `RouteEscalation` with `WaitingOn: "whale"` and `Mover: "whale"`), recording the probe error or repeated output-write evidence.
3. **Reject other invalid obstacle kinds on `classify` without raising spurious owner holds.** When a `classify` node ends `RESULT: blocked` with `parseObstacle(log).Problem != ""` for a reason unrelated to output writability, do not pass the malformed obstacle straight into `reportedBlock` as an owner hold: restart the `classify` node once with the validation error naming the six closed obstacle kinds (`access`, `definition`, `owner`, `seat`, `tooling`, `trunk`), and escalate to `conflict-whale` on repeat. Valid non-output-writability obstacles from `classify` (such as a well-formed `OBSTACLE: definition` with `CRITERIA` and `EVIDENCE`) keep their existing routing.

**Rejected alternatives:**
- *Adding `delivery-output-read-only` or `delivery` to `ObstacleRequired` in `tools/tillr-drain/internal/triage/obstacle.go`:* the obstacle vocabulary is closed (`tools/tillr-drain/drain/obstacle_parity_test.go` rejects `delivery`), and an unwritable artifact directory is a mechanical runtime fault rather than a new authority rung.
- *Letting `classify` output-write failures end as `OBSTACLE: owner` or `conflict-owner`:* forbidden by [Conflict and obstacle routing without owner holds](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds).
- *Retrying indefinitely without a repeat hold:* burns worker attempts and fires `drain-item-fifth-attempt` when a host or mount fault persists.

### 2.3 Name the closed obstacle contract in `classifyBrief` (`D-COR3`)

Update the `## Stop conditions` section of `classifyBrief` in [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) so a `classify` scout is told:

- the six closed obstacle kinds (`access`, `definition`, `owner`, `seat`, `tooling`, `trunk`) and their required fields from `ObstacleRequired`,
- that custom obstacle kinds (such as `delivery-output-read-only`) are rejected,
- that a failure writing the declared `delivery` file under `TILLR_OUTPUTS_DIR` is a mechanical `tooling` obstacle (never `owner`), while the target worktree remains read-only.

---

## 3. Verification, exclusions, and scope (`D-COR4`)

Build verification requires focused regression tests in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) in the same commit:

1. **First-occurrence writability-verified retry:** a `classify`-seat node (`classificationNode(stage) && stage.Seat == "classify"`, tested on `single-worker` and on a multi-stage workflow) ending `RESULT: blocked` with `OBSTACLE: delivery-output-read-only` — and a case ending with `OBSTACLE: owner` whose evidence reports a read-only/unwritable declared output directory — verifies output-directory writability and retries the `classify` node once via `restartWorkflowNode`, without emitting `obstacle-owner`, `conflict-owner`, or a `design` conflict (and a read-only `plan`-seat stage declaring `delivery` keeps existing `plan` blocked routing).
2. **Repeat and unwritable-probe escalation to `conflict-whale`:** when the classify output-writability fault repeats after the single retry, or when the output-directory writability probe itself fails, `tillr-drain` stops retrying and holds/routes the item as a mechanical infrastructure fault for `whale` (never `obstacle-owner` or `conflict-owner`).
3. **Brief contract test:** `classifyBrief` renders the six closed obstacle kinds and their required fields and instructs that declared-output write failures are `tooling`, not `owner` or custom kinds.
4. **Pack-sync parity:** mirror any changed `tools/tillr-drain` files under `yolo-packs/tillr/` (`just pack-sync`) in the same commit.

**Exclusions (carried verbatim from the operator request):**
- Do not change any split item's criteria (including `item-part-c64fdaa5a0fd99838f93076d568e0c4f8e2a8116c04c98fe6145bf6e5541a732`).
- Do not change `proven-shim-safe` logic.
- Do not edit `.tillr/state.db` by hand.

---

## 4. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-COR1"></a>`D-COR1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Keep `tools/tillr-run` read-only lane confinement as built on `11c124a1` (`os.MkdirAll` on `TILLR_OUTPUTS_DIR` before `InstallLaneShims`/`confineLaneRun`, writable `OutputDir` carve-out in `laneMountOps` with `canonicalPathWithMissing`, and `shim__in_allowed` permitting `TILLR_OUTPUT_DIR`) while preserving `.tillr/` and prior-run artifact immutability. | 2026-12-25, designer | Current-run output carving is already built (`63a44cba`, `5a928068`, `D-RRO3`); broadening `.tillr/` write mounts would weaken lane isolation. |
| <a id="D-COR2"></a>`D-COR2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Intercept `classificationNode(stage) && stage.Seat == "classify"` `RESULT: blocked` outcomes in `settleNodeFormat` (`tools/tillr-drain/drain/workflow.go`) before outer `loop.go` or `reportedBlock` (explicitly narrowing `boundary.ClassificationNode` so read-only `plan`-seat delivery stages are unaffected). Classify declared-output read-only/unwritable failures (including invalid `OBSTACLE: delivery-output-read-only` and misrouted `OBSTACLE: owner` output-write reports) as mechanical runtime faults: probe output-directory writability, retry the `classify` node once via `restartWorkflowNode` when writable, and route repeated faults or failed probes to `conflict-whale` (`ReasonInfrastructureRepeat` / `RouteEscalation` with `whale`) without ever emitting `obstacle-owner` or `conflict-owner`. Restart other malformed `classify` obstacle reports once naming the six closed kinds before escalating to `conflict-whale`. **Rejected:** adding `delivery-output-read-only` to `ObstacleRequired`; letting output-write faults end as `OBSTACLE: owner`; retrying without a repeat hold. | 2026-12-25, designer | Enforces the closed 6-kind obstacle contract and standing owner rulings ([3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), [1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)) while eliminating repeated fifth-attempt holds without altering `plan`-seat settlement. |
| <a id="D-COR3"></a>`D-COR3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Update `classifyBrief` (`tools/tillr-drain/drain/node_brief.go`) `## Stop conditions` to list the six closed obstacle kinds and required fields (`ObstacleRequired`), forbid invented kinds such as `delivery-output-read-only`, and state that declared-output write failures are `tooling` obstacles, never `owner`. | 2026-12-25, designer | Removes the brief omission that caused `classify` scouts to invent `OBSTACLE: delivery-output-read-only` or fall back to `OBSTACLE: owner`. |
| <a id="D-COR4"></a>`D-COR4` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Require focused regression tests in `tools/tillr-drain/drain/` covering first-occurrence writability-verified `classify` retry, non-interception of read-only `plan`-seat delivery stages, repeat and failed-probe escalation to `conflict-whale` without `obstacle-owner`/`conflict-owner`, and `classifyBrief` closed-vocabulary rendering, with `yolo-packs/tillr/` synced and all request exclusions preserved. | 2026-12-25, designer | Pins both the single-retry recovery path and the repeat-hold boundary in `tools/tillr-drain`. |
