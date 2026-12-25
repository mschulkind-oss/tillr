package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
)

const contextUsage = `Usage: tillr-drain context <status|show|query|compact> [flags]

Inspect and maintain the Tier-2 Context DAG cache without reading state through the
SQLite store. Run a subcommand with --help for its exact flags.

Commands:
  status       List cached nodes, their HEAD lag, bytes, and resolution counts
  show         Inspect one cached node and its live delta
  query        Resolve one node exactly as a seat would receive it
  compact      Enqueue one node, or every cached node, for compaction`

func contextFace(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, contextUsage)
		return record.ExitUsage
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stdout, contextUsage)
		return record.ExitOK
	}
	switch args[0] {
	case "status":
		return contextStatusFace(args[1:], stdout, stderr)
	case "show":
		return contextShowFace(args[1:], stdout, stderr)
	case "query":
		return contextQueryFace(args[1:], stdout, stderr)
	case "compact":
		return contextCompactFace(args[1:], stdout, stderr)
	default:
		return failTo(stderr, drain.Usagef("unknown context command %q", args[0]))
	}
}

func contextFlags(name, synopsis, summary, example string) (*flag.FlagSet, *string, *bool) {
	fs := flag.NewFlagSet("context "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: %s\n\n%s\n\nFlags:\n", synopsis, summary)
		fs.PrintDefaults()
		fmt.Fprintf(fs.Output(), "\nExample:\n  %s\n", example)
	}
	root := fs.String("root", ".", "repository containing .tillr/context-cache")
	asJSON := fs.Bool("json", false, "emit structured JSON")
	return fs, root, asJSON
}

func contextHelp(fs *flag.FlagSet, err error, stdout io.Writer) bool {
	if !errors.Is(err, flag.ErrHelp) {
		return false
	}
	fs.SetOutput(stdout)
	fs.Usage()
	return true
}

func requireContextDAG(root string) error {
	cfg, err := settings.Read(root)
	if err != nil {
		return drain.Usagef("%v", err)
	}
	if !cfg.ContextDAG {
		return drain.Usagef("context DAG is disabled; set context_dag = true in .tillr.toml to enable it")
	}
	return nil
}

func contextStatusFace(args []string, stdout, stderr io.Writer) int {
	fs, root, asJSON := contextFlags("status", "tillr-drain context status [flags]", "List cached Context DAG nodes, their HEAD lag, bytes, and resolution counts.", "tillr-drain context status --root /path/to/repo --json")
	if err := fs.Parse(interspersedContextArgs(args)); err != nil {
		if contextHelp(fs, err, stdout) {
			return record.ExitOK
		}
		return failTo(stderr, drain.Usagef("%v", err))
	}
	if fs.NArg() != 0 {
		return failTo(stderr, drain.Usagef("context status takes no arguments"))
	}
	if err := requireContextDAG(*root); err != nil {
		return failTo(stderr, err)
	}
	ctx := context.Background()
	head, err := contextdag.HeadSHA(ctx, *root)
	if err != nil {
		return failTo(stderr, err)
	}
	rows, err := contextdag.NewStore(*root).Status(ctx, head)
	if err != nil {
		return failTo(stderr, err)
	}
	if *asJSON {
		return writeContextJSON(stdout, stderr, rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "no cached context nodes")
		return record.ExitOK
	}
	fmt.Fprintln(stdout, "NODE\tPARAMS\tBASE_SHA\tBEHIND\tBYTES\tHITS\tPASS_THROUGH\tCOMPACTIONS")
	for _, row := range rows {
		params := row.ParamsHash
		if params == "" {
			params = "-"
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%d commits/%d lines\t%d\t%d\t%d\t%d\n", row.NodeID, params, row.BaseSHA, row.CommitsBehind, row.LinesBehind, row.Bytes, row.HitCount, row.PassThroughCount, row.CompactionCount)
	}
	return record.ExitOK
}

func contextShowFace(args []string, stdout, stderr io.Writer) int {
	fs, root, asJSON := contextFlags("show", "tillr-drain context show <node_id> [flags]", "Render the cached body plus its live delta for one Context DAG node.", "tillr-drain context show topic-overview --param 'topic=docs:design-pair:example'")
	params := multiParam{}
	fs.Var(&params, "param", "context parameter key=value (repeatable)")
	if err := fs.Parse(interspersedContextArgs(args)); err != nil {
		if contextHelp(fs, err, stdout) {
			return record.ExitOK
		}
		return failTo(stderr, drain.Usagef("%v", err))
	}
	if fs.NArg() != 1 {
		return failTo(stderr, drain.Usagef("context show needs <node_id>"))
	}
	if err := requireContextDAG(*root); err != nil {
		return failTo(stderr, err)
	}
	ctx := context.Background()
	head, err := contextdag.HeadSHA(ctx, *root)
	if err != nil {
		return failTo(stderr, err)
	}
	body, _, err := contextdag.NewStore(*root).Show(ctx, fs.Arg(0), params, head)
	if err != nil {
		return failTo(stderr, err)
	}
	if *asJSON {
		return writeContextJSON(stdout, stderr, map[string]any{"node": fs.Arg(0), "params": map[string]string(params), "head_sha": head, "body": body})
	}
	fmt.Fprint(stdout, body)
	if !strings.HasSuffix(body, "\n") {
		fmt.Fprintln(stdout)
	}
	return record.ExitOK
}

func contextQueryFace(args []string, stdout, stderr io.Writer) int {
	fs, root, asJSON := contextFlags("query", "tillr-drain context query <node_id> [flags]", "Resolve one Context DAG node through the same cache, delta and bundle path used by seats.", "tillr-drain context query topic-overview --param 'topic=docs:design-pair:example'")
	params := multiParam{}
	fs.Var(&params, "param", "context parameter key=value (repeatable)")
	if err := fs.Parse(interspersedContextArgs(args)); err != nil {
		if contextHelp(fs, err, stdout) {
			return record.ExitOK
		}
		return failTo(stderr, drain.Usagef("%v", err))
	}
	if fs.NArg() != 1 {
		return failTo(stderr, drain.Usagef("context query needs <node_id>"))
	}
	if err := requireContextDAG(*root); err != nil {
		return failTo(stderr, err)
	}
	ctx := context.Background()
	head, err := contextdag.HeadSHA(ctx, *root)
	if err != nil {
		return failTo(stderr, err)
	}
	bundle, err := contextdag.QueryNodeBundle(ctx, "classify", contextdag.RouteInput{RepoRoot: *root}, fs.Arg(0), params, head, head)
	if err != nil {
		return failTo(stderr, err)
	}
	if *asJSON {
		return writeContextJSON(stdout, stderr, map[string]any{"node": fs.Arg(0), "params": map[string]string(params), "head_sha": head, "body": bundle.Rendered})
	}
	fmt.Fprint(stdout, bundle.Rendered)
	if !strings.HasSuffix(bundle.Rendered, "\n") {
		fmt.Fprintln(stdout)
	}
	return record.ExitOK
}

func contextCompactFace(args []string, stdout, stderr io.Writer) int {
	fs, root, asJSON := contextFlags("compact", "tillr-drain context compact [<node_id>] [flags]", "Enqueue one Context DAG node, or every cached node, for compaction.", "tillr-drain context compact topic-overview --root /path/to/repo")
	params := multiParam{}
	fs.Var(&params, "param", "context parameter key=value (repeatable)")
	if err := fs.Parse(interspersedContextArgs(args)); err != nil {
		if contextHelp(fs, err, stdout) {
			return record.ExitOK
		}
		return failTo(stderr, drain.Usagef("%v", err))
	}
	if fs.NArg() > 1 {
		return failTo(stderr, drain.Usagef("context compact accepts at most one <node_id>"))
	}
	if err := requireContextDAG(*root); err != nil {
		return failTo(stderr, err)
	}
	ctx := context.Background()
	head, err := contextdag.HeadSHA(ctx, *root)
	if err != nil {
		return failTo(stderr, err)
	}
	store := contextdag.NewStore(*root)
	var results []contextdag.CompactResult
	if fs.NArg() == 1 {
		result, err := store.QueueCompaction(fs.Arg(0), params, head)
		if err != nil {
			return failTo(stderr, err)
		}
		results = []contextdag.CompactResult{result}
	} else {
		if len(params) > 0 {
			return failTo(stderr, drain.Usagef("--param requires one <node_id>"))
		}
		results, err = store.QueueAllCompaction(head)
		if err != nil {
			return failTo(stderr, err)
		}
	}
	if *asJSON {
		return writeContextJSON(stdout, stderr, results)
	}
	for _, result := range results {
		fmt.Fprintf(stdout, "queued compaction for %s at %s: %s\n", result.NodeID, result.HeadSHA, filepath.Base(result.Request))
	}
	if len(results) == 0 {
		fmt.Fprintln(stdout, "no cached context nodes")
	}
	return record.ExitOK
}

// interspersedContextArgs keeps the documented noun-first spelling working with
// flag.FlagSet, which otherwise stops parsing at the first node_id.
func interspersedContextArgs(args []string) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--root" || arg == "--param" {
			flags = append(flags, arg)
			if i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		if strings.HasPrefix(arg, "--root=") || strings.HasPrefix(arg, "--param=") || arg == "--json" || arg == "-h" || arg == "--help" {
			flags = append(flags, arg)
			continue
		}
		positional = append(positional, arg)
	}
	return append(flags, positional...)
}

type multiParam map[string]string

func (p *multiParam) String() string {
	keys := make([]string, 0, len(*p))
	for key := range *p {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out []string
	for _, key := range keys {
		out = append(out, key+"="+(*p)[key])
	}
	return strings.Join(out, ",")
}
func (p *multiParam) Set(raw string) error {
	key, value, ok := strings.Cut(raw, "=")
	if !ok || strings.TrimSpace(key) == "" {
		return fmt.Errorf("--param %q must be key=value", raw)
	}
	if *p == nil {
		*p = map[string]string{}
	}
	(*p)[strings.TrimSpace(key)] = value
	return nil
}

func writeContextJSON(stdout, stderr io.Writer, value any) int {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		fmt.Fprintf(stderr, "tillr-drain: encoding JSON: %v\n", err)
		return record.ExitExternal
	}
	return record.ExitOK
}

func failTo(w io.Writer, err error) int {
	fmt.Fprintf(w, "tillr-drain: %v\n", err)
	var unknown *contextdag.UnknownNodeError
	if errors.Is(err, contextdag.ErrInvalidQueryParams) || errors.Is(err, contextdag.ErrNodeNotCached) || errors.As(err, &unknown) {
		return record.ExitUsage
	}
	return drain.ExitCode(err)
}
