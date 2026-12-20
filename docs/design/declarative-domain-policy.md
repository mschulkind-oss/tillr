---
title: "Declarative domain policy: separating tillr core from Git-landing specifics through statemap-bound TOML packs"
author: "Agent"
date: 2026-12-06
status: accepted
stage: DECIDED
next: "Wait for statemap core migrations to complete, then advance P1 (declarative-review-loops.md), P2 (declarative-escalation-ladders.md), and P3 (portable-domain-packs.md)."
depends-on:
  - ../reference/statemap.md
  - tillr-state-machines.md
  - tillr-core-and-git-landing.md
  - escalation-ladder.md
tags: [tillr, design, architecture, boundaries, declarative-policy, domain-packs, chart]
summary: "Umbrella architecture establishing the core-vs.-domain boundary for declarative review loops, escalation ladders, and portable domain packs (borrowing Gas City's best ideas without gc runtime coupling), sequenced explicitly after statemap core migrations so git-landing and non-Git consumers like chart are peer packs."
vantage:
  status-chip: true
---

# `tillr` core executes verified graphs; domain packs declare loops, ladders, and Git-landing policy

**Status:** 2026-12-06. Nothing built; grounded against `HEAD` (`fae4dc7d9a71`) and [`gascity-borrowing.md`](../research/gascity-borrowing.md). Sequenced **after** the `statemap` core migrations. Every `D-DDP` decision below is a designer decision (not an owner ruling; the owner may overturn any of them).

> **In short.** `tillr` core should own only domain-agnostic execution machinery - queues, item graphs, `statemap`-verified transition routers, a generic loop engine, a generic escalation router, and a generic pack loader - while every Git-landing rule (diff review, compliance readers, trunk-broken holds, merge-conflict ladders) moves into a declarative `git-landing` domain pack so non-Git consumers like **`chart`** ship peer packs with zero core forks.

**Why it matters.** Today [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) separates item states into `definition.json`, but post-gate review loops (`tools/tillr-drain/internal/postgatereview/`), escalation tables (`tools/tillr-drain/holdrules/holdrules.go`), and Git-specific hold reasons remain hardcoded in Go inside `tools/tillr-drain/`, forcing any non-Git consumer (`chart`) to work around Git assumptions baked into the drain.

**The shape.** Three-layer separation - `statemap` `.sm` topology in core, strict TOML declarative policy in domain packs (P1 review loops, P2 escalation ladders, P3 portable packs), and strict JSON wire envelopes - with `git-landing` extracted as the first-party embedded default pack.

**Cost.** Adds a strict TOML policy loader (`github.com/pelletier/go-toml/v2` with `DisallowUnknownFields()`) and three schema validators (`reviewloops`, `escalation`, `pack` - kept distinct from the existing `tools/tillr/loops/` audit-loop package) in `tools/tillr`, and migrates hardcoded post-gate review and hold-rule tables out of `tools/tillr-drain/` into the embedded `git-landing` pack. Existing repositories with no pack config continue working unchanged via the embedded default.

**Start at [§2](#2-the-core-vs-domain-boundary)** for the core-vs.-domain split, and [§4](#4-sub-design-map-and-sequencing) for the P1–P3 build order after `statemap`.

**Needs your ruling:** None - [`OQ-DDP1`](#OQ-DDP1) is withdrawn and superseded by designer decision [`D-DDP5`](#D-DDP5) (all five designer's decisions [`D-DDP1`](#D-DDP1)–[`D-DDP5`](#D-DDP5) may be overturned by the owner). Downstream sub-design open questions live in P1 ([`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1)) and P3 ([`OQ-PDP1`](./portable-domain-packs.md#OQ-PDP1)).

**Reads with:** [`gascity-borrowing.md`](../research/gascity-borrowing.md) (source-verified Gas City inventory and format comparison), [`declarative-review-loops.md`](./declarative-review-loops.md) (P1), [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) (P2), [`portable-domain-packs.md`](./portable-domain-packs.md) (P3), [`statemap.md`](../reference/statemap.md) (prerequisite `.sm` verifier/codegen), and [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) (founding charter split).

---

## 1. Problem and Positioning

`tillr` already established in [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) that the core is general machinery of queues and graphs while Git landing is one charter (`definition.json`) on top of it. In practice, three large policy surfaces still live as hardcoded Go inside `tools/tillr-drain/`:

1. **Post-gate review and iteration loops:** `tools/tillr-drain/internal/postgatereview/` (`classify.go`, `readers.go`, `route.go`, `runner.go`), `internal/diffreview/`, and `internal/reviewcheck/` hardcode Git diff review, compliance reading, worktree-hygiene retries, and return-to-builder routing.
2. **Escalation ladders and hold rules:** `tools/tillr-drain/holdrules/holdrules.go` (`holdrules.Rules`) and `tools/tillr-drain/internal/escalation/` hardcode one fixed table of Git-centric hold reasons (`trunk-broken`, `conflict-fix`, `gate-stalled`, `gate-stall-rerun`, `fork-held`) alongside generic core holds (`dependency-cycle`, `dependency-target-missing`, `backend-window`, `complete-item-fault`).
3. **Workflow duplication and packaging:** `config/tillr/workflows/*.json` repeats large inline prompt strings and boilerplate across eight separate JSON files without inheritance (`extends`), parameterization (`[vars]`), prompt-file shadowing (`description_file`), or portable pack bundling (`packs.lock` + `[[patches]]`).

[`gascity-borrowing.md`](../research/gascity-borrowing.md) audited [`gastownhall/gascity`](https://github.com/gastownhall/gascity) and found clean, battle-tested declarative patterns for all three surfaces. **We borrow the ideas, not the runtime:** `tillr` does not adopt `gc`, Dolt, `beads`, or tmux, and does not maintain bi-directional `gc` compiler coupling ([`D-DDP1`](#D-DDP1)).

---

## 2. The Core vs. Domain Boundary

**Core vs. Domain separation is a first-class architectural rule.** No Git-landing concept (diffs, commits, branches, rebases, worktree hygiene, trunk proofs, code-review readers, or Git-specific escalation rungs) may be hardcoded in `tillr` core once P1–P3 land.

```mermaid
flowchart TB
  subgraph Core["tillr Core (domain-agnostic Go engine)"]
    SM["statemap .sm routers<br/>(verified core transitions)"]
    LE["Loop & Check Engine (P1)<br/>(extends, vars, 0/75/78 check, scopes)"]
    EE["Escalation & Hold Engine (P2)<br/>(rung routing, retry/exhaustion, handler registry)"]
    PL["Pack Loader & Patcher (P3)<br/>(packs.lock, [[patches]], secret-by-pointer)"]
    ST["Ephemeral SQLite Store & Seat Policy"]
  end

  subgraph GitPack["Domain Pack: git-landing (embedded default)"]
    GLC["charter/definition.json<br/>(in-queue -> landed)"]
    GLL["loops/*.toml<br/>(diff-review, compliance, hygiene)"]
    GLE["escalation/*.toml<br/>(worker->designer->whale->owner + Git holds)"]
    GLK["checks/*.json & watch/*.toml"]
  end

  subgraph ChartPack["Domain Pack: chart (non-Git consumer)"]
    CHC["charter/definition.json<br/>(custom states & hook completion)"]
    CHL["loops/*.toml<br/>(artifact/data review-fix loops)"]
    CHE["escalation/*.toml<br/>(custom rungs & domain holds)"]
    CHK["credentials.toml<br/>(env:/file:/helper pointers)"]
  end

  GitPack --> PL
  ChartPack --> PL
  PL --> LE
  PL --> EE
  LE --> SM
  EE --> SM
  SM --> ST
```

| Concern | Lives in `tillr` Core | Lives in a Domain Pack (`git-landing`, `chart`, ...) |
| :--- | :--- | :--- |
| **State-machine topology & invariants** | Core `.sm` specs (`Item`, `Run`, `Lease`, `Hold`, `BackendClosure`) verified by `tools/statemap` | Domain-specific states & transitions declared in `charter/definition.json` and domain hold tables |
| **Workflow & review-loop execution** | Generic DAG compiler (`extends`, `[vars]`, `condition`) and `[check]` loop engine (`0`/`75`/`78`/nonzero) | Concrete workflows (`planned-build`, `post-gate-review`), review criteria, prompt `assets/*.md`, check commands |
| **Escalation & hold routing** | Generic ladder evaluator, transient retry engine, and live `HandlerKind`/`HandlerID` registry | Concrete rung chains (`worker -> designer -> whale -> owner` vs. `chart`'s rungs) and domain hold reasons (`trunk-broken`, `conflict-fix` vs. `chart` data/API holds) |
| **Packaging, overrides & secrets** | Pack resolver, `packs.lock` verifier, `[[patches.*]]` merger, secret-by-pointer `credentials.toml` loader | Pack manifests (`pack.toml`), pinned imports, repo-local `[[patches.*]]`, domain watch rules and hooks |
| **Git & landing mechanics** | **None.** Core invokes completion hooks or pack commands through explicit contracts | `tillr-gate`, `tillr-land`, diff-review readers, trunk-proof holds, worktree-hygiene checks |

**Domain pack** *(coined here)* means a self-contained directory (or embedded default bundle) declaring a consumer's charter, workflows/loops, escalation ladders, checks, watch rules, and prompt assets for `tillr` core. A domain pack never modifies core Go code.

---

## 3. Relationship to `statemap` and the Three-Format Split

### 3.1 Why `statemap` core migrations come first

`statemap` ([`statemap.md`](../reference/statemap.md)) is the structural floor beneath declarative domain policy:

- `statemap` proves statically that every core transition graph has zero dead-ends, zero unowned waits, zero unguarded self-loops, and zero terminal escapes, and generates compile-time Go `Handlers` interfaces.
- P1 review loops emit structured outcomes (`pass`, `not-yet`, `infra-retry`, `config-hold`, `hard-fail`) that feed directly into `statemap` events.
- P2 declarative escalation ladders bind every declared hold state and rung target to a real `.sm` state and a live registered Go handler - eliminating the prose-only mover failure mode statically at startup and in CI.

Building P1–P3 before `statemap` core migrations finish would bind declarative policy to legacy ad-hoc Go switches and force a second migration. Therefore, **all P1–P3 builds wait until the core drain routers are migrated to `.sm` specs.**

### 3.2 Three-format contract (`D-DDP2`, `D-DDP5`)

| Layer | Format | Strictness & Rationale |
| :--- | :--- | :--- |
| **Transition-graph topology** | `.sm` DSL (`tools/statemap`) | Line-oriented, zero-dependency static verifier + Go codegen; owns states, events, guards, witnesses, terminal monotonicity. |
| **Authored domain policy** | Strict TOML ([`D-DDP5`](#D-DDP5)) | Native `#` comments, multi-line strings, clean diffs, matches `.tillr.toml`, `tools/tillr-watch/rules/*.toml`, and `tools/tillr/reviewrules/rulebook.go`; `github.com/pelletier/go-toml/v2` (`DisallowUnknownFields()`) rejects unknown keys strictly with zero new dependencies. |
| **Wire envelopes & store charter** | Strict JSON | Keeps `record_version: 1` CLI/gate/verdict envelopes, `definition.json` store contract, and `--json` compiled-policy snapshots unchanged. |

---

## 4. Sub-Design Map and Sequencing

Each sub-design is independently shippable in strict priority order after `statemap` core migrations:

| Priority | Sub-design | What it extracts from core | Depends on |
| :--- | :--- | :--- | :--- |
| **P1** | [Declarative Review & Iteration Loops](./declarative-review-loops.md) | Hardcoded post-gate review/retry loops (`tools/tillr-drain/internal/postgatereview/`, `diffreview/`, `reviewcheck/`) and duplicated `config/tillr/workflows/*.json` boilerplate | `statemap` core migrations, [`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1) |
| **P2** | [Declarative Escalation Ladders & Retry/Exhaustion Policy](./declarative-escalation-ladders.md) | Hardcoded `holdrules.Rules` table and Git-specific hold/escalation routing (`tools/tillr-drain/holdrules/`, `internal/escalation/`) | `statemap` core migrations, P1 |
| **P3** | [Portable Domain Packs & No-Fork Overrides](./portable-domain-packs.md) | Extracts `git-landing` as an embedded default domain pack; adds `pack.toml`, `packs.lock`, `[[patches.*]]`, and secret-by-pointer `credentials.toml` so `chart` ships a first-class peer pack | P1, P2, [`OQ-PDP1`](./portable-domain-packs.md#OQ-PDP1) |

---

## 5. System-Wide Invariants and Failure Contract

- **Pure planning, separate effects:** Pack resolution, `extends` inheritance, `[[patches.*]]` application, and schema/handler binding all compile into an immutable, validated in-memory `EffectivePolicy` struct **before** any SQLite transaction opens or any worker runs.
- **Degenerate inputs:** An empty repo with no `pack.toml`, no `loops/`, and no `escalation/` loads the embedded `git-landing` default pack cleanly. Duplicate keys, unknown keys, cyclic `extends`, dangling handler IDs, or missing lockfile SHAs fail fast at startup (`tillr drain loop --check` exits 2) - never silently falling back to partial defaults.
- **Concurrency & one writer:** Compiled domain policy is read-only during a drain pass; live reload (when enabled) swaps an immutable `EffectivePolicy` pointer only at pass boundaries, never mid-transition.
- **Existing state:** Existing stores with no `pack.toml` continue using the embedded `git-landing` charter and default loops/ladders with zero migration required.
- **Forbidden behavior:** Core code must never branch on pack name (no `if pack.Name == "git-landing"` hacks in core), must never run network `git fetch` during an unattended drain pass, and must never log or interpolate raw secret values into shell commands or briefs.
- **What done looks like:** Running `tillr policy check --json` prints the resolved pack graph, compiled loops, bound escalation handlers, and `.sm` cross-checks with exit 0; a minimal non-Git `chart` fixture pack runs end-to-end through `tillr-drain` with custom states, custom review loop, and custom escalation ladder without a `.git` directory.

---

## 6. Open Questions

None - [`OQ-DDP1`](#OQ-DDP1) is withdrawn under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and superseded by designer decision [`D-DDP5`](#D-DDP5) in the [Decision Ledger](#decision-ledger) below (the owner may overturn it). Downstream sub-design open questions live in [`declarative-review-loops.md`](./declarative-review-loops.md) ([`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1)) and [`portable-domain-packs.md`](./portable-domain-packs.md) ([`OQ-PDP1`](./portable-domain-packs.md#OQ-PDP1)).

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DDP1"></a>`D-DDP1` | **Designer's decision (owner may overturn):** Borrow Gas City's declarative concepts into `tillr`-native engines; do not add bi-directional `gc` runtime, Dolt/beads, or tmux coupling. | 2026-12-06 | [§1](#1-problem-and-positioning) | not built |
| <a id="D-DDP2"></a>`D-DDP2` | **Designer's decision (owner may overturn):** Keep `.sm` strictly for `statemap` transition-graph topology and strict JSON for wire envelopes / `definition.json`. | 2026-12-06 | [§3.2](#32-three-format-contract-d-ddp2-d-ddp5) | not built |
| <a id="D-DDP3"></a>`D-DDP3` | **Designer's decision (owner may overturn):** Sequence all P1–P3 builds strictly after `statemap` core migrations finish so declarative loops and ladders bind to verified `.sm` routers once. | 2026-12-06 | [§3.1](#31-why-statemap-core-migrations-come-first) | not built |
| <a id="D-DDP4"></a>`D-DDP4` | **Designer's decision (owner may overturn):** Embed the `git-landing` domain pack in the `tillr` binary as the zero-config default while forbidding core code from branching on pack name. | 2026-12-06 | [§2](#2-the-core-vs-domain-boundary) | not built |
| <a id="D-DDP5"></a><a id="OQ-DDP1"></a>`D-DDP5` ([`OQ-DDP1`](#OQ-DDP1)) | **Designer's decision (owner may overturn); [`OQ-DDP1`](#OQ-DDP1) withdrawn / superseded:** Author new domain policy files (review loops, escalation ladders, pack manifests, `packs.lock`, `credentials.toml`) in strict TOML decoded with `github.com/pelletier/go-toml/v2` (`DisallowUnknownFields()`), matching existing `.tillr.toml`, `tools/tillr-watch/rules/*.toml`, and `tools/tillr/reviewrules/rulebook.go`; keep strict JSON for `definition.json`, `record_version: 1` wire envelopes, and `--json` compiled-policy snapshots. **Rejected:** JSON everywhere for new policy (Option B), which leaves TOML in the binary for existing rules while losing `#` comments and clean multi-line diffs. | 2026-12-06 | [§3.2](#32-three-format-contract-d-ddp2-d-ddp5) | not built |
