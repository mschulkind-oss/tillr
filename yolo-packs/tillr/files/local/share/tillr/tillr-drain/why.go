package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/unrelatedstop"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/storepath"
	"github.com/mschulkind-oss/tillr/vantage"
)

func whyFace(args []string) int {
	fs := newFlagSet("why")
	path := fs.String("store", "", "the store to read (default <root>/.tillr/state.db)")
	policyRef := fs.String("policy", "", "the loop's policy file; absent means no-policy, not a guessed backend")
	lanesArg := fs.String("lanes", "", "running-agent limit or lanes offered by the loop: a comma-separated list, or a count N as the loop's --lanes takes it (lane-1..lane-N); default: the running loop's lanes when a loop is live for the root, otherwise all store lanes")
	root := fs.String("root", ".", questionsRootHelp)
	laneRootArg := fs.String("lane-root", "", "the lanes directory the loop measures worktrees under (default: drain.lane_root from .tillr.toml, else <root>/.tillr/items or <root>/.tillr/lanes if it exists)")
	questionsCmd := fs.String("questions-cmd", "", questionsCmdHelp)
	questionsIndex := fs.String("questions-index", "", "an index document `vantage-check index --format json` already produced, read instead of running the index command; `-` reads it from stdin (the observatory hands one cached walk to every planner it asks)")
	now := fs.String("now", "", "observation time in RFC 3339 (default: now)")
	asJSON := fs.Bool("json", false, "print JSON instead of text")
	summary := fs.Bool("summary", false, "show live capacity and cached queue reasons without replanning (admitted items only when a cutoff is active)")
	all := fs.Bool("all", false, "include items past the active cutoff in --summary")
	cached := fs.Bool("cached", false, "with --json, print the cached summary shape from queue_disposition without replanning or walking worktrees")
	recompute := fs.Bool("recompute", false, "with --json, force the full replan and worktree walk even when a cached plan exists")
	fix := fs.Bool("fix", false, "print the one exact runnable unblock command for the named item")
	aboveCutoff := fs.Bool("above-cutoff", false, "show only items admitted by the active milestone cutoff")
	charterFlag := fs.String("charter", "", "charter name or bundle directory/definition path (overrides .tillr.toml [charter])")
	workflowsDirFlag := fs.String("workflows-dir", "", "directory containing workflow *.json files (overrides charter and default workflows)")
	fs.Usage = func() { whyUsage(fs) }
	// Go flags stop at the first positional. Accept the named item before or after flags.
	itemID := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		itemID, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return record.ExitOK
		}
		return fail(drain.Usagef("%v", err))
	}
	if fs.NArg() == 1 && itemID == "" {
		itemID = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return fail(drain.Usagef("why takes at most one item"))
	}
	if *summary && (itemID != "" || *fix) {
		return fail(drain.Usagef("why --summary reports the queue; use why [item] or why --fix [item] for item detail"))
	}
	if *cached && (!*asJSON || *summary || itemID != "" || *fix) {
		return fail(drain.Usagef("why --cached needs --json and no --summary, item, or --fix"))
	}
	if *recompute && (!*asJSON || *cached || *summary || itemID != "" || *fix) {
		return fail(drain.Usagef("why --recompute needs --json alone; --cached and --recompute cannot be combined"))
	}
	if *all && (!*summary || *aboveCutoff) {
		return fail(drain.Usagef("why --all needs --summary and cannot be combined with --above-cutoff"))
	}
	if *fix && itemID == "" {
		return fail(drain.Usagef("why --fix needs one item"))
	}
	if err := storepath.Require(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	if *path == "" {
		return fail(drain.Usagef("why needs --store <path>"))
	}
	ctx := context.Background()
	if *summary || (*cached && *asJSON) {
		return whySummaryFace(ctx, *path, *root, *now, *all, *asJSON)
	}
	if err := drain.CheckTrunkWorktree(ctx, *root); err != nil {
		return fail(err)
	}
	policy, err := drain.EffectivePolicy(*root, *policyRef)
	if err != nil {
		return fail(err)
	}
	repositorySettings, err := settings.Read(*root)
	if err != nil {
		return fail(drain.Usagef("%v", err))
	}
	tick := drain.Pass{Now: *now, Root: *root, StorePath: *path, Comments: repositorySettings.Comments, ItemWorktrees: true, ClassifyUnanchored: true}
	tick.DerivedPaths = drain.ReadPassDerivedPathInputs(ctx, *root, repositorySettings.Land)
	if tick.Now == "" {
		tick.Now = time.Now().UTC().Format(time.RFC3339)
	}
	lanesSource := ""
	if repositorySettings.Lanes.Express > 0 {
		tick.ExpressLimit = int(repositorySettings.Lanes.Express)
	}
	if *lanesArg != "" {
		tick.AvailableLanes = whyLanes(*lanesArg, repositorySettings.Lanes.Express)
		tick.ExpressLimit = int(max(0, repositorySettings.Lanes.Express))
		lanesSource = "flag"
	}
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()
	if err := checkStoreSchemaVersion(s, *path); err != nil {
		return fail(err)
	}
	var hasPendingEvents bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='active_item_pending_events')`).Scan(&hasPendingEvents)
	}); err != nil {
		return fail(err)
	}
	if !hasPendingEvents {
		return fail(drain.Incompatiblef("the store %s: missing drain projection table active_item_pending_events (store schema migrating or not yet migrated by tillr-drain)", *path))
	}
	defName := ""
	usesDocumentPrereqs := false
	if decl, derr := definition.ForStore(ctx, s); derr == nil {
		defName = decl.Name
		usesDocumentPrereqs = decl.Parsed.Completes == "landing" && slices.Contains(decl.Parsed.Prerequisites, definition.PrerequisiteDesignDocument)
	}
	restoreCharter := setupcheck.RegisterCharterOverride(*root, setupcheck.CharterOverride{
		CharterRef:      *charterFlag,
		WorkflowsDir:    *workflowsDirFlag,
		FallbackCharter: defName,
	})
	defer restoreCharter()
	questions := whyQuestionSource(ctx, *root, *questionsCmd)
	fullQuestionDetail := *questionsIndex != "" || *questionsCmd != ""
	var questionsIndexStatus *drain.QuestionsIndexStatus
	if *questionsIndex != "" {
		if *questionsCmd != "" {
			return fail(drain.Usagef("why takes --questions-index or --questions-cmd, not both: the index document is the command's answer"))
		}
		var raw []byte
		if *questionsIndex == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(*questionsIndex)
		}
		if err != nil {
			return fail(drain.Usagef("reading --questions-index %s: %v", *questionsIndex, err))
		}
		questions = vantage.Preloaded(*root, vantage.ParseIndex(raw, "--questions-index "+*questionsIndex))
	} else if *questionsCmd == "" {
		if sha, ok := revParseTrunk(ctx, *root, repositorySettings.TrunkBranch()); ok {
			if preloaded, savedSHA, _, ok := drain.LoadSavedQuestionsIndexAny(*root, nil, false); ok && savedSHA == sha {
				questions = preloaded
				questionsIndexStatus = &drain.QuestionsIndexStatus{SavedTrunk: savedSHA, Trunk: sha}
			}
		}
	}
	var answer drain.WhyAnswer
	var costs bytes.Buffer
	rewriteNote := ""
	var blockers RootBlockers
	var livePriority *drain.ProcessPrioritySummary
	var wtInUse map[string]bool
	var wtAgentLimit int
	var docPrereqInputs drain.WhyDocPrereqInputs
	// The lane root and lane IDs are resolved before the store read: the in_use
	// classification of the read needs them (D-WBE5).
	whyRoot := ""
	var wtLaneIDs []string
	if *root != "" {
		whyRoot = whyLaneRoot(*root, *laneRootArg, repositorySettings.Drain.LaneRoot, repositorySettings.Drain.LaneRootSet)
		wtLaneIDs = whyLaneIDs(ctx, *path, whyRoot)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if tick.AvailableLanes == nil {
			liveLanes, ok, err := drain.LiveLoopLanes(r, *path, time.Now().UTC())
			if err != nil {
				if errors.Is(err, drain.ErrLoopPresenceUnknown) {
					lanesSource = "unknown"
				} else {
					return err
				}
			} else if ok {
				tick.AvailableLanes = &liveLanes
				lanesSource = "live loop"
			} else {
				lanesSource = "store"
			}
		}
		if lp, ok, err := drain.LiveLoopProcessPriority(r, *path, time.Now().UTC()); err != nil && !errors.Is(err, drain.ErrLoopPresenceUnknown) {
			return err
		} else if ok {
			livePriority = lp
		}
		if *root != "" {
			var err error
			wtInUse, wtAgentLimit, err = readWhyWorktreeInputs(r, tick.AvailableLanes, whyRoot, wtLaneIDs)
			if err != nil {
				return err
			}
			if fullQuestionDetail {
				var err error
				docPrereqInputs, err = drain.ReadWhyDocPrereqInputs(r)
				if err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return fail(err)
	}
	if *root != "" {
		tick.LaneRoot = whyRoot
		wtSnap := measureWhyWorktreesFromInputs(*root, whyRoot, wtLaneIDs, wtInUse, wtAgentLimit, repositorySettings.Worktrees)
		tick.WorktreeSnapshot = &wtSnap
		if fullQuestionDetail {
			if err := drain.PopulateWhyDocPrereqs(*root, &tick, docPrereqInputs); err != nil {
				return fail(err)
			}
		} else if usesDocumentPrereqs {
			// A read-only why must not turn every invocation into a tracked-tree document
			// sync. Mark optional prerequisite detail unavailable so the planner fails
			// open for why only; dispatch continues to use its loop-maintained cache.
			tick.DocPrereqs = &bgactors.DocPrereqsCache{Valid: true}
		}
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rootIDs []string
		if itemID != "" {
			snap, err := readRootBlockerSnapshot(r)
			if err != nil {
				return err
			}
			blockers = rootBlockers(snap, itemID)
			for _, root := range blockers.Roots {
				if root.Kind != "missing" {
					rootIDs = append(rootIDs, root.ItemID)
				}
			}
		}
		var err error
		answer, err = drain.WhyForItem(r, tick, policy, questions, itemID, rootIDs...)
		if err == nil {
			if !fullQuestionDetail && usesDocumentPrereqs && *root != "" {
				answer.OmittedDetails = []string{"document-sharing prerequisites (bounded default; use --questions-index or --questions-cmd for full optional detail)"}
			}
			answer.LanesSource = lanesSource
			answer.ProcessPriority = livePriority
			if stop, serr := unrelatedstop.Find(ctx, r); serr != nil {
				err = serr
			} else if stop != nil {
				answer.DispatchStopLine = stop.Line()
			}
		}
		if err == nil && !*asJSON && itemID == "" {
			err = landedCosts(r, &costs)
		}
		if err == nil {
			if absorbed, ok, rerr := heavy.LatestRewrite(r); rerr != nil {
				err = rerr
			} else if ok {
				rewriteNote = absorbed.Line()
			}
		}
		return err
	}); err != nil {
		return fail(err)
	}
	if itemID != "" {
		rowByID := make(map[string]drain.WhyRow, len(answer.Rows))
		for _, row := range answer.Rows {
			rowByID[row.ItemID] = row
		}
		for i := range blockers.Roots {
			if row, ok := rowByID[blockers.Roots[i].ItemID]; ok {
				blockers.Roots[i].Reason = row.Reason
				blockers.Roots[i].Mover = row.Mover
			}
		}
	}
	if *aboveCutoff {
		filterWhyAboveCutoff(&answer)
	}
	answer.Trunk, answer.TrunkLine = whyTrunk(ctx, *root, *path, answer.Definition, tick.Now)
	if questionsIndexStatus != nil {
		answer.QuestionsIndex = questionsIndexStatus
		answer.QuestionsIndexLine = questionsIndexStatus.Line()
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if !*asJSON {
		if err := alarms.Print(os.Stdout, answer.Alarms); err != nil {
			return fail(drain.Externalf("writing why: %v", err))
		}
		fmt.Fprintf(os.Stdout, "definition: %s\n", answer.Definition)
	}
	if itemID != "" {
		for _, row := range answer.Rows {
			if row.ItemID == itemID {
				if *fix {
					if row.UnblockCommand == "" {
						return fail(drain.Usagef("item %q has no exact CLI unblock for %q; mover: %s", itemID, row.Reason, row.Mover))
					}
					fmt.Println(row.UnblockCommand)
					return record.ExitOK
				}
				var report any = row
				if *asJSON {
					report = struct {
						Alarms             []alarms.Alarm                `json:"alarms,omitempty"`
						LoopRestartLine    string                        `json:"loop_restart_line,omitempty"`
						QuestionsIndexLine string                        `json:"questions_index_line,omitempty"`
						QuestionsIndex     *drain.QuestionsIndexStatus   `json:"questions_index,omitempty"`
						OmittedDetails     []string                      `json:"omitted_details,omitempty"`
						ProcessPriority    *drain.ProcessPrioritySummary `json:"process_priority,omitempty"`
						Cutoff             *heavy.CutoffState            `json:"cutoff,omitempty"`
						RootBlockers       RootBlockers                  `json:"root_blockers"`
						drain.WhyRow
					}{answer.Alarms, answer.LoopRestartLine, answer.QuestionsIndexLine, answer.QuestionsIndex, answer.OmittedDetails, answer.ProcessPriority, answer.Cutoff, blockers, row}
				}
				if err := enc.Encode(report); err != nil {
					return fail(drain.Externalf("writing why: %v", err))
				}
				if !*asJSON {
					fmt.Printf("%s · queue place %s · attempts %d\n", whyRowLabel(row), whyPlace(row.Place), row.Decision.Attempt)
					if row.AgeSeconds != nil {
						fmt.Printf("age: %s\n", time.Duration(*row.AgeSeconds)*time.Second)
					} else {
						fmt.Println("age: unknown")
					}
					if row.Spend != nil {
						cost := "unknown"
						if row.Spend.CostUSD != nil {
							cost = fmt.Sprintf("$%.6f", *row.Spend.CostUSD)
						}
						fmt.Printf("spend: %s (%d run(s) without priced usage)\n", cost, row.Spend.CostUnreported)
					}
					fmt.Printf("next action: %s\n", row.Mover)
					for _, detail := range answer.OmittedDetails {
						fmt.Printf("detail omitted: %s\n", detail)
					}
					if row.UnblockCommand != "" {
						fmt.Printf("unblock: %s\n", row.UnblockCommand)
					}
					for _, line := range rootBlockerLines(blockers) {
						fmt.Println(line)
					}
					fmt.Println(formatWhyLanes(answer.Lanes, answer.LanesSource))
					if line := formatWhyWorktrees(answer.Worktrees); line != "" {
						fmt.Println(line)
					}
					if line := formatWhyProcessPriority(answer.ProcessPriority); line != "" {
						fmt.Println(line)
					}
					if line := formatWhyDraining(answer.Draining); line != "" {
						fmt.Println(line)
					}
					if line := formatWhyCutoff(answer.Cutoff); line != "" {
						fmt.Println(line)
					}
					if *aboveCutoff {
						fmt.Println(whyAboveCutoffSummary(answer.Summary))
					} else {
						fmt.Println(answer.Summary.String())
					}
					if rewriteNote != "" {
						fmt.Println(rewriteNote)
					}
					if answer.TrunkLine != "" {
						fmt.Println(answer.TrunkLine)
					}
					for _, ci := range answer.HostedCI {
						fmt.Println(ci.Line())
					}
					if answer.LoopRestartLine != "" {
						fmt.Println(answer.LoopRestartLine)
					}
					if answer.QuestionsIndexLine != "" {
						fmt.Println(answer.QuestionsIndexLine)
					}
					for _, n := range row.DependencyNotices {
						shortSHA := n.TrunkSHA
						if len(shortSHA) > 7 {
							shortSHA = shortSHA[:7]
						}
						fmt.Printf("notice: dependency %s changed at %s\n", n.DependencyDoc, shortSHA)
					}
					for _, cw := range row.ConditionWaits {
						var group *drain.ConditionHoldGroup
						for i := range answer.Conditions {
							if answer.Conditions[i].ConditionKey == cw.ConditionKey {
								group = &answer.Conditions[i]
								break
							}
						}
						if group != nil {
							var siblings []string
							for _, w := range group.Items {
								if w.ItemID != row.ItemID {
									siblings = append(siblings, w.ItemID)
								}
							}
							if len(siblings) > 0 {
								fmt.Printf("also waiting on %q: %s\n", cw.ConditionKey, strings.Join(siblings, ", "))
							}
							if group.ClearCommand != "" {
								fmt.Printf("clear: %s\n", group.ClearCommand)
							}
						}
					}
				}
				return record.ExitOK
			}
		}
		return fail(drain.Usagef("item %q is not in the drain's report", itemID))
	}
	if *asJSON {
		// The build rides beside the answer, not inside drain.WhyAnswer: it describes the
		// program that planned, not the plan, and tillr-view refuses an answer from a planner
		// that is not the build it was made with (tools/tillr-view/siblings.go).
		err = enc.Encode(struct {
			drain.WhyAnswer
			Build drain.BuildStamp `json:"build"`
		}{answer, drain.ReadBuildStamp()})
	} else {
		retryTemplateUsed := false
		for _, row := range answer.Rows {
			reason, reasonHasTemplate := whyTableRetry(whyTableReason(row))
			mover, moverHasTemplate := whyTableRetry(row.Mover)
			retryTemplateUsed = retryTemplateUsed || reasonHasTemplate || moverHasTemplate
			if _, err = fmt.Fprintf(os.Stdout, "%s\t%s\t%s\t%s\t%s\n", whyPlace(row.Place), whyRowLabel(row), row.Position, reason, mover); err != nil {
				break
			}
			if line := row.CauseLine(); line != "" {
				if _, err = fmt.Fprintf(os.Stdout, "\t%s\n", line); err != nil {
					break
				}
			}
		}
		if err == nil && len(answer.Rows) > 0 {
			_, err = fmt.Fprintln(os.Stdout, whyClassesLine(answer.Rows))
		}
		if err == nil && retryTemplateUsed {
			_, err = fmt.Fprintf(os.Stdout, "retry template: %s\n", whyRetryTemplate)
		}
		if err == nil && len(answer.Conditions) > 0 {
			err = printWhyConditions(os.Stdout, answer.Conditions)
		}
		if err == nil {
			for _, n := range answer.DependencyNotices {
				shortSHA := n.TrunkSHA
				if len(shortSHA) > 7 {
					shortSHA = shortSHA[:7]
				}
				if _, err = fmt.Fprintf(os.Stdout, "notice: dependency %s changed at %s\n", n.DependencyDoc, shortSHA); err != nil {
					break
				}
			}
		}
		if err == nil {
			_, err = fmt.Fprintln(os.Stdout, formatWhyLanes(answer.Lanes, answer.LanesSource))
		}
		if line := formatWhyWorktrees(answer.Worktrees); err == nil && line != "" {
			_, err = fmt.Fprintln(os.Stdout, line)
		}
		if line := formatWhyProcessPriority(answer.ProcessPriority); err == nil && line != "" {
			_, err = fmt.Fprintln(os.Stdout, line)
		}
		if line := formatWhyDraining(answer.Draining); err == nil && line != "" {
			_, err = fmt.Fprintln(os.Stdout, line)
		}
		if line := formatWhyCutoff(answer.Cutoff); err == nil && line != "" {
			_, err = fmt.Fprintln(os.Stdout, line)
		}
		if err == nil && answer.DispatchStopLine != "" {
			_, err = fmt.Fprintln(os.Stdout, answer.DispatchStopLine)
		}
		if err == nil {
			for _, detail := range answer.OmittedDetails {
				_, err = fmt.Fprintf(os.Stdout, "detail omitted: %s\n", detail)
				if err != nil {
					break
				}
			}
		}
		if err == nil && len(answer.SkippedRoadmapEntries) > 0 {
			_, err = fmt.Fprintf(os.Stdout, "skipped roadmap entries: %d\n", len(answer.SkippedRoadmapEntries))
			for _, entry := range answer.SkippedRoadmapEntries {
				if err != nil {
					break
				}
				value := entry.Title
				if entry.Path != "" {
					value = entry.Path
				}
				_, err = fmt.Fprintf(os.Stdout, "%s: %s:%d (%s): %s\n", entry.Reason, entry.Roadmap, entry.Line, entry.Heading, value)
			}
		}
		if err == nil {
			if *aboveCutoff {
				_, err = fmt.Fprintln(os.Stdout, whyAboveCutoffSummary(answer.Summary))
			} else {
				_, err = fmt.Fprintln(os.Stdout, answer.Summary.String())
			}
		}
		if err == nil && answer.NoOrderedWork != nil && answer.NoOrderedWork.Idle {
			for _, line := range answer.NoOrderedWork.FormatLines() {
				if _, err = fmt.Fprintln(os.Stdout, line); err != nil {
					break
				}
			}
		}
		if err == nil && rewriteNote != "" {
			_, err = fmt.Fprintln(os.Stdout, rewriteNote)
		}
		if err == nil && answer.TrunkLine != "" {
			_, err = fmt.Fprintln(os.Stdout, answer.TrunkLine)
		}
		for _, ci := range answer.HostedCI {
			if err == nil {
				_, err = fmt.Fprintln(os.Stdout, ci.Line())
			}
		}
		if err == nil && answer.LoopRestartLine != "" {
			_, err = fmt.Fprintln(os.Stdout, answer.LoopRestartLine)
		}
		if err == nil && answer.QuestionsIndexLine != "" {
			_, err = fmt.Fprintln(os.Stdout, answer.QuestionsIndexLine)
		}
		if err == nil {
			_, err = io.Copy(os.Stdout, &costs)
		}
	}
	if err != nil {
		return fail(drain.Externalf("writing why: %v", err))
	}
	return record.ExitOK
}

// whyQuestionSource keeps the read-only why query off the external Vantage command unless
// the caller explicitly supplies one. An omitted command is answered lazily by the Go
// tree reader (or by a saved index below), so a cold why does not wait on uvx.
func whyQuestionSource(ctx context.Context, root, command string) drain.QuestionSource {
	if fields := commandFields(command); len(fields) > 0 {
		return &drain.VantageQuestions{Root: root, Command: fields, Context: ctx}
	}
	return docquestions.NewFileQuestions(root)
}

// whyTrunk reads the trunk's proof and answers it only when the trunk is unproved. A root
// with no repository, a store that is not the landing definition, and a repository
// with no proof surface yet all say nothing: record-only fixtures have no trunk to prove.
func whyTrunk(ctx context.Context, root, storePath, def, now string) (*heavy.HeavyStatus, string) {
	if def != definition.GitLeanName {
		return nil, ""
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return nil, ""
	}
	status, err := heavy.ReadStatus(ctx, root, storePath)
	if err != nil || status.GreenCommit == "" && status.Result == "unjudged" {
		return nil, ""
	}
	at, err := time.Parse(time.RFC3339, now)
	if err != nil {
		at = time.Now().UTC()
	}
	line := heavy.UnprovedLine(status, at)
	if line == "" {
		return nil, ""
	}
	return &status, line
}

// whyLanes answers the lanes `why --lanes` offers. A bare count is the loop's own --lanes
// spelling and means the loop's ordinary running-agent slots: lane-1..lane-N. Express work
// takes its own item directory outside the limit, so [lanes] express reserves no pool slot.
func whyLanes(arg string, _ int64) *[]string {
	if n, err := strconv.Atoi(strings.TrimSpace(arg)); err == nil && n > 0 {
		lanes := laneIDs(n)
		return &lanes
	}
	lanes := strings.Split(arg, ",")
	return &lanes
}

// formatWhyDraining is the line that names each lane above the count with the item it still
// holds, or "" when no lane is draining.
func formatWhyDraining(draining []drain.DrainingLane) string {
	if len(draining) == 0 {
		return ""
	}
	parts := make([]string, len(draining))
	for i, d := range draining {
		parts[i] = d.LaneID + " (" + d.ItemID + ")"
	}
	return "draining: " + strings.Join(parts, ", ") + " (above the lane count: each finishes what it holds and takes nothing new)"
}

func printWhyConditions(w io.Writer, groups []drain.ConditionHoldGroup) error {
	if _, err := fmt.Fprintln(w, "conditions:"); err != nil {
		return err
	}
	for _, g := range groups {
		var header string
		if g.ProbeConfigured {
			status := g.LastProbeStatus
			if status == "" {
				status = "pending"
			}
			details := ""
			if g.LastProbeAt != "" {
				details += "; last: " + g.LastProbeAt
			}
			if g.NextProbeAt != "" {
				details += "; next: " + g.NextProbeAt
			}
			header = fmt.Sprintf("  %s (%d waiting; mover: %s; probe: %s%s)", g.ConditionKey, len(g.Items), g.Mover, status, details)
		} else {
			header = fmt.Sprintf("  %s (%d waiting; mover: %s; clear: %s)", g.ConditionKey, len(g.Items), g.Mover, g.ClearCommand)
		}
		if _, err := fmt.Fprintln(w, header); err != nil {
			return err
		}
		if g.LastProbeDetail != "" {
			if _, err := fmt.Fprintf(w, "    probe result: %s\n", strings.Join(strings.Fields(g.LastProbeDetail), " ")); err != nil {
				return err
			}
		}
		for _, item := range g.Items {
			reason := strings.Join(strings.Fields(item.Reason), " ")
			if reason != "" {
				if _, err := fmt.Fprintf(w, "    %s\t%s\t%s\t%s\n", whyPlace(item.Place), item.ItemID, item.Source, reason); err != nil {
					return err
				}
			} else {
				if _, err := fmt.Fprintf(w, "    %s\t%s\t%s\n", whyPlace(item.Place), item.ItemID, item.Source); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func formatWhyLanes(lanes []string, source string) string {
	label := "lanes"
	if source != "" {
		label = fmt.Sprintf("lanes (%s)", source)
	}
	if len(lanes) == 0 {
		return label + ": none"
	}
	return label + ": " + strings.Join(lanes, ", ")
}

func formatWhyProcessPriority(p *drain.ProcessPrioritySummary) string {
	if p == nil {
		return ""
	}
	if p.Mechanism == "cgroup" {
		return fmt.Sprintf(
			"priority: cgroup v2 (%s; cpu.weight repair=%d proof=%d gate=%d worker=%d)",
			p.CgroupRoot,
			p.Classes[string(drain.ProcessClassRepair)],
			p.Classes[string(drain.ProcessClassProof)],
			p.Classes[string(drain.ProcessClassGate)],
			p.Classes[string(drain.ProcessClassWorker)],
		)
	}
	return fmt.Sprintf(
		"priority: nice (repair=%d proof=%d gate=%d worker=%d; cgroup unavailable: %s)",
		p.Classes[string(drain.ProcessClassRepair)],
		p.Classes[string(drain.ProcessClassProof)],
		p.Classes[string(drain.ProcessClassGate)],
		p.Classes[string(drain.ProcessClassWorker)],
		p.UnavailableReason,
	)
}

// whyRowLabel is the item's table label: its id and title, with the roadmap milestone in
// brackets when the item carries one. The five-column table keeps its geometry (D-UC28).
func whyRowLabel(row drain.WhyRow) string {
	label := whyRowBaseLabel(row)
	if milestone := strings.Join(strings.Fields(row.RoadmapMilestone), " "); milestone != "" {
		return label + " [" + milestone + "]"
	}
	return label
}

func whyRowBaseLabel(row drain.WhyRow) string {
	title := strings.Join(strings.Fields(row.Title), " ")
	if row.SplitPart == nil {
		if title != "" {
			return fmt.Sprintf("%s (%s)", row.ItemID, title)
		}
		return row.ItemID
	}
	if row.SplitPart.ParentTitle != "" {
		return fmt.Sprintf("%s (%s · part %s)", row.ItemID, row.SplitPart.ParentTitle, row.SplitPart.PartLabel)
	}
	if title != "" {
		return fmt.Sprintf("%s (%s · part %s)", row.ItemID, title, row.SplitPart.PartLabel)
	}
	return fmt.Sprintf("%s (part %s)", row.ItemID, row.SplitPart.PartLabel)
}

func revParseTrunk(ctx context.Context, root, trunkRef string) (string, bool) {
	if trunkRef == "" {
		trunkRef = drain.TrunkRef
	}
	cmd := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", trunkRef)
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	sha := strings.TrimSpace(string(out))
	return sha, sha != ""
}

// whyLaneIDs lists the lane directories under laneRoot. A failed read leaves the list empty.
func whyLaneIDs(ctx context.Context, storePath, laneRoot string) []string {
	dirs, err := lanepool.ReadLaneDirs(ctx, storePath, laneRoot)
	if err != nil {
		return nil
	}
	laneIDs := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		laneIDs = append(laneIDs, dir.LaneID)
	}
	return laneIDs
}

// readWhyWorktreeInputs reads the in_use classification from the same store-backed rules that
// drain.worktree-budget-overshoot uses (drain.ReadStoreInUse, D-WBE5), and the agent lane count.
func readWhyWorktreeInputs(r *store.Reader, availableLanes *[]string, laneRoot string, laneIDs []string) (map[string]bool, int, error) {
	inUse, err := drain.ReadStoreInUse(r, laneRoot, laneIDs)
	if err != nil {
		return nil, 0, err
	}
	agentLimit := 0
	if availableLanes != nil {
		for _, lane := range *availableLanes {
			if !strings.HasPrefix(lane, "express-") {
				agentLimit++
			}
		}
	} else if rows, err := r.Query(`SELECT lane_id FROM lanes`); err == nil {
		for rows.Next() {
			var lane string
			if err := rows.Scan(&lane); err == nil && !strings.HasPrefix(lane, "express-") {
				agentLimit++
			}
		}
		rows.Close()
	}
	return inUse, agentLimit, nil
}

// whyLaneRoot resolves the lane root the loop measures and collects under: an explicit
// --lane-root wins, then a configured drain.lane_root (relative to the repository root),
// then the default, so `why` reports the same worktrees the budget overshoot check sees.
func whyLaneRoot(root, explicit, configured string, configuredSet bool) string {
	laneRoot := ""
	switch {
	case explicit != "":
		laneRoot = explicit
	case configuredSet && configured != "":
		laneRoot = filepath.Join(root, filepath.FromSlash(configured))
	default:
		laneRoot, _ = resolveLaneRoot(root, "")
	}
	if abs, err := filepath.Abs(laneRoot); err == nil {
		return abs
	}
	return laneRoot
}

func measureWhyWorktreesFromInputs(root, laneRoot string, laneIDs []string, inUse map[string]bool, agentLimit int, bounds settings.Worktrees) worktreebudget.Snapshot {
	snap, _ := worktreebudget.MeasureIndexedLaneRoot(laneRoot, laneIDs, inUse)
	snap.CountLimit = 0 // no count bound: only the disk check limits worktrees
	snap.DiskBudgetBytes = bounds.EffectiveDiskBudgetBytes(agentLimit)
	snap.RunLogBytes = worktreebudget.MeasureRunLogs(root)
	return snap
}

func filterWhyAboveCutoff(answer *drain.WhyAnswer) {
	if answer == nil || answer.Cutoff == nil || answer.Cutoff.Cutoff == nil {
		return
	}
	admitted := map[string]bool{}
	rows := answer.Rows[:0]
	for _, row := range answer.Rows {
		if !row.BehindCutoff {
			admitted[row.ItemID] = true
			rows = append(rows, row)
		}
	}
	answer.Rows = rows
	for i := range answer.Conditions {
		items := answer.Conditions[i].Items[:0]
		for _, waiter := range answer.Conditions[i].Items {
			if admitted[waiter.ItemID] {
				items = append(items, waiter)
			}
		}
		answer.Conditions[i].Items = items
	}
	groups := answer.Conditions[:0]
	for _, group := range answer.Conditions {
		if len(group.Items) > 0 {
			groups = append(groups, group)
		}
	}
	answer.Conditions = groups
}

func whyAboveCutoffSummary(summary drain.WhySummary) string {
	if summary.AboveCutoff == nil || summary.BelowCutoff == nil {
		held := summary.NotDue
		for _, n := range summary.Held {
			held += n
		}
		return fmt.Sprintf("above cutoff: %d running, %d queued, %d blocked | behind cutoff: 0", summary.Running, summary.CouldRun, held)
	}
	return fmt.Sprintf("above cutoff: %d running, %d queued, %d blocked | behind cutoff: %d",
		summary.AboveCutoff.Running,
		summary.AboveCutoff.Ready,
		summary.AboveCutoff.StuckHeld+summary.AboveCutoff.Blocked,
		summary.BelowCutoff.Held)
}

func formatWhyCutoff(state *heavy.CutoffState) string {
	if state == nil || state.Cutoff == nil {
		return ""
	}
	c := fmt.Sprintf("milestone cutoff %s (kind=%s rank=%s", state.Cutoff.Target, state.Cutoff.Kind, state.Cutoff.Rank)
	if state.Cutoff.ItemID != "" {
		c += " item=" + state.Cutoff.ItemID
	}
	if state.Cutoff.Milestone != "" {
		c += fmt.Sprintf(" milestone=%q", state.Cutoff.Milestone)
	}
	return c + ")"
}

func formatWhyWorktrees(w *worktreebudget.Snapshot) string {
	if w == nil {
		return ""
	}
	line := fmt.Sprintf("worktrees: %d active (%d in use, %d idle; no count limit, disk check only), %s worktrees + %s scratch / %s budget, %s run logs",
		w.OnDisk, w.InUse, w.Idle,
		worktreebudget.FormatBytes(w.WorktreeBytes),
		worktreebudget.FormatBytes(w.ScratchBytes),
		worktreebudget.FormatBytes(w.DiskBudgetBytes),
		worktreebudget.FormatBytes(w.RunLogBytes),
	)
	if w.DiskBudgetBytes > 0 && w.TotalBytes > w.DiskBudgetBytes {
		if w.DiskBoundHolding() {
			line += "; worktree-budget-overshoot: holding new worktrees at disk bound"
		} else {
			line += "; worktree-budget-overshoot: not holding new worktrees (idle worktrees available)"
		}
	}
	if len(w.LargestWorktrees) > 0 || len(w.LargestScratch) > 0 {
		line += fmt.Sprintf("; largest worktrees: %s; largest scratch: %s",
			worktreebudget.FormatDirList(w.LargestWorktrees),
			worktreebudget.FormatDirList(w.LargestScratch),
		)
	}
	return line
}

// whyMappingHelp documents the placement vocabulary. Hold reasons map many-to-one onto the
// classes: several reasons share a class, and the classes line after the rows groups them.
const whyMappingHelp = "Each row's reason is a hold reason; each reason maps many-to-one onto a class\n" +
	"(" + "alarm, needs you, parked, waits on work, needs a cause, ready, moving, waits on the loop" + ", done for terminal rows).\n" +
	"For example, conflict-owner is 'needs you' and conflict-whale is 'waits on work'.\n" +
	"The classes line after the rows lists each class with the reasons shown under it."

// whyUsage prints the why help: the flags, then the placement vocabulary.
func whyUsage(fs *flag.FlagSet) {
	fmt.Fprintf(fs.Output(), "Usage: tillr-drain why [item] [flags]\n       tillr-drain why --summary [--all | --above-cutoff] [--json] [--root DIR | --store PATH]\n\nExamples:\n  tillr-drain why --summary          Show why lanes are idle without running the planner.\n  tillr-drain why --summary --all    Include items past the active cutoff.\n\n%s\n", whyMappingHelp)
	fs.PrintDefaults()
}

// whyClassesLine groups the displayed rows' reasons under their class: classes follow
// holdrules.Classes, then any others sorted; reasons are sorted and unique per class.
func whyClassesLine(rows []drain.WhyRow) string {
	reasons := map[string]map[string]bool{}
	for _, row := range rows {
		if reasons[row.Class] == nil {
			reasons[row.Class] = map[string]bool{}
		}
		reasons[row.Class][row.Reason] = true
	}
	var order []string
	seen := map[string]bool{}
	for _, c := range holdrules.Classes {
		if _, ok := reasons[c]; ok && !seen[c] {
			order = append(order, c)
			seen[c] = true
		}
	}
	var rest []string
	for c := range reasons {
		if !seen[c] {
			rest = append(rest, c)
		}
	}
	sort.Strings(rest)
	order = append(order, rest...)
	var groups []string
	for _, c := range order {
		var rs []string
		for r := range reasons[c] {
			rs = append(rs, r)
		}
		sort.Strings(rs)
		groups = append(groups, c+" ["+strings.Join(rs, ", ")+"]")
	}
	return "classes: " + strings.Join(groups, "; ")
}

// whyRetryTemplate is the one retry command every table row shares. Rows name only their item
// and run; the operator fills in the actor and the reason once, from this line.
const whyRetryTemplate = "tillr drain retry --item <item> --run <run> --by <who> --why <reason>"

// whyRetryTail is the part of whyRetryTemplate that the table rows leave out.
const whyRetryTail = " --by <who> --why <reason>"

// whyTableRetry drops the shared retry tail from one table cell, reporting whether it did.
func whyTableRetry(cell string) (string, bool) {
	if !strings.Contains(cell, whyRetryTail) {
		return cell, false
	}
	return strings.ReplaceAll(cell, whyRetryTail, ""), true
}

func whyTableReason(row drain.WhyRow) string {
	reason := row.TableReason()
	if row.Decision.CapHold != "" && !strings.Contains(reason, row.Decision.CapHold) {
		if reason == "" {
			return row.Decision.CapHold
		}
		return reason + ": " + row.Decision.CapHold
	}
	return reason
}
