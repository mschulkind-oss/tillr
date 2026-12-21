# item

Default item lifecycle store machine (parity-checked against
DeclaredItemMachine(definition.GitLean()) in
tools/tillr-item/item/machine.go; runtime Go declarations remain
dynamically derived from definition.Definition per
[D3](../design/tillr-state-machines.md#D3)).

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> not_started
    state "not-started" as not_started
    [*] --> in_queue
    state "in-queue" as in_queue
    state "resolved-elsewhere" as resolved_elsewhere
    not_started --> blocked: block / witness: generation + 1
    not_started --> in_queue: enqueue / witness: generation + 1
    not_started --> landed: land / witness: generation + 1
    not_started --> resolved_elsewhere: resolve_elsewhere / witness: generation + 1
    not_started --> closed: close / witness: generation + 1
    blocked --> not_started: unstart / witness: generation + 1
    blocked --> in_queue: enqueue / witness: generation + 1
    blocked --> landed: land / witness: generation + 1
    blocked --> resolved_elsewhere: resolve_elsewhere / witness: generation + 1
    blocked --> closed: close / witness: generation + 1
    in_queue --> not_started: unstart / witness: generation + 1
    in_queue --> blocked: block / witness: generation + 1
    in_queue --> landed: land / witness: generation + 1
    in_queue --> resolved_elsewhere: resolve_elsewhere / witness: generation + 1
    in_queue --> closed: close / witness: generation + 1
    landed --> in_queue: enqueue / witness: generation + 1
    resolved_elsewhere --> in_queue: enqueue / witness: generation + 1
    closed --> not_started: unstart / witness: generation + 1
    closed --> blocked: block / witness: generation + 1
    closed --> in_queue: enqueue / witness: generation + 1
    landed --> [*]
    resolved_elsewhere --> [*]
    closed --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `not-started` | initial | — | — | — |
| `blocked` | normal | — | — | — |
| `in-queue` | initial | — | — | — |
| `landed` | terminal | — | — | — |
| `resolved-elsewhere` | terminal | — | — | — |
| `closed` | terminal | — | — | — |

## Transitions

### item_store_lifecycle

Matches the default lifecycle transitions in
the embedded git-lean definition (tools/tillr/definition/builtin/git-lean/definition.json), including receipt-guarded reopen
edges out of finished states.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `not-started` | `block(ItemID, Generation)` | — | `generation + 1` | — | `blocked` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `not-started` | `enqueue(ItemID, Generation)` | — | `generation + 1` | — | `in-queue` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `not-started` | `land(ItemID, Generation)` | — | `generation + 1` | — | `landed` | `land` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `not-started` | `resolve_elsewhere(ItemID, Generation)` | — | `generation + 1` | — | `resolved-elsewhere` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `not-started` | `close(ItemID, Generation)` | — | `generation + 1` | — | `closed` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `blocked` | `unstart(ItemID, Generation)` | — | `generation + 1` | — | `not-started` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `blocked` | `enqueue(ItemID, Generation)` | — | `generation + 1` | — | `in-queue` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `blocked` | `land(ItemID, Generation)` | — | `generation + 1` | — | `landed` | `land` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `blocked` | `resolve_elsewhere(ItemID, Generation)` | — | `generation + 1` | — | `resolved-elsewhere` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `blocked` | `close(ItemID, Generation)` | — | `generation + 1` | — | `closed` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `in-queue` | `unstart(ItemID, Generation)` | — | `generation + 1` | — | `not-started` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `in-queue` | `block(ItemID, Generation)` | — | `generation + 1` | — | `blocked` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `in-queue` | `land(ItemID, Generation)` | — | `generation + 1` | — | `landed` | `land` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `in-queue` | `resolve_elsewhere(ItemID, Generation)` | — | `generation + 1` | — | `resolved-elsewhere` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `in-queue` | `close(ItemID, Generation)` | — | `generation + 1` | — | `closed` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `landed` | `enqueue(ItemID, Generation)` | — | `generation + 1` | — | `in-queue` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `resolved-elsewhere` | `enqueue(ItemID, Generation)` | — | `generation + 1` | — | `in-queue` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `closed` | `unstart(ItemID, Generation)` | — | `generation + 1` | — | `not-started` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `closed` | `block(ItemID, Generation)` | — | `generation + 1` | — | `blocked` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
| `closed` | `enqueue(ItemID, Generation)` | — | `generation + 1` | — | `in-queue` | `item_writer` | `DeclaredItemMachine in tools/tillr-item/item/machine.go` |
