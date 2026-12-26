package main

import (
	"fmt"
	"os"

	"github.com/mschulkind-oss/tillr-loop/loop"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

func main() {
	defer store.FlushSQLiteTraceAtExit()
	closeLog, err := tlog.Init(tlog.Config{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-loop: logging unavailable: %v\n", err)
	}
	code := loop.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	closeLog()
	store.FlushSQLiteTraceAtExit()
	os.Exit(code)
}
