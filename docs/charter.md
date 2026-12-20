---
title: "tillr Charter"
status: accepted
stage: CURRENT
summary: "Defines tillr's core thesis (steady forward motion with your hand on the tillr), single-operator audience, four-tier state and ephemerality model, standalone non-goals, and adjacent-layer boundaries."
---

# tillr Charter

**`tillr` gives a stack of work steady forward motion while keeping your hand on the tillr.**

Autonomous agents run into two problems when you give them real work. First, they often lack propulsion: an agent finishes a turn, hits a failed check, or stalls and waits for someone to push it forward. Second, once you give them propulsion, they drift off course over a longer stretch of work.

## Core Thesis and Working Model

`tillr` is built for a single human operator (the **owner**) who wants concurrent, multi-step work to finish without babysitting every turn and without giving up steering control.

`tillr` itself is purely **the momentum layer**, making no hidden product or policy judgments. It is mechanical machinery built from a small family of standalone CLI tools: a work-item queue and event log, isolated execution runs, evidence-backed verification gates, event watches, views, and pluggable **charters** (rulebooks that define what "done" means for a given domain, such as landing verified commits on a Git trunk or completing a multi-stage checklist). Used apart for one capability or composed together through charters to maintain forward momentum, those tools keep work moving while judgment enters only where you explicitly place it: in your specs, rulings, and answers, and in declared **seats** (named workflow roles, such as building, designing, or verifying, each mapped to a specific model, adapter, and permission boundary).

**Judges** (independent verification seats and automated checks) are how momentum avoids flying off the rails. They detect when work is veering off course and act as a **token- and cost-efficient escalation chain** that decides whether and how far to escalate: from a fast, cheap check or model, up to a stronger model when needed, and to the human owner only when genuine judgment or authority is required.

Wired together under a continuous drain loop, those tools keep work moving in parallel until the pile is empty (*the pile is the only throttle*), while surfacing clear steering points whenever you need to nudge the work back on course. Because the loop is built out of standalone tools rather than hidden in a monolith, you can also use individual pieces on their own (such as watching events, running a gated check, or benchmarking seats) without running the full loop.

### Charter and Workflow Charter Alignment

This document is the **project charter**: it states what `tillr` is, what it refuses to own, and how its state behaves. A **workflow charter** (such as the built-in `git-lean` charter or a custom hook-based charter) is the executable rulebook that turns those boundaries into states, prerequisites, verification gates, and completion rules for one repository or workflow. When upstream coordination layers attach provenance or trust metadata to incoming work, charters can also use that metadata to decide what runs unattended and what escalates. Both describe the same boundaries at two altitudes and share one vocabulary.

### Standalone by Design

`tillr` works standalone without any specific ticket board, document viewer, or container runtime, and adjacent tools work standalone as well. Overlap at the edges is expected when each tool runs solo; when paired, each keeps its own center of gravity and its own store.

## State, Storage, and Ephemerality

**Your repository owns your source of truth; `tillr` keeps only machine-local operational state.**

1. **Domain artifacts (owned by your repository, untouched by `tillr`):** Your Git history and plain tracked Markdown documents (designs, plans, and optional roadmaps). `tillr` reads them as plain files and never writes markers, comments, or tracker IDs into them.
2. **Local execution store (`.tillr/state.db`, untracked, machine-local):** Holds queued items, dependencies, leases, run records, verdicts, the append-only event log, hand-ordered non-roadmap ranks, and machine-local lane targets. It survives process kills and stays around as long as you need the run history, **but it is never committed to Git and never shared across machines**. If you wipe it, roadmap-backed work re-syncs cleanly from your repository's docs.
3. **Ephemeral workspace artifacts (disposable):** Per-item lane worktrees, build and gate caches, and transient locks or PIDs. Always safe to discard and recreate.
4. **Machine-local configuration (`~/.config/tillr/`, `.tillr/local.toml`):** Seat profiles, backend policies, and local bridge activation. Kept out of tracked repository files.

## Non-Goals

1. **No hidden product or policy judgment.** `tillr` executes declared rules and surfaces real decisions to the owner or bounded seats.
2. **No leakage into tracked repositories.** `tillr` never writes tool-specific comments, markers, or internal IDs into a repository's tracked Markdown or source files.
3. **No cross-project coordination or external trust gates.** Multi-repo ticketing, untrusted external intake, and outbound public approvals belong in a coordination layer.
4. **No OS or container sandboxing or credential brokering.** Confinement and host secret boundaries belong in the runtime environment.
5. **No interactive chat harness or multi-human team workflow.** `tillr` runs headless work for one operator's workspaces, either through external harness adapters or an optional native headless backend.

## What Stays Out

`tillr` owns mechanical execution momentum, isolated runs, evidence-backed verification gates, and steering surfaces. Adjacent concerns stay out:

| Adjacent layer | What stays out of `tillr` |
| :--- | :--- |
| **Cross-boundary coordination and human-gated DAGs** *(such as [Flapboard](https://github.com/mschulkind-oss/flapboard))* | Cross-project requests, branching discussions, external tracker intake and quarantine, and human approval queues. |
| **In-repo planning, design docs, and doc viewing** *(tracked `docs/`, viewed in tools such as [Vantage](https://github.com/mschulkind-oss/vantage))* | Authoring and reviewing specs, open questions, and roadmaps. `tillr` reads plain docs and never writes markers or tracker IDs into tracked repo files. |
| **Execution sandboxing and credential brokering** *(such as [yolo-jail](https://github.com/mschulkind-oss/yolo-jail))* | OS and container confinement, host mounts, and secret boundaries. |
| **Interactive agent harnesses and cross-tool spend ledgers** *(such as `Pi`, `Claude Code`, `agy`, and [TokenBadger](https://github.com/mschulkind-oss/tokenbadger))* | Interactive human-agent chat sessions and unified billing or usage ledgers across tools. `tillr` runs headless turns (via adapters or an optional native backend) and reads usage summaries. |
