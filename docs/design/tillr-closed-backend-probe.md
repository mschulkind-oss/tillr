---
title: "A closed backend is probed and reopened inside tillr, and only a failed probe escalates"
status: draft
stage: DESIGN
updated: 2026-12-20
tags: [tillr, drain, backends, alarms, watch, triage, design]
summary: "When an infrastructure failure closes a backend, the drain loop probes that same backend with a minimal single-turn prompt derived from the backend's own adapter (with optional config override), using bounded exponential backoff for transient outages plus re-probing on input changes and immediate escalation for auth/quota/unrepairable failures. A passing probe reopens the backend; a failing one records scrubbed evidence, names a truthful mover, and routes through alert triage when repair roles are open or escalates immediately when they are not. No model fallback. All six slices — 1 (2d20dfac), 2 (682acc06, with 878f0fb2 and 1b393999), 3 (82b3d158), 4 (a875195c), 5 (50aa0c94), and 6 (4ab491a9) — are built on main."
next: "All six original slices (2d20dfac, 682acc06, 82b3d158, a875195c, 50aa0c94, 4ab491a9) are built on main and OQ-BP1 to OQ-BP3 are settled. Answer OQ-BP4 on whether run-pi --probe should persist a fresh discoverable Pi session for TokenBadger reconciliation or remain sessionless under D-BP2."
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

**Status:** 2026-12-20. Original six slices audited against `33262f442f49` (2026-12-16); [`OQ-BP1`](#OQ-BP1), [`OQ-BP2`](#OQ-BP2), and [`OQ-BP3`](#OQ-BP3) are settled in the Decision Ledger below (`D-BP3` is amended to use bounded exponential backoff probing for transient outages alongside input-change re-probing), and all six slices are built on `main`. On 2026-12-20 (checked on `d0c9fec9`), [`OQ-BP4`](#OQ-BP4) was opened for a consumer follow-up request asking `run-pi --probe` to persist a fresh Pi session for TokenBadger reconciliation; [`D-BP2`](#D-BP2) remains unchanged until the owner rules on [`OQ-BP4`](#OQ-BP4):

- **Slice 1 (`2d20dfac`):** structured `drain.backend-probe` provenance, credential redactor (`RedactCredentials`), and mode-`0600` failure evidence file (`WriteProbeEvidence`) in [`backend_probe_record.go`](../../tools/tillr-drain/internal/policy/backend_probe_record.go) and [`backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go).
- **Slice 2 (`682acc06`, with relative adapter resolution fix `878f0fb2` and Pi environment-dir refactor `1b393999`):** adapter `--probe` mode across all five adapters ([`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-agy`](../../tools/tillr-run/backends/agy/run-agy), [`run-muse`](../../tools/tillr-run/backends/muse/run-muse), [`run-native`](../../tools/tillr-run/backends/native/run-native)), shared `run_probe_harness` / `probe-check` validation ([`preflight.sh`](../../tools/tillr-run/backends/preflight.sh), [`probe_check.go`](../../tools/tillr-run/extract/probe_check.go)), optional `Backend.Probe` override and `Backend.ProbeCommand` / `run.InputsDigest` ([`request.go`](../../tools/tillr-run/run/request.go), [`probe.go`](../../tools/tillr-run/run/probe.go)), and derived `tillr-drain probe-backend` without `-- <command>` ([`backend_probe_derive.go`](../../tools/tillr-drain/internal/policy/backend_probe_derive.go), [`backend_probe.go`](../../tools/tillr-drain/backend_probe.go)).
- **Slice 3 (`82b3d158`):** automatic loop probing on closing outcomes, bounded exponential backoff (`ClosedProbeBackoff`: 15 s → 60 s → 5 m) for transient failures, `input-change` re-probing, and the `falsified-by-repeat` back-to-back guard in [`closed_backend_probe.go`](../../tools/tillr-drain/internal/policy/closed_backend_probe.go).
- **Slice 4 (`a875195c`):** truthful backend-closed mover and latest probe projection across [`closed_mover.go`](../../tools/tillr-drain/alarms/closed_mover.go), [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-view/alarms.go`](../../tools/tillr-view/alarms.go), and Observatory [`BackendAlarms.tsx`](../../tools/tillr-view/web/src/components/BackendAlarms.tsx).
- **Slice 5 (`50aa0c94`):** shipped watch rule [`tools/tillr-watch/rules/drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml) moved from closing outcomes to failed `drain.backend-probe` events (`event.success == false`, `receiver = "triage"`).
- **Slice 6 (`4ab491a9`):** self-repair reachability (`SelfRepairBlockedSeats`), three-way failure-class routing, and the `FailedProbePacket` escalation packet in [`closed_backend_escalation.go`](../../tools/tillr-drain/internal/policy/closed_backend_escalation.go), [`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), and [`SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md).

By the designer's reconciliation on 2026-12-16 (not an owner ruling; the owner may overturn it), `stage: DECIDED` is retained through this reconciliation pass while [`tillr-closed-backend-probe-plan.md`](./tillr-closed-backend-probe-plan.md) retires `s1`–`s6` via `Cancelled by ruling:` so `tillr-item sync` closes any open task rows before both documents graduate to `stage: BUILT`.

> **In short.** When an infrastructure outcome closes a backend, `tillr-drain loop` tests that same backend with a minimal single-turn prompt derived from its own adapter environment, retrying transient external outages on a bounded exponential backoff (and re-probing whenever the backend's non-secret inputs change) while escalating auth, quota, and unrepairable failures immediately. If a probe passes, the drain records it and reopens the backend without waking anyone. If it fails or a reopened backend closes again at once, the backend stays closed on an alarm, the scrubbed failure evidence is recorded, and tillr routes through alert triage when repair roles are open or escalates immediately when they are not.

**Why it matters.** A single run that exits with an infrastructure failure closes its backend, and every seat mapped to that backend holds. In the measured case one such exit closed a backend serving three seats, and a one-word prompt run by hand six minutes later reopened it with nothing changed in between. That step is mechanical, and a mechanical step belongs inside tillr (`R-BP1`).

**Cost.** One minimal model turn per closing event, bounded backoff probes during transient outages, and one per change of the backend's inputs while closed. No worktree, no lane, and no tokens in normal operation.

**Reads with:** [what the operator settled without the owner is settled inside tillr](./operator-decisions-inside-tillr.md), [the alert triage seat](../reference/tillr-alert-triage-seat.md), [a failure is diagnosed, not waited out](./tillr-failure-diagnosis.md), [the judge and lifecycle design](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) and [the watch design](./tillr-watch.md).

**Words.** [The vocabulary](./tillr-vocabulary.md#5-the-words) defines item, lane, seat and verdict. **The operating session** is the foreground agent session that watches the drain. Three terms are used with exact meanings here:

- **Backend smoke probe**: a bounded, tool-free, sessionless single-turn model call against one named backend, in that backend's adapter environment and model configuration, recorded as a `drain.backend-probe` event.
- **Inputs digest** (coined here): a digest of the non-secret inputs that decide whether a closed backend's probe can behave differently: its policy entry, its adapter scripts, for the `pi` adapter its environment-supplied harness binary (`PI_HARNESS_BIN`) and agent directory (`TILLR_DEPLOYED_PI_AGENT_DIR` / `PI_CODING_AGENT_DIR`, simplified in `1b393999` from the earlier in-repo extension-set key landed in `682acc06`), and for the `native` adapter its `tillr-run` binary revision.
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

The probe uses the closing run's model route where the backend rotates among several. The manual command derives the same check from the backend's adapter `--probe` mode when no command is supplied, with an optional configuration override for custom or test setups ([`OQ-BP2`](#OQ-BP2)), so manual and automatic probes are identical.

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

**`D-BP4` *(designer's decision; the owner may overturn it)*.** Before a closing-outcome probe, the drain reads the backend's previous outcome. If that also closed the backend, was reopened by an automatic probe under the same inputs digest, and no run on the backend ended outside infrastructure in between, the probe's verdict is falsified. The drain runs no subprocess, records a failed probe with the trigger `falsified-by-repeat` naming both runs, leaves the backend closed, and escalates. This compares two adjacent records; it is not a count.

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

## 10. The build, in slices that each land alone

`D-BP8` *(designer's decision; the owner may overturn it)*. All six slices have landed on `main` (verified against `33262f442f49`). Their companion task records in [`tillr-closed-backend-probe-plan.md`](./tillr-closed-backend-probe-plan.md) are retired from active dispatch via designer reconciliation.

| Slice | What landed | Follows | Status |
| ---: | :--- | :--- | :--- |
| 1 | The structured probe event, the redactor and the evidence file (`internal/policy`) | — | Built (`2d20dfac`) |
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

A consumer follow-up request (`TILLR-372-persist-paid-probe-usage`, following `3f013384`, which stopped passing `--no-session` on fresh Pi triage runs) asks to remove `--no-session` from the `--probe` branch of [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) (and sync its [`yolo-packs/tillr/` mirror](../../yolo-packs/tillr/files/local/share/tillr/tillr-run/backends/pi/run-pi) via `just pack-sync`) with a failing regression test first in `tools/tillr-run/`, so each paid Pi probe persists a standard discoverable Pi session file that TokenBadger can count.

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

Rows `R-BP1` to `R-BP5` quote the owner's dated statements verbatim; [`OQ-BP1`](#OQ-BP1) to [`OQ-BP3`](#OQ-BP3) record the 2026-12-02 rulings that cleared every open question. Rows `D-BP1` to `D-BP9` are the designer's decisions (`D-BP3` amended by [`OQ-BP1`](#OQ-BP1)).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-BP1"></a>[`OQ-BP1`](#OQ-BP1) | **Owner ruling (amends `D-BP3`).** Use standard bounded exponential backoff probing for transient external outages (e.g. 15 s → 60 s → 5 m) plus re-probing on input changes, while escalating auth/quota/unrepairable failures immediately and preserving the back-to-back guard (`D-BP4`). Standard engineering practice; should not have required an OQ. | 2026-12-02, owner | [§1](#1-the-rulings-and-the-case), [§5](#5-when-the-smoke-probe-runs-and-when-it-refuses-to-repeat) | Yes (`82b3d158`, `tools/tillr-drain/internal/policy/closed_backend_probe.go`) |
| <a id="OQ-BP2"></a>[`OQ-BP2`](#OQ-BP2) | **Settled (Option A).** Derive the smoke probe from each backend's existing adapter `--probe` mode, with an optional configuration override for custom or test setups. | 2026-12-02, owner | [§4](#4-what-smoke-check-runs) | Yes (`682acc06`, `878f0fb2`, `1b393999`: `Backend.Probe`, `Backend.ProbeCommand`, `DeriveProbePlan`) |
| <a id="OQ-BP3"></a>[`OQ-BP3`](#OQ-BP3) | **Settled by `R-BP1` (Option A).** Route failed probes through automated alert triage when triage and repair seats are on open backends, and escalate immediately to the operating session when any required repair seat is blocked. Already decided by `R-BP1` with no contradiction. | 2026-12-02, owner | [§7](#7-what-is-handed-upward-when-the-probe-fails) | Yes (`50aa0c94`, `4ab491a9`: `drain-backend-closed.toml`, `SelfRepairBlockedSeats`) |
| R-BP1 | **Owner ruling.** A problem the operating session could solve without the owner goes to a responsible agent, process or item inside tillr (*"I guess a working principle should be that if you ever feel that you as the whale could solve some problem, and it wouldn't need to be escalated to me, then that problem should escalate to... a similarly responsible agent, process, ticket, whatever, within Tiller, rather than popping up to you."*) | 2026-11-21, owner | [§1](#1-the-rulings-and-the-case) | — |
| R-BP2 | **Owner ruling.** No fallback to another model or backend (*"why does Terra having some error mean that we automatically flip to Sol? I don't like that. I hate fallbacks. Fallbacks are almost always wrong. We need deliberate choices, not fallbacks. We need to fix what's wrong. We don't need to just randomly try something else."*) | 2026-11-20, owner | [§1](#1-the-rulings-and-the-case) | — |
| R-BP3 | **Owner ruling.** An unavailable backend or judge raises a visible alarm and is fixed (*"What does it mean for a judge's model to be unavailable? We have never had that. If it's unavailable, you raise a giant alarm and we fix it."*) | 2026-11-20, owner | [§1](#1-the-rulings-and-the-case) | The alarm surfaces |
| R-BP4 | **Owner ruling.** The watcher and alert triage apply no remedies (*"Every single one of these sounds like a fallback to cover an issue. We don't cover issues. We use this to find the issues and fix them."*) | 2026-11-21, owner | [§1](#1-the-rulings-and-the-case), [§3](#3-who-inside-tillr-probes-a-closed-backend) | — |
| R-BP5 | **Owner ruling.** Every alert gets an investigation and a recorded action (*"There shouldn't be a know about and don't file. There also shouldn't be an alert that we don't know why it fired, so we need an investigation and action."*) | 2026-11-22, owner | [§1](#1-the-rulings-and-the-case), [§7](#7-what-is-handed-upward-when-the-probe-fails) | — |
| <a id="D-BP1"></a>D-BP1 | **Designer's decision (from an operator request); the owner may overturn it.** The drain loop probes and reopens a closed backend; the manual command stays. **Rejected:** probing from the watcher, from the triage seat, or by a queued run on a lane | 2026-11-22, designer | [§3](#3-who-inside-tillr-probes-a-closed-backend) | Yes (`682acc06`, `82b3d158`) |
| <a id="D-BP2"></a>D-BP2 | **Designer's decision (from an operator request); the owner may overturn it.** A smoke check is a bounded, tool-free, sessionless single turn in the backend's own adapter environment on the closing run's route. **Rejected:** bare harness calls, quota probes and local profile queries | 2026-11-22, designer | [§4](#4-what-smoke-check-runs) | Yes (`682acc06`, `878f0fb2`, `1b393999`) |
| <a id="D-BP3"></a>D-BP3 | **Amended by [`OQ-BP1`](#OQ-BP1) (2026-12-02).** Originally prohibited timer-based probing; now uses bounded exponential backoff for transient external outages alongside closing-outcome and input-change triggers | 2026-11-22, amended 2026-12-02 | [§5.1](#51-the-triggers), [§5.3](#53-what-never-triggers-an-automatic-probe) | Yes (`82b3d158`) |
| <a id="D-BP4"></a>D-BP4 | **Designer's decision; the owner may overturn it.** The back-to-back guard: a closure that follows a probe-reopened closure with no good run between is recorded as falsified, without a second probe | 2026-11-22, designer | [§5.2](#52-the-back-to-back-guard) | Yes (`82b3d158`) |
| <a id="D-BP5"></a>D-BP5 | **Designer's decision (from an operator request); the owner may overturn it.** The probe event carries its provenance and a redacted summary; full output goes to an owner-only file; the mover shown is the actual one | 2026-11-22, designer | [§6](#6-how-the-probe-result-is-recorded-and-shown) | Yes: Slice 1 (`2d20dfac`) and Slice 4 (`a875195c`, `tools/tillr-drain/alarms/closed_mover.go`) |
| <a id="D-BP6"></a>D-BP6 | **Designer's decision; the owner may overturn it.** Self-repair reachability is checked before a failed probe is settled inside tillr | 2026-11-22, designer | [§7.1](#71-the-self-repair-reachability-rule) | Yes (`4ab491a9`, `SelfRepairBlockedSeats`) |
| <a id="D-BP7"></a>D-BP7 | **Designer's decision (from an operator request); the owner may overturn it.** A failed probe routes to a repair item, the operating session or the owner by failure class | 2026-11-22, designer | [§7.2](#72-routing-the-three-failure-classes), [§7.3](#73-the-failed-probe-escalation-packet) | Yes (`50aa0c94`, `4ab491a9`, `FailedProbePacket`) |
| <a id="D-BP8"></a>D-BP8 | **Designer's decision; the owner may overturn it.** The build is the six slices of [§10](#10-the-build-in-slices-that-each-land-alone), planned in [`tillr-closed-backend-probe-plan.md`](./tillr-closed-backend-probe-plan.md) | 2026-11-22, designer | [§10](#10-the-build-in-slices-that-each-land-alone) | Yes: Slices 1–6 built (`2d20dfac`, `682acc06`, `82b3d158`, `a875195c`, `50aa0c94`, `4ab491a9`) |
| <a id="D-BP9"></a>D-BP9 | **Designer's decision; the owner may overturn it.** Until automatic probing is built, a shipped watch rule alerts on every closing outcome and clears on a passing probe or a non-closing outcome | 2026-11-22, designer | [§2](#2-what-exists-on-trunk-33262f442f49) | Superseded by Slice 5 (`50aa0c94`, `tools/tillr-watch/rules/drain-backend-closed.toml` now alerts on failed `drain.backend-probe`) |
