// Command tillr-bench shortlists finished drain runs and freezes them as task records.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/mschulkind-oss/tillr/bench"
)

const usage = `usage:
  tillr-bench shortlist --root <repo> [--json]
  tillr-bench freeze --root <repo> --out <dir> <run-id>...
  tillr-bench dry-run --records <dir> [--scratch <dir>] [--gate-bin <path>] [--store-bin <path>] [<task-id>...]
  tillr-bench closed-loop snapshot --item <id> --out <new-dir> [--root <dir>]
  tillr-bench closed-loop --manifest <file> --check
  tillr-bench closed-loop --manifest <file> --runner <path> --reviewer <path> [--scratch <dir>] [--store-bin <path>]
  tillr-bench closed-loop --report <file> --owner-review <file>

Go adapters for --runner and --reviewer: tillr-bench-runner, tillr-bench-reviewer.
`

func main() { os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr)) }

// run returns 0 on success, 1 when a run is refused or the repository cannot be read,
// and 2 for a usage error.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "shortlist":
		return shortlist(ctx, args[1:], stdout, stderr)
	case "freeze":
		return freeze(ctx, args[1:], stdout, stderr)
	case "dry-run":
		return dryRun(ctx, args[1:], stdout, stderr)
	case "closed-loop":
		return closedLoop(ctx, args[1:], stdout, stderr)
	case "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "tillr-bench: unknown command %q\n%s", args[0], usage)
	return 2
}

func shortlist(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("shortlist", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "the repository whose .tillr/state.db is read")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil || *root == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	rep, err := bench.Shortlist(ctx, *root)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bench shortlist: %v\n", err)
		return 1
	}
	if *asJSON {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Fprintf(stdout, "%s\n", b)
		return 0
	}
	fmt.Fprintf(stdout, "admitted (%d)\n", len(rep.Admitted))
	for _, r := range rep.Admitted {
		fmt.Fprintf(stdout, "  %s\tkind=%s size=%d adapter=%s model=%s effort=%s spend=%s\n",
			r.RunID, r.Kind, r.Size, r.Adapter, r.Model, orDash(r.Effort), spendText(r.Spend))
	}
	fmt.Fprintf(stdout, "rejected (%d)\n", len(rep.Rejected))
	for _, r := range rep.Rejected {
		fmt.Fprintf(stdout, "  %s\trule %d: %s\n", r.RunID, r.Rule, r.Reason)
	}
	return 0
}

func spendText(s bench.Spend) string {
	out := ""
	if s.Tokens != nil {
		out += fmt.Sprintf("%dtok", *s.Tokens)
	}
	if s.CostUSD != nil {
		if out != "" {
			out += "/"
		}
		out += fmt.Sprintf("$%.4f", *s.CostUSD)
	}
	return out
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func freeze(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("freeze", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "the repository whose .tillr/state.db is read")
	out := fs.String("out", "", "the directory task records are written under")
	if err := fs.Parse(args); err != nil || *root == "" || *out == "" || fs.NArg() == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	frozen, err := bench.Freeze(ctx, *root, *out, fs.Args(), bench.Options{})
	for _, dir := range frozen {
		fmt.Fprintf(stdout, "frozen %s\n", dir)
	}
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bench freeze: %v\n", err)
		return 1
	}
	return 0
}

func dryRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dry-run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	records := fs.String("records", "", "the directory of frozen task records")
	scratch := fs.String("scratch", "", "where disposable replay roots are staged (default: a new temporary directory)")
	storeBin := fs.String("store-bin", "", "the tillr-store binary (default: tillr-store on PATH)")
	gateBin := fs.String("gate-bin", "", "the tillr-gate binary (default: tillr-gate on PATH)")
	if err := fs.Parse(args); err != nil || *records == "" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	dir := *scratch
	if dir == "" {
		tmp, err := os.MkdirTemp("", "tillr-bench-")
		if err != nil {
			fmt.Fprintf(stderr, "tillr-bench dry-run: %v\n", err)
			return 1
		}
		defer os.RemoveAll(tmp)
		dir = tmp
	}
	recs, err := bench.DryRun(ctx, *records, dir, fs.Args(), bench.DryRunOptions{GateBin: *gateBin, StoreBin: *storeBin})
	for _, r := range recs {
		fmt.Fprintf(stdout, "%s\t%s\n", r.TaskID, r.Outcome)
		for _, why := range r.Reasons {
			fmt.Fprintf(stdout, "  %s\n", why)
		}
		for _, c := range r.Checks {
			if c.Result != bench.CheckPass {
				fmt.Fprintf(stdout, "  check %s: %s %s\n", c.ID, c.Result, c.Reason)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bench dry-run: %v\n", err)
		return 1
	}
	return 0
}

func closedLoop(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "snapshot" {
		return closedLoopSnapshot(ctx, args[1:], stderr)
	}
	fs := flag.NewFlagSet("closed-loop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	manifest := fs.String("manifest", "", "versioned paired manifest")
	check := fs.Bool("check", false, "verify frozen inputs and configured fixture controls without running any adapter")
	runner := fs.String("runner", "", "trusted offline runner executable")
	reviewer := fs.String("reviewer", "", "independent offline reviewer executable")
	scratch := fs.String("scratch", "", "parent directory for disposable replay roots")
	store := fs.String("store-bin", "", "tillr-store executable (default: tillr-store on PATH)")
	reportPath := fs.String("report", "", "result packet to calibrate offline")
	ownerPath := fs.String("owner-review", "", "explicit human owner judgments to import")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	fail := func(err error) int { fmt.Fprintf(stderr, "tillr-bench closed-loop: %v\n", err); return 1 }
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	var report bench.ClosedLoopReport
	switch {
	case *reportPath != "" && *ownerPath != "" && *manifest == "" && !*check && *runner == "" && *reviewer == "" && *scratch == "" && *store == "":
		var review bench.OwnerReview
		if err := readClosedLoopFile(*reportPath, &report); err != nil {
			return fail(err)
		}
		if err := readClosedLoopFile(*ownerPath, &review); err != nil {
			return fail(err)
		}
		if err := report.Calibrate(&review); err != nil {
			return fail(err)
		}
	case *manifest != "" && *reportPath == "" && *ownerPath == "" && (*check && *runner == "" && *reviewer == "" && *scratch == "" && *store == "" || !*check && *runner != "" && *reviewer != ""):
		plan, err := bench.LoadClosedLoopManifest(ctx, *manifest)
		if err != nil {
			return fail(err)
		}
		if *check {
			if err := plan.VerifyAdmission(ctx); err != nil {
				return fail(err)
			}
			inputs := plan.CheckpointInputs()
			status := "frozen inputs verified"
			if len(inputs) != 0 {
				status = "checkpoint input status"
			}
			if _, err := fmt.Fprintf(stdout, "closed-loop manifest sha256:%s: %s\n", plan.Identity(), status); err != nil {
				return fail(err)
			}
			for _, input := range inputs {
				detail := ""
				if input.Detail != "" {
					detail = " (" + input.Detail + ")"
				}
				if _, err := fmt.Fprintf(stdout, "%s: %s%s\n", input.Case, input.Status, detail); err != nil {
					return fail(err)
				}
			}
			return 0
		}
		runAdapter, reviewAdapter, err := plan.Commands(*runner, *reviewer)
		if err != nil {
			return fail(err)
		}
		report, err = plan.RunClosedLoop(ctx, *scratch, *store, runAdapter, reviewAdapter)
		if err != nil {
			return fail(err)
		}
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return fail(err)
	}
	return 0
}

func closedLoopSnapshot(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("closed-loop snapshot", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root containing .tillr/state.db")
	item := fs.String("item", "", "item ID to capture")
	out := fs.String("out", "", "new output directory for snapshot.json and events.jsonl")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if fs.NArg() != 0 || strings.TrimSpace(*item) == "" || strings.TrimSpace(*out) == "" {
		fmt.Fprintln(stderr, "tillr-bench closed-loop snapshot requires --item and --out and accepts no positional arguments")
		return 2
	}
	if err := bench.CaptureClosedLoopSnapshot(ctx, *root, *item, *out); err != nil {
		fmt.Fprintf(stderr, "tillr-bench closed-loop snapshot: %v\n", err)
		return 1
	}
	return 0
}

func readClosedLoopFile(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return bench.DecodeClosedLoopJSON(f, dst)
}
