---
title: "tillr principles — composable agentic loops, the two-loop rule, and mechanical checkpoints"
status: accepted
stage: CURRENT
updated: 2026-12-05
tags: [tillr, principles, architecture, charters, meta-loops, reference]
summary: "Establishes tillr's north star as a composable agentic-loop toolkit where git-landing is one pluggable charter, defines the five composable loop primitives, states the Two-Loop Rule separating instance execution from structural meta-loops, and codifies the Prose + Mechanical Enforcement Principle across agent harnesses."
---

# tillr principles

**Reads with:** [the core and the `git-landing` charter](../design/tillr-core-and-git-landing.md),
[Landing principles](../design/landing-principles.md),
[Authority, not approval](./authority-not-approval.md),
[Operating rulings](./operating-rulings.md),
[`statemap`](../design/statemap.md), and
[Composable audit and meta-loops](../design/composable-audit-loops.md).

---

## 1. North star: a composable agentic-loop toolkit

`tillr` is a **composable agentic-loop toolkit**, not a Go PR merger. Its core machinery — queues,
work-item graphs, leases, run records, independent verdicts, and event streams — knows nothing about
Git, Go, or pull requests.

**`git-landing` is one charter plugged into the loop engine**, defined by a data file
([`tools/tillr/definition/landing.json`](../../tools/tillr/definition/landing.json)) and a hook
program ([`tools/tillr-loop`](../../tools/tillr-loop/)). Any non-software or cross-functional
agentic workflow — incident triage, research synthesis, security/compliance audits, release
coordination, or design convergence — plugs in its own charter (`version: 1` definition plus
optional hook program) and inherits the same queue, verification, authority, and meta-loop
machinery without asking the core for special cases.

When a rule belongs only to landing code in Git, it lives in `git-landing` and
[Landing principles](../design/landing-principles.md). When a rule governs how autonomous agents
execute, verify, escalate, and self-improve across any charter, it lives here.

### What stays out of the core

Keeping the core charter-agnostic is a hard boundary ([Operating rulings §2.2](./operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)):

- **No Git or language assumptions in the core store or queue:** branches, merge-trees, test runners,
  and compiler checks belong in `git-landing` or repo-local gate configs, never in `tools/tillr/store`
  or `tools/tillr-item`.
- **Role states instead of hardcoded names:** charters declare their own state vocabularies and map
  them to core roles (`ready`, `blocked`, `closed`, `finished`), so a triage or research charter can
  use `investigating -> awaiting-owner -> resolved` without touching core dispatch logic.
- **Pluggable completion and audit hooks:** how an item finishes (`complete-item`) and how a
  supervisory loop verifies its own cycle (`tillr-audit`) are configured per charter rather than
  compiled into one workflow.

---

## 2. The five composable loop primitives

Every `tillr` deployment is composed from five orthogonal primitives. Each primitive has a narrow
contract so teams can swap charters, transition specs, gates, or meta-loops independently:

| # | Primitive | Role | Canonical home |
| :--- | :--- | :--- | :--- |
| 1 | **Queue & Work Items** | Durable store of ranked items, dependency edges, leases, runs, and append-only event history. | `tools/tillr-item`, `tools/tillr/store` |
| 2 | **Charter / Definition** | Pluggable domain contract (`git-landing`, triage, research, etc.) declaring state vocabularies, role states (`ready`, `blocked`, `closed`, `finished`), prerequisites, default criteria, and completion hooks. | `tools/tillr/definition`, [Core & `git-landing`](../design/tillr-core-and-git-landing.md) |
| 3 | **Declared Transition Graph** | Declarative `.sm` state-machine specification that statically rejects dead-ends, unowned waits without timeouts, unguarded self-loops, and terminal escapes, while generating docs and compile-time routers. | [`statemap`](../design/statemap.md) |
| 4 | **Evidence & Verification Gate** | Independent, evidence-backed verdicts and load-invariant checks. No agent judges its own work ([Authority, not approval](./authority-not-approval.md#a-judge-never-judges-its-own-work)); "could not run" and "ran and said no" never share a class ([Landing principle 8](../design/landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)). | `tools/tillr-gate`, [Authority, not approval](./authority-not-approval.md) |
| 5 | **Composable Meta-Loops** | Pluggable supervisory loops — Audit, Watch-Response, Check-In, and Deep-Dive — that attach to any active charter to monitor health, settle alerts, surface recurring bug classes, and tighten invariants. | [Composable audit loops](../design/composable-audit-loops.md) |

---

## 3. The Two-Loop Rule

Autonomous systems that only run work items accumulate structural debt: they patch the same failure
shape ten times in ten tickets while burning spend and operator attention. `tillr` separates work
into two distinct loops:

- **Instance loops** execute individual work items and repair single faults — staging lanes, running
  workers, evaluating gates, landing changes, triaging individual alerts, and running targeted
  fixers. Instance loops optimize for throughput, isolation, and fast local recovery
  ([Operating rulings §1.3](./operating-rulings.md#13-throughput-over-latency)).
- **Meta-loops** inspect failure shapes **across** runs, alerts, handoffs, and spend records. When a
  structural pattern repeats (for example, `>= 3` incidents of the same failure shape or `>= 15%` of
  window spend), a meta-loop does not file a fourth symptom patch. Instead, it emits a concise
  **Brainstorm Brief** presenting 2–3 structural-impossibility options to the owner (following
  [Authority, not approval](./authority-not-approval.md#what-the-owner-is-asked): a real decision
  with evidence and trade-offs, never *"please run X"*), and drives the chosen change back into the
  charter, `.sm` transition graph, gate, or watch rules so the bug class cannot recur.

Instance loops keep today's queue moving. Meta-loops make tomorrow's failures impossible.

---

## 4. The Prose + Mechanical Enforcement Principle

Pure prose playbooks drift: long-lived coordinating sessions skip steps, summarize from memory,
forget to re-arm monitors, or rubber-stamp alerts. Pure scripts break on ambiguity: they cannot
distinguish a novel root cause from a stale symptom or judge whether a test failure is an unrelated
flake.

**Every `tillr` agentic loop pairs two layers:**

1. **Flexible prose guidance** stating *what* to inspect, compare, reason about, and judge in
   context (playbooks, briefs, and diagnostic checklists).
2. **Non-bypassable mechanical checkpoints** at specific points in the cycle — typed preconditions,
   required evidence artifacts, and postconditions verified by code rather than self-report.

Mechanical checkpoints are enforced **across harnesses** through a shared verifier contract:

- **Pi extensions and hooks** block cycle completion or turn exit until required checkpoints pass.
- **Claude Code hooks** (`Stop` / `PostToolUse`) invoke the same verifier and refuse completion on
  missing evidence or unsettled obligations.
- **CLI wrappers and store gates** (`tillr-audit`, `tillr-item`, `tillr-watch`) reject unverified
  transitions regardless of which agent or human invokes them.
- **`statemap` transition guards** reject structurally invalid routing edges at spec and compile
  time before a loop ever runs.

An agent retains full judgment inside the prose layer, but it **cannot silently skip** spawning a
fresh check-in subagent, recording stratified load-invariant metrics, settling every fired alert ID,
or re-arming the next monitor. When a checkpoint is worth keeping, enforce it mechanically; where
nothing enforces a rule yet, say so explicitly ([Landing principles](../design/landing-principles.md),
[Authority, not approval](./authority-not-approval.md#what-enforces-each-rule-today)).

---

## 5. How the principles compose

| Concern | Governing document |
| :--- | :--- |
| Core loop primitives, Two-Loop Rule, and Prose + Mechanical Enforcement | **This document** (`tillr-principles.md`) |
| `git-landing` transaction and drain throughput invariants | [Landing principles](../design/landing-principles.md) |
| Who decides, who judges, and what reaches the owner | [Authority, not approval](./authority-not-approval.md) |
| Standing owner policy for operating the drain in this repo | [Operating rulings](./operating-rulings.md) |
| Static 4-defect transition-graph verification and router generation | [`statemap`](../design/statemap.md) |
| Pluggable meta-loop configs, checkpoints, and built-in loops | [Composable audit loops](../design/composable-audit-loops.md) |
