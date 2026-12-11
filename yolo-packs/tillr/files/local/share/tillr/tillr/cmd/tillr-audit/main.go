// Command tillr-audit enforces composable audit loop checkpoints and runs
// bug-class-audit and deep-dive-audit loops.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
)

const usage = `usage:
  tillr-audit start --store <path> --loop <id> [--loops-dir <dir>] [--trigger-payload <json>] [--json]
  tillr-audit record --store <path> --cycle <id> --kind <evidence_kind> --payload <json> [--json]
  tillr-audit verify --store <path> --cycle <id> [--json]
  tillr-audit close --store <path> --cycle <id> --by <actor> [--json]
  tillr-audit list --store <path> [--loop <id>] [--limit <n>] [--json]
  tillr-audit audit-bugs --store <path> [--loops-dir <dir>] [--by <actor>] [--json]
  tillr-audit deep-dive --store <path> [--loop <id>] [--loops-dir <dir>] [--repo-root <dir>] [--statemap-bin <path>] [--by <actor>] [--auto-file] [--json]
  tillr-audit statemap-drift --store <path> [--loop <id>] [--loops-dir <dir>] [--repo-root <dir>] [--statemap-bin <path>] [--by <actor>] [--auto-file] [--json]
  tillr-audit slow-check --store <path> [--loops-dir <dir>] [--checks-dir <dir>] [--by <actor>] [--auto-file] [--json]
  tillr-audit doc-drift --store <path> [--loops-dir <dir>] [--repo-root <dir>] [--vantage-bin <path>] [--repo-gate <path>] [--citation-base <rev>] [--citation-head <rev>] [--by <actor>] [--auto-file] [--json]
`

func main() { os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr)) }

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if handled, code := tillrAuditDiscovery(args, stdout, stderr); handled {
		return code
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "start":
		return cmdStart(ctx, args[1:], stdout, stderr)
	case "record":
		return cmdRecord(ctx, args[1:], stdout, stderr)
	case "verify":
		return cmdVerify(ctx, args[1:], stdout, stderr)
	case "close":
		return cmdClose(ctx, args[1:], stdout, stderr)
	case "list":
		return cmdList(ctx, args[1:], stdout, stderr)
	case "audit-bugs":
		return cmdAuditBugs(ctx, args[1:], stdout, stderr)
	case "deep-dive":
		return cmdDeepDive(ctx, args[1:], "deep-dive-audit", stdout, stderr)
	case "statemap-drift":
		return cmdDeepDive(ctx, args[1:], "statemap-drift-audit", stdout, stderr)
	case "slow-check":
		return cmdSlowCheck(ctx, args[1:], stdout, stderr)
	case "doc-drift":
		return cmdDocDrift(ctx, args[1:], stdout, stderr)
	case "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "tillr-audit: unknown command %q\n%s", args[0], usage)
		return 2
	}
}

func cmdStart(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storePath := fs.String("store", "", "path to .tillr/state.db")
	loopID := fs.String("loop", "", "loop config ID")
	loopsDir := fs.String("loops-dir", "config/tillr/loops", "directory containing <loop-id>.json configs")
	triggerPayload := fs.String("trigger-payload", "{}", "JSON object trigger payload")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil || *storePath == "" || *loopID == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	cfg, err := loops.LoadConfig(filepath.Join(*loopsDir, *loopID+".json"))
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit start: %v\n", err)
		return 1
	}

	s, err := store.Open(ctx, *storePath, true)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit start: %v\n", err)
		return 1
	}
	defer s.Close()

	cycle, err := loops.StartCycle(ctx, s, cfg, json.RawMessage(*triggerPayload), time.Now().UTC())
	if err != nil {
		var refusal *loops.RefusalError
		if errors.As(err, &refusal) && *asJSON {
			writeJSON(stdout, map[string]any{
				"ok":       false,
				"error":    refusal.Error(),
				"failures": refusal.Failures,
			})
			return 1
		}
		fmt.Fprintf(stderr, "tillr-audit start: %v\n", err)
		return 1
	}

	if *asJSON {
		writeJSON(stdout, cycle)
		return 0
	}
	fmt.Fprintf(stdout, "started %s (loop=%s charter=%s)\n", cycle.CycleID, cycle.LoopID, cycle.Charter)
	return 0
}

func cmdRecord(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storePath := fs.String("store", "", "path to .tillr/state.db")
	cycleID := fs.String("cycle", "", "audit cycle ID")
	kind := fs.String("kind", "", "evidence artifact kind")
	payload := fs.String("payload", "", "JSON object evidence payload")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil || *storePath == "" || *cycleID == "" || *kind == "" || *payload == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	s, err := store.Open(ctx, *storePath, false)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit record: %v\n", err)
		return 1
	}
	defer s.Close()

	ev, err := loops.RecordEvidence(ctx, s, *cycleID, *kind, json.RawMessage(*payload), time.Now().UTC())
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit record: %v\n", err)
		return 1
	}
	if *asJSON {
		writeJSON(stdout, ev)
		return 0
	}
	fmt.Fprintf(stdout, "recorded evidence %d (cycle=%s kind=%s)\n", ev.EvidenceID, ev.CycleID, ev.Kind)
	return 0
}

func cmdVerify(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storePath := fs.String("store", "", "path to .tillr/state.db")
	cycleID := fs.String("cycle", "", "audit cycle ID")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil || *storePath == "" || *cycleID == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	s, err := store.Open(ctx, *storePath, false)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit verify: %v\n", err)
		return 1
	}
	defer s.Close()

	res, err := loops.VerifyCycle(ctx, s, *cycleID, time.Now().UTC())
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit verify: %v\n", err)
		return 1
	}
	if *asJSON {
		writeJSON(stdout, res)
	} else {
		printVerifyText(stdout, res)
	}
	if !res.OK {
		return 1
	}
	return 0
}

func cmdClose(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("close", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storePath := fs.String("store", "", "path to .tillr/state.db")
	cycleID := fs.String("cycle", "", "audit cycle ID")
	by := fs.String("by", "", "closing actor")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil || *storePath == "" || *cycleID == "" || *by == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	s, err := store.Open(ctx, *storePath, false)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit close: %v\n", err)
		return 1
	}
	defer s.Close()

	res, err := loops.CloseCycle(ctx, s, *cycleID, *by, time.Now().UTC())
	if err != nil {
		var refusal *loops.RefusalError
		if errors.As(err, &refusal) {
			if *asJSON {
				writeJSON(stdout, res)
			} else {
				printVerifyText(stderr, res)
			}
			return 1
		}
		fmt.Fprintf(stderr, "tillr-audit close: %v\n", err)
		return 1
	}
	if *asJSON {
		writeJSON(stdout, res)
	} else {
		fmt.Fprintf(stdout, "closed %s (loop=%s passed=%d)\n", res.CycleID, res.LoopID, len(res.Passed))
	}
	return 0
}

func cmdList(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storePath := fs.String("store", "", "path to .tillr/state.db")
	loopID := fs.String("loop", "", "filter by loop ID")
	limit := fs.Int("limit", 50, "maximum cycles to list")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil || *storePath == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	s, err := store.Open(ctx, *storePath, false)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit list: %v\n", err)
		return 1
	}
	defer s.Close()

	cycles, err := loops.ListCycles(ctx, s, *loopID, *limit)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit list: %v\n", err)
		return 1
	}
	if *asJSON {
		writeJSON(stdout, cycles)
		return 0
	}
	for _, c := range cycles {
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", c.CycleID, c.LoopID, c.State, c.Charter)
	}
	return 0
}

func cmdAuditBugs(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit-bugs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storePath := fs.String("store", "", "path to .tillr/state.db")
	loopsDir := fs.String("loops-dir", "config/tillr/loops", "directory containing bug-class-audit.json")
	by := fs.String("by", "tillr-audit", "closing actor")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil || *storePath == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	cfg, err := loops.LoadConfig(filepath.Join(*loopsDir, "bug-class-audit.json"))
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit audit-bugs: %v\n", err)
		return 1
	}
	s, err := store.Open(ctx, *storePath, true)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit audit-bugs: %v\n", err)
		return 1
	}
	defer s.Close()

	res, err := loops.RunBugClassAudit(ctx, s, cfg, nil, *by, time.Now().UTC())
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit audit-bugs: %v\n", err)
		return 1
	}
	if *asJSON {
		writeJSON(stdout, res)
		return 0
	}
	fmt.Fprintf(stdout, "cycle=%s clusters=%d emitted=%d deduplicated=%d\n",
		res.Cycle.CycleID, len(res.Report.Clusters), len(res.EmitResult.Emitted), len(res.EmitResult.Deduplicated))
	return 0
}

func cmdDeepDive(ctx context.Context, args []string, defaultLoop string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(defaultLoop, flag.ContinueOnError)
	fs.SetOutput(stderr)
	storePath := fs.String("store", "", "path to .tillr/state.db")
	loopID := fs.String("loop", defaultLoop, "loop config ID")
	loopsDir := fs.String("loops-dir", "config/tillr/loops", "directory containing loop JSON configs")
	repoRoot := fs.String("repo-root", ".", "repository root containing target packages, reference docs, and .sm specs")
	statemapBin := fs.String("statemap-bin", "", "optional explicit path to statemap binary")
	by := fs.String("by", "tillr-audit", "closing actor")
	autoFile := fs.Bool("auto-file", false, "link or file deduplicated items for surfaced findings")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil || *storePath == "" || *loopID == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	cfg, err := loops.LoadConfig(filepath.Join(*loopsDir, *loopID+".json"))
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit %s: %v\n", *loopID, err)
		return 1
	}
	s, err := store.Open(ctx, *storePath, true)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit %s: %v\n", *loopID, err)
		return 1
	}
	defer s.Close()

	res, err := loops.RunDeepDiveAudit(ctx, s, cfg, loops.DeepDiveOptions{
		RepoRoot:         *repoRoot,
		StatemapBin:      *statemapBin,
		AutoFileFindings: *autoFile,
	}, *by, time.Now().UTC())
	if err != nil {
		var refusal *loops.RefusalError
		if errors.As(err, &refusal) {
			if *asJSON {
				writeJSON(stdout, res)
			} else {
				printVerifyText(stderr, res.Verify)
			}
			return 1
		}
		fmt.Fprintf(stderr, "tillr-audit %s: %v\n", *loopID, err)
		return 1
	}
	if *asJSON {
		writeJSON(stdout, res)
		return 0
	}
	fmt.Fprintf(stdout, "cycle=%s statemap=%s switches=%d docs=%d anchors=%d findings=%d\n",
		res.Cycle.CycleID, res.Statemap.Status, res.SwitchAudit.SwitchesFlagged,
		len(res.ReferenceAudit.DocsChecked), len(res.ReferenceAudit.AnchorsChecked),
		len(res.ReferenceAudit.Findings))
	return 0
}

func cmdSlowCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("slow-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storePath := fs.String("store", "", "path to .tillr/state.db")
	loopsDir := fs.String("loops-dir", "config/tillr/loops", "directory containing slow-check-audit.json")
	checksDir := fs.String("checks-dir", "", "optional directory containing gate check JSON configs")
	by := fs.String("by", "tillr-audit", "closing actor")
	autoFile := fs.Bool("auto-file", false, "link or file deduplicated items for regressed checks")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil || *storePath == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	cfg, err := loops.LoadConfig(filepath.Join(*loopsDir, "slow-check-audit.json"))
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit slow-check: %v\n", err)
		return 1
	}
	s, err := store.Open(ctx, *storePath, true)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit slow-check: %v\n", err)
		return 1
	}
	defer s.Close()

	res, err := loops.RunSlowCheckAudit(ctx, s, cfg, loops.SlowCheckOptions{
		ChecksDir:           *checksDir,
		AutoFileRegressions: *autoFile,
	}, *by, time.Now().UTC())
	if err != nil {
		var refusal *loops.RefusalError
		if errors.As(err, &refusal) {
			if *asJSON {
				writeJSON(stdout, res)
			} else {
				printVerifyText(stderr, res.Verify)
			}
			return 1
		}
		fmt.Fprintf(stderr, "tillr-audit slow-check: %v\n", err)
		return 1
	}
	if *asJSON {
		writeJSON(stdout, res)
		return 0
	}
	fmt.Fprintf(stdout, "cycle=%s verdicts=%d checks=%d regressions=%d\n",
		res.Cycle.CycleID, res.Report.VerdictsScanned, len(res.Report.ChecksEvaluated), len(res.Report.Regressions))
	return 0
}

func cmdDocDrift(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doc-drift", flag.ContinueOnError)
	fs.SetOutput(stderr)
	storePath := fs.String("store", "", "path to .tillr/state.db")
	loopsDir := fs.String("loops-dir", "config/tillr/loops", "directory containing doc-drift-audit.json")
	repoRoot := fs.String("repo-root", ".", "repository root containing Markdown docs and repo-gate")
	vantageBin := fs.String("vantage-bin", "", "optional explicit path to vantage-check binary")
	repoGate := fs.String("repo-gate", "", "optional path to tools/gate/repo-gate")
	citationBase := fs.String("citation-base", "", "optional base revision for commit-SHA citation checks")
	citationHead := fs.String("citation-head", "", "optional head revision for commit-SHA citation checks")
	by := fs.String("by", "tillr-audit", "closing actor")
	autoFile := fs.Bool("auto-file", false, "link or file deduplicated items for surfaced doc-drift findings")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil || *storePath == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	cfg, err := loops.LoadConfig(filepath.Join(*loopsDir, "doc-drift-audit.json"))
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit doc-drift: %v\n", err)
		return 1
	}
	s, err := store.Open(ctx, *storePath, true)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-audit doc-drift: %v\n", err)
		return 1
	}
	defer s.Close()

	res, err := loops.RunDocDriftAudit(ctx, s, cfg, loops.DocDriftOptions{
		RepoRoot:         *repoRoot,
		VantageBin:       *vantageBin,
		RepoGatePath:     *repoGate,
		CitationBase:     *citationBase,
		CitationHead:     *citationHead,
		AutoFileFindings: *autoFile,
	}, *by, time.Now().UTC())
	if err != nil {
		var refusal *loops.RefusalError
		if errors.As(err, &refusal) {
			if *asJSON {
				writeJSON(stdout, res)
			} else {
				printVerifyText(stderr, res.Verify)
			}
			return 1
		}
		fmt.Fprintf(stderr, "tillr-audit doc-drift: %v\n", err)
		return 1
	}
	if *asJSON {
		writeJSON(stdout, res)
		return 0
	}
	fmt.Fprintf(stdout, "cycle=%s targets=%d checks=%d findings=%d\n",
		res.Cycle.CycleID, len(res.Report.TargetsChecked), len(res.Report.ChecksRun), len(res.Report.Findings))
	return 0
}

func printVerifyText(w io.Writer, res loops.VerifyResult) {
	status := "OK"
	if !res.OK {
		status = "REFUSED"
	}
	fmt.Fprintf(w, "%s cycle=%s loop=%s state=%s passed=%d failures=%d\n",
		status, res.CycleID, res.LoopID, res.State, len(res.Passed), len(res.Failures))
	for _, f := range res.Failures {
		fmt.Fprintf(w, "  FAIL [%s] %s: %s (hint: %s)\n", f.Kind, f.ID, f.Reason, f.Hint)
	}
}

func writeJSON(w io.Writer, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Fprintf(w, "%s\n", b)
}
