---
title: "tillr Operating Principles"
status: accepted
stage: CURRENT
summary: "Index of adopted engineering principles, tillr-specific invariants, trade-off tie-breakers, and standing owner rulings with enforcement pointers."
---

# tillr Operating Principles

These principles govern how `tillr` is designed, changed, verified, and operated. General engineering principles link to their single-source cards; `tillr`-specific invariants and standing rulings are indexed here with links to their canonical reference pages and enforcement points.

## Adopted General Principles

| Principle | One-line rule and sharp test | Canonical card |
| :--- | :--- | :--- |
| `principle-zero` | Fix recurring violations structurally, never "remember next time." **Sharp test:** *Does this fix remove a decision someone has to remember, or does it add one?* | [principle-zero](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/principle-zero.md) |
| `lawyer-mode` | A defined term must survive substitution, and a concept must survive deletion. **Sharp test:** *Can this term be swapped for its definition and still read as the same claim, and can this concept be removed and break something you can name?* | [lawyer-mode](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/lawyer-mode.md) |
| `truthful-observable-state` | State and audits report what happened; missing data is not zero, and an unrun check is not a pass. **Sharp test:** *Can every number or badge on this surface be traced back to a specific recorded event, and does a gap in the record show up as a gap rather than a good result?* | [truthful-observable-state](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/truthful-observable-state.md) |
| `human-operable-automation` | Automation uses the same supported interfaces a human does; there is no agent-only side channel. **Sharp test:** *Delete the agent. Can a human still perform this exact operation, and inspect the result, through a documented interface?* | [human-operable-automation](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/human-operable-automation.md) |
| `authority-not-approval` | Classify operations as mechanical, delegated, or owner-only; no actor judges its own work. **Sharp test:** *If this request goes to the owner, does the owner contribute judgment or information, or only keystrokes?* | [authority-not-approval](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/authority-not-approval.md) |
| `scoped-autonomy` | Authority is explicit, dated, and bounded; silence is never a default. **Sharp test:** *If this choice is wrong, who finds out, and how much has to be undone?* | [scoped-autonomy](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/scoped-autonomy.md) |
| `prose-plus-mechanical-enforcement` | Pair flexible prose judgment with non-bypassable mechanical checkpoints across harnesses and CLI gates. **Sharp test:** *If an agent is tired, compacted, or rushing, can it skip this required step and still report completion?* | [prose-plus-mechanical-enforcement](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/prose-plus-mechanical-enforcement.md) |
| `two-loop-improvement` | Separate instance loops that fix today's item from meta-loops that eliminate recurring bug classes structurally. **Sharp test:** *Are we patching this failure shape for the third time, or changing the system so a fourth occurrence cannot happen?* | [two-loop-improvement](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/two-loop-improvement.md) |
| `three-step-operator-loop` | See what the agent is doing, hold the goal, and correct early before drift compounds. **Sharp test:** *Is the operator's inspection-and-correction cycle shorter than the time it takes the work to commit to a direction?* | [three-step-operator-loop](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/three-step-operator-loop.md) |
| `visibility-with-behavior` | Ship every mechanism alongside the surface that lets an operator watch it work and watch it fail. **Sharp test:** *Can the operator watch this mechanism work, and watch it fail, from outside the program in the change that introduces it?* | [visibility-with-behavior](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/visibility-with-behavior.md) |
| `pure-planning-separate-effects` | Compute an inspectable plan; execute it at one explicit effectful boundary. **Sharp test:** *Can the plan be printed, inspected, and executed against a different target without recomputing the decision?* | [pure-planning-separate-effects](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/pure-planning-separate-effects.md) |
| `tests-use-consumer-interfaces` | Tests drive the boundary real callers use, not a private seam invented for the test. **Sharp test:** *Does this test call the same entry point and pass the same data a real consumer passes?* | [tests-use-consumer-interfaces](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/tests-use-consumer-interfaces.md) |
| `happy-path-principle` | Never dead-end a user: every failure, refusal, empty state, and success names the concrete next step. **Sharp test:** *Can the user act on this message right now, without doing any research, and reach what they originally asked for?* | [happy-path-principle](https://github.com/mschulkind-oss/matt-craft/blob/main/skills/engineering-principles/references/happy-path-principle.md) |

## tillr-Specific Invariants (Index)

Canonical details live in [tillr principles](reference/tillr-principles.md), [Operating rulings](reference/operating-rulings.md), [Authority, not approval](reference/authority-not-approval.md), [Landing principles](design/landing-principles.md), and [The momentum principle](design/momentum-principle.md).

1. **Charter-agnostic core.** The core store, queue, and dispatch machinery carry no Git or language assumptions; domain rules live in pluggable charters and repository gate configs.
   - **Enforced by:** `tools/tillr/store`, `tools/tillr-item`, `tools/tillr/definition`, and [tillr principles](reference/tillr-principles.md#what-stays-out-of-the-core).
2. **The pile is the only throttle.** The drain loop runs without tick, spend, or token ceilings; only an operator stop, an explicit fault, or `--exit-when-drained` stops it.
   - **Enforced by:** `tools/tillr-drain/drain/loop.go` (`--max-ticks` / `--max-spend-usd` / `--max-tokens` refusal tests) and [The momentum principle](design/momentum-principle.md).
3. **Zero `tillr` leakage into tracked repository documents.** Tracked Markdown files never carry `tillr` comment markers, item IDs, or external tracker IDs; roadmaps remain optional.
   - **Enforced by:** [Operating rulings §3.9](reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents) and `tools/gate/roadmap_sections.go`.
4. **Independent verdicts and honest failure classes.** No actor judges its own work, and "could not run" never shares a verdict class with "ran and said no."
   - **Enforced by:** `tools/tillr-item/item/judge.go` (`checkIndependence`), `tools/tillr-gate`, and [Authority, not approval](reference/authority-not-approval.md).
5. **No silent fallbacks; store stays machine-local.** Each stage has one explicit storage path; `.tillr/state.db` is never committed or shared across machines.
   - **Enforced by:** `.gitignore`, `tools/tillr/store`, and [tillr storage](design/tillr-storage.md#21-standing-constraints-and-owner-rulings).
6. **Every alarm names its responder.** An alarm kind without a named agent, instructions, authority, and concrete next action is retired or converted.
   - **Enforced by:** [Alarm responders](design/alarm-responders.md) and [Operating rulings §3.10](reference/operating-rulings.md#310-every-alarm-names-its-responder-or-it-is-not-an-alarm).
7. **No `conflict-owner` or `obstacle-owner` holds.** Genuine product or policy choices route to `OQ-*` open questions in tracked design docs (`question-open`); mechanical faults route to `drain` or `whale`.
   - **Enforced by:** `tools/tillr-drain/contract/holds/hold-rules.json`, [The escalation ladder](design/escalation-ladder.md), and [Operating rulings §3.6](reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds).
8. **Direct-execution parity and load-invariant test budgets.** Strip redundant pre-worker ceremony, and measure gate budgets in load-invariant CPU time rather than noisy wall clock.
   - **Enforced by:** `config/tillr/gate-policy.json`, [Proportionate ceremony and drain velocity](design/proportionate-ceremony-and-drain-velocity.md), and [Operating rulings §3.2](reference/operating-rulings.md#32-load-invariant-test-budgets-and-machine-readable-profiling) and [§3.7](reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony).

## Trade-Off Tie-Breakers

When two valid engineering goals conflict, apply these tie-breakers in order:

1. **Explicit operator trade-offs** over hidden defaults. Expose clear controls for speed, cost, and verification rigor through charters, seats, and gate budgets rather than silently choosing on the operator's behalf.
2. **Total queue throughput** over single-item latency. Keep parallel lanes moving, allow CPU oversubscription when memory and I/O are healthy, and avoid global freezes ([Operating rulings §1.3](reference/operating-rulings.md#13-throughput-over-latency) and [§3.8](reference/operating-rulings.md#38-time-goodput-decentralized-aimd-lane-control-and-warm-cache-pre-pause-compaction)).
3. **Mechanical enforcement** over prose reminders (`principle-zero`). Turn repeated failure shapes into types, hooks, gates, or `.sm` state-machine guards.
4. **Charter-agnostic core and zero doc leakage** over local convenience shortcuts.
5. **Honest failures and explicit evidence** over silent fallbacks (`truthful-observable-state` and [Goldfish CLI conventions](https://github.com/mschulkind-oss/goldfish)). Never collapse "could not run" into "passed" or "failed," and never add silent fallback paths.

## Standing Rulings (Index)

Detailed standing owner rulings live in [Operating rulings](reference/operating-rulings.md). Key rulings in force:

- **2026-12-19: Spend circuit breakers route to the whale, not the owner.** Tripped spend or conflict-loop breakers resolve directly (overrule, land manually, retry, or split) without blocking on the owner. ([§1.9](reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner); **Enforced by:** drain circuit breakers and operator convention.)
- **2026-12-18: Correctness vs. efficiency seat routing and 45-minute worker timeout floor.** Route correctness-critical checks to strong seats and efficiency heuristics to cheaper seats; never lower worker wall timeouts below 45 minutes. ([§0.1](reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing) and [§0.4](reference/operating-rulings.md#04-no-arbitrary-short-timeouts); **Enforced by:** workflow definitions and `tillr-run` timeout defaults.)
- **2026-12-09: Time Goodput, decentralized AIMD, and warm-cache pause compaction.** Each jail regulates concurrency locally using memory/I/O PSI rails while keeping CPU PSI permissive, and compacts warm sessions before >5-minute pauses. ([§3.8](reference/operating-rulings.md#38-time-goodput-decentralized-aimd-lane-control-and-warm-cache-pre-pause-compaction); **Enforced by:** `tools/tillr-drain` lane controller and gate semaphore.)
- **2026-12-03: Pre-gate CPU budget line and judgment-based flake quarantine.** Run fast changed-package checks pre-merge under a CPU-time budget; run heavy suites post-merge on a schedule/commit threshold and quarantine only genuinely unrelated flakes. ([§3.1](reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable); **Enforced by:** `config/tillr/gate-policy.json` and `tools/tillr-gate`.)
- **2026-12-02: The whale is optional; abolish `operator_next`.** Steady-state drain work and routine recovery settle inside `tillr` without waking the whale or requiring operator keystrokes. ([§1.1](reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next); **Enforced by:** `tillr-watch` rules and drain self-healing.)
- **2026-11-12: The pile is the only throttle.** No tick, spend, or token budgets on the drain loop. ([Momentum principle](design/momentum-principle.md); **Enforced by:** `tillr-drain loop` CLI validation and tests.)
