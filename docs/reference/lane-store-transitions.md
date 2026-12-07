# lane

Persistent worktree-lease ownership and retention lifecycle on the lanes
table (DeclaredLaneMachine in tools/tillr-run/run/zz_generated_lane_machine.go).
Zero terminal states; the lanes_sm_delete trigger in
tools/tillr-run/run/lane-store.sql restricts deletion to rows in the
reclaimable free state.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> free
    [*] --> leased
    state "retaining-candidate" as retaining_candidate
    free --> leased: lease / witness: lease_epoch + 1
    free --> reclaiming: reclaim / witness: lease_epoch + 1
    reclaiming --> free: release / witness: lease_epoch + 1
    leased --> free: release / witness: lease_epoch + 1
    leased --> retaining_candidate: retain_candidate / witness: lease_epoch + 1
    leased --> examining: examine / witness: lease_epoch + 1
    leased --> preserved: preserve / witness: lease_epoch + 1
    retaining_candidate --> free: release / witness: lease_epoch + 1
    retaining_candidate --> examining: examine / witness: lease_epoch + 1
    retaining_candidate --> preserved: preserve / witness: lease_epoch + 1
    retaining_candidate --> leased: lease / witness: lease_epoch + 1
    examining --> free: release / witness: lease_epoch + 1
    examining --> retaining_candidate: retain_candidate / witness: lease_epoch + 1
    examining --> preserved: preserve / witness: lease_epoch + 1
    examining --> leased: lease / witness: lease_epoch + 1
    preserved --> free: release / witness: lease_epoch + 1
    preserved --> examining: examine / witness: lease_epoch + 1
    preserved --> leased: lease / witness: lease_epoch + 1
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `free` | initial | — | — | — |
| `leased` | initial | — | — | — |
| `retaining-candidate` | normal | — | — | — |
| `examining` | normal | — | — | — |
| `preserved` | normal | — | — | — |
| `reclaiming` | normal | — | — | — |

## Transitions

### lane_store_lifecycle

Every state change increments lease_epoch via compare-and-swap so stale
worker exits or reclamation sweeps cannot clobber a newer lease.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `free` | `lease(LaneID, RunID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `leased` | `run_lease` | `LeaseLane in tools/tillr-run/run/machines.go` |
| `free` | `reclaim(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `reclaiming` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `reclaiming` | `release(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `free` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `leased` | `release(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `free` | `run_lease` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `leased` | `retain_candidate(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `retaining-candidate` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `leased` | `examine(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `examining` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `leased` | `preserve(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `preserved` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `retaining-candidate` | `release(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `free` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `retaining-candidate` | `examine(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `examining` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `retaining-candidate` | `preserve(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `preserved` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `retaining-candidate` | `lease(LaneID, RunID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `leased` | `run_lease` | `LeaseLane in tools/tillr-run/run/machines.go` |
| `examining` | `release(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `free` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `examining` | `retain_candidate(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `retaining-candidate` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `examining` | `preserve(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `preserved` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `examining` | `lease(LaneID, RunID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `leased` | `run_lease` | `LeaseLane in tools/tillr-run/run/machines.go` |
| `preserved` | `release(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `free` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `preserved` | `examine(LaneID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `examining` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `preserved` | `lease(LaneID, RunID, LeaseEpoch)` | — | `lease_epoch + 1` | — | `leased` | `run_lease` | `LeaseLane in tools/tillr-run/run/machines.go` |
