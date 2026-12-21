# trunk_proof

Persistent trunk proof lifecycle in trunk_proofs keyed by
(trunk_sha, proof_epoch), including re-verification edges from terminal
states.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> unproved
    unproved --> proving: start_proof
    unproved --> proved: pass_proof / witness: proof_epoch + 1
    unproved --> failed: fail_proof / witness: proof_epoch + 1
    proving --> proved: pass_proof / witness: proof_epoch + 1
    proving --> failed: fail_proof / witness: proof_epoch + 1
    failed --> proving: start_proof / witness: proof_epoch + 1
    failed --> proved: pass_proof / witness: proof_epoch + 1
    proved --> proving: start_proof / witness: proof_epoch + 1
    proved --> failed: fail_proof / witness: proof_epoch + 1
    proved --> [*]
    failed --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `unproved` | initial | — | — | — |
| `proving` | normal | — | — | — |
| `proved` | terminal | — | — | — |
| `failed` | terminal | — | — | — |

## Transitions

### trunk_proof_store_lifecycle

Every state change increments proof_epoch via compare-and-swap. Proved
and failed tips can be re-evaluated by starting a new proof epoch.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `unproved` | `start_proof(TrunkSHA, ProofEpoch)` | — | — | — | `proving` | `drain` | `RecordState in tools/tillr-drain/internal/trunkproof/trunkproof.go` |
| `unproved` | `pass_proof(TrunkSHA, ProofEpoch)` | — | `proof_epoch + 1` | — | `proved` | `drain` | `RecordState in tools/tillr-drain/internal/trunkproof/trunkproof.go` |
| `unproved` | `fail_proof(TrunkSHA, ProofEpoch)` | — | `proof_epoch + 1` | — | `failed` | `drain` | `RecordState in tools/tillr-drain/internal/trunkproof/trunkproof.go` |
| `proving` | `pass_proof(TrunkSHA, ProofEpoch)` | — | `proof_epoch + 1` | — | `proved` | `drain` | `RecordState in tools/tillr-drain/internal/trunkproof/trunkproof.go` |
| `proving` | `fail_proof(TrunkSHA, ProofEpoch)` | — | `proof_epoch + 1` | — | `failed` | `drain` | `RecordState in tools/tillr-drain/internal/trunkproof/trunkproof.go` |
| `failed` | `start_proof(TrunkSHA, ProofEpoch)` | — | `proof_epoch + 1` | — | `proving` | `drain` | `RecordState in tools/tillr-drain/internal/trunkproof/trunkproof.go` |
| `failed` | `pass_proof(TrunkSHA, ProofEpoch)` | — | `proof_epoch + 1` | — | `proved` | `drain` | `RecordState in tools/tillr-drain/internal/trunkproof/trunkproof.go` |
| `proved` | `start_proof(TrunkSHA, ProofEpoch)` | — | `proof_epoch + 1` | — | `proving` | `drain` | `RecordState in tools/tillr-drain/internal/trunkproof/trunkproof.go` |
| `proved` | `fail_proof(TrunkSHA, ProofEpoch)` | — | `proof_epoch + 1` | — | `failed` | `drain` | `RecordState in tools/tillr-drain/internal/trunkproof/trunkproof.go` |
