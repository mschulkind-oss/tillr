# candidate

Revision-bound candidate lifecycle in candidate_records keyed by
(item_id, base_sha, tree_sha, kind).

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> captured
    state "awaiting-evidence" as awaiting_evidence
    captured --> checking: check
    captured --> superseded: supersede
    checking --> awaiting_evidence: await_evidence / witness: generation + 1
    checking --> eligible: qualify [guardCandidateEligible]
    checking --> rejected: reject
    checking --> superseded: supersede
    awaiting_evidence --> checking: check / witness: generation + 1
    awaiting_evidence --> eligible: qualify [guardCandidateEligible]
    awaiting_evidence --> rejected: reject
    awaiting_evidence --> superseded: supersede
    eligible --> publishing: publish / witness: generation + 1
    eligible --> rejected: reject
    eligible --> superseded: supersede
    publishing --> published: record_published
    publishing --> eligible: rollback_eligible / witness: generation + 1
    publishing --> rejected: reject
    publishing --> superseded: supersede
    rejected --> [*]
    published --> [*]
    superseded --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `captured` | initial | — | — | — |
| `checking` | normal | — | — | — |
| `awaiting-evidence` | normal | — | — | — |
| `eligible` | normal | — | — | — |
| `rejected` | terminal | — | — | — |
| `publishing` | normal | — | — | — |
| `published` | terminal | — | — | — |
| `superseded` | terminal | — | — | — |

## Transitions

### candidate_store_lifecycle

Candidates progress from captured through checking and optional
awaiting-evidence to eligible (guarded in land by guardCandidateEligible),
then through publishing to published.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `captured` | `check(CandidateID)` | — | — | — | `checking` | `drain` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `captured` | `supersede(CandidateID)` | — | — | — | `superseded` | `drain` | `CaptureCandidateTx in tools/tillr-land/land/candidate_machine.go` |
| `checking` | `await_evidence(CandidateID)` | — | `generation + 1` | — | `awaiting-evidence` | `drain` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `checking` | `qualify(CandidateID, GateVerdictID, VerifyVerdictID)` | `guardCandidateEligible` | — | — | `eligible` | `drain` | `guardCandidateEligible in tools/tillr-land/land/candidate_machine.go` |
| `checking` | `reject(CandidateID, Reason)` | — | — | — | `rejected` | `drain` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `checking` | `supersede(CandidateID)` | — | — | — | `superseded` | `drain` | `CaptureCandidateTx in tools/tillr-land/land/candidate_machine.go` |
| `awaiting-evidence` | `check(CandidateID)` | — | `generation + 1` | — | `checking` | `drain` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `awaiting-evidence` | `qualify(CandidateID, GateVerdictID, VerifyVerdictID)` | `guardCandidateEligible` | — | — | `eligible` | `drain` | `guardCandidateEligible in tools/tillr-land/land/candidate_machine.go` |
| `awaiting-evidence` | `reject(CandidateID, Reason)` | — | — | — | `rejected` | `drain` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `awaiting-evidence` | `supersede(CandidateID)` | — | — | — | `superseded` | `drain` | `CaptureCandidateTx in tools/tillr-land/land/candidate_machine.go` |
| `eligible` | `publish(CandidateID)` | — | `generation + 1` | — | `publishing` | `land` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `eligible` | `reject(CandidateID, Reason)` | — | — | — | `rejected` | `land` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `eligible` | `supersede(CandidateID)` | — | — | — | `superseded` | `drain` | `CaptureCandidateTx in tools/tillr-land/land/candidate_machine.go` |
| `publishing` | `record_published(CandidateID)` | — | — | — | `published` | `land` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `publishing` | `rollback_eligible(CandidateID, Reason)` | — | `generation + 1` | — | `eligible` | `land` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `publishing` | `reject(CandidateID, Reason)` | — | — | — | `rejected` | `land` | `DeclaredCandidateMachine in tools/tillr-land/land/candidate_machine.go` |
| `publishing` | `supersede(CandidateID)` | — | — | — | `superseded` | `drain` | `CaptureCandidateTx in tools/tillr-land/land/candidate_machine.go` |
