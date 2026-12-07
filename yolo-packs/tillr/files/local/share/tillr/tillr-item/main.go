package main

import (
	"os"

	"github.com/mschulkind-oss/tillr-item/internal/cli"
	"github.com/mschulkind-oss/tillr/store"
)

// main flushes the SQLite trace on every route out of the process: before os.Exit,
// which skips defers, and through the deferred call when a panic unwinds this
// goroutine. Tracing off, each flush is one atomic load.
func main() {
	defer store.FlushSQLiteTraceAtExit()
	code := cli.Run(os.Args[1:])
	store.FlushSQLiteTraceAtExit()
	os.Exit(code)
}
