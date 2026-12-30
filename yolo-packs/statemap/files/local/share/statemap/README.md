# `statemap`

`statemap` is a standalone, zero-dependency Go CLI and library for declarative state-machine transition graphs (`.sm` files).

From a single `.sm` specification, `statemap`:

1. **Statically verifies** transition graphs for structural and liveness defects (`SM001`–`SM009`, plus `SM010` with `--liveness`).
2. **Exports deterministic Markdown** transition tables and Mermaid `stateDiagram-v2` diagrams, with `--check` drift detection.
3. **Generates compile-time-checked Go routers** (`State`/`Event` enums, typed `Input`/`Output` structs, a `Handlers` interface, and an exhaustive `Step()` router), with `--check` drift detection.
4. **Verifies whole repositories** (`statemap verify` / `statemap-repo-check`) for both Go and non-Go projects in a single command.

`tools/statemap` uses only the Go standard library (`go 1.24`, zero external dependencies) and lives at `github.com/mschulkind-oss/tillr/tools/statemap`.

---

## Installation

### Via `go install`

```bash
go install github.com/mschulkind-oss/tillr/tools/statemap/cmd/statemap@latest
```

To also install the standalone repo-check binary:

```bash
go install github.com/mschulkind-oss/tillr/tools/statemap/cmd/statemap-repo-check@latest
```

### Via `yolo-packs/statemap`

If you manage CLI tools with `yolo`, install the `yolo-packs/statemap` pack to put `statemap` on your `PATH`.

---

## `.sm` DSL Quick Reference

A `.sm` file is line-oriented, supports `#` comments and indented multi-line `rationale:` blocks, and declares four top-level stanza kinds:

1. **`machine <name>`** - Machine identifier, optional `package <go_pkg>`, and optional `rationale:`.
2. **`state <name> [attrs...]`** - State declaration:
   - `initial` - entry state (at least one required).
   - `terminal` - end state (must have out-degree 0; outgoing transitions are rejected).
   - `wait owner=<actor> timeout=<duration> escalate=<state>` - timed wait state with an explicit owner and escalation target.
   - `human_wait owner=<actor>` - human-authority wait state with an explicit owner.
3. **`event <name>`** - Trigger declaration with optional `input { Field Type, ... }` and `output { Field Type, ... }` field lists (plus optional standalone `struct <name> { Field Type, ... }`).
4. **`subsystem <name>` / `from <state> on <event> -> <next_state>`** - Directed transition edges with optional attributes:
   - `guard <GuardName>` - predicate method on `Handlers` (required when multiple transitions share `(from, on)`).
   - `witness <expr>` or `bounded <counter> max=<N> escalate=<state>` - **required** on any self-loop (`from == next_state`).
   - `effect <EffectName>` - side-effect method on `Handlers`.
   - `actor <actor_name>` - next actor / owner.
   - `code "<symbol_anchor>"` - source code symbol reference for Markdown export.
   - `rationale:` - prose contract explanation.

### Minimal Example

```text
machine order_lifecycle
  package order
  rationale:
    Order payment and fulfillment state machine.

state created initial
state paid wait owner=payments timeout=10m escalate=cancelled
state shipped terminal
state cancelled terminal

event pay
  input  { OrderID string }
  output { Receipt string }

event ship
  input  { OrderID string }
  output { Tracking string }

subsystem checkout
  from created on pay -> paid
    guard  HasValidPayment
    effect CapturePayment
    actor  payments
    code   "CapturePayment in order.go"

  from paid on ship -> shipped
    effect DispatchOrder
    actor  warehouse
    code   "DispatchOrder in order.go"
```

### Static Verification Rules (`SM001`–`SM010`)

| Rule | Defect Class | What `statemap check` Rejects |
| :--- | :--- | :--- |
| `SM001` | Dead-end state | Non-terminal state with out-degree `0` and no `timeout` escalation. |
| `SM002` | Unowned wait | `wait` state missing `owner`, `timeout`, or `escalate`, or `human_wait` missing `owner`. |
| `SM003` | Unbounded self-loop | Self-loop (`from == to`) lacking both `witness` and `bounded`, or invalid `bounded` target. |
| `SM004` | Terminal defect | Outgoing edge from a `terminal` state, or machine with zero `terminal` states. |
| `SM005` | Integrity / reachability | Unreachable state, undeclared state/event, duplicate names, or unguarded `(from, event)` ambiguity. |
| `SM006` | No exit | A reachable state cannot reach a terminal or human wait (terminal or reclaimable in storage mode when declared). |
| `SM007` | Lock held indefinitely | A lock lacks a timed release path or a cycle keeps the lock without bounded retries. |
| `SM008` | Invalid retry bound | A retry counter, escalation target, or escalation effect is invalid. |
| `SM009` | Invalid error handling | A non-retryable error lacks a required handler or can return to a retry loop. |
| `SM010` | Prose witness (`--liveness` only) | A router cycle through a wait or lock relies on prose instead of a bound or a monotonic event input witness. |

---

## CLI Usage

```text
statemap <check|export|gen|verify> [flags] [<spec>]
```

### `statemap check`

Validate a `.sm` specification:

```bash
statemap check internal/order/order.sm
statemap check internal/order/order.sm --liveness --json
```

With `--liveness`, use `bounded` or a witness such as `witness Generation > prev` where `Generation` is an input field of the event.

Exits `0` if valid, `1` with `<file>:<line>: <rule>: <message>` diagnostics (or JSON) if invalid.

### `statemap export`

Export Markdown transition tables and a Mermaid `stateDiagram-v2` block:

```bash
# Write to stdout or --out file
statemap export --md internal/order/order.sm --out docs/order-states.md

# Optional custom Go text/template
statemap export --md internal/order/order.sm --template docs/statemap.tmpl --out docs/order-states.md

# Verify checked-in Markdown matches the spec (exits 1 on drift)
statemap export --md internal/order/order.sm --out docs/order-states.md --check
```

#### Offline HTML atlas

`statemap export --html` writes one self-contained, deterministic HTML file: a
state diagram per machine plus one composition diagram of spawn edges and slots.
Every diagram, the per-machine ones and the composition alike, has the same
offline controls: fullscreen modal, wheel zoom, drag pan, search/filter, and
reset view. Per-machine diagrams follow a state path when you click a state,
measured from an initial state. The composition follows paths from its root
machines and shows observed machines when an overlay is given. Trace selection
marks sparse observed states only; it never infers transitions. The file loads
no external resources and does not import the Tillr runtime.

```bash
# Canonical repository graph (root defaults to the git top-level)
statemap export --html --root . --out docs/atlas.html

# Optional read-only snapshot overlay, validated strictly
statemap export --html --root . --overlay snapshot.json --out docs/atlas.html

# Drift check: never rewrites --out
statemap export --html --root . --out docs/atlas.html --check

# A single spec instead of the canonical set
statemap export --html internal/order/order.sm --out order-atlas.html
```

Flags: `--html` selects the atlas; `--out` is required; `--root` and `--overlay`
are valid only with `--html`; `--check` compares without writing; a positional
`<spec>` cannot be combined with `--root`.

The canonical set is the same one `statemap verify` uses: the specs listed in
`.statemap.json`, plus discovered `.sm` files under the configured `roots` when
`discover` is true, minus the configured `exclude` prefixes. In this repository
that means discovery is on and `yolo-packs/` is excluded. `--root` defaults to
the git top-level.

An overlay must match the canonical graph digest and passes strict validation:
unknown fields, duplicate machines/states/traces, unknown identities,
non-increasing trace sequences, and files over 8 MiB are rejected. A rejected
overlay exits `1` and leaves an existing `--out` file untouched. Without an
overlay, counts render as "count unavailable".

### `statemap gen`

Generate a compile-time-checked Go `Handlers` interface, typed enums, payload structs, and `Step()` router:

```bash
# Generate Go source
statemap gen --go internal/order/order.sm --pkg order --out internal/order/order_transitions.go

# Verify checked-in Go file matches the spec (exits 1 on drift)
statemap gen --go internal/order/order.sm --pkg order --out internal/order/order_transitions.go --check
```

### `statemap verify` (and `statemap-repo-check`)

Verify all `.sm` specs and their generated outputs across any repository or directory in one command:

```bash
statemap verify [--root <dir>] [--config <file>] [--md-dir <dir>] [--go-file <name>] [--exclude <prefix>] [--liveness] [--json] [repo-root]
```

- `--root <dir>` / `[repo-root]`: project root (defaults to `git rev-parse --show-toplevel`, or `.` outside git).
- `--config <file>`: path to a JSON manifest (defaults to `.statemap.json` or `statemap.json` at `--root` if present).
- `--md-dir <dir>`: default directory for exported Markdown files when not configured per-spec.
- `--go-file <name>`: default generated Go filename alongside each `.sm` file (default `zz_generated_transitions.go`).
- `--exclude <prefix>`: path prefix or glob to skip during discovery (repeatable; `testdata/` is always skipped).
- `--liveness`: enable `SM010` for this run. Set `"liveness": true` at the top level of `.statemap.json` to require it on every verification run.
- `--json`: emit structured JSON results.

`statemap-repo-check` accepts the same flags and adds `--live-consumers`. This check is
independent of `--liveness`. To opt in, add `"live_consumers": {"commands": ["cmd/example"]}`
to a spec's manifest entry. Each command is a repository-relative Go `main` package.
The verifier follows the production call graph from those commands. It looks for calls to
this spec's generated `Step` with a resolved source and event, including calls through
wrappers that forward the arguments. Test files, generated call sites, and enum references
do not count. Terminal destinations do count; self-loops do not.

For edges implemented outside `Step`, add a `durable` entry under `live_consumers` with
`from`, `event`, `to`, optional `guard`, and fully qualified `caller` and `handoff` Go symbols.
The caller must be reachable from a configured command and directly call the handoff.
Reviewers must verify that the handoff actually implements the edge. For guarded alternatives,
use focused tests for each outcome: the static check can prove the router has a caller, not
that a guard is satisfiable or that every runtime path reaches the call.

---

## Go Package Import Usage

Every package under `github.com/mschulkind-oss/tillr/tools/statemap` can be imported directly by external Go tools:

- `github.com/mschulkind-oss/tillr/tools/statemap/spec` - `.sm` parser and AST (`ParseFile`, `Parse`, `ParseString`, `Machine`)
- `github.com/mschulkind-oss/tillr/tools/statemap/check` - static analyzer (`Check`)
- `github.com/mschulkind-oss/tillr/tools/statemap/export` - Markdown + Mermaid renderer and drift checker (`RenderMarkdown`, `CheckDrift`)
- `github.com/mschulkind-oss/tillr/tools/statemap/codegen` - Go code generator and drift checker (`GenerateGo`, `CheckDrift`)
- `github.com/mschulkind-oss/tillr/tools/statemap/verify` - repo-wide verification runner (`Run`, `Config`, `Options`, `Result`)

```go
package main

import (
	"fmt"
	"log"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/codegen"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

func main() {
	m, err := spec.ParseFile("internal/order/order.sm")
	if err != nil {
		log.Fatal(err)
	}
	res := check.Check(m)
	if !res.OK {
		for _, d := range res.Diagnostics {
			fmt.Println(d)
		}
		log.Fatal("spec check failed")
	}
	src, err := codegen.GenerateGo(m, codegen.Options{Package: "order"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("generated %d bytes of Go\n", len(src))
}
```

---

## CI / Gate Integration

### Manifest File (`.statemap.json`)

Place `.statemap.json` at your repository root to map specs to any output paths (Go or non-Go):

```json
{
  "exclude": ["vendor/", "third_party/"],
  "discover": true,
  "specs": [
    {
      "spec": "internal/order/order.sm",
      "md": "docs/order-states.md",
      "go": "internal/order/order_transitions.go",
      "pkg": "order"
    },
    {
      "spec": "specs/worker.sm",
      "md": "docs/worker-states.md",
      "skip_go": true
    }
  ]
}
```

Then run one command in CI:

```bash
statemap verify --root .
```

### Non-Go Repositories

For repositories without Go code, omit `package` from `.sm` files (or set `"skip_go": true` in `.statemap.json`) and check specs + Markdown docs:

```bash
statemap verify --root . --md-dir docs/states
```

### GitHub Actions Example

```yaml
- name: Install statemap
  run: go install github.com/mschulkind-oss/tillr/tools/statemap/cmd/statemap@latest

- name: Verify state machines and drift
  run: statemap verify --root .
```
