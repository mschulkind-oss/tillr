package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/record"
)

func runEscalation(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "tillr escalation: a face is required; name one of: check")
		return record.ExitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, "Usage: tillr escalation <face> [flags]\n\nFaces:\n  check   compile escalation policy against live handlers and statemap topology")
		return record.ExitOK
	case "check":
		return runEscalationCheck(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tillr escalation: %q is not a face; name one of: check\n", args[0])
		return record.ExitUsage
	}
}

func runEscalationCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr escalation check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "emit stable state and handler binding results")
	dir := fs.String("dir", ".", "repository directory to compile")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr escalation check [--json] [--dir <path>]")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr escalation check: %v\n", err)
		return record.ExitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "tillr escalation check: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return record.ExitUsage
	}
	if strings.TrimSpace(*dir) == "" {
		fmt.Fprintln(stderr, "tillr escalation check: --dir must be non-empty")
		return record.ExitUsage
	}
	policy, err := drain.CompileDomainPolicy(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "tillr escalation check: %v\n", err)
		return record.ExitUsage
	}
	if *asJSON {
		raw, err := policy.SnapshotJSON()
		if err != nil {
			fmt.Fprintf(stderr, "tillr escalation check: %v\n", err)
			return record.ExitUsage
		}
		fmt.Fprintln(stdout, string(raw))
		return record.ExitOK
	}
	snap := policy.Snapshot()
	fmt.Fprintf(stdout, "escalation ok: pack=%s handlers=%d sm_checks=%d\n", snap.PackGraph.Root, len(snap.EscalationHandlers), len(snap.StateMachineChecks))
	return record.ExitOK
}
