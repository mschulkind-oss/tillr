---
title: "Declarative domain policy: separating tillr core from Git-landing specifics through statemap-bound TOML packs"
author: "Agent"
date: 2026-12-06
updated: 2026-12-22
status: accepted
stage: DECIDED
next: "Finish the P1 live post-gate migration and P2 handler/statemap binding, then wire the standalone tools/tillr/pack resolver into domainpolicy consumers and complete the git-lean pack extraction; keep this umbrella DECIDED until the three downstream designs are settled to BUILT."
depends-on:
  - ../reference/statemap.md
  - tillr-state-machines.md
  - tillr-core-and-git-landing.md
  - escalation-ladder.md
tags: [tillr, design, architecture, boundaries, declarative-policy, domain-packs, chart]
summary: "Umbrella architecture and current build boundary for statemap-bound strict-TOML domain policy. The shared compiler, JSON snapshot CLI, drain preflight, pack primitives, boundary guards, and non-Git chart proof exist; live P1/P2 migration and full P3 consumer wiring remain, with git-lean as the sole Git charter and embedded default name."
vantage:
  status-chip: true
---

# `tillr` core executes verified graphs; domain packs declare loops, ladders, and Git-landing policy

**Status:** Reconciled 2026-12-22 against this tree, [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md), and the three downstream designs. The shared `tools/tillr/domainpolicy` compiler, embedded `git-lean` baseline, `tillr policy check --json`, drain startup/preflight and pass-boundary holder, standalone `tools/tillr/pack` primitives, boundary guards, and a no-`.git` `chart` fixture are built. The remaining work is not another umbrella compiler: it is the live P1 post-gate migration, P2 handler/`statemap` binding, and the P3 `tillr pack` / gate / complete built-in-pack wiring. Every `D-DDP` decision below remains a designer decision open to owner overturn.

> **In short.** `tillr` core owns domain-agnostic execution machinery - queues, item graphs, `statemap`-verified transition routers, generic loop and escalation engines, policy compilation, and pack primitives - while Git-specific policy (diff review, compliance readers, trunk holds, merge-conflict ladders) is declared outside those engines. The current Git charter is **`git-lean`**, not the retired `git-landing` name, and a non-Git consumer such as **`chart`** uses the same policy boundary without a core fork.

**Why it matters.** [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) already separates charter lifecycle and completion into `definition.json`. The umbrella substrate now compiles loop and escalation policy without opening the store, but the live Git post-gate route still enters `tools/tillr-drain/internal/postgatereview/`, and `holdrules` still contains domain rows. Those are the remaining migration boundaries owned by P1 and P2; the `tools/tillr/pack` resolver exists, but `domainpolicy.Compile` and `tillr-gate` do not yet consume its transitive closure.

**The shape.** Three formats remain separate: `statemap` `.sm` topology, strict TOML authored policy, and strict JSON envelopes/snapshots. `tools/tillr/domainpolicy` compiles a pure `EffectivePolicy`; P1 supplies review loops, P2 supplies escalation bindings, and P3 supplies portable packing. The zero-config embedded policy baseline is named `git-lean` after the sole-charter ruling; its charter and full Git machinery are not yet one complete portable pack tree.

**Cost paid and remaining.** The strict TOML loader, validator hooks, `record_version: 1` snapshot, policy CLI, drain preflight, immutable pass-boundary holder, and `tools/tillr/pack` manifest/resolver/patch/credential primitives are present. Remaining cost is integration and extraction: replace the live post-gate and hold-rule paths, connect transitive packs to consumers, and finish bundling the `git-lean` charter, workflows, checks, watch rules, and assets. Existing zero-config repositories already compile the embedded baseline without migration.

**Start at [§2](#2-the-core-vs-domain-boundary)** for the core-vs.-domain split, and [§4](#4-sub-design-map-and-sequencing) for the P1–P3 build order after `statemap`.

**Needs your ruling:** None - [`OQ-DDP1`](#OQ-DDP1) is withdrawn and superseded by designer decision [`D-DDP5`](#D-DDP5); all five designer decisions may be overturned by the owner. The downstream P1 and P3 questions are also withdrawn/settled in their owning documents ([`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1) and [`OQ-PDP1`](./portable-domain-packs.md#OQ-PDP1)).

**Reads with:** [`gascity-borrowing.md`](../research/gascity-borrowing.md) (source-verified Gas City inventory and format comparison), [`declarative-review-loops.md`](./declarative-review-loops.md) (P1), [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) (P2), [`portable-domain-packs.md`](./portable-domain-packs.md) (P3), [`statemap.md`](../reference/statemap.md) (prerequisite `.sm` verifier/codegen), and [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) (founding charter split).

---

## 1. Problem and Positioning

`tillr` already established in [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) that the core is general machinery of queues and graphs while Git landing is one charter (`definition.json`) on top of it. The 2026-12-17 sole-charter ruling retired `git-landing` and made `git-lean` that charter. Three policy surfaces remain the migration boundary:

1. **Post-gate review and iteration loops:** `tools/tillr-drain/internal/postgatereview/` (`classify.go`, `readers.go`, `route.go`, `runner.go`), `internal/diffreview/`, and `internal/reviewcheck/` hardcode Git diff review, compliance reading, worktree-hygiene retries, and return-to-builder routing.
2. **Escalation ladders and hold rules:** `tools/tillr-drain/holdrules/holdrules.go` (`holdrules.Rules`) and `tools/tillr-drain/internal/escalation/` hardcode one fixed table of Git-centric hold reasons (`trunk-broken`, `conflict-fix`, `gate-stalled`, `gate-stall-rerun`, `fork-held`) alongside generic core holds (`dependency-cycle`, `dependency-target-missing`, `backend-window`, `complete-item-fault`).
3. **Workflow duplication and packaging:** `config/tillr/workflows/*.json` still carries repository workflows and inline prompt boilerplate without the full pack-composition path, while the two default workflows now live under the `git-lean` charter. `tools/tillr/workflow` can compile inheritance, variables, conditions, and shadowed prompt files, but the portable pack resolver is not yet the live `domainpolicy`/gate source.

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

  subgraph GitPack["Git-lean domain policy (embedded baseline today; one full pack is the P3 target)"]
    GLC["embedded git-lean charter + definition.json<br/>(in-queue -> landed)"]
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

| Concern | Lives in `tillr` Core | Lives in a Domain Pack (`git-lean`, `chart`, ...) |
| :--- | :--- | :--- |
| **State-machine topology & invariants** | Core `.sm` specs (`Item`, `Run`, `Lease`, `Hold`, `BackendClosure`) verified by `tools/statemap` | Domain-specific states & transitions declared in `charter/definition.json` and domain hold tables |
| **Workflow & review-loop execution** | Generic DAG compiler (`extends`, `[vars]`, `condition`) and `[check]` loop engine (`0`/`75`/`78`/nonzero) | Concrete workflows (`planned-build`, `post-gate-review`), review criteria, prompt `assets/*.md`, check commands |
| **Escalation & hold routing** | Generic ladder evaluator, transient retry engine, and live `HandlerKind`/`HandlerID` registry | Concrete rung chains (`worker -> designer -> whale -> owner` vs. `chart`'s rungs) and domain hold reasons (`trunk-broken`, `conflict-fix` vs. `chart` data/API holds) |
| **Packaging, overrides & secrets** | Pack resolver, `packs.lock` verifier, `[[patches.*]]` merger, secret-by-pointer `credentials.toml` loader | Pack manifests (`pack.toml`), pinned imports, repo-local `[[patches.*]]`, domain watch rules and hooks |
| **Git & landing mechanics** | **None as new policy abstraction.** Existing legacy Git paths remain until P1/P2 migrations retire them; new core policy code invokes named hooks and generic engines | `tillr-gate`, `tillr-land`, diff-review readers, trunk-proof holds, worktree-hygiene checks |

**Domain pack** *(coined here)* means a self-contained directory (or embedded bundle) declaring a consumer's workflows/loops, escalation ladders, checks, watch rules, prompt assets, and optionally its charter. `tools/tillr/pack` already models that shape, but the built-in `git-lean` charter remains a separate embedded definition until P3 completes the bundle. A domain pack never modifies core Go code.

The current implementation deliberately distinguishes this target from the partially complete state: `tools/tillr/domainpolicy` accepts the embedded policy baseline and repository-local policy directories; `tools/tillr/pack` independently implements strict manifests, locks, cache materialization, namespaces, patches, and credentials; the live consumers do not yet resolve a full transitive pack closure.

---

## 3. Relationship to `statemap` and the Three-Format Split

### 3.1 Why `statemap` core migrations come first

`statemap` ([`statemap.md`](../reference/statemap.md)) is the structural floor beneath declarative domain policy:

- `statemap` proves statically that every core transition graph has zero dead-ends, zero unowned waits, zero unguarded self-loops, and zero terminal escapes, and generates compile-time Go `Handlers` interfaces.
- P1 review loops emit structured outcomes (`pass`, `not-yet`, `infra-retry`, `config-hold`, `hard-fail`) that feed directly into `statemap` events.
- P2 declarative escalation ladders bind every declared hold state and rung target to a real `.sm` state and a live registered Go handler - eliminating the prose-only mover failure mode statically at startup and in CI.

The prerequisite is now satisfied: `tools/statemap` and the core drain/state-machine migrations exist on this tree. This does **not** mean all live policy has migrated. The remaining P1/P2 work binds to `statemap`-verified routers as they retire the old Go tables; P3 then packages the resulting policy. Therefore, **no downstream phase reintroduces a parallel ad-hoc router or weakens the `.sm` binding checks.**

### 3.2 Three-format contract (`D-DDP2`, `D-DDP5`)

| Layer | Format | Strictness & Rationale |
| :--- | :--- | :--- |
| **Transition-graph topology** | `.sm` DSL (`tools/statemap`) | Line-oriented, zero-dependency static verifier + Go codegen; owns states, events, guards, witnesses, terminal monotonicity. |
| **Authored domain policy** | Strict TOML ([`D-DDP5`](#D-DDP5)) | Native `#` comments, multi-line strings, clean diffs, matches `.tillr.toml`, `tools/tillr-watch/rules/*.toml`, and `tools/tillr/reviewrules/rulebook.go`; `github.com/pelletier/go-toml/v2` (`DisallowUnknownFields()`) rejects unknown keys strictly with zero new dependencies. |
| **Wire envelopes & store charter** | Strict JSON | Keeps `record_version: 1` CLI/gate/verdict envelopes, `definition.json` store contract, and `--json` compiled-policy snapshots unchanged. |

---

## 4. Sub-Design Map and Sequencing

The `statemap` prerequisite is complete. Downstream work remains independently shippable in strict integration order:

| Priority | Sub-design | Current 2026-12-22 boundary | Remaining dependency |
| :--- | :--- | :--- | :--- |
| **P1** | [Declarative Review & Iteration Loops](./declarative-review-loops.md) | Strict TOML/JSON workflow compiler, generic check engine, events, startup validation, and ordinary settlement exist; live `postgatereview` and shared consumer/inspection work remain. | Complete live migration and the non-Git end-to-end path. |
| **P2** | [Declarative Escalation Ladders & Retry/Exhaustion Policy](./declarative-escalation-ladders.md) | Handler/lifecycle pieces exist, and the policy compiler exposes handlers, but the declarative hold/ladders are not the live source of `holdrules` or retry routing. | Wire strict TOML policy to live registries and `.sm` states, then retire domain rows from Go. |
| **P3** | [Portable Domain Packs & No-Fork Overrides](./portable-domain-packs.md) | `tools/tillr/pack` supports strict manifests/locks, cache materialization, namespace/default/patch handling, and secret-by-pointer credentials. CLI, gate, and `domainpolicy` transitive resolution plus a complete embedded `git-lean` pack remain. | P1/P2 integration and read-only consumer wiring. |

The umbrella's own plan (`ddp1`–`ddp3`) is already delivered. P1–P3 below are not fresh re-implementations of `domainpolicy`; they consume and complete that substrate.

---

## 5. System-Wide Invariants and Failure Contract

- **Pure planning, separate effects:** Pack resolution, `extends` inheritance, `[[patches.*]]` application, and schema/handler binding all compile into an immutable, validated in-memory `EffectivePolicy` struct **before** any SQLite transaction opens or any worker runs.
- **Degenerate inputs:** An empty repo with no `pack.toml`, no `loops/`, and no `escalation/` loads the embedded `git-lean` policy baseline cleanly. Unknown or duplicate TOML keys and invalid loop/escalation schemas fail at `tillr policy check` / drain preflight. The standalone pack layer also rejects missing or mismatched lock entries and tampered trees. Full transitive `packs.lock` consumption in `domainpolicy.Compile` is P3 work, so this umbrella does not claim every pack-level failure is already wired into the drain.
- **Concurrency & one writer:** Compiled domain policy is read-only during a drain pass; live reload (when enabled) swaps an immutable `EffectivePolicy` pointer only at pass boundaries, never mid-transition.
- **Existing state:** Existing zero-config stores continue to use the embedded `git-lean` charter and baseline loop/escalation policy with zero migration required. Portable-pack resolution must preserve that fallback when P3 consumer wiring lands.
- **Forbidden behavior:** Core policy code must never branch on the default pack name (`git-lean`), must never run network `git fetch` during an unattended drain or gate pass, and must never log or interpolate raw secret values into shell commands or briefs. Boundary tests enforce this in `tools/tillr/domainpolicy` and the drain holder/consumer package; explicit `tools/tillr/pack.Sync`/`Lock` is the only intended network path.
- **What is built:** `tillr policy check --json` prints a `record_version: 1` graph/loop/handler/`statemap` snapshot, and `tillr-drain loop --check` compiles policy before opening store state. A minimal `chart` fixture runs policy compilation and a drain pass without `.git`. The umbrella core boundary is guarded against pack-name branching, unattended `git fetch`, and raw-secret interpolation.
- **What done for the whole architecture looks like:** P1's live post-gate route uses the declared graph, P2's live hold/ladders come from policy bound to registered handlers and `.sm` states, and P3's `domainpolicy` / gate consumers resolve the locked transitive pack closure. Only then may the umbrella and its downstream designs graduate to `BUILT`.

---

## 6. Open Questions

None - [`OQ-DDP1`](#OQ-DDP1) is withdrawn under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and superseded by designer decision [`D-DDP5`](#D-DDP5) in the [Decision Ledger](#decision-ledger) below (the owner may overturn it). [`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1) and [`OQ-PDP1`](./portable-domain-packs.md#OQ-PDP1) are likewise settled in their owning designs.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DDP1"></a>`D-DDP1` | **Designer's decision (owner may overturn):** Borrow Gas City's declarative concepts into `tillr`-native engines; do not add bi-directional `gc` runtime, Dolt/beads, or tmux coupling. | 2026-12-06 | [§1](#1-problem-and-positioning) | yes in `tools/tillr/domainpolicy` and `tools/tillr/pack`; downstream migrations remain |
| <a id="D-DDP2"></a>`D-DDP2` | **Designer's decision (owner may overturn):** Keep `.sm` strictly for `statemap` transition-graph topology and strict JSON for wire envelopes / `definition.json`; strict TOML policy is compiled to the JSON `EffectivePolicy` snapshot. | 2026-12-06; reconciled 2026-12-22 | [§3.2](#32-three-format-contract-d-ddp2-d-ddp5) | yes; live policy binding continues under P1/P2 |
| <a id="D-DDP3"></a>`D-DDP3` | **Designer's decision (owner may overturn):** Sequence P1–P3 after `statemap` core migrations so declarative loops and ladders bind to verified `.sm` routers once. The prerequisite is complete; this decision now constrains the remaining migrations rather than delaying the umbrella substrate. | 2026-12-06; reconciled 2026-12-22 | [§3.1](#31-why-statemap-core-migrations-come-first) | prerequisite and substrate built; P1/P2/P3 integration partial |
| <a id="D-DDP4"></a>`D-DDP4` | **Designer's decision (owner may overturn), amended for the 2026-12-17 owner sole-charter ruling:** Embed the **`git-lean`** zero-config policy baseline in `tillr`, complete its full pack extraction under P3, and forbid core code from branching on pack name. The retired `git-landing` charter is not to be restored. | 2026-12-06; amended 2026-12-22 | [§2](#2-the-core-vs-domain-boundary) | baseline and boundary guard built; full pack extraction not built |
| <a id="D-DDP5"></a><a id="OQ-DDP1"></a>`D-DDP5` ([`OQ-DDP1`](#OQ-DDP1)) | **Designer's decision (owner may overturn); [`OQ-DDP1`](#OQ-DDP1) withdrawn / superseded:** Author new domain policy files (review loops, escalation ladders, pack manifests, `packs.lock`, `credentials.toml`) in strict TOML decoded with `github.com/pelletier/go-toml/v2` (`DisallowUnknownFields()`); keep strict JSON for `definition.json`, wire envelopes, and `record_version: 1` snapshots. **Rejected:** JSON everywhere for new policy (Option B). | 2026-12-06 | [§3.2](#32-three-format-contract-d-ddp2-d-ddp5) | yes in `domainpolicy` and `pack`; live P3 consumer wiring partial |
