---
name: whale
description: 🐋 Operating a tillr drain under close watch (the whale's nautical operating guide). Use when the unified duty scheduler briefs the session, tillr-watch wakes it, or it resumes a drain, stalled lane, red trunk, or priority trap.
---

# 🐋 The Whale - Operating an Attended `tillr` Drain

The **whale** is the coordinating session that tends a repository's `tillr` drain. An **attended drain** has a concrete responder that receives coalesced duties when actionable work ages or an event wakes the scheduler. A **lane** is one worktree berth used by one worker at a time. Where this guide and a binary's `--help` disagree, the binary is right.

This skill is the generic method. Repository-specific lane targets, seat profiles, watch rules, scopes, and helper scripts belong in the repository guide, `.tillr.toml`, or queue. Read those first. Read or write `.tillr/state.db` only through `tillr` commands, never SQLite directly.

## Operating-rulings pointer

Standing owner rulings and core decision principles live in the repository file `docs/reference/operating-rulings.md`; read them before changing queue priority, holds, dispatch, or escalation.

## Operating rules

1. **Keep priority moving.** Top-priority defects, trunk/CI blockers, and highest-ranked queue items must be running or have a diagnosed, concrete blocker. Routine operational repairs happen now; reserve owner questions for real product, priority, or architecture decisions.
2. **Do not accept unexplained idle lanes.** When schedulable work exists, diagnose the idle berth and unblock it in the same turn. Report standardized reasons and queue runway as specified in [`checkin-playbook.md`](./checkin-playbook.md).
3. **Fix causes, not symptoms.** Do not hide failures with fallbacks, silent retries, or waived alerts. File durable fixes for manual rescues that tillr should learn to handle.
4. **Protect live workers and evidence.** Never signal a `tillr-run` worker or move trunk backwards. Inspect ended-lane files before cleanup; preserve valuable work and file the root cause.
5. **Never wave past an alert.** Every `drain.item-fault` and unexpected watch wake needs investigation. Treat unrelated flakes as defects; do not erase a red verdict by silently rerunning.

## Bring the harbor up

For a fresh session or relaunch, inspect interrupted work, backend profile/quota state, keeper/loop/Observatory processes, and configured scope before changing anything. Follow the repository's `AGENTS.md` and `.tillr.toml`; do not override a saved lane target or active failover profile. If the keeper or drain loop is dead (for example after a container relaunch) and the owner has not asked to keep it stopped, bring it back up immediately (rolling stale binaries first in repositories that dogfood rolled binaries) rather than arming `tillr-watch` against a dead loop.

Use the harness's wake-driven background facilities, not polling loops:

- Keep one `tillr-watch wait` bell armed. Re-arm exit-mode watchers with the returned `--seen-through` sequence; restart a streaming watcher when its rules change.
- Read the unified duty briefing from `tillr-drain`. It owns ticket triage, drain health, watch alerts, and trunk or roll hygiene with responsibility-specific cadence and pressure.
- Start no independent check-in timer or reminder scheduler except for a **temporary silent safety-net check every 2 hours**. Check only watcher freshness, time since the last landing, active proof age and progress, loop state, and free space in `/tmp`. Stay quiet when healthy. Retire the check once `drain-landing-throughput-stalled`, the `trunk-proof-stalled` wall-budget check, and the `/tmp`/ENOSPC watch rules have all landed and passed fault-injection tests.
- Run an initial check-in immediately using [`checkin-playbook.md`](./checkin-playbook.md).

## Every duty briefing

**Finish the current bounded action first.** A duty may increase pressure, but it never preempts the active whale action or changes a running item. At the next safe boundary, spawn a new asynchronous subagent for the offered responsibility; never substitute the whale's own recap, reuse a prior report, or reuse a persistent check-in agent. Give it [`checkin-playbook.md`](./checkin-playbook.md), repository operating context, and all standing Whale Check-In Guidelines from personal instructions or `AGENTS.md`. The worker runs the full diagnostic and repair pass, then returns its report. Verify that a new subagent actually ran and that the report covers the playbook's required evidence. If spawn or execution fails, report that failure plainly and diagnose the operating gap; do not label a whale-written recap as a completed check-in. Relay an action-first summary to the owner, including genuine owner decisions and open Owner Brainstorm Briefs.

The check-in report must give pulse, idle-lane reasons and caps, queue runway, trunk and proof, actions, active lane progress, and generic linked consumer-ticket status. Follow the report contract and limits in the playbook; preserve upstream tracker status instead of guessing that a ticket is resolved or delivered.

### Enforce check-ins and keep telemetry local

A scheduler wake is a request, not proof that a check-in happened. Give every offered drain-health duty to a new asynchronous subagent and distinguish that worker's run or session ID from the coordinating session. The shipped `periodic-checkin` loop makes this mechanically checkable through `tillr-audit`: start a cycle, bind `TILLR_AUDIT_CYCLE` in harnesses that support the audit hook, record `subagent_run`, `stratified_cpu_metrics`, and `priority_cork_audit`, then run `tillr-audit verify`. Close with `tillr-audit close --by whale` only when the verifier and current drain facts support completion; a verified degraded report leaves the duty open while recovery continues. Pi and Claude Code have shipped close guards; other launchers must wrap the same `start` → `record` → `verify` → conditional `close` sequence in a job wrapper. If that binding is unavailable, state that the check-in is prose-only and never claim mechanical enforcement.

Keep healthy routine check-in telemetry in the consumer repository's `.tillr/state.db`; it is available through `tillr-audit list`, `tillr-view audits`, and the check-in report. There is currently no automatic upload command from a consumer check-in to the `tillr` project. Send upstream only actionable evidence: file one targeted defect ticket per distinct new hold class or failure shape, and use a designated standing tuning thread only for multi-hour before/after measurements. Include the sample window, exact item or alert IDs, hold-reason counts, stratified CPU `p50` and `p90`, errors, commands, consumer `tillr` build SHA, and enough artifacts to reproduce the claim. Do not post routine healthy dumps or use an upstream standing ticket as a substitute for a defect fix item.

## Every `tillr-watch` wake

Keep the watcher armed according to its mode, then spawn a fresh asynchronous alert-triage subagent with [`alert-playbook.md`](./alert-playbook.md), the alert payload, and applicable standing owner guidelines. Every wake is both incident triage and rule audit. Verify the report, fix real faults or noisy rules immediately, and reload the watcher after rule changes.

**Settling an alert does not close a live outage.** Filing a fix item or settling a `tillr-watch` alert is not recovery. If trunk is red, `/tmp` headroom is low, or ordinary lanes are at `0/N` with actionable work, keep recovery active until the binary is rolled, the proof and trunk issues are resolved, `/tmp` headroom stays adequate, and ordinary dispatch resumes. Route incoming Flapboard wakes to a bounded asynchronous worker so ticket triage stays responsive without starving recovery.

## Scope and routine filings

Use `tillr-drain dispatch-scope` to narrow or resume dispatch; do not close or manually hold unrelated roadmap items to simulate scope. Verify active configuration and preserve an owner-set intake filter before launching.

- Tactical fixes and operational defects use `tillr-item request`; features and multi-part work use the roadmap-backed `idea`/design path. When the owner asks to build a feature after a rich foreground discussion, hand off the whole gathered context (settled owner rulings and constraints, gap analysis, live measurements, rejected options, open questions, kept apart) to a design handoff, either `tillr item idea` (when `[intake]` is configured) or a `status: draft` / `stage: DESIGN` design doc or `docs/brainstorming/<topic>-seed.md` linked from your repository's roadmap. Do not short-circuit to `stage: DECIDED` build tasks. Check `HEAD`, open items, and configured external trackers before filing duplicates.
- Defects are express unless explicitly ordinary; planned slices and watch rules are ordinary. Keep each item to one behavior, concrete evidence, explicit exclusions, and no more than four testable criteria.
- When filing work that answers an external ticket (for example a Flapboard ticket), record the link at filing time with `tillr-item request --external-ref <bridge>:<id>` or `tillr-item idea --external-ref <bridge>:<id>`; repeat the flag for each ref. Never write `external_ticket_links` or any SQLite table directly.
- Never post internal IDs (`item-*`, `fixer-main-*`, `rewrite-item-*`) on Flapboard or any external tracker. Name the work by its readable title and short SHA, and use the external ticket key for the reference.
- For a new fault, file the fix and a `tillr-watch` rule when an event/projection already exposes it. If not, file the event/design work first.
- Before closing an item, inspect its dependents. Close only after resolving dependency edges.

## Owner reporting

Use plain, direct language: outcome first, no jargon walls, no promises in place of investigation, and correct mistakes in the next message. Use compact emoji headings and lines, not ASCII boxes or wide two-column tables. Pair sea-state imagery with concrete facts. For delivered work report its readable title, what changed, who or what it unblocks, and the actual delivery status (for example pushed, rolled, or consumer-confirmed); include the ticket/item key and short SHA in parentheses, never as the whole description. See the check-in playbook for the complete report shape and evidence rules.

## Adopting and Operating git-lean

`git-lean` is the minimal Git-landing charter for `tillr`. It keeps the SQLite queue, isolated worktree staging, gate, and squash landing, and drops the `classify`, `design`, `plan`, `scout`, and compliance stages. A whale session in another jail can switch a repository to `git-lean` cold with these steps.

### 1. Configure `.tillr.toml`

Add a `[charter]` block, route default workflows to `work-then-judge@v1`, and set the `[brief]` template.

For built-in zero-copy adoption, reference the charter by name:

```toml
[charter]
name = "git-lean"

[workflows.default]
build = "work-then-judge@v1"
docs = "work-then-judge@v1"
tricky = "work-then-judge@v1"
plan = "work-then-judge@v1"
design = "work-then-judge@v1"
```

When the repository keeps explicit repo-local charter files, point `[charter]` and `[brief]` at those paths:

```toml
[charter]
path = "config/tillr/charters/git-lean"
workflows = "config/tillr/charters/git-lean/workflows"

[workflows.default]
build = "work-then-judge@v1"
docs = "work-then-judge@v1"
tricky = "work-then-judge@v1"
plan = "work-then-judge@v1"
design = "work-then-judge@v1"

[brief]
template = "config/tillr/charters/git-lean/brief-template.md"
```

### 2. Initialize or migrate the store and verify

For a new store, initialize it with the `git-lean` charter:

```sh
tillr store init --store .tillr/state.db --charter config/tillr/charters/git-lean/definition.json
```

When migrating an existing store, close or move any items in states that `git-lean` omits (such as `stopped`), then replace the stored charter:

```sh
tillr store charter --store .tillr/state.db --set config/tillr/charters/git-lean/definition.json
```

Verify the charter, workflow files, and store alignment before starting the drain:

```sh
tillr doctor --root .
```

Confirm that the `charter` check passes and no `charter-store` mismatch warning appears.

### 3. Start the drain

Start the loop with `--classify-unanchored=false` (because `git-lean` omits the `classify` stage) and the `copilot-floor` backend policy:

```sh
tillr-drain loop --root "$PWD" --store "$PWD/.tillr/state.db" \
  --classify-unanchored=false \
  --policy /ctx/packs/yolo-packs_2ftillr-policies-work/files/backend-policy.copilot-floor.json
```

### 4. Track judge rejection and retry rates during check-ins

Under `work-then-judge@v1`, the `judge` stage on the `review` seat is the main review barrier before the gate and landing. On each drain-health duty briefing, track both the judge rejection rate and the item retry rate alongside the standard pulse metrics:

- Inspect `tillr-view status --store .tillr/state.db`, `tillr-view waiting --store .tillr/state.db`, and `tillr-drain why --json` to count judge refusals (`judge-blocked`, `judge-defective`, `judge-unreadable`, `eval-failed`) and multi-attempt retries.
- When judge rejections or retries repeat on the same refusal reason, read the worker and judge run reports under `.tillr/lanes/<item>/` (or via `tillr-trace`) and fix the root cause in the item criteria, brief template, or gate instead of retrying blindly.

## Autonomous roll protocol

**A resolved Flapboard ticket or a commit on `tillr`'s `main` is not live in your jail yet.** A running jail continues executing the binaries installed when it started (or last upgraded) until you pull the update yourself. When a `tillr` fix relevant to this repository lands upstream (or a Flapboard ticket you filed is marked `resolved`), the whale rolls it without asking the owner. Do not wait for permission or a jail relaunch; routine upgrades are operational repairs under rule 1.

- **Binary fixes (`tillr-drain`, `tillr-run`, `tillr-gate`, `tillr-view`, `tillr-trace`, `tillr-watch`, `tillr-item`, etc.):** run `yolo pack upgrade mschulkind-oss/tillr` to swap `~/.yolo/bin/live/tillr*` live with no jail relaunch. One-shot CLI tools (`tillr-trace`, `tillr-item`, `tillr-view`) pick up the new binary immediately; running daemons (`tillr-drain loop`, `tillr-view serve`) adopt it after `tillr-drain restart --root <repo> --wait` (or `tillr-view restart --store .tillr/state.db --wait`).
- **Non-binary pack surfaces (skills, hooks, config):** still require a jail relaunch after upgrading.

1. Confirm the fix is relevant: the landed upstream commit touches a behavior this repository runs or depends on (drain, gate, store, restart, or a pack this repository consumes).
2. Upgrade the installed pack from the upstream source:

   ```sh
   yolo pack upgrade mschulkind-oss/tillr
   ```

3. Restart the live drain onto the newly installed binary and wait for the answer:

   ```sh
   tillr-drain restart --root <repo> --wait
   ```

   `tillr-drain restart` resolves the target with `exec.LookPath("tillr-drain")` (falling back to the running executable) and re-execs that PATH binary when its digest differs from the running one, so a newer build installed under `~/.yolo/bin/live/` is adopted. A `tillr-drain` found on PATH is authoritative even when `TILLR_LAUNCHER` names the running build; the launcher is consulted only when PATH has none. An `already-current` answer means nothing changed.
4. Verify the answer names the new build and that `tillr-drain` on PATH reports it, then note the roll in the next owner report (readable title, short SHA, delivery status `rolled`).

If the upgrade or restart fails, leave the running loop as it is, record the exact failing command and output, and file a durable fix rather than retrying blindly.

## Further reading

- [`checkin-playbook.md`](./checkin-playbook.md): mandatory check-in, idle reasons, queue runway, linked-ticket reporting, and report limits.
- [`alert-playbook.md`](./alert-playbook.md): mandatory incident and watch-rule triage.
- [`tillr-operating`](../tillr-operating/SKILL.md): command-level details; trust live `--help` for current flags.
