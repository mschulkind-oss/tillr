---
title: "A conflict that cites a settled decision goes to the operator or owner first"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: 3e35c17dc7d551d7614db508948a12e2ad1e18a4
covers:
  - tools/tillr-item/item/request.go
  - tools/tillr-item/item/show.go
  - tools/tillr-item/item/conflict.go
  - tools/tillr-drain/internal/triage/obstacle.go
  - tools/tillr-drain/internal/settleddecisions/index.go
  - tools/tillr-drain/drain/blocked.go
  - tools/tillr-drain/drain/retries.go
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-drain/drain/why.go
  - tools/tillr-drain/drain/landing_call.go
  - tools/tillr-drain/drain/brief_ending_bridge.go
  - tools/tillr-run/backends/pi/keep-going.ts
  - tools/tillr-run/backends/pi/obstacle.ts
  - tools/tillr-run/claude/landing.go
  - tools/tillr-run/native/ending.go
  - tools/tillr-watch/rules/drain-settled-decision-conflict.toml
  - tools/tillr-view/serve.go
  - tools/tillr-view/waiting.go
  - tools/tillr-view/waiting_conflict.go
  - tools/tillr-view/web/src/components/Home.tsx
  - tools/tillr-view/web/src/components/ItemDetailPane.tsx
tags:
  - tillr
  - drain
  - conflict
  - decisions
  - operator
  - reference
summary: "How tillr detects worker definition conflicts that cite settled decisions against a closed index of active store decisions and tracked Markdown ledgers, bypasses the design seat on the first report when a request collides blindly or lacks authority, snapshots the filer and broken decisions onto item.conflict, alerts immediately, and surfaces the request words beside the broken decisions."
vantage:
  status-chip: true
---

# A conflict that cites a settled decision goes to the operator or owner first

**Status:** Verified 2026-12-03 against `3e35c17dc7d551d7614db508948a12e2ad1e18a4`. Designer's decisions [`D-SDC1`](#D-SDC1)–[`D-SDC7`](#D-SDC7) (from a 2026-11-25 operator request) and gate-settled [`OQ-SDC1`](#OQ-SDC1) / [`OQ-SDC2`](#OQ-SDC2) (settled under [Section 2.2a](./operating-rulings.md#22a-open-question-gate-for-design-documents)) are recorded in [Why it's this way](#5-why-its-this-way) and remain open to owner overturn.

When a worker stops with `OBSTACLE: definition` citing a settled decision - and either the filed request did not name that decision or a non-owner request collides with an owner ruling - the drain bypasses the `design` seat on the **first** conflict, snapshots the filer and the broken decisions onto `item.conflict`, fires an immediate foreground watch alert, and renders both what was asked and which settled decisions it broke across `tillr drain why`, `tillr view waiting`, `tillr item show`, and Observatory.

| Component | Lives in |
| :--- | :--- |
| Request filer provenance (`request_words.filed_by`, `RequestFiler`) and item show projection | [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go), [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) |
| Conflict citation snapshot (`CitedDecision`, `Conflict` fields) | [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) |
| Optional `DECISIONS:` obstacle field and provenance-safe `design` instructions | [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go), [`tools/tillr-drain/drain/brief_ending_bridge.go`](../../tools/tillr-drain/drain/brief_ending_bridge.go), [`tools/tillr-run/backends/pi/keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), [`tools/tillr-run/backends/pi/obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go) |
| Closed settled-decision index, matcher, first-conflict router, and formatter | [`tools/tillr-drain/internal/settleddecisions/index.go`](../../tools/tillr-drain/internal/settleddecisions/index.go) (`Build`, `Verify`, `RouteFirstConflict`, `NamesToken`, `FormatConflict`) |
| First-conflict bypass, `Mover` propagation, and retry closure | [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) (`reportedBlock`, `conflictDecision`), [`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go) (`AuthorizeRetry`) |
| Immediate foreground watch alert | [`tools/tillr-watch/rules/drain-settled-decision-conflict.toml`](../../tools/tillr-watch/rules/drain-settled-decision-conflict.toml) |
| CLI, waiting, HTTP API, and Observatory surfacing | [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), [`tools/tillr-view/waiting_conflict.go`](../../tools/tillr-view/waiting_conflict.go), [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go), [`tools/tillr-view/web/src/components/Home.tsx`](../../tools/tillr-view/web/src/components/Home.tsx), [`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx) |

**Reads with:** [Authority, not approval](./authority-not-approval.md), [Operating rulings](./operating-rulings.md#22a-open-question-gate-for-design-documents), [Operator decisions inside tillr](../design/operator-decisions-inside-tillr.md), [Request amendment](./tillr-request-amendment.md), [The escalation ladder](../design/escalation-ladder.md), [Judge and lifecycle](./tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11), and [Landing principles](../design/landing-principles.md).

**Terms:**
- **Settled decision:** any of three recorded entries - an active row in the store's `decisions` table (`status = 'active'`), an unsuperseded row in an `ID`-first `Decision Ledger` table in tracked Markdown under `docs/`, or an in-place `OQ-*` directive in tracked Markdown under `docs/` carrying a non-placeholder owner answer. Open `💬 OQ-*` questions, `superseded` or `revoked` store rows, and unindexed prose are not settled decisions.
- **Decision authority:** `"owner"` when `decided_by == "owner"`, an `R-*` ledger row, a ledger row marked `, owner` / `**Owner ruling.**` / `**Owner direction.**`, or an answered `OQ-*` question; `"designer"` otherwise.
- **Blind collision:** a conflict on a filed request that cites at least one settled decision whose ID does not appear in the item's saved `request_words`.

---

## 1. First-conflict routing and design brief rules

### 1.1 First-conflict routing matrix (`D-SDC1`, `D-SDC2`)

In `reportedBlock` ([`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)), `settleddecisions.RouteFirstConflict` ([`index.go`](../../tools/tillr-drain/internal/settleddecisions/index.go)) decides on the **first** `OBSTACLE: definition` report whether to bypass `design` (`Status: "owner"`, `WaitingOn: "owner"`, `DesignRunID: ""`) or route to `design` (`Status: "raised"`, `WaitingOn: "design"`). A foreground watch session is treated as attached when `foreground_delivery` holds a row with `waiting_since IS NOT NULL` ([`status.go`](../../tools/tillr/watch/status.go)).

| Item shape | Cited settled decisions | Every cited ID named in `request_words`? | `filed_by` | First-conflict route |
| :--- | :--- | :--- | :--- | :--- |
| **Filed request** | ≥ 1 (`owner` or `designer`) | **No** (blind collision) | `owner` | **Bypass `design` → `owner`** (`mover: "owner"`) |
| **Filed request** | ≥ 1 (`owner` or `designer`) | **No** (blind collision) | Non-owner (`operator`, unknown) | **Bypass `design` → `operator`** when attended, **`owner`** when unattended (`filed_by` preserved) |
| **Filed request** | Includes ≥ 1 `authority == "owner"` | **Yes** | Non-owner (`operator`, unknown) | **Bypass `design` → `operator`** when attended, **`owner`** when unattended (`filed_by` preserved) |
| **Filed request** | Includes ≥ 1 `authority == "owner"` | **Yes** | `owner` | **Route to `design`** (`status: "raised"`, `waiting_on: "design"`) |
| **Filed request** | Only `authority == "designer"` | **Yes** (targeted revision) | Any | **Route to `design`** (`status: "raised"`, `waiting_on: "design"`) |
| **Document-backed item** (`request_words` absent) | Includes ≥ 1 `authority == "owner"` | N/A | N/A | **Bypass `design` → `owner`** (`mover: "owner"`) |
| **Document-backed item** (`request_words` absent) | Only `authority == "designer"` | N/A | N/A | **Route to `design`** (`status: "raised"`, `waiting_on: "design"`) |
| **Generated repair item** | Any | N/A | N/A | **Existing `generatedQuestion` route → `owner`** |
| **Any non-generated item** | Zero verified settled decisions | N/A | N/A | **Existing `design` route** |

### 1.2 Provenance-respecting `design` brief instruction (`D-SDC3`)

For `definition` conflicts on filed requests that do route to `design` (targeted `D-*` revisions and tree-fact conflicts), `RequestObstacleDesignInstruction` ([`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)) and `briefValuesFor` ([`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) instruct `design` to:

- Answer tree-fact mismatches or missing details in `docs/` within settled decisions.
- Revise a `D-*` designer decision only when the request explicitly named that `D-*` ID for revision or when repository evidence shows the `D-*` row is wrong, marking the row as the designer's (`DesignProvenanceRule`).
- Never alter or supersede an owner ruling (`R-*`, answered `OQ-*`, or active `decided_by: "owner"` decision) unless the request carries dated verbatim owner words superseding it.
- Otherwise commit nothing and end with `NEXT-ACTOR: build` (when buildable within the existing decision) or `NEXT-ACTOR: owner` (when only the owner can settle the collision).

---

## 2. Optional `DECISIONS:` field, closed settled-decision index, and conflict records

### 2.1 Optional `DECISIONS:` field and closed-index verification (`D-SDC4`)

1. **Optional `DECISIONS:` on `OBSTACLE: definition`.** `"DECISIONS"` is registered in `obstacleFields` ([`internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)) while `obstacleRequired[ObstacleDefinition]` stays `{"CRITERIA", "EVIDENCE"}`. `formatObstacleReport` ([`landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)), `callEndingBrief` ([`brief_ending_bridge.go`](../../tools/tillr-drain/drain/brief_ending_bridge.go)), and the ending-tool adapters ([`keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), [`obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts), [`claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`native/ending.go`](../../tools/tillr-run/native/ending.go)) preserve optional `decisions` / `DECISIONS:` without rejecting reports that omit it.
2. **Closed settled-decision index (`tools/tillr-drain/internal/settleddecisions/index.go`).** `settleddecisions.Build(rows, docs)` constructs an in-memory map `id -> []Decision`, one entry per origin (the store, or one tracked document), from two sources at `reportedBlock` time:
   - Active rows in `decisions` (`status = 'active'` in [`tools/tillr-item/item/decision.go`](../../tools/tillr-item/item/decision.go)), excluding `superseded` and `revoked` rows.
   - Tracked `docs/**/*.md` blobs at `TrunkRef` (excluding delivered copies under `yolo-packs/`): unsuperseded rows in `ID`-first `Decision Ledger` tables (`<path>#decision-ledger`) and answered `<!-- vantage: question id=<ID> ... -->` directives (`<path>#<id>`, excluding open `💬` questions). When the same ID appears in a store row and in one document, those are one decision: `"owner"` authority wins and the `docs/` path is kept in `Source`. The same ID in two different documents stays as two entries.
3. **Exact membership check (`Index.Verify`).** Candidate IDs are extracted from `obstacle.List("DECISIONS")` and `Candidates(text)` over `EVIDENCE` / conflict prose. A bare ID matches only when exactly one origin declares it, so a finding that names `D4` is never matched to another document's `D4`. A path-qualified `DECISIONS:` entry (`<path>#<ID>`) matches only the entry from that document. Matches are deduplicated and sorted by ID. On filed requests, `NamesToken(requestWords, id)` sets `NamedInRequest`. Declared entries that match nothing, and bare IDs that several documents declare, are recorded in `UnverifiedDecisions` rather than treated as settled.

### 2.2 Filer provenance, `item.Conflict` snapshot, and `items.waiting_on` (`D-SDC5`)

- **`RequestFiler` ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)):** reads trimmed `request_words.filed_by` (handling pre-column schemas via `pragma_table_info('request_words')`), falling back to `items.filed_by` and then to the earliest non-empty `placed_by` on `item.update`. An empty filer is treated as non-owner (`DesignProvenanceRule`).
- **`item.Conflict` ([`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go)):** carries optional snapshot fields `ObstacleKind`, `Mover`, `FiledBy`, `CitedDecisionIDs` (flat string slice for `tillr-watch` template interpolation), `CitedDecisions` (`[]CitedDecision` with `id`, `authority`, `source`, `summary`, `named_in_request`), and `UnverifiedDecisions`.
- **`items.waiting_on` compatibility:** bypassed conflicts keep `Status: "owner"` and `WaitingOn: "owner"` so `checkWaitingOn` invariants in [`tools/tillr-item/item/waiting.go`](../../tools/tillr-item/item/waiting.go) hold, while storing `"operator"` or `"owner"` in `Conflict.Mover`. `conflictDecision` in [`blocked.go`](../../tools/tillr-drain/drain/blocked.go) propagates non-empty `c.Mover` onto `Decision.Seat` under `ReasonConflictOwner` and keeps historical fallback logic when `c.Mover == ""`.

### 2.3 Closing a bypassed conflict on `tillr drain retry` (`D-SDC6`)

When `AuthorizeRetry` ([`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go)) releases a blocked item whose latest conflict has `c.Status == "owner"` and `c.DesignRunID == ""`, it appends `item.Conflict{Status: "closed", WaitingOn: "worker", Mover: ""}` via `item.RecordConflict` in the same transaction so `ReadConflicts`, `waitingConflicts`, and `tillr-watch` observe the closure atomically. If a later worker hits the settled decision again, `reportedBlock` opens a fresh conflict and re-fires the watch rule.

---

## 3. Surfacing and immediate alert (`D-SDC7`)

1. **Immediate `tillr-watch` rule ([`tools/tillr-watch/rules/drain-settled-decision-conflict.toml`](../../tools/tillr-watch/rules/drain-settled-decision-conflict.toml)).** Core rule `drain-settled-decision-conflict` (`pattern = "predicate_match"`, `remediation = "escalate"`, `receiver = "operator-session"`, `window = "24h"`) matches `event.status == "owner" and not empty(event.cited_decisions) and item.state != charter.closed and item.state not in charter.finished` on `item.conflict` and clears on `event.status != "owner"`. It notifies only and applies no automatic remedy.
2. **`tillr drain why` ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)):** in `ReasonConflictOwner`, when `len(c.CitedDecisions) > 0`, reads `actor` from `c.Mover` (updating `Summary.OperatorNext` vs `Summary.OwnerWaiting`) and calls `settleddecisions.FormatConflict` to render four structured blocks: request (`filed_by` + `request_words` or `body_ref`), settled decisions broken (`id`, `authority`, `source`, `summary`), worker `EVIDENCE`, and the close / retry / supersede actions.
3. **`tillr view waiting` ([`waiting.go`](../../tools/tillr-view/waiting.go), [`waiting_conflict.go`](../../tools/tillr-view/waiting_conflict.go)):** live mode inherits `Why` and `Mover` from `tillr-drain why`; history mode attributes the mover from `c.Mover` when non-empty and appends `cited decisions: <ids>` to the conflict transition summary.
4. **`tillr item show` and Observatory ([`show.go`](../../tools/tillr-item/item/show.go), [`serve.go`](../../tools/tillr-view/serve.go), [`Home.tsx`](../../tools/tillr-view/web/src/components/Home.tsx), [`ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx)):** `tillr item show` and `/api/v1/items/{id}` expose `request_words`, `filed_by`, and the active conflict's `cited_decisions` and `mover`; Observatory renders a comparison card showing `filed_by` + verbatim `request_words`, each broken decision with authority badge and `DocumentPane` link, worker `EVIDENCE`, and copyable `tillr item close` / `tillr drain retry` commands.

---

## 4. Verification tests

- **Request filer fallback and `show` / API projection (`s1`):**
  - [`tools/tillr-item/item/request_filer_test.go`](../../tools/tillr-item/item/request_filer_test.go)
  - [`tools/tillr-view/item_request_fields_test.go`](../../tools/tillr-view/item_request_fields_test.go)
- **Optional `DECISIONS:` and closed-index verification (`s2a`, `s2b`):**
  - [`tools/tillr-drain/internal/settleddecisions/index_test.go`](../../tools/tillr-drain/internal/settleddecisions/index_test.go)
  - [`tools/tillr-item/item/conflict_test.go`](../../tools/tillr-item/item/conflict_test.go)
  - [`tools/tillr-run/claude/landing_test.go`](../../tools/tillr-run/claude/landing_test.go), [`tools/tillr-run/backends/pi/testdata/obstacle-cases.json`](../../tools/tillr-run/backends/pi/testdata/obstacle-cases.json)
- **First-conflict bypass, `Mover` propagation, and retry closure (`s3`):**
  - [`tools/tillr-drain/drain/blocked_test.go`](../../tools/tillr-drain/drain/blocked_test.go): `TestConflictDecisionHistoricalFallbackWithoutMover` and the first-conflict routing matrix tests.
  - [`tools/tillr-drain/drain/retries_test.go`](../../tools/tillr-drain/drain/retries_test.go): `TestAuthorizeRetryClosesBypassedConflictAndReRaisesOnRepeat`.
- **Watch rule, `why`, `waiting`, API, and Observatory rendering (`s4`):**
  - [`tools/tillr-watch/triage_cutover_test.go`](../../tools/tillr-watch/triage_cutover_test.go): `TestDrainSettledDecisionConflictRule`.
  - [`tools/tillr-drain/drain/why_test.go`](../../tools/tillr-drain/drain/why_test.go): `TestWhySettledDecisionConflictRendering`.
  - [`tools/tillr-view/waiting_conflict_test.go`](../../tools/tillr-view/waiting_conflict_test.go): `TestWaitingAndItemPayloadExposeSettledDecisionConflict`.
  - [`tools/tillr-view/web/tests/settled-decision-conflict.test.tsx`](../../tools/tillr-view/web/tests/settled-decision-conflict.test.tsx).

---

## 5. Why it's this way

Inherited owner rulings (`R-OD1` in [operator decisions inside tillr](../design/operator-decisions-inside-tillr.md#1-the-ruling), `R-RA1` in [request amendment](./tillr-request-amendment.md#8-why-its-this-way), [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) / [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger) in [the provenance review](../tillr/decision-provenance-review.md#decision-ledger)) and [Landing principles §13](../design/landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) / [§16](../design/landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr) remain owned by their home ledgers. The rows below are **designer's decisions** (from the 2026-11-25 operator request) or **open-question-gate settlements** ([Section 2.2a](./operating-rulings.md#22a-open-question-gate-for-design-documents)); the owner may overturn any row.

| ID | Ruling / Decision | Built |
| :--- | :--- | :--- |
| <a id="OQ-SDC1"></a>[`OQ-SDC1`](#OQ-SDC1) | **Settled under [Section 2.2a](./operating-rulings.md#22a-open-question-gate-for-design-documents) by `R-OD1` (2026-12-02, Option A; overturnable by owner):** A blind settled-decision collision on a non-owner filing holds on `mover: "operator"` first so the operator can close or refile its own mistake without paging the owner, escalating to the owner only when an owner ruling is genuinely challenged. | `689a97a7` |
| <a id="OQ-SDC2"></a>[`OQ-SDC2`](#OQ-SDC2) | **Settled under [Section 2.2a](./operating-rulings.md#22a-open-question-gate-for-design-documents) by [Landing principles §13](../design/landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) (2026-12-02, Option A; overturnable by owner):** When unattended (no foreground watch session attached), surface the hold to `mover: "owner"` with `filed_by` visible so no item sits on an absent mover. | `689a97a7` |
| <a id="D-SDC1"></a>`D-SDC1` | **Designer's decision (2026-11-25, overturnable by owner):** Bypass `design` on the first `definition` conflict (`Status: "owner"`, `WaitingOn: "owner"`, `DesignRunID: ""`) on blind filed-request collisions, non-owner collisions with `authority == "owner"` decisions, and document-backed collisions with `authority == "owner"` decisions; route targeted `D-*` revisions, owner-filed named-ruling revisions, and zero-decision conflicts to `design`. | `689a97a7` |
| <a id="D-SDC2"></a>`D-SDC2` | **Designer's decision (2026-11-25, overturnable by owner):** Set `Mover = "owner"` for owner-filed requests and document-backed items; for non-owner filed requests, set `"operator"` when a foreground watch session is attached (`foreground_delivery` with `waiting_since IS NOT NULL`) and `"owner"` (preserving `filed_by`) when unattended. | `689a97a7` |
| <a id="D-SDC3"></a>`D-SDC3` | **Designer's decision (2026-11-25, overturnable by owner):** Replace the ledger-overwriting sentence in `RequestObstacleDesignInstruction` and `briefValuesFor` with provenance-respecting guidance that never overwrites owner rulings without dated verbatim owner words. | `d5da0149` |
| <a id="D-SDC4"></a>`D-SDC4` | **Designer's decision (2026-11-25, overturnable by owner):** Add optional `DECISIONS:` on `OBSTACLE: definition` (`CRITERIA` and `EVIDENCE` remain the only required fields) and verify candidate tokens from both `DECISIONS:` and prose against the closed settled-decision index (active `decisions` rows + unsuperseded `Decision Ledger` rows and answered `OQ-*` blocks in tracked `docs/**/*.md`). | `d5da0149`, `49f10c47` |
| <a id="D-SDC5"></a>`D-SDC5` | **Designer's decision (2026-11-25, overturnable by owner):** Record `request_words.filed_by` with `RequestFiler` fallback, expose `request_words` and `filed_by` on `tillr item show` and `/api/v1/items/{id}`, and snapshot `obstacle_kind`, `mover`, `filed_by`, `cited_decision_ids`, `cited_decisions`, and `unverified_decisions` onto `item.Conflict` while keeping `WaitingOn: "owner"`. | `b427f414`, `0f90aae4`, `49f10c47` |
| <a id="D-SDC6"></a>`D-SDC6` | **Designer's decision (2026-11-25, overturnable by owner):** Close bypassed conflicts (`Status: "closed"`, `WaitingOn: "worker"`, `Mover: ""`) in `AuthorizeRetry` in the same transaction when releasing `Status == "owner"` and `DesignRunID == ""`. | `689a97a7` |
| <a id="D-SDC7"></a>`D-SDC7` | **Designer's decision (2026-11-25, overturnable by owner):** Ship immediate `predicate_match` watch rule `drain-settled-decision-conflict.toml` (`remediation = "escalate"`, `receiver = "operator-session"`) and render `filed_by`, `request_words`, `cited_decisions`, worker `EVIDENCE`, and close / retry / supersede actions across `why`, `waiting`, `show`, and Observatory. | `cbb8684b` |
