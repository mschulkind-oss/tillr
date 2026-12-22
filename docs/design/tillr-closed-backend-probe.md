---
title: "A closed backend is probed and reopened inside tillr, and only a failed probe escalates"
status: draft
stage: DESIGN
updated: 2026-12-25
tags: [tillr, drain, backends, alarms, watch, triage, design]
summary: "When an infrastructure failure closes a backend, the drain loop probes that same backend with a minimal single-turn prompt derived from the backend's own adapter (with optional config override), exercising the closing run's launch configuration (D-BP10), using bounded exponential backoff for transient outages plus re-probing on input changes and immediate escalation for auth/quota/unrepairable failures. A passing probe reopens the backend; a failing one records scrubbed evidence, names a truthful mover, and routes through alert triage when repair roles are open or escalates immediately when they are not. No model fallback. All six original slices - 1 (2d20dfac), 2 (682acc06, with 878f0fb2 and 1b393999), 3 (82b3d158), 4 (a875195c), 5 (50aa0c94), and 6 (4ab491a9) - are built on main; the 2026-12-25 follow-up (D-BP10 and amended D-BP4) is settled for build and not yet built."
next: "Build the 2026-12-25 recovery-probe follow-up (D-BP10 closing-run launch configuration and amended D-BP4 interleaved/all-actor repeat guard). Separately, answer OQ-BP4 on whether run-pi --probe should persist a fresh discoverable Pi session for TokenBadger reconciliation or remain sessionless under D-BP2."
depends-on:
  - landing-principles.md
  - operator-decisions-inside-tillr.md
  - ../reference/tillr-alert-triage-seat.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ../reference/tillr-per-step-question-holds.md
  - tillr-watch.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "6f08bf28c136156a55bab790f90e2f5465f4844812b33c3f35fe975091ccf922"
  open-oqs:
    - OQ-BP4
---

# A closed backend is probed and reopened inside tillr, and only a failed probe escalates

**Status:** 2026-12-25. Original six slices audited against `33262f442f49` (2026-12-16); [`OQ-BP1`](#OQ-BP1), [`OQ-BP2`](#OQ-BP2), and [`OQ-BP3`](#OQ-BP3) are settled in the Decision Ledger below (`D-BP3` is amended to use bounded exponential backoff probing for transient outages alongside input-change re-probing), and all six slices are built on `main`. On 2026-12-20 (checked on `d0c9fec9`), [`OQ-BP4`](#OQ-BP4) was opened for a consumer follow-up request asking `run-pi --probe` to persist a fresh Pi session for TokenBadger reconciliation; [`D-BP2`](#D-BP2)'s sessionless rule remains unchanged until the owner rules on [`OQ-BP4`](#OQ-BP4). On 2026-12-25 (checked on `f94099d5`), [`D-BP10`](#D-BP10) and an amendment to [`D-BP4`](#D-BP4) were settled by the designer (from an operator request; not yet built) so derived probes exercise the closing run's staged subagent launch configuration and matching worker package-selection path, and the automatic repeat guard holds across interleaved non-matching runs and prior operator reopens under unchanged inputs:

- **Slice 1 (`2d20dfac`):** structured `drain.backend-probe` provenance, credential redactor (`RedactCredentials`), and mode-`0600` failure evidence file (`WriteProbeEvidence`) in [`backend_probe_record.go`](../../tools/tillr-drain/internal/policy/backend_probe_record.go) and [`backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go).
- **Slice 2 (`682acc06`, with relative adapter resolution fix `878f0fb2` and Pi environment-dir refactor `1b393999`):** adapter `--probe` mode across all five adapters ([`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-agy`](../../tools/tillr-run/backends/agy/run-agy), [`run-muse`](../../tools/tillr-run/backends/muse/run-muse), [`run-native`](../../tools/tillr-run/backends/native/run-native)), shared `run_probe_harness` / `probe-check` validation ([`preflight.sh`](../../tools/tillr-run/backends/preflight.sh), [`probe_check.go`](../../tools/tillr-run/extract/probe_check.go)), optional `Backend.Probe` override and `Backend.ProbeCommand` / `run.InputsDigest` ([`request.go`](../../tools/tillr-run/run/request.go), [`probe.go`](../../tools/tillr-run/run/probe.go)), and derived `tillr-drain probe-backend` without `-- <command>` ([`backend_probe_derive.go`](../../tools/tillr-drain/internal/policy/backend_probe_derive.go), [`backend_probe.go`](../../tools/tillr-drain/backend_probe.go)).
- **Slice 3 (`82b3d158`):** automatic loop probing on closing outcomes, bounded exponential backoff (`ClosedProbeBackoff`: 15 s → 60 s → 5 m) for transient failures, `input-change` re-probing, and the `falsified-by-repeat` back-to-back guard in [`closed_backend_probe.go`](../../tools/tillr-drain/internal/policy/closed_backend_probe.go).
- **Slice 4 (`a875195c`):** truthful backend-closed mover and latest probe projection across [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go), [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-view/alarms.go`](../../tools/tillr-view/alarms.go), and Observatory [`BackendAlarms.tsx`](../../tools/tillr-view/web/src/components/BackendAlarms.tsx).
- **Slice 5 (`50aa0c94`):** shipped watch rule [`tools/tillr-watch/rules/drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml) moved from closing outcomes to failed `drain.backend-probe` events (`event.success == false`, `receiver = "triage"`).
- **Slice 6 (`4ab491a9`):** self-repair reachability (`SelfRepairBlockedSeats`), three-way failure-class routing, and the `FailedProbePacket` escalation packet in [`closed_backend_escalation.go`](../../tools/tillr-drain/internal/policy/closed_backend_escalation.go), [`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), and [`SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md).

By the designer's reconciliation on 2026-12-16 (not an owner ruling; the owner may overturn it), `stage: DECIDED` was retained while the retired companion plan retired `s1`–`s6` via `Cancelled by ruling:` so `tillr-item sync` closed open task rows; on 2026-12-20 this design reopened to `stage: DESIGN` solely for [`OQ-BP4`](#OQ-BP4) (any follow-on slice will take a new companion plan authored against `HEAD`).

> **In short.** When an infrastructure outcome closes a backend, `tillr-drain loop` tests that same backend with a minimal single-turn prompt derived from its own adapter environment, retrying transient external outages on a bounded exponential backoff (and re-probing whenever the backend's non-secret inputs change) while escalating auth, quota, and unrepairable failures immediately. If a probe passes, the drain records it and reopens the backend without waking anyone. If it fails or a reopened backend closes again at once, the backend stays closed on an alarm, the scrubbed failure evidence is recorded, and tillr routes through alert triage when repair roles are open or escalates immediately when they are not.

**Why it matters.** A single run that exits with an infrastructure failure closes its backend, and every seat mapped to that backend holds. In the measured case one such exit closed a backend serving three seats, and a one-word prompt run by hand six minutes later reopened it with nothing changed in between. That step is mechanical, and a mechanical step belongs inside tillr (`R-BP1`).

**Cost.** One minimal model turn per closing event, bounded backoff probes during transient outages, and one per change of the backend's inputs while closed. No worktree, no lane, and no tokens in normal operation.

**Reads with:** [what the operator settled without the owner is settled inside tillr](./operator-decisions-inside-tillr.md), [the alert triage seat](../reference/tillr-alert-triage-seat.md), [a failure is diagnosed, not waited out](./tillr-failure-diagnosis.md), [the judge and lifecycle design](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) and [the watch design](./tillr-watch.md).

**Words.** [The vocabulary](./tillr-vocabulary.md#5-the-words) defines item, lane, seat and verdict. **The operating session** is the foreground agent session that watches the drain. Three terms are used with exact meanings here:

- **Backend smoke probe**: a bounded, tool-free, sessionless single-turn model call against one named backend, in that backend's adapter environment and model configuration, recorded as a `drain.backend-probe` event.
- **Inputs digest** (coined here): a digest of the non-secret inputs that decide whether a closed backend's probe can behave differently: its policy entry, its adapter scripts, for the `pi` adapter its environment-supplied harness binary (`PI_HARNESS_BIN`) and agent directory (`TILLR_DEPLOYED_PI_AGENT_DIR` / `PI_CODING_AGENT_DIR`, simplified in `1b393999` from the earlier in-repo extension-set key landed in `682acc06`), for the `native` adapter its `tillr-run` binary revision, and — under [`D-BP10`](#D-BP10) (not yet built) — the closing run's derived `subagent-policy.json` bytes and access mode (when present) plus the non-secret manifest and top-level extension source files of the `pi-subagents` package selected by that worker path for the `pi` adapter.
- **Self-repair reachability** (coined here): whether every seat needed to plan, build, review and verify a repair item is mapped to an open backend. When the closed backend serves one of them, tillr cannot land its own repair.

---

## 1. The rulings and the case

Five dated statements of the owner bind the design verbatim:

1. **`R-BP1` (2026-11-21, [landing principle 16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)).** What the operating session can settle without the owner belongs inside tillr: *"I guess a working principle should be that if you ever feel that you as the whale could solve some problem, and it wouldn't need to be escalated to me, then that problem should escalate to... a similarly responsible agent, process, ticket, whatever, within Tiller, rather than popping up to you."*
2. **`R-BP2` (2026-11-20, [judge and lifecycle §4.15](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)).** No fallback to another model or backend: *"why does Terra having some error mean that we automatically flip to Sol? I don't like that. I hate fallbacks. Fallbacks are almost always wrong. We need deliberate choices, not fallbacks. We need to fix what's wrong. We don't need to just randomly try something else."*
3. **`R-BP3` (2026-11-20, [judge and lifecycle §4.15](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)).** An unavailable backend or judge raises a visible alarm and is fixed: *"What does it mean for a judge's model to be unavailable? We have never had that. If it's unavailable, you raise a giant alarm and we fix it."*
4. **`R-BP4` (2026-11-21, [`OQ-TW2`](./tillr-watch.md#OQ-TW2)).** The watcher and alert triage apply no remedies: *"Every single one of these sounds like a fallback to cover an issue. We don't cover issues. We use this to find the issues and fix them."*
5. **`R-BP5` (2026-11-22, [`D-TW64`](./tillr-watch.md#68-alert-investigation-mandatory-outcomes-tracking-item-links-and-variable-scoped-silences-d-tw64-d-tw65)).** Every alert gets an investigation and a recorded action: *"There shouldn't be a know about and don't file. There also shouldn't be an alert that we don't know why it fired, so we need an investigation and action."*

Probing the same backend is neither a fallback nor a cooldown:

- **No fallback.** No item, step or judge moves off its configured backend. The closed backend is the one probed. If it answers, held work resumes on it; if not, it stays closed on an alarm.
- **Bounded backoff for transient outages; immediate escalation for non-transient faults ([`OQ-BP1`](#OQ-BP1)).** A closing run was a full worker session. A minimal prompt against the same adapter and model tests whether the backend can answer at all. Transient external blips (network errors, 5xx responses, brief rate limits) recover without any local file changing, so the loop probes on a bounded exponential backoff (for example 15 s → 60 s → 5 m, alerting if still closed after the initial window) and also re-probes whenever the inputs digest changes. Auth, quota, and unrepairable failures escalate immediately without waiting out backoff, and the back-to-back guard ([§5.2](#52-the-back-to-back-guard)) stops endless reopen loops.

This amends [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#a-failed-run-holds-with-its-cause-d-jl24), which names the operator as the only mover of a closed backend.

## 2. What exists on trunk (`33262f442f49`)

| Surface | Behavior | Landed in |
| :--- | :--- | :--- |
| Closure recording (`RecordBackendOutcomesWith` in [`internal/policy/backend_outcomes.go`](../../tools/tillr-drain/internal/policy/backend_outcomes.go)) | Classifies each non-`command` run ending and records `backend_outcomes` plus `drain.backend-outcome` (`terminal_seq`, `class`, `closes`, `cause`) | Pre-existing |
| Probe recording and manual/derived probe ([`backend_probe.go`](../../tools/tillr-drain/backend_probe.go); [`backend_probe_derive.go`](../../tools/tillr-drain/internal/policy/backend_probe_derive.go); [`backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go); [`backend_probe_record.go`](../../tools/tillr-drain/internal/policy/backend_probe_record.go)) | Runs either a caller-supplied command after `--` or a policy-derived adapter `--probe` / `Backend.Probe` command (`DeriveProbePlan` / `ProbeBackendDerivedWith`), captures up to `64 KiB` of combined stdout and stderr, redacts credentials, writes a mode-`0600` failure evidence file under `.tillr/loop/backend-probe/`, records `drain.backend-probe` with top-level `success` plus structured provenance (`inputs_digest`, `route`, `summary`, `evidence_path`), and reopens the backend (and any active quota refusal window) on exit 0 | Slices 1 (`2d20dfac`) and 2 (`682acc06`, `878f0fb2`, `1b393999`) |
| Adapters ([`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-agy`](../../tools/tillr-run/backends/agy/run-agy), [`run-muse`](../../tools/tillr-run/backends/muse/run-muse), [`run-native`](../../tools/tillr-run/backends/native/run-native)) | Each supports `--probe` on the same binary, agent directory, environment, account, effort and model resolution path as a worker run, running sessionlessly with tools disabled and bounded wall time and validating non-error single-turn completion via [`preflight.sh`](../../tools/tillr-run/backends/preflight.sh) and [`probe_check.go`](../../tools/tillr-run/extract/probe_check.go) | Slice 2 (`682acc06`, `1b393999`) |
| Automatic loop probing ([`closed_backend_probe.go`](../../tools/tillr-drain/internal/policy/closed_backend_probe.go)) | Serializes probes per backend outside SQLite write transactions, runs one closing-outcome probe, retries transient failures on `ClosedProbeBackoff` (15 s → 60 s → 5 m), re-probes on distinct `inputs_digest`, skips quota windows and auth/non-transient backoff, and records `falsified-by-repeat` without a subprocess under `D-BP4` | Slice 3 (`82b3d158`) |
| Movers ([`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go), [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`alarms.go`](../../tools/tillr-drain/alarms/alarms.go), [`tools/tillr-view/alarms.go`](../../tools/tillr-view/alarms.go), [`BackendAlarms.tsx`](../../tools/tillr-view/web/src/components/BackendAlarms.tsx)) | Projects the actual mover (`drain`, `triage`, `drain; <item_id>`, `operator-session`, or `owner`) and latest probe status and redacted summary from store events | Slice 4 (`a875195c`) |
| Shipped watch rule ([`drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml)) | Opens an alert only on failed `drain.backend-probe` (`event.success == false`, `receiver = "triage"`) and clears on a passing `drain.backend-probe` or non-interrupted non-closing outcome | Slice 5 (`50aa0c94`) |
| Reachability and escalation packet ([`closed_backend_escalation.go`](../../tools/tillr-drain/internal/policy/closed_backend_escalation.go), [`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), [`SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md)) | Enforces `SelfRepairBlockedSeats` (`D-BP6`), routes in-repo/host/owner failure classes (`D-BP7`), and emits the `FailedProbePacket` | Slice 6 (`4ab491a9`) |

## 3. Who inside tillr probes a closed backend

**`D-BP1` *(designer's decision, from an operator request; the owner may overturn it)*.** The drain loop itself, as a deterministic process step beside its quota refresh, serialized per backend and outside store write transactions.

1. **A recorded fact decides it.** Whether a backend answers a minimal prompt is an empirical fact, not a judgment of prose and not yet a confirmed defect, so the drain acts and records the fact it acted on.
2. **The watcher and the triage seat apply no remedies (`R-BP4`).** Neither may run a state-changing probe.
3. **No bootstrap deadlock.** A model seat sent to test a closed backend could itself be mapped to it. The loop is a process and needs no open seat and no lane.
4. **The manual command stays.** `tillr drain probe-backend` remains for explicit use, such as after refreshing a credential that lives outside the repository, and records that a person ran it.

## 4. What smoke check runs

**`D-BP2` *(designer's decision, from an operator request; the owner may overturn it)*.** A smoke check tests the same binary, agent directory, environment, model route, effort, account and harness flags that a worker run on that backend uses, writes nothing to the repository, and spends minimal tokens.

A local lookup is not enough: a profile or quota query can succeed while every model call is refused, and each adapter changes the child's environment in ways a bare command does not reproduce. Only one real completed turn proves the backend can run work.

Each adapter gains a `--probe` mode on the same resolution path as a worker run, differing in five bounded ways:

1. **A fixed minimal prompt**, in place of a worker brief.
2. **Working directory at the repository root, tools disabled**, so the adapter resolves what lane workers use and no tracked file can change.
3. **Sessionless**, so no paused worker or designer session is read or advanced.
4. **A bounded wall time.** A one-word turn has a known tiny scope, so a timeout keeps a hung connection from stalling the step.
5. **Exit 0 only with a non-error completion**, so a harness that prints an error envelope and exits 0 does not pass.

The probe uses the closing run's model route where the backend rotates among several, and exercises the closing run's run-scoped launch configuration under [§4.1](#41-closing-run-launch-configuration-d-bp10). The manual command derives the same check from the backend's adapter `--probe` mode when no command is supplied, with an optional configuration override for custom or test setups ([`OQ-BP2`](#OQ-BP2)), so manual and automatic probes are identical.

### 4.1 Closing-run launch configuration (D-BP10)

**`D-BP10` *(designer's decision, from an operator request; the owner may overturn it — settled 2026-12-25, not yet built)*.** A derived recovery probe exercises the run-scoped subagent launch configuration and matching worker package-selection path of the active closing run rather than a bare probe that skips worker-only flags.

Repository evidence on `f94099d5` explains why bare probing misses broken worker launches: `DeriveProbePlan` in [`backend_probe_derive.go`](../../tools/tillr-drain/internal/policy/backend_probe_derive.go) recovers only `req.Route()` from `closingRunRoute`; `run-pi`'s `if [ "$probe" -eq 1 ]` branch exits before compiling `subagent-policy.json` into `--subagents-model-settings` and never selects `pi-subagents`; and `run.InputsDigest` in [`probe.go`](../../tools/tillr-run/run/probe.go) omits subagent-policy bytes and installed `pi-subagents` package inputs. As reported in the operator request, when an outdated or unselected `pi-subagents` installation rejects `--subagents-model-settings`, a bare `--probe` exits 0 and reopens the backend — including after a keeper startup changes `inputs_digest`.

The contract across `tillr-drain` and `tillr-run`:

1. **Closing-run launch context (`DeriveProbePlan` in [`backend_probe_derive.go`](../../tools/tillr-drain/internal/policy/backend_probe_derive.go)).** Replace `closingRunRoute` with a closing-run context lookup that reads the active closing `run.finish` (same newest-unreopened closure rule) and joins its `run_id` to the latest `run.request` event (`run.Request` in [`exec.go`](../../tools/tillr-run/run/exec.go), with `Route()` in [`request.go`](../../tools/tillr-run/run/request.go)) to recover `RunID`, `Route` (`req.Route()`), `Seat` (`req.Seat`), `Access` (`req.Access`), `ReadOnlyGroup` (`req.ReadOnlyGroup`), and `Command` (`req.Command`).
   - **Effective access and read-only group (matching [`exec.go`](../../tools/tillr-run/run/exec.go)).** Compute `EffectiveAccess` with the same precedence as `tillr-run exec`: explicit trimmed `req.Access` when non-empty; else `"read_only"` when `req.Seat == "triage"`; else `run.ReadAccess` on `<root>/.tillr/loop/<closing.RunID>` (`drainmodel.RunDir` in [`spans.go`](../../tools/tillr-drain/internal/drainmodel/spans.go), where `(*LaneStager).Stage` in [`stage.go`](../../tools/tillr-drain/drain/stage.go) archives `access`) when non-empty; else `"read_only"` when `req.ReadOnlyGroup != ""`; else `"write"`. Compute `hasReadOnlyGroup := req.ReadOnlyGroup != "" && EffectiveAccess == "read_only"` — matching `exec.go`, which exports `TILLR_READ_ONLY_GROUP` only when both hold.
   - **Worker package-selection mode (`ProbeAccess`, matching `run-pi`'s `goal_base` gate).** In [`run-pi`](../../tools/tillr-run/backends/pi/run-pi), a worker enters the `[ -n "$goal_base" ]` writer package-loading branch only when `TILLR_READ_ONLY_GROUP` is empty, `target_kind` parsed from `brief.md` equals `"lane worktree"`, and `brief.md` contains no read-only node marker line (plus a readable non-empty `base_sha`, without which `run-pi` refuses before invoking Pi). Read the closing run's archived brief at `<root>/.tillr/loop/<closing.RunID>/brief.md` (written to `RunDir` by `(*LaneStager).Stage` in [`stage.go`](../../tools/tillr-drain/drain/stage.go), `(*LaneStager).stagePlain` in [`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go), and alert triage in [`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)). When that archived brief is absent, check `req.Command` (before any `--`, matching `resolveCommandBrief`'s flag scan in [`exec.go`](../../tools/tillr-run/run/exec.go)) for an **absolute** `--brief <path>` or `--brief=<path>` argument and read it if present; do not resolve a relative `--brief` against raw `req.WorkingDir` (because `req.WorkingDir` is lane-relative — `exec.go` constructs `workDir` from `ExecOptions.LaneRoot`, `laneID`, and `req.WorkingDir` — and `DeriveProbePlan` receives repository `root`, not `LaneRoot`):
     - When a brief is readable, extract `target_kind` from the first line matching `^- \*\*Target:\*\* .* \((.*)\)$` (production staging writes `"lane worktree"` in `(*LaneStager).Stage`, `"plain directory"` in `(*LaneStager).stagePlain`, and `"read-only root view"` in [`brief-template-triage.md`](../../tools/tillr-run/backends/brief-template-triage.md) and `StageOutsideWorkTriageBrief` in [`triage.go`](../../tools/tillr-drain/internal/outsidework/triage.go)) and check whether any line matches `^Run only node .+ on the .+ seat; access: read_only\.$`. Set `ProbeAccess = "write"` if and only if `!hasReadOnlyGroup && targetKind == "lane worktree" && !hasReadOnlyNodeMarker`; otherwise set `ProbeAccess = "read_only"` (covering read-only workflow nodes, `TILLR_READ_ONLY_GROUP` runs, and non-lane targets whose worker ran `run-pi`'s `else` branch).
     - When no brief is readable (such as a store-only test fixture without an archived `RunDir`, or a relative `--brief` whose archived `RunDir` brief is absent), fall back to `"read_only"` when `EffectiveAccess == "read_only" || req.Seat == "triage"` (or when step 2 falls back to an archived `subagent-policy.json` whose `Seat == "plan"` with empty `req.Access` and no archived `access` file), and `"write"` otherwise.
2. **Deriving `subagent-policy.json`.** First compile from the current policy with `CompileSubagentPolicy(p, closing.Seat, closing.EffectiveAccess)` ([`subagent_policy.go`](../../tools/tillr-drain/internal/policy/subagent_policy.go)) and serialize via `SubagentPolicyJSON`, so changes to the policy's `scout` routes update the derived launch configuration and `inputs_digest`. When `CompileSubagentPolicy` returns `false`, check the per-run archive `<root>/.tillr/loop/<closing.RunID>/subagent-policy.json` (`drainmodel.RunDir`, written by `(*LaneStager).Stage` in [`stage.go`](../../tools/tillr-drain/drain/stage.go)): if readable and decodable as `SubagentPolicy` with a non-empty `Seat`, attempt `CompileSubagentPolicy` against current `p` using that seat (passing `access = "read_only"` when `Seat == "plan"` or `closing.EffectiveAccess == "read_only"`); if that still returns `false`, use the archived file bytes as-is. When neither source yields a subagent policy, no subagent policy is attached and the derived probe runs unchanged from baseline.
3. **Probe command and options ([`probe.go`](../../tools/tillr-run/run/probe.go), [`backend_probe_derive.go`](../../tools/tillr-drain/internal/policy/backend_probe_derive.go)).** Add `ProbeOptions` (`SubagentPolicyPath string`, `SubagentPolicyBytes []byte`, `ProbeAccess string`) with `Backend.ProbeCommandWithOptions` and `run.InputsDigestWithOptions`, keeping `Backend.ProbeCommand` and `run.InputsDigest` as backwards-compatible zero-option wrappers. When derived subagent-policy bytes are non-empty, `len(b.Probe) == 0`, and the backend uses the `pi` adapter (`b.Adapter == "pi"` or basename `run-pi`), write the deterministic bytes to an owner-only file under `<root>/.tillr/loop/backend-probe/` (mode `0600` inside a mode `0700` directory, falling back to `os.TempDir()` when `root` is empty, so nothing is written to tracked paths) and emit `--subagent-policy <path>` (plus `--probe-access read_only` when `opts.ProbeAccess == "read_only"`) in `ProbeCommandWithOptions` alongside the other adapter flags (before `probe.go`'s `if len(b.HarnessArgs) > 0` append; `run-pi` itself does not accept `--`). Non-Pi adapters reject unknown adapter flags and do not receive `--subagent-policy` or `--probe-access`.
4. **`run-pi --probe` subagent and package-selection handling ([`run-pi`](../../tools/tillr-run/backends/pi/run-pi) and its [`yolo-packs/tillr/` mirror](../../yolo-packs/tillr/files/local/share/tillr/tillr-run/backends/pi/run-pi)).** Add optional `--subagent-policy PATH` and `--probe-access MODE` (`write` for the `[ -n "$goal_base" ]` writer branch, or `read_only` for the non-writer `else` branch; default `write`; refuse any other value) flags, documented in `usage()`. In the `if [ "$probe" -eq 1 ]` branch, keep all existing probe bounds (minimal prompt, repository root, `--no-tools`, `--no-skills`, `--no-context-files`, `--no-prompt-templates`, `--no-mcp`, `--no-extensions`, single-file extensions excluding `steering-timer.ts`, bounded wall time, `run_probe_harness pi`, and `--no-session` unchanged pending [`OQ-BP4`](#OQ-BP4)). When `--subagent-policy` is passed:
   - Refuse (exit 2 via `refuse` in [`preflight.sh`](../../tools/tillr-run/backends/preflight.sh)) if the file is unreadable; an explicit launch-config probe never fails open by silently dropping its policy.
   - Select `pi-subagents` according to the worker branch matching `--probe-access`, because `run-pi`'s `[ -n "$goal_base" ]` writer path and its non-writer `else` path do not select packages the same way:
     - **Writer (`--probe-access write`, default):** matches the `[ -n "$goal_base" ]` writer branch in `run-pi` (lane worktree runs with no `TILLR_READ_ONLY_GROUP` and no read-only node marker line), which passes `--no-extensions` and loads `$agent_dir/yolo-patched/pi-subagents` via `-e` whenever that directory exists.
     - **Non-writer / read-only (`--probe-access read_only`):** matches `run-pi`'s `else` branch (read-only workflow nodes, `TILLR_READ_ONLY_GROUP` runs, and non-lane targets such as `"plain directory"` or `"read-only root view"`) — both the `PI_AGENT_DIR_BUILT=1` branch (which reads `$agent_dir/settings.json` `packages` via `node` and refuses if `settings.json` or a declared package path is missing) and the `PI_AGENT_DIR_BUILT=0` branch (the active branch on `f94099d5`, since [`pi-agent-dir.sh`](../../tools/tillr-run/backends/pi/pi-agent-dir.sh) sets `PI_AGENT_DIR_BUILT=0`, leaving package selection to Pi's own `settings.json` discovery). In neither non-writer branch does directory existence alone select `pi-subagents`. Resolve string entries of `packages` from `$agent_dir/settings.json` using the same rules as `run-pi`'s `PI_AGENT_DIR_BUILT` resolver (`~/.pi/agent/yolo-patched/<pkg>` → `$agent_dir/yolo-patched/<pkg>`, `npm:<pkg>` → `$agent_dir/npm/node_modules/<pkg>` stripping any version suffix, or literal path) and pass `-e <resolved>` only when a declared entry resolves to an existing `pi-subagents` package directory (refusing under `PI_AGENT_DIR_BUILT=1` if `settings.json` is missing/invalid or a declared package is missing; under `PI_AGENT_DIR_BUILT=0`, omitting `-e` when `settings.json` is absent or does not declare an existing `pi-subagents` directory).
     - In both modes, a healthy selected `pi-subagents` package registers `--subagents-model-settings`, while an outdated, missing, or unselected one reproduces the worker's `Unknown option --subagents-model-settings` rejection.
   - Compile `subagent_settings` using `run-pi`'s existing `node` settings producer (`version: 1`, `roles`, optional `thinking`, `modelScope`) together with the top-level `unset NODE_OPTIONS` and `[ -n "$subagent_settings" ]` guard landed in `29e5addd` (reusing — without duplicating — that commit's guard), passing no scratch output path so probe mode writes no `subagent-run-settings.json`. Exit 3 from the producer (zero Pi routes in the policy) omits `--subagents-model-settings`; any other compilation failure or missing `node` refuses rather than returning a false-positive pass. When `subagent_settings` is nonempty, append `--subagents-model-settings "$subagent_settings"`.
   - Sync the `yolo-packs/tillr/` mirror via `just pack-sync` (recipe in [`.justfile`](../../.justfile)).
5. **Inputs digest and startup input-hash safety ([`probe.go`](../../tools/tillr-run/run/probe.go)).** `InputsDigestWithOptions` hashes `opts.SubagentPolicyBytes` (when non-empty) and `opts.ProbeAccess` (when non-empty). For the `pi` adapter, when `opts.SubagentPolicyBytes` is non-empty and an agent directory is configured (`TILLR_DEPLOYED_PI_AGENT_DIR` or `PI_CODING_AGENT_DIR`), `hashPiInputs` additionally hashes non-secret `pi-subagents` package inputs under `<agentDir>`:
   - In writer mode (empty or `"write"`), hashes `package.json` and top-level `.ts`, `.js`, and `.mjs` files (sorted by filename) under `<agentDir>/yolo-patched/pi-subagents` when that directory exists.
   - In non-writer / read-only mode (`opts.ProbeAccess == "read_only"`), extracts only the string entries of the `"packages"` array from `<agentDir>/settings.json` (ignoring all other keys), resolves them with the same rules as `run-pi`, hashes the resolved `pi-subagents` entry when declared, and hashes `package.json` and top-level `.ts`, `.js`, and `.mjs` files of that resolved directory when it exists.
   - Credential and auth files and unrelated `settings.json` keys are never read or hashed.
   - Because every derived probe — including an `input-change` probe triggered by a keeper startup or binary-roll digest change — derives `--subagent-policy` (and `--probe-access`) from the still-active closing run, a startup input-hash change cannot reopen the backend unless the actual failing worker launch path passes.
6. **Preserved boundaries.** Model routes (`R-BP2`), watch/alarm rules, and worker extension loading are never altered or bypassed as a repair, and backend caps are not touched (`ReadCapsFromReader` in [`runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go) treats cap 0 as unlimited, and `configFace` in [`config_face.go`](../../tools/tillr-drain/config_face.go) exposes no cap-setting flag).

## 5. When the smoke probe runs, and when it refuses to repeat

Automatic probing is governed by [`OQ-BP1`](#OQ-BP1) (amending `D-BP3`): transient closures are probed immediately and then on a bounded exponential backoff so brief external outages self-heal without human intervention, input changes trigger an immediate re-probe, and auth/quota/unrepairable faults escalate immediately.

### 5.1 The triggers

| Trigger | Precondition | Bound |
| :--- | :--- | :--- |
| **Closing outcome** | The backend is closed by an outcome, no probe has been recorded after it, no quota window is active, and the closure is not falsified ([§5.2](#52-the-back-to-back-guard)) | Runs immediately once for the closure; auth/quota failures escalate directly |
| **Transient backoff** | A closing-outcome or prior backoff probe failed with a transient/external error (not auth, quota, or falsified-by-repeat) and the backend remains closed | Bounded exponential backoff (e.g. 15 s → 60 s → 5 m cap), alerting once the initial transient window is exceeded |
| **Input change** | A failed probe exists after the closing outcome, and the current inputs digest differs from every digest already probed | Runs once per distinct inputs digest (such as a landed repair or a policy edit) |
| **Manual** | A person or the operating session runs the command | Always runs when asked |

### 5.2 The back-to-back guard

A provider can answer a ten-token prompt while failing every real run. Without a guard, each closure would be reopened by a passing probe and the drain would burn one queued item after another.

**`D-BP4` *(designer's decision, amended 2026-12-25 from an operator request; the owner may overturn it — 2026-12-25 amendment not yet built)*.** Before an automatic closing-outcome probe (`decideClosedProbe` and `readPriorReopen` in [`closed_backend_probe.go`](../../tools/tillr-drain/internal/policy/closed_backend_probe.go)), the drain checks whether this backend was already reopened under the same `inputs_digest` without a matching post-reopen recovery:

1. **Prior reopen across any actor.** Look backward from the current closing outcome (`closingSeq`) for the most recent successful `drain.backend-probe` event (`BackendProbeKind` in [`backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go)) on that backend with `closing_outcome_seq > 0` across **any actor** (`drain` or `operator`) whose `inputs_digest` equals the current closing run's derived `digest`. (Original `D-BP4` checked only `actor == "drain"` and only the single immediately preceding run outcome; repository evidence on `f94099d5` confirms that `readPriorReopen` leaves interleaved clean runs on other launch profiles and prior operator reopens under unchanged inputs outside the guard.)
2. **Matching post-reopen recovery required to clear the guard.** Scan non-interrupted, non-closing `run.finish` events on that backend strictly between that prior reopening probe's `seq` and `closingSeq`. A non-closing run clears the repeat guard only when both hold:
   - **Started after the reopen:** when a `run.request` event exists for that run, its `seq` is greater than `priorProbeSeq` (so a concurrent in-flight run dispatched before the reopen does not clear the guard; synthetic fixtures without `run.request` fall back to `finishSeq > priorProbeSeq`).
   - **Same launch-profile class:** when the closing run carried a subagent policy ([§4.1](#41-closing-run-launch-configuration-d-bp10)), only a non-closing run that also carried a subagent policy (via `CompileSubagentPolicy(p, seat, effectiveAccess)` or archived `<root>/.tillr/loop/<runID>/subagent-policy.json`) with the same `ProbeAccess` mode (derived by the [§4.1](#41-closing-run-launch-configuration-d-bp10) step 1 classifier) clears the guard; when the closing run carried no subagent policy, any post-reopen non-closing run clears it.
3. **Falsified verdict.** When such a prior reopen exists with no matching post-reopen recovery, the probe's verdict is falsified. The drain runs no subprocess, records a failed `drain.backend-probe` with `trigger = "falsified-by-repeat"` naming both closing runs (`previous_run_id`, `previous_outcome_seq`), leaves the backend closed, and escalates. Under unchanged `inputs_digest`, further ticks and restarts run no probe; reopening requires either a changed `inputs_digest` whose representative probe ([§4.1](#41-closing-run-launch-configuration-d-bp10)) passes or an explicit passing manual probe.

Explicit manual `tillr-drain probe-backend` invocations remain governed by [§5.1](#51-the-triggers) (always run when asked) and, when derived without `-- <command>`, exercise the same closing-run launch configuration under [`D-BP10`](#D-BP10).

### 5.3 What never triggers an automatic probe

1. A falsified closure (`falsified-by-repeat`), until the inputs digest changes or a manual probe runs.
2. A quota window: a refusal with a stated reset is governed by [`D-JL26`](../reference/tillr-judge-and-lifecycle.md#quota-exhaustion-is-not-an-exception-d-jl26).
3. An auth/credential/billing failure, which escalates directly to the owner rather than spinning on backoff.
4. An unrelated landing, which leaves the inputs digest unchanged.

## 6. How the probe result is recorded and shown

**`D-BP5` *(designer's decision, from an operator request; the owner may overturn it)*.** The `drain.backend-probe` event keeps its top-level `success` so existing readers work, and adds who ran it, the trigger, the closing outcome and run, the inputs digest, the route, the exit code, the duration and a one-line summary.

- **Evidence without leaked credentials (built in Slice 1).** Combined stdout and stderr are captured up to `64 KiB` (`ProbeOutputLimit`). On failure, the redacted output goes to a mode-`0600` file inside a mode-`0700` `.tillr/loop/backend-probe/` directory (`WriteProbeEvidence`), and only a single-line redacted summary capped at `512` UTF-8 bytes (`ProbeSummaryLimit`) enters the store after `RedactCredentials` strips authorization headers, key prefixes, URL credentials, cookies and secret assignments.
- **A truthful mover on every surface.** The fixed `operator` mover is replaced by the actual one, projected from store events:

| Phase | Mover shown |
| :--- | :--- |
| Probe pending or running | The drain |
| Probe passed | No hold; held items are ready on the same backend |
| Probe failed, triage pending | Triage |
| Probe failed, tracked by an open repair item | The drain, naming the item; the backend is probed again when the fix lands |
| Probe failed, escalated | The operating session with the action needed, or the owner with the question |

## 7. What is handed upward when the probe fails

### 7.1 The self-repair reachability rule

**`D-BP6` *(designer's decision; the owner may overturn it)*.** Before settling a failed probe inside tillr, two facts are checked:

1. **Can triage run?** If the closed backend hosts the triage seat, the alert is escalated to the operating session at once.
2. **Can a filed repair land?** A repair item needs its plan, build, review and verify seats on open backends. If the closed backend serves any of them, filing an item and settling quietly would deadlock, so the item is still filed or linked and the alert is escalated.

### 7.2 Routing the three failure classes

**`D-BP7` *(designer's decision, from an operator request; the owner may overturn it)*.**

| Failure class | Destination |
| :--- | :--- |
| A defect in the repository's adapter or configuration, with self-repair reachable | Settled inside tillr: one deduplicated express repair item is filed or linked. When it lands, the inputs digest changes and the backend is probed again |
| Live host or process state, a falsified probe, or a repository defect whose repair seats are blocked | The operating session, with the failed-probe packet |
| Credentials, billing, a subscription, or an outage that would need a change of model or policy | The owner, with a question and options. Nothing switches models by itself (`R-BP2`) |

### 7.3 The failed-probe escalation packet

Every upward notice carries what its reader needs without searching logs: the closed backend, its route and the seats and held items it affects; the closing run and its cause; the probe's trigger, digest, exit code, duration, summary and evidence file; the triage run, any linked item and which repair seats are blocked; and the action needed or the owner's question.

## 8. Worked cases

| Case | Without automatic probing | With it |
| :--- | :--- | :--- |
| A transient single failure | The backend stays closed until someone probes it by hand | One probe passes within seconds, the backend reopens, and nobody is woken |
| An outage, or a broken harness build | The manual probe discards its output | The probe fails, its evidence is kept, and the operating session is woken with the packet |
| An adapter defect on a secondary backend while the core seats are open | A person reads logs, files a defect, waits and probes | Triage files one repair item; when it lands the backend is probed and reopens unattended |
| An expired credential | A person investigates and then asks the owner | One failed probe with a redacted summary escalates to the owner with options |
| A provider that passes tiny prompts and fails real runs | Each manual probe reopens a backend that fails again | The guard of [§5.2](#52-the-back-to-back-guard) refuses the second reopen and escalates with both runs |

## 9. Edge cases

| Case | Behavior |
| :--- | :--- |
| Several runs fail on one backend at once | One probe runs for the newest closure; a probe older than a newer closure cannot reopen it |
| The probe hangs | The timeout ends it as a failed probe; other backends and store readers are not blocked |
| The loop stops during a probe | No event is recorded, and the next start runs the one probe still owed |
| Policy is reloaded while the backend is closed | The inputs digest changes and one input-change probe runs |
| The review seat's backend closes | Reopening the backend clears both its alarm and the judge-unavailable alarm derived from it, with the candidate's lane intact ([`D-JL27`](../reference/tillr-judge-and-lifecycle.md#the-lane-release-for-judge-waits-is-dropped-d-jl27)) |
| A credential is refreshed with no file changed | The digest never includes secret values, so nothing fires; the manual command tests and reopens the backend |
| Startup or a binary roll changes `inputs_digest` while closed by a policy-bearing run | The `input-change` probe derives `--subagent-policy` (and `--probe-access`) from the active closing run ([`D-BP10`](#D-BP10)), so startup cannot reopen the backend without proving the failing worker launch path |
| A non-policy run succeeds between two policy-bearing closing runs under unchanged inputs | Amended [`D-BP4`](#D-BP4) ignores non-matching interleaved runs and runs dispatched before the prior reopen, recording `falsified-by-repeat` without running another probe |

## 10. The build, in slices that each land alone

`D-BP8` *(designer's decision; the owner may overturn it)*. All six slices have landed on `main` (verified against `33262f442f49`). Their companion task records (`s1`–`s6`) were retired from active dispatch via designer reconciliation.

| Slice | What landed | Follows | Status |
| ---: | :--- | :--- | :--- |
| 1 | The structured probe event, the redactor and the evidence file (`internal/policy`) | - | Built (`2d20dfac`) |
| 2 | The five adapters' `--probe` mode and the derived smoke check (with optional `Backend.Probe` config override, [`OQ-BP2`](#OQ-BP2)), usable from `tillr-drain probe-backend` without a supplied command | 1 | Built (`682acc06`; path fix `878f0fb2`; Pi env-dir refactor `1b393999`) |
| 3 | Automatic probing in the loop on a closing outcome, bounded exponential backoff for transient outages, and input changes ([`OQ-BP1`](#OQ-BP1)), with the back-to-back guard | 1, 2 | Built (`82b3d158`) |
| 4 | Truthful movers and probe status across the hold rules, the alarms, `tillr drain why` and the Observatory | 1, 3 | Built (`a875195c`) |
| 5 | The shipped watch rule moves from every closure to failed probes only, so a passing probe wakes nobody | 1, 3 | Built (`50aa0c94`) |
| 6 | The reachability check, routing through alert triage when repair roles are open or escalating immediately otherwise ([`OQ-BP3`](#OQ-BP3)), and the escalation packet | 3, 4, 5 | Built (`4ab491a9`) |

## 11. What this does not do

- It never moves work to another model or backend (`R-BP2`).
- It never polls indefinitely on a timer, and never repeats a non-transient, auth, quota, or falsified failed probe under unchanged inputs ([`OQ-BP1`](#OQ-BP1)).
- It never probes into an active quota window.
- It gives neither the watcher nor the triage seat a remedy (`R-BP4`).
- It never guesses a choice reserved to the owner: credentials, subscriptions, spend limits and policy changes escalate with options.

## 12. Alternatives considered and risks

| Alternative | Verdict |
| :--- | :--- |
| The watcher or the triage seat runs the probe | Rejected: they apply no remedies (`R-BP4`), and triage may itself run on the closed backend |
| Dispatch a queued run on a lane to test the backend | Rejected: it deadlocks when that run's seat uses the closed backend, and wastes a lane on a check that writes nothing |
| Probe again every few minutes | Rejected: time passing is not a changed input ([landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)) |
| Call the harness directly, bypassing the adapter | Rejected: it tests an environment the workers do not run in |
| Use a quota or profile query as the check | Rejected: such a query can succeed while every model call is refused |

| Risk | Mitigation |
| :--- | :--- |
| A minimal prompt passes while real runs fail | The back-to-back guard ([§5.2](#52-the-back-to-back-guard)) |
| Probe output leaks a credential into the store | Full output goes only to an owner-only file; the stored summary is short and redacted |
| A repair item for a core backend deadlocks silently | The reachability rule ([§7.1](#71-the-self-repair-reachability-rule)) |
| A probe at the repository root edits tracked files | Tools are disabled at the harness, and the prompt carries no repository instruction |

## 13. Open questions

A consumer follow-up request (``, following `3f013384`, which stopped passing `--no-session` on fresh Pi triage runs) asks to remove `--no-session` from the `--probe` branch of [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) (and sync its [`yolo-packs/tillr/` mirror](../../yolo-packs/tillr/files/local/share/tillr/tillr-run/backends/pi/run-pi) via `just pack-sync`) with a failing regression test first in `tools/tillr-run/`, so each paid Pi probe persists a standard discoverable Pi session file that TokenBadger can count.

Checked on `d0c9fec9` against [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json): the request has no `F1`–`F6` flaw, and collides solely with [`D-BP2`](#D-BP2) and [§4](#4-what-smoke-check-runs) item 3 (`F7`):

- **Current Pi probe behavior matches `D-BP2`.** In [`run-pi`](../../tools/tillr-run/backends/pi/run-pi), the `if [ "$probe" -eq 1 ]` branch passes `--no-session --no-tools --no-skills --no-context-files --no-prompt-templates --no-mcp --no-extensions`, and `usage()` describes `--probe` as sessionless. Running `rg -n 'no-session' tools/tillr-run/backends/pi/run-pi` returns only that `--probe` line. `TestAdaptersProbeMode` in [`probe_adapters_test.go`](../../tools/tillr-run/probe_adapters_test.go) asserts `"--no-session"` is present in `run-pi --probe` argv (while [`tools/tillr-run/backends/pi/README.md`](../../tools/tillr-run/backends/pi/README.md#pausing-and-continuing) states session persistence stays enabled for pausing worker runs, not `--probe`).
- **Isolation vs. visibility.** `relocate_pi_session` in `run-pi` matches worker sessions by recorded id (`*_"$session".jsonl`). Because `--probe` passes neither `--session` nor `--session-id` and runs at the repository root with `PI_CODING_AGENT_DIR` from [`pi-agent-dir.sh`](../../tools/tillr-run/backends/pi/pi-agent-dir.sh), dropping `--no-session` would mint a fresh session id under that agent directory's sessions directory for the repository root without reading or advancing any paused worker or designer session. Each probe would write a small session file visible to any Pi session or tool scanning the repository root under that agent directory.
- **Other adapters stay unchanged.** In `TestAdaptersProbeMode`, the Claude probe passes `--no-session-persistence` and the Muse probe omits `--session-id`. Only Pi is requested here.
- **Why this needs an owner ruling.** The saved request does not name `D-BP2` for revision, and repository evidence matches `D-BP2`, so the design seat cannot revise `D-BP2` unilaterally. Until [`OQ-BP4`](#OQ-BP4) is answered, `D-BP2` stands unchanged and `run-pi --probe` keeps `--no-session`.

1. <a id="OQ-BP4"></a>💬 **OQ-BP4: Should `run-pi --probe` persist a fresh, discoverable Pi session so TokenBadger can reconcile paid probe spend, instead of running sessionless under [`D-BP2`](#D-BP2)?**

   - **Option A (keep a fresh Pi probe session, as requested):** Amend [`D-BP2`](#D-BP2) and [§4](#4-what-smoke-check-runs) item 3 for the Pi adapter only so `run-pi --probe` drops `--no-session`, passes no `--session` / `--session-id`, and stays tool-free, bounded, single-turn, and at the repository root. Update `TestAdaptersProbeMode` to require `--no-session` is absent and a fresh session file is written, and build the filed request as written. Trade-off: each probe writes a small session file under the agent directory's sessions folder for the repository root.
   - **Option B (stay sessionless, carry probe usage outside Pi sessions):** Keep [`D-BP2`](#D-BP2) unchanged, close the filed request, and track separate work to record probe token usage in tillr's own probe record and teach TokenBadger to read it.
   - **Option C (keep what is built):** Keep [`D-BP2`](#D-BP2) unchanged and close the filed request, accepting that paid Pi probe turns are not reconciled in TokenBadger.

   <!-- vantage: question id=OQ-BP4 leaning="Option A: a fresh Pi session id still satisfies D-BP2's stated reason for sessionlessness (no paused worker or designer session is read or advanced) and reconciles paid probe spend with no new TokenBadger surface." -->

   _Leaning:_ Option A. A fresh Pi session id still satisfies `D-BP2`'s stated reason for sessionlessness (no paused worker or designer session is read or advanced) and reconciles paid probe spend with no new TokenBadger surface.

---

## Decision Ledger

Rows `R-BP1` to `R-BP5` quote the owner's dated statements verbatim; [`OQ-BP1`](#OQ-BP1) to [`OQ-BP3`](#OQ-BP3) record the 2026-12-02 rulings that cleared those questions (while [`OQ-BP4`](#OQ-BP4) remains open in [§13](#13-open-questions)). Rows `D-BP1` to `D-BP10` are the designer's decisions (`D-BP3` amended by [`OQ-BP1`](#OQ-BP1)).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-BP1"></a>[`OQ-BP1`](#OQ-BP1) | **Owner ruling (amends `D-BP3`).** Use standard bounded exponential backoff probing for transient external outages (e.g. 15 s → 60 s → 5 m) plus re-probing on input changes, while escalating auth/quota/unrepairable failures immediately and preserving the back-to-back guard (`D-BP4`). Standard engineering practice; should not have required an OQ. | 2026-12-02, owner | [§1](#1-the-rulings-and-the-case), [§5](#5-when-the-smoke-probe-runs-and-when-it-refuses-to-repeat) | Yes (`82b3d158`, `tools/tillr-drain/internal/policy/closed_backend_probe.go`) |
| <a id="OQ-BP2"></a>[`OQ-BP2`](#OQ-BP2) | **Settled (Option A).** Derive the smoke probe from each backend's existing adapter `--probe` mode, with an optional configuration override for custom or test setups. | 2026-12-02, owner | [§4](#4-what-smoke-check-runs) | Yes (`682acc06`, `878f0fb2`, `1b393999`: `Backend.Probe`, `Backend.ProbeCommand`, `DeriveProbePlan`) |
| <a id="OQ-BP3"></a>[`OQ-BP3`](#OQ-BP3) | **Settled by `R-BP1` (Option A).** Route failed probes through automated alert triage when triage and repair seats are on open backends, and escalate immediately to the operating session when any required repair seat is blocked. Already decided by `R-BP1` with no contradiction. | 2026-12-02, owner | [§7](#7-what-is-handed-upward-when-the-probe-fails) | Yes (`50aa0c94`, `4ab491a9`: `drain-backend-closed.toml`, `SelfRepairBlockedSeats`) |
| R-BP1 | **Owner ruling.** A problem the operating session could solve without the owner goes to a responsible agent, process or item inside tillr (*"I guess a working principle should be that if you ever feel that you as the whale could solve some problem, and it wouldn't need to be escalated to me, then that problem should escalate to... a similarly responsible agent, process, ticket, whatever, within Tiller, rather than popping up to you."*) | 2026-11-21, owner | [§1](#1-the-rulings-and-the-case) | - |
| R-BP2 | **Owner ruling.** No fallback to another model or backend (*"why does Terra having some error mean that we automatically flip to Sol? I don't like that. I hate fallbacks. Fallbacks are almost always wrong. We need deliberate choices, not fallbacks. We need to fix what's wrong. We don't need to just randomly try something else."*) | 2026-11-20, owner | [§1](#1-the-rulings-and-the-case) | - |
| R-BP3 | **Owner ruling.** An unavailable backend or judge raises a visible alarm and is fixed (*"What does it mean for a judge's model to be unavailable? We have never had that. If it's unavailable, you raise a giant alarm and we fix it."*) | 2026-11-20, owner | [§1](#1-the-rulings-and-the-case) | The alarm surfaces |
| R-BP4 | **Owner ruling.** The watcher and alert triage apply no remedies (*"Every single one of these sounds like a fallback to cover an issue. We don't cover issues. We use this to find the issues and fix them."*) | 2026-11-21, owner | [§1](#1-the-rulings-and-the-case), [§3](#3-who-inside-tillr-probes-a-closed-backend) | - |
| R-BP5 | **Owner ruling.** Every alert gets an investigation and a recorded action (*"There shouldn't be a know about and don't file. There also shouldn't be an alert that we don't know why it fired, so we need an investigation and action."*) | 2026-11-22, owner | [§1](#1-the-rulings-and-the-case), [§7](#7-what-is-handed-upward-when-the-probe-fails) | - |
| <a id="D-BP1"></a>D-BP1 | **Designer's decision (from an operator request); the owner may overturn it.** The drain loop probes and reopens a closed backend; the manual command stays. **Rejected:** probing from the watcher, from the triage seat, or by a queued run on a lane | 2026-11-22, designer | [§3](#3-who-inside-tillr-probes-a-closed-backend) | Yes (`682acc06`, `82b3d158`) |
| <a id="D-BP2"></a>D-BP2 | **Designer's decision (from an operator request); the owner may overturn it.** A smoke check is a bounded, tool-free, sessionless single turn in the backend's own adapter environment on the closing run's route. **Rejected:** bare harness calls, quota probes and local profile queries | 2026-11-22, designer | [§4](#4-what-smoke-check-runs) | Yes (`682acc06`, `878f0fb2`, `1b393999`) |
| <a id="D-BP3"></a>D-BP3 | **Amended by [`OQ-BP1`](#OQ-BP1) (2026-12-02).** Originally prohibited timer-based probing; now uses bounded exponential backoff for transient external outages alongside closing-outcome and input-change triggers | 2026-11-22, amended 2026-12-02 | [§5.1](#51-the-triggers), [§5.3](#53-what-never-triggers-an-automatic-probe) | Yes (`82b3d158`) |
| <a id="D-BP4"></a>D-BP4 | **Designer's decision (amended 2026-12-25 from an operator request); the owner may overturn it.** The repeat guard: a closure following a prior reopening probe (any actor) under the same `inputs_digest` with no post-reopen non-closing run of the same launch-profile class in between is recorded as `falsified-by-repeat` without a subprocess; manual `probe-backend` still runs when asked ([§5.1](#51-the-triggers)) | 2026-11-22, amended 2026-12-25, designer | [§5.2](#52-the-back-to-back-guard) | Partly (`82b3d158`; 2026-12-25 interleaved-run and all-actor amendment not yet built) |
| <a id="D-BP5"></a>D-BP5 | **Designer's decision (from an operator request); the owner may overturn it.** The probe event carries its provenance and a redacted summary; full output goes to an owner-only file; the mover shown is the actual one | 2026-11-22, designer | [§6](#6-how-the-probe-result-is-recorded-and-shown) | Yes: Slice 1 (`2d20dfac`) and Slice 4 (`a875195c`, `tools/tillr-drain/alarms/closed_mover.go`) |
| <a id="D-BP6"></a>D-BP6 | **Designer's decision; the owner may overturn it.** Self-repair reachability is checked before a failed probe is settled inside tillr | 2026-11-22, designer | [§7.1](#71-the-self-repair-reachability-rule) | Yes (`4ab491a9`, `SelfRepairBlockedSeats`) |
| <a id="D-BP7"></a>D-BP7 | **Designer's decision (from an operator request); the owner may overturn it.** A failed probe routes to a repair item, the operating session or the owner by failure class | 2026-11-22, designer | [§7.2](#72-routing-the-three-failure-classes), [§7.3](#73-the-failed-probe-escalation-packet) | Yes (`50aa0c94`, `4ab491a9`, `FailedProbePacket`) |
| <a id="D-BP8"></a>D-BP8 | **Designer's decision; the owner may overturn it.** The build is the six slices of [§10](#10-the-build-in-slices-that-each-land-alone) (`s1`–`s6`) | 2026-11-22, designer | [§10](#10-the-build-in-slices-that-each-land-alone) | Yes: Slices 1–6 built (`2d20dfac`, `682acc06`, `82b3d158`, `a875195c`, `50aa0c94`, `4ab491a9`) |
| <a id="D-BP9"></a>D-BP9 | **Designer's decision; the owner may overturn it.** Until automatic probing is built, a shipped watch rule alerts on every closing outcome and clears on a passing probe or a non-closing outcome | 2026-11-22, designer | [§2](#2-what-exists-on-trunk-33262f442f49) | Superseded by Slice 5 (`50aa0c94`, `tools/tillr-watch/rules/drain-backend-closed.toml` now alerts on failed `drain.backend-probe`) |
| <a id="D-BP10"></a>D-BP10 | **Designer's decision (from an operator request); the owner may overturn it.** Derived probes recover the active closing run's launch context (`run.Request` plus archived `brief.md` `target_kind`, read-only node marker, `access`, and `subagent-policy.json`), classify `ProbeAccess` to match `run-pi`'s `goal_base` gate, pass `--subagent-policy` (and `--probe-access read_only` for non-writer runs) to `run-pi --probe` (selecting `pi-subagents` via the matching writer or `settings.json` non-writer path and compiling `--subagents-model-settings` via `run-pi`'s existing producer and `29e5addd`'s guard), and hash subagent-policy bytes, access mode, and non-secret `pi-subagents` package inputs in `InputsDigestWithOptions` so startup or unchanged-input probes cannot reopen a still-broken worker path. **Rejected:** unconditionally loading `pi-subagents` by directory existence on non-writer runs, classifying `ProbeAccess` without checking `target_kind`, silently skipping `--subagents-model-settings` in `--probe`, bypassing extensions, or zeroing backend caps | 2026-12-25, designer | [§4](#4-what-smoke-check-runs), [§4.1](#41-closing-run-launch-configuration-d-bp10) | No (settled 2026-12-25) |
