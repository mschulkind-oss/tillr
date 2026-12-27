# backend_closure

Persistent backend quota closure lifecycle in backend_windows keyed by
(backend, window_gen). Zero terminal states.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> open
    [*] --> closed
    open --> closed: close_window / witness: window_gen + 1
    closed --> closed: refresh_window / witness: window_gen + 1
    closed --> open: reopen_window / witness: window_gen + 1
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `open` | initial | — | — | — |
| `closed` | initial | — | — | — |

## Transitions

### backend_closure_store_lifecycle

Closing, refreshing, or reopening a backend window checks window_gen via
compare-and-swap so an expired timer or stale probe cannot reopen a newer
closure window.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `open` | `close_window(Backend, WindowGen, ResetAt)` | — | `window_gen + 1` | — | `closed` | `drain` | `closeBackendWindowTx in tools/tillr-drain/internal/policy/quota_window.go` |
| `closed` | `refresh_window(Backend, WindowGen, ResetAt)` | — | `window_gen + 1` | — | `closed` | `drain` | `closeBackendWindowTx in tools/tillr-drain/internal/policy/quota_window.go` |
| `closed` | `reopen_window(Backend, WindowGen)` | — | `window_gen + 1` | — | `open` | `drain` | `ReopenBackendWindowWithGen in tools/tillr-drain/internal/policy/quota_window.go` |

**Transition rationale:**
- `closed` on `refresh_window` -> `closed`: A refusal with an equal or later reset time replaces the closed window.
