# alert_triage

Watch alert-episode triage routing outside the ordinary item-lane pool.
Terminal monotonicity forbids hijacking an already-settled or
already-escalated alert episode to triage-failed on runner teardown
errors, non-zero exit codes, or timeouts (2026-12-05 Bug 4).

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> eligible
    state "claimed (wait: owner=seat:triage, timeout=15m)" as claimed
    note right of claimed
        locks=triage_claim
    end note
    note right of escalated
        held
    end note
    eligible --> claimed: claim [HasRunnableTriageSeat]
    claimed --> escalated: finish [EpisodeSettledRepeatFlood]
    claimed --> settled: finish [EpisodeAlreadySettled]
    claimed --> escalated: finish [EpisodeAlreadyEscalated]
    claimed --> escalated: finish [RunFailedOrUnrecorded]
    claimed --> escalated: timeout (15m)
    settled --> [*]
    escalated --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `eligible` | initial | — | — | Alert episode is eligible for triage dispatch by tillr-drain. |
| `claimed` | wait, locks=triage_claim | seat:triage | `15m` -> `escalated` | Triage run has been claimed and launched on seat:triage; stale claims escalate via recoverStaleTriageClaims. |
| `settled` | terminal | — | — | Alert episode was settled cleanly by the triage agent; no outgoing transitions are permitted. |
| `escalated` | terminal, held | — | — | Alert episode was escalated to operator-session (whale); no outgoing transitions are permitted. |

## Transitions

### triage_lifecycle

Once an alert reaches settled, terminal monotonicity forbids hijacking it
into escalated on teardown errors (2026-12-05 Bug 4). Guard evaluation order
checks settled and escalated terminal records before RunFailedOrUnrecorded.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `eligible` | `claim(AlertID, RunID)` | `HasRunnableTriageSeat` | — | `ClaimAndStageTriage` -> `{Slot}` | `claimed` | `seat:triage` | `(*Loop).dispatchAlertTriage in tools/tillr-drain/drain/alert_triage.go` |
| `claimed` | `finish(AlertID, RunID, Found, ActiveTriageRunID, TriageState, TriageOutcome, TriageOutcomeKind, TriageFinding, TrackingItemID, ReopenCountForItem, ItemOpen, Silenced, HasRunErr, NonZeroExit, TimedOut)` | `EpisodeSettledRepeatFlood` | — | `EscalateRepeatFlood` -> `{DefectItemID, Action}` | `escalated` | `whale` | `(*Loop).finishAlertTriage in tools/tillr-drain/drain/alert_triage.go` |
| `claimed` | `finish(AlertID, RunID, Found, ActiveTriageRunID, TriageState, TriageOutcome, TriageOutcomeKind, TriageFinding, TrackingItemID, ReopenCountForItem, ItemOpen, Silenced, HasRunErr, NonZeroExit, TimedOut)` | `EpisodeAlreadySettled` | — | — | `settled` | `drain` | `(*Loop).finishAlertTriage in tools/tillr-drain/drain/alert_triage.go` |
| `claimed` | `finish(AlertID, RunID, Found, ActiveTriageRunID, TriageState, TriageOutcome, TriageOutcomeKind, TriageFinding, TrackingItemID, ReopenCountForItem, ItemOpen, Silenced, HasRunErr, NonZeroExit, TimedOut)` | `EpisodeAlreadyEscalated` | — | — | `escalated` | `whale` | `(*Loop).finishAlertTriage in tools/tillr-drain/drain/alert_triage.go` |
| `claimed` | `finish(AlertID, RunID, Found, ActiveTriageRunID, TriageState, TriageOutcome, TriageOutcomeKind, TriageFinding, TrackingItemID, ReopenCountForItem, ItemOpen, Silenced, HasRunErr, NonZeroExit, TimedOut)` | `RunFailedOrUnrecorded` | — | `RecordTriageFailureAndDefect` -> `{DefectItemID, Action}` | `escalated` | `whale` | `(*Loop).finishAlertTriage in tools/tillr-drain/drain/alert_triage.go` |

**Transition rationale:**
- `claimed` on `finish` -> `escalated`: Repeat-flood backstop escalates a settled linked alert when reopen_count_for_item >= 3 while the tracking item is open and unsilenced.
- `claimed` on `finish` -> `settled`: An episode already settled in SQLite with no active claim stays settled even if the runner exited non-zero, timed out, or returned a teardown error.
- `claimed` on `finish` -> `escalated`: An episode already escalated by the triage agent stays escalated without being overwritten as triage-failed on teardown error or timeout.
- `claimed` on `finish` -> `escalated`: Only a failed or unrecorded run that did not already reach settled or escalated is escalated as triage-failed.
