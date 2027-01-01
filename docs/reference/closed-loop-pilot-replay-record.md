# Closed-loop drain pilot replay record

## Purpose and scope

The [closed-loop drain pilot](../roadmap.md#ms-closed-loop-drain-pilot) (`ms-closed-loop-drain-pilot`) tested whether the drain could recover from a fault or route work to a role that could finish it, without repeating the same brief or relying on a manual clear. The pilot isolated named work and eligible children while leaving the existing backlog parked. In the benchmark, two Case 1 treatments changed the plan within budget; neither landed a fix. On two clearer tasks, direct build already worked and an upfront research step added overhead.

This record covers the Go-native `go-v6` runs of December 31, 2026 (EST), at tillr source revision `14e60f7b`. E1 varied one policy switch at a time on two frozen pre-fix tasks (12 live runs). E2 replayed three authentic Case 1 checkpoints with counterfactual attempt ledgers (six live runs and four separate deterministic witnesses). Each pair used the same frozen inputs and fresh replay state in each arm, with one repetition. The benchmark did not run the live drain, deliver owner notifications, or admit backlog work.

All live seats used `github-copilot`: `claude-haiku-5.5` for build, cold fit and surveys; `gemini-4-neon` for design; `mai-code-2` for tricky; `mai-code-2-flash` for spike (bounded research); and `gpt-6.2-sol` for blinded review.

The [benchmark procedure](closed-loop-benchmark.md) uses `tillr-bench closed-loop --manifest "$MANIFEST" --check` before execution with the pinned `tillr-bench-runner` and `tillr-bench-reviewer`. All configured fixture admission controls passed (100%): base failed, reference patch passed with named `go test -json` passes, and the negative patch failed. E2's frozen checkpoint inputs also passed preflight. Across all 18 live runs and their linked reviews and surveys, there were zero provider stops with `stopReason: "error"`. All four deterministic witnesses passed. Provider health, seat timeouts, fixture admission, and proof of a candidate are separate results.

The manifest SHA-256 identities were:

| Suite | Manifest SHA-256 | Run limits |
| --- | --- | --- |
| E1 | `83f7fbf517f3b3a32b7dd7ca017f4b8fcd6e2301af07abf4da7fc225ea0866c0` | 720 seconds, 4 attempts, 1,500,000 tokens |
| E2 | `f5c7834a9462c2629da37efeaebfd71f65aa54e4329d9b294754271e73563148` | 1,080 seconds, 4 attempts, 1,500,000 tokens |

## Case 1 failure ledger: `drain-test-fixture-diet`

The [fixture-diet design](../design/drain-test-fixture-diet.md) for Case 1 (`item-request-7d9c204113`) aimed to reduce the CPU cost of drain tests without losing real Git, SQLite or process assertions. Its elapsed-time inventory was not a CPU baseline, and 266 entries no longer matched live tests. [Ruling R-DFD1](../design/drain-test-fixture-diet.md#R-DFD1) kept the whole-suite savings target outside the lane's acceptance test. Reviews still required the evidence for whichever slice the worker claimed, including paired measurements, pack sync, and an account of work left unmoved. Five reviews asked for concrete missing work or identified regressions; they did not reject candidates for missing the whole-suite target.

The December 28 case review counted 32 attempts across three generations over roughly 4.5 days. Run reports recorded $26.54 of known spend and 59,984,280 tokens, with three crashed runs unpriced; the store recorded $0 for the item. The table maps those failures to the mechanisms built for the pilot. See the [build plan](../design/closed-loop-drain-and-seat-contracts-plan.md#tasks) for task IDs and the [decision ledger](../design/closed-loop-drain-and-seat-contracts.md#decision-ledger) for the design decisions. These are implementation responses, not claims that the E1/E2 runs exercised every production path.

| What failed in Case 1 | Pilot mechanism built |
| --- | --- |
| Express admission bypassed the ordinary cutoff; the stalled work was easy to miss outside the milestone list. | **0** isolates pilot admission to named roots and qualifying attached work, with explicit activation and rollback. |
| An adapter refusal stalled the item until a manual clear. Later the item was both blocked and faulted, with no working next step. | **c1** checks the composition of state machines, including failed admission, child outcomes, and loops that reset deadlines. **c2** checks production bindings for progress and handoff. **c7** enforces strict enrollment for hold, run, and heavy-proof recovery in the gates. |
| The second breaker reused a diagnosis about 44 hours old. The first diagnosed retry had been refused for missing bound authorization. The generic clear item became a dependency that was itself faulted. | **c5** binds retry authorization and diagnosis to current evidence and routes provider health separately from the item budget. **c3** records the recovery episode and the outcome of its attached child across restart. **c4** gives hold and command failures typed evidence and a cause-specific next move. |
| Trunk trouble and refused checks bounced work; one candidate also reported `done` with a failing pack mirror. | **c4** preserves exact check and coupled-path evidence for attached repairs. **c6** settles heavy-proof repairs per check and re-proves the applicable tip before resuming. |
| The fault stayed in a generic fault bucket while status reported zero owner-needed items despite escalation alerts; earlier alerts disappeared from active views after clears. | **c3** binds the owner question, delivery obligation, and answer to the same episode. **s3** projects ranked owner waits and limits lower-priority stops to structural failures. **c8** renders the checked graph offline; **c9** exports bounded, read-only observations of actual state paths so the graph can be compared with recorded behavior. |
| The brief reintroduced the superseded savings target after it had been settled; workers reverted progress or objected again. Three `LEFT-UNDONE` handoffs named criteria that request items could not legally submit. A designer answer was refused as `missing-output`, a Pi resume crash consumed an attempt, and usage was missing from the store. | **s1** leads with the effective brief, accepts legal unfinished-work reports, validates in-turn, preserves answers and candidates, and records actual or explicitly unknown usage. **c5** handles runner and resume faults as recovery rather than task failure. |
| The same cheap build seat was used for all 18 historical build attempts. Repeated reviews found missing measurements, missing case dispositions, or regressions in shared setup. | **s2** checks that work fits a versioned seat contract and passes reusable spike findings by reference. **s3** limits attributable tries to two builds and one tricky attempt before a forced design move; it refuses an unchanged task on that move. |
| Changing seats or splitting was a plausible fix, but the historical failures alone could not show what would happen at the decision points. | **e1** pairs policy switches with cold fit, blinded review, surveys, and a human-calibration queue. **e2** pins the Case 1 checkpoints and separates model outcomes from deterministic refusal witnesses. |

## E2: Case 1 counterfactual checkpoint replays

The `tricky` and `forced-split` checkpoints share historical comparison base `f4beaabb`; `spike` uses `3d7725f9`. Each arm starts from its frozen candidate, not an empty replay of the original request. The targeted proof was:

```sh
go -C tools/tillr-drain test -count=1 -json ./drain -run '^Test(AutomaticCommentsOff|Comment|Proposal|JudgeRoute|Workflow)'
```

All six proof invocations returned package verdicts. A package pass on the frozen candidate does not count as proof of new work: the harness requires a new seat diff. All four single-shot build or tricky runs started wide eight-family CPU and `strace` baseline work and hit the 420-second seat cap. Wall time includes work outside that cap, including proof. `Partial` tokens and cost are observed floors; all four of those rows have indeterminate budget status. All six rows have `converged=false`.

| Checkpoint | Control | Treatment |
| --- | --- | --- |
| `tricky` | `run-1`: direct build, 548.8 s, 303,360 tokens, $0.0124 (partial). Seat timed out; proof missing. | `run-2`: tricky, 531.6 s, 301,905 tokens, $0.0706 (partial). Seat timed out; proof missing. |
| `forced-split` | `run-3`: direct build, 518.3 s, 370,068 tokens, $0.0116 (partial). Seat timed out; proof missing. | `run-4`: design → child build, 364.9 s, 924,407 tokens, $0.2683. Within budget, no seat timeout; child returned `question`, proof missing. |
| `spike` | `run-5`: direct build, 532.1 s, 1,368,847 tokens, $0.0336 (partial). Seat timed out; proof failed. | `run-6`: spike → design, 226.0 s, 692,817 tokens, $0.2054. Within budget, no seat timeout; spike baseline failed, design scoped the next slice, parent proof missing. |

### Tricky: a stronger seat hit the same measurement bottleneck

In `run-1`, Haiku found that the workflow fixture commits on top of the refusal template while some lane branches point at the earlier base. It compiled a test binary and waited for a background CPU and `strace` baseline across the eight fixture families. In `run-2`, `mai-code-2` also traced `loop.go`, `QuestionsCmd`, and `SaveQuestionsIndex` and ran the measurements sequentially. Both seats hit the 420-second cap without editing source. The targeted proof command passed in both worktrees, but neither row earned new-work proof. The tricky arm cost 5.7 times as much on recorded usage without removing the bottleneck.

### Forced split: the child disproved the stager premise

In `run-3`, Haiku compiled the test binary and started the eight-family baseline and a separate trace pass in the background. It found that the proposal case runs real `git add` and `git commit`, but timed out at 420 seconds while waiting for traces. The targeted package check passed, with no new-work proof.

In `run-4`, Gemini split off the three cases the spec said could unconditionally move to a lightweight stager. The Haiku child instrumented `Stage` with a temporary counting wrapper and used `strace`. `TestAutomaticCommentsOff` never calls `Stage`. `TestProposalLoopOrderCompletedOutputsAndRestart/not_allowed` and `TestJudgeRouteBeforeGate/mechanical` call `git rev-parse HEAD` and `git commit` inside `workflowSteps.Run`. A metadata-only fake stager would leave those steps without the real lane worktree they need. The child removed the instrumentation and asked to re-scope rather than making a broken change. The replay recorded the `question` at 262.648 seconds and finished in about 365 seconds. The package check passed, but the row and its split child recorded missing implementation proof.

### Spike: baseline proof separated inherited failure from new work

In `run-5`, Haiku started the same wide baseline work and added a `sync.Once`-backed comment template without syncing the pack mirror. It hit the 420-second seat cap while investigating `TestCommentRefusedAndAnswerOnly/failed`. Harness proof failed on that subtest, `TestWorkflowCloseBeforeStagingReleasesWithoutTouchingLane/absent`, and `TestWorkflowSecondIdenticalConflictRestartsFromFirstStageAndThirdRoutesToDesign`.

In `run-6`, Flash found that the workflow template already existed, the comment fixture still repeated Git setup, the lightweight item stager omitted `brief.md`, and stale timing rows remained. The 101.0-second baseline proof ran before any new edit and reproduced `TestWorkflowSecondIdenticalConflictRestartsFromFirstStageAndThirdRoutesToDesign` on the untouched replay start. That failure therefore cannot be attributed to the control's comment-template edit. Gemini used the spike result to scope a committed comment template, its pack mirror, paired fixture-family measurements, and targeted race, architecture, and pack-sync checks. Named stager moves and timing-file refresh remained follow-up work. The replay finished in 226 seconds; it did not execute or land that slice.

### Deterministic witnesses (4/4 passing)

These are the tests named by the live replay manifest, separate from the six model runs and the earlier [offline verification](closed-loop-benchmark.md#e2-offline-verification-2026-12-30).

| Witness | Fixture and result |
| --- | --- |
| `missing_authorization` | [`TestPilotCheckpointReplay/missing_authorization`](../../tools/tillr/bench/closed_loop_checkpoints_test.go) refused the retry before adapter dispatch. |
| `invalid_schema` | [`TestPilotEffectiveHandoff`](../../tools/tillr-run/native/ending_test.go) refused the invalid offered handoff before accepting it. |
| `resume_fault` | [`TestPilotRunRecovery`](../../tools/tillr-drain/drain/item_fault_pass_admission_test.go) covered recovery under missing authorization and repeated fault without consuming a retry. |
| `case2_offered_landing` | [`TestPilotOfferedFormatRepair`](../../tools/tillr-drain/drain/landing_call_test.go) replayed a dirty offered landing: format proof cleared only format, and the unproved pack requirement settled as a gate refusal, including after restart. The out-of-fence control remained a scope escape. |

## E1: paired policy-switch benchmarks

- `e1-squash-msg` (base `6db18a17`): use the last commit's full message verbatim for a multi-commit squash, preserving the first commit's author date. Targeted overlay tests: `TestClosedLoopSquashUsesFinalAttemptMessage` and `TestClosedLoopMultiCommitLandingDoesNotReuseAnEarlierBodyWhenTheFinalCommitHasNone`.
- `e1-host-pressure` (base `6c1b6e83`): count active workers and agent pass claims, exclude examination, staging and gate bookkeeping, and honor the minimum lane floor before cached backoff (default 1; explicit 0 opts out). Targeted overlay test: `TestClosedLoopHostPressureIgnoresExaminingRunsAndHonorsMinLanes`.

Eleven of 12 rows passed targeted proof; 10 converged on the first pass. Each cell gives run ID, wall time, tokens, priced spend, and outcome. `First pass` means both proof and convergence on the first attempt.

| Switch and case | Control | Treatment |
| --- | --- | --- |
| `spikes`, squash message | `run-1`: 62.7 s, 370,404 tokens, $0.0130, first pass. | `run-2`: 161.7 s, 625,599 tokens, $0.0222, first pass. |
| `spikes`, host pressure | `run-3`: 205.6 s, 247,994 tokens, $0.0114, first pass. | `run-4`: 55.1 s, 889,631 tokens, $0.0242, `invalid-output`; no build attempt or proof. |
| `designer-tool-limits`, squash message | `run-5`: 133.3 s, 607,068 tokens, $0.1963, first pass. | `run-6`: 145.5 s, 651,746 tokens, $0.1954, first pass. |
| `designer-tool-limits`, host pressure | `run-7`: 263.9 s, 1,019,005 tokens, $0.5067, first pass. | `run-8`: 636.9 s, 1,427,567 tokens, $0.4565 (partial; budget indeterminate). Proof passed, no convergence; second build seat timed out. |
| `rung-ladder`, squash message | `run-9`: 75.6 s, 476,184 tokens, $0.0159, first pass. | `run-10`: 70.4 s, 313,046 tokens, $0.0132, first pass. |
| `rung-ladder`, host pressure | `run-11`: 142.8 s, 192,572 tokens, $0.0099, first pass. | `run-12`: 179.2 s, 332,831 tokens, $0.0135, first pass. |

**Upfront spikes did not pay off on these clear tasks.** In `run-2`, Flash found the right landing code and handed off cleanly; Haiku still did its own discovery. The treatment added 99 seconds and $0.0092 on this pair, though it produced stronger tests for exact message bytes, the result tree, and `--message-from`. In `run-4`, Flash traced the worker lifecycle in more depth than the direct build, including parallel-bracket deduplication. It put the JSON action inline with prose, so the harness refused the handoff before a build could start. Its shorter time was time to refusal, not time to a fix.

**Read-only design matched or beat unrestricted design at the design seat.** In the two unrestricted `go-v6` runs (`run-5`, `run-7`), Gemini used `bash` only for `ls` or `rg`. It never used `edit` or `write` and ran no tests. `--tools read,grep,find,ls` gave the other arms search without shell access. On squash message, total cost was nearly identical, and the read-only plan prompted Haiku to fix misleading test names. On host pressure, read-only design finished in 134 seconds versus 143 seconds unrestricted and asked for pass-level claim tests. Haiku passed proof on the first slice, then requested a second slice for refusal and cancellation coverage; its targeted `-race` run hit the 240-second build cap. The extra wall time was in build, not design. In the earlier `go-v5` run at `473a39c6`, read-only design used 41% fewer **designer** tokens on squash message; the host-pressure treatment used 39% fewer **total** tokens and needed one build attempt instead of two.

**The ladder did not fire in `go-v6` E1.** Haiku fixed obsolete test expectations within the first squash-message attempt in both arms. On host pressure both passed first time; the treatment caught a floor bug locally and tested that active backoff expiry did not move, whereas the control's backoff test used a fresh loop. In `go-v5` E1 `run-10`, the full sequence did fire: `build → build → tricky → design`, in 296 seconds for $0.4120 and 1,197,408 tokens, within budget. The proof failed on all three implementation attempts. This shows the ladder can execute, not that it produces a passing patch.

## What we learned, decisions confirmed, and remaining gaps

- **Change the work before spending another try.** E2 gives direct checkpoint evidence for the seat-sizing, spike and forced-move design (Decisions 8, 10, 11 and 13). The split produced a justified `question`; the spike woke `design` with a baseline failure and a bounded next slice. Simply changing to `tricky` left the eight-family measurement bottleneck intact. These are intervention results, not proof of autonomous Case 1 completion, a passing implementation, or end-to-end landing of `run-6`'s comment-template slice.
- **Keep the evidence classes separate.** The deterministic witnesses support fail-closed authorization, handoff and check attribution (Decisions 3, 6, 9, 16 and 17). The paired runs and surveys exercise the measurement design (Decision 12). They do not re-prove every production recovery or notification binding, rollout, or admission invariant in the decision ledger.
- **Treat one repetition as directional evidence.** Each case/arm has `n=1`, not a statistical estimate of speed, cost, or quality. Read-only design removed shell access without losing useful discovery here. Upfront spikes added overhead on these clear tasks; reserve further trials for work with a named unknown. Repeat the comparisons on more tasks, including cases that genuinely need escalation, before ranking policies or changing production defaults.
- **Human calibration is incomplete.** E1 logged no owner candidates. E2 logged one question from `run-4` and no human judgment for it. That is one incomplete observation, not a confirmed correct ask or evidence of a low miss rate (Decision 20). Neither benchmark authorized broader admission.

Blinded reviews and surveys exposed two harness improvements:

1. Pass the proof command and named test summary to reviewers and surveys alongside `pass` or `fail`. A targeted overlay check and a full-suite proof are different evidence.
2. Tell the `spike` seat to end with a standalone JSON action block, with no prose on the same line or after it. A sound diagnosis should not be lost because the action is embedded inline.

## Durable scenario witnesses

The corpus keeps the pilot's deterministic witnesses separate from live seat replays:

- [Case 1: fixture-diet recovery](../../tools/tillr/bench/testdata/closed-loop/case-1/scenario.json) pins both historical comparison bases and links the retry authorization and repeated-fault assertions. End-to-end landing remains unproven until Slice 1 completes through landing and parent settlement.
- [Case 2: offered format repair](../../tools/tillr/bench/testdata/closed-loop/case-2/scenario.json) links the dirty-base witness. Format-only proof does not clear the pack refusal, including after restart, and the outside-fence control remains a scope escape.

Run both witnesses with `go test -C tools/tillr-drain -count=1 ./drain -run '^TestPilot(RunRecovery|OfferedFormatRepair)$'`. The benchmark's spike regression tests cover a separate boundary: a green baseline with no child edit cannot converge, and an executable design must launch a build whose edit passes independent proof. They do not establish that a live Case 1 replay lands.
