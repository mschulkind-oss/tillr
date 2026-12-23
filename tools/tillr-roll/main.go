package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-roll/roll"
)

func main() {
	os.Exit(runMain(os.Args[1:], nil))
}

func runMain(args []string, deps *roll.Deps) int {
	fs := flag.NewFlagSet("tillr-roll", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Build, smoke-check, and install the committed tillr tools. Module verification is opt-in.\n\nUsage: tillr-roll [flags]\n\n")
		fs.PrintDefaults()
	}
	noRequest := fs.Bool("no-request", false, "install without requesting restarts; the drain will request them")
	commit := fs.String("commit", "", "roll this commit instead of the newest tip")
	timeout := fs.String("timeout", roll.DefaultVerificationTimeout, "maximum duration for each module test/shard invocation")
	jobs := fs.Int("jobs", roll.DefaultVerificationJobs, "maximum concurrent module verifications")
	fs.IntVar(jobs, "j", roll.DefaultVerificationJobs, "maximum concurrent module verifications")
	verifyModules := fs.Bool("verify-modules", false, "verify modules before building (also TILLR_ROLL_VERIFICATION=full)")
	skipTests := fs.Bool("skip-tests", false, "skip module test verification")
	_ = fs.Parse(args)
	parsedTimeout, err := time.ParseDuration(*timeout)
	if err != nil || parsedTimeout <= 0 {
		fmt.Fprintf(os.Stderr, "tillr-roll: invalid --timeout %q: expected a positive duration\n", *timeout)
		return 1
	}
	if *jobs < 1 {
		fmt.Fprintln(os.Stderr, "tillr-roll: invalid --jobs: expected at least 1")
		return 1
	}
	if deps == nil {
		deps = &roll.Deps{}
	}
	deps.VerificationTimeout = *timeout
	deps.Jobs = *jobs
	deps.VerifyModules = *verifyModules
	deps.SkipTests = *skipTests
	status, err := execute(*noRequest, *commit, deps)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-roll: %v\n", err)
		return 1
	}
	return status
}

func execute(noRequest bool, commit string, deps *roll.Deps) (int, error) {
	var root string
	var err error
	if deps != nil && deps.Git != nil {
		root, err = deps.Git("", "rev-parse", "--show-toplevel")
	} else {
		root, err = roll.Git("", deps, "rev-parse", "--show-toplevel")
	}
	if err != nil {
		return 1, err
	}
	durableDir, ok := os.LookupEnv("YOLO_DURABLE_DIR")
	if !ok || durableDir == "" {
		return 1, errors.New("YOLO_DURABLE_DIR")
	}
	absDurable, err := filepath.Abs(durableDir)
	if err != nil {
		return 1, err
	}
	live := filepath.Join(absDurable, "bin")
	return roll.Roll(root, live, noRequest, commit, deps)
}
