package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr/record"
)

type dispatchScopeOutput struct {
	Mode        string   `json:"mode"`
	Sources     []string `json:"sources,omitempty"`
	Changed     bool     `json:"changed"`
	LoopPresent bool     `json:"loop_present"`
}

func dispatchScopeFace(args []string) int {
	fs := newFlagSet("dispatch-scope")
	root := fs.String("root", ".", "the repository whose dispatch intake-source filter should be read or changed")
	path := fs.String("store", "", "the loop's store (default: <root>/.tillr/state.db)")
	interrupt := fs.Bool("interrupt", false, "run in interrupt-driven mode (pause unreferenced roadmap sync-design/sync-plan/sync-block items and slow-check-* drift items; run request, idea, comment, doc-triage, safety repairs, and their transitive dependency/descendant closure)")
	sourcesCSV := fs.String("sources", "", "comma-separated list of allowed intake_source doors")
	all := fs.Bool("all", false, "clear the dispatch_intake_sources filter so all doors dispatch")
	status := fs.Bool("status", false, "print the active dispatch intake-source filter")
	asJSON := fs.Bool("json", false, "emit the result as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	mutations := 0
	if *interrupt {
		mutations++
	}
	if setFlags["sources"] {
		mutations++
	}
	if *all {
		mutations++
	}
	if mutations > 1 {
		return fail(drain.Usagef("dispatch-scope: --interrupt, --sources, and --all are mutually exclusive"))
	}
	if *status && mutations > 0 {
		return fail(drain.Usagef("dispatch-scope: --status cannot be combined with --interrupt, --sources, or --all"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}

	ctx := context.Background()
	at := time.Now().UTC()
	live, _ := drain.HasLiveLoop(ctx, *path, at)
	changed := false

	if mutations > 0 {
		operator, err := user.Current()
		if err != nil {
			return fail(err)
		}
		if *all {
			if _, statErr := os.Stat(*path); statErr == nil {
				cleared, err := runtimeconfig.Reset(ctx, *path, []string{runtimeconfig.DispatchIntakeSources}, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = len(cleared) > 0
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return fail(statErr)
			}
		} else {
			if _, statErr := os.Stat(*path); statErr != nil {
				return fail(fmt.Errorf("dispatch-scope: store %s: %w (initialize the store first with `tillr store init`)", *path, statErr))
			}
			var target []string
			if *interrupt {
				target = append([]string(nil), runtimeconfig.InterruptIntakeSources...)
			} else {
				for _, part := range strings.Split(*sourcesCSV, ",") {
					trimmed := strings.TrimSpace(part)
					if trimmed != "" {
						target = append(target, trimmed)
					}
				}
				if len(target) == 0 {
					return fail(drain.Usagef("dispatch-scope: --sources requires at least one intake_source name"))
				}
			}
			var err error
			changed, err = runtimeconfig.Set(ctx, *path, runtimeconfig.DispatchIntakeSources, target, operator.Username, at, live)
			if err != nil {
				return fail(err)
			}
		}
	}

	current, err := runtimeconfig.ReadDispatchIntakeSources(ctx, *path)
	if err != nil {
		return fail(err)
	}
	out := dispatchScopeOutput{
		Mode:        "all",
		Sources:     current,
		Changed:     changed,
		LoopPresent: live,
	}
	if len(current) > 0 {
		out.Mode = "scoped"
	}

	if *asJSON {
		raw, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return fail(err)
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}

	if out.Mode == "all" {
		fmt.Println("dispatch-scope: all intake sources enabled (no filter active)")
	} else {
		fmt.Printf("dispatch-scope: scoped to %s (safety repairs and dependency/descendant closure enabled)\n", strings.Join(out.Sources, ", "))
	}
	return record.ExitOK
}
