# lane_lease

Lane worktree lease, candidate retention, examination, and post-gate
read-only group handoff lifecycle in tillr-drain.
Governs legal transitions between single-writer leases, retained candidate
checkouts, no-expiry examination leases, shared read-only reader groups,
preserved checkouts, and idle lane reclamation so drain/ and statepartition/
share one verified vocabulary.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> free
    state "leased (wait: owner=drain, timeout=30m)" as leased
    note right of leased
        locks=lane_lock
    end note
    state "retaining-candidate" as retaining_candidate
    state "read-only-group" as read_only_group
    free --> leased: lease [CanAcquireLease] / witness: LeaseEpoch > prev
    retaining_candidate --> leased: lease [CanAcquireLease] / witness: LeaseEpoch > prev
    examining --> leased: lease [CanAcquireLease] / witness: LeaseEpoch > prev
    preserved --> leased: lease [CanAcquireLease] / witness: LeaseEpoch > prev
    leased --> retaining_candidate: retain_candidate [HasPendingCandidate] / witness: LeaseEpoch > prev
    examining --> retaining_candidate: retain_candidate [HasPendingCandidate] / witness: LeaseEpoch > prev
    leased --> preserved: preserve [ShouldPreserveLane] / witness: LeaseEpoch > prev
    retaining_candidate --> preserved: preserve [ShouldPreserveLane] / witness: LeaseEpoch > prev
    examining --> preserved: preserve [ShouldPreserveLane] / witness: LeaseEpoch > prev
    leased --> free: release [LeaseMatchesHolder] / witness: LeaseEpoch > prev
    retaining_candidate --> free: release [LeaseMatchesHolder] / witness: LeaseEpoch > prev
    examining --> free: release [LeaseMatchesHolder] / witness: LeaseEpoch > prev
    read_only_group --> free: release [LeaseMatchesHolder] / witness: LeaseEpoch > prev
    preserved --> free: release [LeaseMatchesHolder] / witness: LeaseEpoch > prev
    free --> examining: claim_examination [CanClaimExamination] / witness: LeaseEpoch > prev
    leased --> examining: claim_examination [CanClaimExamination] / witness: LeaseEpoch > prev
    retaining_candidate --> examining: claim_examination [CanClaimExamination] / witness: LeaseEpoch > prev
    preserved --> examining: claim_examination [CanClaimExamination] / witness: LeaseEpoch > prev
    leased --> read_only_group: handoff_read_only_group [LeaseHeldByCandidateRun] / witness: LeaseEpoch > prev
    examining --> read_only_group: handoff_read_only_group [LeaseHeldByCandidateRun] / witness: LeaseEpoch > prev
    read_only_group --> examining: restore_examination [LeaseHeldByReadOnlyGroup] / witness: LeaseEpoch > prev
    free --> examining: restore_examination [LaneFreedAfterReadOnlyGroup] / witness: LeaseEpoch > prev
    free --> reclaiming: begin_reclaim [LaneEligibleForReclaim] / witness: LeaseEpoch > prev
    reclaiming --> reclaimed: complete_reclaim [ReclaimDeletionReady]
    reclaiming --> free: abort_reclaim [ReclaimAborted] / witness: LeaseEpoch > prev
    leased --> free: timeout (30m)
    reclaimed --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `free` | initial | - | - | Lane checkout is idle, unleased, and available for a new worker lease, examination claim, or idle reclamation. |
| `leased` | wait, locks=lane_lock | drain | `30m` -> `free` | Lane checkout is held by an active writer run under a live lease. |
| `retaining-candidate` | normal | - | - | Lane checkout retains a finished run's unlanded candidate awaiting gate, verify, or landing (no-expiry retention lease). |
| `examining` | normal | - | - | Lane checkout is held under a no-expiry examination lease while tillr-drain examines a finished run, releases a held candidate, or coordinates post-gate review. |
| `read-only-group` | normal | - | - | Lane checkout is handed off to a read-only group ID so concurrent read-only post-gate readers for the same item share the lane without cross-item lease collision. |
| `preserved` | normal | - | - | Lane checkout is preserved for inspection or failure recovery and excluded from ordinary worker dispatch until released or re-examined. |
| `reclaiming` | normal | - | - | Idle ended-item lane row is mid-reclamation prior to deletion from the lanes table. |
| `reclaimed` | terminal | - | - | Ended-item lane row has been deleted from the lanes table; no outgoing transitions are permitted. |

## Transitions

### lease_acquisition_and_retention

Acquires live worker leases, retains unlanded candidates, preserves
checkouts for inspection, and releases lanes back to free. Every cyclic
edge advances lanes.lease_epoch monotonically.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `free` | `lease(LaneID, RunID, HasExpiry, LeaseEpoch)` | `CanAcquireLease` | `LeaseEpoch > prev` | `AcquireWorkerLease` -> `{LeaseEpoch}` | `leased` | `drain` | `LeaseLane in tools/tillr-run/run/machines.go` |
| `retaining-candidate` | `lease(LaneID, RunID, HasExpiry, LeaseEpoch)` | `CanAcquireLease` | `LeaseEpoch > prev` | `AcquireWorkerLease` -> `{LeaseEpoch}` | `leased` | `drain` | `LeaseLane in tools/tillr-run/run/machines.go` |
| `examining` | `lease(LaneID, RunID, HasExpiry, LeaseEpoch)` | `CanAcquireLease` | `LeaseEpoch > prev` | `AcquireWorkerLease` -> `{LeaseEpoch}` | `leased` | `drain` | `LeaseLane in tools/tillr-run/run/machines.go` |
| `preserved` | `lease(LaneID, RunID, HasExpiry, LeaseEpoch)` | `CanAcquireLease` | `LeaseEpoch > prev` | `AcquireWorkerLease` -> `{LeaseEpoch}` | `leased` | `drain` | `LeaseLane in tools/tillr-run/run/machines.go` |
| `leased` | `retain_candidate(LaneID, RunID, LeaseEpoch)` | `HasPendingCandidate` | `LeaseEpoch > prev` | `RetainCandidateLease` -> `{LeaseEpoch}` | `retaining-candidate` | `drain` | `ensureLaneRetainingCandidate in tools/tillr-drain/internal/candland/candland.go` |
| `examining` | `retain_candidate(LaneID, RunID, LeaseEpoch)` | `HasPendingCandidate` | `LeaseEpoch > prev` | `RetainCandidateLease` -> `{LeaseEpoch}` | `retaining-candidate` | `drain` | `ensureLaneRetainingCandidate in tools/tillr-drain/internal/candland/candland.go` |
| `leased` | `preserve(LaneID, RunID, Reason, LeaseEpoch)` | `ShouldPreserveLane` | `LeaseEpoch > prev` | `PreserveLaneCheckout` -> `{LeaseEpoch}` | `preserved` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `retaining-candidate` | `preserve(LaneID, RunID, Reason, LeaseEpoch)` | `ShouldPreserveLane` | `LeaseEpoch > prev` | `PreserveLaneCheckout` -> `{LeaseEpoch}` | `preserved` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `examining` | `preserve(LaneID, RunID, Reason, LeaseEpoch)` | `ShouldPreserveLane` | `LeaseEpoch > prev` | `PreserveLaneCheckout` -> `{LeaseEpoch}` | `preserved` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `leased` | `release(LaneID, RunID, GroupID, LeaseEpoch)` | `LeaseMatchesHolder` | `LeaseEpoch > prev` | `ReleaseLaneToFree` -> `{Released, LeaseEpoch}` | `free` | `drain` | `ReleaseLaneByRun in tools/tillr-run/run/machines.go` |
| `retaining-candidate` | `release(LaneID, RunID, GroupID, LeaseEpoch)` | `LeaseMatchesHolder` | `LeaseEpoch > prev` | `ReleaseLaneToFree` -> `{Released, LeaseEpoch}` | `free` | `drain` | `ReleaseLaneByRun in tools/tillr-run/run/machines.go` |
| `examining` | `release(LaneID, RunID, GroupID, LeaseEpoch)` | `LeaseMatchesHolder` | `LeaseEpoch > prev` | `ReleaseLaneToFree` -> `{Released, LeaseEpoch}` | `free` | `drain` | `clearCandidateRelease in tools/tillr-drain/drain/held_lane.go` |
| `read-only-group` | `release(LaneID, RunID, GroupID, LeaseEpoch)` | `LeaseMatchesHolder` | `LeaseEpoch > prev` | `ReleaseLaneToFree` -> `{Released, LeaseEpoch}` | `free` | `drain` | `ReleaseLaneAnyRun in tools/tillr-run/run/machines.go` |
| `preserved` | `release(LaneID, RunID, GroupID, LeaseEpoch)` | `LeaseMatchesHolder` | `LeaseEpoch > prev` | `ReleaseLaneToFree` -> `{Released, LeaseEpoch}` | `free` | `drain` | `ReleaseLaneByRun in tools/tillr-run/run/machines.go` |

### examination_and_post_gate_review

Claims no-expiry examination leases, hands off the candidate lane lease to
a shared read-only group while concurrent post-gate readers run, and
restores the examination lease to the candidate run after readers finish
(whether the lane is still held by the group or freed when the last reader
settled).

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `free` | `claim_examination(LaneID, RunID, OwnerID, LeaseEpoch)` | `CanClaimExamination` | `LeaseEpoch > prev` | `AcquireExaminationLease` -> `{LeaseEpoch}` | `examining` | `drain` | `(*Loop).claimCandidateRelease in tools/tillr-drain/drain/held_lane.go` |
| `leased` | `claim_examination(LaneID, RunID, OwnerID, LeaseEpoch)` | `CanClaimExamination` | `LeaseEpoch > prev` | `AcquireExaminationLease` -> `{LeaseEpoch}` | `examining` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `retaining-candidate` | `claim_examination(LaneID, RunID, OwnerID, LeaseEpoch)` | `CanClaimExamination` | `LeaseEpoch > prev` | `AcquireExaminationLease` -> `{LeaseEpoch}` | `examining` | `drain` | `(*Loop).claimCandidateRelease in tools/tillr-drain/drain/held_lane.go` |
| `preserved` | `claim_examination(LaneID, RunID, OwnerID, LeaseEpoch)` | `CanClaimExamination` | `LeaseEpoch > prev` | `AcquireExaminationLease` -> `{LeaseEpoch}` | `examining` | `drain` | `TransitionLane in tools/tillr-run/run/machines.go` |
| `leased` | `handoff_read_only_group(LaneID, CandidateRunID, GroupID, LeaseEpoch)` | `LeaseHeldByCandidateRun` | `LeaseEpoch > prev` | `TransferLeaseToReadOnlyGroup` -> `{Transferred, LeaseEpoch}` | `read-only-group` | `drain` | `(*Loop).handoffPostGateLaneLease in tools/tillr-drain/drain/judge_landing.go` |
| `examining` | `handoff_read_only_group(LaneID, CandidateRunID, GroupID, LeaseEpoch)` | `LeaseHeldByCandidateRun` | `LeaseEpoch > prev` | `TransferLeaseToReadOnlyGroup` -> `{Transferred, LeaseEpoch}` | `read-only-group` | `drain` | `(*Loop).handoffPostGateLaneLease in tools/tillr-drain/drain/judge_landing.go` |
| `read-only-group` | `restore_examination(LaneID, CandidateRunID, GroupID, LeaseEpoch)` | `LeaseHeldByReadOnlyGroup` | `LeaseEpoch > prev` | `RestoreCandidateExaminationLease` -> `{Restored, LeaseEpoch}` | `examining` | `drain` | `(*Loop).restorePostGateLaneLease in tools/tillr-drain/drain/judge_landing.go` |
| `free` | `restore_examination(LaneID, CandidateRunID, GroupID, LeaseEpoch)` | `LaneFreedAfterReadOnlyGroup` | `LeaseEpoch > prev` | `RestoreCandidateExaminationLease` -> `{Restored, LeaseEpoch}` | `examining` | `drain` | `(*Loop).restorePostGateLaneLease in tools/tillr-drain/drain/judge_landing.go` |

### idle_lane_reclamation

Reclaims idle ended-item lane rows through free -> reclaiming -> reclaimed
(deleting the row) or aborts back to free if reclamation cannot complete.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `free` | `begin_reclaim(LaneID, LeaseEpoch)` | `LaneEligibleForReclaim` | `LeaseEpoch > prev` | `MarkLaneReclaiming` -> `{LeaseEpoch}` | `reclaiming` | `drain` | `ReclaimIdleLane in tools/tillr-run/run/machines.go` |
| `reclaiming` | `complete_reclaim(LaneID)` | `ReclaimDeletionReady` | - | `DeleteReclaimedLane` -> `{Deleted}` | `reclaimed` | `drain` | `ReclaimIdleLane in tools/tillr-run/run/machines.go` |
| `reclaiming` | `abort_reclaim(LaneID, LeaseEpoch)` | `ReclaimAborted` | `LeaseEpoch > prev` | `RestoreReclaimingLaneToFree` -> `{LeaseEpoch}` | `free` | `drain` | `ReclaimIdleLane in tools/tillr-run/run/machines.go` |
