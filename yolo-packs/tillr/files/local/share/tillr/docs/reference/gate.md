---
title: "The gate — declared checks, judged before the merge and proved after it"
status: accepted
stage: CURRENT
verified: 2026-12-03
covers:
  - tools/gate/
  - tools/tillr-gate/
  - tools/tillr/checkresult/
  - tools/tillr-loop/
  - tools/tillr-drain/internal/gatespans/heavy_steps.go
  - tools/tillr-drain/drain/fixer_gate.go
  - tools/tillr-drain/remotesync/fork_drift.go
  - tools/tillr-drain/drain/gate_recovery.go
  - tools/tillr-drain/drain/gate_stall.go
  - tools/tillr-drain/internal/lanepool/lane_base.go
  - tools/tillr-drain/internal/drainmodel/runner_timing.go
  - tools/tillr-drain/drain/scale_test.go
  - tools/tillr-drain/internal/boundary/worktree_registry.go
  - tools/tillr-drain/heavyrun/heavy_legacy_progress.go
  - tools/tillr-drain/heavyrun/heavy_proof_supervisor.go
  - tools/tillr-drain/redcap/
  - tools/tillr-view/heavy_misses.go
  - config/tillr/gate-policy.json
tags: [gate, checks, landing, proof, reference]
summary: "How the gate works: one JSON declaration per check, a fast tier that judges a candidate before it lands and a heavy tier that proves the trunk after the merge, the gate a trunk fixer gets and the rule for a fork check an upstream release turned red, passes remembered by a fingerprint of declared inputs, one classifier for every check result, budgets that are targets with a watchdog that ends only a stalled check, and the gate rework's decision ledger."
vantage:
  status-chip: true
---

# The gate

> **Delivered copy.** This is `docs/reference/gate.md` from this repository at commit `08ff2da928` (2026-12-20), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Source-verified 2026-12-03 against commit `3e35c17dc7d5`. On 2026-11-25 the owner ruled
[`OQ-GR4`](#OQ-GR4) (Option B), [`OQ-GR5`](#OQ-GR5) (Option A), [`OQ-GR6`](#OQ-GR6)
(Option A) and [`OQ-GR7`](#OQ-GR7) (Option B); all four are in the tree. In
[Why it's this way](#why-its-this-way), only rows quoting the owner's dated words are owner
rulings; every designer or operator-request decision may be overturned by the owner.
UNMEASURED: this reference was written by reading the code and the recorded decision ledger,
not by observing a gate run.

**The gate** decides whether a change may land and whether the trunk is sound. A **check** is
one command the gate runs: a build, a test suite or a guard over the tree. A **candidate** is a
commit range a lane (one worktree doing one piece of work) offers for landing on the **trunk**
(the `main` branch). The **drain** (`tillr-drain`) is the loop that dispatches lanes and lands
their candidates. Every check is declared in one file, and one program, `tillr-gate`, runs
them for three callers: a person running `just done`, the drain judging a candidate before
the merge, and the drain proving the trunk after it.

| Component | Lives in |
| :--- | :--- |
| Check declarations, each beside its program and tests | [`tools/gate/checks/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/) |
| Loading and validating declarations | [`tools/tillr-gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/) (`loadCheckDirectory`, `checkFile.validate`) |
| Planning and running checks, the verdict record | [`tools/tillr-gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/) (`Plan`, `RunWith`, `VerdictPayload`) |
| Remembered results | [`tools/tillr-gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/) (`treeFingerprint`, `resultStore`, `treeMemory`) |
| The stall watchdog | [`tools/tillr-gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/) (`watchCommand`, `ExitStalled`) |
| Classifying a check result | [`tools/tillr/checkresult`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/checkresult/) (`Classify`, `Aggregate`), reached through `tillr-gate classify` and [`tools/gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/) |
| The local gate | [`tools/gate/done.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/done.go) (`tools/gate/repo-gate done`), started by the `done` recipe |
| The landing gate's judge | [`tools/gate/change_gate.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/change_gate.go) (`tools/gate/repo-gate change-gate`), composed by [`tools/tillr-loop/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-loop/) |
| Affected Go test packages, and whole Go suites | [`tools/tillr-gate/goaffected`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/goaffected/) (`tillr-gate go-affected`), [`tools/tillr-gate/shards`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/shards) (`tillr-gate shards`) |
| The after-merge proof | [`tools/tillr-drain`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/) ([After-merge heavy runs](../../tillr-drain/README.md#after-merge-heavy-runs)) |
| Gate settings | [`config/tillr/gate-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/gate-policy.json), read by `ReadGatePolicy` in [`tools/tillr-drain/redcap`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/redcap/) |

**Reads with:** [gate check rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-check-rules.md) (what a check may assert, and what
a red means), [landing principles](../design/landing-principles.md) (the rulings a change
to the gate is tested against), and [the escalation ladder](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder.md)
(the fence around the gate's own code).

---

## Invariants

- **The exit is the verdict, and "could not judge" is its own answer.** A check that could
  not start, crashed or stalled judged nothing. It is never reported as a failed check, and
  it outranks a failure elsewhere in the same run.
- **The caller names the range.** A check that judges a change is handed its base and head
  commits by the caller. No check reads a stored baseline to find out what changed.
- **A pass is remembered only for inputs that can be recomputed.** The key is a fingerprint
  of what the check declares it reads. A failure is recorded and never reused.
- **A budget is a target.** No check is ended for running long. Only a check that makes no
  progress is ended, and that result is not a verdict on the candidate.
- **One function classifies every check result.** A caller decides blocking and credit from
  the classified outcome, never from a raw exit code or word.
- **A verdict covers what it ran.** A check skipped because the change does not touch what
  it reads is recorded as skipped, not as a pass.
- **Gate code never lands on deferred proof ([`OQ-GR3`](#OQ-GR3), [`D-GR50`](#D-GR50),
  [`OQ-GR6`](#OQ-GR6)).** A wrong judge is the one failure a revert does not repair, because
  every landing it judged stays judged; `gate-adapters-test` and `change-checks-test` run
  before the merge as heavy change checks whenever `tools/tillr-gate/`, `tools/gate/` or the
  pack copy of `tillr-gate` changes.

## A check is one declaration file

A check is one JSON object in a file directly under the repository's configured `[gate] checks_dir` directory in `.tillr.toml` — [`tools/gate/checks/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/) by default and in this repository ([`D-UC23`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md#88-the-check-declarations-directory-is-configured-in-tillrtoml)). Only filenames
ending in `.json` are declarations; programs and tests sit beside them. Adding a check adds
files and edits no shared list. The loader refuses an unknown field, validates every file
before anything is planned, and never emits a partial plan: a bad declaration names its file
and field and answers "could not judge".

| Field | Meaning |
| :--- | :--- |
| `id`, `label` | The stable name, and the sentence reports print. Both required; an id is declared once. |
| `command` | The argv to run, from the repository root. Required. |
| `scope` | `change` or `tree`. Required. See [change checks and tree checks](#change-checks-and-tree-checks). |
| `tier` | `fast` or `heavy`. Required. See [tiers](#tiers). |
| `budget_ms` | The time target. Required for `fast`. |
| `timeout_ms` | The time target of a `heavy` check, required there and refused on `fast`. Despite the name it stops nothing. |
| `reads` | Paths the check depends on; a directory ends in `/`, and `.` is the whole tree. Omitted or empty means the whole tree. |
| `tools` | Programs whose version output enters the fingerprint. |
| `needs` | Machine resources the check requires. See [machine needs](#machine-needs). |
| `remember` | `false` turns result memory off for the check. Default `true`. |
| `writes`, `exclusive` | Scheduling only: checks whose `writes` overlap, or an `exclusive` check, do not run at the same time as others. |

No field has a default that changes a verdict: scope, tier and the tier's cost are all
required.

### Change checks and tree checks

A **change check** (`scope: change`) judges a commit range, such as "every commit in the range
carries an allowed identity". The runner appends the base and head commits as the last two
arguments of its command. A **tree check** (`scope: tree`) judges one tree and gets no range.
A change check has no verdict on a single revision, so the faces that judge one revision
refuse it.

The `commit-identity` change check ([`tools/gate/checks/commit-identity.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/commit-identity.json))
and the standalone [`tools/tillr/cmd/git-identity`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/cmd/git-identity) (`tools/tillr/gitidentity`) enforce
this repository's own two-identity policy ([`D-GR18`](#D-GR18) and [`D-GR19`](#D-GR19)), not
a rule of the tillr programs ([refused pushes](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-refused-push.md#OQ-RP4)): both check
author and committer against one tracked list of exact name and address pairs
([`tools/gate/allowed-commit-identities.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/allowed-commit-identities.json))
and refuse repository-local or worktree Git identity overrides without changing how commits
are created.

### Tiers

The **fast tier** is the set of checks cheap enough to run on every candidate. The **heavy
tier** is the rest: whole test suites and anything else measured in minutes. Fast tree checks
and all change checks run before the merge; heavy tree checks run in the
[after-merge proof](#after-merge-proof-and-the-green-pointer). Four change checks are heavy
(`go-affected`, `workflows`, `gate-adapters-test`, and `change-checks-test`): they still run
before the merge, outside the fast budget, and the landing gate runs them only when the
change touches what they read.

## Remembered passes

A tree check's pass is remembered so an unchanged check does not run again. The key is a
**fingerprint**: a hash over the declaration's exact bytes, the planned command, the git blob
of every tracked file under the check's `reads`, the version output of each program in
`tools`, and the name and commit of every ref in `needs`.

- A remembered pass answers the check without running it. The verdict entry says so, and
  the summary counts remembered checks apart from fresh passes.
- A fail is recorded with its log and never reused: the check runs again.
- Nothing is remembered when a file under the check's `reads` differs on disk from the
  judged commit, when the checkout's `HEAD` is another tree, or when the fingerprint moved
  while the command ran.
- A change check is never remembered by this store. The `documents` check keeps its own
  per-document memory in the same store, keyed on each document's blob and everything the
  renderer reads for it.
- The store is local to a machine. It lives under the repository's git common directory,
  so every worktree of one repository shares it.

<a id="a-contradicted-check-is-disabled"></a>

### A failed test or contradicted check is disabled

Under the owner's 2026-11-28 rulings ([`OQ-TPF1`](#OQ-TPF1), [`OQ-TPF2`](#OQ-TPF2), [`OQ-TPF3`](#OQ-TPF3)),
a test that fails in the trunk proof is **disabled at once**, with no contradiction step and no
rerun (`"say any failed test on the trunk gets disbaled always withot any rerun, and sent to a generic mechanic/fixer agent"`).
The rest of the suite decides the proof, and the proved commit counts as green everywhere
(`"treat as green, yes"`), unless `[push] hold_while_disabled` is enabled in `.tillr.toml`
to hold publishing until the list is empty. The listed test itself is still reported as
`disabled`, never as `pass`, and never blocks an unrelated candidate or holds `refs/tillr/green`.

- **Tracked list, not store markers.** Disabled selectors — leaf Go test selectors
  (`go-test:<module>:<pkg>:<Parent>/<Sub>`, widening to `<Parent>` only when `<Parent>` fails
  outside subtests; [`OQ-TPF2`](#OQ-TPF2) option A) and whole check ids — live in the
  repository's tracked JSON file set by `[gate] disabled_tests` in `.tillr.toml`
  ([`tools/gate/disabled-tests.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/disabled-tests.json) here;
  `"yes, absolutely the disalbed test lives in the repo. as little as possible should 'only live in the store'"`).
  `tillr-gate shards`, `tillr-gate go-affected`, and `tillr-gate disabled-args` exclude listed
  tests, and `tillr-gate` skips listed whole checks as `disabled` unless `--prove-disabled` is passed.
- **Mechanic job and sync.** Each proof run with disabled tests or an unpinnable failure files
  one repair job (`fixer-main-<tip12>` in `tools/tillr-drain` until `SeatMechanic` is built),
  and `tillr item sync` queues one `repair-disabled-*` job for every uncovered entry at `HEAD`
  (`"this also means that a tillr sync should find disabled tests and queue them for fixing I think"`).
- **One-pass re-enabling.** A candidate that removes entries from the list passes
  `settleRepairGate` in [`tools/tillr-drain/drain/fixer_gate.go`](../../tillr-drain/drain/fixer_gate.go),
  which refuses absent or skipped tests and runs each removed selector once (`-count=1`;
  [`OQ-TPF3`](#OQ-TPF3), `"after the fix, we run it again, if it passes, that's good neough"`).
  `tillr-gate enable --check <selector>` removes an entry from a worktree's tracked list.
  The full rule is in
  [gate check rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-check-rules.md#a-check-set-aside-from-the-verdict-is-narrow-ticketed-and-counted).

### Machine needs

A `needs` entry beginning `ref:` names a local git ref, with at most one `*` wildcard. When no
such ref exists the check is `unavailable`: neither passed nor failed, listed with the
`git fetch` command that creates the ref, and not a reason for a non-zero exit. The runner
never fetches. Any other `needs` entry is a path that must exist, and a missing one is
`error`.

## Budgets and the stall watchdog

The landing gate's ten-second per-change target ([`D-GR1`](#D-GR1), amended as aspirational
by [`D-GR38`](#D-GR38)) applies to the checks every candidate runs. Every fast declaration
states a `budget_ms`. The `gate-budget` change check sums them and fails when the total
exceeds the fast-tier cap (`9,000` ms against `budget_ms: 10000` in
[`config/tillr/gate-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/gate-policy.json)), so admission is
arithmetic over declared costs and never a measurement of the machine. The cap bounds what
every candidate pays. A check planned only for some candidates, such as `go-affected` on a
tillr Go module change, is outside the sum and outside the ten-second target.

A check that runs past its target keeps its own verdict ([`D-GR15`](#D-GR15)). The overrun is
recorded (`over_budget_ms`) in the verdict, the log and the summary. Machine load therefore
cannot turn work that would have finished into a failure.

The **watchdog** is the progress observer that ends a stalled check ([`D-GR16`](#D-GR16)). It
samples each running check about once a second. A sample shows progress when the check's log
grew or its process group used CPU time. A minute of consecutive samples with neither is a
**stall**: the runner ends the process group and records `stalled` with the last output line,
the group's CPU time and the silent-sample count. A stall is exit 6, and is not pass, fail,
error or over-budget. On Linux, `tillr-gate` declares the machine's CPU stall detector
explicitly (`process-accounting` by default, or `task-clock` / `cgroup-v2` via
`--stall-detector` or `$TILLR_GATE_STALL_DETECTOR`) without probing or falling back at
runtime: when the declared detector fails or becomes unreadable, the watchdog prints
`watchdog unavailable` (or fails to start the check) and the check finishes as `error`. The
CPU sources are described in the
[`tillr-gate` README](../../tillr-gate/README.md#declaration-directories).

The drain gates a stalled candidate's same head once more, when fewer gates are in flight,
and holds the item as `gate-stalled` on a second stall.

> [!WARNING]
> Do not add a deadline that kills a working check, and do not carry a check to a later
> tier at its budget ([`D-GR14`](#D-GR14)). `--tree-overrun` accepts only `keep`, and Go test
> commands run with Go's own deadline off, for the same reason.

## Result classification

`Classify` in [`tools/tillr/checkresult`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/checkresult/) turns one raw
observation (an exit code, a result word, a cached record, a span) into one of five outcomes:
`pass`, `fail`, `unknown`, `unavailable` and `disabled`, each with a detail word
([`D-GR23`](#D-GR23)). Its rules run in order:

1. A run proving a disabled check on its own repair candidate skips rules 2 and 3.
2. An active disabled marker answers `disabled` with the marker's evidence.
3. A contradicted fingerprint that matches no resolved episode answers `disabled`.
4. Otherwise the raw result is classified by the protocol that produced it. An observation
   with no raw result is `unknown`.

`Aggregate` folds a run's classified checks into one run result and exit code. In the
runner's order a check that could not run outranks a stall, which outranks a failure. To keep
classifier migrations outcome-preserving (`"No outcome changes for any input"`,
[`D-GR28`](#D-GR28)), `Classify` holds a named protocol per raw-result source and `Aggregate`
a named order per aggregate site, so each call site passes its protocol or order name and
compares nothing locally. A cached result is classified when used, and a replayed commit
supplies the check's declaration and command, never its classification.

Go callers call the package. Python callers hand yes-or-no facts about a check's output to
`tillr-gate classify` through [`tools/tillr/checkresult`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/checkresult/) and
decide nothing from them locally. Plain `tillr-gate classify` is pure and touches no disk;
`--aggregate <order>` folds a run's observations into one aggregate object and answers a
usage error with no output on an unknown order ([`D-GR33`](#D-GR33)); with `--repo` or
`--store`, `classify` resolves declarations, computes fingerprints and may write a disabled
marker ([`D-GR41`](#D-GR41)).

Because the landing gate runs the `tillr-gate` installed from `refs/tillr/green`, any new
face or flag of `tillr-gate` lands with its tests and no caller first, and callers move onto
it only after `refs/tillr/green` holds a proved commit containing it ([`D-GR32`](#D-GR32),
[`D-GR33`](#D-GR33); [landing principle 15](../design/landing-principles.md#15-land-the-smallest-functional-change)).
When an adapter moves onto `tillr-gate classify`, test assertions stay unchanged and any
stand-in executable a test writes for `tillr-gate` forwards `classify` unchanged to the next
`tillr-gate` on `PATH` and never classifies by itself ([`D-GR34`](#D-GR34)).

## The local gate: `just done`

`just done` judges the committed tree with every declared check, using a `tillr-gate` built
from the checkout. It refuses to judge a dirty working tree, writes no verdict record and
moves no ref. Two passes run in order:

1. Every change check and every fast tree check, over `BASE..HEAD`.
2. Every heavy tree check, on `HEAD`. A check whose fingerprint already passed is remembered
   and not run. This pass is skipped when the first could not judge.

`BASE` is `--since` when given; otherwise the green pointer when `HEAD` descends from it;
otherwise the upstream branch when `HEAD` descends from it; otherwise `HEAD`'s first parent.
`--fast` runs the first pass only. `--only <id>` runs exactly one heavy check.

## The landing gate

The drain judges each candidate before it merges, in the lane's worktree. Lanes run
independently, landings must outpace them at ten lanes and again at twenty, and nothing a
landing waits for may be shared between lanes except the squash itself ([`D-GR2`](#D-GR2),
[landing principle 3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once),
pinned at ten and twenty lanes by `TestTenLanesLandWithoutWaitingOnEachOther` and
`TestTwentyLanesLandWithoutWaitingOnEachOther` in
[`tools/tillr-drain/drain/scale_test.go`](../../tillr-drain/drain/scale_test.go)):

```mermaid
flowchart LR
    D[drain] --> L["tillr-loop gate"]
    L --> C["tillr-gate change"]
    C --> P["tillr-gate plan"]
    P --> R["tillr-gate run --gate"]
    R --> G["repo-gate change-gate"]
    G --> K["tillr-gate checks --fast-tree --scope-to-change"]
```

`tillr-gate change` derives the change record from the candidate, `plan` binds it to the
digest of the candidate's own declaration directory, and `run --gate` runs one named judge
and writes the `gate.verdict` record. The lander accepts a verdict only when it binds the
candidate's base commit and head tree. The judge,
[`change_gate.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/change_gate.go) (`tools/gate/repo-gate change-gate`), refuses unless the named head is checked
out, then runs every change check and fast tree check through the `checks` face.

With `--scope-to-change`, a check whose declared `reads` are disjoint from the changed paths
is recorded as `skipped: no changed path is read`. A check with no declared `reads` always
runs and is not remembered in that run. The drain runs the gate in a detached child session
that survives an in-place restart of the loop or an orderly `StopFault` loop exit
([`D-GR43`](#D-GR43), [`D-RT12`](tillr-restart.md#D-RT12)) and never blocks a sibling
lane's gate.

On the ordinary pre-merge path, each gate run writes a durable record in `gate.timing.jsonl`
in the run's directory ([`D-GR30`](#D-GR30)): total wall time, each check's elapsed time and
whether it ran, was reused or was not run, and for `go-affected` its selection time, slot
wait and per-package selection reason, elapsed time and whether Go answered from its cache.
The after-merge proof, relands, automatic-revert candidates, named replays and heavy-failure
counts are outside that record's scope.

### Installed `tillr-gate` judge, recovery, and acquittal

`tillr-gate` is installed only from the proved commit (`refs/tillr/green`, [`D-GR5`](#D-GR5)),
never from an unproved tip. Three paths govern how the drain runs it ([`OQ-GR4`](#OQ-GR4),
[`D-GR45`](#D-GR45)):

1. **Healthy green-installed outer judge.** Whenever the installed `tillr-gate` on `PATH` is
   healthy, it remains the outer judge that runs the landing gate (`tillr-loop gate`) and
   writes and binds `gate.verdict`.
2. **Verified candidate-build recovery path.** When the installed `tillr-gate` stalls
   (`GateStalled`), errors (`GateErrored`), or disagrees with its wrapper (`GateNoVerdict`)
   on a candidate whose fence permits `tillr-gate`'s source (`tools/tillr-gate/` or its pack
   mirror, or an unrestricted fence), `attemptGateRecovery` in
   [`tools/tillr-drain/drain/gate_recovery.go`](../../tillr-drain/drain/gate_recovery.go)
   recovers without an operator, with no time limit and no retry count:
   - `runDirectGateChecks` runs every `fast` declaration (`scope: change`, or `scope: tree`
     with `tier: fast` whose `reads` match the candidate's changed paths) and the landing
     checks directly without `tillr-gate`.
   - Only if every direct check passes with exit 0, the drain builds the candidate's own
     `tillr-gate` from `tools/tillr-gate` into a run-local scratch directory and runs the
     full landing gate (`GateWithBinary` via `--tillr-gate` and `PATH`) under that candidate
     build so the candidate build binds `gate.verdict`.
   - Only when both the direct checks and the full candidate-build gate pass does the drain
     accept the verdict, and it records a `drain.gate-recovery` disclosure event carrying both
     SHA-256 binary digests (`installed_digest` and `candidate_digest`), `item_id`, `run_id`,
     `lane_id`, `head_sha`, and `trigger`.
3. **Non-gate acquittal and digest-advance clearing.** On a second stall (`GateStalled` after
   the re-gate) or a repeatable error (`GateErrored` after a prior `gate-no-verdict` hold on
   the same run) on any item (excluding the defect item itself) where `runDirectGateChecks`
   proves the installed binary at fault (all fast declarations and landing checks pass
   directly), `acquitInstalledGateFault` acquits the item behind one deduplicated defect item
   fenced to `tools/tillr-gate/` and its pack mirror (`fileGateBinaryDefectItem`) instead of
   holding it as `gate-stalled` or `gate-harness-error`. When the installed binary's SHA-256
   digest (`InstalledGateDigest`) advances, `releaseAdvancedGateDigestFaults` clears active
   `gate-stalled` and `gate-harness-error` holds whose recorded installed-binary digest
   differs from the current installed binary.

### Affected Go tests before the merge

`go-affected` ([`tools/gate/checks/go-affected.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-affected.json),
`tools/tillr-gate/goaffected` (formerly `tools/gate/go_affected.py`)) is the change check that runs
Go tests before a landing ([`D-GR38`](#D-GR38), [`D-GR39`](#D-GR39), amended on 2026-11-25 by
[`D-GR53`](#D-GR53), [`D-GR54`](#D-GR54) and [`D-GR56`](#D-GR56)). Across all ten tillr Go
modules (`tools/tillr` and each `tools/tillr-*` directory holding a `go.mod`, excluding the
pack mirrors), it selects four sets:

- the changed Go packages;
- every test package whose imports reach a changed package (the Go import graph reversed
  across the modules);
- the test packages that [`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json)
  ties to a sibling program they build or run (`builds`) or to a non-Go file they read
  (`reads`);
- for a change in a module that the graph cannot place, every test package of that module and
  of the modules that `replace` it (the whole-module floor).

Where a package entry in [`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json)
carries `read_tests` ([`D-GR44`](#D-GR44)) or `build_tests` ([`D-GR51`](#D-GR51)), only the
union of those named tests runs when read or build rules covered by those maps alone selected
the package (`decodeScopedTestsMap` in
[`tools/tillr-gate/goaffected/discovery.go`](../../tillr-gate/goaffected/discovery.go),
validated by [`tools/gate/go_edges.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go_edges.go)); any wider reason
widens selection to the whole package. Under narrowed Linux Landlock (the kernel's unprivileged
filesystem-access sandbox, enabled via `--landlock`) runs, `buildInvocationLandlockPolicy` in
[`tools/tillr-gate/goaffected/runner.go`](../../tillr-gate/goaffected/runner.go) and
`ResolveLandlockEdgePaths` in
[`tools/tillr-gate/shards/edges.go`](../../tillr-gate/shards/edges.go) filter declared
`reads` through `read_tests` whenever a package runs with a narrowed active test set, omitting
any `read_tests`-scoped path whose listed tests do not intersect the shard's active tests. In
particular, `github.com/mschulkind-oss/tillr-gate/goaffected` lists
`TestSelectAffectedPackagesContractConsumers`
([`tools/tillr-gate/goaffected/selection_test.go`](../../tillr-gate/goaffected/selection_test.go))
under `read_tests` for all five consumer modules whose `contract/expects` files
`readExpectedProviders`
([`tools/tillr-gate/goaffected/select.go`](../../tillr-gate/goaffected/select.go))
inspects (`tools/tillr-drain/`, `tools/tillr-item/`, `tools/tillr-loop/`, `tools/tillr-roll/`,
and `tools/tillr-view/`), preserving per-test `read_tests` scoping and locked by a
policy-resolution regression subtest in `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards`
([`tools/tillr-gate/shards/landlock_edges_test.go`](../../tillr-gate/shards/landlock_edges_test.go))
([`D-LCCE1`](#D-LCCE1)–[`D-LCCE3`](#D-LCCE3)).

**Proving `tillr-drain/drain` after the merge ([`D-GR53`](#D-GR53), [`D-GR54`](#D-GR54),
[`D-GR56`](#D-GR56)).** Recorded `go-affected` timings from 2026-11-25 showed
`github.com/mschulkind-oss/tillr-drain/drain` accounting for `83.0%`–`99.99%` of total package
shard time across every gate run over twenty minutes: its `~2,000` subprocess-heavy integration
tests sum roughly `4,800 s` of test-wall time across shards (`3,674.67 s` recorded in
[`tools/go-test-durations.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/go-test-durations.json)), so no priority,
shard-count or single-test tuning meets the `90 s` median slow-gate alert threshold in
[`config/tillr/watch/fast-gate-slow.toml`](../../tillr-watch/rules/fast-gate-slow.toml) while
they run before the merge. On 2026-11-25 the owner first ruled `"sounds like a good idea. do it"`
([`D-GR53`](#D-GR53), amending [`D-GR38`](#D-GR38) and [`D-GR39`](#D-GR39)) in answer to
moving the `tillr-drain` integration tests out of pre-merge `go-affected` and proving them
after the merge, while keeping [`OQ-GR3`](#OQ-GR3), [`D-GR50`](#D-GR50) and [`I3`](#I3) in
force (`tools/tillr-gate` and `tools/gate` suites stay before the merge).

After [`D-GR54`](#D-GR54) (built in `5e728e5a`) initially put whole-package deferral of
`github.com/mschulkind-oss/tillr-drain/drain` on the trunk as an interim designer decision and
[the fast-gate `tillr-drain` options reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/fast-gate-tillr-drain-options.md)
compared all four options, the owner ruled on 2026-11-25
([`OQ-DFG1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/fast-gate-tillr-drain-options.md#OQ-DFG1), [`D-GR56`](#D-GR56)):
`"ro DFG1, let's stick wiht C. you think it's a good idea and it's not hurting. we'll collect more info and make another deciison in the future."`
Proving the whole `github.com/mschulkind-oss/tillr-drain/drain` package after the merge
(Option C) is therefore **the owner's standing choice and no longer an interim change**, and
**the owner will decide again once more data is collected** (with no choice recorded on the
slow-gate alert threshold beyond what Option C states, where `fast-gate-median-slow` remains at
`90 s` / `90000 ms`). The implementation mechanics from `D-GR54` (engineering detail the owner
may still revise) are:

- **Why `go-affected` selection is amended rather than splitting `drain` (`D-GR54`).** Across
  the tillr Go modules (`39` Go test packages, `3,894` top-level `Test*` functions excluding
  `TestEdgeInputs`), `38` packages (`1,809` tests — including all `14` other Go test packages
  in `tools/tillr-drain` summing `126` tests across root `tools/tillr-drain` and leaf
  subpackages, plus `24` packages across `tools/tillr`, `tools/tillr-gate` and sibling modules)
  sit outside `github.com/mschulkind-oss/tillr-drain/drain`. Inside
  [`tools/tillr-drain/drain`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/) (`574` `*_test.go` files, `2,090`
  `Test*` functions), `535` files (`2,041` tests, `3,674.67 s` — `97.7%` of its tests and
  `99.95%` of its recorded duration) are subprocess, Git, SQLite or server integration tests
  and only `32` files (`49` tests, `1.83 s`) are pure in-memory unit tests; `436` of those
  `535` integration files (`1,687` tests, `2,901.94 s`, including four of the five slowest
  cases) are white-box `package drain` tests referencing `942` distinct unexported declarations
  of `package drain` across `457` files. Splitting `drain` into a separate integration-test
  package would have to export hundreds of `drain` internals, move `535` files, rewrite
  [`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json) and
  [`tools/go-test-durations.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/go-test-durations.json), and *still* exclude the
  new package in `go-affected` (because `select_affected_packages` selects any test package in
  `tools/tillr-drain` via reverse test imports, declared edges or the module floor) to retain
  only `49` unit tests (`1.83 s`, `1,858` vs. `1,809` pre-merge Go tests). Amending
  `go-affected` selection keeps `97.4%` of non-integration Go tests (`1,809` of `1,858` across
  `38` of `39` test packages) before the merge, keeps pre-merge compilation of all `574`
  `tools/tillr-drain/drain/*_test.go` files in fast check `go-build` (`go test -exec true ./...`
  in `tools/gate/checks/go-build.py`), touches zero
  files under `tools/tillr-drain/drain/`, and must be stated in the build commit body.
- **Where that compilation runs now.** `go-build` is a `scope: "change"` check
  ([`tools/gate/checks/go-build.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-build.json)): it compiles,
  test files included, the packages `base..head` changes and every package that transitively
  imports one, across modules joined by a local `replace`, so a change to `tillr-drain/drain`
  or to any package it imports still compiles `drain` and its `*_test.go` files before the
  merge. A `go.mod`, `go.sum`, `go.work` or `go.work.sum` change, or a change no package
  places, widens to the whole module. Whole-tree compilation stays enforced by
  [`go-build-tree`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-build-tree.json), a `scope: "tree"` heavy check
  that runs after the merge ([`D-CS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-change-scoped-checks.md#D-CS2)).
- **Measured CPU reduction of change-scoped `go-build` and `go-vet` (2026-12-04).** User plus
  system CPU seconds measured via `os.wait4` (`ru_utime + ru_stime`) on a 32-core Linux host
  (Go `1.27.3`) with shared `GOCACHE` (`~/.cache/go-build`, warm) against a representative
  single-package `tools/tillr-drain` change editing `tools/tillr-drain/drain/workflow_order.go`,
  `tools/tillr-drain/drain/design_answer_test.go`, and their pack mirror under
  `tools/tillr/tillr-drain/drain/` (`HEAD~1..HEAD` of the measured checkout, which scopes to
  `tools/tillr-drain` (2 packages) and `tools/tillr-cli` (whole module)). The change-scoped
  commands were `tools/gate/repo-gate go-build HEAD~1 HEAD` and
  `tools/gate/repo-gate go-vet HEAD~1 HEAD`. Because `tools/gate/repo-gate go-build-tree`
  returns `remembered pass` for already-judged modules, the whole-tree baselines ran directly
  in each of the 14 `tools/*/go.mod` modules:
  `go test -ldflags=-s -w -exec true -vet=off ./...` followed by
  `go build -ldflags=-s -w -o <tmpdir> ./...` for `go-build`, and `go vet ./...` for `go-vet`.

  | Check | Whole-tree baseline (14 modules) | Change-scoped (`HEAD~1 HEAD`) | CPU reduction |
  | --- | --- | --- | --- |
  | `go-build` | 75.45 s (62.18 user + 13.28 sys) | 4.98 s (3.61 user + 1.38 sys) | 70.47 s (93.4%) |
  | `go-vet` | 6.50 s (4.64 user + 1.86 sys) | 4.82 s (3.46 user + 1.36 sys) | 1.68 s (25.9%) |
  | Combined | 81.96 s | 9.81 s | 72.15 s (88.0%) |

  With shared `GOCACHE` warm, scoping removes the `go test -exec true` and `go build`
  invocations across the 12 unchanged modules (cutting `go-build` by 93.4%), while `go vet`
  already benefits from cached vet facts on unchanged packages and drops an additional 25.9%
  from skipping unchanged modules. Combined `go-build` + `go-vet` CPU time drops to 9.81 s,
  eliminating the ~190 s pre-gate CPU floor.
- **`DeferredProofPackages` in `go-affected`
  ([`tools/tillr-gate/goaffected/select.go`](../../tillr-gate/goaffected/select.go)).**
  `DeferredProofPackages` defaults `dropPackages` to
  `github.com/mschulkind-oss/tillr-drain/drain`. Non-test edits under `tools/tillr-drain/drain/` still
  add `"github.com/mschulkind-oss/tillr-drain/drain"` to `changed_pkgs` in Step 1 so reverse
  test-import consumers (root `github.com/mschulkind-oss/tillr-drain`,
  `github.com/mschulkind-oss/tillr-store`, `github.com/mschulkind-oss/tillr-watch`,
  `github.com/mschulkind-oss/tillr-view`) and `builds`/`reads` edges (including narrowed
  `github.com/mschulkind-oss/tillr/definition` and `github.com/mschulkind-oss/tillr/store`)
  still run before the merge, while `drop_packages` is excluded from `all_reads` (skipping
  `load_tillr_graph` when a diff touches only paths read exclusively by `tillr-drain/drain`)
  and omitted from `selected` across all four selection reasons (`changed`, `import`, `edge`
  and `floor`).
- **Edge retention and after-merge `reads` ([`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json),
  [`tools/gate/checks/go-test-tillr-drain.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-test-tillr-drain.json)).**
  Keep `github.com/mschulkind-oss/tillr-drain/drain` in
  [`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json) so `--cache` in
  [`tools/tillr-gate/shards`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/shards) (`tillr-gate shards`) continues passing
  `TILLR_GATE_EDGE_INPUTS` digests for `drain`'s built sibling binaries and read files during
  the after-merge `go-test-tillr-drain` run. Expand `reads` in
  [`tools/gate/checks/go-test-tillr-drain.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-test-tillr-drain.json)
  to cover every `builds` module directory (plus transitive `replace` dependencies required by
  `missing_go_reads` in `tools/gate/checks/tree_checks_test.py`)
  and every `reads` rule declared for `DEFERRED_PROOF_PACKAGES` in
  [`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json), preventing
  `tillr-gate checks --heavy-tree` from reusing a stale remembered pass when a sibling binary
  or read config/pack file changes.
- **Selection and declaration tests (`tests/go-affected.test.py`).**
  Update `test_selection_rules`, `test_drain_subpackage_isolation` and
  `test_heavy_failures_replay` so default `select_affected_packages` asserts
  `"github.com/mschulkind-oss/tillr-drain/drain"` is absent from `selected` on direct, import,
  edge and `go.mod`-floor changes while non-deferred reverse importers and edge readers still
  select (passing `drop_packages=set()` or non-deferred packages where cases unit-test
  `read_tests`/`build_tests` narrowing algebra), and extend
  `test_check_declarations_cover_selection_inputs` to assert
  [`tools/gate/checks/go-test-tillr-drain.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-test-tillr-drain.json)'s
  `reads` covers every `builds` module directory and `reads` rule of `DEFERRED_PROOF_PACKAGES`
  in [`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json). Keep the
  `go-affected` selector, [`tools/gate/checks/go-test-tillr-drain.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-test-tillr-drain.json)
  and `tests/go-affected.test.py` in one writable fence so
  selection and declaration assertions update together. Process priorities and how the
  after-merge proof searches a range for a red landing are out of scope.

`go-affected` runs `go test` on the selected packages with Go's result cache on: no selected
package is ever run with `-count=1`, and `-count=1` is never used as a fallback
([`D-GR40`](#D-GR40)). To prevent stale cached passes on non-Go or built-program inputs, each
package with an entry in [`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json)
receives a digest of its declared inputs (scoped to the active subset's inputs when narrowed)
in `TILLR_GATE_EDGE_INPUTS`, which the package's tests read once so Go's test cache reruns
the package when an edge input changes and answers from cache when it does not.

**Failure triage and `SIGQUIT`-blocked test cases ([`D-GR52`](#D-GR52)).** This subsection
records a designer's decision made from an operator request; it is not an owner ruling, and
the owner may overturn it. When the test binary stall guard
([`tools/tillr-gate/goaffected/guard_linux.go`](../../tillr-gate/goaffected/guard_linux.go))
or an operator ends an idle `.test` binary with `SIGQUIT`, Go writes `SIGQUIT: quit` and all
goroutine stacks without emitting a test-level `"Action": "fail"` event or `--- FAIL:` line.
[`tools/tillr-gate/goaffected/runner.go`](../../tillr-gate/goaffected/runner.go) extracts
and reports those blocked cases so `readTriageBlock` in
[`tools/tillr-drain/internal/runhistory/refusal_cases.go`](../../tillr-drain/internal/runhistory/refusal_cases.go)
populates `drain.refusal`:

1. **`SIGQUIT` case extraction.** `ExtractSigquitCases` scans a test binary's output for
   `SIGQUIT: quit` and emits one failing case per unique top-level test function frame
   `<package>.Test<Name>(` (excluding `TestMain`, closures, and `created by` lines), with
   `SigquitAssertion` (`"blocked: the test binary was ended by SIGQUIT while this test was running"`)
   and the trimmed stack line immediately below the frame as `where`.
2. **Ordering and bounded triage block.** On a failing run, `SIGQUIT` cases are placed first
   in both `FailedTests` and the deduplicated failing-case list, ahead of ordinary `--- FAIL:`
   cases. Immediately before `go-affected: failing packages and tests:`, `FormatTriageBlock`
   prints a bounded `fork-check: triage -- 1 failed check(s), diagnosed from this run's own output and never re-run:`
   block capped at `10` cases so `readTriageBlock` keeps blocked tests in `drain.refusal`.

**Gate code never lands on deferred proof ([`OQ-GR3`](#OQ-GR3), [`D-GR50`](#D-GR50), and
[`I3`](#I3)).** Under either `landing_strategy` (`before-merge` or `after-merge`), a change
to the gate's own code (`tools/tillr-gate/` and `tools/gate/`, fenced as its own item by
[the escalation ladder](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder.md)) lands only after the gate's tests
pass before the merge, outside the ten-second fast budget, because **a wrong judge is the one
failure a revert does not repair: every landing it judged stays judged**. The drain records
the gate and landing time of such a change apart from ordinary candidates
(`runnerProofPaths` in
[`tools/tillr-drain/drain/runner_timing.go`](../../tillr-drain/internal/drainmodel/runner_timing.go)).

[`D-GR50`](#D-GR50) (designer's decision from an operator request, 2026-11-23; part 3
confirmed by the owner on 2026-11-25 in [`OQ-GR6`](#OQ-GR6), while the remaining designer
details may still be overturned by the owner) narrowed how that pre-merge proof runs: it moved
the whole-module `tools/tillr`
suite (`go-test-tillr`) to after the merge, brought `tools/tillr` and `tools/tillr-gate` into
`go-affected` so affected Go packages of all ten tillr Go modules run before the merge with
the cache on, split the gate runner's own check by tier so that before the merge it watches
`tools/tillr-gate/`, `tools/gate/` and the pack mirror of `tillr-gate` and runs the two
Python runner suites (never deferred) while after the merge `go-test-tillr-gate` and the
heavy tier run the whole `tools/tillr-gate` Go suite and both Python suites, and kept missing
`go` on the machine as a hard landing block on `tools/tillr-gate/` and `tools/tillr/` changes
rather than deferring those tests. `D-GR50` explicitly rejected moving the runner's Python
suites out of the pre-merge gate to after the merge (because dropping them before the merge
lets a broken adapter land unjudged, violating [`OQ-GR3`](#OQ-GR3)) and explicitly rejected
letting a `tools/tillr-gate/` Go edit land when `go` is missing because a pre-merge runner
check is Python-only.

**Gate adapter and change-check suites before the merge ([`OQ-GR6`](#OQ-GR6)).** Missing
`go` blocks any landing touching `tools/tillr-gate/` or `tools/tillr/` (`go-build` declares
`"go"` in `tools` and `go-affected` invokes `go`), and `go-affected` runs affected Go
packages before the merge. Under [`OQ-GR6`](#OQ-GR6) (Option A, ruled by the owner on
2026-11-25 — `"GR4. B. GR5. A. your choice if ti changes. not high stakes. GR6. A. GR7. B"` —
and built),
[`tools/gate/checks/gate-adapters-test.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/gate-adapters-test.json)
and [`tools/gate/checks/change-checks-test.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/change-checks-test.json)
are declared as `scope: "change", tier: "heavy"` with `remember: false`, watching
`tools/gate/`, `tools/tillr-gate/`, the pack copy of `tillr-gate`
(`yolo-packs/tillr/files/local/share/tillr/tillr-gate/` and
`yolo-packs/tillr/programs/tillr-gate/`), and their required in-repo Go `replace`
dependencies (`tools/tillr/` and `yolo-packs/tillr/files/local/share/tillr/tillr/`). Before
the merge, `repo-gate change-gate` invokes `tillr-gate checks --fast-tree --scope-to-change`,
which selects both suites outside the 9,000 ms fast-tier budget whenever those paths change
(refusing a broken gate adapter before the merge) and skips them (`skipped: no changed path
is read`) for changes elsewhere.

### Measured `go-affected` timings (2026-11-25)

Measured on 2026-11-25 against the recorded runs under `.tillr/loop/` (101 `gate.timing.jsonl`
records, 52 over 20 minutes / 1,200,000 ms; `go-affected` ran in 68 of them, 63 starting before
the 07:43 ET priority change at `2026-11-25T12:43:20Z` in `.tillr/loop/backend-policy-changes.jsonl`
and 5 starting after). No program behavior changes in this measurement.

**Per-package and slowest-test breakdown across four >20-minute gates (2026-11-25).** Package
totals sum all shards (`go-affected: pass|fail <pkg> (<sec>s)`), and test times list the
slowest top-level tests (`<TestName>` without `/`), extracted with:

```sh
python3 - <<'EOF'
import glob, json, os, re
pkg_re = re.compile(r'^go-affected: (?:pass|fail) (\S+) \((\d+\.\d+)s\)$')
test_re = re.compile(r'^go-affected: (?:pass|fail) (\S+) (\S+) \((\d+\.\d+)s\)$')
for run in [
    "run-item-request-6dec440553-a4-n1",
    "run-item-request-da2e75c68f-a1-n1",
    "run-item-request-1e21846750-a1-n3",
    "run-item-request-5cd5946151-a2-n1",
]:
    t = json.loads(open(f".tillr/loop/{run}/gate.timing.jsonl").readline())
    log = glob.glob(f".tillr/loop/{run}/change-logs/*go-affected.log")[0]
    pkgs, tests = {}, []
    for line in open(log):
        line = line.strip()
        if m := pkg_re.match(line):
            pkgs[m.group(1)] = pkgs.get(m.group(1), 0.0) + float(m.group(2))
        elif m := test_re.match(line):
            if "/" not in m.group(2):
                tests.append((float(m.group(3)), m.group(1), m.group(2)))
    print(run, t["wall_ms"], t["checks"]["go-affected"]["wall_ms"], sorted(pkgs.items(), key=lambda x: -x[1]))
    print("  top5:", sorted(tests, reverse=True)[:5])
EOF
```

| Recorded gate (`run_id`) | Gate wall (ms) | `go-affected` wall (ms) | Package shard-time breakdown | Slowest top-level tests |
| :--- | :--- | :--- | :--- | :--- |
| `run-item-request-6dec440553-a4-n1` (8 pkgs, 2,286 tests; started 07:15:09 ET) | 1,869,571 (31.16 min) | 1,868,665 (31.14 min) | `tillr-drain/drain`: 21,153.68 s (16 shards, max 1,685.49 s); `tillr-watch`: 672.62 s (6 shards); `tillr-view`: 651.82 s (1); `tillr-store`: 236.69 s (1); `tillr-item`: 23.42 s (1); `tillr-drain`: 23.28 s (1); `tillr/definition`: 11.87 s (1); `tillr/store`: 3.57 s (1). Sum: 22,776.95 s. | `TestSiblingFastGateLandsWhileLaneOneGateBlocksAndRestartIsPending` (311.99 s; `concurrent_blocked_gate` 304.74 s), `TestRestartThroughTheShippedLauncherMovesOntoChangedSourceAndAnswersAlreadyCurrent` (233.74 s), `TestForkBuildCommandContracts` (217.55 s), `TestGateRefusalUsesExactTrunkProof` (176.05 s), `TestWorkflowEvaluatorJudgeClassesValidation` (155.59 s). |
| `run-item-request-da2e75c68f-a1-n1` (3 pkgs, 2,085 tests; started ~06:34 ET) | 1,782,822 (29.71 min) | 1,777,113 (29.62 min) | `tillr-drain/drain`: 24,208.50 s (16 shards, max 1,741.77 s); `tillr/definition`: 2.05 s (1); `tillr/store`: 1.23 s (1). Sum: 24,211.78 s. | `TestSiblingFastGateLandsWhileLaneOneGateBlocksAndRestartIsPending` (314.36 s), `TestTheComposedPipelineRunsEndToEndOnAFixture` (229.89 s), `TestRestartThroughTheShippedLauncherMovesOntoChangedSourceAndAnswersAlreadyCurrent` (229.42 s), `TestAcquittedTreeItemReturnsOnlyAfterItsFixerLands` (212.39 s), `TestVerifyMissingVerdictReturnsToVerify` (182.48 s). |
| `run-item-request-1e21846750-a1-n3` (8 pkgs, 2,891 tests; started ~06:27 ET) | 2,299,493 (38.32 min) | 2,297,014 (38.28 min) | `tillr-drain/drain`: 22,746.93 s (16 shards, max 1,599.12 s); `tillr-view`: 3,434.67 s (6 shards, max 815.07 s); `tillr-watch`: 495.76 s (6); `tillr-run/run`: 396.56 s (6); `tillr-gate`: 269.53 s (6); `tillr-drain/keep`: 46.78 s (1); `tillr/definition`: 3.31 s (1); `tillr/store`: 0.95 s (1). Sum: 27,394.49 s. | `TestSiblingFastGateLandsWhileLaneOneGateBlocksAndRestartIsPending` (321.85 s), `TestCommandWorkflowOutcomesAndPreservation` (162.79 s), `TestForkBuildCommandContracts` (152.12 s), `TestAcquittedTreeItemReturnsOnlyAfterItsFixerLands` (150.15 s), `TestTheComposedPipelineRunsEndToEndOnAFixture` (148.10 s). |
| `run-item-request-5cd5946151-a2-n1` (9 pkgs, 2,396 tests; started 07:27:28 ET) | 1,651,843 (27.53 min) | 1,650,581 (27.51 min) | `tillr-drain/drain`: 20,678.80 s (16 shards, max 1,380.80 s); `tillr-view`: 393.30 s (2); `tillr-run/run`: 209.46 s (6); `tillr-run`: 202.34 s (1); `tillr-store`: 103.17 s (1); `tillr-drain`: 32.70 s (1); `tillr-run/claude`: 20.22 s (1); `tillr/definition`: 1.36 s (1); `tillr/store`: 0.69 s (1). Sum: 21,642.04 s. | `TestSiblingFastGateLandsWhileLaneOneGateBlocksAndRestartIsPending` (330.55 s), `TestJudgeFailingDispositions` (278.41 s), `TestCommandWorkflowOutcomesAndPreservation` (241.92 s), `TestCommentRefusedAndAnswerOnly` (195.37 s), `TestObstacleCallRoutesEqualToFooterAndDeliversReplies` (183.26 s). |

In every >20-minute gate, `tillr-drain/drain` accounted for **83.0%–99.99%** of total package shard
time and ran across 16 concurrent shards (`ThreadPoolExecutor(max_workers=min(16, len(invocations)))`
in `tools/gate/go_affected.py`), with `slot_wait 0ms` reported in every log.

**Are gates after 07:43 ET faster?** Yes, for gates that *started* after the 07:43 ET priority
change (`gate` nice 5, `proof` nice 10, `worker` nice 15), checked by reading `started_at_ms` from
`change-logs/gate.checks.jsonl` and `wall_ms` from `gate.timing.jsonl`:

- Before 07:43 ET, the median across 63 `go-affected` gates was **1,606,590 ms** (26.78 min).
  Gates that started before 07:43 ET and finished after (`6dec440553-a4-n1`, `5cd5946151-a2-n1`,
  `9664864271-a2-n1-cfix-cfix`) still took 24.11–31.16 min.
- Among gates that started after 07:43 ET, `run-item-request-5ef3520666-a2` (same 8 packages as
  pre-07:43 `5ef3520666-a1`) dropped from **1,782,531 ms** (29.71 min) to **1,031,027 ms**
  (17.18 min), and `run-item-request-f781208475-a1-n1` (same 3 packages as pre-07:43
  `da2e75c68f-a1-n1`) dropped from **1,782,822 ms** (29.71 min) to **645,131 ms** (10.75 min;
  `tillr-drain/drain` shard sum dropped 4.30x from 24,208.50 s to 5,626.00 s).

**Waiting for processors vs. waiting on a clock.** Most of the 30-minute wall time went to
**waiting for processors** under multi-gate/proof/worker contention, while a smaller set of
**clock-waiting tests** imposes a ~302 s floor that does not shrink with more CPU:

- Comparing the 2,069 common top-level tests between pre-07:43 `da2e75c68f-a1-n1` (23,680.37 s
  total) and post-07:43 `f781208475-a1-n1` (5,468.07 s total), **18,212.30 s (76.9%)** vanished
  when processor contention dropped. CPU-bound integration tests sped up **5.2x–8.0x**
  (`TestRollingWithoutAVerdictStillDispatches` 82.24 s to 10.34 s;
  `TestTwentyLanesLandWithoutWaitingOnEachOther` 146.83 s to 24.61 s; `TestForkBuildCommandContracts`
  133.04 s to 24.22 s; `TestRestartThroughTheShippedLauncherMovesOntoChangedSourceAndAnswersAlreadyCurrent`
  229.42 s to 64.07 s, matching its standalone measurement via
  `cd tools/tillr-drain && time go test ./drain -run '^TestRestartThroughTheShippedLauncherMovesOntoChangedSourceAndAnswersAlreadyCurrent$' -count=1`
  at **67.59 s** wall / 57.18 s user + 9.19 s sys).
- Clock-waiting tests stayed at **0.99x–1.20x** across contention levels and standalone runs:
  - `cd tools/tillr-drain && time go test ./drain -run '^TestSiblingFastGateLandsWhileLaneOneGateBlocksAndRestartIsPending/concurrent_blocked_gate$' -count=1`:
    **302.43 s** wall vs. 50.72 s user + 3.40 s sys (304.74 s in `6dec440553-a4-n1`, 304.06 s in
    `f781208475-a1-n1`), dominated by a 300 s `hangGuard` (`5 * time.Minute`) wait.
  - `cd tools/tillr-drain && time go test ./drain -run '^TestWaitingDoesNotRepeatUnknownRollingChecksOnIdlePolls$' -count=1`:
    **112.09 s** wall vs. 3.32 s user + 1.14 s sys (109.19 s in `5ef3520666-a1`, 107.90 s in
    `f781208475-a1-n1`), waiting on real-clock idle-poll intervals across seven `l.pass` calls.
  - `TestAnOutOfRotationLaneIsQuietUntilItChangesOrTheSlowIntervalPasses`: 101.65 s in
    `da2e75c68f-a1-n1` vs. 92.79 s in `f781208475-a1-n1` (1.10x).

**Why no small tuning change brings the median under 90 seconds, and the smallest change that
would.** No priority, shard-count, or single-test fix can bring the median under the alert's 90 s
(`config/tillr/watch/fast-gate-slow.toml`) while every `tools/tillr-drain` candidate runs the
~2,093-test `tillr-drain/drain` package before the merge:

1. Even with zero processor contention, `TestSiblingFastGateLandsWhileLaneOneGateBlocksAndRestartIsPending`
   (302.43 s) and `TestWaitingDoesNotRepeatUnknownRollingChecksOnIdlePolls` (112.09 s) each exceed
   90 s on a single shard.
2. Even if every clock-waiting test used fake clocks, the remaining ~2,080 tests in
   `tillr-drain/drain` sum to ~4,800 s of test-wall time (~150 s minimum across 32 cores for a
   single gate in isolation, and longer whenever multiple gates run concurrently).

The smallest change that would bring the median under 90 s is to stop running `tillr-drain/drain`'s
~2,000 subprocess-heavy integration tests in pre-merge `go-affected` — either by moving those
integration tests into a separate package proven in the after-merge heavy tier (leaving fast unit
tests in `drain`) or by amending [`D-GR38`](#D-GR38) and [`D-GR39`](#D-GR39) to prove
`tillr-drain/drain` after the merge. Follow-up changes are separate requests:

- **Request 1:** Replace the 300 s `hangGuard` wait in
  `TestSiblingFastGateLandsWhileLaneOneGateBlocksAndRestartIsPending/concurrent_blocked_gate` and
  the real-clock idle-poll waits in `TestWaitingDoesNotRepeatUnknownRollingChecksOnIdlePolls` and
  `TestAnOutOfRotationLaneIsQuietUntilItChangesOrTheSlowIntervalPasses` with explicit synchronization
  and fake clocks.
- **Request 2:** Split `tillr-drain/drain`'s fast unit tests from its ~2,000 subprocess integration
  tests (or move `tillr-drain/drain` out of pre-merge `go-affected` into the after-merge proof) if
  the 90 s median target in `config/tillr/watch/fast-gate-slow.toml` is to hold.

## After-merge proof and the green pointer

`landing_strategy` in [`config/tillr/gate-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/gate-policy.json)
(`ReadGatePolicy` in [`tools/tillr/redcap/policy.go`](../../tillr/redcap/policy.go))
is a per-repository setting with two values ([`D-GR3`](#D-GR3)): `before-merge` (heavy checks
run before the merge, keeping the trunk always green) and `after-merge` (heavy checks run
after the merge, so the trunk may be briefly red). When the file or key is absent, the
default is `before-merge`, the side that cannot leave a trunk red; an unknown or `null` value
is refused by name and the loop does not start. This repository sets `after-merge`
([`D-GR4`](#D-GR4)).

With `landing_strategy` set to `after-merge`, a candidate lands on the fast verdict and the
drain's **heavy runner** then **proves** the trunk: it runs `tillr-gate checks --heavy-tree`
in a detached checkout of the trunk tip, which selects every heavy tree declaration and lets
result memory decide which actually execute. Before removing and re-adding its proof
worktree, `unlockRegisteredWorktree` in
[`tools/tillr-drain/drain/worktree_registry.go`](../../tillr-drain/internal/boundary/worktree_registry.go)
checks under the worktree registry lock whether that proof path's registration is left locked
(such as an `initializing` lock from an interrupted checkout with no directory on disk),
unlocks only its own path, logs the path, lock reason and lock file modification time, and
never runs `git worktree prune` or `git worktree add --force --force` ([`D-GR35`](#D-GR35)).

The **green pointer** is the ref `refs/tillr/green`, the newest trunk commit whose proof
passed. It moves only on a whole green run, and tillr builds and deploys only from it
([`D-GR5`](#D-GR5); [distribution](tillr-distribution.md),
[restarting tillr](tillr-restart.md)). One runner works at a time; landings that arrive
during a proof owe one further run on the newest tip, not one each.

`tillr-drain` runs each after-merge proof in a detached `--tillr-heavy-proof` supervisor
(`heavyrun.SuperviseHeavyProof` in
[`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tillr-drain/heavyrun/heavy_proof_supervisor.go))
bound to the loop's `(OwnerPID, OwnerStartTicks)` so in-place `syscall.Exec` restarts never
wait on an active proof and never cancel it, while `Loop` retains authoritative settlement of
`refs/tillr/green`, `PublishHeavy`, disabled-test landings, and fixer items
(`settleDetachedHeavyProof` in
[`tools/tillr-drain/drain/heavy_loop.go`](../../tillr-drain/drain/heavy_loop.go);
see [Detached trunk proofs across a loop restart](tillr-restart.md#detached-trunk-proofs-across-a-loop-restart)
and [`OQ-TPS1`](tillr-restart.md#OQ-TPS1)).

The gate policy's `lane_base` defaults to `green` in the program (`ReadGatePolicy`): under
`green`, a new lane starts from the green pointer ([`D-GR24`](#D-GR24)), and an item whose
blocker has landed waits, with the reason `trunk-unproved` (not `blocked`, because the
blocker's work is finished and trunk proof is what is pending), until the pointer contains
that landing; reading `"the previous item"` in [`D-GR24`](#D-GR24) as the item's blocker
comes from an operator request of 2026-11-21 rather than the owner's words and may be
overturned by the owner. On 2026-11-25 — after the operator told the owner that
[`OQ-GR5`](#OQ-GR5) may be partly moot because
[`config/tillr/gate-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/gate-policy.json) now sets `lane_base`
to `tip` ([`D-GR55`](#D-GR55)) — the owner ruled Option A in [`OQ-GR5`](#OQ-GR5)
(`"GR4. B. GR5. A. your choice if ti changes. not high stakes. GR6. A. GR7. B"`): the five
built cases in [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../tillr-drain/internal/lanepool/lane_base.go)
where `lane_base: green` differs from the literal words of [`D-GR24`](#D-GR24)
([`D-GR25`](#D-GR25)) stand as amendments to [`D-GR24`](#D-GR24), and the owner called the
question not high stakes (`"not high stakes"`) and left it to the coordinating agent to decide
again if the answer changes (`"your choice if ti changes"`).

This repository sets `lane_base: tip` ([`D-GR55`](#D-GR55)): new lanes start from the trunk
tip rather than waiting on `refs/tillr/green`, avoiding stale-base squash conflicts and gate
failures when the proof lags behind the tip. Whenever a non-fixer lane's dispatch base is
not the proved commit (`refs/tillr/green`), the worker's brief warns that the base is
unproved, that a failing test the change did not touch may already be red on the trunk, and
that such a failure is reported as a `trunk` obstacle rather than fixed inside the item. A
trunk fixer always starts from the tip, because the failure it repairs is not in the proved
commit.

Under `lane_base: green` (still the program default in `ReadGatePolicy` when `lane_base` is
unset) and now that [`config/tillr/gate-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/gate-policy.json)
sets `lane_base` to `tip` (`provedLaneBaseAt` in `lane_base.go` and `startRefs.proved` in
[`tools/tillr-drain/drain/pass.go`](../../tillr-drain/drain/pass.go) return `""`
whenever `mode == "tip"`), each of the five [`D-GR25`](#D-GR25) cases reads as follows:

1. **Item document block newer than `refs/tillr/green` (`blockBase` / `blockBaseAt`):** Under
   `lane_base: green`, cuts the lane from the oldest trunk commit after `refs/tillr/green`
   carrying the tip's version of the item's block (an unproved base, avoiding the stale-block
   conflicts that caused the 2026-11-17 overturn of [`OQ-GR2`](#OQ-GR2)). Now that
   [`config/tillr/gate-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/gate-policy.json) sets `lane_base` to
   `tip`, this case is inactive: new lanes already start at the trunk tip (`base = tip`),
   which holds the tip's block, and `pass.go` and `fastStartBase`
   (formerly `tools/tillr-drain/drain/start_claim.go`, retired in Scheduling Slice 6)
   skip `blockBase` / `blockBaseAt` when `green == ""` (while `blockBase` and `blockBaseAt`
   also return `base` immediately when `base == ""` or `tip == base`).
2. **Landed design answer newer than `refs/tillr/green` (`designAnswerLanded` in
   `blockBaseAt`):** Under `lane_base: green`, advances a returned worker's base to the trunk
   commit holding its landed design answer when that commit is newer than `refs/tillr/green`
   (also unproved). Now that `lane_base` is `tip`, this case is likewise inactive:
   `designAnswerLanded` is reached only through `blockBaseAt` (not called when `green == ""`),
   and a new dispatch cut from the trunk tip already contains any design answer landed on the
   trunk.
3. **Bootstrap before the first `refs/tillr/green` (`provedLaneBaseAt`):** Under
   `lane_base: green`, returns `""` when no `refs/tillr/green` exists yet so lanes cut from
   the trunk tip and no item waits for a first proof. Now that `lane_base` is `tip`, this case
   is subsumed by `mode == "tip"`: `provedLaneBaseAt` returns `""` unconditionally without
   reading `refs/tillr/green`, cutting lanes from the trunk tip whether `refs/tillr/green`
   exists or not (and suppressing `pass.go`'s `green`-only `"no green pointer yet; cutting
   lanes from trunk tip"` log line), while brief staging
   ([`tools/tillr-drain/drain/stage.go`](../../tillr-drain/drain/stage.go)) still reads
   `refs/tillr/green` directly (`heavyGreen`) to emit `unprovedBaseNotice` whenever the lane's
   base differs from `refs/tillr/green` — reporting `"no proved green commit is recorded yet"`
   before the first proof and naming the proved commit once one exists ([`D-GR55`](#D-GR55)).
4. **Fork-branch blocker (`unprovedBlockersFromCommits` checking `refs/heads/patch/<fork>`):**
   Under `lane_base: green`, checks that `refs/heads/patch/<fork>` retains a fork blocker's
   landed commit because `refs/tillr/green` on `main` cannot contain a fork commit. Now that
   `lane_base` is `tip`, `green == ""` makes `unprovedBlockers` and
   `unprovedBlockersFromCommits` return an empty wait map immediately without reading
   `landings` or checking `refs/heads/patch/<fork>`, so the dependent item unblocks once its
   fork blocker is `landed`.
5. **Landed blocker with no recorded `landings` row (`unprovedBlockersFromCommits` holding as
   `trunk-unproved`):** Under `lane_base: green`, holds a dependent item as `trunk-unproved`
   when a blocker is marked `landed` with no recorded `landings` receipt (stricter than the
   literal words of [`D-GR24`](#D-GR24)). Now that `lane_base` is `tip`, `green == ""` makes
   `unprovedBlockers` and `unprovedBlockersFromCommits` return an empty wait map immediately
   without inspecting `landings` rows, so no `trunk-unproved` hold is placed.

### Measured proof vs. gate contention (2026-11-25)

Measured on 2026-11-25 against the recorded runs in `.tillr/state.db` (`drain.heavy-progress`,
`gate.started`, `gate.verdict`, `land.landing`), `.tillr/loop/*/gate.timing.jsonl`, and
`.tillr/lanes/.rolling/logs/` (17 completed proofs, 173 timed gates, 103 landings; no program
behavior changes). Priority `repair 0, gate 5, proof 10, worker 15` took effect at `07:43:20 ET`
(`2026-11-25T12:43:20Z` in `.tillr/loop/backend-policy-changes.jsonl`), and commit `5e728e5a`
([`D-GR54`](#D-GR54), deferring `tillr-drain/drain` from pre-merge `go-affected`) landed at
`12:52:59 ET`. All figures below were produced with:

```sh
python3 - <<'EOF'
import datetime, glob, json, os, sqlite3, statistics
con = sqlite3.connect("file:.tillr/state.db?mode=ro", uri=True)
PRIO_MS = int(datetime.datetime(2026, 11, 25, 12, 43, 20, tzinfo=datetime.timezone.utc).timestamp() * 1000)
DEFER_MS = next(
    ts for ts, p in con.execute("SELECT ts, payload FROM events WHERE kind='land.landing' ORDER BY seq")
    if json.loads(p).get("trunk_after", "").startswith("5e728e5a")
)
proofs, cur = [], None
for ts, p in con.execute("SELECT ts, payload FROM events WHERE kind='drain.heavy-progress' ORDER BY seq"):
    d = json.loads(p)
    if d.get("phase") == "started":
        cur = {"sha": d["tip_sha"], "start": ts, "events": []}
    elif d.get("phase") == "progress" and cur:
        cur["events"].append((ts, d.get("check_id"), d.get("outcome")))
    elif d.get("phase") == "ended" and cur:
        cur["end"], cur["outcome"] = ts, d.get("outcome")
        proofs.append(cur); cur = None

g_start = {(json.loads(p).get("run_id") or oid): ts for ts, oid, p in con.execute("SELECT ts, object_id, payload FROM events WHERE kind='gate.started'")}
g_end = {(json.loads(p).get("run_id") or oid): ts for ts, oid, p in con.execute("SELECT ts, object_id, payload FROM events WHERE kind='gate.verdict'")}
gates = []
for path in glob.glob(".tillr/loop/*/gate.timing.jsonl"):
    rid = os.path.basename(os.path.dirname(path))
    lines = [json.loads(l) for l in open(path) if l.strip()]
    if not lines:
        continue
    td = lines[-1]
    cpath = os.path.join(os.path.dirname(path), "change-logs", "gate.checks.jsonl")
    s0 = json.loads(open(cpath).readline()).get("started_at_ms") if os.path.exists(cpath) else None
    s, e = s0 or g_start.get(rid), g_end.get(rid)
    if s and e:
        ga = td.get("checks", {}).get("go-affected", {})
        gates.append({"start": s, "end": e, "wall_ms": td["wall_ms"], "ga_ran": ga.get("execution") == "ran", "checks": td.get("checks", {})})

for name, grp in [
    ("pre-0743", [p for p in proofs if p["start"] < PRIO_MS]),
    ("0743-1253", [p for p in proofs if PRIO_MS <= p["start"] < DEFER_MS]),
    ("post-1253", [p for p in proofs if p["start"] >= DEFER_MS]),
]:
    durs = [(p["end"] - p["start"]) / 60000.0 for p in grp]
    print("proof", name, len(grp), "green", sum(p["outcome"] == "green" for p in grp),
          f"med={statistics.median(durs):.2f}m min={min(durs):.2f}m max={max(durs):.2f}m")
EOF
```

**Proof wall time by check, low contention vs. high contention.** Under `conc < 2` (fewer than
two concurrent `go-affected` gates on average) vs. `conc >= 2`:

- **Whole-proof wall time:**
  - `00:35:50–07:43:04 ET` (pre-priority-change, 7 proofs): **32.60–101.75 min** (median
    **53.20 min**), 1 green (`95d7043eb6`, 101.75 min, publishing 47 landings).
  - `07:43:22–12:51:20 ET` (`gate 5, proof 10`, pre-`5e728e5a`, 7 proofs): median **53.57 min**
    (4 cancelled by loop restarts; completed proofs `c3d74d27e2` **104.30 min** at `conc=5.34`
    and `79bdcbbf72` **40.18 min** at `conc=3.77`, publishing 31 and 4 landings).
  - `12:53–14:40:55 ET` (post-`5e728e5a`, 3 proofs): **16.25–19.86 min** (median **16.56 min**;
    `43455fc4dd` green in **16.56 min** at `conc=0.58`, publishing 15 landings).
- **Contention share of proof time:** Comparing low-contention proofs (`conc < 2`: 16.25–19.86 min,
  median **16.56 min**) against high-contention uncached proofs (`conc = 4.53–6.50`:
  56.60–104.30 min, median **95.87 min**), **76%–83% (~40–85 min)** of high-contention proof
  wall time was CPU contention with `go-affected` gates.
- **Per-check proof wall time (executed checks only, excluding cached passes):**
  - `go-test-tillr-drain`: **393.2 s** (6.6 min) median at `conc < 2` (**268.6 s** / 4.5 min at
    `conc=0.58` in `43455fc4dd`) vs. **681.8 s** (11.4 min) median at `conc >= 2` and
    **35.6–38.9 min** at `conc = 5.16–6.50`.
  - `go-shard-helpers-test`: **152.6 s** (2.5 min) median at `conc < 2` vs. **550.6 s** (9.2 min)
    median at `conc >= 2` (up to **35.4 min** in `c3d74d27e2`).
  - `go-test-shards-test`: **194.2 s** (3.2 min) vs. **681.7 s** (11.4 min).
  - `change-checks-test`: **91.4 s** (1.5 min) vs. **352.1 s** (5.9 min).
  - `go-test-tillr-view`: **21.7 s** vs. **158.8 s**; `tillr-docs`: **25.6 s** vs. **150.0 s**;
    `go-test-tillr-land`: **28.9 s** vs. **145.8 s**; `tillr-backends`: **33.6 s** vs. **156.6 s**.

**Gate wall time by check (`gate.timing.jsonl`, 173 runs).**

- **Whole-gate wall time:** Fast-only gates (`go-affected` not run) took median **6.7 s**
  pre-07:43, **6.1 s** in `07:43–12:53`, and **3.8 s** (1.6–9.4 s) post-`5e728e5a`. `go-affected`
  gates took median **1,611.1 s** (pre-07:43) and **1,766.5 s** (`07:43–12:53`), dropping after
  `5e728e5a` (excluding 3 stale-base runs) to median **150.3 s** (21.0–236.7 s).
- **Per-check gate wall time (median across all executions):** `go-affected` **1,575.61 s**
  (**150.1 s** post-`5e728e5a` non-stale), `go-build` **58.89 s**, `workflows` **19.40 s**,
  `pack-sync` **6.19 s**, `documents` **2.92 s**, `scratch` **2.24 s**, `design-citations` **2.15 s**,
  `go-edges` **2.13 s**, `elapsed-time` **1.86 s**, `go-module-inventory` **1.73 s**,
  `citations` **1.70 s**, `file-size` **1.66 s**, `format` **1.59 s**, `commit-identity` **1.47 s**,
  `gate-budget` **1.46 s**.

**Estimated effect of swapping `gate` (5) and `proof` (10) on gate time and landings published per hour.**
Under Linux CFS `nice` weights (`nice 5` = 335, `nice 10` = 110, **3.05x** CPU share per runnable
thread), `gate 5, proof 10` starved proofs during `go-affected` bursts. Across the recorded
windows, landings merged at **9.29/h** (pre-07:43, 62 in 6.67 h), **4.46/h** (`07:43–12:53`,
23 in 5.16 h), and **9.70/h** (post-12:53, 18 in 1.86 h), while green proofs published batches of
47, 31, 4, and 15 landings (`0.24` green proofs/h pre-`D-GR54`, `1` green proof in 1.86 h
post-`D-GR54`). Under the post-`D-GR54` workload (where `tillr-drain/drain` no longer runs in
pre-merge `go-affected`):

| Priority order | `go-affected` gate wall | Fast-only gate wall | Proof wall (uncached) | Time between proved commits | Estimated landings published/h |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **`gate 5, proof 10` (prior)** | **~2.5 min** median | **~3.8 s** median | **~16–20 min** low contention; **~30–40+ min** in multi-gate bursts | **~20–45 min** | **~9.7/h** (larger batches during bursts) |
| **`proof 5, gate 10` (current)** | **~3.5–5 min** median (1.3x–2.0x during active proof shards) | **~4–8 s** | **~16–22 min** consistently | **~17–30 min** consistently | **~7–9/h** (smaller unproved tip gap) |

On 2026-11-25 the owner chose option B of [`OQ-GR7`](#OQ-GR7) (`"GR4. B. GR5. A. your choice if ti changes. not high stakes. GR6. A. GR7. B"`), swapping the priority order to `repair > proof > gate > worker` (`repair 0, proof 5, gate 10, worker 15` under `nice`, and `repair=400, proof=200, gate=100, worker=50` under cgroup v2 `cpu.weight` by the designer's [`D-GTC5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#D-GTC5) and [`D-GTC11`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#D-GTC11) in [gate test capacity](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md)) with no cap on concurrent gates, because nothing publishes (`refs/tillr/green` does not advance) without a proof. The order `repair > proof > gate > worker` is built in [`tools/tillr-drain/drain/process_priority.go`](../../tillr-drain/internal/procguard/process_priority.go) and [`tools/tillr-drain/why.go`](../../tillr-drain/why.go).

### A red proof

Under the 2026-11-28 rulings ([`OQ-TPF1`](#OQ-TPF1)), a Go test that fails in the trunk proof
is disabled at once (`TILLR_GO_SHARDS_DISABLE_FAILED_OUT`) without a rerun or culprit
bisection, `landDisabledTests` lands a commit adding it to `[gate] disabled_tests`, and the
proof files or extends one repair job (`fixer-main-<tip12>` until `SeatMechanic` is built)
carrying each selector, its output slice, and the landings since the last proved commit. The
proof no longer calls `SearchFirstRed`, `FindFirstRed`, or `offerRevert`, so
[`D-GR6`](#D-GR6)'s automatic revert on a red proof no longer fires on a failed test; whether
to revert a landing on the trunk is the mechanic's decision.

A failure that cannot be pinned to one test — a build error, a package panic or early exit,
Go's test-timeout panic (`panic: test timed out after ...`), a runtime deadlock
(`fatal error: all goroutines are asleep - deadlock!`), or a watchdog stall ([`D-GR31`](#D-GR31),
[`D-GR16`](#D-GR16)) — disables nothing in that package, fails the check, leaves
`refs/tillr/green` unmoved, and files `fixer-main-<tip12>` against the tip through
`HeavyRunner.Fix` (with the landings since the last proved commit). Landings are never held by
a count of landings or elapsed time since the last green commit ([`OQ-GR1`](#OQ-GR1)).

`tillr view heavy-misses` ([`tools/tillr-view/heavy_misses.go`](../../tillr-view/heavy_misses.go),
[`D-GR26`](#D-GR26)) reports from the store each landing in a requested time window that
passed its fast gate and was later named by a heavy failure, with its commit, item, time,
failing checks, revert or fixer outcome and changed paths, summarized by check and by changed
module. Each check carries an attribution (`confirmed`, `offered`, `disproved` or `named`),
and only `confirmed` and `offered` are counted as evidence rather than landings that merely
arrived on an already-red trunk.

`tillr-loop replay`, `rolling` and `fixer-gate` are the revision checks the drain calls:
`rolling` judges every heavy declaration on the checked-out revision, and `replay` and
`fixer-gate` judge the one tree declaration `--only` names.

## The trunk fixer's gate

A **trunk fixer** is the generated item `fixer-main-<sha>` that the drain files when a trunk
check is red and a revert does not settle it. It names the failing check ids. Its gate runs two
things in order and passes only when both pass (`settleFixerGate` in
[`tools/tillr-drain/drain/fixer_gate.go`](../../tillr-drain/drain/fixer_gate.go)):

1. **The ordinary gate, unchanged**, over the fixer's own base and head: the change checks, the
   fast tree checks and the landing tier its diff selects.
2. **The named checks.** Every check the fixer's criterion names, run on the fixer's tree by the
   selectors the proof recorded for them (`fixer-gate --only <proof selector>`), including a
   heavy check the ordinary gate would leave to the proof. They run only after the ordinary
   gate passes.

The second part tests the fixer's claim. A fixer that lands without repairing leaves the trunk
red and is never reverted, so the claim is tested before the merge.

- **No range since the last green is read.** The fixer is rebased onto the tip and judged
  on its own diff. Other landings are judged by the proof after the merge, so the fixer's cost
  does not grow with how long the trunk has been red.
- **A fixer that names no check** runs the ordinary gate alone and is resolved only by a whole
  green proof.
- **A named check that fails** is a verdict: the refusal returns to the fixer's worker. A refusal
  that mixes named and unnamed checks is a verdict too, and nothing is acquitted.
- **A named check that could not judge** holds the fixer as a gate fault (`gate-harness-error`)
  naming the check. It never passes by omission, and no defect item is filed.
- **A named check that is an upstream reader** (a fork check declared not reusable) is dropped
  when the gate is composed, with a line saying so. A red there is the change's own failure or
  [upstream drift](#upstream-drift).
- **The fixer cannot choose its checks.** The list comes from the fixer's record, and the gate's
  own code stays outside a fixer's fence.

For a check the fixer does not name, red on its base and on the tip, the fixer is judged by the
inherited-failure rule as any candidate is, with one difference: **a fixer never waits on
itself.**

| The fixer's diff and the check's read paths | The fixer the ordinary rule would hold it behind | Outcome |
| :--- | :--- | :--- |
| Do not intersect | Not asked | The fixer lands with the failure recorded as inherited |
| Intersect | A different fixer, which does not wait on this one | The fixer is held behind that fixer |
| Intersect | This fixer itself, or a fixer that already waits on this one | The check is attached to this fixer and the refusal returns to its worker; no hold is recorded |

An attached check joins the fixer's list of red checks and its watched paths join the fence,
minus the gate's own code. From the next gate it is a named check. One fixer per red commit
stays the rule; no second fixer is filed for the same commit.

> [!WARNING]
> Do not make the fixer's gate pass by skipping fork checks by name. The repair is the scope: a
> fixer whose diff touches a fork's series is still judged on that series, like any change.

## Upstream drift

**Upstream drift** *(coined here)* is a `patch-branch-inv2` check that is red on a candidate, red
on the candidate's base with the same answer, on a candidate that does not touch that fork. It is
a question about what an upstream repository published, not a verdict about a commit, so it
refuses nobody whose change does not touch the fork. The rule applies to every candidate, not
only a fixer (`ForkDriftCheck` in
[`tools/tillr-drain/remotesync/fork_drift.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/remotesync/fork_drift.go)).

| The check on the base | The candidate's diff and the fork's own paths | Outcome |
| :--- | :--- | :--- |
| Passes | Any | The candidate's own failure: an ordinary refusal |
| Red, same answer | Do not intersect | Drift. The candidate lands with the failure recorded as inherited, and one rebase request is filed |
| Red, same answer | Intersect | Drift on a fork the candidate changes. One rebase request is filed and the candidate waits on it by name, unless it is that request's own work |
| Could not judge | Any | Neither drift nor a verdict: "could not judge", named |

- **Only `patch-branch-inv2` can be drift**, selected by its kind name. It is planned once per
  fork with a fetch and asks whether that fork's delivery branch (`refs/heads/patch/<fork>`)
  merges the upstream it follows. `series`, `patch-branch-inv3`, `forks-check`, `build` and
  `fork-quality` answer about the tree or a build and are never drift.
- **"Same answer"** means both sides carry the fork driver's refusal phrase `conflicts with` and
  name the same target ref. A red without the phrase is a check that could not judge; a different
  ref on the two sides means the upstream moved between the runs, and the candidate is gated
  again.
- **The fork's own paths** are its pin file (the tracked three-line record of the delivered
  commit, its remote and the upstream commit the fork's changes sit on) and, for a fork that
  commits a series directory, the paths under it (`Touches`). The check's `watches` are not the
  test, because they name the whole pack.
- **A fork pinned to a commit is never drift.** Its check answers for a fixed commit.
- **No trunk fixer is filed for drift**, because no trunk commit is at fault and the proof does
  not judge these checks.

A **rebase request** *(coined here)* is one generated fork item per fork and release. It is filed
only for a fork that follows releases and is delivered as a delivery branch (`Requestable`). A
second observation attaches to the open request, and a newer release updates it in place. It holds
nothing but changes to that fork. It is a mixed item:

1. **Fork part.** The request's worker rebases the fork in its lane checkout with
   `git rebase --onto <release> <old base> main` and the fork's gate builds that head. The lander
   never rebases and has no fork-specific `releaseRebase` path: every base ref lands by squash
   through the generic path (`Land` in
   [`tools/tillr-land/land/landing.go`](../../tillr-land/land/landing.go)).
2. **Repository part.** A second run, fenced to the pin file, rewrites the record to the delivered
   commit and the release's commit. `patch-branch-inv2` judges the record, not the delivery
   branch, so the check passes only when this part lands, and that landing closes the request.

When the delivered head already contains the release, the request has no fork part. The operator
takes no step; a conflict that needs a product decision is the worker's `owner` obstacle.

A fork that follows a branch head, and a fork that still commits a series directory, get the same
acquittal and no request: nothing in the drain could close one. The inherited record on the
candidate and one loop line per fork and upstream commit are the whole notice, a candidate that
touches such a fork is refused in the ordinary way, and the rebase stays the operator's step.

The owner is told of drift by the queue only: the rebase request appears in the queue and on the
waiting list like any item ([`OQ-FG1`](#OQ-FG1)). Drift has no owner-facing row and no hold
addressed to the owner.

## Go test execution

Whole Go suites and affected packages both run through
[`tools/tillr-gate/shards`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/shards) (`tillr-gate shards`) and
[`tools/tillr-gate/goaffected`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/goaffected/) (`tillr-gate go-affected`).

- **A test run does not outlive the command that started it ([`D-GR17`](#D-GR17)).** Every
  test process group is tied to the invoking command's lifetime, and the compiled binary
  directory stays valid until every shard exits.
- **No cross-run slot pool ([`D-GR20`](#D-GR20), [`D-GR48`](#D-GR48), deleted under [`OQ-GTC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#OQ-GTC1)).**
  The cross-run file-lock slot pool and `ENFORCE_SLOT_LIMITS` in the shard runner
  (now [`tools/tillr-gate/shards`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/shards)) were deleted under
  [`OQ-GTC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#OQ-GTC1): each test invocation bounds only
  its own fan-out, and processor share among `repair`, `proof`, `gate`, and `worker`
  processes is weighted by the kernel via cgroup v2 `cpu.weight` subgroups or `nice`
  in the order `repair > proof > gate > worker`
  ([`OQ-GR7`](#OQ-GR7), [`OQ-GTC3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#OQ-GTC3),
  [`tools/tillr-drain/drain/process_priority.go`](../../tillr-drain/internal/procguard/process_priority.go)).
- **Unchanged packages are not re-run ([`D-GR49`](#D-GR49)).** With explicit `--cache` (the
  default mode stays uncached), a package under `100` top-level tests (`SHARD_THRESHOLD`)
  runs as one group and a larger one shards by the duration-balanced bucket formula without
  `-count=1`, putting a digest of declared non-Go inputs per package and per bucket in the
  cache key (both `tillr-gate go-affected` and `tillr-gate shards` cap shards at
  `2 * runtime.NumCPU()`). `--cache` is refused on a repository or `.forks/` module when
  `TILLR_RUN_ID` is set (`_check_cached_worker_refusal`), so a lane worker cannot be answered
  by a cached pass; landing gates, replays and trunk proofs run outside a lane worker and use
  `--cache`.
- **Drain test and package boundaries ([`D-GR29`](#D-GR29), [`D-GR47`](#D-GR47)).** No drain
  test cleanup makes a blocking receive from the loop's completions channel after canceling
  the context its workers send under. Loop-free drain code lives in leaf subpackages
  (`workflow`, `remotesync`, `fixer`, `heavyrun`) that never import `drain` or the root
  `tools/tillr-drain` package in code or tests (while `heavy` stays the read-only status
  contract imported by the viewer), and package-selection isolation is asserted
  deterministically rather than by an elapsed-time threshold.

## `tillr-gate` faces

`tillr-gate --help` lists the faces and `tillr-gate <face> --help` prints one face's flags.

| Face | What it does |
| :--- | :--- |
| `change` | Derives a `gate.change` record from a candidate and its worktree. |
| `plan` | Plans a change against a declaration directory and writes a `gate.plan`. |
| `run` | Runs a plan, or one named judge with `--gate`, and writes the `gate.verdict`. |
| `checks` | Judges declarations over a caller's range: change checks, plus fast tree checks with `--fast-tree`; or heavy tree checks with `--heavy-tree`. |
| `classify` | Classifies observations read from standard input. |
| `disabled-args` | Prints per-package `-skip` arguments (or packages with disabled entries) from `[gate] disabled_tests`. |
| `enable` | Removes a selector from a worktree's `[gate] disabled_tests` list. |
| `shadow` | Runs a plan's checks as a measurement and writes a `gate.shadow`; it lands nothing and always answers 0 once its record is written. |

## Adding or running one check

To add a check, write `<checks_dir>/<id>.json` (`tools/gate/checks/<id>.json` by default) and, beside it, the program it runs. A
fast check's `budget_ms` must fit under the cap with the others; `gate-budget` fails
otherwise. Declare `reads` as narrowly as the check truly reads: `reads` is what scopes the
check to a change and what bounds its fingerprint, so an input left out is an input whose
change does not re-run the check.

To run one fast tree check: `tools/gate/repo-gate tree-check --only <id> --base <commit>`,
with `tillr-gate` on `PATH`. To run one heavy check: `just done --only <id>`.

## Known gaps

Known gaps live in [docs/reference/gate/known-gaps.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/known-gaps.md) (stall recovery scope, trusted `reads` declarations, `shadow` tier naming, and the unbuilt [`D-GR12`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md#D-GR12) drift probe).

## Current values

The prose above explains what each is for.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Fast-tier admission cap | 9,000 ms | `FastTierCapMS` in [`tools/tillr-gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/); `LimitMS` in [`tools/gate/gate_budget.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/gate_budget.go) |
| Watchdog sample interval, and silent samples to a stall | 1,000 ms, 60 | `WatchdogSampleInterval`, `WatchdogSilentSamples` |
| Exit codes of `tillr-gate` | 0 pass, 1 fail, 2 usage, 3 unreadable input, 4 could not judge, 5 internal fault, 6 stalled | [`tools/tillr/record`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr/record/) (`ExitOK` to `ExitInternal`), `ExitStalled` |
| Exit codes of `just done` | 0 passed, 1 a check failed, 4 could not judge | [`tools/gate/done.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/done.go) |
| Exit codes of `tree-check` | 0, 1, 4 and 6, as `tillr-gate` | [`tools/gate/tree_check.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/tree_check.go) |
| Result words in a verdict | `pass`, `fail`, `error`, `stalled`, `unavailable`, `disabled`, `skipped: no changed path is read`, `inherited`, `pass-inherited`, `over-budget` | [`tools/tillr-gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/) (`ResultPass` and its siblings) |
| Result store | `<git-common-dir>/tillr-gate/results/` | `openResultStore` |
| `just done` logs | `<git-common-dir>/tillr-gate/done-logs/<head>/` | [`tools/gate/done.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/done.go) |
| Gate policy (and absent-file defaults) | `landing_strategy: after-merge` (default `before-merge`), `auto_revert: true` (default `false`), `lane_base: tip` (default `green`), `budget_ms: 10000` (default `10000`) | [`config/tillr/gate-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/gate-policy.json), `ReadGatePolicy` in [`tools/tillr/redcap/policy.go`](../../tillr/redcap/policy.go) |
| Go shard parameters | `SHARD_THRESHOLD = 100`; `MAX_SHARDS = 2 * runtime.NumCPU()` (`tillr-gate shards` and `tillr-gate go-affected`) | [`tools/tillr-gate/shards`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/shards), [`tools/tillr-gate/goaffected`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/goaffected/) |
| Slow-gate alert thresholds | one run over 60 s; median of 20 over 90 s | [`config/tillr/watch/fast-gate-slow.toml`](../../tillr-watch/rules/fast-gate-slow.toml) |

## Why it's this way

Each ruling or engineering decision now lives in a topic-scoped file under [`docs/reference/gate/`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md); the anchors below stay here so inbound links continue to resolve without editing callers. Rows `D-GR21` and `D-GR22` were briefly numbered `D-GR18` and `D-GR19` when written on 2026-11-21 and were renumbered that day because the 2026-11-20 commit-identity rows already held `D-GR18` and `D-GR19`; a record from 2026-11-21 citing `D-GR18` for a disabled check means `D-GR21`.

### Settled by the owner

Full rulings and dated owner quotes live in [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#settled-by-the-owner).

| ID | Summary | Moved to |
| :--- | :--- | :--- |
| <a id="D-GR1"></a>`D-GR1` | Ten-second aspirational fast-tier target (amended by `D-GR38`) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR1) |
| <a id="D-GR2"></a>`D-GR2` | Independent lanes; only the squash is shared | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR2) |
| <a id="D-GR3"></a>`D-GR3` | `landing_strategy` (`before-merge` default vs. `after-merge`) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR3) |
| <a id="D-GR4"></a>`D-GR4` | This repository sets `landing_strategy: after-merge` | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR4) |
| <a id="D-GR5"></a>`D-GR5` | Deploy only from `refs/tillr/green` | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR5) |
| <a id="D-GR6"></a>`D-GR6` | Automatic revert setting (`auto_revert`); amended by [`OQ-TPF1`](#OQ-TPF1) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR6) |
| <a id="D-GR15"></a>`D-GR15` | Target budgets and stall watchdog; no load-induced budget kills | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR15) |
| <a id="D-GR17"></a>`D-GR17` | Broken tests under load; process-group lifetime | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR17) |
| <a id="D-GR18"></a>`D-GR18` | Repository two-identity commit filter | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR18) |
| <a id="D-GR21"></a>`D-GR21` | Flaky/failing test disabling and repair ([`OQ-TPF1`](#OQ-TPF1), [`OQ-TPF3`](#OQ-TPF3)) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR21) |
| <a id="D-GR24"></a>`D-GR24` | `lane_base: green` program default (superseded here by `D-GR55`) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR24) |
| <a id="D-GR38"></a>`D-GR38` | `go-affected` pre-merge tests and perf monitoring (amended by `D-GR53`, `D-GR56`) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR38) |
| <a id="OQ-FG1"></a>[OQ-FG1](#OQ-FG1) | Upstream drift notified via queue only | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-FG1) |
| <a id="D-GR53"></a>`D-GR53` | Prove `tillr-drain/drain` after the merge | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR53) |
| <a id="D-GR55"></a>`D-GR55` | This repository sets `lane_base: tip` with unproved-base warning | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR55) |
| <a id="OQ-GR4"></a>[OQ-GR4](#OQ-GR4) | Option B: green-installed `tillr-gate` judge, recovery, and acquittal | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-GR4) |
| <a id="OQ-GR5"></a>[OQ-GR5](#OQ-GR5) | Option A: keep five `lane_base: green` cases (`D-GR25`) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-GR5) |
| <a id="OQ-GR6"></a>[OQ-GR6](#OQ-GR6) | Option A: pre-merge `gate-adapters-test` and `change-checks-test` | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-GR6) |
| <a id="OQ-GR7"></a>[OQ-GR7](#OQ-GR7) | Option B: processor priority `repair > proof > gate > worker` | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-GR7) |
| <a id="D-GR56"></a>`D-GR56` | Owner confirmation of Option C (`DEFERRED_PROOF_PACKAGES`) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-GR56) |
| <a id="OQ-TPF1"></a>[`OQ-TPF1`](#OQ-TPF1) | Disable any failed trunk-proof test without rerun; queue mechanic | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-TPF1) |
| <a id="OQ-TPF2"></a>[`OQ-TPF2`](#OQ-TPF2) | Option A: leaf subtest granularity with `-skip` | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-TPF2) |
| <a id="OQ-TPF3"></a>[`OQ-TPF3`](#OQ-TPF3) | Repair candidate passes on one `-count=1` pass | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-TPF3) |

### Answered open questions

Full answers and history live in [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#answered-open-questions).

| ID | Summary | Moved to |
| :--- | :--- | :--- |
| <a id="OQ-GR1"></a>[OQ-GR1](#OQ-GR1) | `red_cap` (overturned 2026-11-18 by [`OQ-GP7`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-graph-is-the-path.md#decision-ledger)) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-GR1) |
| <a id="OQ-GR2"></a>[OQ-GR2](#OQ-GR2) | `lane_base: green` (overturned/replaced; superseded here by `D-GR55`) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-GR2) |
| <a id="OQ-GR3"></a>[OQ-GR3](#OQ-GR3) | Gate code never lands on deferred proof | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#OQ-GR3) |

### The designer's decisions

Designer and implementer decisions are split by topic across three files:

- [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md) — check declarations, budgets/watchdogs, result classification, remembered passes, disabled checks, and gate recovery.
- [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md) — Go test execution, `go-affected`, sharding, slot classes, and deferred proof.
- [decisions-proof-and-drift.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md) — after-merge proof, lane bases, trunk fixers, and upstream drift.

| ID | Topic | Moved to |
| :--- | :--- | :--- |
| <a id="D-GR7"></a>`D-GR7` | Change-check base and uncached run | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR7) |
| <a id="D-GR8"></a>`D-GR8` | Fingerprinted remembered tree passes | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR8) |
| <a id="D-GR9"></a>`D-GR9` | Unmet `ref:` machine need is `unavailable` | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR9) |
| <a id="D-GR10"></a>`D-GR10` | One declaration file per check (`[gate] checks_dir`) | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR10) |
| <a id="D-GR11"></a>`D-GR11` | Arithmetic `gate-budget` enforcement | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR11) |
| <a id="D-GR12"></a>`D-GR12` | Upstream drift belongs in a drift probe | [decisions-proof-and-drift.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md#D-GR12) |
| <a id="D-GR13"></a>`D-GR13` | `over_budget_ms` recording | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR13) |
| <a id="D-GR14"></a>`D-GR14` | `--tree-overrun` accepts only `keep` | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR14) |
| <a id="D-GR16"></a>`D-GR16` | Stall watchdog sampling and `gate-stalled` | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR16) |
| <a id="D-GR19"></a>`D-GR19` | `allowed-commit-identities.json` filter | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR19) |
| <a id="D-GR20"></a>`D-GR20` | Aggregate Go test parallelism (deleted by [`OQ-GTC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-test-capacity.md#OQ-GTC1)) | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR20) |
| <a id="D-GR22"></a>`D-GR22` | Disabled check handling and `tillr-gate enable` | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR22) |
| <a id="D-GR23"></a>`D-GR23` | Shared `checkresult.Classify` protocol | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR23) |
| <a id="D-GR25"></a>`D-GR25` | Five `lane_base: green` cases (`lane_base.go`) | [decisions-proof-and-drift.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md#D-GR25) |
| <a id="D-GR26"></a>`D-GR26` | `tillr view heavy-misses` face | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR26) |
| <a id="D-GR27"></a>`D-GR27` | Closed pre-merge drain/view shard proposal | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR27) |
| <a id="D-GR28"></a>`D-GR28` | Named protocols in `Classify` and `Aggregate` | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR28) |
| <a id="D-GR29"></a>`D-GR29` | Drain test cleanup completion-channel rule | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR29) |
| <a id="D-GR30"></a>`D-GR30` | `gate.timing.jsonl` recording | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR30) |
| <a id="D-GR31"></a>`D-GR31` | Skip solo replay on Go timeout panic / deadlock | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR31) |
| <a id="D-GR32"></a>`D-GR32` | Installed `tillr-gate` face-before-callers rollout | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR32) |
| <a id="D-GR33"></a>`D-GR33` | `tillr-gate classify --aggregate` rollout | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR33) |
| <a id="D-GR34"></a>`D-GR34` | `tillr-gate` test stand-in forwarding rule | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR34) |
| <a id="D-GR35"></a>`D-GR35` | Stale proof-worktree lock unlock (`unlockRegisteredWorktree`) | [decisions-proof-and-drift.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md#D-GR35) |
| <a id="D-GR36"></a>`D-GR36` | Fixture rule across Go, Python, and loop tests | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR36) |
| <a id="D-GR37"></a>`D-GR37` | Fixture rule extended to retired gate script | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR37) |
| <a id="D-GR39"></a>`D-GR39` | Pre-merge `go-affected` outside the 9,000 ms cap | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR39) |
| <a id="D-GR40"></a>`D-GR40` | `TILLR_GATE_EDGE_INPUTS` and Go cache (no `-count=1`) | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR40) |
| <a id="D-GR41"></a>`D-GR41` | Disabled-marker sweep and `classify` disk-touch opt-in | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR41) |
| <a id="D-GR42"></a>`D-GR42` | Drain rolling/heavy/proof classifier slice | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR42) |
| <a id="D-GR43"></a>`D-GR43` | Detached reattachable landing gate and `gate` slots | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR43) |
| <a id="D-GR44"></a>`D-GR44` | `read_tests` narrowing in `go-test-edges.json` | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR44) |
| <a id="D-GR45"></a>`D-GR45` | `tillr-gate` recovery and acquittal ([`OQ-GR4`](#OQ-GR4) Option B) | [decisions-checks-and-verdicts.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-checks-and-verdicts.md#D-GR45) |
| <a id="D-GR46"></a>`D-GR46` | Root `tools/tillr-drain` smoke vs. `drain` integration split | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR46) |
| <a id="D-GR47"></a>`D-GR47` | Leaf drain subpackages and read-only `heavy` contract | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR47) |
| <a id="D-GR48"></a>`D-GR48` | Slot classes (`repair`, `proof`, `gate`, `ordinary`) | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR48) |
| <a id="D-GR49"></a>`D-GR49` | `go-test-shards.py --cache` and shard ceiling | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR49) |
| <a id="D-GR50"></a>`D-GR50` | Ten-module `go-affected` and pre-merge gate suites | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR50) |
| <a id="D-GR51"></a>`D-GR51` | `build_tests` narrowing in `go-test-edges.json` | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR51) |
| <a id="D-GR52"></a>`D-GR52` | `SIGQUIT` goroutine-stack triage in `go-affected` | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR52) |
| <a id="D-FG1"></a>`D-FG1` | Trunk fixer gate scope | [decisions-proof-and-drift.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md#D-FG1) |
| <a id="D-FG2"></a>`D-FG2` | Trunk fixer exclusion and self-hold rules | [decisions-proof-and-drift.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md#D-FG2) |
| <a id="D-FG3"></a>`D-FG3` | Inherited `patch-branch-inv2` drift and rebase request | [decisions-proof-and-drift.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md#D-FG3) |
| <a id="D-FG4"></a>`D-FG4` | Unjudged fork check is not drift | [decisions-proof-and-drift.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md#D-FG4) |
| <a id="D-FG5"></a>`D-FG5` | Drift reporting on queue and loop | [decisions-proof-and-drift.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-proof-and-drift.md#D-FG5) |
| <a id="D-GR54"></a>`D-GR54` | `DEFERRED_PROOF_PACKAGES` for `tillr-drain/drain` | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-GR54) |
| <a id="D-LCCE1"></a>`D-LCCE1` | `tools/tillr-roll/` `read_tests` edge for `TestSelectAffectedPackagesContractConsumers` | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-LCCE1) |
| <a id="D-LCCE2"></a>`D-LCCE2` | Per-test `read_tests` scoping under Landlock | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-LCCE2) |
| <a id="D-LCCE3"></a>`D-LCCE3` | Landlock policy regression test for `TestSelectAffectedPackagesContractConsumers` | [decisions-go-tests.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/decisions-go-tests.md#D-LCCE3) |

### Landing-velocity rulings (2026-11-05)

Full 2026-11-05 rulings and kept-or-overturned readings live in [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#landing-velocity-rulings-2026-11-05).

| ID | Summary | Moved to |
| :--- | :--- | :--- |
| <a id="D-LV-1"></a>`D-LV-1` | Trunk may move before behavior suites pass; watermark (`refs/tillr/green`) | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-LV-1) |
| <a id="D-LV-3"></a>`D-LV-3` | Gate-code exemption and separate counting | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#D-LV-3) |
| <a id="I3"></a>`I3` | Gate code never lands on deferred proof | [owner-rulings.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate/owner-rulings.md#I3) |

## Open owner decision: trunk replay deadline

| ID | Decision | Date | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-GT1"></a>[`OQ-GT1`](#OQ-GT1) | **Open owner decision.** What a trunk replay that exceeds its deadline does. A: give the replay a deadline that fits the gate on a busy host. B: route a deadline miss to a retry instead of raising `trunk-replay-unknown`. | 2026-12-18 | [Budgets and the stall watchdog](#budgets-and-the-stall-watchdog) | No |
