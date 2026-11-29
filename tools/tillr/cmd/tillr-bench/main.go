// Command tillr-bench shortlists finished drain runs and freezes them as task records.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/mschulkind-oss/tillr/bench"
)

const usage = `usage:
  tillr-bench shortlist --root <repo> [--json]
  tillr-bench freeze --root <repo> --out <dir> <run-id>...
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
