---
title: "What tillr promises a consumer, what it changes for one, and what it will not change (superseded)"
status: accepted
stage: SUPERSEDED
planning-actions: none
updated: 2026-12-20
tags:
  - tillr
  - design
  - store
  - boundaries
summary: "Superseded redirect stub: graduated to docs/reference/tillr-separable-parts.md (with OQ-FQ7 and OQ-FQ8 moved to docs/design/tillr-autoqa.md). Retained only so out-of-docs links in tools/ and yolo-packs/ stay valid until the build commit rewrites them and deletes this stub."
---

# What tillr promises a consumer, and what it will not change (superseded)

**Status:** Superseded and graduated on 2026-12-20 to
[`docs/reference/tillr-separable-parts.md`](../reference/tillr-separable-parts.md). The two
AutoQA-blocked questions ([`OQ-FQ7`](./tillr-autoqa.md#OQ-FQ7) and
[`OQ-FQ8`](./tillr-autoqa.md#OQ-FQ8)) moved to
[`docs/design/tillr-autoqa.md`](./tillr-autoqa.md#62-open-questions).

This redirect stub carries no design decisions or open questions. It stays in place only until the
build commit rewrites the remaining links outside `docs/` (`tools/tillr/examples/recorded-verdict/README.md`,
`yolo-packs/tillr/README.md`, `yolo-packs/tillr/skills/tillr-designs/SKILL.md`, and
`yolo-packs/tillr/tasks/autoqa-handoff.md`) and deletes this file.

## 2. The contract between tillr and a consumer

Moved to
[Section 2 of the graduated reference](../reference/tillr-separable-parts.md#2-the-contract-between-tillr-and-a-consumer)
(authoritative surface in [the consumer contract](../reference/tillr-consumer-contract.md)).

### 2.1 The stable surface

Moved to
[Section 2.1 of the graduated reference](../reference/tillr-separable-parts.md#21-the-stable-surface)
and [the consumer contract](../reference/tillr-consumer-contract.md).

### 2.2 What is internal, and may change daily

Moved to
[Section 2.2 of the graduated reference](../reference/tillr-separable-parts.md#22-what-is-internal-and-may-change-daily)
and [the consumer contract](../reference/tillr-consumer-contract.md).

## 3. Proposed work

All five build slices (`s1`–`s5`) have landed; see
[Section 3 of the graduated reference](../reference/tillr-separable-parts.md#3-proposed-work).

## Decision Ledger

| ID | Status | Date | Relocated to |
| :--- | :--- | :--- | :--- |
| [`OQ-FQ7`](./tillr-autoqa.md#OQ-FQ7) | Superseded in this stub; still open and blocked on AutoQA leaving the Icebox. | 2026-12-20 | [`docs/design/tillr-autoqa.md` §6.2](./tillr-autoqa.md#62-open-questions) |
| [`OQ-FQ8`](./tillr-autoqa.md#OQ-FQ8) | Superseded in this stub; still open and blocked on AutoQA leaving the Icebox. | 2026-12-20 | [`docs/design/tillr-autoqa.md` §6.2](./tillr-autoqa.md#62-open-questions) |
