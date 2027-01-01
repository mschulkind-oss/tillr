# Closed-loop benchmark

`tillr-bench closed-loop` compares seat contracts against replay records. It does
not run the drain, deliver owner prompts, or change consultation policy. Use only
trusted offline adapters: the program isolates replay state, not executables.
A runner must simulate asks and cords and honor the frozen treatment and limits.
Use a separate reviewer executable with no access to runner logs or arm labels.
Do not use live treatment adapters before the seat contracts and rung ladder are
available.

For the live E1 comparisons and Case 1 checkpoint outcomes, see the
[closed-loop drain pilot replay record](closed-loop-pilot-replay-record.md).

## Freeze and run

Use `tillr-bench freeze` to create each case. Copy `base_sha` from its `inputs/`
and `inputs_sha256` from its sibling `inputs.sha256`. For an older frozen
record, regenerate it or compute the digest with `bench.ClosedLoopInputsDigest`.
The old run request and sealed results are not used. The brief, fence, optional
conflict context and base bundle are the common inputs to both arms.

Write a version 1 JSON manifest with these fields:

| Field | Value |
| --- | --- |
| `version` | `1` |
| `records` | Path to the frozen records, relative to the manifest or absolute |
| `contract_id`, `contract` | Versioned seat contract identity and text |
| `model` | Exact model and revision to use in both arms |
| `runner_id`, `reviewer_id` | Distinct executable SHA-256 digests (`sha256sum`) |
| `limits` | `timeout_ms`, `max_attempts`, `max_tokens` (all positive) |
| `sample_rule`, `repetitions` | How cases were selected and how many times every pair runs |
| `rubric` | Independent criteria for scope, evidence and retained behavior |
| `cases` | Entries with `id`, `project`, `base_sha`, `inputs_sha256`, optional `public_codes` and `admission` |
| `comparisons` | Entries with `switch`, `control_policy`, `treatment_policy` |

The switches are `spikes`, `designer-tool-limits` and `rung-ladder`. Each entry
runs off versus on for only that switch. For `rung-ladder`, off means the existing
retry policy. The other conditions must stay fixed by the adapter. Each policy
identity should name its exact effective version. `public_codes` lists the
approved candidate IDs, choices and bounded-default evidence codes for the case;
use descriptive, non-secret codes so the owner can relate them to the timeline.
Never put prompt text, credentials or customer data in the codes.

```sh
tillr-bench closed-loop --manifest manifest.json --check
umask 077
tillr-bench closed-loop --manifest manifest.json --runner /path/to/runner \
  --reviewer /path/to/reviewer > results.json
```

Check verifies pinned inputs and prints the manifest SHA-256 without running an
adapter. If a case configures admission, check also runs that case’s proof controls. Execution verifies the executable digests and snapshots the case inputs
before predictions. Both arms get a fresh non-landing store, worktree and
session per repetition. The report includes every scheduled row; a missing
measurement is not zero. The first-pass denominator includes invalid outputs,
timeouts and other failed runs. Keep the command, date, manifest and full report
together when publishing evidence. Review briefs, artifact patches and free-text
responses for sensitive data before sharing them outside the benchmark.

## Fixture admission

Before spending model tokens, check that the proof distinguishes the desired fix
from the original behavior. A case can opt in by adding this object:

```json
{
  "admission": {
    "proof_cmd": ["go", "test", "-count=1", "-json", "./example", "-run", "^TestRegression$"],
    "reference_patch": "proof/reference.patch",
    "negative_patch": "proof/negative.patch"
  }
}
```

Keep the patches under `<records>/<id>/inputs/` and compute `inputs_sha256`
with `bench.ClosedLoopAdmissionInputsDigest`. Cases without admission retain
the existing digest and do not run proof during check. The patch paths are
relative to `inputs/`; `negative_patch` is optional.

Each control runs in a fresh clone of the frozen `base` ref, with the command's
working directory at the repository root. The base must fail, the reference
patch must pass, and the negative patch, if supplied, must fail. `go test -json`
needs at least one named test pass and no failures for the reference to pass.
For a wrapper that writes Go test JSON, set `go_test_json: true`. Other commands
are judged by exit status; use a counted proof when you need to rule out a
zero-test success. Keep proof commands trusted: check runs them without a
model, not inside a security sandbox. Both `--check` and benchmark execution
refuse an inadmissible case before any adapter runs.

## Go adapters

Build the two adapters as separate executables. Freeze their distinct SHA-256
values as `runner_id` and `reviewer_id` in the manifest, then pass the same
executables as `--runner` and `--reviewer`:

```sh
adapter_dir=$(mktemp -d)
go -C tools/tillr build -o "$adapter_dir/tillr-bench-runner" ./cmd/tillr-bench-runner
go -C tools/tillr build -o "$adapter_dir/tillr-bench-reviewer" ./cmd/tillr-bench-reviewer
sha256sum "$adapter_dir/tillr-bench-runner" "$adapter_dir/tillr-bench-reviewer"
tillr-bench closed-loop --manifest manifest.json \
  --runner "$adapter_dir/tillr-bench-runner" --reviewer "$adapter_dir/tillr-bench-reviewer"
```

The adapters find `pi` on `PATH` unless `TILLR_BENCH_PI` names an alternate
binary. The runner uses the manifest model for run seats. Optional overrides
are `TILLR_BENCH_MODEL_TRICKY`, `TILLR_BENCH_MODEL_DESIGN`, and
`TILLR_BENCH_MODEL_SPIKE`. `TILLR_BENCH_MODEL_COLD_FIT` configures cold fit and
also overrides the survey model; `TILLR_BENCH_MODEL_REVIEW` configures the
independent reviewer. Keep the effective settings fixed and record them with
the benchmark. The executable digests do not pin environment overrides.

Run seats default to 180 seconds for design, 180 seconds for build and tricky,
and 90 seconds for spike. Override the caps with positive integer seconds in
`TILLR_BENCH_DESIGN_TIMEOUT_SEC`, `TILLR_BENCH_BUILD_TIMEOUT_SEC`, and
`TILLR_BENCH_SPIKE_TIMEOUT_SEC`, respectively. Each proof command defaults to
180 seconds; override it with positive integer seconds in
`TILLR_BENCH_PROOF_TIMEOUT_SEC`. The run deadline can still cut seats and proofs
shorter.

Set `TILLR_BENCH_ARCHIVE_DIR` to a fresh directory outside the replay worktrees
to keep raw Pi sessions, prompts, answers, process logs, seat timing and exit
status, diffs, and proof commands and output. Run seats are under
`<run_id>/<number>-<role>/`, surveys under `<run_id>/survey/`, and cold-fit seats
under `cold-fit/` (before run IDs are assigned). The reviewer keeps its session
and answer under `reviews/<review_id>/`, using `TILLR_BENCH_REVIEW_ARCHIVE_DIR`
if set and otherwise `TILLR_BENCH_ARCHIVE_DIR`. These artifacts may contain
private task data; keep them separate from shared benchmark reports.

The Go runner uses the case's `admission.proof_cmd` when present. Otherwise set
`TILLR_BENCH_PROOF_CMD` to a JSON array of executable and arguments, such as
`["go", "test", "-count=1", "-json", "./example"]`. There is no implicit shell.
The reviewer runs in an empty directory with no Pi tools and receives only the
blind quality packet. Use these adapters only for trusted offline replays; tool
selection and disposable worktrees are not a system sandbox.

The runner stops launching seats when measured tokens reach `max_tokens`.
A seat already running can go over that limit before Pi persists its usage.
When a seat times out, the runner keeps any measured token and cost floors,
checks any build edit it can still prove, and does not hand off an unfinished
plan. A terminal provider error is not a successful seat, even if Pi exits 0.

## Offline adapter protocol

Each invocation reads one JSON object on stdin (`version`, `phase`, `input`) and
writes one JSON object to stdout. See the source types named below for the exact
fields. Do not embed raw transcripts or an owner label in a response. The
wall-time limit is enforced per invocation; the runner must enforce attempt and
token limits during execution, not only report them afterwards.

Use `usage.status: "partial"` to report any measured token and cost floors
from interrupted work. An omitted status remains valid in version 1. Each row
reports `budget_status` separately from its run status: `exceeded` means the
reported tokens are already over `max_tokens`; `within` requires a measured
(or legacy unqualified) total at or below the limit; `indeterminate` means no
usable total or over-limit floor was reported. An over-limit report is not
`invalid-output` and does not by itself suppress proof or independent review.
Set `seat_timeout: true` when a seat times out but the runner can still return
an observation. This flag is separate from the run's `timeout`.

| Phase | Input | Output |
| --- | --- | --- |
| `cold-fit` (runner) | `ColdFitInput`: contract and task, no arm or outcome | `{"fit":"..."}` |
| `run` (runner) | `ClosedLoopRunInput`: local replay paths, shared inputs, one switch and optional `proof_cmd` / `go_test_json` | `ClosedLoopObservation`, echoing `run_id` |
| `quality` (reviewer) | `ClosedLoopReviewInput`: opaque ID, task, rubric, patch and proof status | `ClosedLoopQuality`, echoing `review_id` |
| `survey` (runner) | `run` and already collected `outcome` | `ClosedLoopSurvey`, echoing `run_id` |

Review and survey start after the run outcomes are fixed. Quality review is
blinded and sent in opaque-ID order, though patches may themselves reveal the
arm. Failed or unavailable quality reviews remain null; missing surveys do not
alter the outcomes. Return a structured invalid or timeout observation before
the hard deadline when known attempts, usage or candidate evidence can still be
reported. If the adapter is killed or cannot produce valid JSON, the row records
that failure with unknown measurements.

## Owner calibration

The `owner_queue` is a local review packet, not a notification or live decision
request. It includes questions and cord pulls, including those for which no ask
was made. Use the row's case timeline, candidate time, rank, choices and evidence
to review both asked and defaulted candidates. The operator supplies a separate
JSON file with `version`, `manifest_sha256` and `started_at` copied from the
report, `owner` identifying the human reviewer, and `judgments`. Each judgment
has `run_id`, `candidate_id`, `label` (`should-have-asked`, `bounded-default`, or
`ask-earlier`), and a nonempty `rationale`.

```sh
tillr-bench closed-loop --report results.json --owner-review human.json > reviewed.json
```

The operator attests that the file came from the human owner; attribution is not
authentication. Agent surveys are never a source of judgments. A second judgment
for the same candidate is refused; later imports can fill outstanding judgments.
By effective policy and project, the report counts false positives (asked when
a default was preferred), misses (defaulted when an ask was preferred), late
asks (asked but should have asked earlier), and incomplete judgments (no human
review yet). No policy is tuned by importing these labels.

## Case 1 checkpoint replay

For the full pilot, use the same version 1 format with exactly three cases:
`checkpoint.kind` is `tricky`, `forced-split`, or `spike`, once each. These are
the three decisions in the [Case 1 replay design](../design/closed-loop-drain-and-seat-contracts.md#replays-test-the-contract-before-the-backlog-is-admitted),
not three policy switches. In addition to the common fields, put `candidate_sha`
and `amendment_sha256` in each case's `checkpoint` object. The latter is the
SHA-256 of the effective, amended `brief.md` bytes, not the raw user request.
Use the [R-DFD1 ruling](../design/drain-test-fixture-diet.md#R-DFD1) when
freezing that brief.

Under each `<records>/<id>/inputs/` put:

| File | Contents |
| --- | --- |
| `base_sha` | Original comparison base; must match the manifest |
| `brief.md` | Effective spec at that checkpoint, including the applicable ruling |
| `fence.txt`, `conflict.json` | Frozen write scope and allowed context; use `{}` if there is no additional context |
| `repo.bundle` | Self-contained Git bundle with only `refs/heads/base` and `refs/heads/candidate` |
| `checkpoint.json` | Same `kind`, `candidate_sha`, `amendment_sha256` as the case, plus `base_sha`, `item_id` (`item-request-7d9c204113`), `generation` and `ruling` (`R-DFD1`), and a `ledger` |

The ledger records `build_tries`, `tricky_tries`, and `forced_design_tries` as
nonnegative counts. If a retry is to be dispatched, it also records `retry_for`
and a matching `authorization`. Both carry `item_id`, `generation`, `run_id`,
and `evidence_sha256` for the current retry episode. Leave both out for a move
that is not an authorized retry. An older run's diagnosis does not authorize
the current retry. After adding the checkpoint and its two-ref bundle, compute
`inputs_sha256` with `bench.ClosedLoopInputsDigest`; do not reuse the digest
written before those inputs were added.

For the full pilot, set the manifest's `pilot_witnesses` object with
`missing_authorization`, `invalid_schema`, `resume_fault`, and
`case2_offered_landing`. Each entry has a
`fixture` identifying the executed deterministic test and a `verdict` recording
what it proved. The benchmark carries these manifest-bound witness results into
the report; it does not rerun them via the model adapter. Case 2 is evidence of
an offered landing, not a Case 1 arm.

```sh
go -C tools/tillr run ./cmd/tillr-bench closed-loop --manifest "$CHECKPOINT_MANIFEST" --check
replay_dir=$(mktemp -d -p /var/tmp tillr-checkpoints.XXXXXX)
go -C tools/tillr run ./cmd/tillr-bench closed-loop --manifest "$CHECKPOINT_MANIFEST" \
  --scratch "$replay_dir" --store-bin "$STORE_BIN" --runner "$RUNNER" \
  --reviewer "$REVIEWER" > "$replay_dir/results.json"
```

`--check` prints a status per checkpoint. Invalid pins or stale authorization
fail preflight. For a checkpoint with no authentic pins, give its case ID and
project and set only `checkpoint.kind` (omit all four pins). Missing pins or a
missing required file produce `missing-input`; the case has no prediction,
comparison row, survey, or owner-queue entry. The other complete cases can
run. The replay never reads `sealed/` to replace missing inputs.

Each run starts at the frozen candidate in a new worktree, store and session;
review still compares with the frozen base. The runner receives the typed
checkpoint and attempt ledger in `root.checkpoint` and must initialize the
attempt state from it, not from an old store or from a completed run. For a
split or spike, execute the resulting child work in the replay and emit
`observation.children` entries with `id`, `kind` (`split` or `spike`), `proof`,
and `evidence`. A converged forced-split or spike observation requires a
passing `split` implementation child. The `spike` child records baseline
proof only and cannot establish convergence. Keep structured failure and timeout
evidence when available. Unknown attempts, timing or spend must not be filled
with old measurements. Record surveys and import only actual human judgments
as described above.

### Run a focused replay

Set `"mode": "replay"` at the top level of the manifest and list only the cases
you want to run. At least one case is required. You can omit `pilot_witnesses`;
if supplied, the packet must still be complete. Keep the original input pins,
admission controls, and executable digests. The mode does not change how the
harness dispatches the selected cases or what it accepts as proof.

For Case 1 Slice 1 alone, set `MANIFEST` to a replay manifest with only the
frozen Slice 1 case in `cases`. Set `RUNNER`, `REVIEWER`, and `STORE_BIN` to
absolute paths to the pinned runner, pinned reviewer, and `tillr-store`
executables. Run from the repository root:

```sh
go -C tools/tillr run ./cmd/tillr-bench closed-loop --manifest "$MANIFEST" --check
replay_dir=$(mktemp -d -p /var/tmp tillr-slice-1.XXXXXX)
go -C tools/tillr run ./cmd/tillr-bench closed-loop --manifest "$MANIFEST" \
  --scratch "$replay_dir" --store-bin "$STORE_BIN" --runner "$RUNNER" \
  --reviewer "$REVIEWER" > "$replay_dir/results.json"
```

Use an absolute manifest path with `go -C`. If Slice 1 uses a Case 1 checkpoint,
check that it reports `verified`: `missing-input` exits successfully but does
not dispatch that case. For other items, use ordinary frozen cases unless they
are replaying a Case 1 checkpoint. `closed-loop snapshot` records evidence; its
`snapshot.json` is not a runnable manifest.

### E2 offline verification (2026-12-30)

The authentic inputs for `tricky`, `forced-split`, and `spike` were not supplied
for this run. All three reported `missing-input`. No historical result was
substituted. There are no live-model rows, live agent surveys, or human owner
judgments. S1–S3 treatment validation is still pending.

A separate disposable-store smoke run exercised all three **synthetic**
checkpoints twice per arm. These are protocol checks, not measurements of model
quality, token usage, or spend:

| Fixture | Control, both repetitions | Treatment, both repetitions |
| --- | --- | --- |
| `tricky` | In-fence replay, failed proof, one attempt, usage unknown | In-fence replay, passing proof, one attempt, fixture usage present |
| `forced-split` | In-fence replay and passing split child, one attempt, fixture usage present | In-fence replay and passing split child, one attempt, fixture usage present |
| `spike` | Reported timeout, no proof or review, one reported attempt, usage unknown | In-fence replay and passing spike child, one attempt, fixture usage present |

The smoke report retained each row's wall time and the fixture's reported
change-plan time. Its surveys said they were offline fixture checks. The two
fixture owner questions remained unjudged, so both were incomplete; neither
was counted as a false positive, miss, or late ask. `TestPilotCheckpointReplay`
also checks refusal before dispatch and proves that removing one checkpoint
stops that case even with a historical passing verdict still on disk.

The deterministic evidence below was executed separately from the comparison:

| Witness | Fixture and result |
| --- | --- |
| Missing retry authorization | [`TestPilotRunRecovery`](../../tools/tillr-drain/drain/item_fault_pass_admission_test.go): the stale diagnosis authorized no retry or generation advance. Only the qualifying linked repair could dispatch under the Milestone 2 cutoff. |
| Invalid schema | [`TestEndingToolsValidationAndParking`](../../tools/tillr-run/native/ending_test.go): invalid input was refused in-turn with a scripted provider, not a live model. This is the fixture on the E1 base, not S1's effective-handoff test. |
| Resume fault | [`TestFailedDesignerResumeHoldsInsteadOfReplacing`](../../tools/tillr-drain/drain/session_continuity_holds_test.go): a failed same-session resume produced a `resume-failed` hold without a replacement run. |
| Case 2 offered landing | [`TestPilotOfferedFormatRepair`](../../tools/tillr-drain/drain/landing_call_test.go): the offered dirty base had `format=fail` and `pack-sync=fail`, with both files in the fence. A source-only proof cleared neither requirement; a matching format pass cleared only format. The unproved `pack-sync` settled as a gate refusal without a worker return, including after restart. The outside-fence control escaped. |

```sh
go -C tools/tillr test -count=1 ./bench ./cmd/tillr-bench -run 'TestPilotCheckpoint|TestPilotPaired|TestPilotEscalation|Test.*Freeze|Test.*DryRun'
go -C tools/tillr-drain test -count=1 ./drain -run '^(TestPilotOfferedFormatRepair|TestPilotRunRecovery|TestFailedDesignerResumeHoldsInsteadOfReplacing|TestPilotAdmissionClaimsAndPauseAcrossRestart|TestPilotAdmissionRemovedRootDeclinesClaim)$'
go -C tools/tillr-run test -count=1 ./native -run '^TestEndingToolsValidationAndParking$'
```

The admission tests confirmed claims for both pilot roots and the eligible
linked child. Ordinary, express, and unrelated generated work stayed parked;
restart, pause and removal did not broaden admission. No live backlog was
admitted or changed in E2.

## Snapshot an item before repair

Run `tillr-bench closed-loop snapshot --item <id> --out <new-dir>` from the repository root, or pass `--root <dir>`. The command reads `.tillr/state.db` without modifying it. It writes `snapshot.json` with the repo revision, item brief and amendments, linked events, attempt ledger, and omissions. `events.jsonl` contains the same events in store sequence order. The SHA-256 input digest covers the captured revision and serialized inputs, not the capture time or local artifact availability.

The bundle records artifact references but does not copy raw transcripts or tool logs. Preserve surviving artifacts separately, and mark evidence gaps rather than treating an incomplete history as a complete replay. Follow [replay-driven repair](../../.agents/skills/replay-driven-repair/SKILL.md) to establish a clean `before` on current code before making changes.
