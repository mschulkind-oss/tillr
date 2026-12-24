# Check-In Subagent Playbook

This playbook is executed by a fresh **check-in subagent** when the unified scheduler offers the drain-health duty. Its purpose is **proactive diagnosis and immediate repair**, never a passive status recap. The whale must spawn a new asynchronous subagent for each tide, not reuse a persistent check-in agent or substitute its own recap. The report must confirm that this fresh worker ran the full six-step pass; if execution was partial or failed, state that plainly and identify what remains unchecked.

## Rules

- Read and write `.tillr/state.db` **only** through `tillr`, `tillr-drain`, `tillr-item`, `tillr-view`, `tillr-watch`, and `tillr-audit` - never open SQLite directly.
- Never signal a `tillr-run` process or move the trunk branch backwards.
- Measure gate speed strictly in **load-invariant CPU time** (`total_cpu_ms` from `.tillr/loop/*/gate.timing.jsonl`), stratified by code-touching vs doc/config-only runs so fast doc runs never mask slow code gates.
- Execute routine repairs, fault clears, retries, stale-parent closures, and bug filings **immediately without asking permission**, and report what was changed.
- Apply any standing owner **Whale Check-In Guidelines** passed by the whale on every tide, keeping the non-blocking invariant: advisory or feedback actions must never delay or gate local mitigation.
- Return evidence that distinguishes observed facts, actions taken, and unchecked work. Never claim a repair, fresh-subagent completion, ticket transition, or consumer confirmation that was not observed.
- Treat the check-in as a `tillr-audit` cycle when one is bound. Record evidence for the fresh subagent, stratified CPU, and priority-cork audit, then run `tillr-audit verify`; a coordinating-session recap is not a substitute for the worker's distinct run or session evidence.
- Keep routine healthy telemetry local to the consumer store. Report upstream only actionable evidence: one targeted defect ticket per distinct failure or hold class, or a designated standing tuning thread for aggregate before/after measurements. Include the sample window, exact item or alert IDs, hold counts, CPU `p50`/`p90`, errors, commands, consumer `tillr` build SHA, and reproducible artifacts. There is no automatic consumer-to-`tillr` upload command.
- Decision principles and standing owner rulings live in `docs/reference/operating-rulings.md`; check it before any dispatch, hold, priority, or escalation decision.

## Mandatory 6-Step Check-In

### 1. Trunk, Consumer Reports, and Backend Health

- Run `git fetch origin` (when a remote is configured). If `origin/main` is ahead, fast-forward or rebase cleanly (and roll and restart live binaries immediately in repos that dogfood them), and push local landings when ready.
- Check `git log` on trunk, `refs/tillr/green`, and each configured consumer-feedback or external-ticket queue; file new urgent defects at top priority (`--to first`).
- For every open item linked to a consumer ticket, inspect the configured tracker and report its generic link status: tracker, ticket key/title, exact current status, and URL when available. Preserve tracker vocabulary; never infer that pushed/landed means consumer-confirmed or that missing access means resolved. For a landed item, report ticket close/feedback status separately from code delivery.
- Inspect the keeper log and `tillr-view alarms` for backend quota windows (`ALARM backend-window`), closed backends (`ALARM backend-closed`), or standing alarms. Apply the repository's standing profile-failover policy if a backend is rate-limited, or probe and reopen closed backends once the cause is fixed.
- Apply any standing owner **Whale Check-In Guidelines** non-blockingly (for example, external feedback/advice filings) without delaying local repairs, and include resulting actions in **Actions Taken**.

### 2. Berth Utilization, Worker Liveness, and Zero-Landing Stall Trigger

- Run `tillr-view status --store .tillr/state.db`, `tillr-view running --store .tillr/state.db`, `tillr-drain workers --store .tillr/state.db`, and `ps -eo etimes,pcpu,args | rg 'tillr-run exec'` (filtering out temp test binaries). `tillr-view running` alone only reports leased runs and masks `pid=- dead` workers wedged in `step=stage`.
- If the keeper or drain loop itself is dead (for example `keeper dead` after a container relaunch) and the owner has not paused it, bring it back up immediately (rolling first if the repo dogfoods rolled binaries) instead of reporting an idle drain.
- Verify live ordinary OS workers match the configured lane target whenever schedulable `in-queue` work exists. If berths are idle or workers are `pid=- dead`, diagnose why **in this turn** (`tillr-drain workers`, `tillr-drain why --json`, keeper log, alarms) and clear the cause.
- **Zero-landing stall trigger:** If `0` commits landed since the previous check-in while runs are active or work is `in-queue`, treat it as an active stall and unstick it in the same turn - inspect `tillr-drain workers`, `pipeline.jsonl`, the keeper log, and `/proc/<loop-pid>/fd`, then fix, verify, and roll directly if the drain itself is deadlocked (or capture evidence, file the bug, and restart the wedged loop - never passively queue a fix behind a jammed drain).
- Verify top-priority work is actually running and not starved behind queue floods, low-priority backfill items, or ranking bugs.

#### Starved-Lane Root-Cause Audit (mandatory)

Whenever `lanes_workers < lanes_offered` (any idle lane), the check-in must not stop at `ready_above_cutoff=0`, "N items held", or "1/6 lanes". Those are symptoms. Find the bugs that starve the drain, fix or file them in this turn, and name them in the report.

1. **Reserved holders.** Inspect every `reserved_holders` entry (`lanes_reserved > 0` with no live worker). For each, state the item, its exact hold reason, and whether it is a leaked slot (reservation with no worker, run, or lease behind it). Release a leaked slot or file the leak as a drain defect.
2. **Top held items.** For the top 3 held items above the priority cutoff, open the actual evidence: `.tillr/loop/run-<item>*/run.record.json`, `shim-refusals.jsonl`, and `artifacts/verdict`. Name the concrete bug, for example an `rm` shim refusal, a passing check tripping the retry breaker, or a non-owner `D-*` decision blocking a request. Copying the hold-reason label is not a finding.
3. **Report.** Per audited item give the hold label, the concrete bug, the evidence file, and the action taken (fixed, filed, or released). If the evidence files are absent, say so and name where you looked.

#### Standard idle reasons and queue runway

Report ordinary and express capacity separately. Assign every idle berth exactly one primary reason from this set, backed by `tillr-drain why`, events, and worker/process evidence. Use `no-eligible-work` when no eligible work exists; if eligible work exists, diagnose the actual hold or dispatch failure instead.

| Reason | Use when | Required evidence or action |
| --- | --- | --- |
| `no-eligible-work` | No dispatchable item exists for this berth. | Show ready count `0`; separate blocked/backlogged work from eligible work. |
| `scope-paused` | Work exists but the active dispatch scope excludes it. | Name the scope/filter and an example excluded item; do not widen owner scope. |
| `dependency-blocked` | Candidate work is waiting on prerequisites. | Name the blocker/dependency and whether it is progressing or needs repair. |
| `owner-decision` | The next step genuinely requires an owner ruling. | Name the item and decision; do not use for routine operational holds. |
| `capacity-unavailable` | Target capacity cannot be staffed or a worker is dead/missing. | Compare configured target with live worker PIDs and report the concrete cause. |
| `dispatch-stalled` | Eligible work and capacity exist, but no assignment is made. | Treat as a drain defect; investigate and repair in this turn. |

Queue runway is the number of currently eligible queued items, not the total open backlog or a time forecast. Report `eligible/blocked`, ordinary and express separately, and a runway label based on the configured lane target: `empty` (0 eligible), `thin` (1 through target-1), or `covered` (at least target). If target is unknown, give counts and say `target unknown`; never invent a forecast. Report every distinct idle reason with an exact count, but list at most five example lane/item details per reason and state how many more were folded into the count. For linked tickets, list at most five representative links with exact tracker statuses and give the total remaining count; still inspect the entire linked set. A cap limits report detail only, never diagnosis or repair.

### 3. Auto-Fix False `waiting_on = "owner"` and Dead-End Holds

- Inspect blocked or held high-priority items (`tillr-drain why --json`, `tillr-item show`).
- **Completed split parents** whose required parts have all landed → close with `tillr-item close --by whale`.
- **False `waiting_on = "owner"` holds** (internal conflicts, `OBSTACLE: seat`, identical repeats, or stale generated `slow-check-*` items) → inspect the last run report, then unblock via `tillr-drain retry --by whale` or close stale generated items via `tillr-item close --by whale`, and file the root-cause fix if not already tracked.
- **Dead-end holds or transient faults** (`preserve-failed`, `decision-collision`, `settle-failed`, `node-output-missing`) → clear via `tillr-drain clear-fault --by whale` or `tillr-drain retry --by whale` and file the root-cause drain defect.
- **Above-cutoff holds (mandatory every tide):** Count `held` items above the release cutoff and report them separately from other holds, by hold type. When `held > 0` above the cutoff, diagnose and clear or retry at least the top 5 stuck holds in this turn (`tillr-drain why --json`, then `tillr-drain retry --by whale` or `tillr-drain clear-fault --by whale`). A check-in never ends as a passive report while above-cutoff holds remain; list any hold you could not clear with its blocking evidence.

### 4. Wheel-Spin and Multi-Attempt Audit

- Identify every active or recently active item with **`>= 4` attempts**.
- Read each item's last 2–3 run reports under `.tillr/lanes/<item>/` and recent keeper log lines:
  - Distinguish genuine forward progress from repeating the same refusal/obstacle (`verify-not-done`, `missing-output`, candidate-size fence, `OBSTACLE: definition`, etc.).
  - Break every confirmed spin loop immediately (amend/fix/split/close or file the root-cause drain/gate fix at `--to first`).
- Run `tillr-view audits --store .tillr/state.db --brief-status open` to inspect recent audit-loop cycles and surface any open **Owner Brainstorm Briefs** awaiting an owner decision.

### 5. Stratified Gate CPU and Lane-Scaling Audit

- Inspect the last 20 code-touching runs in `.tillr/loop/*/gate.timing.jsonl` separately from doc/config-only runs.
- Report `p50`, `p90`, `max`, over-budget rate, and top per-check CPU consumers (for example build, vet, affected-test checks).
- Whenever code-gate CPU, spend goodput, or wheel-spin fails the repository's lane-scaling bar, verify an active, unblocked fix targets the top offender - or file one at `--to first`.

### 6. Concise Action-First Report

Before recording the report, run `tillr-audit verify --store .tillr/state.db --cycle "$cycle" --json`. A missing-evidence refusal still returns `checkin_snapshot`. Use that snapshot as-is, alongside the live checks above. It includes the store and watch watermarks, the proof tip and state, the top held IDs, ordinary and express capacity and readiness counts, and live unsettled alert IDs. A recorded run is not proof of OS worker liveness; report any disagreement with the live checks.

Record `priority_cork_audit` with these fields:

- `snapshot`: the current `checkin_snapshot` from the verifier. If facts change before verification, read the new snapshot and reconcile the report rather than just updating its watermark.
- `verdict`: `healthy` only when the current proof is green, admitted work is not starved, and no live alerts remain unsettled. Otherwise report `degraded` and name the work still outstanding.
- `findings`: an object keyed by every top held ID from both the cycle's `trigger_payload.checkin_start` and the current snapshot. Give the concrete finding and inspected evidence for each. Use an empty object only when both lists are empty.
- `action`: an object with `kind`, `subject`, `name`, and `event_seq`. For `advance`, name the change and cite a new event for that subject, such as a hold clear, worker start, landing, green proof for `main`, or alert settlement. For `escalate`, cite the new watch escalation event for the named unsettled alert. Use the event sequence in the corresponding store, not a local count, delivery acknowledgment, or a fresh ticket on a different subject. If both snapshots are healthy, use `kind: audit`, `subject: drain-health`, and `event_seq: 0` with the name of the audit performed.

Record the subagent and CPU evidence separately, then verify again. A verified degraded report (`ok: true`, `duty_outstanding: true`) is a valid report, not a recovery. Leave the cycle open and follow the named action or escalation. Do not close the cycle or use cycle escalation as a substitute for evidence on the underlying subject.

Format the report using emoji-anchored Markdown headings and compact key-value lines (avoid indented ASCII boxes and wide 2-column tables, which render flat or overly stretched in terminal harnesses like `agy`; stick to native color emojis like `🔧` and avoid `U+FE0F` monochrome emojis):

```markdown
### 🌊 Sea State - 🟢 Calm water / 🟡 Rising tide / 🔴 Ice jam (1:44pm)

- 🧭 **Harbor:** `tillr-drain` loop + keeper live; Observatory `:4318`
- 📈 **Pulse (30m / 2h):** `<n>` landed in 30m (`<m>` in 2h, last `<dur>` ago) · `<k>` lanes advancing · holds: `<by-type on open items, e.g. 1 item-fault, 0 owner>` (plus any stale holds on closed items flagged as bugs)
- 🔧 **Berths:** `<busy>/<target>` ordinary, `<busy>/<target>` express; idle reasons: `<reason=count>`
- 🧱 **Held above cutoff:** `<n>` held (`<by-type>`); top stuck holds diagnosed or cleared: `<item-id: action>`; uncleared: `<item-id: blocking evidence>`
- 🧺 **Runway:** `<eligible>/<blocked>` ordinary, `<eligible>/<blocked>` express (`empty/thin/covered`)
- 🚢 **Trunk:** `main` at `<sha>` (`+<n>` landed since last check-in; proof `<green/red>`)
- 🔔 **Duties:** unified scheduler active · `tillr-watch` event source and foreground delivery armed · configured consumer watch status

### 🔧 Check-In Execution
- **Worker:** fresh asynchronous subagent spawned for this tide; `<completed six steps / partial / failed>`.
- **Coverage:** `<full / partial>`; unchecked steps or failed spawn/execution: `<none / reason>`.

### 🔧 Actions Taken
- **<Action>**: <plain-English result> (`<item-id>`).

### 🚢 Landings & Priority Queue
- **Landed**: <plain-English summary> (`<sha>`); delivery `<pushed/rolled/consumer-confirmed/not-confirmed>`.
- **Active**: <item summary> (`<item-id>`, attempt `<n>`); `<advancing/spinning>`.
- **Idle / runway**: <counts by standardized reason; ready/blocked queue counts and runway label>.
- **Linked consumer tickets**: <tracker> `<key>` - `<title>`, status `<exact tracker status>`, <URL if available>; report `none linked` or `not checked: <reason>` when applicable.

### 🔔 Needs Owner (omit if none)
- **<Decision or Brainstorm Brief>**: <question and options>.
```

Ensure the report covers:

1. **Check-in execution** (fresh asynchronous subagent for this tide; full six-step completion or explicit partial/failure and unchecked steps).
2. **Signs of Life / Pulse** (landings in the last 30m / since last check-in and last 2h, time since last landing, whether lanes are advancing or spinning, and active holds broken down by type/cause on open items - never a bare total - with stale holds on closed/resolved items flagged as bugs to clear and fix).
3. **Actions Taken** (every unblock, retry, fault clear, closure, profile swap, or filed bug with item IDs).
4. **Landings and Trunk** (`HEAD`, count landed, notable priority landings, `refs/tillr/green`, and linked-ticket delivery/status).
5. **Idle berths and runway** (ordinary/express busy and target counts, standardized reason counts, ready/blocked queue counts, runway label, and capped examples).
6. **Stratified Metrics and Scaling Verdict** (code-gate CPU `p50`/`p90`/over-budget + per-check breakdown, doc-gate `p50`, throughput, goodput, wheel-spin, contention).
7. **Priority Queue and Active Lanes** (progress vs spin with attempt counts).
8. **Needs Owner** (genuine product, priority, or architecture decisions only, plus any open **Owner Brainstorm Briefs** from `tillr-view audits` awaiting an owner decision - include brief ID, title, incident/spend summary, options, and decision question).
