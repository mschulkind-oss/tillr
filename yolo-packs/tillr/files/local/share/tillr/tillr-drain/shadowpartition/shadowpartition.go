// Package shadowpartition lets programs outside tillr-drain shadow-evaluate the shared
// snapshot partition. The implementation lives in tillr/statepartition; this package
// forwards the types, constants, and calls a reader needs, and writes nothing.
package shadowpartition

import "github.com/mschulkind-oss/tillr/statepartition"

// Diagnostic is the structured mismatch record of one shadow evaluation.
type Diagnostic = statepartition.Diagnostic

// Partition is the placements for every item in a snapshot, with the faults behind any
// invalid-tuple placement.
type Partition = statepartition.Partition

// Placement is one item's bucket, the structured reason, and the rows that show it.
type Placement = statepartition.Placement

// Fault is one impossible cross-table tuple flagged by the reconciler.
type Fault = statepartition.Fault

// BlastRadius is the OQ-TSM3 Option B fault isolation classification of a snapshot.
type BlastRadius = statepartition.BlastRadius

// Reader is the read side of one store read transaction.
type Reader = statepartition.Reader

// Fault scopes for OQ-TSM3 Option B blast-radius enforcement.
const (
	ScopeItem   = statepartition.ScopeItem
	ScopeShared = statepartition.ScopeShared
)

// Status buckets in precedence order.
const (
	BucketTerminal = statepartition.BucketTerminal
	BucketActive   = statepartition.BucketActive
	BucketSettling = statepartition.BucketSettling
	BucketHeld     = statepartition.BucketHeld
	BucketReady    = statepartition.BucketReady
	BucketNotReady = statepartition.BucketNotReady
	BucketInvalid  = statepartition.BucketInvalid
)

// AssessSnapshot reads one snapshot through r and computes its BlastRadius without mutating rows.
func AssessSnapshot(r Reader) (BlastRadius, error) { return statepartition.AssessSnapshot(r) }

// Diagnose reads one snapshot through r and answers its diagnostic without writing.
func Diagnose(r Reader, source string) (Diagnostic, error) { return statepartition.Diagnose(r, source) }

// DiagnoseForItems reads a scoped snapshot for itemIDs and answers its diagnostic without writing.
func DiagnoseForItems(r Reader, source string, itemIDs []string) (Diagnostic, error) {
	return statepartition.DiagnoseForItems(r, source, itemIDs)
}

// PartitionSnapshot reads one snapshot through r and places every item in it.
func PartitionSnapshot(r Reader) (Partition, error) { return statepartition.PartitionSnapshot(r) }

// PartitionSnapshotForItems reads a scoped snapshot for itemIDs and places them without scanning finished history.
func PartitionSnapshotForItems(r Reader, itemIDs []string) (Partition, error) {
	return statepartition.PartitionSnapshotForItems(r, itemIDs)
}

// ReconcileSnapshot reads one snapshot through r and answers its contradictory tuples.
func ReconcileSnapshot(r Reader) ([]Fault, error) { return statepartition.ReconcileSnapshot(r) }
