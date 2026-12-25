---
title: "Restarting tillr in place, pausing sessions, and post-landing roll and push"
status: accepted
stage: CURRENT
verified: 2026-12-02
covers:
  - .tillr.toml
  - tools/tillr/settings/settings.go
  - tools/tillr-drain/restart/restart.go
  - tools/tillr-drain/drain/restart.go
  - tools/tillr-drain/drain/stop.go
  - tools/tillr-drain/drain/schema_roll.go
  - tools/tillr-drain/alarms/store_roll.go
  - tools/tillr-drain/drain/restart_work.go
  - tools/tillr-drain/drain/restart_examination.go
  - tools/tillr-drain/drain/restart_judge.go
  - tools/tillr-drain/drain/restart_rolling.go
  - tools/tillr-drain/drain/heavy_loop.go
  - tools/tillr-drain/drain/steps.go
  - tools/tillr-drain/heavyrun/heavy_proof_supervisor.go
  - tools/tillr-drain/heavyrun/heavy_owner_watch.go
  - tools/tillr-drain/internal/gateland/coordinator.go
  - tools/tillr-drain/internal/procguard/orphan.go
  - tools/tillr-drain/drain/parallel_restart.go
  - tools/tillr-drain/drain/quota_continue.go
  - tools/tillr-drain/drain/post_landing.go
  - tools/tillr-drain/drain/push_refused.go
  - tools/tillr-run/run/pause.go
  - tools/tillr-run/pihelper/stop_at_gap.go
  - tools/tillr-view/restart.go
  - tools/tillr-view/build.go
  - tools/tillr-roll/
  - tools/tillr-drain/keep/keep.go
  - tools/tillr-drain/keep/restart.go
related:
  - ./tillr-drain-successor.md
  - ./tillr-build-commit.md
  - ./observatory-redesign.md
  - ./tillr-refused-push.md
  - ../design/tillr-selfhosted-build.md
  - ./gate.md
tags: [tillr, drain, view, run, restart, settings, reference]
summary: "How tillr replaces `tillr-drain loop` and `tillr-view serve` in place through restart requests recorded in the store, pauses and continues agent sessions without spending an attempt, reads `.tillr.toml`, and rolls and pushes after landings."
---

# Restarting tillr in place, pausing sessions, and post-landing roll and push

> **Delivered copy.** This is `docs/reference/tillr-restart.md` from this repository at commit `dff5efbf7e` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-restart.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-02 against `2127d3a570d1f25943697907ca7d3230364b2ff6`
by reading the code named in `covers`. UNMEASURED: this reference records no
observation of a live restart, pause or push.

> **In short.** A restart is a request recorded in the store and addressed to a
> role. The running loop or observatory checks the binary a fresh launch would
> run, then replaces its own process image with it; workers already running keep
> their leases. A session pause is a second kind of request, answered by the
> runner according to what the harness can resume. `.tillr.toml` turns on the
> automatic roll and push that follow a landing; every such default is off.

| Package or program | Responsibility |
| :--- | :--- |
| `restart` in `tools/tillr-drain` | Restart requests, answers and build facts; candidate resolution and the in-place replacement |
| `drain` in `tools/tillr-drain` | When the loop may replace itself; what it releases first and reclaims after; post-landing roll and push |
| `run` in `tools/tillr-run` | Pause requests, adapter pause kinds, the paused ending and its continuation |
| `settings` in `tools/tillr` | Parses and validates `.tillr.toml` |
| `tools/tillr-view` | The observatory's own restart, and the build and restart facts it displays |
| `tools/tillr-roll` | This repository's test-build-install script and loop keeper |

---

## Restart requests and answers

Neither `tillr-drain loop` nor `tillr-view serve` watches the filesystem for a
rebuilt binary ([`D-RT2`](#why-its-this-way)). Package `restart` coordinates
through three append-only event kinds and no table of its own:

- **`drain.restart-request`** (`File`) addresses a request to role `drain` or
  `view`.
- **`drain.restart-answer`** (`Restarter.Record`) settles one request as
  `restarted`, `already-current`, `refused` or `superseded`, with the builds it
  moved between and a detail line. The newest unanswered request for a role is
  the only one acted on; `Restarter.Settle` answers every older one
  `superseded`. Both kinds carry `oldest_pending_id`, written in the same
  transaction as the event: on a request, the oldest request still unanswered
  for its role when it was filed (its own ID when none was); on an answer, the
  oldest request still unanswered for its role after it (omitted when none
  remains). `drain-restart-unanswered` measures one stretch from that ID.
- **`drain.build-started`** (`PublishBuild`, read by `ReadBuild`) records the
  build a loop or observatory is running each time one starts or completes a
  restart. For role `drain`, `publishDrainBuild` mints `session_id` and holds
  `<canonical_store>.loops/<hash>.present` open for writing before opening its
  write transaction, and `BuildFact` also records start provenance:
  `restart_request` (in-place restart request ID), `stop_request` (preceding
  unconsumed `drain.stop-requested` ID or `"drain_sessions"` pre-event fallback),
  `initial` (`true` on the first drain start in a store with no prior drain
  build or session), `session_id`, `loop_owner` (`{pid, start, domain, uid}`),
  `session_relaunch` (`true` on a cold start in a new process domain after a dead
  prior foreign-domain loop with no prior `drain.loop-ended` `stop == "fault"`,
  no carried in-place `restart_request`, and no `stop_request`, including when a
  pending `drain.restart-request` from `tillr-drain keep` is also recorded), and
  `prior_domain` (the prior loop's process domain when `session_relaunch` is `true`),
  and `prior_operator_stop` (`true` when the prior `drain.build-started`'s session
  ended with a `drain.loop-ended` carrying `stop == "operator-stop"` after it, with
  no `stop == "fault"` exit for that session). A `stop == "fault"` `drain.loop-ended`
  at any sequence after the prior `drain.build-started`, from any session, vetoes the
  marker, so a clean stop does not suppress an alert when a later fault occurred. A
  carried in-place `restart_request` or a newer `drain.stop-requested` bypasses this
  classification entirely (those starts stay quiet through their own provenance, and
  `prior_operator_stop` stays `false`). `drain.loop-ended` is recorded on clean
  operator stops only for a started session, so operators can tell from the event
  why a clean stop did or did not suppress `drain-unrequested-start`.

### Resolving and comparing the candidate binary

`LauncherCandidate` resolves the executable a fresh launch would run. When
`TILLR_LAUNCHER` is set - the pack's launchers, such as
[`yolo-packs/tillr/programs/tillr-drain/run`](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr/programs/tillr-drain/run),
export it - it runs that launcher with `TILLR_LAUNCHER_RESOLVE=1`, and the
launcher prints the binary it would run without running it. Otherwise it
resolves the process's own executable path through symlinks.

`FileDigest` hashes the running image and the candidate. Equal digests settle
the request as `already-current`. When they differ and the candidate's check
passes, `Restarter.Replace` sets `TILLR_RESTART_REQUEST` and
`TILLR_RESTART_FROM` and calls `syscall.Exec`. The new image's
`Restarter.Adopt` reads and unsets both, publishes its build, and records
`restarted`. A request filed while no process holds the role is answered
`already-current` by the next process to start.

---

## Replacing the loop and observatory in place

### `tillr-drain restart` and `tillr-drain loop --check`

`tillr-drain restart` files a `drain` request and prints its id; `--wait` blocks
until the answer and exits `1` on `refused`.

Before giving up its image, the running loop runs the candidate with its own
arguments plus `--check` ([`D-RT5`](#why-its-this-way)). `tillr-drain loop
--check` validates flags, settings, policies, step programs and any required
store migration, without committing the migration or starting a pass. A nonzero
exit answers `refused` with the candidate's output, and the old loop keeps
running.

### Safe replacement boundaries inside `tillr-drain loop`

The loop replaces itself without waiting for agent sessions to finish
([`D-RT3`](#why-its-this-way)). `gateRestartWith` (package `drain`) decides
when:

1. **Deferred while follow-up work is busy.** A request stays unanswered for a
   later pass while a post-landing roll or push (`restartActionDeferred`) is
   running. An active trunk proof never defers a restart
   ([`OQ-TPS1`](#OQ-TPS1); `rg -n 'restartProofActive|allowDuringProof' tools/tillr-drain`
   returns nothing).
2. **Never queued behind a gate or landing.** Short mechanical steps - claiming,
   store judgment, the landing - hold a shared lock (`restartMechanical`). The
   restart takes that lock only if it is free at that moment (`TryLock`);
   otherwise the request waits for a later pass. Long waits (model sessions,
   whole-tree checks, a detached gate, a detached trunk proof) release the
   shared lock and poll for a restart instead.
3. **Rechecked at the last moment.** `Restarter.Replace` returns
   `ErrSuperseded` when a newer request arrived, and checks the candidate again
   when the binary on disk changed after `Settle`.
4. **Examinations released explicitly.** `syscall.Exec` keeps the process id
   and start time, so the successor cannot infer that an examiner is gone.
   `releaseRestartExaminations` records the release in the store first. A
   candidate whose detached gate is live or already finished keeps its lane
   leased, and `reclaimDetachedGateExaminationsWith` in the successor awaits or
   consumes that gate's result without running the gate again.
5. **Detached gates and detached trunk proofs outlive the exec.** A candidate
   gate runs under a detached supervisor (`--tillr-gate-supervisor`,
   [`D-GR17`](gate.md#D-GR17)) that writes `gate.face.json` and
   `gate.done.json` in the run's directory. The after-merge trunk proof runs
   under a detached supervisor (`--tillr-heavy-proof`,
   [Detached trunk proofs across a loop restart](#detached-trunk-proofs-across-a-loop-restart))
   that writes `heavy-attempt.face.json` and `heavy-attempt.done.json` under
   `<git-common-dir>/tillr-gate/`, and `gateRestartWith` calls
   `reclaimDetachedHeavyProof` alongside `reclaimDetachedGateExaminationsWith`.
   Rolling checks invoked directly by `ProcessSteps` hold a close-on-exec pipe
   (`rollingOwnership` in
   [`tools/tillr-drain/drain/restart_rolling.go`](../../tillr-drain/drain/restart_rolling.go)),
   so a successful exec releases ownership and a failed one keeps it.
6. **Inherited children are reaped.** `adoptRestart` publishes the live build
   and answers only the request carried across the exec; it does not pause,
   resume or record a build for any run. It lists the children the old image
   left (`inheritedChildren`), and `reapInherited` collects them as they exit.

### Candidate gates across a loop fault vs. an operator stop

When `tillr-drain loop` ends on a fault (`StopFault` - an unhandled pass or step
error, or a failed session heartbeat), an in-flight candidate gate
(`--tillr-gate-supervisor`) stays running instead of being terminated, its
candidate's lane lease stays held, and the next loop reattaches to its live
`gate.face.json` or consumes its finished `gate.done.json` and records
`gate.verdict` without running the gate again ([`D-RT12`](#D-RT12), *designer
decision from an operator request, 2026-11-30; not an owner ruling, and the
owner may overturn it*). A fault in unrelated loop machinery says nothing about
the candidate's tree ([Landing Principle §3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once),
[`D-GR2`](gate.md#D-GR2)), and non-stop loop transitions do not kill test work
in flight ([`D-RT3`](#why-its-this-way), [`D-RT4`](#why-its-this-way)).

- **Distinguishing a fault exit from an operator stop.** Before cancelling step
  coordinators on `StopFault`, `Loop` marks fault-exit state on `gateland.State`
  (`MarkFaultExit`). On context cancellation under that mark, `awaitDetachedGate`
  atomically writes `gate.detached.json` (`run_id`, `owner_pid`,
  `owner_start_ticks`, `detached_at_ms`) in the run's gate directory instead of
  calling `stopDetachedGate` or recording `gate.stopped`, and `Loop` releases
  the examination claim (`releaseRestartExaminations`) while retaining the
  candidate's unbounded lane lease (if the faulted loop cannot write that
  release before exiting, `ReapDeadLoopRuns` preserves the lease via
  `DetachedGates` and `reclaimDetachedGateExaminations` reclaims the dead
  examiner's candidate on the next loop). On its `50ms` owner poll,
  `superviseDetachedGate` refreshes `(owner_pid, owner_start_ticks)` from
  `gate.face.json`; when that owner process is gone, a matching
  `gate.detached.json` keeps the supervisor running until the gate exits and
  writes `gate.done.json`, or until a successor loop reattaches in
  `startOrAttachDetachedGate` by rewriting `gate.face.json` with the new loop's
  `(owner_pid, owner_start_ticks)` and removing `gate.detached.json`. An
  operator stop (`tillr-drain stop` with or without `--end-runs`, `SIGINT` or
  `SIGTERM` on a live loop, or caller context cancellation) or a trunk conflict
  writes no `gate.detached.json` and sends `SIGTERM` to `--tillr-gate-supervisor`
  (`stopDetachedGate`, and `stopDetachedGatesForStore` in `Stop` when no live
  loop session remains); an unhanded crash (`SIGKILL`) leaves no matching
  `gate.detached.json`, so the `50ms` owner poll kills the gate's process group
  and reaps its subtree.
- **Bounding a gate with no loop attached, without a time limit.** No wall-clock
  timeout, lease deadline, or retry cap is added ([`D-GR15`](gate.md#D-GR15),
  [`D-GR17`](gate.md#D-GR17), [Landing Principle §8](../design/landing-principles.md#8-a-gate-that-cannot-answer-must-say-which),
  [Landing Principle §11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)).
  `tillr-gate` executes a finite check plan under its progress watchdog
  ([`tools/tillr-gate/watchdog.go`](../../tillr-gate/watchdog.go):
  `WatchdogSampleInterval = 1000ms`, `WatchdogSilentSamples = 60`), which samples
  output bytes, CPU time (`CPUTimeNS`), and process membership every second: a
  check making progress under load finishes normally, whereas a hung check with
  `60` consecutive silent 1-second samples has its process group killed and ends
  `tillr-gate` with `ExitStalled` (`6`), causing `--tillr-gate-supervisor` to
  reap any remaining descendants (`finishHeavyTree`), write `gate.done.json`,
  and exit `0`. `--tillr-gate-supervisor` holds `PR_SET_CHILD_SUBREAPER`
  (`prepareHeavyTree`) and runs the gate in its own process group
  (`Setpgid: true`), `tillr-gate shards` and `go-affected` bind test shard
  process groups to `tillr-gate` ([`D-GR17`](gate.md#D-GR17)), and
  `tillr-drain stop` stops and reaps any headless fault-detached gate on demand.

### Detached trunk proofs across a loop restart

Under [`OQ-TPS1`](#OQ-TPS1) and [`D-TPS2`](#D-TPS2), the after-merge trunk proof
runs in its own detached supervisor (`--tillr-heavy-proof`) bound to the loop's
`(OwnerPID, OwnerStartTicks)`, so an in-place `syscall.Exec` restart never waits
on an active proof and never holds gate starts or worker dispatches behind one:

- **Spawning and process supervision.** `startOrAttachDetachedHeavyProof`
  ([`tools/tillr-drain/drain/heavy_loop.go`](../../tillr-drain/drain/heavy_loop.go))
  first re-attaches to an existing `heavy-attempt.done.json` or live
  `heavy-attempt.face.json` under `<git-common-dir>/tillr-gate/`. When none is
  present, it checks `beginHeavyProof` (so a new proof does not start during the
  brief `restartMechanical` drain right before `syscall.Exec`), writes
  `heavy-attempt.spec.json` (`HeavyProofSpec`), and spawns
  `tillr-drain --tillr-heavy-proof <spec>` (`init()` in
  [`tools/tillr-drain/drain/steps.go`](../../tillr-drain/drain/steps.go)
  calling `heavyrun.SuperviseHeavyProof` in
  [`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tillr-drain/heavyrun/heavy_proof_supervisor.go))
  in its own session (`Setsid: true`, `ProcessClassProof` nice or cgroup
  priority). The parent closes its readiness pipe as soon as
  `heavy-attempt.face.json` (`HeavyProofFace`) or `heavy-attempt.done.json`
  (`HeavyProofDone`) is published.
- **Locks, owner liveness, and subreaper cleanup.** `--tillr-heavy-proof` sets
  `PR_SET_CHILD_SUBREAPER` (`PrepareHeavyTree`), acquires
  `<git-common-dir>/tillr-loop.lock` (`AcquireLoopLock`), runs
  `HeavyRunner.RunAttempt` with `DeferSettlement: true` (holding `heavy.lock`
  and `heavy-running.lock` for `heavy-running.json`), and injects drain-layer
  judge and worktree-registry hooks through `HeavyProofCallbacks` so package
  `heavyrun` imports nothing in `drain` ([`D-GR47`](gate.md#D-GR47)). A
  background goroutine polls `OwnerWatch.Gone()`
  ([`tools/tillr-drain/heavyrun/heavy_owner_watch.go`](../../tillr-drain/heavyrun/heavy_owner_watch.go))
  every `50ms` (`OwnerPollMS` default) with `OwnerGoneGrace` (`1s`): an in-place
  `syscall.Exec` from a non-leader Go thread briefly turns the old thread-group
  leader into a zombie while the executing thread takes over its identity, so
  `OwnerWatch` treats the loop as stopped only after `HeavySupervisorRunning`
  reads false for the full grace period. An operator stop (`tillr-drain stop`,
  `SIGINT`/`SIGTERM`) or a loop crash cancels the proof and reaps its descendant
  process tree (`FinishHeavyTree`, [`D-GR17`](gate.md#D-GR17)).
- **Re-attachment and authoritative settlement in `Loop`.** `gateRestartWith`
  ([`tools/tillr-drain/drain/restart.go`](../../tillr-drain/drain/restart.go))
  leaves `heavy-attempt.face.json` untouched across `syscall.Exec` and calls
  `reclaimDetachedHeavyProof` in the replacement image. `awaitDetachedHeavyProof`
  polls every `25ms` for `heavy-attempt.done.json` (and answers any legacy
  `heavy-early.request.json` left by an earlier build via
  `handleDetachedHeavyEarly` writing `heavy-early.answer.json`). Whichever
  `tillr-drain` image is running when `heavy-attempt.done.json` appears runs
  `settleDetachedHeavyProof`
  ([`tools/tillr-drain/drain/heavy_loop.go`](../../tillr-drain/drain/heavy_loop.go))
  to advance `refs/tillr/green` (`update-ref` CAS) and write
  `green-<tip>.json`, publish `heavy.json` (`PublishHeavy`), land disabled tests
  (`landDisabledTests`), and file fixer items (`fixHeavyChecks` and
  `recordFixerItemsWithLock`). When owner exit or an operator signal interrupts
  `--tillr-heavy-proof`, `settleDetachedHeavyProof` returns `CancelHeavyError`
  and records the cancellation without emitting `drain.heavy-fault`.

### `tillr-view restart` and `tillr-view serve`

`tillr-view restart` files a `view` request, with the same `--wait`. The server
polls for a pending request, checks the candidate with `<args> --check`, closes
its WebSocket connections, shuts the HTTP server down within a bound
([Current values](#current-values)), and replaces itself. When shutdown
overruns the bound or the exec fails, it reopens its listener on the same
address, answers `refused`, and keeps serving. The observatory shows the
running build and recent restart events in its header and in
`tillr view status`.

---

## Pausing a session

The loop starts every `tillr-run exec` in its own process group, with standard
input closed and output redirected to files in the run's directory. It holds no
pipe to a worker, so a worker survives the loop's exec and the loop's signals.

`tillr-run pause --run <id>` (`RequestPause`, package `run`) appends a
`run.pause-request` event for a run that holds a lane lease. It changes no item
state, attempt count or verdict. Besides the operator, the loop files a pause
when a run must wait out a quota window, bounded by
`roll.pause_timeout_seconds`.

Each backend adapter declares one `pause-kind`, which decides how
`tillr-run exec` answers the request ([`D-RT4`](#why-its-this-way),
[`D-RT9`](#why-its-this-way)):

| `pause-kind` | Shipped adapters | How the run stops | How the next segment continues |
| :--- | :--- | :--- | :--- |
| `stops-at-a-gap` | [`pi`](../../tillr-run/backends/pi/pause-kind) | `tillr-run pi-stop-at-gap` signals the harness process alone, once its session header shows the handler is installed. The harness finishes the tool calls in flight, starts none, saves the session and exits. The process group is killed only if the request's timeout expires first. | Resumes the saved session in the same lane and worktree. |
| `stops-where-it-stands` | [`claude`](../../tillr-run/backends/claude/pause-kind) | Terminates the process group, waits a short grace, and kills any survivor. | Resumes the saved session. |
| `cannot-resume` | [`agy`](../../tillr-run/backends/agy/pause-kind), [`muse`](../../tillr-run/backends/muse/pause-kind) | The same termination. | Starts a new session whose opening message carries the interruption reason, the old transcript's path, the worktree's state and the original brief. |

A run stopped by a pause ends in state `paused` with end cause `restart`
(`StatePaused`, `EndRestart`), and the runner writes `pause-notice` in the
lane's durable directory saying whether it stopped at a gap or interrupted a
command. Settling a paused run spends no retry, raises no attempt number and
runs no gate. Unless a quota wait holds it, the loop continues the run on the
same attempt and lane with that notice as the prompt.

A run paused before its harness took a first turn has a staged session id but
no conversation behind it. When a quota continuation exits nonzero with no model
output and the harness's explicit diagnostic that the staged session has no
conversation (`No conversation found with session ID: <id>`), the loop treats
the session as gone, not the backend as broken (`failedDesignerResume`): it
records no backend-closing outcome and dispatches the next attempt at once as a
new session in the same settlement.

### Work in flight across a restart

A restart pauses nothing. Workers stay on their original leases, and the new
loop takes up their recorded results. `restartParallel` keeps every finished
result of a parallel read-only group and restarts only the executions the
operator interrupted or that were reclaimed after their owner died. A detached
judge run continues across the exec; the successor waits for its terminal
record (`awaitJudgeRecord`).

---

## The settings file

Per-repository configuration is [`.tillr.toml`](https://github.com/mschulkind-oss/tillr/blob/main/.tillr.toml) at the
repository root, read by package `settings`
([`D-RT7`](#why-its-this-way)). With no file, every automatic roll, push and
intake is off. An unknown table, an unknown key, a wrong type or an out-of-range
value refuses loop startup and `tillr-drain loop --check`.

| Table and keys | Default | Meaning |
| :--- | :--- | :--- |
| `[trunk] branch` | `"main"` | Short Git branch name where trunk landings go. Refuses `refs/` prefixes and invalid ref names. |
| `[gate] checks_dir` | `"tools/gate/checks"` | Clean repository-relative subdirectory (outside `.git`) holding the repository's `*.json` check declarations and optional `format.json` ([`D-RT11`](#why-its-this-way); [`D-UC23`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md#88-the-check-declarations-directory-is-configured-in-tillrtoml)). |
| `[roll] command`, `paths`, `pause_timeout_seconds` | no command, no paths, `120` | `paths` may be empty when `command` is set: an empty list disables the trunk binary roll while still allowing fork (`--pi` / `--pi-extensions`) rolls. When `paths` is nonempty, the command also runs after a trunk landing that touches a matching path. The timeout bounds a pause the loop files. |
| `[push] what`, `remote`, `ref` | `what = "none"` | `none`, `after-land`, `after-post-gate` or `tip`. The retired `after_landing` key is refused as an unknown key. An empty `remote` or `ref` resolves from the trunk's configured upstream. |
| `[lanes] protected_paths`, `[lanes.env]` | absent | Repository-shared lane protections and environment declarations. Lane counts are machine-local; use `tillr-drain scale` and `.tillr/state.db` instead. |
| `[candidate_size] file_limit`, `added_line_limit` | `27`, `1200` | Advisory size limits for a candidate. |
| `[preservation] max_untracked_files`, `max_untracked_file_bytes`, `max_untracked_total_bytes` | `256`, `2097152`, `16777216` | Bounds on the untracked files a lane save stages; past any bound only tracked edits are saved and the checkout is held. |
| `[sync] roadmaps` | none | Tracked roadmap paths the loop's document sync is scoped to. |
| `[intake] dir`, `paths` | none | Clean repository-relative directory and path prefixes for saved ideas. |
| `[comments]` | absent | Review-comment intake; see [`tillr-designer-sessions.md`](tillr-designer-sessions.md#comment-intake-and-batch-items). |
| `[prose] rewrite` | `false` | Whether prose findings become rewrite items or stay advisory. |
| `[workflows] default` | none | Seat name to workflow, see [`tillr-item-graphs.md`](tillr-item-graphs.md). |

A store whose lifecycle definition does not finish items by landing refuses
any `[trunk]`, `[roll]` or `[push]` key (`ReadWithoutLanding`). At startup and under
`--check`, `StartupLine` prints one line naming every setting, including
inactive defaults (including `gate.checks_dir="<value>"` under
[`D-RT11`](#why-its-this-way)). On landing, `reloadSettingsOnLanding` updates
non-restart settings (including `PostLanding.Gate`) in place without raising a
restart-only drift alarm.

### Landing branch

`[trunk] branch` names the branch that serves as the repository's trunk
(default `"main"`). It governs where candidates are squashed, what a fresh lane
starts from when no proved commit exists, what the after-merge proof proves,
where `refs/tillr/green` advances, which branch's upstream `[push]` resolves and
publishes, what the trunk fixer and auto-revert act on, and what the read faces
and Observatory display. A fork's own checkout keeps its own `main` branch.

The main checkout may remain on another branch while the loop lands on the
configured landing branch. Only when the main checkout is on the landing branch
does a landing or remote-sync replay update the main checkout's working tree;
otherwise the ref advances without disturbing the checked-out branch.

A store records `trunk.branch` in `meta` on its first trunk landing (and legacy
stores with prior non-patch landings default to `"main"`). If `.tillr.toml`
later names a different `[trunk] branch`, `tillr-drain` refuses to start (and
refuses `--check`) with an error naming both branches.
To switch `[trunk] branch` on a repository that already has a store with
landings:

1. Stop the loop.
2. Archive or remove `.tillr/state.db` and the trunk-bound refs
   (`refs/tillr/green`, `refs/tillr/trunk-history/*`, and
   `refs/tillr/published/*`).
3. Update `[trunk] branch` in `.tillr.toml` and initialize a new store (or
   revert `.tillr.toml` to the recorded branch).

---

## Post-landing roll and push

After each landing, and when the after-merge proof advances `refs/tillr/green`,
`afterLandingCandidate` and `afterGreen` (package `drain`) hand work to one
background runner per action (`landingAction`). A runner executes one job at a
time and keeps one pending slot: a newer tip replaces the pending one. Each
outcome is a `drain.post-landing-action` event; a nonempty detail shows in
`tillr view waiting`, and an empty one clears it. No outcome blocks the loop.

### Post-landing roll, pi fork roll, and extension roll

With `roll.command` set, three actions can follow a landing
([`D-RT6`](#why-its-this-way)):

1. **Binary roll.** A trunk landing that touches a `roll.paths` match runs the
   command through the shell in the repository root, then files the restart
   requests: both roles, or only `drain` for a
   [schema upgrade](#store-schema-upgrades). A refused roll leaves the old
   build running and records the failure.
2. **Pi fork roll.** A landing on the pi patch branch (`piForkPatchRef`), or a
   trunk landing touching the pi series' inputs (`piSeriesPaths`), runs the
   command with `--pi` (`submitPiRoll`).
3. **Extension roll.** A landing on another fork's patch branch
   (`isExtensionPatchBranch`), or a trunk landing touching extension inputs
   (`matchesExtensionRollPaths`), runs the command with `--pi-extensions`
   (`submitExtensionRoll`).

### Pushing what the proof has passed

With `push.what` set to `after-land`, `after-post-gate`, or `tip`, `pushDestination` resolves the remote
and ref and the loop pushes with a timeout, never forced
([`D-RT8`](#why-its-this-way)):

- **`after-post-gate`** ([`D-RT10`](#why-its-this-way)). Landings push nothing.
  `pushGreen` runs when the after-merge proof advances `refs/tillr/green`, and
  once at loop startup so a remote left behind catches up. It skips the network
  call when the remote-tracking branch already contains the green commit
  (`errAlreadyPublished`). The remote branch never receives an unproved trunk
  commit.
- **`after-land`** (and existing **`tip`**). Every trunk landing pushes the trunk (`pushTrunk`).
- **Hooks.** The push runs the repository's hooks. A `pre-push` hook that
  publishes fork patch branches publishes them at their current tips, even when
  the trunk push carries an older green commit.

### Linear replay on a refused push

Only a rejection that says the remote branch moved (`fetch first`,
`non-fast-forward` or `stale info`) is healed. `healRefusedPush` fetches the
branch and, under the landing lock (`lockTrunkHistory`), replays the
unpublished trunk commits onto the fetched tip in order, keeping authors and
messages and adding no merge commit. It records the fetched tip under
`refs/tillr/published/` as the last remote tip this clone accepted, and carries
`refs/tillr/green` across the rewrite so no trunk-rewritten hold follows.

A conflict leaves the trunk, the green ref and the checkout unchanged and files
a fenced express repair item (`remote-sync-conflict`). A merge commit among the
unpublished commits, or a checkout that cannot be moved safely, needs the
operator.

Under [OQ-RP4](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-refused-push.md#OQ-RP4), tillr stamps the
configured Git identity on its own trunk landings and enforces nothing about
any other commit's identity. The published pointer guards against a remote
rewrite, not against other authors.

---

## The developer's command in this repository

tillr owns the restart protocol. This repository owns how its own source tree
is tested, built, installed and kept running ([`D-RT1`](#why-its-this-way)).
Its settings name `just tillr-roll --no-request` as the roll command, for
landings under `tools/tillr*/` and `config/tillr/`.

### `tools/tillr-roll/` (`just tillr-roll` and `just tillr-build`)

[`tools/tillr-roll/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-roll/) turns one commit into
installed binaries in the environment's durable `bin` directory:

- **One roll at a time.** Rolls serialize on a file lock. A roll that waited
  rolls the tip as of when the lock frees, and does nothing when that tip was
  rolled meanwhile, so any number of landings during one roll cost one further
  roll.
- **Committed source only.** It rolls the current tip, or `--commit <sha>`.
  `just tillr-build` builds `refs/tillr/green`, or the commit named by
  `TILLR_BUILD_UNPROVED`, from a clean clone. The observatory front end is
  compiled in when its built assets exist
  ([`OQ-SH3`](../design/tillr-selfhosted-build.md#OQ-SH3)).
- **Tests skipped when already proved.** Tests are skipped when
  `refs/tillr/green` contains the tip, or when the tip's landing records the
  gated tree equal to the landed tree. Otherwise it runs
  [`tools/tillr-gate/shards`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/shards) (`tillr-gate shards`).
- **Smoke check, then swap.** Every program is built into a staging directory
  and run with `--help`; the staged `tillr-drain loop --check` runs against the
  store. Only then is each binary renamed into place. A failed step leaves the
  installed binaries untouched and appends `drain.roll-failed`.
- **Restart.** Without `--no-request` it requests both restarts itself and
  waits for the answers. `--pi` and `--pi-extensions` rebuild the pi fork and
  the extension directory without touching the Go binaries.

### Store schema upgrades

A landing that raises the store's schema version follows the ordinary roll:

1. The staged drain's `loop --check` tries the migration without committing it.
2. The roller exposes only the replacement drain. The other programs stay
   staged, so none can migrate the store while the old loop runs.
3. The old loop checks the candidate and replaces itself at its usual boundary.
4. The new loop commits the migration on its first writable startup, promotes
   the staged programs, publishes its build, answers the request, and only then
   requests the view's restart.

The keeper and the workers are not stopped. A running worker keeps its lease
and store connection, so a migration must preserve the writes a running worker
uses to record its result.

During the handoff window between step 2 (`StageSchemaRoll` replacing
`live/tillr-drain`) and step 4 (the replacement loop committing the migration),
two boundary rules govern schema compatibility ([`D-RT13`](#D-RT13), *planned —
not yet built on `HEAD`*):

- **Read faces stay read-only and strict.** `tillr-drain why`, `plan`, and
  `workers` never migrate and continue refusing both older and newer schemas
  via `checkStoreSchemaVersion` with exit code `3` (`record.ExitIncompatible`).
- **Handoff coordination and self-sampling never strand or mismatch the
  window.** Because `live/tillr-drain` is already the replacement binary before
  step 4, the `events`-only coordination helpers that never migrate
  (`FileWithOptions`, `ReadAnswers`, and `readAnswer` polled by `AwaitAnswer`
  in [`tools/tillr-drain/restart/restart.go`](../../tillr-drain/restart/restart.go),
  and `recordOperatorStartRequest` in
  [`tools/tillr-drain/keep/keep.go`](../../tillr-drain/keep/keep.go))
  must accept `1 <= version <= store.SchemaVersion` while still refusing
  `version < 1` and `version > store.SchemaVersion`, so `tillr-roll`,
  `tillr-drain restart`, `tillr-drain keep`, and `just tillr-restart` can hand
  off to the replacement loop instead of stranding the store at the older
  schema (`c247c7bd` added strict older-schema refusal on those paths). In
  parallel, the still-running old loop's read-face timing sampler
  (`resolveFaceCommand` in
  [`tools/tillr-drain/internal/readfacetiming/sampler.go`](../../tillr-drain/internal/readfacetiming/sampler.go))
  must execute its own running executable image (`/proc/self/exe` on Linux when
  no `Executable` override is injected, falling back to `os.Executable()`
  elsewhere) for `drain.*` faces instead of re-opening the overwritten
  `live/tillr-drain` pathname; sibling utilities still resolve beside
  `os.Executable()` because `StageSchemaRoll` keeps new companions staged until
  `ActivateSchemaRoll`.

A program the target commit no longer builds is retired only after the staging
directory is gone and the roll stamp matches; until then a marker beside the
stamp keeps both ([D-TW25](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW25)).

When the store check fails, the old loop stays running. A store failure in
preflight or migration raises the `store-roll-blocked` alarm; the mover is the
operator, who resolves the named problem and runs `just tillr-roll`. A later
drain build start clears it. When the event cannot be appended, the alarm is
read from `<store>.roll-alarm.json` instead.

### `tillr-drain keep` (`just tillr-keep` and `just tillr-restart`)

[`tools/tillr-drain/keep/keep.go`](../../tillr-drain/keep/keep.go) holds
`.tillr/keeper.lock` and keeps one loop running:

- It starts `tillr-drain loop` with the standard step programs and records its
  launch arguments in `.tillr/keeper.launch.json`.
- An in-place restart keeps the loop's process id, so the keeper keeps waiting
  on the same child.
- After any loop exit it waits and starts the loop again. The wait doubles on
  each quick exit up to a ceiling and resets after a long run
  ([Current values](#current-values)).
- `just tillr-keep --stop` stops the keeper alone and leaves the loop running.
  It checks the recorded process's start time before signaling.
- `just tillr-restart` builds the current tip with `TILLR_BUILD_UNPROVED`
  before anything is stopped. Before the first rename, `just tillr-build` runs
  every staged program with `--help`, then the staged `tillr-drain` with the
  arguments it is given. `keep --restart` passes the new keeper's
  `loop --check`, so the check uses the new programs and not the ones they
  would replace. A failed check leaves the installed programs unchanged. From the
  first rename to the last, `HUP`, `INT` and `TERM` are ignored. A source
  checkout builds first, and a failed build stops nothing: the keeper and the
  loop keep running and the error is returned. The build runs in its own process
  group. A `SIGINT`, `SIGTERM` or `SIGHUP` to the restart stops that group,
  leaves the keeper and the loop running, exits nonzero with `build was
  interrupted; the running loop was not stopped`, and leaves no build process
  behind. Once the build succeeds it stands the keeper down, stops the loop, and
  starts a new keeper. No build or check runs between the stop and the relaunch.

---

## Invariants and warnings

- **The exec keeps the process id and start time.** Never infer across a
  restart that an examiner or lease owner died from the process table alone.
  Ownership the loop holds in memory must sit on a close-on-exec descriptor or
  be released in the store before the exec.
- **No parent-held pipe to a child that must survive.** Such a child runs in
  its own process group or session with file-backed output that the parent
  closes at once. A pipe either stays open across the exec or kills the child
  when it closes.
- **The detached gate supervisor watches its owner by process id and start
  time, unless released on `StopFault`.** An operator stop (`tillr-drain stop`,
  `SIGINT`/`SIGTERM`) or an unhanded loop crash (`SIGKILL`, with no matching
  `gate.detached.json`) takes the gate's whole process tree with it; an in-place
  restart keeps `(owner_pid, owner_start_ticks)` unchanged, and an orderly
  `StopFault` exit writes `gate.detached.json` so the gate finishes and the next
  loop rebinds `gate.face.json` or consumes `gate.done.json` ([`D-RT12`](#D-RT12)).
- **The detached heavy-proof supervisor watches its owner by process id and
  start time with `OwnerGoneGrace` (`1s`).** An in-place `syscall.Exec` keeps
  `(owner_pid, owner_start_ticks)` unchanged and leaves `heavy-attempt.face.json`
  running; an operator stop (`tillr-drain stop`, `SIGINT`/`SIGTERM`) or loop
  crash cancels the proof and reaps its descendant tree (`FinishHeavyTree`,
  [`D-GR17`](gate.md#D-GR17)). `--tillr-heavy-proof` never mutates
  `refs/tillr/green` or store fixer rows directly; `Loop` settles
  `heavy-attempt.done.json` in `settleDetachedHeavyProof` ([`D-TPS2`](#D-TPS2)).
- **`tillr-run pi-stop-at-gap` signals only the harness process, only after the session
  header.** An earlier signal reaches the runtime's default handler, and a
  group-wide signal reaches tool children that die on it.

---

## Negative space

- **No filesystem watcher and no hot reload.** A restart happens only when a
  request is recorded.
- **A restart does not migrate a running session onto the new build.** A
  worker finishes the segment it started; only a pause request stops one early.
- **No forced push.** Recovery from a refused push is the linear replay; see
  [`tillr-refused-push.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-refused-push.md).
- **Patch-branch publication is not tied to `refs/tillr/green`.** Whether to
  narrow it to proved commits is undecided.

---

## Current values

| Value | Literal | Defined in |
| :--- | :--- | :--- |
| Restart poll during a long loop step | `50ms` | `restartPollInterval`, package `drain` |
| Detached heavy-proof owner poll; gone grace | `50ms`; `1s` | `SuperviseHeavyProof` ([`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tillr-drain/heavyrun/heavy_proof_supervisor.go)); `OwnerGoneGrace` ([`tools/tillr-drain/heavyrun/heavy_owner_watch.go`](../../tillr-drain/heavyrun/heavy_owner_watch.go)) |
| Detached heavy-proof loop await poll | `25ms` | `awaitDetachedHeavyProof` ([`tools/tillr-drain/drain/heavy_loop.go`](../../tillr-drain/drain/heavy_loop.go)) |
| Inherited-child reap interval | `200ms` | `reapInherited`, package `drain` |
| Observatory restart poll; shutdown bound | `250ms`; `30s` | `restartPoll`, `restartShutdownBound` in `tools/tillr-view` |
| Pause timeout | `120` seconds | `roll.pause_timeout_seconds`; `tillr-run pause --pause-timeout-seconds` |
| Grace before killing a harness that cannot stop at a gap | `10s` | package `run` in `tools/tillr-run` |
| Push timeout | `5m` | `pushTimeout`, package `drain` |
| Keeper wait after a loop exit | `60` seconds, doubling to `1800`; reset after a `300`-second run | [`tools/tillr-drain/keep/keep.go`](../../tillr-drain/keep/keep.go) |
| This repository's push setting | `push.what = "after-land"` | [`.tillr.toml`](https://github.com/mschulkind-oss/tillr/blob/main/.tillr.toml) |

---

<a id="decision-ledger"></a>

## Why it's this way

| ID | Decision | Why it stays |
| :--- | :--- | :--- |
| D-RT1 | The restart request, the session pause and `.tillr.toml` ship in tillr; the test-build-install script and the keeper stay in this repository *(owner ruling, 2026-11-15)* | Every repository running tillr needs restarts and settings; building from this source tree is specific to developing tillr here. |
| D-RT2 | A restart request is a store event addressed to a role, not an operating-system signal *(designer decision, 2026-11-15)* | A signal needs process discovery, races startup and exit, carries no answer, and is lost while the target is down. |
| D-RT3 | The loop replaces itself in place at once; running workers keep their leases and the new loop takes up their results *(owner ruling, 2026-11-15)* | Waiting for every run would make each upgrade as slow as the slowest tool command in flight. |
| D-RT4 | A gap-capable session pauses between tool calls, and a pause request carries a straggler bound; a tillr upgrade files no pause *(owner ruling, 2026-11-15, amended 2026-11-18)* | Stopping between tool calls wastes no tokens or command work, an explicit pause needs an upper bound, and an upgrade must never kill a long test run. |
| D-RT5 | The replacement is validated with `--check` before the running process gives up its image *(designer decision, 2026-11-15)* | Bad flags, settings, step programs or migrations are caught while the healthy process can still answer `refused`. |
| D-RT6 | Every landing that touches `roll.paths` rolls, with no per-commit opt-out *(owner ruling, 2026-11-15)* | Every landed change must leave the system working; changes that must take effect together belong in one commit. |
| D-RT7 | Repository automation is read from `.tillr.toml`, every default off and unknown keys refused *(owner ruling, 2026-11-15)* | Another repository must not inherit self-roll or push by accident, and a mistyped key must fail at startup. |
| D-RT8 | Automatic push is optional, off by default, never forced, and never blocks the loop *(owner ruling, 2026-11-15)* | A network outage or a diverged upstream must show as a waiting row, not halt lanes or overwrite remote history. |
| D-RT9 | A harness that cannot stop at a gap is terminated after a short grace on a pause, then resumed from its saved session or restarted from its transcript and worktree; the pi fork is patched to stop at a tool-call gap *(owner rulings, 2026-11-15 and 2026-11-18)* | An explicit pause stops every adapter promptly without losing worktree progress. |
| D-RT10 | This repository sets `push.what = "after-land"`; `after-post-gate` (replacing `green`) and `tip` stay available *(owner decision, 2026-11-18; updated 2026-12-03 in [operating-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#23-edit-items-in-place-and-publish-only-proved-commits))* | Explicit modes `after-land` (push after every landing, with guarantee strength governed by pre-gate settings) and `after-post-gate` (push after a heavy post-gate run passes) replace the `green` spelling with no alias. |
| D-RT11 | `.tillr.toml` defines `[gate] checks_dir` (default `"tools/gate/checks"`), validated as a clean repository-relative subdirectory outside `.git` with unknown keys, invalid paths and malformed `.tillr.toml` files refused under `D-RT7`, and reloaded in place on landing *(designer decision from an operator request, 2026-11-25; not an owner ruling, and the owner may overturn it; see [`D-UC23`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md#88-the-check-declarations-directory-is-configured-in-tillrtoml))* | A consumer repository that keeps its check declarations outside `tools/gate/checks` configures the path once for the fast gate, trunk proof, fixer gate and format check without per-invocation flags or silent fallbacks. |
| <a id="D-RT12"></a>D-RT12 | When `tillr-drain loop` exits on `StopFault`, an in-flight detached candidate gate (`--tillr-gate-supervisor`) is released via `gate.detached.json` instead of stopped, keeps its candidate's lane leased, remains bounded without a wall-clock limit by `tillr-gate`'s finite check plan, 60-second silent-progress watchdog ([`D-GR15`](gate.md#D-GR15)) and subreaper cleanup ([`D-GR17`](gate.md#D-GR17)), and has its `gate.done.json` (or live `gate.face.json`) consumed by the next loop without running the gate again; `tillr-drain stop`, `SIGINT`/`SIGTERM` and unhanded `SIGKILL` still terminate and reap the gate tree *(designer decision from an operator request, 2026-11-30; not an owner ruling, and the owner may overturn it)* | A loop fault in unrelated machinery (such as nine busy-store loop exits observed in a consumer repository on 2026-11-26 that cancelled three gates in flight, one 62 minutes in, at ~100 gate-minutes lost) says nothing about the candidate being gated ([`D-GR2`](gate.md#D-GR2), [Landing Principle §3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once)), whereas an operator stop or `SIGKILL` must still bound every test process cleanly ([`D-RT4`](#why-its-this-way), [`D-GR17`](gate.md#D-GR17)). |
| <a id="OQ-TPS1"></a>[`OQ-TPS1`](#OQ-TPS1) | Build Option A - run the trunk proof in a detached `--tillr-heavy-proof` supervisor bound to `(OwnerPID, OwnerStartTicks)` and re-attached across `syscall.Exec` like `--tillr-gate-supervisor`, removing `restartProofActive()` from `gateRestartWith` *(owner ruling, 2026-11-27: `"A. let's see how it works in practice"`)* | Waiting for an in-process trunk proof held pending restarts, gate starts, and worker dispatches for 11–35 minutes per proof (`682.69 min` total pending-restart wall time on 2026-11-25) and provoked hand restarts that killed active proofs. Option A preserves [`D-RT3`](#why-its-this-way), [`D-RT4`](#why-its-this-way), [`D-RT6`](#why-its-this-way), [`D-GR2`](gate.md#D-GR2), [`D-GR5`](gate.md#D-GR5), [`D-GR15`](gate.md#D-GR15), [`D-GR17`](gate.md#D-GR17), and [`D-GR47`](gate.md#D-GR47), rejecting headless survival across `tillr-drain stop` (Option B, which pulled against [`D-GR17`](gate.md#D-GR17)), in-process per-check yields (Option C), and full-proof deferral (Option D / `D-RTP1`). |
| <a id="D-TPS2"></a>D-TPS2 | Run the detached proof in `tillr-drain --tillr-heavy-proof <spec>` (`heavyrun.SuperviseHeavyProof`), exchange `heavy-attempt.{spec,face,done}.json` and legacy `heavy-early.{request,answer}.json` under `<git-common-dir>/tillr-gate/`, inject drain hooks via `HeavyProofCallbacks` ([`D-GR47`](gate.md#D-GR47)), poll owner liveness every `50ms` with `OwnerGoneGrace` (`1s`) to reap descendants on owner exit ([`D-GR17`](gate.md#D-GR17)) without emitting `drain.heavy-fault` on cancellation (`9e1ceb92`), keep `refs/tillr/green`, `PublishHeavy`, `landDisabledTests`, and fixer filing authoritative in `Loop` (`settleDetachedHeavyProof`), and delete `restartProofActive()` and `allowDuringProof` (`745c6cba`, `dcbe14c0`) *(designer decision, 2026-11-27; not an owner ruling, and the owner may overturn it)* | Reuses the `--tillr-gate-supervisor` process-supervision contract without importing `drain` into `heavyrun` or allowing a detached helper to mutate `refs/tillr/green` or store fixer rows outside `Loop`. |
| <a id="D-RT13"></a>D-RT13 | Keep the four-step schema-upgrade ordering (`StageSchemaRoll` -> in-place `syscall.Exec` -> replacement-loop migration -> `ActivateSchemaRoll`) without migrating during `tillr-roll` or inside read faces: accept `1 <= version <= store.SchemaVersion` without migrating (still refusing `version < 1` and `version > store.SchemaVersion`) in the `events`-only handoff helpers (`FileWithOptions`, `ReadAnswers`, and `readAnswer` in [`tools/tillr-drain/restart/restart.go`](../../tillr-drain/restart/restart.go), and `recordOperatorStartRequest` in [`tools/tillr-drain/keep/keep.go`](../../tillr-drain/keep/keep.go)), and pin default `drain.*` self-sampling in `resolveFaceCommand` ([`tools/tillr-drain/internal/readfacetiming/sampler.go`](../../tillr-drain/internal/readfacetiming/sampler.go)) to the running loop's own executable image (`/proc/self/exe` on Linux when no `Executable` hook is injected, falling back to `os.Executable()` elsewhere) *(designer decision, 2026-12-24; planned — not yet built on `HEAD`; not an owner ruling, and the owner may overturn it)* | Migrating during `tillr-roll` would publish a schema the still-running older loop cannot write (`D-RT3`, `D-RT4`, `store.CheckMigration`), and migrating inside a read face breaks the read-only contract ([`tillr-read-face-timing.md`](tillr-read-face-timing.md#1-terms-rulings-and-non-goals)). Rejecting `version < store.SchemaVersion` in `restart` and `keep` (`c247c7bd`) causes standalone `tillr-roll` (`RequestSchemaRollRestarts` / `defaultRestart`), `tillr-drain restart`, `tillr-drain keep`, and `just tillr-restart` to return an error after `StageSchemaRoll` replaces `live/tillr-drain`, failing the handoff and leaving the store unmigrated; in parallel, resolving `drain.why` through `os.Executable()` on Linux invokes the newly staged higher-schema `live/tillr-drain` from the still-running older loop against the unmigrated store during the pre-restart window. |
