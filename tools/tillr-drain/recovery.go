package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/store"
)

func recoveryFace(face string, args []string) int {
	fs := newFlagSet(face)
	root := fs.String("root", ".", "the repository holding the candidate")
	path := fs.String("store", "", "the existing store (default <root>/.tillr/state.db)")
	var runID, itemID, why, laneRoot, policyPath, gate, land, verdict, itemBin *string
	var runBin, template, questionsCmd, replay, fixerGate *string
	if face == "set-aside" {
		itemID = fs.String("item", "", "the item whose committed candidate needs rework")
	} else {
		runID = fs.String("run", "", "the run whose conviction or candidate is inspected")
	}
	if face != "examine" {
		why = fs.String("why", "", "the operator's explanation, retained in the record")
	}
	if face != "acquit" {
		laneRoot = fs.String("lane-root", "", "the lanes directory (default <root>/.tillr/items, or <root>/.tillr/lanes if it exists)")
	}
	if face == "examine" {
		policyPath = fs.String("policy", "", "the backend policy (default <root>/config/tillr/backend-policy.json)")
		gate = fs.String("gate", "", "the loop's gate program")
		land = fs.String("land", "", "the loop's land program")
		verdict = fs.String("verdict", "", "the loop's verdict program")
		itemBin = fs.String("item-bin", "tillr-item", "the item-state program used by the loop")
		runBin = fs.String("run-bin", "tillr-run", "the run program used for the loop's conflict repair")
		template = fs.String("brief-template", "", "the loop's brief template (default: the installed tillr-run template)")
		questionsCmd = fs.String("questions-cmd", "", questionsCmdHelp)
		replay = fs.String("replay", drain.DefaultReplayProgram, "the loop's failing-check replay program")
		fixerGate = fs.String("fixer-gate", drain.DefaultFixerGateProgram, "the loop's named-check judge for trunk fixers")
	}
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if runID != nil && strings.TrimSpace(*runID) == "" {
		return fail(drain.Usagef("%s needs --run <id>", face))
	}
	if itemID != nil && strings.TrimSpace(*itemID) == "" {
		return fail(drain.Usagef("set-aside needs --item <id>"))
	}
	if why != nil && strings.TrimSpace(*why) == "" {
		return fail(drain.Usagef("%s needs --why <text>", face))
	}
	if *root == "" {
		return fail(drain.Usagef("%s needs --root <repository>", face))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	ctx := context.Background()
	if face == "acquit" {
		s, err := store.Open(ctx, *path, true)
		if err != nil {
			return fail(openFailure(err))
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { return drain.AcquitRun(tx, *runID, *why, time.Now().UTC()) }); err != nil {
			return fail(err)
		}
		fmt.Printf("acquitted %s; conviction retained\n", *runID)
		return record.ExitOK
	}
	*laneRoot, _ = resolveLaneRoot(*root, *laneRoot)
	policy := &drain.Policy{}
	steps := &drain.ProcessSteps{Root: *root, Store: *path, LaneRoot: *laneRoot, Now: time.Now}
	stager := &drain.LaneStager{Root: *root, LaneRoot: *laneRoot, Store: *path, Now: time.Now}
	var questions []string
	if face == "examine" {
		if *gate == "" || *land == "" || *verdict == "" {
			return fail(drain.Usagef("examine needs --gate, --land and --verdict: use the same programs as the loop"))
		}
		resolvedItemBin, err := resolveSiblingBin("item-bin", *itemBin, "tillr-item")
		if err != nil {
			return fail(err)
		}
		*itemBin = resolvedItemBin
		resolvedRunBin, err := resolveSiblingBin("run-bin", *runBin, "tillr-run")
		if err != nil {
			return fail(err)
		}
		*runBin = resolvedRunBin
		repositorySettings, err := settings.Read(*root)
		if err != nil {
			return fail(drain.Usagef("%v", err))
		}
		explicit := map[string]bool{}
		fs.Visit(func(set *flag.Flag) { explicit[set.Name] = true })
		ref, names, refs, src, detail, skipped, err := resolvePolicyAndProfileOptionsWithStore(*root, *path, false, explicit, *policyPath, "", "", repositorySettings)
		if err != nil {
			return fail(err)
		}
		if ref == "" {
			return fail(drain.Usagef("examine needs a backend policy"))
		}
		for i, r := range refs {
			p, err := readPolicy(*root, r)
			if err != nil {
				return fail(err)
			}
			if err := p.RefuseDispatch(fmt.Sprintf("profile %q", names[i])); err != nil {
				return fail(err)
			}
			if i == 0 {
				policy = p
			}
		}
		if len(refs) == 0 {
			policy, err = readPolicy(*root, ref)
			if err != nil {
				return fail(err)
			}
			if policy == nil {
				return fail(drain.Usagef("examine needs a backend policy"))
			}
			if err := policy.RefuseDispatch("policy " + ref); err != nil {
				return fail(err)
			}
		}
		fmt.Fprintln(os.Stderr, policyStartLine(ref, src, detail, skipped))
		steps.GateProgram, steps.LandProgram, steps.VerdictProgram = *gate, *land, *verdict
		steps.ItemBin, steps.RunBin = *itemBin, *runBin
		steps.ReplayProgram, steps.FixerGateProgram = *replay, *fixerGate
		if *template == "" {
			if resolved, ok, err := setupcheck.ResolveCharterBriefTemplate(*root, repositorySettings); ok {
				if err != nil {
					return fail(drain.Usagef("--brief-template: %v", err))
				}
				*template = resolved
			} else if storeTpl, ok, err := resolveStoreBuiltinBriefTemplate(ctx, *path); ok {
				if err != nil {
					return fail(drain.Usagef("--brief-template: %v", err))
				}
				*template = storeTpl
			} else {
				resolved, err := run.ResolveBriefTemplate()
				if err != nil {
					return fail(drain.Usagef("--brief-template: %v", err))
				}
				*template = resolved
			}
		}
		stager.ContextDAG = repositorySettings.ContextDAG
		stager.Template = *template
		questions = commandFields(*questionsCmd)
	}
	loop, err := drain.NewLoop(drain.LoopConfig{Root: *root, Store: *path, LaneRoot: *laneRoot, Lanes: []string{"recovery"}, ItemWorktrees: true, Policy: policy, Steps: steps, Stage: stager, QuestionsCmd: questions, Now: time.Now, Report: os.Stderr, ContextDAG: stager.ContextDAG})
	if err != nil {
		return fail(err)
	}
	if face == "set-aside" {
		ref, err := loop.SetAside(ctx, *itemID, *why)
		if err != nil {
			return fail(err)
		}
		fmt.Printf("set aside %s at %s; lane released, item held for rework\n", *itemID, ref)
		return record.ExitOK
	}
	result, err := loop.Examine(ctx, *runID)
	if err != nil {
		return fail(err)
	}
	fmt.Printf("examined %s: landed %d, rejected %d\n", *runID, result.Landed, result.Rejected)
	if result.Stop != "" {
		return drain.StopExitCode(result.Stop)
	}
	return record.ExitOK
}
