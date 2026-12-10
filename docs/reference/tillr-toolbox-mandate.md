---
title: "tillr toolbox mandate"
status: accepted
stage: CURRENT
verified: 2026-12-10
tags: [tillr, consumer, boundaries, reference]
---

# tillr toolbox mandate

**Status:** Published 2026-12-10 at a consumer's request (TILLR-35). It sorts work into what
tillr builds and what a consumer builds. The stable surface itself is in
[the consumer contract](./tillr-consumer-contract.md); the reasons for the boundary are in
[the separable-parts design](../design/tillr-separable-parts.md#6-why-the-boundary-is-where-it-is).

> **In short.** tillr builds general queue and workflow primitives that any use of the core
> needs. A consumer keeps the domain logic: what its items mean, how they are judged, and how
> its product names and files work. If a workaround you are writing would suit a second
> consumer unchanged, request a primitive instead.

## Terms

- **Consumer, store, lane, lease, node, face and record:** as defined in
  [the separable-parts design](../design/tillr-separable-parts.md#the-words-this-document-uses).
- **Primitive:** a general capability of the core that does not mention any one consumer's domain.
- **Charter:** the file that turns tillr's core into one use. A **hook** is a command a charter
  names that tillr runs at a defined point, such as completing an item.
- **Run:** one execution of one node of an item's workflow, in one lane. A **seat** is a named
  role, such as build or review, that a run fills.
- **End cause:** the reason recorded for how a run ended, such as `interrupted`, as listed in
  [the consumer contract](./tillr-consumer-contract.md#changes).

## 1. What tillr owns and builds

Each row names where it can be checked.

| Category | What tillr provides | Where it is shown |
| :--- | :--- | :--- |
| Queue, store and events | Items, their states and criteria, the run and event records, and read-only faces over them | [Commands and callable faces](./tillr-consumer-contract.md#commands-and-callable-faces) lists `tillr store`, `tillr item` and `tillr view` |
| Worktree and lane lifecycle | Leasing a lane, staging its directory, and releasing it | [Lane lifecycle](./tillr-item-graphs.md#lane-lifecycle-write-scopes-and-chained-commits) and `tillr run release` in the contract |
| Watchers and settlement | Detecting that a run died and recording it as `interrupted` | [Changes](./tillr-consumer-contract.md#changes), the 2026-12-02 entry |
| Run, seat and budget orchestration | Dispatching runs to seats, and a charter budget on graph size | `GraphPolicy.MaxExpandedNodes` in [`definition.go`](../../tools/tillr/definition/definition.go) and hold `workflow-size-budget` in [the design](../design/tillr-separable-parts.md#7-a-consumers-requests-and-the-state-of-each) |
| State machines | Transitions specified in `.sm` files and checked mechanically | [`lane-lease.sm`](../../tools/tillr-drain/internal/lanelease/lane-lease.sm) and [its reference](./lane-lease-transitions.md) |
| Non-landing completion | An item finishes with no commit and no landing | [Exit requirements and no-commit completion](./tillr-item-graphs.md#exit-requirements-and-no-commit-completion) |
| One-shot command execution | Running a plain command as a leased run, such as a CI step | `tillr run exec` in [the consumer contract](./tillr-consumer-contract.md#commands-and-callable-faces) |

A primitive is tillr's job when it holds for any charter, needs no knowledge of a consumer's
data, and a consumer would otherwise have to reach into the store's tables to get it.

## 2. What a consumer owns

| Category | Examples |
| :--- | :--- |
| Domain schemas | What a finding, a form or a test case is, and the fields it carries |
| Verification and grading logic | What counts as a pass, a regression or an inconclusive result; scoring rules |
| Product conventions | How tickets are titled and linked, how pull requests are named, and where product files live |

A consumer expresses these in its charter, its own commands and the records it writes. Its
judgment reaches tillr as a recorded verdict: `tillr item verdict record` takes an
`item.verdict` record, listed under
[Record kinds](./tillr-consumer-contract.md#record-kinds).

## 3. Requesting a missing primitive

1. Check that the need is not already met: read
   [the consumer contract](./tillr-consumer-contract.md) and the
   [consumer requests](../design/tillr-separable-parts.md#7-a-consumers-requests-and-the-state-of-each).
2. State the need as behavior of a command or record, with the command you ran and what you
   expected. Do not describe your domain.
3. Send it to the owner, who relays it. Replies come back as a
   [section 7 entry or a ledger decision](../design/tillr-separable-parts.md#24-how-requests-and-answers-travel).
4. Do not read the store's tables or import tillr's Go packages meanwhile; both are
   [internal and may change daily](../design/tillr-separable-parts.md#22-what-is-internal-and-may-change-daily).

If tillr declines, the answer says which side of this boundary the need falls on.
