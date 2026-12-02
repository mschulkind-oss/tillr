// Package shadowpartition lets programs outside tillr-drain shadow-evaluate the shared
// snapshot partition. The implementation is internal to tillr-drain; this package forwards
// the three calls a reader needs, and writes nothing.
package shadowpartition

import "github.com/mschulkind-oss/tillr-drain/internal/statepartition"

// Diagnostic is the structured mismatch record of one shadow evaluation.
type Diagnostic = statepartition.Diagnostic

// Partition is the placements for every item in a snapshot, with the faults behind any
// invalid-tuple placement.
type Partition = statepartition.Partition

// Placement is one item's bucket, the structured reason, and the rows that show it.
type Placement = statepartition.Placement

// Fault is one impossible cross-table tuple flagged by the reconciler.
type Fault = statepartition.Fault

// Reader is the read side of one store read transaction.
type Reader = statepartition.Reader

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

// Diagnose reads one snapshot through r and answers its diagnostic without writing.
func Diagnose(r Reader, source string) (Diagnostic, error) { return statepartition.Diagnose(r, source) }

// PartitionSnapshot reads one snapshot through r and places every item in it.
func PartitionSnapshot(r Reader) (Partition, error) { return statepartition.PartitionSnapshot(r) }
