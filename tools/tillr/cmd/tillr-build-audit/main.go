// tillr-build-audit reconciles the telemetry that `just tillr-build` appends to
// $TILLR_BUILD_LOG (default $GOCACHE/tillr-build-telemetry.jsonl) and reports cache hits,
// rebuilds, duplicate rebuilds and builds made without -trimpath.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("tillr-build-audit", flag.ContinueOnError)
	flags.SetOutput(stderr)
	logPath := flags.String("log", defaultLogPath(), "telemetry JSONL written by just tillr-build")
	strict := flags.Bool("strict", false, "exit non-zero on duplicate rebuilds or builds without -trimpath")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	entries, err := readLogFile(*logPath)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-build-audit: %v\n", err)
		return 2
	}
	report := reconcile(entries)
	writeReport(stdout, *logPath, report)
	if *strict && report.failed() {
		return 1
	}
	return 0
}

// defaultLogPath mirrors the default in the tillr-build recipe: a missing log is an empty
// history, not an error, because nothing has been built on this host yet.
func defaultLogPath() string {
	if path := os.Getenv("TILLR_BUILD_LOG"); path != "" {
		return path
	}
	cache := os.Getenv("GOCACHE")
	if cache == "" {
		home, _ := os.UserHomeDir()
		cache = filepath.Join(home, ".cache", "go-build")
	}
	return filepath.Join(cache, "tillr-build-telemetry.jsonl")
}
