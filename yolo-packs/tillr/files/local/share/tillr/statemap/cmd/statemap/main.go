package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/codegen"
	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
	"github.com/mschulkind-oss/tillr/tools/statemap/verify"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "check":
		return runCheck(rest, stdout, stderr)
	case "export":
		return runExport(rest, stdout, stderr)
	case "gen":
		return runGen(rest, stdout, stderr)
	case "verify":
		return runVerify(rest, stdout, stderr)
	case "docs":
		return runDocs(rest, stdout, stderr)
	case "__schema":
		return runSchema(rest, stdout, stderr)
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "statemap: unknown subcommand %q\n", sub)
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: statemap <check|export|gen|verify> [flags] [<spec>]")
	fmt.Fprintln(w, "  statemap check <spec> [--liveness] [--json]")
	fmt.Fprintln(w, "  statemap export <--md|--json> <spec> [--template <file>] [--out <file>] [--check]")
	fmt.Fprintln(w, "  statemap export --html [--root <dir>] [--overlay <file>] --out <file> [--check] [<spec>]")
	fmt.Fprintln(w, "  statemap gen --go <spec> [--pkg <pkg>] [--prefix <name>] [--out <file>] [--check]")
	fmt.Fprintln(w, "  statemap gen --sql <spec> [--out <file>] [--check]")
	fmt.Fprintln(w, "  statemap verify [--root <dir>] [--config <file>] [--md-dir <dir>] [--go-file <name>] [--exclude <prefix>] [--liveness] [--json] [repo-root]")
}

func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "emit structured JSON diagnostics")
	liveness := fs.Bool("liveness", false, "require bounded retries or monotonic input witnesses on wait or lock cycles (SM010)")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true, "liveness": true})); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: statemap check <spec> [--liveness] [--json]")
		return 2
	}
	specPath := fs.Arg(0)
	m, err := spec.ParseFile(specPath)
	if err != nil {
		if *asJSON {
			out := map[string]any{
				"ok":    false,
				"error": err.Error(),
			}
			_ = json.NewEncoder(stdout).Encode(out)
		} else {
			fmt.Fprintln(stderr, err.Error())
		}
		return 1
	}

	res := check.CheckWithOptions(m, check.Options{Liveness: *liveness})
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	} else {
		for _, d := range res.Diagnostics {
			fmt.Fprintln(stderr, d.String())
		}
	}
	if !res.OK {
		return 1
	}
	return 0
}

func runExport(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	md := fs.Bool("md", false, "export Markdown + Mermaid diagram")
	asJSON := fs.Bool("json", false, "export deterministic JSON AST")
	tmplPath := fs.String("template", "", "optional Go text/template override")
	outPath := fs.String("out", "", "output file path (default stdout)")
	checkOnly := fs.Bool("check", false, "verify --out matches generated output")
	htmlFlag := fs.Bool("html", false, "export one self-contained offline HTML atlas")
	rootFlag := fs.String("root", "", "repository root for --html canonical export (default: git top-level)")
	overlayPath := fs.String("overlay", "", "optional read-only snapshot overlay for --html")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"md": true, "json": true, "check": true, "html": true})); err != nil {
		return 2
	}
	if *htmlFlag {
		return runExportHTML(fs.Args(), *md || *asJSON || *tmplPath != "", *rootFlag, *overlayPath, *outPath, *checkOnly, stdout, stderr)
	}
	if *rootFlag != "" || *overlayPath != "" {
		fmt.Fprintln(stderr, "statemap export: --root and --overlay require --html")
		return 2
	}
	if (*md == *asJSON) || fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: statemap export <--md|--json|--html> [<spec>] [--template <file>] [--out <file>] [--check]")
		return 2
	}
	if *asJSON && *tmplPath != "" {
		fmt.Fprintln(stderr, "statemap export: --template cannot be used with --json")
		return 2
	}
	if *checkOnly && *outPath == "" {
		fmt.Fprintln(stderr, "statemap export: --check requires --out <file>")
		return 2
	}
	specPath := fs.Arg(0)
	m, err := spec.ParseFile(specPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var rendered []byte
	if *asJSON {
		rendered, err = export.RenderJSON(m)
	} else {
		rendered, err = export.RenderMarkdown(m, export.Options{TemplatePath: *tmplPath})
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *checkOnly {
		if err := export.CheckDrift(*outPath, rendered); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if *outPath == "" {
		if _, err := stdout.Write(rendered); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return 0
	}
	if err := writeFileAtomically(*outPath, rendered); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

// runExportHTML renders the atlas for one spec file (local mode) or for the
// canonical repository set (repository mode). Overlays are validated before any
// output is written, so invalid input never replaces an existing file.
func runExportHTML(positional []string, otherFormat bool, root, overlayPath, outPath string, checkOnly bool, stdout, stderr io.Writer) int {
	if otherFormat {
		fmt.Fprintln(stderr, "statemap export: --html cannot be combined with --md, --json or --template")
		return 2
	}
	if outPath == "" {
		fmt.Fprintln(stderr, "statemap export: --html requires --out <file>")
		return 2
	}
	if len(positional) > 1 || (len(positional) == 1 && root != "") {
		fmt.Fprintln(stderr, "usage: statemap export --html [--root <dir>] [--overlay <file>] --out <file> [--check] [<spec>]")
		return 2
	}
	var machines []*spec.Machine
	if len(positional) == 1 {
		m, err := spec.ParseFile(positional[0])
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		machines = []*spec.Machine{m}
	} else {
		var err error
		machines, err = verify.LoadCanonical(root, "", nil)
		if err != nil {
			fmt.Fprintf(stderr, "statemap export: %v\n", err)
			return 1
		}
	}
	var ov *export.Overlay
	if overlayPath != "" {
		f, err := os.Open(overlayPath)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		ov, err = export.ParseOverlay(f, machines)
		f.Close()
		if err != nil {
			fmt.Fprintf(stderr, "statemap export: overlay rejected: %v\n", err)
			return 1
		}
	}
	rendered, err := export.RenderHTML(machines, ov)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if checkOnly {
		if err := export.CheckDrift(outPath, rendered); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if err := writeFileAtomically(outPath, rendered); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

func runGen(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	goFlag := fs.Bool("go", false, "generate Go Handlers interface, Step() router, or storage Declaration")
	sqlFlag := fs.Bool("sql", false, "generate SQLite CHECK and RAISE(ABORT) trigger DDL")
	pkg := fs.String("pkg", "", "target Go package name")
	prefix := fs.String("prefix", "", "optional Go symbol prefix (valid only with --go)")
	outPath := fs.String("out", "", "output file path (default stdout)")
	checkOnly := fs.Bool("check", false, "verify --out matches generated output")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"go": true, "sql": true, "check": true})); err != nil {
		return 2
	}
	if (*goFlag == *sqlFlag) || fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: statemap gen <--go|--sql> <spec> [--pkg <pkg>] [--prefix <name>] [--out <file>] [--check]")
		return 2
	}
	if *sqlFlag && *prefix != "" {
		fmt.Fprintln(stderr, "statemap gen: --prefix is valid only with --go")
		return 2
	}
	if *checkOnly && *outPath == "" {
		fmt.Fprintln(stderr, "statemap gen: --check requires --out <file>")
		return 2
	}
	specPath := fs.Arg(0)
	m, err := spec.ParseFile(specPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var generated []byte
	if *sqlFlag {
		generated, err = codegen.GenerateSQL(m)
	} else {
		generated, err = codegen.GenerateGo(m, codegen.Options{Package: *pkg, Prefix: *prefix})
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *checkOnly {
		if err := codegen.CheckDrift(*outPath, generated); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if *outPath == "" {
		if _, err := stdout.Write(generated); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return 0
	}
	if err := writeFileAtomically(*outPath, generated); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

func writeFileAtomically(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	committed = true
	return nil
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func runVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootFlag := fs.String("root", "", "repository or project root directory")
	configFlag := fs.String("config", "", "path to .statemap.json manifest file")
	mdDir := fs.String("md-dir", "", "default directory for exported Markdown files")
	goFile := fs.String("go-file", "", "default filename for generated Go files (default zz_generated_transitions.go)")
	asJSON := fs.Bool("json", false, "emit structured JSON verification output")
	liveness := fs.Bool("liveness", false, "require bounded retries or monotonic input witnesses on wait or lock cycles (SM010)")
	var excludes stringList
	fs.Var(&excludes, "exclude", "spec path prefix or glob to exclude (repeatable)")

	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true, "liveness": true})); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, "usage: statemap verify [--root <dir>] [--config <file>] [--md-dir <dir>] [--go-file <name>] [--exclude <prefix>] [--liveness] [--json] [repo-root]")
		return 2
	}

	root := *rootFlag
	if root == "" && fs.NArg() == 1 {
		root = fs.Arg(0)
	}
	if root == "" {
		root = verify.ResolveRoot("")
	}

	res, err := verify.Run(verify.Options{
		Root:       root,
		ConfigPath: *configFlag,
		Liveness:   *liveness,
		Exclude:    excludes,
		MDDir:      *mdDir,
		GoFile:     *goFile,
	})
	if err != nil {
		fmt.Fprintf(stderr, "statemap verify: %v\n", err)
		return 2
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	} else {
		for _, f := range res.Findings {
			fmt.Fprintf(stderr, "statemap: %s\n", f.String())
		}
	}
	if !res.OK {
		return 1
	}
	return 0
}

// reorderFlags moves flags before positional arguments so callers can pass
// flags either before or after <spec> (e.g. "statemap check foo.sm --json"
// or "statemap export --md foo.sm --out bar.md --check").
func reorderFlags(args []string, boolFlags map[string]bool) []string {
	var flags []string
	var positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			name := strings.TrimLeft(arg, "-")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				flags = append(flags, arg)
				continue
			}
			flags = append(flags, arg)
			if !boolFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			positionals = append(positionals, arg)
		}
	}
	return append(flags, positionals...)
}
