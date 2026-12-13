// Command tillr-bridge supervises tracker adapters implementing the
// ticket.adapter.* CLI/JSON contract (D-ETB2, D-ETB9).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/conformance"
	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/store"
)

func main() {
	defer store.FlushSQLiteTraceAtExit()
	code := run(os.Args[1:], os.Stdout, os.Stderr, os.LookupEnv)
	store.FlushSQLiteTraceAtExit()
	os.Exit(code)
}

func run(args []string, stdout, stderr io.Writer, lookupEnv func(string) (string, bool)) int {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "-h" || args[0] == "--help")) {
		printUsage(stdout)
		if len(args) == 0 {
			return contract.ExitUsage
		}
		return contract.ExitOK
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(stdout, buildstamp.Read().String())
		return contract.ExitOK
	}

	sub, rest := args[0], args[1:]
	switch sub {
	case "doctor":
		return runDoctor(rest, stdout, stderr, lookupEnv)
	case "test-adapter":
		return runTestAdapter(rest, stdout, stderr, lookupEnv)
	case "sync":
		return runSync(rest, stdout, stderr, lookupEnv)
	case "watch":
		return runWatch(rest, stdout, stderr, lookupEnv)
	case "origin-watch":
		return runOriginWatch(rest, stdout, stderr, lookupEnv)
	case "roadmap-sync":
		return runRoadmapSync(rest, stdout, stderr, lookupEnv)
	default:
		fmt.Fprintf(stderr, "tillr-bridge: unknown subcommand %q\n", sub)
		printUsage(stderr)
		return contract.ExitUsage
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "tillr-bridge: doctor | test-adapter | sync | watch | origin-watch | roadmap-sync")
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func runTestAdapter(args []string, stdout, stderr io.Writer, lookupEnv func(string) (string, bool)) int {
	fs := flag.NewFlagSet("test-adapter", flag.ContinueOnError)
	fs.SetOutput(stderr)
	adapterFlag := fs.String("adapter", "", "adapter command or executable path")
	var adapterArgs stringSliceFlag
	fs.Var(&adapterArgs, "adapter-arg", "additional argument passed to adapter (repeatable)")
	configFlag := fs.String("config", "{}", "adapter config JSON object or @path")
	actorFlag := fs.String("actor", "project:tillr/agent", "actor identity")
	var envRefs stringSliceFlag
	fs.Var(&envRefs, "env-ref", "environment variable name forwarded to adapter (repeatable)")
	targetProjFlag := fs.String("target-project", "", "target_project for file operation")
	expiredCursorFlag := fs.String("expired-cursor", "", "cursor value that triggers cursor_expired on watch")
	timeoutFlag := fs.Int("timeout", 30, "unary operation timeout in seconds")
	jsonFlag := fs.Bool("json", false, "emit JSON conformance report")

	if err := fs.Parse(args); err != nil {
		return contract.ExitUsage
	}
	if strings.TrimSpace(*adapterFlag) == "" {
		fmt.Fprintln(stderr, "tillr-bridge test-adapter: --adapter is required")
		return contract.ExitUsage
	}

	argv := buildArgv(*adapterFlag, adapterArgs, fs.Args())
	cfgMap, err := parseConfigJSON(*configFlag)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge test-adapter: invalid --config: %v\n", err)
		return contract.ExitUsage
	}

	timeout := time.Duration(*timeoutFlag) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	rep, err := conformance.Run(context.Background(), conformance.Options{
		Argv:          argv,
		EnvRefs:       envRefs,
		Config:        cfgMap,
		Actor:         *actorFlag,
		TargetProject: *targetProjFlag,
		ExpiredCursor: *expiredCursorFlag,
		UnaryTimeout:  timeout,
		LookupEnv:     lookupEnv,
	})
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge test-adapter: %v\n", err)
		return contract.ExitUsage
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		fmt.Fprintf(stdout, "adapter: %s@%s\n", rep.AdapterName, rep.AdapterVersion)
		for _, c := range rep.Checks {
			state := "ok"
			if c.Skipped {
				state = "skip"
			} else if !c.Passed {
				state = "FAIL"
			}
			fmt.Fprintf(stdout, "  %-5s %-26s %s\n", state, c.Name, c.Detail)
		}
	}

	if !rep.Passed {
		return contract.ExitNegative
	}
	return contract.ExitOK
}

func buildArgv(adapter string, extraArgs, positional []string) []string {
	var argv []string
	if len(extraArgs) == 0 && strings.Contains(adapter, " ") {
		if _, err := os.Stat(adapter); err != nil {
			argv = strings.Fields(adapter)
		}
	}
	if len(argv) == 0 {
		argv = []string{adapter}
	}
	argv = append(argv, extraArgs...)
	argv = append(argv, positional...)
	return argv
}

func parseConfigJSON(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}, nil
	}
	var data []byte
	if strings.HasPrefix(trimmed, "@") {
		p := strings.TrimPrefix(trimmed, "@")
		var err error
		data, err = os.ReadFile(p)
		if err != nil {
			return nil, err
		}
	} else {
		data = []byte(trimmed)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}
