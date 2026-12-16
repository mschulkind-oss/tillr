package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

type dispatchScopeOutput struct {
	Mode     string                                   `json:"mode"`
	Sources  []string                                 `json:"sources,omitempty"`
	Rules    runtimeconfig.ResolvedDispatchScopeRules `json:"rules"`
	Roadmaps []string                                 `json:"roadmaps,omitempty"`
	// LinkedRoadmaps are the child roadmaps reached from Roadmaps through synced links.
	LinkedRoadmaps []string `json:"linked_roadmaps,omitempty"`
	Unpaused       []string `json:"unpaused,omitempty"`
	Changed        bool     `json:"changed"`
	LoopPresent    bool     `json:"loop_present"`
}

// repeatedFlag collects every occurrence of a repeatable string flag in order.
type repeatedFlag []string

func (f *repeatedFlag) String() string { return strings.Join(*f, ",") }

func (f *repeatedFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// normalizeRoadmapPath cleans a --roadmap path the way tillr-item sync records roadmap_file.
func normalizeRoadmapPath(given string) (string, error) {
	trimmed := strings.TrimSpace(given)
	if trimmed == "" {
		return "", drain.Usagef("dispatch-scope: --roadmap requires a roadmap path")
	}
	return filepath.ToSlash(filepath.Clean(trimmed)), nil
}

// linkedRoadmapsFor reads the synced roadmap links read-only and returns the roadmaps reached
// from roots that are not roots themselves, sorted. A missing store reaches nothing.
func linkedRoadmapsFor(ctx context.Context, storePath string, roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer s.Close()
	var links map[string][]string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		links, readErr = item.ReadRoadmapLinks(r)
		return readErr
	})
	if err != nil {
		return nil, err
	}
	var linked []string
	for roadmap := range planner.ExpandDispatchRoadmapSet(roots, links) {
		if !slices.Contains(roots, roadmap) {
			linked = append(linked, roadmap)
		}
	}
	sort.Strings(linked)
	return linked, nil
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
	requests := fs.Bool("requests", false, "run in requests-only mode (admit intake_source=request items, both express and ordinary, while pausing roadmap syncs and side doors)")
	onlyCSV := fs.String("only", "", "comma-separated list of item or alert triage IDs to run exclusively (sets sources to none, replaces unpaused pool, clears roadmap focus, defaults unset rules to false)")
	sourcesCSV := fs.String("sources", "", "comma-separated list of allowed intake_source doors, or 'none' for zero automatic doors")
	all := fs.Bool("all", false, "clear the dispatch_intake_sources filter, rules, and roadmap focus so all doors and roadmaps dispatch")
	var roadmapFlags repeatedFlag
	fs.Var(&roadmapFlags, "roadmap", "repeatable roadmap path: admit open items synced from it with their dependency/descendant closure, pausing other roadmaps (sources default to the interrupt doors when unset)")
	clearRoadmaps := fs.Bool("clear-roadmaps", false, "clear the roadmap focus so every roadmap's items dispatch again")
	unpauseCSV := fs.String("unpause", "", "comma-separated list of item IDs or alert triage IDs to manually unpause without widening dispatch_intake_sources")
	addCSV := fs.String("add", "", "alias for --unpause")
	repauseCSV := fs.String("repause", "", "comma-separated list of item IDs or alert triage IDs to remove from manual scope unpause")
	removeCSV := fs.String("remove", "", "alias for --repause")
	safetyRepairsFlag := fs.Bool("safety-repairs", true, "pool-entry rule: admit trunk safety repairs (fixer-*, defect-*, flaky-repair-*, remote-sync-*, release-stabilization)")
	depsFlag := fs.Bool("deps", true, "pool-entry rule: admit transitive upstream blocked_by/after dependencies of admitted items")
	splitsFlag := fs.Bool("splits", true, "pool-entry rule: admit split children of admitted parents")
	followupsFlag := fs.Bool("followups", true, "pool-entry rule: admit followup targets of admitted items")
	status := fs.Bool("status", false, "print the active dispatch scope filter and rules")
	asJSON := fs.Bool("json", false, "emit the result as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	hasRuleFlag := setFlags["safety-repairs"] || setFlags["deps"] || setFlags["splits"] || setFlags["followups"]
	hasAdd := setFlags["unpause"] || setFlags["add"]
	hasRemove := setFlags["repause"] || setFlags["remove"]

	if setFlags["unpause"] && setFlags["add"] {
		return fail(drain.Usagef("dispatch-scope: --unpause and --add are aliases; pass only one"))
	}
	if setFlags["repause"] && setFlags["remove"] {
		return fail(drain.Usagef("dispatch-scope: --repause and --remove are aliases; pass only one"))
	}

	scopeMutations := 0
	if *interrupt {
		scopeMutations++
	}
	if *requests {
		scopeMutations++
	}
	if setFlags["only"] {
		scopeMutations++
	}
	if setFlags["sources"] {
		scopeMutations++
	}
	if *all {
		scopeMutations++
	}
	if scopeMutations > 1 {
		return fail(drain.Usagef("dispatch-scope: --interrupt, --requests, --only, --sources, and --all are mutually exclusive"))
	}
	if hasAdd && hasRemove {
		return fail(drain.Usagef("dispatch-scope: --unpause/--add and --repause/--remove are mutually exclusive"))
	}
	if *all && (hasAdd || hasRemove || setFlags["roadmap"] || *clearRoadmaps || hasRuleFlag) {
		return fail(drain.Usagef("dispatch-scope: --all cannot be combined with --unpause/--add, --repause/--remove, --roadmap, --clear-roadmaps, or rule flags"))
	}
	if setFlags["only"] && (hasAdd || hasRemove || setFlags["roadmap"]) {
		return fail(drain.Usagef("dispatch-scope: --only cannot be combined with --unpause/--add, --repause/--remove, or --roadmap"))
	}
	if setFlags["roadmap"] && *clearRoadmaps {
		return fail(drain.Usagef("dispatch-scope: --roadmap and --clear-roadmaps are mutually exclusive"))
	}
	mutations := scopeMutations
	if hasAdd {
		mutations++
	}
	if hasRemove {
		mutations++
	}
	if setFlags["roadmap"] || *clearRoadmaps {
		mutations++
	}
	if hasRuleFlag {
		mutations++
	}
	if *status && mutations > 0 {
		return fail(drain.Usagef("dispatch-scope: --status cannot be combined with mutation flags"))
	}
	var roadmapTargets []string
	for _, given := range roadmapFlags {
		roadmap, err := normalizeRoadmapPath(given)
		if err != nil {
			return fail(err)
		}
		if !slices.Contains(roadmapTargets, roadmap) {
			roadmapTargets = append(roadmapTargets, roadmap)
		}
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}

	ctx := context.Background()
	at := time.Now().UTC()
	live, _ := drain.HasLiveLoop(ctx, *path, at)
	changed := false

	applyExplicitRuleFlags := func(cfg *runtimeconfig.DispatchScopeRulesConfig) *runtimeconfig.DispatchScopeRulesConfig {
		if cfg == nil {
			cfg = &runtimeconfig.DispatchScopeRulesConfig{}
		}
		if setFlags["safety-repairs"] {
			v := *safetyRepairsFlag
			cfg.SafetyRepairs = &v
		}
		if setFlags["deps"] {
			v := *depsFlag
			cfg.UpstreamDeps = &v
		}
		if setFlags["splits"] {
			v := *splitsFlag
			cfg.SplitChildren = &v
		}
		if setFlags["followups"] {
			v := *followupsFlag
			cfg.Followups = &v
		}
		return cfg
	}

	if mutations > 0 {
		operator, err := user.Current()
		if err != nil {
			return fail(err)
		}
		if *all {
			if _, statErr := os.Stat(*path); statErr == nil {
				cleared, err := runtimeconfig.Reset(ctx, *path, runtimeconfig.Groups["dispatch"], operator.Username, at, live)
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
			zeroDoorsMode := false
			if *interrupt || *requests || setFlags["sources"] || setFlags["only"] {
				var target []string
				switch {
				case *interrupt:
					target = append([]string(nil), runtimeconfig.InterruptIntakeSources...)
				case *requests:
					target = append([]string(nil), runtimeconfig.RequestIntakeSources...)
				case setFlags["only"]:
					onlyTargets := splitCSVTargets(*onlyCSV)
					if len(onlyTargets) == 0 {
						return fail(drain.Usagef("dispatch-scope: --only requires at least one item or alert triage ID"))
					}
					target = []string{}
					zeroDoorsMode = true
					c, err := runtimeconfig.SetDispatchScopeUnpaused(ctx, *path, onlyTargets, operator.Username, at, live)
					if err != nil {
						return fail(err)
					}
					changed = changed || c
					cleared, err := runtimeconfig.Reset(ctx, *path, []string{runtimeconfig.DispatchRoadmapFocus}, operator.Username, at, live)
					if err != nil {
						return fail(err)
					}
					changed = changed || len(cleared) > 0
				default:
					rawSources := splitCSVTargets(*sourcesCSV)
					if len(rawSources) == 0 {
						return fail(drain.Usagef("dispatch-scope: --sources requires at least one intake_source name or 'none'"))
					}
					if len(rawSources) == 1 && strings.EqualFold(rawSources[0], "none") {
						target = []string{}
						zeroDoorsMode = true
					} else {
						for _, s := range rawSources {
							if strings.EqualFold(s, "none") {
								return fail(drain.Usagef("dispatch-scope: 'none' cannot be combined with other intake_source names"))
							}
						}
						target = rawSources
					}
				}
				c, err := runtimeconfig.Set(ctx, *path, runtimeconfig.DispatchIntakeSources, target, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = changed || c

				if zeroDoorsMode {
					fl := false
					cfg := &runtimeconfig.DispatchScopeRulesConfig{
						SafetyRepairs: &fl,
						UpstreamDeps:  &fl,
						SplitChildren: &fl,
						Followups:     &fl,
					}
					cfg = applyExplicitRuleFlags(cfg)
					rc, err := runtimeconfig.Set(ctx, *path, runtimeconfig.DispatchScopeRules, cfg, operator.Username, at, live)
					if err != nil {
						return fail(err)
					}
					changed = changed || rc
				} else if hasRuleFlag {
					tr := true
					cfg := &runtimeconfig.DispatchScopeRulesConfig{
						SafetyRepairs: &tr,
						UpstreamDeps:  &tr,
						SplitChildren: &tr,
						Followups:     &tr,
					}
					cfg = applyExplicitRuleFlags(cfg)
					rc, err := runtimeconfig.Set(ctx, *path, runtimeconfig.DispatchScopeRules, cfg, operator.Username, at, live)
					if err != nil {
						return fail(err)
					}
					changed = changed || rc
				} else {
					cleared, err := runtimeconfig.Reset(ctx, *path, []string{runtimeconfig.DispatchScopeRules}, operator.Username, at, live)
					if err != nil {
						return fail(err)
					}
					changed = changed || len(cleared) > 0
				}
			} else if hasRuleFlag {
				existing, err := runtimeconfig.ReadDispatchScopeRules(ctx, *path)
				if err != nil {
					return fail(err)
				}
				cfg := applyExplicitRuleFlags(existing)
				rc, err := runtimeconfig.Set(ctx, *path, runtimeconfig.DispatchScopeRules, cfg, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = changed || rc
			}
			if hasAdd {
				rawAdd := *unpauseCSV
				if setFlags["add"] {
					rawAdd = *addCSV
				}
				targets := splitCSVTargets(rawAdd)
				if len(targets) == 0 {
					return fail(drain.Usagef("dispatch-scope: --unpause/--add requires at least one item or alert triage ID"))
				}
				c, err := runtimeconfig.UnpauseDispatchScopeTargets(ctx, *path, targets, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = changed || c
			}
			if hasRemove {
				rawRemove := *repauseCSV
				if setFlags["remove"] {
					rawRemove = *removeCSV
				}
				targets := splitCSVTargets(rawRemove)
				if len(targets) == 0 {
					return fail(drain.Usagef("dispatch-scope: --repause/--remove requires at least one item or alert triage ID"))
				}
				c, err := runtimeconfig.RepauseDispatchScopeTargets(ctx, *path, targets, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = changed || c
			}
			if setFlags["roadmap"] {
				c, err := runtimeconfig.Set(ctx, *path, runtimeconfig.DispatchRoadmapFocus, roadmapTargets, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = changed || c
			}
			if *clearRoadmaps {
				cleared, err := runtimeconfig.Reset(ctx, *path, []string{runtimeconfig.DispatchRoadmapFocus}, operator.Username, at, live)
				if err != nil {
					return fail(err)
				}
				changed = changed || len(cleared) > 0
			}
		}
	}

	current, sourcesSet, err := runtimeconfig.ReadDispatchIntakeSourcesPresence(ctx, *path)
	if err != nil {
		return fail(err)
	}
	roadmaps, err := runtimeconfig.ReadDispatchRoadmapFocus(ctx, *path)
	if err != nil {
		return fail(err)
	}
	storedRules, err := runtimeconfig.ReadDispatchScopeRules(ctx, *path)
	if err != nil {
		return fail(err)
	}
	unpaused, err := runtimeconfig.ReadDispatchScopeUnpaused(ctx, *path)
	if err != nil {
		return fail(err)
	}
	linked, err := linkedRoadmapsFor(ctx, *path, roadmaps)
	if err != nil {
		return fail(err)
	}
	active, effective, rules := runtimeconfig.EffectiveDispatchScope(current, sourcesSet, roadmaps, storedRules)
	mode := "all"
	if active {
		if len(effective) == 0 && len(roadmaps) == 0 {
			mode = "only"
		} else {
			mode = "scoped"
		}
	}
	out := dispatchScopeOutput{
		Mode:           mode,
		Sources:        effective,
		Rules:          rules,
		Roadmaps:       roadmaps,
		LinkedRoadmaps: linked,
		Unpaused:       unpaused,
		Changed:        changed,
		LoopPresent:    live,
	}

	if *asJSON {
		raw, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return fail(err)
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}

	switch out.Mode {
	case "all":
		fmt.Println("dispatch-scope: all intake sources enabled (no filter active)")
	case "only":
		fmt.Printf("dispatch-scope: explicit pool only (no automatic doors; rules: safety-repairs=%v deps=%v splits=%v followups=%v)\n",
			rules.SafetyRepairs, rules.UpstreamDeps, rules.SplitChildren, rules.Followups)
	default:
		fmt.Printf("dispatch-scope: scoped to %s (rules: safety-repairs=%v deps=%v splits=%v followups=%v)\n",
			strings.Join(out.Sources, ", "), rules.SafetyRepairs, rules.UpstreamDeps, rules.SplitChildren, rules.Followups)
	}
	if len(out.Roadmaps) > 0 {
		fmt.Printf("dispatch-scope: roadmap focus: %s (other roadmaps paused)\n", strings.Join(out.Roadmaps, ", "))
	}
	if len(out.LinkedRoadmaps) > 0 {
		fmt.Printf("dispatch-scope: linked child roadmaps: %s\n", strings.Join(out.LinkedRoadmaps, ", "))
	}
	if len(out.Unpaused) > 0 {
		fmt.Printf("dispatch-scope: manually unpaused targets: %s\n", strings.Join(out.Unpaused, ", "))
	}
	return record.ExitOK
}
