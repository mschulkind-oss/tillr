package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/mschulkind-oss/tillr/domainpolicy"
	"github.com/mschulkind-oss/tillr/record"
)

func runPolicy(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "tillr policy: a face is required; name one of: check")
		return record.ExitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, "Usage: tillr policy <face> [flags]\n\nFaces:\n  check   compile and validate domain policy in a repository")
		return record.ExitOK
	case "check":
		return runPolicyCheck(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tillr policy: %q is not a face; name one of: check\n", args[0])
		return record.ExitUsage
	}
}

func runPolicyCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr policy check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "emit the record_version: 1 JSON policy snapshot")
	dir := fs.String("dir", ".", "repository directory to compile domain policy from")

	if parseErr := fs.Parse(args); parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr policy check [--json] [--dir <path>]")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr policy check: %v\n", parseErr)
		return record.ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "tillr policy check: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return record.ExitUsage
	}
	if strings.TrimSpace(*dir) == "" {
		fmt.Fprintln(stderr, "tillr policy check: --dir must be non-empty")
		return record.ExitUsage
	}

	ep, err := domainpolicy.Compile(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "tillr policy check: %v\n", err)
		return record.ExitUsage
	}

	if *asJSON {
		raw, err := ep.SnapshotJSON()
		if err != nil {
			fmt.Fprintf(stderr, "tillr policy check: %v\n", err)
			return record.ExitUsage
		}
		fmt.Fprintln(stdout, string(raw))
		return record.ExitOK
	}

	snap := ep.Snapshot()
	fmt.Fprintf(
		stdout,
		"policy ok: pack=%s origin=%s loops=%d handlers=%d sm_checks=%d\n",
		snap.PackGraph.Root,
		snap.PackGraph.Origin,
		len(snap.Loops),
		len(snap.EscalationHandlers),
		len(snap.StateMachineChecks),
	)
	return record.ExitOK
}
