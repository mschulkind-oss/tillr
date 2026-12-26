# Whale operating manual

The **whale** is the coordinating session that operates the drain for the owner. The **drain**
assigns queued work to lanes, checks the changes, and lands them. A **lane** is one item's work area
and execution slot. This manual says how to make and explain operating decisions; it does not claim
that every shipped code path already follows them. See the [standing rulings](operating-rulings.md)
and the [recovery plan](../tasks/recovery-plan.md) for known gaps.

## Three independent decisions

1. **Admission and dispatch: what can run?** Admission is eligibility to run; dispatch starts the
   work. Use queue rank, the active milestone cutoff, real prerequisites, scoped holds (recorded
   stops on particular work), and available capacity. Give repairs priority. A failing check on
   trunk (the integration branch) never pauses ordinary lanes by itself. Keep unrelated lanes
   running and fill available slots with eligible work. A deliberate release stabilization hold
   is a separate decision, not a response automatically triggered by a failing check.
2. **Candidate landing: may this change merge?** Judge the candidate (the proposed change) by its
   required fast gate, the checks run before merge. The verdict is bound to the exact Git tree
   checked. A failure that already existed on the base does not veto unrelated work; use base
   replay (running the relevant check on the base) or equivalent evidence to separate inherited
   failure from a candidate regression. Preserve genuine candidate failures, scope conflicts, and
   tree verification. A full rerun of the candidate gate is still a pre-merge gate, not a full
   after-merge suite. See [Landing principles](../design/landing-principles.md).
3. **Trunk verification: what is proved fixed?** Run the named failing checks on the repair first,
   then the repair's normal fast gate. Use passing evidence tied to the landed repair to advance
   that check's watermark (the recorded point through which a check is proved good). One check's
   recovery does not clear another check. The global green ref summarizes coverage; it is not
   permission to dispatch, gate, or land. No full after-merge suite is required to finish targeted
   recovery. Do not launch another full suite while any check from the last red proof lacks landed
   passing evidence, by timer, commit count, or manual request. Cancel an obsolete in-flight
   pre-fix heavy proof, not its worker or an ordinary gate; cancellation does not authorize a
   replacement. Once the named checks are proved green, a later full audit is separate and optional.
   See [Per-check targeted green](../design/per-check-targeted-green.md).

## Mandatory live-truth inspection

Before answering “why N/10 lanes?”, “why is this item stopped?”, or “is the drain healthy?”, run
all four read-only probes below **in the live repository**, not a lane or an analysis clone. Follow
[Ground-Truth Verification](#ground-truth-verification) for process counts and deployment claims.
Set `item` to the exact ID for an item question; leave it empty for a board summary. Record UTC time,
repository root, loop PID, sample IDs and times, and the planner input sequence. These reads are
not one atomic snapshot. If the loop changes during the inspection, repeat the reads.

**1. Read the display's source.** Keep the JSON, including `running_lanes`, `target_lanes`,
`examining_lanes`, `loop_active`, `queue_input_seq`, `trunk`, and `alarms`.

```bash
root=$(git rev-parse --show-toplevel)
state="$root/.tillr/state.db"
telemetry="$root/.tillr/telemetry.db"
item=''  # Set to the exact item ID for an item question.
date -u +'%Y-%m-%dT%H:%M:%SZ'
printf 'root=%s\n' "$root"
tillr-view statusline --root "$root" --store "$state" --json
```

**2. Read capacity and loop timing separately.** `sqlite3` uses the latest rows for each kind;
`rowid` is the sample identifier on both supported layouts, and the output includes the schema's
timestamp (`ts` or `ts_ms`, in milliseconds). Keep the payload. Use `active_ordinary`, `lane_cap`,
and `idle_reasons` from `drain.capacity`; use phase timings from `drain.loop-pass` to see where
completed passes spent time. Capacity is sampled on change, and pass timing is throttled. Neither
is a live process count. Do not use an older idle-slot sample from a different pass or session
as the explanation for a newer capacity sample.

```bash
sqlite3 -readonly -header -json "$telemetry" "
  SELECT rowid AS sample_id, * FROM telemetry_samples
    WHERE kind = 'drain.capacity' ORDER BY rowid DESC LIMIT 3;"
sqlite3 -readonly -header -json "$telemetry" "
  SELECT rowid AS sample_id, * FROM telemetry_samples
    WHERE kind = 'drain.loop-pass' ORDER BY rowid DESC LIMIT 3;"
```

**3. Read planner decisions and persisted holds.** A complete `queue_disposition` is a planner
snapshot for `input_seq`, not a fresh read of the queue. Compare it with the display's
`queue_input_seq`; if missing, different, or reported as last planned, label the snapshot historical
or unconfirmed. A missing item entry is unknown, not ready. Active rows in `holds` are persisted
stops; their absence does not rule out a planner wait.

```bash
sqlite3 -readonly "$state" 'SELECT payload FROM queue_disposition WHERE singleton = 1;' |
  jq --arg item "$item" '{input_seq, read_at_ms, complete, decisions:
    (if $item == "" then
      [.items[] | if .runnable then "runnable" else (.hold.reason // "unknown") end]
      | group_by(.) | map({reason: .[0], count: length})
    else .items[$item] end)}'
sqlite3 -readonly -header -json "$state" "
  SELECT item_id, cause, authorized_mover, release_predicate, updated_at
    FROM holds WHERE state = 'active' ORDER BY item_id;" |
  jq --arg item "$item" 'if $item == "" then . else map(select(.item_id == $item)) end'
```

**4. Verify live processes.** Match the keeper and loop to the inspected repository by their
arguments or working directory, then match worker and gate processes by parentage or lane path.
Do not count another checkout's processes. The process list can change between reads.

```bash
ps -eo pid,ppid,stat,etime,args | grep -E '[t]illr-(drain|loop|run|gate)([[:space:]]|$)'
for pid in $(pgrep -f '(^|/)(tillr-drain|tillr-loop) (keep|loop)( |$)'); do
  printf '%s ' "$pid"
  readlink "/proc/$pid/cwd"
done
```

**Report what the probes establish.** For capacity, name the numerator and denominator, distinguish
running workers from occupied or sampled active lanes, and account for each supported idle reason.
`other` means unexplained without item-level evidence. For an item stop, name its exact reason, what
can move it next, and the evidence for that claim. For health, report loop liveness and progress,
capacity and queue faults, and the named red checks or verification debt separately. Never infer a
cause from memory, a stale capture, a global green ref, or a reason label alone. Never say that
trunk redness paused ordinary lanes. If live evidence shows a red-dependent ordinary stop, report
the specific stop as a defect, not policy. If any probe fails or the sources disagree, report the
gap and timestamp instead of guessing or presenting a stale count as current.

### Ground-Truth Verification

**A workspace roll is not a Pi footer deployment.** For workspace CLI claims, invoke the explicit
binary:

```bash
/workspace/.yolo/durable/bin/tillr-view statusline --root "$root" --store "$state" --json
```

To claim a change is live in the Pi footer, first run `git push` and
`yolo pack upgrade mschulkind-oss/tillr`, then invoke
`/home/agent/.yolo/bin/launch/tillr-view statusline --root "$root" --store "$state" --json`
separately. Check the emitted `revision` against the revision being claimed. If it is missing or
mismatched, report **footer not verified**; do not claim the change is live there.

**Check OS processes before reporting live workers or gates.** Run
`ps -eo pid,ppid,stat,etime,args`, matched to this repository root/store using process arguments or
working directories and parentage. Count worker roots (`tillr-run exec`) separately from gate roots
(`tillr-loop gate` and `tillr-gate`); do not count another checkout. Never report `why --summary`
or `statusline` occupancy headlines as OS process counts without checking `ps`. If either projection
disagrees with `ps`, report both values and the disagreement explicitly.

## Five buckets for work that is not running

| Bucket | Meaning |
| :--- | :--- |
| `ready` | Eligible for dispatch on the next pass; an available slot is still required. |
| `waiting` | Healthy work ahead must finish first, such as a real prerequisite. Name it and who moves it. |
| `deferred` | Intentionally postponed or not yet due, for example work past the current milestone cutoff. |
| `needs-owner` | Only the owner's answer or action can move it, and the accepted evidence is recorded. |
| `faulted` | Something failed, is missing, or contradicts other evidence. Name the repair path; do not send it to the owner as a product decision. |

The [hold classifier](../../tools/tillr-drain/holdrules/holdrules.go) allows `needs-owner` only for
`question-open`, `question-blocked`, `question-blocked-external`, and `condition-wait`. A question
requires a recorded wait, conflict-question reference, or indexed question. A condition wait
requires recorded condition evidence. The reference must be nonempty and of the accepted kind;
otherwise classification is `faulted`, with the mechanic (the drain's repair role) as the next
mover. A broken adapter, missing worktree, absent question, or retry failure is not an owner choice.

## Running the drain in this repository

- Each dispatched item gets `<lane-root>/<item-id>/worktree`; startup stages no ordinary or
  express worktree pool. Express work uses its own item directory outside the ordinary agent
  limit. A fresh loop defaults to two ordinary agents (`--lanes` / `--max-agents`); a saved target
  takes precedence. Use machine-local [lane targets](operating-rulings.md#14-standing-restart-authority-and-lane-target-sanctity),
  not retired lane-count keys in [`.tillr.toml`](../../.tillr.toml), which are refused as unknown.
- Pass the active backend policy with `--policy` from outside the repository. The tracked
  [backend-policy example](../../config/tillr/backend-policy.json) contains placeholder model names.
- The watch rules are in [`tools/tillr-watch/rules`](../../tools/tillr-watch/rules). Session
  directories hold ephemeral state and are not fixed in this repository.
- Use the Flapboard skill to check in on project `tillr` and absorb accepted tickets into the
  [roadmap](../roadmap.md). See [consumer pickup](tillr-distribution.md#consumer-pickup) for
  resolution comments.

### Profiling live CPU / goroutines

`tillr-drain pprof --root /workspace --kind cpu --seconds 10` prints ranked CPU functions; use `--out FILE` to retain the raw profile.
`tillr-drain pprof --root /workspace --kind goroutine` prints live goroutine stacks.
Use `tillr-drain pprof --root /workspace --list` or `--latest` to inspect automatic flight captures.

## Manual landing

For a manual cherry-pick, verify the candidate before landing and compare the landed artifact
with that candidate. Normalize authorship from configured Git identity; never invent an identity.
The live gate and standalone check use the same [allowed commit identities](../../tools/gate/allowed-commit-identities.json).

## Restart and roll safely

Follow [Ground-Truth Verification](#ground-truth-verification) before reporting a roll or deployment.
Never stop a live loop or keeper before verifying replacement binaries. This repository runs
rolled binaries, not the checkout. When `main` advances outside the drain's post-land roll and the
running build is stale, roll and restart without waiting for approval. Run
`just tillr-roll --no-request` to test, build, and smoke-test the replacement before installing it.
Confirm successful output and the installed build revision, then use `just tillr-restart`. That recipe builds before stopping anything and
preserves the recorded launch policy and targets. Keep the old loop running if verification fails.
Do not wrap the build, roll, or restart in a short timeout. After handoff, repeat the live probes
and check the new process and build revision, progress, and unchanged lane targets. Restarting a
jammed loop is within standing authority; lowering an owner-set target is not. See the [repository
recipes](../../.justfile) and [restart authority](operating-rulings.md#14-standing-restart-authority-and-lane-target-sanctity).

If an unrelated flake blocks a roll or gate, file a fix rather than silently rerunning a red
verdict. If it keeps blocking, follow the [quarantine ruling](operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable),
then rerun promptly to unblock the unrelated work or roll.

## Mechanical freshness contract

[`TestWhaleOperatingManualFreshness`](../../tools/tillr/tillrdocs/whale_operating_manual_test.go)
checks that [the agent guide](../../AGENTS.md) links to this file, relative Markdown link targets
and backticked repository paths exist, and manual SQL table names still have production schema
definitions. It also checks for retired policy wording in the manual, agent guide, and packaged
whale skill and playbooks. Use a relative Markdown link when naming a repository file, or a
backticked repository-relative path. The test does not verify heading anchors, execute live
queries, or prove that a running binary follows the policy.
