---
title: "Normalize relative --root, --store, and spec paths with filepath.Abs for the detached gate supervisor: implementation plan"
status: superseded
stage: GRADUATED
updated: 2026-12-25
planning-actions: none
superseded-by: ../reference/detached-gate-abs-paths.md
---

# Normalize relative `--root`, `--store`, and spec paths with `filepath.Abs` for the detached gate supervisor: implementation plan

This implementation plan is retired: task `dga1` landed in `8a7b07fcdc80283e5af01d8bb7695103b3a9c104`
and `bca98a874b07cbfc9b530076cad29ef31ecd55fa`, and its design has graduated to
[`docs/reference/detached-gate-abs-paths.md`](../reference/detached-gate-abs-paths.md)
(preserving designer's decisions
[`D-DGA1`](../reference/detached-gate-abs-paths.md#D-DGA1),
[`D-DGA2`](../reference/detached-gate-abs-paths.md#D-DGA2) and
[`D-DGA3`](../reference/detached-gate-abs-paths.md#D-DGA3),
which the owner may overturn).

This file remains as a temporary redirect stub so the dated `just pack-docs` snapshot at
`yolo-packs/tillr/files/local/share/tillr/docs/tillr/roadmap.md` (`08ff2da928`, 2026-12-20),
whose `blob/main` URL
`https://github.com/mschulkind-oss/tillr/blob/main/docs/design/detached-gate-abs-paths-plan.md`
cannot be edited by hand without failing `pack-sync` (`CaseDocsDelivered` in
`tools/tillr/packsync/packsync.go`), stays valid until `just pack-docs` refreshes the delivered
documentation snapshot from `main`.
