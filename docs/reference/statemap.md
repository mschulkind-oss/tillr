---
title: "statemap: standalone zero-dependency transition-graph verifier, doc exporter, and Go router generator"
status: in-review
stage: CURRENT
updated: 2026-12-05
depends-on:
  - drain-transitions.md
  - ../design/tillr-state-machines.md
  - ../design/escalation-ladder.md
summary: "Specifies tools/statemap, a standalone ~400–600 LOC zero-dependency Go CLI that reads one declarative .sm transition-graph spec, statically rejects the four structural defect classes (dead-ends, unowned waits without timeout, unguarded self-loops, and non-terminal end states / terminal escapes), exports Markdown transition tables and Mermaid diagrams with CI drift checks, and generates compile-time-checked Go Handlers interfaces and exhaustive Step() routers."
---

# `statemap`: standalone transition-graph verifier, doc exporter, and Go router generator

**Reads with:** [`drain-transitions.md`](drain-transitions.md) (Phase 1 manual transition-graph reference and 2026-12-05 defect audit), [`tillr-state-machines.md`](../design/tillr-state-machines.md) (SQLite entity-table enforcement), and [`escalation-ladder.md`](../design/escalation-ladder.md) (runtime hold-handler registry)
**Status:** Grounded against `HEAD` (`dbccfb24df37`, 2026-12-05). At that commit `tools/statemap` did not exist (`ls tools/statemap` failed on 2026-12-05). The tree now has `tools/statemap` with the `check`, `export`, and `gen` packages and the `statemap` gate check in `tools/gate/checks/statemap.json`. Decisions [`D-SM1`](#D-SM1) through [`D-SM7`](#D-SM7) are designer decisions open to owner overturn; zero open questions block the five implementation tasks (`sm-dsl-1` through `sm-dsl-5`).

---

## 1. Problem and Motivation

The Phase 1 audit in [`drain-transitions.md` Section 8](drain-transitions.md#8-four-structural-defects-audit) surfaced 12 structural defects in `tools/tillr-drain/drain/` at `dbccfb24df37`, including four production bugs observed on 2026-12-05 (`sync-design` `prepareOwnerQuestion` loop, `reopenedAfterRun` vs. retired `StateInProgress`, reopened design item replaying frozen `design` seat on a stale base, and `triage-failed` alert settlement hijack).

Those bugs share one root cause: **behavioral routing logic lives in scattered `if`/`switch` chains across Go files, while documentation lives in hand-maintained Markdown.** Neither the Go compiler nor CI checks that:

1. every non-terminal state has an executable exit (no dead-ends),
2. every wait state has an owner and a timeout/escalation edge (no unowned waits),
3. every self-loop carries a monotonic progress witness or a bounded retry counter with an escalation edge (no unbounded `(state, actor, input_digest)` cycles),
4. terminal states are truly terminal (no non-terminal end states and no hijacks out of settled/terminal states), and
5. the checked-in transition documentation matches the live Go router.

### Relationship to existing tillr designs

`statemap` complements - rather than replaces - two sibling mechanisms:

| Layer | Design / Package | What it enforces | Coupling |
| :--- | :--- | :--- | :--- |
| **Persistence / SQLite** | [`tillr-state-machines.md`](../design/tillr-state-machines.md) (`tools/tillr/statemachine`) | `CHECK` constraints, `RAISE(ABORT)` triggers, CAS `generation`/`lease_epoch` on `state.db` | Tightly coupled to `tools/tillr/store` and SQLite |
| **Runtime hold registry** | [`escalation-ladder.md`](../design/escalation-ladder.md) (`holdrules`, `LoopHandlerRegistry`) | Every `holdrules.Rule` binds a non-nil live Go handler function | Coupled to `tools/tillr-drain` |
| **Behavioral routing & docs** | **`statemap`** (`tools/statemap`, this design) | Static 4-defect graph verification, generated Markdown + Mermaid docs, and compile-time Go `Handlers` + `Step()` router from one `.sm` spec | **Zero coupling** - standalone Go module usable on any Go repo |

### Prior art and why a small standalone Go tool fits best

Four prior-art tools inform this design:

- **`geml-statechart`** - demonstrates clean declarative statechart syntax with inline human prose and Mermaid export, but targets a different language/runtime ecosystem and does not generate idiomatic Go `Handlers` interfaces.
- **`verispec-sdd`** - demonstrates binding specification documents directly to machine-checked verification artifacts, motivating our single-source-of-truth `.sm` -> Markdown + Go pipeline.
- **`smcheck`** - demonstrates fast static graph checks for dead-ends, unreachable states, and missing guards without requiring a full model checker (TLA+/Spin).
- **`statescope`** - demonstrates visual state-graph export and drift detection against checked-in documentation.

Adopting an external non-Go toolchain or a heavy formal-methods solver would add runtime dependencies to CI and still leave a gap between the spec and Go compilation. Building `tools/statemap` as a **~400–600 LOC standalone zero-dependency Go module** gives any Go repository static graph checking, drift-checked Markdown/Mermaid docs, and compile-time Go router enforcement using only the Go standard library.

---

## 2. Declarative Source Format (`.sm` DSL)

`statemap` reads one plain-text `.sm` specification file per state machine ([`D-SM1`](#D-SM1)). A `.sm` file is line-oriented, git-diff-friendly, supports `#` comments and indented multi-line prose rationale blocks, and parses with ~120 LOC of pure Go stdlib code (zero third-party dependencies).

### Grammar overview

A `.sm` file has four top-level stanza kinds:

1. **Header (`machine`):** machine name, optional `package` default, and optional multi-line `rationale` prose.
2. **States (`state`):** state identifier plus attributes:
   - `initial` - entry state (at least one required),
   - `terminal` - end state (must have out-degree 0; any outgoing transition from a `terminal` state is a static error),
   - `wait owner=<actor> timeout=<duration> escalate=<state>` - wait state with explicit owner and bounded timeout target, or `human_wait owner=<actor>` for genuine human-authority waits (e.g., `owner_decision`),
   - `role=<name>` (optional) - what the state means for recovery: `operational`, `fault`, `owner-decision`, `idle`, `projection` or `storage-view`. A **role** *(coined in [design section 8.2](../design/statemap-liveness.md#82-state-roles))* is not the state's owner. A non-terminal `held` or `human_wait` state in a router must name one,
   - optional `rationale:` prose block.
3. **Events (`event`):** event identifier plus typed `input { field type, ... }` and `output { field type, ... }` field lists (using Go scalar/slice types such as `string`, `int`, `bool`, `[]string`).
4. **Transitions (`on`):** directed edge inside a `subsystem <name>` block (optional grouping for Markdown sections and Mermaid subgraphs):
   - `from <state> on <event> -> <next_state>`
   - `guard <GuardName>` (optional; required when multiple edges share `(from, on)`),
   - `witness <field_or_monotonic_expr>` **or** `bounded <counter_field> max=<N> escalate=<state>` (**required whenever `next_state == from`**),
   - `effect <EffectName>` (optional; generates a method on `Handlers`),
   - `actor <actor_name>` (next actor / handler ID),
   - `code <symbol_anchor>` (source symbol reference for Markdown export, never a bare line number),
   - `rationale:` inline prose explaining the routing contract,
   - `trigger <automatic|manual|shutdown|observation>` (optional) - what makes the edge fire. A **trigger** *(coined in [design section 8.3](../design/statemap-liveness.md#83-transition-triggers))* overrides the trigger of the transition's actor,
   - `admission <committed|failed>` (optional) - one half of an **admission** *(coined in [design section 8.4](../design/statemap-liveness.md#84-admission-edges))*: filing, or joining, an investigation item for a fault. The `committed` edge needs a `failed` self-loop on the same state and event.

5. **Actors (`actor`):** a top-level stanza, `actor <name> trigger=<trigger>`, that maps each actor name to a trigger. A `prefix:*` line such as `actor seat:* trigger=automatic` maps every actor with that prefix. An exact line wins over a pattern. A transition with no actor line for its actor needs its own `trigger` line.

### Concrete example (derived from [`drain-transitions.md`](drain-transitions.md))

```text
machine alert_triage
  rationale:
    Watch alert-episode triage routing outside the ordinary item-lane pool.

state eligible initial
state claimed wait owner=seat:triage timeout=15m escalate=escalated
state settled terminal
state escalated terminal

event claim
  input  { AlertID string, RunID string }
  output { Slot string }

event finish
  input  { AlertID string, RunID string, ExitCode int, TimedOut bool }
  output { DefectItemID string }

subsystem triage_lifecycle
  rationale:
    Once an alert reaches settled, terminal monotonicity forbids hijacking it
    into escalated on teardown errors (2026-12-05 Bug 4).

  from eligible on claim -> claimed
    guard  HasRunnableTriageSeat
    effect ClaimAndStageTriage
    actor  seat:triage
    code   "(*Loop).dispatchAlertTriage in alert_triage.go"

  from claimed on finish -> settled
    guard  EpisodeAlreadySettled
    actor  drain
    code   "(*Loop).finishAlertTriage in alert_triage.go"

  from claimed on finish -> escalated
    guard  RunFailedOrUnrecorded
    effect RecordTriageFailureAndDefect
    actor  whale
    code   "(*Loop).finishAlertTriage in alert_triage.go"
```

Notice how the 2026-12-05 Bug 4 (`triage-failed` settlement hijack) becomes **impossible to express** without failing `statemap check`: `settled` is declared `terminal`, so any `from settled on finish -> escalated` edge is rejected statically, and `claimed -> settled` vs. `claimed -> escalated` must be disambiguated by explicit guards (`EpisodeAlreadySettled` checked before `RunFailedOrUnrecorded`).

---

## 3. CLI Subcommands

`tools/statemap` builds a single binary (`statemap`) with three subcommands:

### 3.1 `statemap check <spec> [--json]`

Statically validates `<spec>` and fails with exit code `1` and deterministic `<file>:<line>: <rule-id>: <message>` diagnostics if any invariant is violated:

| Rule ID | Defect class | Exact static check |
| :--- | :--- | :--- |
| `SM001` | **Dead-end state** | Any state not marked `terminal` has out-degree `0` (and no `timeout` escalation edge). |
| `SM002` | **Unowned wait without timeout** | Any `wait` state omits `owner=<actor>`, or omits `timeout=<duration> escalate=<state>` (unless explicitly declared `human_wait owner=<actor>`). |
| `SM003` | **Unguarded / unbounded self-loop** | Any transition with `next_state == from` lacks both `witness <expr>` and `bounded <counter> max=<N> escalate=<state>`, or names a `bounded` escalation target that does not exist or equals `from`. |
| `SM004` | **Non-terminal end state / terminal escape** | Any state with out-degree `0` is not marked `terminal`, **or** any state marked `terminal` has an outgoing transition (preventing terminal hijacks). |
| `SM005` | **Reachability and symbol integrity** | Any state is unreachable from `initial` states; any transition references an undeclared state or event; multiple transitions share `(from, on)` without distinct `guard` names; or duplicate state/event/guard/effect names exist. |

`SM011` to `SM013` run only with `--liveness`, and only on a router that has at least one `actor` stanza. Their rules are in [design section 8.5](../design/statemap-liveness.md#85-three-rules). An **automatic graph** *(coined there)* holds the edges whose trigger is `automatic`, the timeout edges of `wait` states, and the bounded escalations of those edges. It leaves out failed admissions.

| Rule ID | Defect class | Exact static check |
| :--- | :--- | :--- |
| `SM011` | **Bad declaration** | A role, actor mapping, trigger or admission breaks its rules: an actor with no mapping, a held or `human_wait` state with no role, `idle` on a held state, `owner-decision` off a `human_wait owner=owner` state, a `projection` with a non-`observation` edge into it, a terminal state with a role, an admission that is not automatic, a `failed` admission that is not a self-loop or has no `committed` partner, or a third transition on an admission's event. |
| `SM012` | **Fault with no automatic way out** | A `fault` state has no assured exit, or none of its assured exits leads to recovery in the automatic graph. An assured exit is an automatic, unguarded edge to another state, alone on its event; the timeout edge of a `wait` state; or a complete admission pair. Recovery is an `idle` state, a terminal state that is not `held`, or a committed admission. The message says which case applies: only manual exits, only shutdown exits, only self-loops, a conditional retry without fallback, or an admission with no `failed` partner. |
| `SM013` | **Closed automatic cycle** | An `operational` state cannot reach a goal (a `terminal`, `idle` or `owner-decision` state) through the automatic graph. The message lists the closed set of states it can reach. |

Declaring the roles and triggers is optional for a spec with no `actor` stanza; such a spec is not checked by these rules.

### Repository gates and strict enrollment

The fast `statemap` gate runs `statemap-repo-check --strict-enrollment --liveness` for structure, liveness, and generated Go, SQL, and Markdown drift. The heavy `statemap-live-consumers` gate runs `statemap-repo-check --strict-enrollment --live-consumers` to verify production reachability from the configured shipped Go commands. Test-only callers do not count.

Enroll a router with `"strict": true` in its `.statemap.json` `specs` entry (or `strict` in the machine body), and set `live_consumers.commands`. A `live_consumers.durable` entry names an exact `from`, `event`, `to`, optional `guard`, and a production `caller` and `handoff` for an edge implemented outside the generated router. The check verifies the reachable call, not whether its effects succeeded. A manual clear or a storage write is not evidence of an automatically scheduled successor.

The manifest's `legacy_routers` list grandfathered the existing routers. Remove a path when its router enrolls or is removed; do not add exceptions for new routers. A newly discovered router without strict enrollment fails both gates. Storage machines are not routers and do not need enrollment or a legacy entry; their generated Go and SQL parity is still checked.

Three pilot routers remain legacy until the following edges can be proved:

- **Hold lifecycle:** `triage_fault_held on clear_fault -> cleared` names `ClearItemFaultHoldBy`, but that function refuses `reasonVerifyTriage`. The `ClassifyFaultState` projection also does not schedule the modeled `unheld on evaluate_plan -> retry_refused` edge.
- **Run recovery:** `admit_investigation` has failed self-loops from `run_link_missing_held`, `run_unjudged_held`, and `repeating_call_held` without a durable episode bound (`SM017`). Its existing live-consumer bindings still run in the heavy gate.
- **Heavy proof:** `faulted` has only the modeled shutdown edge `retire_lifecycle`, and that edge has no production caller. The conditional retry in `startHeavy` does not establish an assured automatic fallback from `faulted`.

### 3.1a `statemap export --html` (offline atlas)

`statemap export --html [--root <dir>] [--overlay <file>] --out <file> [--check]` renders one self-contained HTML atlas of the canonical graph: a diagram per machine and a composition diagram. Every diagram offers fullscreen, wheel zoom, drag pan, search/filter, and reset view offline; state-path following and sparse-trace selection are available too. The canonical set is loaded through the shared `verify.LoadCanonical` path (configured specs and discovered specs under the configured `roots`, minus `exclude`). An optional `--overlay` is validated strictly against the graph digest before any output is written; a rejected overlay exits `1` and never replaces `--out`. Usage details live in [`tools/statemap/README.md`](../../tools/statemap/README.md).

Use `tillr-view statemap-snapshot` to capture an overlay without starting a drain
or web server. Pass an existing store and the same graph root to both commands:

```bash
tillr-view statemap-snapshot --help
tillr-view statemap-snapshot --root . --store .tillr/state.db > snapshot.json
statemap export --html --root . --overlay snapshot.json --out atlas.html
```

The snapshot reports the full item count and, for the default `git-lean` charter,
counts by item state. It includes up to 20 items, sorted by most recently updated
with ties broken by item ID. Each trace contains at most the 50 newest mapped
`item.add` or `item.update` observations, shown in event sequence order. The
sequence identifies the committed event; gaps do not imply transitions. The
command omits observations before the latest charter declaration and reports
only the total for custom charters. It emits no item text or raw event payloads.
Regenerate the snapshot if the canonical graph changes.

### 3.2 `statemap export --md <spec> [--template <tmpl>] [--out <file>] [--check]`

Renders human-readable Markdown from `<spec>` using Go's stdlib `text/template`:

- **Default template** emits:
  1. Machine header and top-level `rationale` prose,
  2. One Mermaid `stateDiagram-v2` block showing all states (`[*]` -> initial, terminal -> `[*]`, wait states annotated with owner/timeout, self-loops annotated with witness or bound),
  3. Per-subsystem prose rationale and an 8-column Markdown transition table matching [`drain-transitions.md`](drain-transitions.md): `From State`, `Trigger / Input`, `Guard`, `Progress Witness`, `Output / Side-Effect`, `Next State`, `Next Actor`, `Code Anchor`.
- **Custom template (`--template <tmpl>`)** allows any repository to customize frontmatter, heading levels, or extra columns while consuming the same validated AST.
- **Drift check (`--check --out <file>`)** renders into memory, compares byte-for-byte against `<file>`, and exits `1` with a concise diff summary if the checked-in Markdown drifted from `<spec>`.

### 3.3 `statemap gen --go <spec> --pkg <pkg> [--out <file>] [--check]`

Generates `zz_generated_transitions.go` (formatted via `go/format.Source`, prefixed with `// Code generated by statemap; DO NOT EDIT.`):

- **Typed enums:** `type State string` and `type Event string` with exported constants, `State.Valid() bool`, and `State.IsTerminal() bool`.
- **Typed payloads:** `type <Event>Input struct { ... }` and `type <Event>Output struct { ... }` generated from the event declarations, wrapped in a closed `EventPayload` interface (`isEventPayload()`).
- **`Handlers` interface:** one method per distinct `guard` (`<GuardName>(ctx context.Context, in <Event>Input) bool`) and one method per distinct `effect` (`<EffectName>(ctx context.Context, in <Event>Input) (<Event>Output, error)`).
- **Exhaustive `Step` router:**
  ```go
  func Step(ctx context.Context, current State, ev EventPayload, h Handlers) (State, any, error)
  ```
  `Step` switches on `(current, ev)` in deterministic declaration order, evaluates declared guards via `h`, invokes the matching effect via `h`, and returns `(nextState, out, err)` - or a typed `*UnhandledTransitionError` if no edge/guard matched.
- **Compile-time divergence detection:** adding, removing, or renaming any state, event, guard, effect, or input/output field in `<spec>` changes the generated `Handlers` interface and types; `go build` / `go test` fails immediately until the implementing Go code matches the spec.
- **Drift check (`--check --out <file>`)** verifies the checked-in `zz_generated_transitions.go` matches freshly generated output byte-for-byte.

---

## 4. Module Layout and LOC Budget

`tools/statemap` is a standalone Go module (`module github.com/mschulkind-oss/statemap`, zero `require` lines in `go.mod`) sized at **~400–600 LOC** of non-test Go code:

| File | Responsibility | Target LOC |
| :--- | :--- | :--- |
| `tools/statemap/go.mod` | Standalone module declaration (`go 1.24`, zero dependencies) | ~5 |
| `tools/statemap/model.go` | AST types (`Machine`, `State`, `Event`, `Field`, `Subsystem`, `Transition`) | ~70 |
| `tools/statemap/parser.go` | Line-oriented `.sm` parser with exact `file:line` error reporting | ~130 |
| `tools/statemap/check.go` | Static analyzer implementing rules `SM001`–`SM005` | ~110 |
| `tools/statemap/export_md.go` | `text/template` Markdown + Mermaid `stateDiagram-v2` exporter and `--check` | ~100 |
| `tools/statemap/gen_go.go` | `go/format`-backed Go enum/struct/`Handlers`/`Step()` generator and `--check` | ~120 |
| `tools/statemap/main.go` | Stdlib `flag` CLI wiring (`check`, `export`, `gen`) | ~65 |

Total: **~600 LOC** non-test Go, zero external dependencies, single `go test ./...` suite.

---

## 5. Decision Ledger

All entries below are **designer's decisions**, which the owner may overturn.

| ID | Decision | Rationale & rejected alternatives | Date |
| :--- | :--- | :--- | :--- |
| <a id="D-SM1"></a>`D-SM1` | **Minimal line-oriented `.sm` DSL parsed with Go stdlib.** | Keeps `tools/statemap` strictly zero-dependency, gives clean line-oriented git diffs, supports multi-line `rationale:` prose blocks natively, and yields exact `file:line` diagnostics. **Rejected:** YAML (requires external `gopkg.in/yaml.v3` or a fragile partial parser); JSON (no comments, hostile to multi-line prose rationale). | 2026-12-05, designer |
| <a id="D-SM2"></a>`D-SM2` | **Standalone zero-dependency Go module at `tools/statemap`.** | Usable in any Go repository without importing `tools/tillr*`, SQLite, or store internals, while living in-tree for fast iteration and CI gating. **Rejected:** embedding inside `tools/tillr/statemachine` (couples a generic static checker/generator to tillr's SQLite trigger compiler). | 2026-12-05, designer |
| <a id="D-SM3"></a>`D-SM3` | **Enforce the Self-Loop Invariant (`SM003`) statically.** | Every `from == to` edge must declare either `witness <expr>` or `bounded <counter> max=<N> escalate=<state>`. Directly prevents the 2026-12-05 unbounded self-loop bugs at spec time. **Rejected:** warning-only self-loop checks that CI ignores. | 2026-12-05, designer |
| <a id="D-SM4"></a>`D-SM4` | **Strict terminal immutability (`SM004`).** | Any state marked `terminal` cannot have outgoing edges, and any state with out-degree 0 must be marked `terminal`. Prevents `settled -> escalated` hijacks (2026-12-05 Bug 4) and accidental non-terminal end states. **Rejected:** allowing ad-hoc reopen edges out of `terminal` without modeling an explicit non-terminal intermediate state. | 2026-12-05, designer |
| <a id="D-SM5"></a>`D-SM5` | **Compile-time `Handlers` interface + exhaustive `Step()` router.** | One interface method per guard and per effect ensures spec/code drift fails `go build` instead of silently falling through at runtime. **Rejected:** reflection-based handler maps or stringly-typed callback registries. | 2026-12-05, designer |
| <a id="D-SM6"></a>`D-SM6` | **Customizable Markdown export via Go stdlib `text/template` + `--check` mode.** | Default template emits the 8-column table from [`drain-transitions.md`](drain-transitions.md) plus Mermaid `stateDiagram-v2`, while `--template` supports house frontmatter/conventions and `--check` blocks doc drift in CI. **Rejected:** hardcoded Markdown string concatenation with no template hook. | 2026-12-05, designer |
| <a id="D-SM7"></a>`D-SM7` | **Pilot migration starts with one cohesive `tillr-drain` routing table (`sm-dsl-4`).** | Proves end-to-end value (spec -> `check` -> Markdown -> Go `Handlers` wiring -> CI gate) on one real routing table before migrating the remaining drain tables incrementally. **Rejected:** big-bang rewrite of all 6,500 lines of `plan.go` in one task. | 2026-12-05, designer |

---

## 6. Build Order

Implementation was staged across five sequential single-commit tasks (`sm-dsl-1` through `sm-dsl-5`), with zero open-question waits:

1. **`sm-dsl-1`:** Standalone `tools/statemap` Go module, `.sm` parser, and `statemap check` (`SM001`–`SM005`).
2. **`sm-dsl-2`:** `statemap export --md` (Go `text/template`, 8-column transition tables, Mermaid `stateDiagram-v2`, `--check`).
3. **`sm-dsl-3`:** `statemap gen --go` (`zz_generated_transitions.go` with typed enums, `Input`/`Output` structs, `Handlers` interface, `Step()` router, `--check`).
4. **`sm-dsl-4`:** Pilot migration of one `tillr-drain` routing table to `drain-transitions.sm` -> generated Markdown + Go `Handlers` wiring.
5. **`sm-dsl-5`:** CI gate check (`tools/gate/checks/statemap.json`) running `check`, `export --md --check`, and `gen --go --check`.
