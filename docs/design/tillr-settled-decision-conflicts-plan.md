---
title: "Implementation plan: settled-decision conflicts bypass the design seat"
status: accepted
stage: DECIDED
updated: 2026-11-28
planning-actions: none
summary: "Companion task plan for docs/design/tillr-settled-decision-conflicts.md: unheld tasks s1, s2a, and s2b expose request_words and RequestFiler provenance, add optional DECISIONS obstacle citations and provenance-safe design instructions, and snapshot closed-index decision matches onto item.Conflict; tasks s3 and s4 hold on OQ-SDC1 and OQ-SDC2."
depends-on:
  - tillr-settled-decision-conflicts.md
---

# Implementation plan: settled-decision conflicts bypass the design seat

**Design:** [`docs/design/tillr-settled-decision-conflicts.md`](./tillr-settled-decision-conflicts.md)
**Design stamped at:** `cc86cb4fa604b75fb8a6f4cfea7c2a6ccb94bd62`

## Guardrails for every task

- **Drain architecture rules (`s2a`, `s2b`, `s3`, `s4`):** `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) enforces a closed filename allowlist in `tools/tillr-drain/drain/` (no new domain `.go` file in `drain/`; `*_bridge.go` and `*_aliases.go` are forwarding wrappers of at most 10 lines), self-declared layer headers in `tools/tillr-drain/internal/*/doc.go` (`// tillr-arch: layer=<N> imports=<csv>`, never importing `drain` or root `tillr-drain`), and field/mutex ceilings on `struct Loop` in [`loop.go`](../../tools/tillr-drain/drain/loop.go). Never raise or weaken a ceiling or rule in that test. Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before reporting done.
- **Pack mirror sync:** Every task touching `tools/tillr*` must run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` stays byte-identical (`pack-sync-check`).
- **Provenance and brief-test invariants (`s2a`):** `TestRequestObstacleDesignInstructionCarriesProvenanceRule` in [`obstacle_test.go`](../../tools/tillr-drain/drain/obstacle_test.go) and `TestBriefDesignProvenanceRuleBySeat` in [`brief_seats_test.go`](../../tools/tillr-drain/drain/brief_seats_test.go) assert `DesignProvenanceRule` verbatim and `"has no item block"` on `requestObstacleDesignInstruction`. Keep both intact while replacing the ledger-overwriting instruction.
- **Hermetic Go tests:** Never shell out to `uvx` inside `go test`; stub `QuestionsCmd` or construct `vantage.Index` values in memory.

## Scope & question holds

- **Ready to build now (`Waits on questions: none`):**
  - `s1` ([Slice 1](./tillr-settled-decision-conflicts.md#6-the-build-in-slices-that-each-land-alone), [`D-SDC5`](./tillr-settled-decision-conflicts.md#decision-ledger)): add `RequestFiler` fallback (`request_words.filed_by` -> `items.filed_by` -> earliest `placed_by` on `item.update`, building on `b427f414`) and expose `request_words` and `filed_by` on `tillr item show` and `GET /api/v1/items/{id}`.
  - `s2a` ([Slice 2](./tillr-settled-decision-conflicts.md#6-the-build-in-slices-that-each-land-alone) part a, [`D-SDC3`](./tillr-settled-decision-conflicts.md#33-repairing-the-design-brief-instruction-d-sdc3), [`D-SDC4`](./tillr-settled-decision-conflicts.md#41-optional-decisions-field-plus-closed-index-verification-d-sdc4)): add optional `DECISIONS:` / `decisions` obstacle support across `tillr-drain` and `tillr-run` adapters/briefs, and repair `requestObstacleDesignInstruction` and `briefValuesFor` so `design` is never told to overwrite settled decisions unconditionally.
  - `s2b` ([Slice 2](./tillr-settled-decision-conflicts.md#6-the-build-in-slices-that-each-land-alone) part b, [`D-SDC4`](./tillr-settled-decision-conflicts.md#41-optional-decisions-field-plus-closed-index-verification-d-sdc4), [`D-SDC5`](./tillr-settled-decision-conflicts.md#42-recording-filed_by-and-snapshotting-conflict-fields-d-sdc5)): add `CitedDecision` and snapshot fields on `item.Conflict`, build the closed settled-decision index in `tools/tillr-drain/internal/settleddecisions/`, and populate `obstacle_kind`, `filed_by`, `cited_decision_ids`, `cited_decisions`, and `unverified_decisions` in `reportedBlock` without changing conflict routing yet.
- **Held on open owner questions ([`OQ-SDC1`](./tillr-settled-decision-conflicts.md#OQ-SDC1), [`OQ-SDC2`](./tillr-settled-decision-conflicts.md#OQ-SDC2)):**
  - `s3` ([Slice 3](./tillr-settled-decision-conflicts.md#6-the-build-in-slices-that-each-land-alone), [`D-SDC1`](./tillr-settled-decision-conflicts.md#31-why-design-has-no-move-on-a-blind-request-vs-decision-collision-d-sdc1), [`D-SDC2`](./tillr-settled-decision-conflicts.md#32-first-conflict-routing-matrix-d-sdc1-d-sdc2), [`D-SDC6`](./tillr-settled-decision-conflicts.md#43-closing-a-bypassed-conflict-on-tillr-drain-retry-d-sdc6)): first-conflict `design` bypass and `Mover` propagation in `blocked.go`, plus closing bypassed conflicts in `AuthorizeRetry` (`retries.go`).
  - `s4` ([Slice 4](./tillr-settled-decision-conflicts.md#6-the-build-in-slices-that-each-land-alone), [`D-SDC7`](./tillr-settled-decision-conflicts.md#5-what-the-operator-or-owner-is-shown)): foreground watch rule `drain-settled-decision-conflict.toml`, structured conflict rendering across `why`, `waiting`, and Observatory, and the cross-document/README updates of [§7.3](./tillr-settled-decision-conflicts.md#73-what-this-does-not-cover-and-amendments-owed-once-ruled).

## Tasks

### Task s1: Expose request_words and RequestFiler provenance across tillr-item and tillr-view

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Writes:** `tools/tillr-item/item/request.go`, `tools/tillr-item/item/request_alert_test.go`, `tools/tillr-item/item/show.go`, `tools/tillr-item/item/show_test.go`, `tools/tillr-view/serve.go`, `tools/tillr-view/serve_test.go`, plus `just pack-sync` mirrors under `yolo-packs/tillr/files/local/share/tillr/`
- **Criteria:**
  - **c1:** `RequestFiler(r *store.Reader, itemID string) (string, error)` in `tools/tillr-item/item/request.go` reads trimmed `request_words.filed_by` when present (handling pre-column schemas cleanly via `pragma_table_info('request_words')`), falls back to `items.filed_by` and then to the earliest non-empty `placed_by` on `item.update` events for `itemID`, and returns `""` when unrecorded ([§4.2](./tillr-settled-decision-conflicts.md#42-recording-filed_by-and-snapshotting-conflict-fields-d-sdc5), `D-SDC5`).
  - **c2:** `Stored` / `ReadStored` and `ShowWithQuestions` (`tillr item show` in `tools/tillr-item/item/show.go`) populate `RequestWords string` (`json:"request_words,omitempty"`, UTF-8 text from `RequestWords(r, id)`) and `FiledBy string` (`json:"filed_by,omitempty"`, resolved via `RequestFiler(r, id)` so pre-`b427f414` request items also surface their filer), leaving document-backed items with `request_words` omitted ([§5.4](./tillr-settled-decision-conflicts.md#54-tillr-item-show-and-observatory-showgo-servego-hometsx-itemdetailpanetsx)).
  - **c3:** `itemPayload` on `GET /api/v1/items/{id}` in `tools/tillr-view/serve.go` includes `request_words` (`string, omitempty`) and `filed_by` (`string, omitempty`, via `item.RequestFiler`), verified by Go tests in `tools/tillr-item/item` and `tools/tillr-view` covering current filings, pre-column `placed_by`-only rows, unrecorded filers, and non-request items, with `just pack-sync` clean.

### Task s2a: Add optional DECISIONS obstacle field across adapters and repair design conflict instructions

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Writes:** `tools/tillr-drain/drain/obstacle.go`, `tools/tillr-drain/drain/obstacle_test.go`, `tools/tillr-drain/drain/landing_call.go`, `tools/tillr-drain/drain/landing_call_test.go`, `tools/tillr-drain/drain/brief_ending.go`, `tools/tillr-drain/drain/stage.go`, `tools/tillr-drain/drain/brief_seats_test.go`, `tools/tillr-run/backends/brief-template.md`, `config/tillr/brief-template.md`, `tools/tillr-run/backends/pi/keep-going.ts`, `tools/tillr-run/backends/pi/obstacle.ts`, `tools/tillr-run/backends/pi/testdata/obstacle-cases.json`, `tools/tillr-run/claude/landing.go`, `tools/tillr-run/native/ending.go`, plus `just pack-sync` mirrors under `yolo-packs/tillr/files/local/share/tillr/`
- **Criteria:**
  - **c1:** `obstacleFields` in `tools/tillr-drain/drain/obstacle.go` registers `"DECISIONS"` while `obstacleRequired[ObstacleDefinition]` remains `{"CRITERIA", "EVIDENCE"}`; `formatObstacleReport` in `landing_call.go`, `callEndingBrief` in `brief_ending.go`, and the `obstacle` tool schemas/validators in `keep-going.ts`, `obstacle.ts`, `claude/landing.go`, and `native/ending.go` accept and preserve optional `decisions` / `DECISIONS:` on `definition` obstacles without rejecting reports that omit it ([§4.1](./tillr-settled-decision-conflicts.md#41-optional-decisions-field-plus-closed-index-verification-d-sdc4), `D-SDC4`).
  - **c2:** `ObstacleContract` (`obstacle.go`), `tools/tillr-run/backends/brief-template.md`, and `config/tillr/brief-template.md` instruct workers on `OBSTACLE: definition` to list broken settled decision IDs on optional `DECISIONS: <id>, ...` (or `<path>#<id>`), and `requestObstacleDesignInstruction` (`obstacle.go`) and `briefValuesFor` (`stage.go`) replace *"Update the design document's decision ledger under docs/ so the recorded decision matches the request"* with the provenance-respecting guidance of [§3.3](./tillr-settled-decision-conflicts.md#33-repairing-the-design-brief-instruction-d-sdc3) (`D-SDC3`) while preserving `DesignProvenanceRule` and `"has no item block"`.
  - **c3:** Unit tests across `tools/tillr-drain` (`obstacle_test.go`, `landing_call_test.go`, `brief_seats_test.go`), `tools/tillr-run` (`obstacle-cases.json`, `claude`, `native`), and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` pass with `just pack-sync` clean.

### Task s2b: Build closed settled-decision index and snapshot conflict provenance onto item.Conflict

- **Seat:** build
- **After:** s1, s2a
- **Waits on questions:** none
- **Writes:** `tools/tillr-item/item/conflict.go`, `tools/tillr-item/item/conflict_test.go`, `tools/tillr-drain/internal/settleddecisions/doc.go`, `tools/tillr-drain/internal/settleddecisions/index.go`, `tools/tillr-drain/internal/settleddecisions/index_test.go`, `tools/tillr-drain/drain/blocked.go`, `tools/tillr-drain/drain/blocked_test.go`, plus `just pack-sync` mirrors under `yolo-packs/tillr/files/local/share/tillr/`
- **Criteria:**
  - **c1:** `item.CitedDecision` and optional fields `ObstacleKind`, `Mover`, `FiledBy`, `CitedDecisionIDs`, `CitedDecisions`, and `UnverifiedDecisions` are added to `item.Conflict` in `tools/tillr-item/item/conflict.go` (`WaitingOn` stays `"owner"` or `"design"` or `"worker"` so `checkWaitingOn` invariants hold), round-tripping cleanly alongside historical `item.conflict` payloads ([§4.2](./tillr-settled-decision-conflicts.md#42-recording-filed_by-and-snapshotting-conflict-fields-d-sdc5), `D-SDC5`).
  - **c2:** New package `tools/tillr-drain/internal/settleddecisions` (`// tillr-arch: layer=0 imports=`, adding no new `.go` file to `tools/tillr-drain/drain/`) builds the closed settled-decision index from active `decisions` rows (`status = 'active'`) and tracked `docs/**/*.md` blobs at `TrunkRef` (unsuperseded `ID`-first `Decision Ledger` rows and answered `OQ-*` directives, excluding `yolo-packs/`, open `💬` questions, and `superseded`/`revoked` rows, with `"owner"` authority winning on duplicate IDs and `docs/` kept in `Source`), extracts candidate tokens from `DECISIONS:` and `EVIDENCE` / conflict text, sets `NamedInRequest` from bounded token membership in `request_words`, and collects unmatched explicit `DECISIONS:` entries in `UnverifiedDecisions` ([§4.1](./tillr-settled-decision-conflicts.md#41-optional-decisions-field-plus-closed-index-verification-d-sdc4), `D-SDC4`).
  - **c3:** `reportedBlock` in `tools/tillr-drain/drain/blocked.go` populates `ObstacleKind`, `FiledBy` (via `item.RequestFiler` on filed requests), `CitedDecisionIDs`, `CitedDecisions`, and `UnverifiedDecisions` on recorded `item.Conflict` events while keeping existing routing unchanged until `s3`; tests cover `DECISIONS:`-only, `EVIDENCE`-only (`R-OD1`/`D-OD3`), non-`R`/`D` ledger IDs (`ADR-04`), hyphenated non-decisions (`utf-8`, `run-pi`), open `OQ-*` / `revoked` exclusions, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes with `just pack-sync` clean.

### Task s3: Bypass design on first settled-decision conflict and close bypassed conflicts on retry

- **Seat:** build
- **After:** s2b
- **Waits on questions:**
  - [`docs/design/tillr-settled-decision-conflicts.md#OQ-SDC1`](./tillr-settled-decision-conflicts.md#OQ-SDC1) — first-conflict mover on non-owner filed requests
  - [`docs/design/tillr-settled-decision-conflicts.md#OQ-SDC2`](./tillr-settled-decision-conflicts.md#OQ-SDC2) — unattended mover when no foreground operator session is attached
- **Writes:** `tools/tillr-drain/internal/settleddecisions/`, `tools/tillr-drain/drain/blocked.go`, `tools/tillr-drain/drain/blocked_test.go`, `tools/tillr-drain/drain/retries.go`, `tools/tillr-drain/drain/retries_test.go`, plus `just pack-sync` mirrors under `yolo-packs/tillr/files/local/share/tillr/`
- **Criteria:**
  - **c1:** `reportedBlock` in `tools/tillr-drain/drain/blocked.go` implements the first-conflict routing matrix of [§3.2](./tillr-settled-decision-conflicts.md#32-first-conflict-routing-matrix-d-sdc1-d-sdc2) (`D-SDC1`, `D-SDC2`): bypassing `design` on the first report (`Status: "owner"`, `WaitingOn: "owner"`, `DesignRunID: ""`) on blind filed-request collisions, non-owner collisions with `authority == "owner"` decisions, and document-backed collisions with `authority == "owner"` decisions, setting `Mover` per the owner's rulings on [`OQ-SDC1`](./tillr-settled-decision-conflicts.md#OQ-SDC1) and [`OQ-SDC2`](./tillr-settled-decision-conflicts.md#OQ-SDC2), while routing targeted `D-*` revisions, owner-filed named-ruling revisions, and zero-decision conflicts to `design`.
  - **c2:** `conflictDecision` in `blocked.go` propagates non-empty `c.Mover` onto `Decision.Seat` under `ReasonConflictOwner` while preserving historical fallback behavior when `c.Mover == ""`, and `AuthorizeRetry` in `tools/tillr-drain/drain/retries.go` appends `item.Conflict{Status: "closed", WaitingOn: "worker", Mover: ""}` in the same transaction when releasing a blocked item whose latest conflict has `Status == "owner"` and `DesignRunID == ""` ([§4.3](./tillr-settled-decision-conflicts.md#43-closing-a-bypassed-conflict-on-tillr-drain-retry-d-sdc6), `D-SDC6`).
  - **c3:** Unit tests in `tools/tillr-drain/drain` verify every row of the [§3.2](./tillr-settled-decision-conflicts.md#32-first-conflict-routing-matrix-d-sdc1-d-sdc2) matrix, `AuthorizeRetry` conflict closure and subsequent re-raise behavior, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes with `just pack-sync` clean.

### Task s4: Ship foreground watch rule, render conflict details on why/waiting/Observatory, and update docs

- **Seat:** build
- **After:** s3
- **Waits on questions:**
  - [`docs/design/tillr-settled-decision-conflicts.md#OQ-SDC1`](./tillr-settled-decision-conflicts.md#OQ-SDC1) — operator vs owner guidance and mover rendering
  - [`docs/design/tillr-settled-decision-conflicts.md#OQ-SDC2`](./tillr-settled-decision-conflicts.md#OQ-SDC2) — unattended mover rendering and alert guidance
- **Writes:** `tools/tillr-watch/rules/drain-settled-decision-conflict.toml`, `tools/tillr-watch/triage_cutover_test.go`, `tools/tillr-drain/internal/settleddecisions/`, `tools/tillr-drain/drain/why.go`, `tools/tillr-drain/drain/why_test.go`, `tools/tillr-view/waiting.go`, `tools/tillr-view/waiting_conflict.go`, `tools/tillr-view/serve.go`, `tools/tillr-view/web/src/components/Home.tsx`, `tools/tillr-view/web/src/components/ItemDetailPane.tsx`, `tools/tillr-drain/README.md`, `tools/tillr-view/README.md`, `docs/design/operator-decisions-inside-tillr.md`, `docs/design/tillr-request-amendment.md`, `docs/design/tillr-judge-and-lifecycle.md`, plus `just pack-sync` mirrors under `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** `tools/tillr-watch/rules/drain-settled-decision-conflict.toml` ships with `pattern = "predicate_match"`, `match = 'event.status == "owner" and not empty(event.cited_decisions) and item.state != charter.closed and item.state not in charter.finished'`, `clear_when = 'event.status != "owner"'`, and `receiver = "foreground"` ([§5.1](./tillr-settled-decision-conflicts.md#51-immediate-tillr-watch-alert-toolstillr-watchrulesdrain-settled-decision-conflicttoml)), passing `tillr watch lint` and `go -C tools/tillr-watch test ./...` ( firing on the first settled-decision conflict and clearing on retry/close).
  - **c2:** `why.go` (backed by formatting helpers in `tools/tillr-drain/internal/settleddecisions`), `waiting.go`, and `waiting_conflict.go` attribute `Summary.OperatorNext` vs `Summary.OwnerWaiting` from `c.Mover` and render `filed_by`, `request_words` (or `body_ref`), each broken `CitedDecision` (`id`, `authority`, `source`, `summary`), worker `EVIDENCE`, and the close / retry / supersede actions ([§5.2](./tillr-settled-decision-conflicts.md#52-tillr-drain-why-toolstillr-draindrainwhygo), [§5.3](./tillr-settled-decision-conflicts.md#53-tillr-view-waiting-toolstillr-viewwaitinggo-waiting_conflictgo)), with `go -C tools/tillr-drain test . -run '^TestArchitecture$'` green.
  - **c3:** `serve.go`, `Home.tsx`, and `ItemDetailPane.tsx` expose the active conflict's `cited_decisions` and `mover` and render the comparison card (`filed_by` + `request_words`, broken decisions with `EpistemicBadge` and `DocumentPane` source links, worker evidence, and copyable `tillr item close` / `tillr drain retry` commands) ([§5.4](./tillr-settled-decision-conflicts.md#54-tillr-item-show-and-observatory-showgo-servego-hometsx-itemdetailpanetsx)), verified by `tools/tillr-view` Go and web tests.
  - **c4:** `tools/tillr-drain/README.md`, `tools/tillr-view/README.md`, `docs/design/operator-decisions-inside-tillr.md`, `docs/design/tillr-request-amendment.md`, and `docs/design/tillr-judge-and-lifecycle.md` carry the cross-references and behavior updates of [§7.3](./tillr-settled-decision-conflicts.md#73-what-this-does-not-cover-and-amendments-owed-once-ruled), with `just pack-sync` and `tillr-docs-check` passing.
