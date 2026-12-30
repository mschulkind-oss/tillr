package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

// selectHeavyDeclarations selects the full heavy tree set even on an empty diff.
// Fingerprint memory, not diff selection, decides which of these actually executes.
func selectHeavyDeclarations(reg *Registry, only string) error {
	selected := []Declaration{}
	for _, check := range reg.Declarations {
		if check.Scope == "tree" && check.Tier == "heavy" && (only == "" || check.ID == only) {
			check.Forced = "heavy-tree"
			selected = append(selected, check)
		}
	}
	if only != "" && len(selected) != 1 {
		return externalf("heavy check %q is not declared at this revision", only)
	}
	reg.Declarations = selected
	reg.InProcess = nil
	return nil
}

func selectLiveDeclaration(reg *Registry, only string) error {
	selected := []Declaration{}
	for _, check := range reg.Declarations {
		if check.Scope == "tree" && check.Tier == "live" && check.ID == only {
			check.Forced = "live-tree"
			selected = append(selected, check)
		}
	}
	if len(selected) != 1 {
		return externalf("live check %q is not declared at this revision", only)
	}
	reg.Declarations = selected
	reg.InProcess = nil
	return nil
}

func selectFocusedDeclaration(reg *Registry, id string, fastTree, distinctRange bool) error {
	for _, check := range reg.Declarations {
		if check.ID != id {
			continue
		}
		if fastTree && check.Scope == "tree" && check.Tier == "fast" {
			check.Forced = "fast-tree"
		} else if !fastTree && check.Scope == "change" {
			if !distinctRange {
				return externalf("change check %q needs distinct base and head commits", id)
			}
			check.Forced = "focused-change"
		} else {
			break
		}
		reg.Declarations = []Declaration{check}
		return nil
	}
	return externalf("focused check %q is not declared in the selected scope and tier", id)
}

// readsChanged compares declared reads (not writes or selection triggers) to the
// candidate. A dynamic read is the set of paths matched by the declaration's selects.
func readsChanged(check Declaration, paths []string, root string) (bool, error) {
	var reads []string
	var patterns []Pattern
	for _, read := range check.Watches {
		if read.Paths {
			selected, err := selectedPaths(check.Selects, paths, root)
			if err != nil {
				return false, err
			}
			if len(selected) != 0 {
				return true, nil
			}
			continue
		}
		if read.Path != "" {
			reads = append(reads, read.Path)
		} else {
			patterns = append(patterns, read)
		}
	}
	for _, path := range paths {
		if len(reads) != 0 && coversPath(reads, path) {
			return true, nil
		}
		for _, pattern := range patterns {
			matched, err := pattern.Matches(path, root)
			if err != nil {
				return false, err
			}
			if matched {
				return true, nil
			}
		}
	}
	return false, nil
}

// Only the shipped wrapper uses tillr's Go input selector. A repository can
// reuse the check ID for a command that reads entirely different inputs.
func isBuiltinGoAffected(check Declaration) bool {
	const wrapper = `if command -v tillr-gate >/dev/null 2>&1; then ` +
		`exec tillr-gate go-affected --root "$PWD" --base "$1" --head "$2" --shared-verdicts --landlock; ` +
		`else exec go run -C tools/tillr-gate . go-affected --root "$PWD" --base "$1" --head "$2" --shared-verdicts --landlock; fi`
	return check.ID == "go-affected" && check.Scope == "change" &&
		slices.Equal(check.Command, []string{"sh", "-c", wrapper, "go-affected"})
}

// checksFace judges declaration-file change checks using only the caller's range.
// The adapter can include fast tree declarations in the same verdict; heavy tree
// checks remain the responsibility of the heavy runner.
func checksFace(args []string) int {
	started := time.Now()
	flags := flag.NewFlagSet("checks", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	base := flags.String("base", "", "base commit (required unless --live is set)")
	head := flags.String("head", "", "head commit (required)")
	root := flags.String("worktree", ".", "checkout containing the change")
	directory := flags.String("checks", "", "declaration directory (defaults to [gate] checks_dir in .tillr.toml, or tools/gate/checks)")
	fastTree := flags.Bool("fast-tree", false, "include fast tree declarations alongside change checks")
	scopeToChange := flags.Bool("scope-to-change", false, "skip checks whose declared reads are disjoint from the change")
	heavyTree := flags.Bool("heavy-tree", false, "judge every heavy tree declaration, without change or fast checks")
	live := flags.Bool("live", false, "judge one declared tier: live check named by --only, without change, fast, or heavy checks")
	offer := flags.Bool("offer", false, "judge all fast-tier checks (cheap pre-verify set)")
	only := flags.String("only", "", "judge exactly one change check, or one tree check matching --fast-tree, --heavy-tree or --live")
	logs := flags.String("logs", "", "check log directory (required)")
	var proveDisabled stringList
	flags.Var(&proveDisabled, "prove-disabled", "check id to run even if listed in [gate] disabled_tests (repeatable)")
	treeOverrun := flags.String("tree-overrun", TreeOverrunKeep, "keep a working check's own verdict; only keep is supported")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintf(out, "Usage of checks:\n")
		flags.PrintDefaults()
		fmt.Fprint(out, `
Check declaration JSON schema (<checks_dir>/*.json):
  Required fields:
    id          string    unique check identifier (e.g. "go-test")
    label       string    short human-readable label
    command     []string  argv to run in the worktree (e.g. ["go", "test", "./..."])
    scope       string    "change" or "tree"
    tier        string    "fast", "heavy", or "live"
    budget_ms   int       target duration budget in milliseconds (> 0)
    timeout_ms  int       hard wall-clock cap in milliseconds (required when tier is "heavy")
    reads       []string  repo-relative path prefixes read by the check (empty = whole tree)
  Optional fields:
    offer                 bool      include in --offer pre-verify set (fast tier, budget_ms <= 10000)
    environment           string    live-check environment name (required when tier is "live")
    unavailable_exit_code int       exit code meaning live environment unavailable
    lane_gate_selects     []string  paths that select this check for lane-gate
    tools, needs          []string  required tool binaries / check dependencies
    outside_inputs        []string  declared external inputs
    remember              bool      cache tree verdict across identical trees
    writes                []string  declared write paths for exclusivity
    exclusive             bool      run exclusively without concurrent checks
`)
	}
	if code, answered := parseFlags(flags, args); answered {
		return code
	}
	if *offer && *fastTree {
		fmt.Fprintln(os.Stderr, "tillr-gate checks: --offer and --fast-tree are mutually exclusive")
		return record.ExitUsage
	}
	if *offer && *heavyTree {
		fmt.Fprintln(os.Stderr, "tillr-gate checks: --offer and --heavy-tree are mutually exclusive")
		return record.ExitUsage
	}
	if *offer && *live {
		fmt.Fprintln(os.Stderr, "tillr-gate checks: --offer and --live are mutually exclusive")
		return record.ExitUsage
	}
	options, err := treeOverrunFlag(*treeOverrun)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tillr-gate checks:", err)
		return record.ExitUsage
	}
	options.ProveDisabled = proveDisabled
	options.measureLanding = (*fastTree || *offer) && os.Getenv("TILLR_FAST_TREE_TIMING") == "1"
	if *live {
		if *heavyTree {
			fmt.Fprintln(os.Stderr, "tillr-gate checks: --live and --heavy-tree are mutually exclusive")
			return record.ExitUsage
		}
		if *fastTree {
			fmt.Fprintln(os.Stderr, "tillr-gate checks: --live and --fast-tree are mutually exclusive")
			return record.ExitUsage
		}
		if *scopeToChange {
			fmt.Fprintln(os.Stderr, "tillr-gate checks: --scope-to-change is not supported with --live")
			return record.ExitUsage
		}
		if *only == "" {
			fmt.Fprintln(os.Stderr, "tillr-gate checks: --live requires --only <id>")
			return record.ExitUsage
		}
	}
	for _, arg := range []struct {
		name, value string
		required    bool
	}{{"--base", *base, !*live}, {"--head", *head, true}, {"--logs", *logs, true}} {
		if arg.required && arg.value == "" {
			fmt.Fprintf(os.Stderr, "tillr-gate checks: could not judge: missing %s argument\n", arg.name)
			return record.ExitExternal
		}
	}
	effectiveBase := *base
	if *live && effectiveBase == "" {
		effectiveBase = *head
	}
	if _, err := changeGit(*root, "merge-base", "--is-ancestor", effectiveBase, *head); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate checks: could not judge: --base must resolve to an ancestor of --head: %v\n", err)
		return record.ExitExternal
	}
	changeRecord, err := DeriveChange(ChangeCandidate{Run: "checks", Worktree: *root, Base: effectiveBase, Head: *head}, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, "tillr-gate checks: could not judge:", err)
		return record.ExitExternal
	}
	raw, err := record.Encode(changeRecord)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return record.ExitInternal
	}
	change, err := decodeChange(raw)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitCode(err)
	}
	checkDirectory := *directory
	if checkDirectory == "" {
		configured, err := settings.ReadChecksDir(*root)
		if err != nil {
			fmt.Fprintln(os.Stderr, "tillr-gate checks: could not judge:", err)
			return record.ExitExternal
		}
		checkDirectory = configured
	}
	if !filepath.IsAbs(checkDirectory) {
		checkDirectory = filepath.Join(*root, checkDirectory)
	}
	registry, err := LoadRegistry(checkDirectory)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tillr-gate checks: could not judge:", err)
		return record.ExitExternal
	}
	if *offer || *fastTree || *heavyTree {
		release, err := acquireHeavyCheckSlot(*root)
		if err != nil {
			fmt.Fprintln(os.Stderr, "tillr-gate checks:", err)
			return record.ExitExternal
		}
		defer release()
	}
	var skipped, undeclared []string
	if *live {
		if err := selectLiveDeclaration(registry, *only); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return record.ExitExternal
		}
	} else if *heavyTree {
		if *scopeToChange {
			fmt.Fprintln(os.Stderr, "tillr-gate checks: --scope-to-change is not supported with --heavy-tree")
			return record.ExitUsage
		}
		if *fastTree {
			fmt.Fprintln(os.Stderr, "tillr-gate checks: --heavy-tree and --fast-tree are mutually exclusive")
			return record.ExitUsage
		}
		if err := selectHeavyDeclarations(registry, *only); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return record.ExitExternal
		}
	} else if *only != "" {
		if *offer || *scopeToChange {
			fmt.Fprintln(os.Stderr, "tillr-gate checks: --only is not supported with --offer or --scope-to-change")
			return record.ExitUsage
		}
		baseCommit, err := changeGit(*root, "rev-parse", effectiveBase+"^{commit}")
		if err != nil {
			fmt.Fprintln(os.Stderr, "tillr-gate checks:", err)
			return record.ExitExternal
		}
		if err := selectFocusedDeclaration(registry, *only, *fastTree, baseCommit != change.HeadSHA); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return record.ExitExternal
		}
	} else {
		var policy testbudgets.Policy
		if *fastTree && !*offer {
			var perr error
			policy, _, perr = ReadTestBudgetsPolicy(*root)
			if perr != nil {
				fmt.Fprintln(os.Stderr, "tillr-gate checks: could not judge:", perr)
				return record.ExitExternal
			}
		}
		changes := registry.Declarations[:0]
		for _, check := range registry.Declarations {
			include := check.Scope == "change" || *fastTree && check.Scope == "tree" && check.Tier == "fast"
			laneGateSelected := false
			if !include && *fastTree && !*offer && len(check.LaneGateSelects) > 0 && !checkExceedsPreGateBudget(policy, check.ID) {
				selected, err := selectedPaths(check.LaneGateSelects, change.ChangedPaths, *root)
				if err != nil {
					fmt.Fprintln(os.Stderr, "tillr-gate checks: could not judge:", err)
					return record.ExitExternal
				}
				if len(selected) > 0 {
					include = true
					laneGateSelected = true
				}
			}
			if *offer {
				include = isOfferCheck(check)
			}
			if include {
				if *scopeToChange && !laneGateSelected {
					if check.undeclaredReads || len(check.Watches) == 0 {
						undeclared = append(undeclared, check.ID)
						remember := false
						check.Remember = &remember
					} else {
						changed, err := readsChanged(check, change.ChangedPaths, *root)
						if err != nil {
							fmt.Fprintln(os.Stderr, "tillr-gate checks: could not judge:", err)
							return record.ExitExternal
						}
						if changed && isBuiltinGoAffected(check) {
							changed, err = goaffected.HasAffectedInputs(*root, change.ChangedPaths)
							if err != nil {
								fmt.Fprintln(os.Stderr, "tillr-gate checks: could not judge:", err)
								return record.ExitExternal
							}
						}
						if !changed {
							skipped = append(skipped, check.ID)
							continue
						}
					}
				}
				// The admitted set must not be filtered by the planner's selects.
				if (check.Scope == "tree" || *scopeToChange) && check.Forced == "" {
					check.Forced = "fast-tree"
				}
				changes = append(changes, check)
			}
		}
		registry.Declarations = changes
	}
	if len(skipped) != 0 {
		fmt.Fprintf(os.Stderr, "tillr-gate checks: %s: %s\n", ResultSkipped, strings.Join(skipped, ", "))
	}
	if len(undeclared) != 0 {
		fmt.Fprintf(os.Stderr, "tillr-gate checks: checks with no declared reads (always run): %s\n", strings.Join(undeclared, ", "))
	}
	registry.InProcess = nil
	plan, err := Plan(registry, change, *root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tillr-gate checks: could not judge:", err)
		return exitCode(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	options.Context = ctx
	verdict, runErr := RunWith(plan, *root, *logs, options)
	if verdict.Kind != "" {
		var payload VerdictPayload
		if err := json.Unmarshal(verdict.Payload, &payload); err != nil {
			fmt.Fprintln(os.Stderr, internalf("decoding the verdict payload: %v", err))
			return record.ExitInternal
		}
		if len(skipped) != 0 || options.measureLanding {
			for _, id := range skipped {
				skipRes := classifyCheck(checkresult.Observation{
					Check:  id,
					Commit: payload.TreeSHA,
					Source: checkresult.ResultWord,
					Word:   ResultSkipped,
				})
				payload.Checks = append(payload.Checks, notRunCheck(id, verdictWord(skipRes), options.measureLanding))
			}
			if options.measureLanding {
				payload.WallMS = wallMS(started)
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				fmt.Fprintln(os.Stderr, internalf("encoding the verdict payload: %v", err))
				return record.ExitInternal
			}
			verdict.Payload = encoded
		}
		// Prefixed with the face's name: the run face's triage keeps the lines a gate
		// program marks as its own, so an overrun survives into the verdict's log_ref.
		for _, note := range budgetNotes(payload) {
			fmt.Fprintln(os.Stderr, "tillr-gate checks:", note)
		}
		body, err := encodeVerdictRecord(verdict)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return exitCode(err)
		}
		if err := writeChecksOutputs(plan, payload, body, started); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return record.ExitInternal
		}
		if _, err := os.Stdout.Write(body); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return record.ExitInternal
		}
	}
	if runErr != nil {
		fmt.Fprintln(os.Stderr, "tillr-gate checks:", runErr)
		return exitCode(runErr)
	}
	return record.ExitOK
}

type checksGateSpan struct {
	CheckID        string `json:"check_id"`
	Kind           string `json:"kind"`
	Label          string `json:"label"`
	Status         string `json:"status"`
	StartNS        int64  `json:"start_ns"`
	EndNS          int64  `json:"end_ns"`
	WaitedMSJSON   string `json:"waited_ms_json"`
	AttributesJSON string `json:"attributes_json"`
}

type checksGateSkip struct {
	CheckID string `json:"check_id"`
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	Reason  string `json:"reason"`
	Planned bool   `json:"planned"`
	Owed    bool   `json:"owed"`
}

type checksGateSummary struct {
	Checks   int    `json:"checks"`
	Executed int    `json:"executed"`
	Skipped  int    `json:"skipped"`
	Outcome  string `json:"outcome"`
}

type checksGateSpansFile struct {
	PlanSpan      *checksGateSpan   `json:"plan_span,omitempty"`
	CheckSpans    []checksGateSpan  `json:"check_spans"`
	SkippedChecks []checksGateSkip  `json:"skipped_checks"`
	Summary       checksGateSummary `json:"summary"`
}

func writeChecksOutputs(planRecord record.Envelope, payload VerdictPayload, verdictBody []byte, started time.Time) error {
	spansOut := strings.TrimSpace(os.Getenv("TILLR_GATE_SPANS_OUT"))
	verdictOut := strings.TrimSpace(os.Getenv("TILLR_FAST_VERDICT_OUT"))
	if verdictOut == "" && spansOut != "" {
		verdictOut = filepath.Join(filepath.Dir(spansOut), "gate.verdict.json")
	}
	if verdictOut != "" {
		if err := os.MkdirAll(filepath.Dir(verdictOut), 0o755); err != nil {
			return internalf("creating verdict output directory: %v", err)
		}
		if err := os.WriteFile(verdictOut, verdictBody, 0o644); err != nil {
			return internalf("writing verdict %q: %v", verdictOut, err)
		}
	}
	if spansOut != "" {
		spansBody, err := encodeChecksSpans(planRecord, payload, started)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(spansOut), 0o755); err != nil {
			return internalf("creating spans output directory: %v", err)
		}
		if err := os.WriteFile(spansOut, spansBody, 0o644); err != nil {
			return internalf("writing spans %q: %v", spansOut, err)
		}
	}
	return nil
}

func encodeChecksSpans(planRecord record.Envelope, payload VerdictPayload, started time.Time) ([]byte, error) {
	planMeta := map[string]PlanCheck{}
	if parsedPlan, err := planPayload(planRecord); err == nil {
		for _, chk := range parsedPlan.Checks {
			planMeta[chk.CheckID] = chk
		}
	}
	planRes := classifyCheck(checkresult.Observation{
		Commit: payload.TreeSHA,
		Source: checkresult.ResultWord,
		Word:   payload.Result,
	})
	out := checksGateSpansFile{
		PlanSpan: &checksGateSpan{
			CheckID:        "plan",
			Kind:           "plan",
			Label:          "gate plan",
			Status:         legacySpanStatus(planRes),
			StartNS:        started.UnixNano(),
			EndNS:          time.Now().UnixNano(),
			WaitedMSJSON:   "{}",
			AttributesJSON: "{}",
		},
		CheckSpans:    []checksGateSpan{},
		SkippedChecks: []checksGateSkip{},
	}
	for _, chk := range payload.Checks {
		res := classifyCheck(checkresult.Observation{
			Check:  chk.CheckID,
			Commit: payload.TreeSHA,
			Source: checkresult.ResultWord,
			Word:   chk.Result,
		})
		meta := planMeta[chk.CheckID]
		kind := meta.Kind
		if kind == "" {
			kind = "check"
		}
		label := meta.Label
		if label == "" {
			label = chk.CheckID
		}
		if res.Outcome == checkresult.Unavailable && res.Detail == checkresult.DetailSkipped {
			out.SkippedChecks = append(out.SkippedChecks, checksGateSkip{
				CheckID: chk.CheckID,
				Kind:    kind,
				Label:   label,
				Reason:  chk.Result,
			})
			continue
		}
		attrs := map[string]any{}
		if len(meta.Reads) > 0 {
			attrs["reads"] = meta.Reads
		}
		if len(meta.Writes) > 0 {
			attrs["writes"] = meta.Writes
		}
		if chk.Execution == executionReused {
			attrs["cached"] = true
		}
		attrsRaw, err := json.Marshal(attrs)
		if err != nil {
			return nil, internalf("encoding check span attributes: %v", err)
		}
		out.CheckSpans = append(out.CheckSpans, checksGateSpan{
			CheckID:        chk.CheckID,
			Kind:           kind,
			Label:          label,
			Status:         legacySpanStatus(res),
			StartNS:        chk.StartUnixNano,
			EndNS:          chk.EndUnixNano,
			WaitedMSJSON:   "{}",
			AttributesJSON: string(attrsRaw),
		})
	}
	out.Summary = checksGateSummary{
		Checks:   len(out.CheckSpans) + len(out.SkippedChecks),
		Executed: len(out.CheckSpans),
		Skipped:  len(out.SkippedChecks),
		Outcome:  payload.Result,
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, internalf("encoding spans: %v", err)
	}
	return append(encoded, '\n'), nil
}
