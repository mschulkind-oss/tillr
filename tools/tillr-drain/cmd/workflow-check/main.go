// Command workflow-check validates tracked workflow definitions.
//
// It is the gate's narrow form of `tillr-drain workflow check`: it links only the
// workflow package, so the gate builds it far faster than the whole drain.
//
// Usage: workflow-check <repository-root> <file-or-directory>
package main

import (
	"fmt"
	"os"

	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr/store"
)

func main() {
	defer store.FlushSQLiteTraceAtExit()
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: workflow-check <repository-root> <file-or-directory>")
		store.FlushSQLiteTraceAtExit()
		os.Exit(2)
	}
	if workflow.CheckWorkflows(os.Args[1], os.Args[2], os.Stdout) {
		return
	}
	store.FlushSQLiteTraceAtExit()
	os.Exit(1)
}
