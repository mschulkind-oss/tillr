---
title: "tillr Glossary"
status: accepted
stage: CURRENT
summary: "Canonical definitions for tillr domain terms with explicit boundary exclusions."
---

# tillr Glossary

Canonical definitions for `tillr` domain terms. Each definition should survive substitution in specs and discussions; exclusions mark the boundary against neighboring concepts.

- **Owner**: The single human who owns the repository and its policy, sets direction and charters, and answers genuine product, policy, spending, or irreversible decisions.
  - *Does not include:* Automated agents, lane workers, or multi-human team approval boards.
- **Whale**: The optional coordinating AI session that operates `tillr` on the owner's behalf (filing items, starting and watching the drain, clearing faults, and recording delegated decisions under `whale`).
  - *Does not include:* A **Lane** worker executing inside a single worktree, or the **Owner**.
- **Item**: A discrete unit of queued work in the **Store**, carrying its state, prerequisites, acceptance criteria, rank, and run history.
  - *Does not include:* Cross-project coordination tickets in an external tracker, or untracked scratch notes.
- **Store**: The machine-local, untracked SQLite database (`.tillr/state.db`) holding queued items, dependency edges, leases, runs, verdicts, machine-local lane targets, and the append-only event log.
  - *Does not include:* Tracked repository documents, Git history, or shared cross-machine state.
- **Charter (Definition)**: A pluggable workflow rulebook (such as `git-lean` or a custom hook-based definition) declaring valid item states, role mappings (`ready`, `blocked`, `closed`, `finished`), prerequisites, and completion behavior.
  - *Does not include:* The repository's [project charter](charter.md) (which defines project scope and boundaries), or hardcoded language/Git logic in `tillr` core.
- **Seat**: A named workflow role (such as `build`, `design`, `plan`, `review`, or `verify`) mapped by a backend policy to a specific adapter, model, and permission boundary.
  - *Does not include:* An interactive chat session or a specific OS process.
- **Lane**: An isolated per-item execution workspace (`<lane-root>/<item-id>/worktree`) leased for one run so concurrent workers do not overwrite each other or the main checkout.
  - *Does not include:* The main repository checkout or a permanent Git branch.
- **Drain Loop**: The continuous execution loop (`tillr-drain loop`) that plans ready items, dispatches runs onto lanes, collects independent verdicts, gates candidates, and triggers charter completion until the queue is empty or stopped.
  - *Does not include:* One-off manual CLI invocations of `tillr-run` or `tillr-gate` outside the loop.
- **Keeper**: The supervisory wrapper (`tillr-drain keep`) that runs the **Drain Loop**, restarts it across rolled binary upgrades or transient exits, and preserves continuous forward motion.
  - *Does not include:* The **Drain Loop**'s internal per-item scheduling logic, or OS process supervision outside `tillr`.
- **Watcher**: An event-stream monitor (`tillr-watch`) that evaluates rules over the store's event log, deduplicates alerts, wakes an operator or subagent only on actionable episodes, and settles alerts once resolved.
  - *Does not include:* An active **Drain Loop** worker or a general cross-project ticket watcher.
- **Gate**: The verification runner (`tillr-gate`) that executes declared repository checks against a candidate commit (or base commit during replay) under load-invariant budgets and records evidence-backed results.
  - *Does not include:* Subjective code review by a model, or post-merge release publishing.
- **Landing**: The atomic completion step (`tillr-land`, under `git-lean`) that merges and squashes a verified candidate onto the trunk branch under a lock and records both gated and landed trees.
  - *Does not include:* Opening a GitHub pull request or pushing to a remote repository (publishing is configured separately).
- **Verdict**: A recorded judgment (`pass`, `fail`, or `cannot-judge`) on an item's acceptance criterion, backed by evidence pointers and constrained so no actor judges its own work.
  - *Does not include:* Informal prose commentary in a log without a recorded criterion outcome.
- **Evidence Packet**: The structured record stored with a mechanical or delegated action naming the actor, target, policy predicate, primary record pointers, expected effect, and reversal path.
  - *Does not include:* Narrative summaries written from memory without checkable record pointers.
- **Meta-Loop**: A supervisory loop (`tillr-audit` and related audit passes) that inspects recurring failure shapes across runs, alerts, and spend to eliminate bug classes structurally rather than patching individual symptoms.
  - *Does not include:* Instance-level retries or single-item repair runs inside the **Drain Loop**.
