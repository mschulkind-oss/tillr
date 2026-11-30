// Command tillr-scenario creates, stages, runs, checks, and lists throwaway
// scripted-fake scenarios against real tillr binaries.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/scenario"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printUsage()
		return record.ExitOK
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "run":
		return runCmd(rest)
	case "stage":
		return stageCmd(rest)
	case "check":
		return checkCmd(rest)
	case "list":
		return listCmd(rest)
	default:
		fmt.Fprintf(os.Stderr, "tillr-scenario: unknown subcommand %q (want run, stage, check, or list)\n", sub)
		return record.ExitUsage
	}
}

func printUsage() {
	fmt.Println("usage: tillr-scenario <run|stage|check|list> [flags]")
	fmt.Println("  run    --scenario <name-or-path> --backend <target|all> [--dir <path>] [--keep]")
	fmt.Println("  stage  --scenario <name-or-path> --backend <target> --dir <path>")
	fmt.Println("  check  --dir <path>")
	fmt.Println("  list   [--testdata <dir>]")
}

func resolveBundlePath(repoRoot, arg string) string {
	if _, err := os.Stat(arg); err == nil {
		return arg
	}
	return filepath.Join(repoRoot, "tools", "tillr", "scenario", "testdata", arg)
}

func runCmd(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	scen := fs.String("scenario", "planned-build-happy", "scenario name or path")
	backend := fs.String("backend", "native", "target backend (native, native-bedrock, pi, claude, agy, muse, mixed, all)")
	dir := fs.String("dir", "", "optional directory for the throwaway world")
	keep := fs.Bool("keep", false, "keep temporary throwaway world on pass")
	lanes := fs.Int("lanes", 1, "ordinary lane count")
	if err := fs.Parse(args); err != nil {
		return record.ExitUsage
	}

	repoRoot, err := scenario.FindRepoRoot("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-scenario: %v\n", err)
		return record.ExitExternal
	}
	bundlePath := resolveBundlePath(repoRoot, *scen)

	targets := []string{*backend}
	if *backend == "all" {
		targets = scenario.AllTargetBackends
	}

	ctx := context.Background()
	for _, target := range targets {
		targetDir := *dir
		if targetDir != "" && len(targets) > 1 {
			targetDir = filepath.Join(targetDir, target)
		}
		res, err := scenario.RunScenario(ctx, scenario.RunOptions{
			BundlePath:    bundlePath,
			TargetBackend: target,
			Dir:           targetDir,
			Keep:          *keep,
			SourceRoot:    repoRoot,
			Lanes:         *lanes,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "tillr-scenario run [%s]: %v\n", target, err)
			if res != nil && res.WorldDir != "" {
				fmt.Fprintf(os.Stderr, "inspect with: . %s/env.sh\n", res.WorldDir)
			}
			return record.ExitExternal
		}
		fmt.Printf("PASS %s [%s] (captures=%d)\n", *scen, target, res.Check.CapturesChecked)
		if res.Keep {
			fmt.Printf("world: %s\n. %s/env.sh\n", res.WorldDir, res.WorldDir)
		}
	}
	return record.ExitOK
}

func stageCmd(args []string) int {
	fs := flag.NewFlagSet("stage", flag.ContinueOnError)
	scen := fs.String("scenario", "planned-build-happy", "scenario name or path")
	backend := fs.String("backend", "native", "target backend")
	dir := fs.String("dir", "", "directory for the staged throwaway world")
	serve := fs.Bool("serve", false, "keep loopback fake provider running until interrupted")
	if err := fs.Parse(args); err != nil {
		return record.ExitUsage
	}
	if strings.TrimSpace(*dir) == "" {
		fmt.Fprintln(os.Stderr, "tillr-scenario stage: --dir is required")
		return record.ExitUsage
	}
	repoRoot, err := scenario.FindRepoRoot("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-scenario: %v\n", err)
		return record.ExitExternal
	}
	bundlePath := resolveBundlePath(repoRoot, *scen)
	res, sp, err := scenario.StageScenario(context.Background(), scenario.StageOptions{
		BundlePath:    bundlePath,
		TargetBackend: *backend,
		Dir:           *dir,
		SourceRoot:    repoRoot,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-scenario stage: %v\n", err)
		return record.ExitExternal
	}
	fmt.Printf("staged %s [%s] at %s\n", *scen, *backend, res.WorldDir)
	fmt.Printf("source env: . %s\n", res.EnvPath)
	fmt.Printf("provider:   %s (quota: %s)\n", res.ProviderURL, res.QuotaURL)
	if !*serve {
		sp.Close()
		return record.ExitOK
	}
	defer sp.Close()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	return record.ExitOK
}

func checkCmd(args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	dir := fs.String("dir", "", "directory of an existing throwaway world")
	if err := fs.Parse(args); err != nil {
		return record.ExitUsage
	}
	if strings.TrimSpace(*dir) == "" {
		fmt.Fprintln(os.Stderr, "tillr-scenario check: --dir is required")
		return record.ExitUsage
	}
	res, err := scenario.CheckWorld(context.Background(), *dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL %s: %v\n", *dir, err)
		return record.ExitExternal
	}
	fmt.Printf("PASS %s [%s] (captures=%d)\n", res.ScenarioName, res.TargetBackend, res.CapturesChecked)
	return record.ExitOK
}

func listCmd(args []string) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	testdata := fs.String("testdata", "", "testdata directory")
	if err := fs.Parse(args); err != nil {
		return record.ExitUsage
	}
	dir := *testdata
	if dir == "" {
		repoRoot, err := scenario.FindRepoRoot("")
		if err != nil {
			fmt.Fprintf(os.Stderr, "tillr-scenario: %v\n", err)
			return record.ExitExternal
		}
		dir = filepath.Join(repoRoot, "tools", "tillr", "scenario", "testdata")
	}
	items, err := scenario.ListScenarios(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-scenario list: %v\n", err)
		return record.ExitExternal
	}
	for _, it := range items {
		fmt.Printf("%-30s %s\n", it.Name, it.Description)
	}
	return record.ExitOK
}
