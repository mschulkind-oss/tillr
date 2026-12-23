---
title: "Gate check rules - a red is read once, a check asserts what was recorded, a set-aside check is named and counted"
status: accepted
stage: CURRENT
verified: 2026-11-24
covers:
  - tools/tillr-gate/run.go
  - tools/tillr-gate/gate.go
  - tools/tillr-gate/enable.go
  - tools/tillr/checkresult/classify.go
  - tools/tillr-drain/drain/flaky_repair.go
  - tools/tillr-drain/drain/gate_stall.go
  - tools/gate/elapsed_time.go
  - tools/gate-timing-declarations.json
  - tools/gate/change_common.go
  - tools/gate/checks/citations.json
  - tools/gate/provenance.go
  - tools/gate/provenance.sh
  - tools/gate/provenance.awk
  - tools/gate/checks/provenance.json
tags: [gate, checks, flake, timing, quarantine, reference]
summary: "Three standing rules for the gate's checks, each with the code that enforces it today: a failed check is diagnosed from its one run and never re-run to see whether it passes; a check asserts counts, orders and equalities over what the product recorded and never an elapsed duration; and a check set aside from the verdict is narrow, carries the item that repairs it, applies only to the inputs it was recorded against, and is counted apart from passes. A fourth rule covers documents: a commit cited as evidence is reachable from the head, is an upstream pin, or is marked unlanded."
---

# Gate check rules

**Status:** Source-verified 2026-11-24 against the tree.
UNMEASURED: this reference was written by reading the code, not by observing a gate run.

**The gate** is the program that decides whether a change may land: `tillr-gate`
([`tools/tillr-gate`](../../tools/tillr-gate/README.md)), running the checks declared one file
each under `tools/gate/checks/`, together with the Go test suites. A **check** is one step the
gate runs, such as a test suite, a build or a guard over the tree. A check is **red** when it
ran and failed, which is a verdict about the change. This page holds the rules for what a
check may assert and for what a red means. How a red candidate travels back to its worker is
the dispatch side's subject, in
[landing principle 11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out).

| Component | Lives in |
| :--- | :--- |
| Running a check once, and the log its verdict names | `tools/tillr-gate/run.go` (`runPlanChecks`, `runCheck`, `VerdictCheck.LogRef`), `tools/tillr-gate/gate.go` (`RunGate`, `writeTriage`) |
| The timing rule and its scan | `tools/gate/elapsed_time.go` (`tools/gate/repo-gate elapsed-time`), declared in `tools/gate/checks/elapsed-time.json` |
| Recorded exceptions to the timing rule | `tools/gate-timing-declarations.json` |
| Disabling a failed proof test or whole check, and re-enabling it | `tools/tillr/disabledtests/` (`[gate] disabled_tests`), `tools/gate/disabled-tests.json`, `tools/tillr/checkresult/classify.go` (`Classify`), `tools/tillr-gate/enable.go`, `tools/tillr-drain/drain/fixer_gate.go` (`settleRepairGate`), `tools/tillr-drain/drain/heavy_revert.go` (`landDisabledTests`), `tools/tillr-item/item/` (`tillr item sync`) |

---

## A red is read once, never re-run

**There is no automatic retry of a red gate.** A person who gets a red does not blindly run
it again; they read the failure and decide whose failure it is. The gate does the same. A
failed check costs exactly one run of that check. The verdict record names, for each check,
the file that holds that run's own output (`log_ref`), so a red is read from the run that
produced it. When the gate is one named program, `tillr-gate` also writes a bounded **triage**
*(the code's name for the file)*: the program's own status lines and the tail of its output,
headed by what ran, where, how it ended and where the whole output is.

A re-run that passes says only that something differed between two runs. It cannot say what,
so it turns one unexplained red into an equally unexplained pass.

**Retry with a budget is rejected as a design.** A budget (a fixed number of permitted
re-runs) does not distinguish a flaky test from a real failure. It spends re-runs on both,
which delays the repair of the real failures and absorbs the flaky ones, and each absorbed
flake raises the rate of red the next budget is tuned against. A budget turns a failure
nobody can attribute into a failure everybody tolerates. A retry in the gate is an assertion
that the first red meant nothing.

Two related rules follow.

- **A flake is a defect.** A **flake** is a test that fails on some runs and passes on others
  with no change to the code. A later pass never erases the red that came before it.
- **"Flaky" is a finding that needs evidence, not the default for an unexplained red.** It is
  the one explanation that clears a change cheaply, so it is the one an agent under pressure
  to proceed reaches for first.

The person or agent repairing a red may run the one failing file, or one named case in it, as
often as needed to find the cause. That is diagnosis, not a verdict, and it does not run the
gate or the whole suite.

> [!NOTE]
> **A check that did not answer was not judged.** A check whose process was killed by a signal,
> or could not be started, is recorded as `error`: nothing was judged, and the candidate is
> neither passed nor failed. A check that stops making progress is ended by the gate's watchdog
> and recorded as `stalled` (exit 6), which is also not a verdict. The drain gates that same
> head once more after the first stall, with fewer gates in flight, and holds the item as
> `gate-stalled` on the second. That is not a re-run of a red: a process that did not answer
> produced no verdict to re-test.

## A check asserts what was recorded, never elapsed time

An assertion on elapsed time measures the machine and not the code, so its verdict depends on
what else was running. The standing rule has four parts.

1. A check may assert **counts, orderings and equalities over recorded observables**: the
   fields, rows and sequences the product itself writes.
2. **Elapsed durations are diagnostics, never pass or fail.** A duration may be printed
   beside a count assertion; it may not be the assertion.
3. **A deadline is for liveness, not correctness.** A wait may fail only on "this never
   happened", with a bound far past the expected time, so that reaching it never means "this
   happened slowly".
4. If a behavior has no recorded observable, the fix is to record one in the product, as one
   added field. It is not to time the behavior from outside. A case for which even that is
   impossible leaves the gate for a benchmark, where duration is the subject.

Savings in gate time are never bought by checking less: not by dropping a check from the
plan, widening a bound until it passes, turning an assertion into a diagnostic with no
recorded-observable assertion left in its place, or adding a retry. A "temporary" duration
assertion is refused like any other.

The scan that enforces part 2 looks for one shape: a wall-clock difference (now minus a start
taken before the work) compared to a bound. A wait against an absolute deadline is not that
shape, and part 3 permits it. Every existing hit is recorded in the declarations file with a
kind, a reason and its repair. A hit with no declaration fails the gate, and so does a
declaration that matches no hit, because a declaration that outlives its defect only
silences the scan.

## A check set aside from the verdict is narrow, ticketed and counted

A check may stop counting toward the verdict while it stays in the tree only under a record
that says which check, on what evidence, and which item repairs it. Setting a check aside is
never a verdict that it passes.

The one mechanism that does this is the **tracked disabled list**, defined in
[the gate design](./gate.md#a-contradicted-check-is-disabled): under the owner's 2026-11-28
rulings ([`OQ-TPF1`](./trunk-proof-per-test-flaky-judgment.md#OQ-TPF1): `"say any failed test on the trunk gets disbaled always withot any rerun, and sent to a generic mechanic/fixer agent"`, `"yes, absolutely the disalbed test lives in the repo. as little as possible should 'only live in the store'"`, `"treat as green, yes"`), any test that fails once in the trunk proof is disabled at once without a contradiction step or rerun, and the rest of the suite decides the proof.

- **It is narrow.** Entries live in the repository's tracked JSON file set by `[gate] disabled_tests`
  in `.tillr.toml` (`tools/gate/disabled-tests.json` here), at leaf subtest granularity
  (`go-test:<module>:<pkg>:<Parent>/<Sub>`, widening to `<Parent>` only when `<Parent>` fails
  outside subtests; [`OQ-TPF2`](./trunk-proof-per-test-flaky-judgment.md#OQ-TPF2) option A,
  2026-11-28) or as a whole check id. `tillr-gate shards`, `tillr-gate go-affected`, and
  `tillr-gate disabled-args` exclude listed Go tests, and `tillr-gate` skips listed whole checks.
- **It carries the item that repairs it.** Each proof run with disabled tests or an unpinnable
  failure files one repair job (`fixer-main-<tip12>` in `tools/tillr-drain` until `SeatMechanic`
  is built), and `tillr item sync` queues one `repair-disabled-*` job for every uncovered entry
  at `HEAD` (`"this also means that a tillr sync should find disabled tests and queue them for fixing I think"`,
  2026-11-28). A candidate that removes entries passes `settleRepairGate` (refusing absent or
  skipped tests, and accepting on one passing run with `-count=1`;
  [`OQ-TPF3`](./trunk-proof-per-test-flaky-judgment.md#OQ-TPF3), 2026-11-28:
  `"after the fix, we run it again, if it passes, that's good neough"`). `tillr-gate enable --check <selector>`
  removes an entry from a worktree's tracked list.
- **It lapses only when an entry is removed.** An entry in `[gate] disabled_tests` stays
  disabled across commits until a passing repair (or a person) removes it from the list; it is
  not bound to a test file's git blob id and never lapses automatically when a file changes. If a
  re-enabled test fails again in a later proof, it goes round the same loop again.
- **It is named and counted in every gate report, apart from passes.** A disabled check or test
  is reported as `disabled`, never `pass`. The run summary counts passed, remembered, unavailable,
  disabled and failed checks separately. While the proved commit counts as green everywhere
  (unless `[push] hold_while_disabled` is enabled), the listed test itself is never counted as
  green.
- **"Could not answer" is not a classification of failure.** A check that could not run at
  all, because a tool or a declared machine resource is missing, or a package binary that panics
  or times out before reporting every test, is reported as `unavailable`, `error`, or a red
  check, and is never disabled.

**Single named Go tests and leaf subtests** use the same tracked disabled list (`[gate] disabled_tests`),
validated by the `disabled-tests` tree check (`tools/gate/checks/disabled-tests.json`). The
classifier still reads a check reported with the word `QUARANTINED` as `unavailable`, never as a pass.

A check whose result depends on what runs beside it is repaired at its cause, not isolated.

## A check declares the stripped tools it runs

`checkEnv` in `tools/tillr-gate/run.go` removes `uvx` from a check's `PATH` unless `"uvx"`
is listed in the `"tools"` array of its check declaration file. When a check's command
names a stripped tool it did not declare, or fails to start or exits reporting that
executable missing, the gate reports `tool not declared` (exit 4, `error`), naming the
missing tool and the `"tools"` key.

## A cited commit is reachable, or marked

The `citations` check holds a fourth rule, for documents instead of test code: a commit a
document cites as evidence must be history the reader can reach from the checked head. An
**upstream pin** is a cited commit reachable from a ref that carries a dependency's history; it
need not be an ancestor of this repository's head. **Unlanded** means a repository change the
checked head does not contain; the line marker `[unlanded]` makes that visible to a reader.

`unreachableCitations` in `tools/gate/change_common.go` judges the lines a change adds
to tracked Markdown between a caller-supplied base and head. It reads the committed document,
never a dirty working copy, and takes fence membership from the whole document. For each
lowercase hexadecimal token on an added line:

1. A line inside a fenced block, and a line carrying `[unlanded]`, is exempt. The marker exempts
   the whole line.
2. A token already present anywhere in the document's base version is exempt, so reflowing
   prose makes no new claim.
3. A token that does not resolve locally to a commit is not judged. A dependency's commit and a
   hexadecimal identifier look alike, and failing to resolve is not evidence of an unlanded
   commit.
4. A resolved commit passes when it is an ancestor of the head, or when a ref that contains it
   is an upstream ref (`reachable_from_upstream`): a branch under `patch/`, local,
   published or remote-tracking; a tracking ref of the remote named `upstream`; or any tag.
5. Anything else is reported with the document, line and token, and the report asks for
   `[unlanded]` when the citation is intended.

The check judges added lines only. It does not certify citations already in the tree, and an
unresolved token that passes is no proof the commit exists elsewhere. It never fetches and does
not validate who owns a remote or whether a tag is signed. A lane branch, local or published
under the origin remote, is not an upstream ref.

> [!WARNING]
> Do not rename a lane ref to obtain the upstream exemption. Mark the line `[unlanded]`.

To run it alone: `tools/gate/repo-gate citations BASE HEAD`. It exits 0 with no finding,
1 with findings and 4 when it cannot judge, such as a missing revision or a base that is not an
ancestor of the head. `TestCitationsMarkersFencesAndUpstreamPins` in
`tools/gate/change_checks_test.go` holds the lane-only, marker, fence and upstream cases;
it does not exercise every accepted ref prefix.

## What enforces each rule today

| Rule | Enforced by |
| :--- | :--- |
| A failed check is run once and read from its own output | `runPlanChecks` and `runCheck` in `tools/tillr-gate/run.go` run each planned check once and record its `log_ref`; `RunGate` and `writeTriage` in `tools/tillr-gate/gate.go` do the same for a named gate program |
| A check that did not answer is not judged, and a stall is gated once more | `gateResult` in `tools/tillr-gate/gate.go`, the watchdog in `tools/tillr-gate/watchdog.go`, and `tools/tillr-drain/drain/gate_stall.go` |
| A red candidate goes back to its worker with the failure named, with no wait and no count | `tools/tillr-drain`, described under [landing principle 11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) |
| No check asserts elapsed time | `tools/gate/elapsed_time.go`, for the test files a change adds or edits. A scan of the whole test corpus is not enforced by code |
| An existing timing assertion is declared with its reason and repair | The same check, against `tools/gate-timing-declarations.json`; a declaration that matches no hit fails it |
| A deadline's bound is far past expectation; a missing observable is recorded in the product | Not enforced by code. These are review rules |
| A test that fails in the trunk proof is disabled at once in the tracked list | `TILLR_GO_SHARDS_DISABLE_FAILED_OUT` in `tools/tillr-gate/shards`, `landDisabledTests` in `tools/tillr-drain/drain/heavy_revert.go`, `tools/tillr/disabledtests`, and `tools/gate/checks/disabled-tests.json` |
| Every disabled entry has a repair job, verified on one pass when removed | `tools/tillr-drain/internal/mechanicjob` (`fixer-main-<tip12>` until `SeatMechanic` is built), `tillr item sync` in `tools/tillr-item/item/` (`repair-disabled-*`), and `settleRepairGate` in `tools/tillr-drain/drain/fixer_gate.go` |
| A check declares stripped tools (`uvx`) under `"tools"` | `checkEnvWithStripped` and `runCheckWithPriorFail` in `tools/tillr-gate/run.go` |
| A commit cited on an added Markdown line is reachable, an upstream pin, or marked `[unlanded]` | `unreachableCitations` in `tools/gate/change_common.go`, declared by `tools/gate/checks/citations.json` |
| An added Decision Ledger row that credits the owner carries a quotation and an ISO date; a question closed or answered carries the same; "Needs your ruling: None" discloses designer's decisions | The fast check declared by `tools/gate/checks/provenance.json` runs `tools/gate/provenance.sh` and `tools/gate/provenance.awk`, held by `TestProvenanceDeclMatchesAllRules` in `tools/gate/provenance_test.go`; `provenanceFindings` in `tools/gate/provenance.go` and `TestProvenanceCheck*` in `tools/gate/change_checks_test.go` retain the Go implementation and behavioral coverage |
| A disabled check is reported and counted apart from passes | `writeRunSummary` in `tools/tillr-gate`, held by `TestDisabledCheckExcludedFromPassAndFailCountsAndListedAsDisabled` |
| A set-aside of single named cases is narrow, ticketed and lapses only on removal | `tools/tillr/disabledtests`, `tools/gate/checks/disabled-tests.json`, `tools/tillr-gate/shards`, `tools/tillr-gate/goaffected`, and `tools/tillr-gate/disabled_args.go` |

## Current values

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Kinds a timing declaration may carry | `liveness`, `backlog` | `tools/gate/elapsed_time.go` (`parseTimingDeclarations`) |
| Result words that are not a verdict on the candidate | `error`, `stalled`, `unavailable`, `disabled`, `over-budget` | `tools/tillr-gate/run.go` |
| Prefix of a filed repair item for a disabled entry | `fixer-main-` (proof), `repair-disabled-` (`tillr item sync`); legacy `flaky-` for pre-existing open items | `tools/tillr-drain/drain/heavy_revert.go`, `tools/tillr-item/item/`, `tools/tillr-drain/drain/flaky_repair.go` (`FlakyRepairPrefix`) |
