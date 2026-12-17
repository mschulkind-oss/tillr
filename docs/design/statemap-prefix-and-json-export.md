---
title: "statemap: prefixed Go code generation and deterministic JSON AST export"
status: accepted
stage: DECIDED
updated: 2026-12-10
depends-on:
  - ../reference/statemap.md
summary: "Specifies optional --prefix symbol namespacing for statemap gen --go, deterministic schema_version 1 JSON AST export for statemap export --json, and matching .statemap.json fields for statemap verify inside standalone tools/statemap."
---

# `statemap`: prefixed Go generation and deterministic JSON AST export

> **In short.** A multi-kind **charter** (a consumer repository whose workflow defines multiple item-kind state machines, such as `lead.sm` and `bug.sm`, in one Go package) cannot currently share one package or run machine-readable parity tests without hand-rolling `.sm` parsers. This design adds an optional `--prefix <Name>` flag to `statemap gen --go`, a deterministic `statemap export --json` abstract syntax tree (AST) emitter, and matching `.statemap.json` fields inside standalone [`tools/statemap`](../../tools/statemap/).

**Reads with:** [`statemap.md`](../reference/statemap.md) (baseline `.sm` DSL, `check`, `export --md`, `gen --go`, and [`D-SM1`](../reference/statemap.md#D-SM1)–[`D-SM7`](../reference/statemap.md#D-SM7)).
**Status:** Grounded against `HEAD` on 2026-12-10. None of the new flags or JSON export types exist yet. Decisions [`D-SMPJ1`](#D-SMPJ1) through [`D-SMPJ5`](#D-SMPJ5) are designer's decisions, open to owner overturn; zero open questions remain.

---

## 1. Problem and Ground Truth

External consumer ticket `TILLR-45` (`forms-auto-qa` / `salvage`) identified two gaps when authoring multiple `.sm` specs in one Go package, plus one path mismatch in the filed request:

1. **Unprefixed Go symbols (`tools/statemap/codegen/codegen.go`):** `codegen.Options` carries only `Package string`. For a **behavioral router spec** (a `.sm` file without a `storage` stanza), `codegen.GenerateGo` emits unprefixed package-level identifiers (`State`, `Event`, `Handlers`, `Step`, `TransitionResult`, `ErrUndeclaredTransition`, `UndeclaredTransitionError`, `<Event>Input`, `<Event>Output`, and unexported `as<Event>Input`). Placing two generated files in one Go package fails `go build` with duplicate symbol declarations. By contrast, a **storage-mode spec** (a `.sm` file with a `storage` stanza) branches to `generateStorageGo` in [`tools/statemap/codegen/sql.go`](../../tools/statemap/codegen/sql.go), which already namespaces its single exported constructor as `Declared<Machine>Machine`.
2. **No JSON AST exporter (`tools/statemap/export/export.go` and `tools/statemap/cmd/statemap/main.go`):** `export` exposes only `RenderMarkdown` and `CheckDrift`, and `runExport` accepts only `--md`, `--template`, `--out`, and `--check`. Consumers testing parity between `.sm` specs and external manifests such as `definition.json` must write ad-hoc `.sm` scanners.
3. **Repository verification manifest (`tools/statemap/verify/verify.go`):** `verify.SpecConfig` exposes `Spec`, `MD`, `Template`, `Go`, `Pkg`, `SQL`, `SkipMD`, `SkipGo`, and `SkipSQL`, with no fields to pass a Go symbol prefix or check a committed JSON AST file for drift.
4. **Module boundary (`tools/statemap` vs. `tools/tillr/statemachine`):** `TILLR-45` asked for unit tests in `tools/tillr/statemachine`, but [`tools/statemap/go.mod`](../../tools/statemap/go.mod) declares `module github.com/mschulkind-oss/tillr/tools/statemap` with zero `require` directives ([`D-SM2`](../reference/statemap.md#D-SM2)). Meanwhile, [`tools/tillr/statemachine/`](../../tools/tillr/statemachine/) holds only the SQLite DDL compiler (`compile.go`, `declaration.go`, `transition.go`, `statemachine_test.go`, defining `Declaration`, `Edge`, and `Guard`) and does not import `tools/statemap` (`rg -n "statemap" tools/tillr/statemachine/` returned no matches, exit 1, on 2026-12-10). Unit and CLI tests therefore belong in `tools/statemap` ([`D-SMPJ5`](#D-SMPJ5)).

---

## 2. Prefixed Go Code Generation (`statemap gen --go --prefix`)

Add `Prefix string` to `codegen.Options` and an optional `--prefix <Name>` flag to `statemap gen --go` ([`D-SMPJ1`](#D-SMPJ1)).

### 2.1 Flag and Validation Rules

- **Omitted `--prefix` (empty string):** `codegen.GenerateGo` produces output byte-identical to today.
- **Normalization and validation:** Trim surrounding whitespace from `Prefix`. If non-empty, `Prefix` must start with an ASCII letter (`A`–`Z` or `a`–`z`) and contain only ASCII letters, digits, or `_`/`-` separators; `codegen.GenerateGo` normalizes it with `pascalCase` (so `--prefix lead` and `--prefix Lead` both yield `Lead`) and returns an error if the result is empty or not a valid exported Go identifier.
- **Mutually exclusive combinations:**
  - `statemap gen --sql --prefix <Name>` fails with exit code `2` (`--prefix` is valid only with `--go`).
  - `codegen.GenerateGo` returns an error when `opts.Prefix != ""` and `m.Storage != nil`, because `generateStorageGo` already namespaces `Declared<Machine>Machine`.
- **Drift check:** `statemap gen --go <spec> --pkg <pkg> --prefix <Name> --out <file> --check` runs `codegen.CheckDrift` against the prefixed output.

### 2.2 Symbol Mapping Table

When `Prefix` normalizes to `<P>` (for example, `Lead`), every package-level identifier emitted by `codegen.GenerateGo` is prefixed so two behavioral machines in the same Go package never collide:

| Unprefixed (`Prefix == ""`) | Prefixed (`Prefix == "Lead"`) | Role |
| :--- | :--- | :--- |
| `type State string` | `type LeadState string` | State enum type (`Valid()`, `IsTerminal()`) |
| `State<Name>` | `LeadState<Name>` | State enum constants |
| `type Event string` | `type LeadEvent string` | Event enum type (`Valid()`) |
| `Event<Name>` | `LeadEvent<Name>` | Event enum constants |
| `type <Struct> struct` | `type Lead<Struct> struct` | Standalone structs declared in `m.Structs` |
| `type <Event>Input struct` | `type Lead<Event>Input struct` | Typed event input payload |
| `type <Event>Output struct` | `type Lead<Event>Output struct` | Typed event output payload |
| `var ErrUndeclaredTransition` | `var ErrLeadUndeclaredTransition` | Sentinel error (retains Go `Err` prefix) |
| `type UndeclaredTransitionError` | `type LeadUndeclaredTransitionError` | Structured error (`Unwrap()` returns sentinel) |
| `type TransitionResult` | `type LeadTransitionResult` | Transition outcome struct |
| `type Handlers interface` | `type LeadHandlers interface` | Guard and effect handler interface |
| `func as<Event>Input` | `func asLead<Event>Input` | Unexported input coercion helper |
| `func Step(...)` | `func LeadStep(...)` | Exhaustive transition router |

Error messages inside `asLead<Event>Input` and `LeadStep` reference the prefixed type and constant names (`Lead<Event>Input`, `LeadEvent<Name>`, `LeadHandlers`). Method names inside `LeadHandlers` (guards and effects) are interface methods scoped to `LeadHandlers` and keep their declared `pascalCase` names.

---

## 3. Deterministic JSON AST Export (`statemap export --json`)

Add `export.RenderJSON(m *spec.Machine) ([]byte, error)` and wire `--json` into `statemap export` ([`D-SMPJ2`](#D-SMPJ2), [`D-SMPJ3`](#D-SMPJ3)).

### 3.1 CLI Contract

Update `statemap export` usage to:

```text
statemap export <--md|--json> <spec> [--template <file>] [--out <file>] [--check]
```

- Exactly one of `--md` or `--json` is required; passing both or neither exits with code `2`.
- Combining `--template` with `--json` exits with code `2`.
- Passing `--check` without `--out <file>` exits with code `2`.
- Without `--out`, the formatted JSON is written to `stdout`; with `--out <file>`, it is written via `writeFileAtomically`.

### 3.2 Validation and Drift Verification

`export.RenderJSON` validates `m` with `check.Check(m)` before encoding and returns the formatted diagnostic error if `!res.OK`, matching `export.RenderMarkdown`. When `--check --out <file>` is passed, `runExport` compares the freshly rendered JSON byte-for-byte against `<file>` via `export.CheckDrift` (a **drift check** that exits `1` with a first-line diff summary if the checked-in file differs).

### 3.3 JSON AST Schema (`schema_version: 1`)

`export.RenderJSON` encodes a dedicated set of JSON DTO types (`JSONMachine`, `JSONStorage`, `JSONStruct`, `JSONState`, `JSONField`, `JSONEvent`, `JSONSubsystem`, `JSONBounded`, `JSONTransition`) using 2-space indentation (`json.MarshalIndent(..., "", "  ")`) plus a single trailing newline (`\n`).

- **Determinism:** `File` and `Line` fields from `spec.Machine` are omitted so output is byte-identical across worktrees, file moves, and comment edits.
- **Order:** `structs`, `states`, `events`, `subsystems`, and `transitions` preserve `.sm` declaration order.
- **Empty slices:** `states`, `events`, and `transitions` always serialize as JSON arrays (`[]`), never `null`.

```json
{
  "schema_version": 1,
  "name": "lead",
  "package": "charter",
  "rationale": "Lead lifecycle machine.",
  "states": [
    {
      "name": "open",
      "initial": true,
      "kind": "normal"
    },
    {
      "name": "awaiting_owner",
      "kind": "human_wait",
      "owner": "owner"
    },
    {
      "name": "closed",
      "terminal": true,
      "kind": "normal"
    }
  ],
  "events": [
    {
      "name": "review",
      "input": [{ "name": "Note", "type": "string" }],
      "output": [{ "name": "Accepted", "type": "bool" }]
    }
  ],
  "subsystems": [
    {
      "name": "triage",
      "rationale": "Initial review transitions."
    }
  ],
  "transitions": [
    {
      "subsystem": "triage",
      "from": "open",
      "event": "review",
      "to": "open",
      "guard": "NeedsMoreInfo",
      "witness": "revision_count",
      "effect": "RecordReview",
      "actor": "reviewer",
      "code": "(*Router).review in lead.go"
    }
  ]
}
```

Field rules:
- `states[].kind` is always populated (`"normal"`, `"wait"`, or `"human_wait"`). Boolean modifiers (`initial`, `terminal`, `reclaimable`) and optional strings (`owner`, `timeout`, `escalate`, `rationale`) use `omitempty`.
- `transitions[].bounded` serializes as `{"counter": "...", "max": N, "escalate": "..."}` when non-nil and is omitted otherwise.
- `storage` is omitted on behavioral router specs and populated (`table`, `id_column`, `state_column`, `generation_column`) on storage-mode specs.
- `subsystems` carries each subsystem's `name` and optional `rationale`; transitions reference their parent via `subsystem` rather than duplicating transition arrays.

---

## 4. Repository Verification (`statemap verify`, `.statemap.json`)

Extend `verify.SpecConfig` in [`tools/statemap/verify/verify.go`](../../tools/statemap/verify/verify.go) with three optional JSON fields ([`D-SMPJ4`](#D-SMPJ4)):

```go
Prefix   string `json:"prefix,omitempty"`
JSON     string `json:"json,omitempty"`
SkipJSON bool   `json:"skip_json,omitempty"`
```

- **Go verification:** `verify.Run` passes `codegen.Options{Package: pkg, Prefix: sc.Prefix}` to `codegen.GenerateGo`.
- **JSON verification:** When `sc.JSON != ""` and `!sc.SkipJSON`, `verify.Run` calls `export.RenderJSON(m)` and `export.CheckDrift(jsonAbs, rendered)`, recording any error as a `verify.Finding` with `Target: jsonRel`. Specs without `json` configured undergo no JSON check.

---

## 5. Decision Ledger

All entries below are **designer's decisions**, open to owner overturn.

| ID | Decision & Rejected Alternatives | Date & Author | Section | OQ? |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-SMPJ1"></a>`D-SMPJ1` | **Add optional `--prefix <Name>` (`codegen.Options.Prefix`) normalizing via `pascalCase` and prefixing every package-level Go symbol (keeping `Err<Prefix>UndeclaredTransition` and unexported `as<Prefix><Event>Input`).** Preserves byte-identical unprefixed output when omitted and eliminates all symbol collisions across multi-machine packages. **Rejected:** auto-prefixing from `machine <name>` by default (breaks existing single-machine callers); prefixing only `State`/`Event`/`Handlers`/`Step` (leaves `TransitionResult`, `ErrUndeclaredTransition`, payload structs, and `as<Event>Input` colliding); embedding a Go prefix in `.sm` syntax (couples the DSL to Go package layout). | 2026-12-10, designer | [§2](#2-prefixed-go-code-generation-statemap-gen---go---prefix) | No |
| <a id="D-SMPJ2"></a>`D-SMPJ2` | **Add `--json` as a mutually exclusive format flag on `statemap export` alongside `--md`, sharing `check.Check` validation and `--out`/`--check` drift verification.** Keeps all spec exports under one subcommand with uniform CI drift flags. **Rejected:** adding a separate top-level `statemap ast` subcommand (splits export UX and duplicates `--out`/`--check` wiring); skipping `check.Check` in `--json` mode (lets downstream tests consume structurally invalid specs). | 2026-12-10, designer | [§3.1](#31-cli-contract), [§3.2](#32-validation-and-drift-verification) | No |
| <a id="D-SMPJ3"></a>`D-SMPJ3` | **Emit a dedicated `schema_version: 1` JSON AST (`export.RenderJSON`) omitting `File` and `Line` fields.** Keeps `export --json` byte-deterministic across worktrees and comment edits so `--check` drift verification works reliably in CI, and preserves `.sm` declaration order. **Rejected:** serializing `spec.Machine` directly with `encoding/json` (leaks worktree-specific `File` paths and comment-sensitive `Line` numbers, breaking deterministic `--check` comparisons and coupling consumers to internal parser struct layouts). | 2026-12-10, designer | [§3.3](#33-json-ast-schema-schema_version-1) | No |
| <a id="D-SMPJ4"></a>`D-SMPJ4` | **Expose optional `prefix`, `json`, and `skip_json` fields on `verify.SpecConfig` in `.statemap.json`.** Lets multi-machine consumer repositories verify prefixed Go files and checked-in JSON ASTs through `statemap verify` without breaking existing manifests. **Rejected:** adding CLI-only `--prefix`/`--json` flags to `statemap verify` without manifest fields (cannot configure distinct prefixes or JSON targets per spec in one repo); auto-enabling `.json` drift checks for every discovered `.sm` spec (breaks existing repos that do not check in JSON ASTs). | 2026-12-10, designer | [§4](#4-repository-verification-statemap-verify-statemapjson) | No |
| <a id="D-SMPJ5"></a>`D-SMPJ5` | **Keep all unit and CLI tests inside standalone `tools/statemap` (`codegen`, `export`, `verify`, `cmd/statemap`) instead of `tools/tillr/statemachine`.** Preserves the zero-dependency module boundary in [`D-SM2`](../reference/statemap.md#D-SM2) (`tools/tillr/statemachine` compiles SQLite DDL and does not import `tools/statemap`). **Rejected:** adding `statemap` tests to `tools/tillr/statemachine` (would force a cross-module dependency or duplicate test harnesses across unrelated packages). | 2026-12-10, designer | [§1](#1-problem-and-ground-truth), [§6](#6-test-plan-and-module-boundary) | No |

---

## 6. Test Plan and Module Boundary

The build worker implements and tests all changes strictly inside [`tools/statemap`](../../tools/statemap/):

1. **`tools/statemap/codegen/codegen_test.go`:**
   - Unprefixed generation remains byte-identical when `Options.Prefix == ""`.
   - Prefixed generation (`Prefix: "Lead"` and lowercase `Prefix: "lead"`) emits `LeadState`, `LeadEvent`, `LeadHandlers`, `LeadStep`, `LeadTransitionResult`, `ErrLeadUndeclaredTransition`, `LeadUndeclaredTransitionError`, `Lead<Event>Input`, `Lead<Event>Output`, and `asLead<Event>Input`.
   - Two distinct specs generated with different prefixes (`Lead` and `Bug`) into the same package compile together cleanly under `go/parser` + `go build` (testing in a temp Go package directory with overlapping event/state names).
   - Invalid prefixes (e.g., `"123"`, `"bad prefix!"`) and `--prefix` on storage-mode specs return descriptive errors.
2. **`tools/statemap/export/export_test.go`:**
   - `RenderJSON` emits `schema_version: 1`, machine name, states with `initial`/`terminal`/`reclaimable`/`kind`/`owner`/`timeout`/`escalate`, events with typed `input`/`output` fields, subsystems, and transitions with `guard`/`witness`/`bounded`/`effect`/`actor`/`code`.
   - Output omits `File` and `Line` and is byte-identical across identical specs parsed from different file paths or with extra comments.
   - Invalid specs fail `RenderJSON` with `check.Check` diagnostics.
3. **`tools/statemap/cmd/statemap/main_test.go`:**
   - `statemap gen --go --prefix Lead <spec> --out <file>` and `--check` (both matching and drifted).
   - `statemap gen --sql --prefix Lead <spec>` exits `2`.
   - `statemap export --json <spec>` to stdout, `--out <file>`, and `--check` (matching and drifted).
   - Flag error cases: `--md` + `--json`, neither `--md` nor `--json`, and `--json --template`.
4. **`tools/statemap/verify/verify_test.go`:**
   - `.statemap.json` entry with `prefix` and `json` passes `verify.Run` when Go and JSON files match and reports `Finding` entries on drift.
