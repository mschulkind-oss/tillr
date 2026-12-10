package main

import (
	"fmt"
	"os"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "repo-gate: missing subcommand")
		return 2
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "design-citations":
		return cmdDesignCitations(rest)
	case "scratch":
		return cmdScratch(rest)
	case "tracked-tillr":
		return cmdTrackedTillr(rest)
	case "excused-as":
		return cmdExcusedAs(rest)
	case "citations",
		"commit-identity",
		"documents",
		"file-size",
		"provenance":
		return runChangeCheck(sub, rest)
	case "test-env-lint":
		return cmdTestEnvLint(rest)
	case "elapsed-time":
		return cmdElapsedTime(rest)
	case "format":
		return cmdFormat(rest)
	case "gate-budget":
		return cmdGateBudget(rest)
	case "go-build":
		return cmdGoBuild(rest)
	case "go-build-tree":
		return cmdGoBuildTree(rest)
	case "go-edges":
		return cmdGoEdges(rest)
	case "go-vet":
		return cmdGoVet(rest)
	case "go-module-inventory":
		return cmdGoModuleInventory(rest)
	case "testmain-cleanup":
		return cmdTestMainCleanup(rest)
	case "disabled-tests":
		return cmdDisabledTests(rest)
	case "sh-syntax":
		return cmdShSyntax(rest)
	case "no-python":
		return cmdNoPython(rest)
	case "workflows":
		return cmdWorkflows(rest)
	case "change-gate":
		return cmdChangeGate(rest)
	case "tree-check":
		return cmdTreeCheck(rest)
	case "done":
		return cmdDone(rest)
	case "fast-checks":
		return cmdFastChecks(rest)
	case "benchmark-fast-checks":
		return cmdBenchmarkFastChecks(rest)
	default:
		fmt.Fprintf(os.Stderr, "repo-gate: unknown subcommand %q\n", sub)
		return 2
	}
}
