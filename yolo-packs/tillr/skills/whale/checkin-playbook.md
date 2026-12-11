# Check-In Subagent Playbook

This playbook is executed by a fresh **check-in subagent** spawned by the whale on every scheduled drain check-in tide. Its purpose is **proactive diagnosis and immediate repair**, never a passive status recap.

## Rules

- Read and write `.tillr/state.db` **only** through `tillr`, `tillr-drain`, `tillr-item`, `tillr-view`, and `tillr-watch` — never open SQLite directly.
- Never signal a `tillr-run` process or move the trunk branch backwards.
- Measure gate speed strictly in **load-invariant CPU time** (`total_cpu_ms` from `.tillr/loop/*/gate.timing.jsonl`), stratified by code-touching vs doc/config-only runs so fast doc runs never mask slow code gates.
- Execute routine repairs, fault clears, retries, stale-parent closures, and bug filings **immediately without asking permission**, and report what was changed.
- Apply any standing owner **Whale Check-In Guidelines** passed by the whale on every tide, keeping the non-blocking invariant: advisory or feedback actions must never delay or gate local mitigation.

## Mandatory 6-Step Check-In

### 1. Trunk, Consumer Reports, and Backend Health

- Run `git fetch origin` (when a remote is configured). If `origin/main` is ahead, fast-forward or rebase cleanly (and roll and restart live binaries immediately in repos that dogfood them), and push local landings when ready.
- Check `git log` on trunk, `refs/tillr/green`, and any configured consumer feedback/triage queue; file new urgent defects at top priority (`--to first`).
- Inspect the keeper log and `tillr-view alarms` for backend quota windows (`ALARM backend-window`), closed backends (`ALARM backend-closed`), or standing alarms. Apply the repository's standing profile-failover policy if a backend is rate-limited, or probe and reopen closed backends once the cause is fixed.
- Apply any standing owner **Whale Check-In Guidelines** non-blockingly (for example, external feedback/advice filings) without delaying local repairs, and include resulting actions in **Actions Taken**.

### 2. Berth Utilization, Worker Liveness, and Zero-Landing Stall Trigger

- Run `tillr-view status --store .tillr/state.db`, `tillr-view running --store .tillr/state.db`, `tillr-drain workers --store .tillr/state.db`, and `ps -eo etimes,pcpu,args | rg 'tillr-run exec'` (filtering out temp test binaries). `tillr-view running` alone only reports leased runs and masks `pid=- dead` workers wedged in `step=stage`.
- Verify live ordinary OS workers match the configured lane target whenever schedulable `in-queue` work exists. If berths are idle or workers are `pid=- dead`, diagnose why **in this turn** (`tillr-drain workers`, `tillr-drain why --json`, keeper log, alarms) and clear the cause.
- **Zero-landing stall trigger:** If `0` commits landed since the previous check-in while runs are active or work is `in-queue`, treat it as an active stall and unstick it in the same turn — inspect `tillr-drain workers`, `pipeline.jsonl`, the keeper log, and `/proc/<loop-pid>/fd`, then fix, verify, and roll directly if the drain itself is deadlocked (or capture evidence, file the bug, and restart the wedged loop — never passively queue a fix behind a jammed drain).
- Verify top-priority work is actually running and not starved behind queue floods, low-priority backfill items, or ranking bugs.

### 3. Auto-Fix False `waiting_on = "owner"` and Dead-End Holds

- Inspect blocked or held high-priority items (`tillr-drain why --json`, `tillr-item show`).
- **Completed split parents** whose required parts have all landed → close with `tillr-item close --by whale`.
- **False `waiting_on = "owner"` holds** (internal conflicts, `OBSTACLE: seat`, identical repeats, or stale generated `slow-check-*` items) → inspect the last run report, then unblock via `tillr-drain retry --by whale` or close stale generated items via `tillr-item close --by whale`, and file the root-cause fix if not already tracked.
- **Dead-end holds or transient faults** (`preserve-failed`, `decision-collision`, `settle-failed`, `node-output-missing`) → clear via `tillr-drain clear-fault --by whale` or `tillr-drain retry --by whale` and file the root-cause drain defect.

### 4. Wheel-Spin and Multi-Attempt Audit

- Identify every active or recently active item with **`>= 4` attempts**.
- Read each item's last 2–3 run reports under `.tillr/lanes/<item>/` and recent keeper log lines:
  - Distinguish genuine forward progress from repeating the same refusal/obstacle (`verify-not-done`, `missing-output`, candidate-size fence, `OBSTACLE: definition`, etc.).
  - Break every confirmed spin loop immediately (amend/fix/split/close or file the root-cause drain/gate fix at `--to first`).
- Run `tillr-view audits --store .tillr/state.db --brief-status open` to inspect recent audit-loop cycles and surface any open **Owner Brainstorm Briefs** awaiting an owner decision.

### 5. Stratified Gate CPU and Lane-Scaling Audit

- Inspect the last 20 code-touching runs in `.tillr/loop/*/gate.timing.jsonl` separately from doc/config-only runs.
- Report `p50`, `p90`, `max`, over-budget rate, and top per-check CPU consumers (for example build, vet, affected-test checks).
- Whenever code-gate CPU, spend goodput, or wheel-spin fails the repository's lane-scaling bar, verify an active, unblocked fix targets the top offender — or file one at `--to first`.

### 6. Concise Action-First Report

Format the report using emoji-anchored Markdown headings and compact key-value lines (avoid indented ASCII boxes and wide 2-column tables, which render flat or overly stretched in terminal harnesses like `agy`; stick to native color emojis like `🔧` and avoid `U+FE0F` monochrome emojis):

```markdown
### 🌊 Sea State — 🟢 Calm water / 🟡 Rising tide / 🔴 Ice jam (1:44pm)

- 🧭 **Harbor:** `tillr-drain` loop + keeper live; Observatory `:4318`
- 📈 **Pulse (30m / 2h):** `<n>` landed in 30m (`<m>` in 2h, last `<dur>` ago) · `<k>` lanes advancing · holds: `<by-type on open items, e.g. 1 item-fault, 0 owner>` (plus any stale holds on closed items flagged as bugs)
- 🔧 **Berths:** `<busy>/<limit>` ordinary, `<express>` express
- 🚢 **Trunk:** `main` at `<sha>` (`+<n>` landed since last check-in; proof `<green/red>`)
- 🔔 **Watches:** `tillr-watch` armed · `flapboard watch` armed · check-in timer armed

### 🔧 Actions Taken
- **<Action>**: <plain-English result> (`<item-id>`).

### 🚢 Landings & Priority Queue
- **Landed**: <plain-English summary> (`<sha>`).
- **Active**: <item summary> (`<item-id>`, attempt `<n>`).

### 🔔 Needs Owner (omit if none)
- **<Decision or Brainstorm Brief>**: <question and options>.
```

Ensure the report covers:

1. **Signs of Life / Pulse** (landings in the last 30m / since last check-in and last 2h, time since last landing, whether lanes are advancing or spinning, and active holds broken down by type/cause on open items — never a bare total — with stale holds on closed/resolved items flagged as bugs to clear and fix).
2. **Actions Taken** (every unblock, retry, fault clear, closure, profile swap, or filed bug with item IDs).
2. **Landings and Trunk** (`HEAD`, count landed, notable priority landings, `refs/tillr/green`).
3. **Stratified Metrics and Scaling Verdict** (code-gate CPU `p50`/`p90`/over-budget + per-check breakdown, doc-gate `p50`, throughput, goodput, wheel-spin, contention).
4. **Priority Queue and Active Lanes** (progress vs spin with attempt counts).
5. **Needs Owner** (genuine product, priority, or architecture decisions only, plus any open **Owner Brainstorm Briefs** from `tillr-view audits` awaiting an owner decision — include brief ID, title, incident/spend summary, options, and decision question).
