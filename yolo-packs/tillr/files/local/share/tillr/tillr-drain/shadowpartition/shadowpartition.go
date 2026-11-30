// Package shadowpartition lets programs outside tillr-drain shadow-evaluate the shared
// snapshot partition. The implementation is internal to tillr-drain; this package forwards
// the three calls a reader needs, and writes nothing.
package shadowpartition

import "github.com/mschulkind-oss/tillr-drain/internal/statepartition"

// Diagnostic is the structured mismatch record of one shadow evaluation.
type Diagnostic = statepartition.Diagnostic

// Reader is the read side of one store read transaction.
type Reader = statepartition.Reader

// Diagnose reads one snapshot through r and answers its diagnostic without writing.
func Diagnose(r Reader, source string) (Diagnostic, error) { return statepartition.Diagnose(r, source) }
