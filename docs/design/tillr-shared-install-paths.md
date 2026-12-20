---
title: "Repository-declared shared install paths that lane workers may not write"
status: superseded
stage: GRADUATED
created: 2026-11-30
updated: 2026-12-20
superseded-by: ../reference/tillr-shared-install-paths.md
---

# Repository-declared shared install paths that lane workers may not write

This design has graduated to [`docs/reference/tillr-shared-install-paths.md`](../reference/tillr-shared-install-paths.md)
(preserving designer's decision <a id="D-SIP1"></a>[`D-SIP1`](../reference/tillr-shared-install-paths.md#D-SIP1),
which the owner may overturn).

This file remains as a temporary redirect stub so non-`docs/` inbound links — `tools/tillr-run/shims/README.md`
(relative link `../../../docs/design/tillr-shared-install-paths.md`) and its pack mirror
`yolo-packs/tillr/files/local/share/tillr/tillr-run/shims/README.md` (`blob/main` URL
`https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-shared-install-paths.md`) —
stay valid on early landing until the `build` seat repoints the source README and runs
`just pack-sync`; final deletion of this stub under `docs/design/` belongs to the `design` seat.
