---
title: "Add --outcome no-change to tillr watch settle - implementation plan"
status: superseded
stage: GRADUATED
updated: 2026-12-25
planning-actions: none
superseded-by: ../reference/tillr-watch-alert-workflow.md
---

# Add `--outcome no-change` to `tillr watch settle` - implementation plan

This implementation plan is retired: task `wsnc1` landed in `9bf4e592aabcc96eb55ecb9f43c491936524eefc`
(with explicit incompatible-flag and memory-retry hardening in `282b0a25475690549cbef4210ec5eb22d3e71aff`)
and its design has graduated into [`docs/reference/tillr-watch-alert-workflow.md`](../reference/tillr-watch-alert-workflow.md#16-no-change-settlement)
(recording the 2026-12-07 owner ruling amendment to [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1)
and preserving designer's decisions
[`D-WSNC1`](../reference/tillr-watch-alert-workflow.md#D-WSNC1)–[`D-WSNC5`](../reference/tillr-watch-alert-workflow.md#D-WSNC5),
which the owner may overturn).

This file remains as a temporary redirect stub so the dated `just pack-docs` snapshot at
`yolo-packs/tillr/files/local/share/tillr/docs/tillr/roadmap.md` (`08ff2da928`, 2026-12-20),
whose `blob/main` URL
`https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch-settle-no-change-plan.md`
cannot be edited by hand without failing the fast-gate `pack-sync` check (`CaseDocsDelivered` in
`tools/tillr/packsync/packsync.go`, `tools/gate/checks/pack-sync.json`) and cannot be regenerated
inside a lane (`.justfile` excludes `pack-docs` from `pack-sync`, lane shims refuse `just
pack-docs` per [`tillr-lane-shims.md`](../reference/tillr-lane-shims.md), and
[`design-status.md`](../tillr/design-status.md#how-this-page-is-kept) refreshes the snapshot from
`main` after landing), stays valid until `just pack-docs` refreshes the delivered documentation
snapshot from `main`.
