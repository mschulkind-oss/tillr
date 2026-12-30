package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mschulkind-oss/tillr/tools/statemap/verify"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("statemap-repo-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootFlag := fs.String("root", "", "repository or project root directory")
	configFlag := fs.String("config", "", "path to .statemap.json manifest file")
	mdDir := fs.String("md-dir", "", "default directory for exported Markdown files")
	goFile := fs.String("go-file", "", "default filename for generated Go files (default zz_generated_transitions.go)")
	asJSON := fs.Bool("json", false, "emit structured JSON verification output")
	liveness := fs.Bool("liveness", false, "require bounded retries or monotonic input witnesses on wait or lock cycles (SM010)")
	liveConsumers := fs.Bool("live-consumers", false, "require production ingress for state-changing edges of opted-in specs")
	strictEnrollment := fs.Bool("strict-enrollment", false, "require every non-storage machine to be strict or listed as a legacy router")
	var excludes stringList
	fs.Var(&excludes, "exclude", "spec path prefix or glob to exclude (repeatable)")

	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true, "liveness": true, "live-consumers": true, "strict-enrollment": true})); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, "usage: statemap-repo-check [--root <dir>] [--config <file>] [--md-dir <dir>] [--go-file <name>] [--exclude <prefix>] [--liveness] [--live-consumers] [--strict-enrollment] [--json] [repo-root]")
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
		Root:             root,
		StrictEnrollment: *strictEnrollment,
		ConfigPath:       *configFlag,
		Liveness:         *liveness,
		LiveConsumers:    *liveConsumers,
		Exclude:          excludes,
		MDDir:            *mdDir,
		GoFile:           *goFile,
	})
	if err != nil {
		fmt.Fprintf(stderr, "statemap: could not judge: %v\n", err)
		return 4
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
			fmt.Fprintf(stdout, "statemap: %s\n", f.String())
		}
	}
	if !res.OK {
		return 1
	}
	return 0
}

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
