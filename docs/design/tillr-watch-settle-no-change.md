---
title: "Add --outcome no-change to tillr watch settle"
status: superseded
stage: GRADUATED
updated: 2026-12-25
superseded-by: ../reference/tillr-watch-alert-workflow.md
---

# Add `--outcome no-change` to `tillr watch settle`

This design has graduated into [`docs/reference/tillr-watch-alert-workflow.md`](../reference/tillr-watch-alert-workflow.md#16-no-change-settlement)
(recording the 2026-12-07 owner ruling amendment to [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1)
and preserving designer's decisions
<a id="D-WSNC1"></a>[`D-WSNC1`](../reference/tillr-watch-alert-workflow.md#D-WSNC1),
<a id="D-WSNC2"></a>[`D-WSNC2`](../reference/tillr-watch-alert-workflow.md#D-WSNC2),
<a id="D-WSNC3"></a>[`D-WSNC3`](../reference/tillr-watch-alert-workflow.md#D-WSNC3),
<a id="D-WSNC4"></a>[`D-WSNC4`](../reference/tillr-watch-alert-workflow.md#D-WSNC4), and
<a id="D-WSNC5"></a>[`D-WSNC5`](../reference/tillr-watch-alert-workflow.md#D-WSNC5),
which the owner may overturn).

This file remains as a temporary redirect stub so the dated `just pack-docs` snapshot at
`yolo-packs/tillr/files/local/share/tillr/docs/tillr/roadmap.md` (`08ff2da928`, 2026-12-20),
whose `blob/main` URL
`https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch-settle-no-change.md`
cannot be edited by hand without failing the fast-gate `pack-sync` check (`CaseDocsDelivered` in
`tools/tillr/packsync/packsync.go`, `tools/gate/checks/pack-sync.json`) and cannot be regenerated
inside a lane (`.justfile` excludes `pack-docs` from `pack-sync`, lane shims refuse `just
pack-docs` per [`tillr-lane-shims.md`](../reference/tillr-lane-shims.md), and
[`design-status.md`](../tillr/design-status.md#how-this-page-is-kept) refreshes the snapshot from
`main` after landing), stays valid until `just pack-docs` refreshes the delivered documentation
snapshot from `main`.
