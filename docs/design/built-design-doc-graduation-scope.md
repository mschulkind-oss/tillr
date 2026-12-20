---
title: "Scope and deletion policy for remaining stage: BUILT design-doc graduations"
status: draft
stage: DESIGN
stage-since: 2026-12-20
updated: 2026-12-20
tags:
  - tillr
  - design
  - graduation
summary: "Draft design recording the verified stage: BUILT inventory on 9fd8ea1f (two eligible zero-OQ topics plus tillr-separable-parts.md barred by R-NOQ1), the design-vs-build seat split, and D-BDG1 holding graduation scope on OQ-BDG1 in graduation-criterion-roadmap-path.md because the store-only exclusion list from amend-item-request-dca94f556f-1 is absent from git."
next: "Answer OQ-BDG1 (graduation-criterion-roadmap-path.md), then graduate and physically delete the authorized stage: BUILT design docs."
depends-on:
  - ./graduation-criterion-roadmap-path.md#OQ-BDG1
  - ./no-open-questions-in-references.md
  - ../reference/operating-rulings.md
  - ../tillr/design-status.md
  - ../tillr/roadmap.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "7c47f1b7d48f28a45a2f30aa2613313ddb77bd894041eae517161072d400228c"
  open-oqs:
    - docs/design/graduation-criterion-roadmap-path.md#OQ-BDG1
---

# Scope and deletion policy for remaining `stage: BUILT` design-doc graduations

**Status:** Draft (`stage: DESIGN`), opened 2026-12-20 to settle the unresolved scope of the catch-all `stage: BUILT` design-doc cleanup request on base `9fd8ea1f`. Waiting on [`OQ-BDG1`](./graduation-criterion-roadmap-path.md#OQ-BDG1) in the owning routed graduation design [`graduation-criterion-roadmap-path.md`](./graduation-criterion-roadmap-path.md#5-remaining-stage-built-graduation-scope).

> **In short.** A filed catch-all request asks to graduate and delete "any unnamed remaining `stage: BUILT` design-doc cleanup not already covered by the 13 topic follow-ups and `remaining-built-design-docs` filed by `amend-item-request-dca94f556f-1`." Because those prior filings exist only in the lane-denied runtime store and never appear in git history, no lane can tell from the tree which of the two eligible `stage: BUILT` design topics remaining on `9fd8ea1f` fall outside the excluded set. This draft records the verified tree inventory, the standing seat and open-question boundaries, and points to [`OQ-BDG1`](./graduation-criterion-roadmap-path.md#OQ-BDG1) in [`graduation-criterion-roadmap-path.md`](./graduation-criterion-roadmap-path.md#53-open-questions) so the owner can name the exact graduation set before any `docs/design/` file is graduated or deleted.

**Needs your ruling:** [`OQ-BDG1`](./graduation-criterion-roadmap-path.md#OQ-BDG1) — which (if any) of the two eligible `stage: BUILT` design topics on `9fd8ea1f` this catch-all cleanup should graduate into `docs/reference/` and physically delete from `docs/design/`.

**Reads with:** [`graduation-criterion-roadmap-path.md`](./graduation-criterion-roadmap-path.md#5-remaining-stage-built-graduation-scope) (owning routed design hosting [`OQ-BDG1`](./graduation-criterion-roadmap-path.md#OQ-BDG1) and [`D-BDG1`](./graduation-criterion-roadmap-path.md#D-BDG1)), [`no-open-questions-in-references.md`](./no-open-questions-in-references.md) (`R-NOQ1`), [`operating-rulings.md`](../reference/operating-rulings.md), [`design-status.md`](../tillr/design-status.md), and [`roadmap.md`](../tillr/roadmap.md).

---

## 1. Verified `stage: BUILT` inventory on `9fd8ea1f`

Checked on 2026-12-20 against base `9fd8ea1f` with `git grep -l '^stage: BUILT' -- docs/design/`: exactly four files across three topics carry `stage: BUILT` under `docs/design/` (recursively). Earlier graduations already landed on trunk: `de797b69` graduated 11 `stage: BUILT` design docs into `docs/reference/`, and `9fd8ea1f` graduated `docs/design/tillr-watch/cgroup-pids-high.md` into [`docs/reference/tillr-watch/cgroup-pids-high.md`](../reference/tillr-watch/cgroup-pids-high.md) and deleted the superseded design file.

| Topic | File(s) on `9fd8ea1f` | Open OQs | Existing `docs/reference/` coverage | Eligible to graduate? |
| :--- | :--- | :--- | :--- | :--- |
| `statemap` liveness checks | [`statemap-liveness.md`](./statemap-liveness.md), [`statemap-liveness-plan.md`](./statemap-liveness-plan.md) | 0 | [`statemap.md`](../reference/statemap.md) does not cover `SM006`–`SM010` (`git grep -n 'SM006' -- docs/reference/statemap.md` returns empty), and `docs/reference/statemap-liveness.md` does not exist (`test ! -e docs/reference/statemap-liveness.md` exits `0`). Advanced to `stage: BUILT` in `a7b85182`. | Yes (new reference doc + delete both design and plan files) |
| Shared install paths | [`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md) | 0 | Built in `4727be02`; `docs/reference/tillr-shared-install-paths.md` does not exist (`test ! -e docs/reference/tillr-shared-install-paths.md` exits `0`). Also linked outside `docs/` from [`tools/tillr-run/shims/README.md`](../../tools/tillr-run/shims/README.md) and its pack mirror [`yolo-packs/tillr/files/local/share/tillr/tillr-run/shims/README.md`](../../yolo-packs/tillr/files/local/share/tillr/tillr-run/shims/README.md). | Yes (new reference doc + delete design file + non-`docs/` link update) |
| Separable parts | [`tillr-separable-parts.md`](./tillr-separable-parts.md) | 2 ([`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7), [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8)) | Built consumer contract and toolbox boundary are already covered in [`tillr-consumer-contract.md`](../reference/tillr-consumer-contract.md) and [`tillr-toolbox-mandate.md`](../reference/tillr-toolbox-mandate.md). | **No** — barred by [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1) and `planDesignGraduations` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) while [`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7) and [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8) remain unanswered. |

---

## 2. Why a lane cannot resolve the exclusion clause or seat split on its own (`D-BDG1`)

*Designer's decision ([`D-BDG1`](./graduation-criterion-roadmap-path.md#D-BDG1)); the owner may overturn it.*

1. **The excluded filings do not exist in git.** Checked on 2026-12-20 on `9fd8ea1f` with `git log --all --grep="dca94f556f"`, `git log --all --grep="remaining-built-design-docs"`, and `git log --all --grep="delete-skip-gate-on-objection-ending-design"` across all refs: every search returns zero commits. Those filings live solely in the runtime store, which lanes are forbidden to inspect. The fact that `9fd8ea1f` just graduated `tillr-watch/cgroup-pids-high.md` shows other filings are actively draining the remaining `stage: BUILT` docs. Graduating either remaining eligible topic without establishing that it falls outside the 13 topic follow-ups and `remaining-built-design-docs` guesses past the request's explicit exclusion clause (violating standard criteria `c1` and `c4`).
2. **Design-seat deletion vs. build-seat verification.** `DesignDocumentRule` in [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go) forbids the `build` seat from editing or deleting files under `docs/design/`, matching `planDesignGraduations` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) (`Seat: "design"`). When graduation proceeds, the `design` seat must write the `docs/reference/` pages, rewrite inbound `docs/` links (including [`design-status.md`](../tillr/design-status.md) and [`roadmap.md`](../tillr/roadmap.md)), and physically delete (`git rm`) the superseded `docs/design/` files rather than leaving `stage: GRADUATED` stubs behind. Any remaining non-`docs/` link update ([`tools/tillr-run/shims/README.md`](../../tools/tillr-run/shims/README.md) and its pack mirror via `just pack-sync`) and verification (`uvx vantage-check` per [`tools/gate/checks/documents.json`](../../tools/gate/checks/documents.json), plus `go run -C tools/tillr ./cmd/tillr-docs-check` per [`tools/gate/checks/tillr-docs.json`](../../tools/gate/checks/tillr-docs.json)) belong on the `build` seat.
3. **Why [`tillr-separable-parts.md`](./tillr-separable-parts.md) stays in `docs/design/`.** Owner ruling [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1) forbids open questions in `docs/reference/`. Until [`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7) and [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8) are answered, [`tillr-separable-parts.md`](./tillr-separable-parts.md) cannot be graduated or deleted.

---

## 3. Routed owner question and Decision Ledger reference

The contextualized Vantage open question and designer decision row live in the owning roadmap-routed graduation design [`graduation-criterion-roadmap-path.md`](./graduation-criterion-roadmap-path.md):

- **Open question:** [`OQ-BDG1`](./graduation-criterion-roadmap-path.md#OQ-BDG1) in [`graduation-criterion-roadmap-path.md` §5.3](./graduation-criterion-roadmap-path.md#53-open-questions) — Options A (graduate and `git rm` both remaining eligible `stage: BUILT` topics now), B (graduate and `git rm` only one owner-named topic), and C (close this catch-all item as redundant).
- **Decision ledger:** [`D-BDG1`](./graduation-criterion-roadmap-path.md#D-BDG1) (`[designer]`, overturnable by owner) in [`graduation-criterion-roadmap-path.md` §4](./graduation-criterion-roadmap-path.md#4-decision-ledger).
