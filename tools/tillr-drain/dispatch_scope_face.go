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
	Unpaused    []string `json:"unpaused,omitempty"`
	Changed     bool     `json:"changed"`
	LoopPresent bool     `json:"loop_present"`
}

func splitCSVTargets(csv string) []string {
	var out []string
	for _, part := range strings.Split(csv, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func dispatchScopeFace(args []string) int {
	fs := newFlagSet("dispatch-scope")
	root := fs.String("root", ".", "the repository whose dispatch intake-source filter should be read or changed")
	path := fs.String("store", "", "the loop's store (default: <root>/.tillr/state.db)")
	interrupt := fs.Bool("interrupt", false, "run in interrupt-driven mode (pause unreferenced roadmap sync-design/sync-plan/sync-block items and slow-check-* drift items; run request, idea, comment, doc-triage, safety repairs, and their transitive dependency/descendant closure)")
	sourcesCSV := fs.String("sources", "", "comma-separated list of allowed intake_source doors")
	all := fs.Bool("all", false, "clear the dispatch_intake_sources filter so all doors dispatch")
	unpauseCSV := fs.String("unpause", "", "comma-separated list of item IDs or alert triage IDs to manually unpause without widening dispatch_intake_sources")
	repauseCSV := fs.String("repause", "", "comma-separated list of item IDs or alert triage IDs to remove from manual scope unpause")
	status := fs.Bool("status", false, "print the active dispatch intake-source filter")
	asJSON := fs.Bool("json", false, "emit the result as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	scopeMutations := 0
	if *interrupt {
		scopeMutations++
	}
	if setFlags["sources"] {
		scopeMutations++
	}
	if *all {
		scopeMutations++
	}
	if scopeMutations > 1 {
		return fail(drain.Usagef("dispatch-scope: --interrupt, --sources, and --all are mutually exclusive"))
	}
	if setFlags["unpause"] && setFlags["repause"] {
		return fail(drain.Usagef("dispatch-scope: --unpause and --repause are mutually exclusive"))
	}
	if *all && (setFlags["unpause"] || setFlags["repause"]) {
		return fail(drain.Usagef("dispatch-scope: --all cannot be combined with --unpause or --repause"))
	}
	mutations := scopeMutations
	if setFlags["unpause"] {
		mutations++
	}
	if setFlags["repause"] {
		mutations++
	}
	if *status && mutations > 0 {
		return fail(drain.Usagef("dispatch-scope: --status cannot be combined with --interrupt, --sources, --all, --unpause, or --repause"))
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
			if *interrupt || setFlags["sources"] {
				var target []string
				if *interrupt {
					target = append([]string(nil), runtimeconfig.InterruptIntakeSources...)
				} else {
					target = splitCSVTargets(*sourcesCSV)
					if len(target) == 0 {
						return fail(drain.Usagef("dispatch-scope: --sources requires at least one intake_source name"))
					}
				}
				c, err := runtimeconfig.Set(ctx, *path, runtimeconfig.DispatchIntakeSources, target, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = changed || c
			}
			if setFlags["unpause"] {
				targets := splitCSVTargets(*unpauseCSV)
				if len(targets) == 0 {
					return fail(drain.Usagef("dispatch-scope: --unpause requires at least one item or alert triage ID"))
				}
				c, err := runtimeconfig.UnpauseDispatchScopeTargets(ctx, *path, targets, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = changed || c
			}
			if setFlags["repause"] {
				targets := splitCSVTargets(*repauseCSV)
				if len(targets) == 0 {
					return fail(drain.Usagef("dispatch-scope: --repause requires at least one item or alert triage ID"))
				}
				c, err := runtimeconfig.RepauseDispatchScopeTargets(ctx, *path, targets, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = changed || c
			}
		}
	}

	current, err := runtimeconfig.ReadDispatchIntakeSources(ctx, *path)
	if err != nil {
		return fail(err)
	}
	unpaused, err := runtimeconfig.ReadDispatchScopeUnpaused(ctx, *path)
	if err != nil {
		return fail(err)
	}
	out := dispatchScopeOutput{
		Mode:        "all",
		Sources:     current,
		Unpaused:    unpaused,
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
	if len(out.Unpaused) > 0 {
		fmt.Printf("dispatch-scope: manually unpaused targets: %s\n", strings.Join(out.Unpaused, ", "))
	}
	return record.ExitOK
}
