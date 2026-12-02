---
title: "A closed backend is probed and reopened inside tillr, and only a failed probe escalates"
status: in-review
stage: DESIGN
tags: [tillr, drain, backends, alarms, watch, triage, design]
summary: "When an infrastructure failure closes a backend, the drain loop itself tests that same backend once with a minimal single-turn prompt in the backend's own adapter environment. A passing probe reopens the backend; a failing one records scrubbed evidence, names a truthful mover, and routes to a repair item, the operating session or the owner. No model fallback and no timer retry. Automatic probing is not built; Slice 1 (structured probe event, credential redactor and failure evidence file) and the shipped watch rule that alerts on every closure are built, while Slices 2 to 6 await owner rulings on three open questions."
next: "Rule OQ-BP1 (when a probe runs on a closure), OQ-BP2 (how the smoke check is derived) and OQ-BP3 (who receives a failed probe) to release Slices 2 to 6."
depends-on:
  - landing-principles.md
  - operator-decisions-inside-tillr.md
  - tillr-alert-triage-seat.md
  - tillr-judge-and-lifecycle.md
  - tillr-per-step-question-holds.md
  - tillr-watch.md
vantage:
  status-chip: true
---

# A closed backend is probed and reopened inside tillr, and only a failed probe escalates

**Status:** 2026-12-02. Automatic probing (`D-BP1` to `D-BP4`, `D-BP6`, `D-BP7`, and the truthful-mover half of `D-BP5`) is not built, and [`OQ-BP1`](#OQ-BP1) to [`OQ-BP3`](#OQ-BP3) are open. What is built is Slice 1 of `D-BP5` (the structured `drain.backend-probe` record, credential redactor and mode-`0600` failure evidence file in [`backend_probe_record.go`](../../tools/tillr-drain/internal/policy/backend_probe_record.go) and [`backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go), landed in `2d20dfac`), the shipped watch rule of `D-BP9` ([`tools/tillr-watch/rules/drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml), routed to `receiver = "triage"`), and [the alert triage seat](./tillr-alert-triage-seat.md) that Slice 6 builds on. Build tasks and per-step question waits live in [`tillr-closed-backend-probe-plan.md`](./tillr-closed-backend-probe-plan.md): Slices 2 to 6 wait on the specific questions they need ([per-step question holds](./tillr-per-step-question-holds.md)). Only the owner's dated statements quoted verbatim in [§1](#1-the-rulings-and-the-case) (`R-BP1` to `R-BP5`) are owner rulings; every mechanism here (`D-BP1` to `D-BP9`) is the designer's decision, and the owner may overturn any of them.

> **In short.** When an infrastructure outcome closes a backend, `tillr-drain loop` tests that same backend once with a minimal single-turn prompt inside the backend's own adapter environment. If the probe passes, the drain records it and reopens the backend without waking anyone. If it fails, or a reopened backend closes again at once, the backend stays closed on an alarm, the scrubbed failure evidence is recorded, and tillr either files one repair item or escalates.

**Why it matters.** A single run that exits with an infrastructure failure closes its backend, and every seat mapped to that backend holds. In the measured case one such exit closed a backend serving three seats, and a one-word prompt run by hand six minutes later reopened it with nothing changed in between. That step is mechanical, and a mechanical step belongs inside tillr (`R-BP1`).

**Cost.** One minimal model turn per closing event, and one per change of the backend's inputs while it is closed. No worktree, no lane, and no tokens in normal operation.

**Needs your ruling:** [`OQ-BP1`](#OQ-BP1), [`OQ-BP2`](#OQ-BP2), [`OQ-BP3`](#OQ-BP3).

**Reads with:** [what the operator settled without the owner is settled inside tillr](./operator-decisions-inside-tillr.md), [the alert triage seat](./tillr-alert-triage-seat.md), [a failure is diagnosed, not waited out](./tillr-judge-and-lifecycle.md#424-diagnosing-a-repeated-failure-the-unbuilt-mechanism), [the judge and lifecycle design](./tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) and [the watch design](./tillr-watch.md).

**Words.** [The vocabulary](./tillr-vocabulary.md#5-the-words) defines item, lane, seat and verdict. **The operating session** is the foreground agent session that watches the drain. Three terms are used with exact meanings here:

- **Backend smoke probe**: a bounded, tool-free, sessionless single-turn model call against one named backend, in that backend's adapter environment and model configuration, recorded as a `drain.backend-probe` event.
- **Inputs digest** (coined here): a digest of the non-secret inputs that decide whether a closed backend's probe can behave differently: its policy entry, its adapter scripts, for the `pi` adapter its harness build and extension set, and for the `native` adapter its `tillr-run` binary revision.
- **Self-repair reachability** (coined here): whether every seat needed to plan, build, review and verify a repair item is mapped to an open backend. When the closed backend serves one of them, tillr cannot land its own repair.

---

## 1. The rulings and the case

Five dated statements of the owner bind the design verbatim:

1. **`R-BP1` (2026-11-21, [landing principle 16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)).** What the operating session can settle without the owner belongs inside tillr: *"I guess a working principle should be that if you ever feel that you as the whale could solve some problem, and it wouldn't need to be escalated to me, then that problem should escalate to... a similarly responsible agent, process, ticket, whatever, within Tiller, rather than popping up to you."*
2. **`R-BP2` (2026-11-20, [judge and lifecycle §4.15](./tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)).** No fallback to another model or backend: *"why does Terra having some error mean that we automatically flip to Sol? I don't like that. I hate fallbacks. Fallbacks are almost always wrong. We need deliberate choices, not fallbacks. We need to fix what's wrong. We don't need to just randomly try something else."*
3. **`R-BP3` (2026-11-20, [judge and lifecycle §4.15](./tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)).** An unavailable backend or judge raises a visible alarm and is fixed: *"What does it mean for a judge's model to be unavailable? We have never had that. If it's unavailable, you raise a giant alarm and we fix it."*
4. **`R-BP4` (2026-11-21, [`OQ-TW2`](./tillr-watch.md#OQ-TW2)).** The watcher and alert triage apply no remedies: *"Every single one of these sounds like a fallback to cover an issue. We don't cover issues. We use this to find the issues and fix them."*
5. **`R-BP5` (2026-11-22, [`D-TW64`](./tillr-watch.md#68-alert-investigation-mandatory-outcomes-tracking-item-links-and-variable-scoped-silences-d-tw64-d-tw65)).** Every alert gets an investigation and a recorded action: *"There shouldn't be a know about and don't file. There also shouldn't be an alert that we don't know why it fired, so we need an investigation and action."*

Probing the same backend is neither a fallback nor a cooldown:

- **No fallback.** No item, step or judge moves off its configured backend. The closed backend is the one probed. If it answers, held work resumes on it; if not, it stays closed on an alarm.
- **No timer, cooldown or retry count.** A closing run was a full worker session. One minimal prompt against the same adapter and model is an immediate measurement of whether the backend can answer at all ([landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)). Once a probe fails under a given inputs digest, no second automatic probe runs until the digest changes. Elapsed time never triggers one.

This amends [`D-JL24`](./tillr-judge-and-lifecycle.md#a-failed-run-holds-with-its-cause-d-jl24), which names the operator as the only mover of a closed backend.

## 2. What exists today

| Surface | Behavior | Gap |
| :--- | :--- | :--- |
| Closure recording (`RecordBackendOutcomes` in [`backend_outcomes.go`](../../tools/tillr-drain/drain/backend_outcomes.go); `RecordBackendOutcomesWith` in [`internal/policy/backend_outcomes.go`](../../tools/tillr-drain/internal/policy/backend_outcomes.go)) | Classifies each non-`command` run ending and records `backend_outcomes` plus `drain.backend-outcome` (`terminal_seq`, `class`, `closes`, `cause`) | Nothing inside tillr then tests whether the backend is down |
| Manual probe ([`backend_probe.go`](../../tools/tillr-drain/backend_probe.go); `ProbeBackend` / `ProbeBackendAs` in [`backend_availability.go`](../../tools/tillr-drain/drain/backend_availability.go); `ProbeBackendWith` / `ProbeBackendProvenance` in [`internal/policy/backend_availability.go`](../../tools/tillr-drain/internal/policy/backend_availability.go); [`backend_probe_record.go`](../../tools/tillr-drain/internal/policy/backend_probe_record.go)) | Runs a caller-supplied command after `--`, captures up to `64 KiB` of combined stdout and stderr, redacts credentials, writes a mode-`0600` failure evidence file under `.tillr/loop/backend-probe/`, records `drain.backend-probe` with top-level `success` plus structured provenance and a `512`-byte redacted summary, and reopens the backend (and any active quota refusal window) on exit 0 | The caller still invents the command after `--`; no adapter `--probe` mode or derived smoke check exists yet |
| Adapters ([`run-pi`](../../tools/tillr-run/backends/pi/run-pi), [`run-claude`](../../tools/tillr-run/backends/claude/run-claude), [`run-agy`](../../tools/tillr-run/backends/agy/run-agy), [`run-muse`](../../tools/tillr-run/backends/muse/run-muse), [`run-native`](../../tools/tillr-run/backends/native/run-native)) | Each requires `preflight_brief` and resolves its own harness binary, agent directory, environment and flags for a worker run | A bare command on the ambient `PATH` tests a different environment and can pass while lane workers still fail |
| Movers ([`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`backend_availability.go`](../../tools/tillr-drain/drain/backend_availability.go), [`alarms.go`](../../tools/tillr-drain/alarms/alarms.go), [`tools/tillr-view/alarms.go`](../../tools/tillr-view/alarms.go)) | A closed backend names `operator` as its mover on holds and alarms | The operator is not watching between check-ins ([landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)) |
| Shipped watch rule ([`drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml), `D-BP9`) | Opens an alert on a closing `drain.backend-outcome` (`receiver = "triage"`) and clears on a passing `drain.backend-probe` or non-interrupted non-closing outcome | It does not match a failed `drain.backend-probe`, and it dispatches triage (which escalates live recovery to the operating session) for every closure, including one a single probe would reopen |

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

The probe uses the closing run's model route where the backend rotates among several. The manual command derives the same check when no command is supplied, so manual and automatic probes are identical. How the derivation is configured is [`OQ-BP2`](#OQ-BP2).

## 5. When the smoke probe runs, and when it refuses to repeat

Every trigger is a function of recorded store events and the current inputs digest, never a timer or a counter (`D-BP3`, designer's decision from an operator request; the owner may overturn it).

### 5.1 The three triggers

| Trigger | Precondition | Why it runs once |
| :--- | :--- | :--- |
| **Closing outcome** | The backend is closed by an outcome, no probe has been recorded after it, no quota window is active, and the closure is not falsified ([§5.2](#52-the-back-to-back-guard)) | Recording the probe, pass or fail, makes the precondition false |
| **Input change** | A failed probe exists after the closing outcome, and the current inputs digest differs from every digest already probed | It runs when a relevant input changed, such as a landed repair or a policy edit, and each digest is probed once |
| **Manual** | A person or the operating session runs the command | Always runs when asked |

### 5.2 The back-to-back guard

A provider can answer a ten-token prompt while failing every real run. Without a guard, each closure would be reopened by a passing probe and the drain would burn one queued item after another.

**`D-BP4` *(designer's decision; the owner may overturn it)*.** Before a closing-outcome probe, the drain reads the backend's previous outcome. If that also closed the backend, was reopened by an automatic probe under the same inputs digest, and no run on the backend ended outside infrastructure in between, the probe's verdict is falsified. The drain runs no subprocess, records a failed probe with the trigger `falsified-by-repeat` naming both runs, leaves the backend closed, and escalates. This compares two adjacent records; it is not a count.

### 5.3 What never triggers an automatic probe

1. Elapsed time.
2. A loop restart: outcomes and probes are durable, so a restart sees the failed probe and runs none.
3. A quota window: a refusal with a stated reset is governed by [`D-JL26`](./tillr-judge-and-lifecycle.md#quota-exhaustion-is-not-an-exception-d-jl26).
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
| The review seat's backend closes | Reopening the backend clears both its alarm and the judge-unavailable alarm derived from it, with the candidate's lane intact ([`D-JL27`](./tillr-judge-and-lifecycle.md#the-lane-release-for-judge-waits-is-dropped-d-jl27)) |
| A credential is refreshed with no file changed | The digest never includes secret values, so nothing fires; the manual command tests and reopens the backend |

## 10. The build, in slices that each land alone

`D-BP8` *(designer's decision; the owner may overturn it)*. Slice 1 is built (`2d20dfac`); Slices 2 to 6 are not built and wait on [`OQ-BP1`](#OQ-BP1) to [`OQ-BP3`](#OQ-BP3). Concrete task definitions and per-step question waits live in [`tillr-closed-backend-probe-plan.md`](./tillr-closed-backend-probe-plan.md); [the alert triage seat](./tillr-alert-triage-seat.md) that Slice 6 builds on is already built.

| Slice | What lands | Follows | Status |
| ---: | :--- | :--- | :--- |
| 1 | The structured probe event, the redactor and the evidence file (`internal/policy`) | — | Built (`2d20dfac`) |
| 2 | The five adapters' `--probe` mode and the derived smoke check, usable from the manual command without a supplied command | 1, [`OQ-BP2`](#OQ-BP2) | Waits on [`OQ-BP2`](#OQ-BP2) |
| 3 | Automatic probing in the loop on a closing outcome and on an input change, with the back-to-back guard | 1, 2, [`OQ-BP1`](#OQ-BP1), [`OQ-BP2`](#OQ-BP2) | Waits on [`OQ-BP1`](#OQ-BP1), [`OQ-BP2`](#OQ-BP2) |
| 4 | Truthful movers and probe status across the hold rules, the alarms, `tillr drain why` and the Observatory | 1, 3, [`OQ-BP1`](#OQ-BP1), [`OQ-BP3`](#OQ-BP3) | Waits on [`OQ-BP1`](#OQ-BP1), [`OQ-BP3`](#OQ-BP3) |
| 5 | The shipped watch rule moves from every closure to failed probes only, so a passing probe wakes nobody. Under option C of [`OQ-BP1`](#OQ-BP1) the existing rule stays | 1, 3, [`OQ-BP1`](#OQ-BP1), [`OQ-BP3`](#OQ-BP3) | Waits on [`OQ-BP1`](#OQ-BP1), [`OQ-BP3`](#OQ-BP3) |
| 6 | The reachability check, routing through alert triage or directly, and the escalation packet | 3, 4, 5, [`OQ-BP3`](#OQ-BP3) | Waits on [`OQ-BP3`](#OQ-BP3) |

## 11. What this does not do

- It never moves work to another model or backend (`R-BP2`).
- It never polls on a timer, and never repeats a failed probe under unchanged inputs.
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

---

## Open Questions

1. 💬 **OQ-BP1: Should tillr automatically test a disabled backend right after a failure, or wait until its setup changes?**

   When a worker run fails because of an infrastructure problem—such as a network blip, a missing program, or an expired key—tillr disables that backend and pauses every task waiting on it. Sometimes the problem was a brief glitch that a single quick test prompt would clear right away, while other times the error message already points to a broken setup or missing credential. Deciding when to run that automatic test determines whether tillr recovers from brief glitches on its own or waits for a configuration change or human help.

   - **A — Test once right after any failure, and again if the setup changes.** Tillr sends one minimal test prompt as soon as a backend is disabled, and retests only if its configuration or runner files change later. This clears brief glitches automatically without maintaining a list of error patterns, and a permanent failure still fails once and escalates. (If a backend passes the test prompt but fails the next real task, tillr stops reopening it automatically.)
   - **B — Skip the immediate test when the error message already names a setup or credential failure.** Tillr tests immediately only for unclear or possibly temporary failures, and raises an alert right away when the error clearly states a missing key, bad configuration, or missing program. This saves one doomed test call on obvious setup errors, at the cost of maintaining a list of those error patterns.
   - **C — Never test automatically right after a failure; wait until the setup changes.** Tillr disables the backend and wakes the operating session (the foreground session watching the queue) on every failure, running an automatic test only after a configuration or runner fix lands. This avoids any automatic check after a failure, at the cost of waking the operating session for every brief glitch.

   <!-- vantage: question id=OQ-BP1 leaning="A (Test once right after any failure) — one quick test prompt clears brief glitches without maintaining an error-pattern list, while the repeat guard prevents endless reopenings." -->

   _Leaning:_ A (Test once right after any failure) — one quick test prompt clears brief glitches without maintaining an error-pattern list, while the repeat guard prevents endless reopenings.

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-BP2: Should tillr derive the backend test command from each backend's existing runner, or configure a separate command per backend?**

   Each backend already has a runner script that sets up its model, account, environment variables, and flags for real worker tasks. If the health test uses a separate, hand-written command, it can test the wrong environment and pass even when real worker tasks still fail. We need to decide whether the runner scripts themselves should provide a built-in test mode, and whether operators or automated tests should be able to override that command.

   - **A — Derive the test from the backend's existing runner, with an optional override in configuration.** Each backend runner provides a built-in test mode that uses the same model and environment setup as a worker task, while configuration can still supply a custom command when needed. This prevents configuration drift in normal use while keeping a simple hook for automated tests.
   - **B — Derive the test from the backend's existing runner only, with no override.** Every test runs through the same built-in runner mode, with no way to substitute a different command in configuration. This guarantees that even test setups exercise the real runner path, at the cost of requiring test doubles to implement that mode.
   - **C — Require an explicit test command in each backend's configuration.** Leave the backend runners unchanged and configure a standalone shell command for each backend's test. This avoids modifying the runners, at the cost of duplicating model, account, and environment settings that can drift out of sync.

   <!-- vantage: question id=OQ-BP2 leaning="A (Derive from the runner, with an optional override) — reusing the backend runner keeps the test faithful to real worker runs while giving automated tests a simple way to plug in a stub." -->

   _Leaning:_ A (Derive from the runner, with an optional override) — reusing the backend runner keeps the test faithful to real worker runs while giving automated tests a simple way to plug in a stub.

   **Answer:**
   > _(empty — fill in when decided)_

3. 💬 **OQ-BP3: When an automatic backend test fails, should tillr try automated alert triage first or wake the operating session right away?**

   When an automatic test fails, tillr has already confirmed that the failure is not a brief glitch. Some failures—such as a broken script on a secondary backend—can be diagnosed and queued for repair automatically by the alert-triage role (the automated responder that investigates alerts), as long as that role and the repair roles still have working backends. Other failures—such as an expired credential or an outage that takes down the core repair roles—need the operating session or the owner right away.

   - **A — Route through automated triage when it can still run and file repairs, and wake the operating session immediately otherwise.** If the triage role and the roles needed to build and verify a fix are on working backends, triage investigates and files a repair task inside tillr; if the disabled backend blocks any of them, tillr skips triage and wakes the operating session at once. This keeps routine secondary-backend defects inside tillr without risking a stalled repair.
   - **B — Wake the operating session directly every time a test fails.** Skip automated triage whenever a backend fails its test and hand the failure straight to the operating session. This treats every confirmed backend outage as urgent and spends no extra model tokens on triage, at the cost of waking the operating session for defects tillr could repair on its own.

   <!-- vantage: question id=OQ-BP3 leaning="A (Route through triage when repair roles are open) — tillr can file and fix secondary backend defects on its own when core roles are healthy, while skipping triage prevents a deadlock when they are not." -->

   _Leaning:_ A (Route through triage when repair roles are open) — tillr can file and fix secondary backend defects on its own when core roles are healthy, while skipping triage prevents a deadlock when they are not.

   **Answer:**
   > _(empty — fill in when decided)_

---

## Decision Ledger

Rows `R-BP1` to `R-BP5` quote the owner's dated statements verbatim. Rows `D-BP1` to `D-BP9` are the designer's decisions, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| R-BP1 | **Owner ruling.** A problem the operating session could solve without the owner goes to a responsible agent, process or item inside tillr (*"I guess a working principle should be that if you ever feel that you as the whale could solve some problem, and it wouldn't need to be escalated to me, then that problem should escalate to... a similarly responsible agent, process, ticket, whatever, within Tiller, rather than popping up to you."*) | 2026-11-21, owner | [§1](#1-the-rulings-and-the-case) | — |
| R-BP2 | **Owner ruling.** No fallback to another model or backend (*"why does Terra having some error mean that we automatically flip to Sol? I don't like that. I hate fallbacks. Fallbacks are almost always wrong. We need deliberate choices, not fallbacks. We need to fix what's wrong. We don't need to just randomly try something else."*) | 2026-11-20, owner | [§1](#1-the-rulings-and-the-case) | — |
| R-BP3 | **Owner ruling.** An unavailable backend or judge raises a visible alarm and is fixed (*"What does it mean for a judge's model to be unavailable? We have never had that. If it's unavailable, you raise a giant alarm and we fix it."*) | 2026-11-20, owner | [§1](#1-the-rulings-and-the-case) | The alarm surfaces |
| R-BP4 | **Owner ruling.** The watcher and alert triage apply no remedies (*"Every single one of these sounds like a fallback to cover an issue. We don't cover issues. We use this to find the issues and fix them."*) | 2026-11-21, owner | [§1](#1-the-rulings-and-the-case), [§3](#3-who-inside-tillr-probes-a-closed-backend) | — |
| R-BP5 | **Owner ruling.** Every alert gets an investigation and a recorded action (*"There shouldn't be a know about and don't file. There also shouldn't be an alert that we don't know why it fired, so we need an investigation and action."*) | 2026-11-22, owner | [§1](#1-the-rulings-and-the-case), [§7](#7-what-is-handed-upward-when-the-probe-fails) | — |
| D-BP1 | **Designer's decision (from an operator request); the owner may overturn it.** The drain loop probes and reopens a closed backend; the manual command stays. **Rejected:** probing from the watcher, from the triage seat, or by a queued run on a lane | 2026-11-22, designer | [§3](#3-who-inside-tillr-probes-a-closed-backend) | — |
| D-BP2 | **Designer's decision (from an operator request); the owner may overturn it.** A smoke check is a bounded, tool-free, sessionless single turn in the backend's own adapter environment on the closing run's route. **Rejected:** bare harness calls, quota probes and local profile queries | 2026-11-22, designer | [§4](#4-what-smoke-check-runs) | — |
| D-BP3 | **Designer's decision (from an operator request); the owner may overturn it.** Automatic probing is driven by events and inputs: at most one probe per closing outcome and one per new inputs digest. **Rejected:** periodic re-probing | 2026-11-22, designer | [§5.1](#51-the-three-triggers), [§5.3](#53-what-never-triggers-an-automatic-probe) | — |
| D-BP4 | **Designer's decision; the owner may overturn it.** The back-to-back guard: a closure that follows a probe-reopened closure with no good run between is recorded as falsified, without a second probe | 2026-11-22, designer | [§5.2](#52-the-back-to-back-guard) | — |
| D-BP5 | **Designer's decision (from an operator request); the owner may overturn it.** The probe event carries its provenance and a redacted summary; full output goes to an owner-only file; the mover shown is the actual one | 2026-11-22, designer | [§6](#6-how-the-probe-result-is-recorded-and-shown) | Partly: Slice 1 built (`2d20dfac`, `tools/tillr-drain/internal/policy/backend_probe_record.go` and `backend_availability.go`); truthful movers (Slice 4) unbuilt |
| D-BP6 | **Designer's decision; the owner may overturn it.** Self-repair reachability is checked before a failed probe is settled inside tillr | 2026-11-22, designer | [§7.1](#71-the-self-repair-reachability-rule) | — |
| D-BP7 | **Designer's decision (from an operator request); the owner may overturn it.** A failed probe routes to a repair item, the operating session or the owner by failure class | 2026-11-22, designer | [§7.2](#72-routing-the-three-failure-classes), [§7.3](#73-the-failed-probe-escalation-packet) | — |
| D-BP8 | **Designer's decision; the owner may overturn it.** The build is the six slices of [§10](#10-the-build-in-slices-that-each-land-alone), planned with per-step question holds in [`tillr-closed-backend-probe-plan.md`](./tillr-closed-backend-probe-plan.md) | 2026-11-22, designer | [§10](#10-the-build-in-slices-that-each-land-alone) | Partly: Slice 1 of 6 built (`2d20dfac`); Slices 2 to 6 await [`OQ-BP1`](#OQ-BP1) to [`OQ-BP3`](#OQ-BP3) |
| D-BP9 | **Designer's decision; the owner may overturn it.** Until automatic probing is built, and permanently under option C of [`OQ-BP1`](#OQ-BP1), a shipped watch rule alerts on every closing outcome and clears on a passing probe or a non-closing outcome | 2026-11-22, designer | [§2](#2-what-exists-today) | Yes: `tools/tillr-watch/rules/drain-backend-closed.toml` |
