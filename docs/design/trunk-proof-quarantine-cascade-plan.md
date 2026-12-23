---
title: "Prevent heavy trunk proof from self-triggering cascading quarantine commits - implementation plan"
status: superseded
stage: GRADUATED
updated: 2026-12-23
planning-actions: none
superseded-by: ../reference/trunk-proof-quarantine-cascade.md
---

# Prevent heavy trunk proof from self-triggering cascading quarantine commits - implementation plan

This implementation plan is retired: task `tpqc1` landed in `d116175c615a` and its design has
graduated to [`docs/reference/trunk-proof-quarantine-cascade.md`](../reference/trunk-proof-quarantine-cascade.md)
(preserving designer's decisions
[`D-TPQC1`](../reference/trunk-proof-quarantine-cascade.md#D-TPQC1)–[`D-TPQC4`](../reference/trunk-proof-quarantine-cascade.md#D-TPQC4),
which the owner may overturn).

This file remains as a temporary redirect stub so the dated `just pack-docs` snapshot at
`yolo-packs/tillr/files/local/share/tillr/docs/tillr/roadmap.md` (`08ff2da928`, 2026-12-20) —
whose `blob/main` URL
`https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-proof-quarantine-cascade-plan.md`
cannot be edited by hand without failing `pack-sync` (`CaseDocsDelivered` in
`tools/tillr/packsync/packsync.go`) — stays valid until `just pack-docs` refreshes the delivered
documentation snapshot from `main`.
