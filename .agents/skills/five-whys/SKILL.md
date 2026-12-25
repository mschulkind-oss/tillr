---
name: five-whys
description: Use when auditing a batch of recent bugs, incidents, or a 24-hour fix window ("run 5-whys on the bugs we fixed", "why did these get through our tests", "what structural guardrails are missing") to run a Three-Legged 5-Whys across technical root cause, test/gate escape, and runtime detection/recovery gaps, producing concrete class-eliminating preventions.
---

# Three-Legged 5-Whys — Bug-Batch & Escape-Analysis Playbook

Use this skill after any intense fix wave, multi-hour drain run, or recurring incident cluster to turn individual bug fixes into **structural preventions** that eliminate whole classes of defects permanently.

## Core Principles

1. **Always delegate cold.** Never run a 5-Whys audit from coordinator memory in a long-lived session. Dispatch one or more cold, read-only `scout` subagents over the actual commit history, gate receipts, state-machine specs, and runtime logs.
2. **Group into root-cause families, not isolated commits.** A 24-hour window with 25 fix commits usually collapses into 5–8 underlying families. Find the unifying boundary where a distinction existed in one layer and disappeared at the next (for example: *retry vs. resume*, *process exit vs. useful progress*, *partial coverage vs. unavailable*, *protected artifact vs. disposable scratch*, *wall time vs. accounted CPU*).
3. **Never stop at Leg 1.** Fixing the code bug without asking *why tests let it through* and *why runtime detection/self-healing didn't catch it* guarantees the next variant of the same bug will ship again.
4. **Stay honest about evidence.** Distinguish verified commit/log facts from engineering hypotheses; never claim a specific gate skipped a check or a specific alert failed to fire without checking the actual receipt or event trace.
5. **Every family ends in a mechanical prevention.** "Be more careful" and "add a comment" are banned outputs. Every prevention must name a concrete guardrail — an AST/lint check, a `statemap` liveness rule, a deterministic simulation (DST) oracle, a typed contract boundary, or a contradiction alarm — with a mechanical acceptance check.

## The Three-Legged 5-Whys Protocol

Choose the scope (for example: commits in the last 24 hours, a release wave, or a single high-severity incident cluster) and gather the raw evidence first:

- `git log --since="<window>" --oneline` (do not filter only by `^fix` — important fixes often land under `test:`, `refactor:`, or `docs:`).
- Representative `git show --stat` and diffs for the highest-impact fixes.
- Live runtime symptoms, hold/fault counts, or alert logs when auditing an active system.

Cluster the fixes into **5–8 root-cause families**. For **each family**, trace all three legs down to the structural cause (usually 4–5 steps deep — stop when you hit a missing invariant, missing boundary contract, or missing mechanical check):

### Leg 1 — Technical & Design Root Cause (*Why did the bug happen?*)
- Trace from the visible symptom back to the architectural choice that made the bug easy to introduce.
- Ask: *Which distinction was represented by a convention, string, or implicit assumption instead of a typed, durable contract?*
- Ask: *What would the design have looked like if this bug were impossible to express?*

### Leg 2 — Testing, Gate & Statemap Escape (*Why did verification let it through?*)
- Trace why unit tests, integration tests, Landlock/sandbox gates, `.sm` statemaps, and DST did not fail before the bug reached `main` or production.
- Common escape patterns to check explicitly:
  - **Clean-fixture blindness:** fresh single-node or empty-store fixtures that erase prior state, old schemas, or retained sessions.
  - **Endpoint-only assertions:** checking that *some* label, exit, or launch occurred without asserting provenance, multi-pass settlement, or exactly-once budget accounting.
  - **Unrestricted test environment:** mocked launchers or host-wide paths that skip real shims, Landlock read edges, nested path-length limits, or production process boundaries.
  - **Structural-only liveness:** state-machine checks that count manual operator/rescue edges or self-loops as valid liveness.

### Leg 3 — Runtime Detection & Recovery Gap (*Why didn't the system catch or heal it?*)
- Trace why runtime telemetry, watch alerts, or automatic self-healing failed to surface or repair the defect promptly.
- Ask: *Did downstream recovery act on a coarse label already stripped of provenance?*
- Ask: *What contradiction in durable state (orphaned exit, spent-without-receipt budget, ownerless fault hold, stale binding) should trigger an automatic alarm or self-heal?*

## Required Output Structure

Produce one crisp, prose-first report with three sections:

1. **Verdict (1 short paragraph):** State the unifying pattern across the window and the highest-return architectural shift, plus scope/confidence bounds (what was verified vs. inferred).
2. **Root-Cause Families (5–8 numbered sections):** Each with:
   - **Evidence:** exact commit SHAs, files, or incident IDs.
   - **Technical (Leg 1):** concise `A → B → C → D → root cause` chain.
   - **Escape (Leg 2):** concise `A → B → C → D → verification gap` chain.
   - **Recovery (Leg 3):** concise `A → B → C → D → observability/self-heal gap` chain.
3. **Structural Preventions Table (5–7 items):** Sequenced by milestone/priority, each with:
   - **Milestone / Priority**
   - **Guardrail** (concrete code, AST, `statemap`, DST, or telemetry change)
   - **Mechanical Acceptance** (the exact mutation, canary, or DST invariant that fails if the bug class returns)

## Closing the Loop

A 5-Whys report is unfinished until its preventions enter the execution queue:
- Map each structural prevention to its owning milestone in `docs/roadmap.md`.
- File concrete, testable work items for any prevention not already queued.
- Keep the skill lightweight and general so it can be reused at the end of every major milestone window and elevated to a shared portfolio skill later.
