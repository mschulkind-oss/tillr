---
name: statemap
description: Author `.sm` state-machine specifications, verify structural invariants with `statemap check`, export Markdown and Mermaid diagrams with `statemap export --md`, generate typed Go routers with `statemap gen --go`, and wire drift checks into any repository's CI.
---

# Using `statemap`

`statemap` is a standalone CLI for writing verified state-machine specifications (`.sm`), keeping Markdown state diagrams in sync with them, and generating compile-time-checked Go transition routers.

```text
<spec>.sm  ──▶  statemap check           (static structural verification: SM001–SM005)
           ├──▶ statemap export --md     (Markdown + Mermaid stateDiagram-v2 + --check drift guard)
           └──▶ statemap gen --go        (typed Go Handlers interface & Step router + --check drift guard)
```

## 1. Authoring a `.sm` specification

A `.sm` file is indentation-structured plain text (`#` starts a comment). Every file starts with a `machine` declaration followed by `state`, `event`, optional `struct`, and `from` (optionally grouped under `subsystem`) blocks.

### Top-level declarations

- **`machine <name>`**: Required once at the top. Optional indented attributes:
  - `package <go_pkg>` — default Go package name for `statemap gen --go`
  - `rationale:` — prose description (inline or indented multi-line block)
- **`state <name> [initial | terminal | wait | human_wait]`**: Declares a node in the transition graph.
  - `initial` — entry state (at least one required)
  - `terminal` — end state with no outgoing transitions (at least one required; cannot be `wait` or `human_wait`)
  - `wait` — timed wait state; requires `owner <name>`, `timeout <Go duration>` (e.g. `5m`, `30s`), and `escalate <target_state>` (different from itself)
  - `human_wait` — human-in-the-loop wait state; requires `owner <name>`
  - Attributes can appear inline (`owner=worker timeout=5m escalate=failed`) or indented on subsequent lines, along with `rationale:`.
- **`event <name>`**: Declares a trigger. Optional indented attributes:
  - `input { Field1 Type1, Field2 Type2 }` — Go struct fields passed to the handler
  - `output { Field1 Type1 }` — Go struct fields returned by the handler
  - `rationale:` — prose description
- **`struct <Name> { Field Type, ... }`** (or `type <Name> ...`): Optional shared Go struct emitted into generated Go code.
- **`subsystem <name>`**: Optional grouping for transitions with a shared `rationale:`.
- **`from <state> on <event> -> <next_state>`**: Declares a directed edge. Optional indented attributes:
  - `guard <Identifier>` — predicate method name on the generated `Handlers` interface; required when two transitions share `(from, event)`
  - `witness <text>` — progress witness justifying a cycle (e.g. `"attempt_incremented"`)
  - `bounded <counter> max=<N> escalate=<state>` — bounded retry counter and exhaustion target state
  - `effect <Identifier>` — side-effect method name on `Handlers`
  - `actor <name>` — actor responsible for triggering the transition
  - `code "<symbol or path>"` — implementation anchor for documentation
  - `rationale:` — prose description

### Complete example (`job.sm`)

```text
machine job
  package job
  rationale:
    Lifecycle of a background job with bounded retries and timeout escalation.

state queued initial
  rationale: Job is waiting to be claimed by a worker.

state running wait
  owner worker
  timeout 10m
  escalate timed_out
  rationale: Worker is executing the job.

state timed_out
  rationale: Execution exceeded its lease timeout and awaits retry or failure.

state done terminal
  rationale: Job finished successfully.

state failed terminal
  rationale: Job exhausted retries or hit a non-retryable error.

event start
  input  { JobID string, WorkerID string }
  output { StartedAt int64 }

event succeed
  input  { JobID string }

event retry
  input  { JobID string, Attempt int }
  output { NextAttempt int }

event fail
  input  { JobID string, Reason string }

subsystem execution
  rationale: Normal job progression, bounded retries, and terminal outcomes.

  from queued on start -> running
    effect ClaimJob
    actor  worker

  from running on succeed -> done
    effect CompleteJob
    actor  worker

  from running on retry -> running
    bounded Attempt max=3 escalate=failed
    effect  ScheduleRetry
    actor   worker

  from timed_out on retry -> running
    bounded Attempt max=3 escalate=failed
    effect  RequeueJob
    actor   supervisor

  from timed_out on fail -> failed
    effect FailJob
    actor  supervisor

  from running on fail -> failed
    effect FailJob
    actor  worker
```

## 2. Static verification (`statemap check`)

Run `statemap check <spec>` to verify structural invariants before generating code or docs:

```sh
statemap check path/to/job.sm
statemap check path/to/job.sm --json
```

`statemap check` exits `0` when valid and `1` when any rule (`SM001`–`SM005`) fails:

| Rule | What it catches | How to fix |
| :--- | :--- | :--- |
| `SM001` | Dead-end non-terminal state or unreachable state | Add an outgoing transition or mark `terminal`; connect unreachable states from an `initial` state |
| `SM002` | `wait` / `human_wait` missing `owner`, or `wait` missing valid `timeout` / `escalate` | Declare `owner`, a positive Go duration `timeout`, and a valid `escalate` target |
| `SM003` | Unbounded self-loop or multi-hop cycle | Add `witness "<reason>"` or `bounded <counter> max=<N> escalate=<state>` on the cycle edge |
| `SM004` | Missing `terminal` state, outgoing edge from `terminal`, or `terminal` combined with `wait` | Declare at least one `terminal` state with zero outgoing edges |
| `SM005` | Duplicate names, undeclared states/events, shared guard/effect across events, or ambiguous `(from, event)` | Define all referenced states/events, give distinct guards to branching `(from, event)` pairs, and keep guard/effect names unique per event |

## 3. Exporting Markdown documentation (`statemap export --md`)

Render a Markdown specification containing a Mermaid `stateDiagram-v2` graph, state table, event schemas, and transition table:

```sh
# Write or update the Markdown document
statemap export --md path/to/job.sm --out docs/job-transitions.md

# Verify the committed Markdown matches the spec (exits 1 on drift)
statemap export --md path/to/job.sm --out docs/job-transitions.md --check
```

Pass `--template <file>` to supply a custom Go `text/template` if your repository uses a custom document layout. Omit `--out` to write Markdown to standard output.

## 4. Generating Go routers (`statemap gen --go`)

Generate a Go file containing typed `State` constants, `Event` constants, input/output structs, a `Handlers` interface, and a `Step` router:

```sh
# Write or update the generated Go file
statemap gen --go path/to/job.sm --pkg job --out internal/job/zz_generated_transitions.go

# Verify the committed Go file matches the spec (exits 1 on drift)
statemap gen --go path/to/job.sm --pkg job --out internal/job/zz_generated_transitions.go --check
```

Because `Handlers` and `Step` are generated directly from the `.sm` spec, adding or renaming a state, event, guard, or effect in `.sm` causes a Go compile error anywhere the implementation has not been updated.

## 5. Wiring drift checks into CI

Add a check script or Makefile/CI step that runs `statemap check`, `statemap export --md --check`, and `statemap gen --go --check` for every `.sm` spec in your repository:

```sh
#!/bin/sh
set -eu

for spec in $(git ls-files '*.sm'); do
  dir=$(dirname "$spec")
  stem=$(basename "$spec" .sm)
  statemap check "$spec"
  statemap export --md "$spec" --out "docs/${stem}-transitions.md" --check
  if [ -f "$dir/zz_generated_transitions.go" ]; then
    pkg=$(awk '/^[[:space:]]*package[[:space:]]+/ { print $2; exit }' "$spec")
    statemap gen --go "$spec" --pkg "$pkg" --out "$dir/zz_generated_transitions.go" --check
  fi
done
```

For GitHub Actions, install the `statemap` source (or run from a checkout with Go installed) and invoke the check script on every pull request:

```yaml
- name: Verify state-machine specs and drift
  run: ./scripts/check-statemaps.sh
```
