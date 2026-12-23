---
title: "Prevent heavy trunk proof from self-triggering cascading quarantine commits"
status: superseded
stage: GRADUATED
updated: 2026-12-23
superseded-by: ../reference/trunk-proof-quarantine-cascade.md
---

# Prevent heavy trunk proof from self-triggering cascading quarantine commits

This design has graduated to [`docs/reference/trunk-proof-quarantine-cascade.md`](../reference/trunk-proof-quarantine-cascade.md)
(preserving designer's decisions
<a id="D-TPQC1"></a>[`D-TPQC1`](../reference/trunk-proof-quarantine-cascade.md#D-TPQC1),
<a id="D-TPQC2"></a>[`D-TPQC2`](../reference/trunk-proof-quarantine-cascade.md#D-TPQC2),
<a id="D-TPQC3"></a>[`D-TPQC3`](../reference/trunk-proof-quarantine-cascade.md#D-TPQC3), and
<a id="D-TPQC4"></a>[`D-TPQC4`](../reference/trunk-proof-quarantine-cascade.md#D-TPQC4),
which the owner may overturn).

This file remains as a temporary redirect stub so the dated `just pack-docs` snapshot at
`yolo-packs/tillr/files/local/share/tillr/docs/tillr/roadmap.md` (`08ff2da928`, 2026-12-20) —
whose `blob/main` URL
`https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-proof-quarantine-cascade.md`
cannot be edited by hand without failing `pack-sync` (`CaseDocsDelivered` in
`tools/tillr/packsync/packsync.go`) — stays valid until `just pack-docs` refreshes the delivered
documentation snapshot from `main`.
