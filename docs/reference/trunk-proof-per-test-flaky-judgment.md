---
title: "The trunk proof disables each failed test at once, lists it in the repository, and sends it to the mechanic"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: a966775da3f6289974714f27ca8a3e3689226995
covers:
  - tools/tillr/disabledtests/disabledtests.go
  - tools/tillr/settings/settings.go
  - tools/gate/disabled-tests.json
  - tools/gate/disabled_tests.go
  - tools/gate/checks/disabled-tests.json
  - tools/tillr-gate/internal/skip/skip.go
  - tools/tillr-gate/shards/runner.go
  - tools/tillr-gate/shards/cached.go
  - tools/tillr-gate/goaffected/runner.go
  - tools/tillr-gate/goaffected/verdicts.go
  - tools/tillr-gate/disabled_args.go
  - tools/tillr-gate/enable.go
  - tools/tillr-gate/classify.go
  - tools/tillr-gate/run.go
  - tools/tillr-drain/drain/fixer_gate.go
  - tools/tillr-drain/drain/heavy_revert.go
  - tools/tillr-drain/drain/heavy_loop.go
  - tools/tillr-drain/drain/flaky_repair.go
  - tools/tillr-drain/drain/remote_sync.go
  - tools/tillr-drain/heavyrun/heavy.go
  - tools/tillr-drain/heavy/status.go
  - tools/tillr-drain/internal/mechanicjob/doc.go
  - tools/tillr-drain/internal/drainmodel/constants.go
  - tools/tillr-drain/internal/gatespans/heavy_steps.go
  - tools/tillr-item/item/sync_disabled.go
  - tools/tillr-view/status.go
  - tools/tillr-view/serve.go
  - tools/tillr-view/sync_residue.go
  - tools/tillr-view/web/src/components/TrunkView.tsx
tags: [tillr, gate, drain, proof, flake, testing, reference]
summary: "How the trunk proof disables each pinnable failed test immediately with no rerun, records disabled selectors in a tracked repository file honored by shards, go-affected, and hosted CI, files one repair job per proof run, queues uncovered entries in tillr item sync, re-enables removed selectors on one passing run, and optionally holds publishing while entries remain."
vantage:
  status-chip: true
---

# The trunk proof disables each failed test at once, lists it in the repository, and sends it to the mechanic

**Status:** Verified 2026-12-02 against `2127d3a570d1f25943697907ca7d3230364b2ff6`.

When a Go test fails during the after-merge **trunk proof** (the heavy check run on a trunk commit that decides whether `refs/tillr/green`, the **proved pointer**, advances; [the gate reference](./gate.md#after-merge-proof-and-the-green-pointer)), the proof disables that test at once without rerunning it or bisecting for a culprit. The rest of the suite decides the proof, the commit counts as green everywhere, the failed selector is landed into the repository's tracked **disabled list** (the JSON file configured by `[gate] disabled_tests`), and one repair job (the **mechanic job**, filed on the build seat until `SeatMechanic` is built) receives the failure evidence. Hosted CI and lane gates skip the same listed tests, `tillr item sync` queues a repair for any uncovered entry at `HEAD`, a candidate removing entries lands when each removed selector passes once, and an optional `[push] hold_while_disabled` setting (off by default) holds **publishing** (pushing the proved commit to the remote) until the list is empty.

| Component | Lives in |
| :--- | :--- |
| Tracked disabled-list schema, parser, and `.tillr.toml` keys | [`tools/tillr/disabledtests`](../../tools/tillr/disabledtests/disabledtests.go), [`tools/tillr/settings`](../../tools/tillr/settings/settings.go) |
| Repository list and validation tree check | [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json), [`tools/gate/disabled_tests.go`](../../tools/gate/disabled_tests.go), [`tools/gate/checks/disabled-tests.json`](../../tools/gate/checks/disabled-tests.json) |
| `-skip` pattern construction and sharded exclusion | [`tools/tillr-gate/internal/skip`](../../tools/tillr-gate/internal/skip/skip.go), [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/runner.go) (`SkipPattern`, `FullSkipPattern`, `FailedTests`, `DisableFailedOutEnv`) |
| Lane-gate exclusion, trunk-tip union, and verdict digests | [`tools/tillr-gate/goaffected`](../../tools/tillr-gate/goaffected/runner.go) (`RunSelectedTests`), [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go) (`ComputePackageVerdictDigest`) |
| Per-package CI skip arguments and whole-check skipping | [`tools/tillr-gate/disabled_args.go`](../../tools/tillr-gate/disabled_args.go), [`enable.go`](../../tools/tillr-gate/enable.go), [`classify.go`](../../tools/tillr-gate/classify.go), [`run.go`](../../tools/tillr-gate/run.go) |
| Proof disabling env, list commit, and legacy marker migration | [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go) (`landDisabledTests`), [`flaky_repair.go`](../../tools/tillr-drain/drain/flaky_repair.go) (`migrateDisabledMarkers`) |
| Mechanic repair job wording and selector coverage | [`tools/tillr-drain/internal/mechanicjob`](../../tools/tillr-drain/internal/mechanicjob/doc.go), [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) (`DisableItemPrefix`) |
| One-run repair gate (`settleRepairGate`) | [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) |
| Uncovered disabled-test sync (`tillr item sync`) | [`tools/tillr-item/item/sync_disabled.go`](../../tools/tillr-item/item/sync_disabled.go) (`DisabledRepairPrefix`) |
| Optional push hold (`[push] hold_while_disabled`) | [`tools/tillr-drain/drain/remote_sync.go`](../../tools/tillr-drain/drain/remote_sync.go) (`pushGreenOnce`, `disabledHold`) |
| Drain and `tillr-view` status surfaces | [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go), [`heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go), [`serve.go`](../../tools/tillr-view/serve.go), [`TrunkView.tsx`](../../tools/tillr-view/web/src/components/TrunkView.tsx) |

**Reads with:** [the gate reference](./gate.md), [gate check rules](./gate-check-rules.md), [landing principles](../design/landing-principles.md), [drain suite trunk recovery](./drain-suite-trunk-recovery.md), [the mechanic design](../design/tillr-mechanic-escalation.md), [test runner adapters](../design/test-runner-adapters.md), [skip test work whose result is proved unchanged](gate-test-caching.md), and [repairing a red trunk proof on a moving trunk](../design/trunk-repair-on-moving-trunk.md).

---

## 1. Per-test selectors, the tracked disabled list, and exclusion

### 1.1 Per-test selectors and leaf subtest granularity

Go test failures use the selector grammar shared with `GoSuiteFailures` and `JudgeHeavyGo` in [`tools/tillr-drain/internal/gatespans/heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go):

```text
go-test:<module>:<package-import-path>:<TestName>
```

`tillr-gate shards` (`RunCachedGroup` in [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go) and shard execution in [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go)) parses `go test -json` events and attributes failures in `FailedTests` under [`OQ-TPF2`](#OQ-TPF2) (option A) and [`D-TPF1`](#D-TPF1):

- **Leaf-only failure.** A selector `T` that emits `"Action": "fail"` is attributed as a failed test only when no descendant `T/<child>` also emitted `"Action": "fail"` in that run. A subtest failure names `.../TestParent/subtest` and leaves sibling subtests active in the proof.
- **Widening to the parent.** When the parent fails outside any subtest (or after all subtests pass), no descendant failed, so attribution names the parent.
- **Per-test output slicing.** The runner buffers output lines by `ev.Test` (preserving the parent preamble before `t.Run`) and attaches each slice as `DisabledTest.Output`, bounded to `40` lines and `3,000` bytes per test and `30,000` bytes per proof. The slice travels into the repair job and is not stored in the repository.

### 1.2 The tracked disabled list

Under [`OQ-TPF1`](#OQ-TPF1) and [`D-TPF10`](#D-TPF10), disabled tests and disabled whole checks live in one tracked JSON file per repository:

- **Location.** Configured by `[gate] disabled_tests` in [`.tillr.toml`](../../.tillr.toml) (parsed in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)). The default is `tillr-disabled-tests.json` at the repository root; this repository sets `tools/gate/disabled-tests.json`. A missing file means no test is disabled.
- **Schema.** Defined and validated in [`tools/tillr/disabledtests/disabledtests.go`](../../tools/tillr/disabledtests/disabledtests.go):

  ```json
  {
    "version": 1,
    "disabled": [
      {
        "selector": "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestExample",
        "source": "trunk-proof",
        "failed_on": "<trunk commit sha the proof ran>",
        "first_line": "example_test.go:42: assertion failed"
      }
    ]
  }
  ```

  `source` is `"trunk-proof"` for entries added by the proof and `"hand"` for hand-edited entries (`failed_on` and `first_line` are optional on hand entries). Entries carry no queue item ID; coverage is derived from the store.
- **Validation and cache invalidation.** The `disabled-tests` tree check ([`tools/gate/disabled_tests.go`](../../tools/gate/disabled_tests.go), [`tools/gate/checks/disabled-tests.json`](../../tools/gate/checks/disabled-tests.json)) validates schema, unique selectors, and selector grammar. Every `go-test-*` check declaration lists the disabled file in `reads`, so removing an entry invalidates remembered whole-check passes in [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go).
- **Whole checks and store retirement.** A whole check disabled under [`D-GR21`](./gate.md#D-GR21) is an entry whose `selector` is the check ID (`List.Checks()`). `RunWith` in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) skips planned checks listed in `root`'s `[gate] disabled_tests` as `disabled` (unless overridden by repeatable `--prove-disabled <check-id>` on `run` or `checks`), and `classifyStoreObservation` in [`tools/tillr-gate/classify.go`](../../tools/tillr-gate/classify.go) reads whole-check entries from the worktree or commit list rather than `<store>/disabled/`. `tillr-gate enable --check <selector> [--worktree <dir>]` in [`tools/tillr-gate/enable.go`](../../tools/tillr-gate/enable.go) removes `<selector>` from `<worktree>`'s tracked list. In `tools/tillr-drain`, `migrateDisabledMarkers` ([`tools/tillr-drain/drain/flaky_repair.go`](../../tools/tillr-drain/drain/flaky_repair.go)) migrates any pre-existing `<results-store>/disabled/*.json` markers once into `[gate] disabled_tests` via a `disable-main-` landing and removes the retired `disabled/`, `enabled/`, and `resolved/` directories.

### 1.3 Exclusion in `tillr-gate shards`, `tillr-gate go-affected`, and `tillr-gate disabled-args`

- **`tillr-gate shards`:** Reads `[gate] disabled_tests` from the gated tree (minus any `--prove-disabled` selectors), removes listed top-level tests before `Assign`, and passes `-skip` built by [`tools/tillr-gate/internal/skip`](../../tools/tillr-gate/internal/skip/skip.go) (`shards.SkipPattern`) for listed subtests. Patterns join anchored segments with unparenthesized top-level `|` (`^TestA$/^sub1$|^TestB$`) and prune descendants under a listed parent. Because Go emits no `TestEvent` for `-skip`-excluded subtests, the summary's `disabled` count is the number of listed selectors whose top-level test exists in the package.
- **`tillr-gate disabled-args` and hosted CI:** [`tools/tillr-gate/disabled_args.go`](../../tools/tillr-gate/disabled_args.go) accepts `--module <module>`, optional `--root <dir>`, repeatable `--prove-disabled <selector>`, and exactly one of `--packages` (sorted package import paths in `<module>` with active disabled `go-test:` entries) or `--package <package-import-path>` (prints `-skip` and the combined top-level + subtest pattern from `FullSkipPattern`). Omitting both or passing both exits `ExitUsage = 2`. In [`.justfile`](../../.justfile), the `test` recipe (invoked by `just check-ci` in [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml)) runs `go test ./...` directly when `--packages` is empty and otherwise partitions `go list ./...` into unlisted packages (run together without `-skip`) and listed packages (each run with its own `--package` skip arguments), preventing `-skip` from skipping same-named tests in sibling packages.
- **`tillr-gate go-affected`:** Accepts repeatable `--prove-disabled <selector>` and takes the union of the gated worktree's `[gate] disabled_tests` and `refs/heads/<trunk>`'s `[gate] disabled_tests` (logging to stderr and ignoring the trunk tip's blob if unreadable so a broken trunk list never deadlocks the lane fixing it). In [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go), `RunSelectedTests` drops listed top-level tests and passes `-skip` for listed subtests on narrowed and sharded packages, and passes `FullSkipPattern` on unsharded whole-package runs (keeping test-binary compilation checks intact). In [`tools/tillr-gate/goaffected/verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go), `ComputePackageVerdictDigest` folds the package's sorted active disabled selectors from `VerdictDigestCache.Disabled` into the digest so a verdict recorded while a test was disabled is not reused after it is re-enabled.

---

## 2. How the trunk proof handles failures

### 2.1 Immediate disabling in the trunk proof

Under [`OQ-TPF1`](#OQ-TPF1) and [`D-TPF3`](#D-TPF3), only the trunk proof asks `tillr-gate shards` to disable failed tests:

- **Proof-only activation.** `JudgeHeavy` in [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go) sets `TILLR_GO_SHARDS_DISABLE_FAILED_OUT` (`DisableFailedOutEnv`) on the check command environment during disabling trunk proofs. Lane gates, repair gates, and worker runs never set it.
- **No rerun and no proof-time bisection.** When `DisableFailedOutEnv` is set, `tillr-gate shards` writes each pinnable failed leaf test (with its output slice) to that file and exits `0` when no unpinnable failure occurred. The check keeps result word `pass` with its `Disabled` list attached, and `tillr-gate checks` never remembers a pass that wrote a disabled-test file. `HeavyRunner.Run` in [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go) judges the trunk tip directly without focused reruns, proof-time culprit bisection, or automatic reverts (`SearchFirstRed` and `FindFirstRed` were removed from `tools/tillr-drain/heavyrun`; a red proof records one verdict at the tested tip).

### 2.2 Failures that cannot be pinned to one test

Under [`D-TPF7`](#D-TPF7), failures that cannot be attributed to a single test - build errors, package panics or early exits, Go test timeouts or deadlocks ([`D-GR31`](./gate.md#D-GR31)), and watchdog stalls (`ExitStalled = 6`, [`D-GR16`](./gate.md#D-GR16)) - disable nothing in that package:

- The check fails, the proof is red, and `refs/tillr/green` does not move. Pinnable failures in other packages during the same run are still recorded.
- `RetainRedRepairs` replays a red check on an advanced trunk before filing. When a proof has both an unpinnable red check and disabled tests, both go into one repair job.
- Stalls and missing tools remain `unknown` or `unavailable` ([Landing Principle §8](../design/landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)) and never disable a test.

---

## 3. Repair jobs, sync, disabling commits, and re-enabling

### 3.1 One repair job per proof run

Under [`D-TPF6`](#D-TPF6), `landDisabledTests` ([`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)) and [`tools/tillr-drain/internal/mechanicjob`](../../tools/tillr-drain/internal/mechanicjob/doc.go) file or extend one repair job **before** landing the disabling commit:

- **Item shape.** The job is the trunk fixer item `fixer-main-<tip12>` at rank `000` on `SeatBuild` (until `SeatMechanic` in [the mechanic design](../design/tillr-mechanic-escalation.md) is built). It names each disabled selector with its first line and output slice, records `Disabled test: <selector>` in `trunk-green` criteria (until [`D-TRA6`](../design/test-runner-adapters.md#D-TRA6) adds structured `test_selection`), and lists the first-parent landings from `HeavyRun.BaseSHA` (the proved pointer at proof start) to the proved commit.
- **Deduplication and combination.** A later proof that disables a selector already covered by an open job appends its evidence to that job instead of opening a second one; uncovered selectors beside it get one job holding only the uncovered selectors. An unpinnable red check and disabled tests from the same proof share one job.
- **Fault isolation.** If the list commit is refused by the fast gate, the filed repair job remains open; if writing the job fails, the error is reported and the list commit still lands.

### 3.2 `tillr item sync` queues repairs for uncovered entries

Under [`OQ-TPF1`](#OQ-TPF1) and [`D-TPF11`](#D-TPF11), [`tools/tillr-item/item/sync_disabled.go`](../../tools/tillr-item/item/sync_disabled.go) ensures every entry in the tracked list has an open repair:

- `tillr item sync` reads `[gate] disabled_tests` at `HEAD` (ignoring uncommitted working-tree edits; a malformed list at `HEAD` is refused, and a `--roadmap` partial sync queues no disabled-test repair).
- Selectors already covered by an open `fixer-main-*` item or an open repair item are skipped; a selector whose only covering item is closed or finished is treated as uncovered.
- All uncovered selectors are queued in one `repair-disabled-<hash12>` item (`DisabledRepairPrefix`, disambiguated on collision) at rank `000` on `SeatBuild` in `in-queue` state (not counted as `unshared_open` residue), with `Disabled test: <selector>` in `trunk-green` criteria so both `mechanicjob.Covers` and subsequent syncs match it. A second sync with nothing new uncovered queues nothing.

### 3.3 How the disabling commit lands

Under [`D-TPF9`](#D-TPF9), `landDisabledTests` in [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go) lands one list-only commit on the trunk tip:

- Adds each newly failed selector (sorted, skipping selectors already listed), gates the commit through the ordinary fast gate, and lands it through [`tools/tillr-land`](../../tools/tillr-land/) under the landing identity read from Git config.
- Marks the commit with subject `chore(gate): disable tests that failed the trunk proof of <short-sha>`, a body listing each selector and its first output line, trailer `Tillr-Disabled-By: trunk-proof <full-sha>`, and `landings` row `item_id` prefix `disable-main-<sha12>` (`DisableItemPrefix` in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go); `run_id` `run-disable-<sha12>-<tip12>`, lane `disable`).
- `refs/tillr/green` moves to the proved commit without waiting for the list commit. Because the list commit carries `Tillr-Disabled-By: trunk-proof`, heavy proof scheduling skips it as a standalone tip ([Trunk-proof quarantine commit anti-cascade guard](./trunk-proof-quarantine-cascade.md)); it is proved once a subsequent non-quarantine landing moves trunk past it.

### 3.4 Re-enabling a test: the one-run repair gate

Under [`OQ-TPF3`](#OQ-TPF3) and [`D-TPF4`](#D-TPF4), `settleRepairGate` in [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) runs after the ordinary fast gate and before `settleFixerGate` whenever a candidate removes entries from `[gate] disabled_tests`:

- Refuses the candidate if any removed selector reports `goTestAbsent` or `goTestSkipped`, or if the candidate makes the disabled list unreadable.
- Runs each removed `go-test:` selector once via `JudgeHeavyGo` (`go test -json -count=1 -run`, which does not read the disabled list) at `repair` priority (`heavyRepairKey`), and runs each removed whole-check entry through the fixer's named-check runner. Selectors still on the list do not run.
- Accepts on one pass and returns the candidate to its worker on one failure, with no fixed repeat count, stress run, or mandatory `-race` bar in the gate.
- Once the entry is removed, the test runs in every subsequent proof; if it fails again, it goes round the same disable-and-repair loop. A person may also remove an entry by hand without running the repair gate.

### 3.5 Priority and status views

Under [`D-TPF8`](#D-TPF8):

- **Dispatch and process priority.** Proof repair jobs and `repair-disabled-*` items sit at rank `000` ahead of ordinary work and run their repair gate at `repair` priority ([`OQ-GR7`](./gate.md#OQ-GR7)).
- **Drain status line and proof summary.** `HeavyStatus.DisabledCount` (`disabled_count` in [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go)) reads `[gate] disabled_tests` at `TipCommit` (or `root` when `TipCommit` is empty). `heavyStatusLine` in [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) appends `disabled=<count>`, and `reportHeavyRun` prints `loop: heavy <tip> disabled tests=<selectors>` when a proof run disabled tests.
- **`tillr-view` surfaces.** `tillr-view status` (`disabled_tests` in [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go) and `statusText` in [`tools/tillr-view/sync_residue.go`](../../tools/tillr-view/sync_residue.go)), HTTP `GET /api/v1/disabled-tests` ([`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go)), and the Trunk screen ([`tools/tillr-view/web/src/components/TrunkView.tsx`](../../tools/tillr-view/web/src/components/TrunkView.tsx)) list each entry from `[gate] disabled_tests` at `HEAD` with `source`, `failed_on`, `listed_at` / `age_ms` derived from Git history of the list file, and its covering open item (matched in queue order across open items until [`D-TRA6`](../design/test-runner-adapters.md#D-TRA6) adds `test_selection`) or `uncovered`.

---

## 4. Green, the proved pointer, and the optional push hold

### 4.1 Green everywhere

Under [`OQ-TPF1`](#OQ-TPF1) (`"treat as green, yes"`), a commit proved with disabled tests is green everywhere: `refs/tillr/green` moves to it, new lanes may start from it, and it is published unless the push hold below is enabled. There is no second, stricter green pointer.

### 4.2 Optional push hold (`[push] hold_while_disabled`)

Under [`OQ-TPF1`](#OQ-TPF1) and [`D-TPF11`](#D-TPF11), `.tillr.toml` accepts a boolean key in `[push]`:

```toml
[push]
what = "after-post-gate"
hold_while_disabled = false
```

- Parsed in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go): defaults to `false`, rejects non-boolean values, and appears in `StartupLine()` as `push.hold_while_disabled=true` only when enabled.
- Enforced in `pushGreenOnce` / `disabledHold` ([`tools/tillr-drain/drain/remote_sync.go`](../../tools/tillr-drain/drain/remote_sync.go)): covers both the loop's push and the `push` face for `what = "after-post-gate"` only. When enabled, if `[gate] disabled_tests` at the proved commit is non-empty or cannot be read, the push is refused, `afterGreen` records push event kind `push-held-disabled`, the status line reports the hold and count, and `refs/tillr/green` and lane bases still advance.

---

## 5. What this does not do

- Does not rerun a failed test anywhere in the trunk proof (no suite retry, focused rerun, confirmation run, or proof-time culprit bisection).
- Does not maintain store-only disabled state or per-test contradiction detection in the proof.
- Does not disable tests from lane gates, repair gates, or worker runs; only the trunk proof adds entries.
- Does not enforce a repeat count, stress run, or `-race` bar in `settleRepairGate`.
- Does not create tracked Markdown item blocks for repair jobs ([`D-GR23`](./gate.md#D-GR23)).

---

## 6. Current values

Verified at `2127d3a570d1f25943697907ca7d3230364b2ff6`.

| Parameter or path | Value | Defined in | Purpose |
| :--- | :--- | :--- | :--- |
| `[gate] disabled_tests` | Default `tillr-disabled-tests.json`; this repo: `tools/gate/disabled-tests.json` | [`.tillr.toml`](../../.tillr.toml), [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) | Tracked JSON list of disabled tests and whole checks |
| `[push] hold_while_disabled` | Default `false` | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go), [`tools/tillr-drain/drain/remote_sync.go`](../../tools/tillr-drain/drain/remote_sync.go) | Optional hold on pushing the proved commit while any test is listed |
| `DisableFailedOutEnv` | `TILLR_GO_SHARDS_DISABLE_FAILED_OUT` | [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go), [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go) | Env var enabling per-test failure disabling during trunk proof only |
| `DisableItemPrefix` | `disable-main-` | [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) | Synthetic `item_id` prefix for disabling-commit rows in `landings` |
| `DisabledRepairPrefix` | `repair-disabled-` | [`tools/tillr-item/item/sync_disabled.go`](../../tools/tillr-item/item/sync_disabled.go) | Prefix for repair items queued by `tillr item sync` |
| Per-test output slice cap | `40` lines / `3,000` bytes per test; `30,000` bytes per proof | [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go) | Bound on per-test failure evidence attached to a repair job |
| Disabled-list trailer | `Tillr-Disabled-By: trunk-proof <full-sha>` | `heavy.DisableTrailer` in [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go), emitted by [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go) | Distinguishes proof-landed list commits from hand edits and suppresses self-triggering heavy proofs ([anti-cascade guard](./trunk-proof-quarantine-cascade.md)) |

---

## Why it's this way

Only [`OQ-TPF1`](#OQ-TPF1), [`OQ-TPF2`](#OQ-TPF2), and [`OQ-TPF3`](#OQ-TPF3) are **owner rulings** (2026-11-28, quoting the owner's words verbatim). [`D-TPF1`](#D-TPF1) through [`D-TPF11`](#D-TPF11) are **designer's decisions** prepared from operator-filed requests (2026-11-27 to 2026-11-30), and the owner may overturn any of them. [`OQ-TPF4`](#OQ-TPF4) was withdrawn by the designer and may be reinstated by the owner.

| ID | Ruling / Decision | Date | Status |
| :--- | :--- | :--- | :--- |
| <a id="OQ-TPF1"></a>[`OQ-TPF1`](#OQ-TPF1) | **Owner ruling (direction).** The owner's words, in order: *"is it possible to mechanically find flakes? this seems impossible. even if we could dial into individual tests. a human would look at the failed test, see it was green last time, red now, and look at their code and argue it's not related or maybe rerun and pray."* - *"teh thing I don't like here is that this means every singel failed test gets rerun always. a failure should go back to a fixer. it's either a flake or broken, but perhaps the issue is we don't know who the fixer is?"* - *"say any failed test on the trunk gets disbaled always withot any rerun, and sent to a generic mechanic/fixer agent, who then figures out if it shoudl be fixed diretly, or sent back to an item, or reverted on trunk, or whatever."* - *"does it really make "green" wekaer? we already keep developing and landing. this just makes it not annoying, no?"* - *"yes, absolutely the disalbed test lives in the repo. as little as possible should "only live in the store". I think this is all correct now. you can file it"* - *"treat as green, yes"* - *"this also means that a tillr sync should find disabled tests and queue them for fixing I think"* - *"we can have an optional config to disable pushing until 'real' green"*. | 2026-11-28, owner | Built (`a0be587c`, `dab3f7ed`, `bfbf21bb`, `7834fc87`, `3c457924`, `f82af465`) |
| <a id="OQ-TPF2"></a>[`OQ-TPF2`](#OQ-TPF2) | **Owner ruling (option A):** Leaf subtest granularity (`go-test:<module>:<pkg>:<Parent>/<Sub>`), widening to `<Parent>` only when `<Parent>` fails outside any subtest, keeping sibling subtests active in the proof via Go's `-skip` flag: *"A - Leaf subtest granularity (`go-test:<module>:<pkg>:<Parent>/<Sub>`), widening to `<Parent>` only when `<Parent>` fails outside any subtest. Disable and file `flaky-*` for the specific contradicting subtest (`.../TestWhyAfterRestartOverLiveEvaluator/resumed_segment`), keeping sibling subtests (`first_segment`) active in the proof via Go's `-skip` flag."* | 2026-11-28, owner | Built (`a0be587c`, `dab3f7ed`) |
| <a id="OQ-TPF3"></a>[`OQ-TPF3`](#OQ-TPF3) | **Owner ruling:** *"I think something like C. if we detect a flake, it goes for a fix and is disabled so it doesn't block hte current proof. after the fix, we run it again, if it passes, that's good neough. let the fixer decide what to do. if it fails again in a flakey way, hten we run it through the same loop again."* A repair removing an entry passes when the named test passes once (`-count=1`), with no repeat, stress, or `-race` bar in the gate; a later failure repeats the loop. | 2026-11-28, owner | Built (`c9f0203a`, `dab3f7ed`) |
| <a id="OQ-TPF4"></a>[`OQ-TPF4`](#OQ-TPF4) | **Withdrawn by the designer; the owner may reinstate it.** Asked what input fingerprint should bind per-test pass/fail pairs for contradiction detection. Under [`OQ-TPF1`](#OQ-TPF1) nothing is paired; cross-commit pass carryover belongs to [`gate-test-caching.md`](gate-test-caching.md#OQ-GC1). | 2026-11-28, designer | Withdrawn |
| <a id="D-TPF1"></a>`D-TPF1` | **Designer's decision; the owner may overturn this.** Use `go-test:<module>:<pkg>:<TestName>`; attribute only leaf failures; slice per-test output from `go test -json`; drop listed top-level tests before `shards.Assign`; build `-skip` with unparenthesized top-level `\|` and ancestor pruning; declare the list in `go-test-*` `reads`. | 2026-11-28, designer | Built (`a0be587c`) |
| <a id="D-TPF2"></a>`D-TPF2` | **Designer's decision; superseded by [`D-TPF6`](#D-TPF6) and [`D-TPF11`](#D-TPF11).** Earlier reused `sweepDisabledMarkers` and `reconcileDisabledMarker` to file one `flaky-<slug>` item per store marker. Those sweep paths and `EnableStep` retired when store markers migrated to `[gate] disabled_tests`. | 2026-11-30, designer | Superseded (`0a44b113`, `fc7c53e0`) |
| <a id="D-TPF3"></a>`D-TPF3` | **Designer's decision; the owner may overturn this.** Only the trunk proof adds entries to `[gate] disabled_tests`; lane gates, repair checks, and worker runs never do. | 2026-11-28, designer | Built (`dab3f7ed`) |
| <a id="D-TPF4"></a>`D-TPF4` | **Designer's decision; the owner may overturn this.** Any candidate removing entries passes `settleRepairGate` after the fast gate: refuse `goTestAbsent`, `goTestSkipped`, and unreadable lists; run each removed selector once (`-count=1`) and accept on one pass. | 2026-11-28, designer | Built (`c9f0203a`) |
| <a id="D-TPF5"></a>`D-TPF5` | **Designer's decision; superseded by [`OQ-TPF1`](#OQ-TPF1).** Earlier carried store markers and per-test results across a moving tip with `--prior-failed`. The list now travels in the tree and cross-commit pass carryover belongs to [`gate-test-caching.md`](gate-test-caching.md). | 2026-11-28, designer | Superseded |
| <a id="D-TPF6"></a>`D-TPF6` | **Designer's decision; the owner may overturn this.** File one repair job per proof run carrying each disabled selector (or unpinnable red check), its output slice, the proved commit, and first-parent landings since `HeavyRun.BaseSHA`; extend an open job on repeat failures. Uses `fixer-main-<tip12>` on `SeatBuild` until `SeatMechanic` is built. | 2026-11-28, designer | Built (`bfbf21bb`) |
| <a id="D-TPF7"></a>`D-TPF7` | **Designer's decision; the owner may overturn this.** Unpinnable failures (build errors, package panics/early exits, timeouts/deadlocks, stalls) disable nothing in that package: the check fails, the proof is red, `refs/tillr/green` stays put, and stalls/missing tools remain `unknown` or `unavailable`. | 2026-11-28, designer | Built (`dab3f7ed`, `bfbf21bb`) |
| <a id="D-TPF8"></a>`D-TPF8` | **Designer's decision; the owner may overturn this.** Dispatch repair jobs at rank `000` / `repair` priority; expose disabled counts and selectors in `HeavyStatus`, `heavyStatusLine`, `reportHeavyRun`, `tillr-view status`, `GET /api/v1/disabled-tests`, and `TrunkView.tsx` with git-derived age and open-item coverage or `uncovered`. | 2026-11-30, designer | Built (`bfbf21bb`, `06bf3ab4`, `0a44b113`) |
| <a id="D-TPF9"></a>`D-TPF9` | **Designer's decision; the owner may overturn this.** Land one list-only commit on the trunk tip via `tools/tillr-land` under the landing identity with `chore(gate): disable tests that failed the trunk proof of <short-sha>`, `Tillr-Disabled-By: trunk-proof <full-sha>`, and `disable-main-<sha12>`; move `refs/tillr/green` to the proved commit without waiting for the list commit. | 2026-11-28, designer | Built (`dab3f7ed`, `bfbf21bb`) |
| <a id="D-TPF10"></a>`D-TPF10` | **Designer's decision; the owner may overturn this.** Store the list in `[gate] disabled_tests` (default `tillr-disabled-tests.json`; here `tools/gate/disabled-tests.json`), validate it with the `disabled-tests` tree check, migrate legacy store markers once and retire `<results-store>/disabled/`, skip whole-check entries in `tillr-gate`, scope direct `go test` exclusion per package via `tillr-gate disabled-args` in `.justfile`, and union worktree + trunk-tip lists in `tillr-gate go-affected` (including `ComputePackageVerdictDigest`). | 2026-11-30, designer | Built (`a0be587c`, `78706478`, `0a44b113`, `fc7c53e0`) |
| <a id="D-TPF11"></a>`D-TPF11` | **Designer's decision; the owner may overturn this.** `tillr item sync` reads `[gate] disabled_tests` at `HEAD` and queues one `repair-disabled-<hash12>` job per sync for all uncovered selectors; `[push] hold_while_disabled` (default `false`) holds only the `what = "after-post-gate"` push while the proved commit's list is non-empty or unreadable. | 2026-11-30, designer | Built (`7834fc87`, `3c457924`) |
