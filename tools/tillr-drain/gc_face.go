package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// optionalRoots returns a one-element slice for a non-empty flag value, or nil.
func optionalRoots(dir string) []string {
	if dir == "" {
		return nil
	}
	return []string{dir}
}

// gcFace prunes stale terminal lane directories under .tillr/lanes (and .tillr/items)
// and expired terminal run log directories under .tillr/loop/run-* without touching
// active/in-flight lanes, dirty worktrees, or .tillr/state.db.
func gcFace(args []string) int {
	fs := newFlagSet("gc")
	root := fs.String("root", "", "the repository whose .tillr/ directory should be garbage-collected")
	storePath := fs.String("store", "", "the store (default <root>/.tillr/state.db)")
	laneRoot := fs.String("lane-root", "", "additional lane root directory to inspect (optional)")
	retainAgeRaw := fs.String("retain-age", "7d", "retain terminal lane and loop run directories newer than this duration (e.g. 7d, 24h, 0)")
	maxLoopRuns := fs.Int("max-loop-runs", dirgc.DefaultMaxLoopRuns, "maximum number of terminal .tillr/loop/run-* directories to retain (0 disables count cap)")
	maxItems := fs.Int("max-items", 0, "maximum number of directories to prune in this pass (0 = unbounded)")
	rollRoot := fs.String("roll-root", "", "additional directory whose stale tillr-roll-*/tillr-build-* directories are pruned (optional)")
	durableWorktreeRoot := fs.String("durable-worktree-root", "", "additional directory whose stale clean linked worktrees of this repository are pruned (optional)")
	dryRun := fs.Bool("dry-run", false, "report what would be pruned without deleting anything")
	asJSON := fs.Bool("json", false, "emit the GC report as JSON")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *root == "" {
		return fail(drain.Usagef("gc needs --root <repository>"))
	}
	retainAge, err := dirgc.ParseDuration(*retainAgeRaw)
	if err != nil {
		return fail(drain.Usagef("gc --retain-age: %v", err))
	}
	if *maxLoopRuns < 0 {
		return fail(drain.Usagef("gc --max-loop-runs must be >= 0, got %d", *maxLoopRuns))
	}
	if *maxItems < 0 {
		return fail(drain.Usagef("gc --max-items must be >= 0, got %d", *maxItems))
	}
	if *storePath == "" {
		*storePath = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*storePath); err != nil {
		return fail(openFailure(err))
	}

	repositorySettings, err := settings.Read(*root)
	if err != nil {
		return fail(err)
	}
	diskBudget := repositorySettings.Worktrees.EffectiveDiskBudgetBytes(0)
	if repositorySettings.Worktrees.DiskBudgetSet {
		diskBudget = repositorySettings.Worktrees.DiskBudgetBytes
	} else if repositorySettings.Drain.WorktreeDiskBudgetSet {
		diskBudget = repositorySettings.Drain.WorktreeDiskBudget
	} else {
		limit, limitErr := standaloneRunningAgentLimit(context.Background(), *storePath)
		if limitErr != nil {
			return fail(limitErr)
		}
		diskBudget = repositorySettings.Worktrees.EffectiveDiskBudgetBytes(limit)
	}
	var probeErr error
	rep, err := dirgc.Run(context.Background(), drain.PendingCheckoutLanes, dirgc.Options{
		Root:                               *root,
		Store:                              *storePath,
		LaneRoot:                           *laneRoot,
		LoopDir:                            drainmodel.LoopDir(*root),
		RetainAge:                          retainAge,
		RetainAgeSet:                       true,
		MaxLoopRuns:                        *maxLoopRuns,
		MaxLoopRunsSet:                     true,
		MaxItemsPerPass:                    *maxItems,
		WorktreeDiskBudgetBytes:            diskBudget,
		WorktreePreservePaths:              repositorySettings.Pool.PreservePaths,
		TrunkRef:                           repositorySettings.TrunkRef(),
		DryRun:                             *dryRun,
		Now:                                time.Now().UTC(),
		HasLiveProcess:                     drain.LiveChildProcessChecker(*storePath, func(err error) { probeErr = err }),
		RollScanRoots:                      optionalRoots(*rollRoot),
		IncludeDefaultRollRoots:            true,
		DurableWorktreeRoots:               optionalRoots(*durableWorktreeRoot),
		IncludeDefaultDurableWorktreeRoots: true,
	})
	if err != nil {
		return fail(err)
	}

	if probeErr != nil {
		rep.Errors = append(rep.Errors, probeErr.Error())
	}

	slotOpts := detachedpool.RecoverOptions{
		RepoRoot: *root,
		LaneRoot: *laneRoot,
		DryRun:   *dryRun,
	}
	if *maxItems > 0 {
		slotOpts.MaxPerPass = *maxItems
	}
	slotRep, slotErr := drain.RecoverAbandonedDetachedSlots(context.Background(), slotOpts)
	for _, entry := range slotRep.Reclaimed {
		rep.PrunedDetachedSlots = append(rep.PrunedDetachedSlots, dirgc.Entry{
			Kind: "detached-slot", Name: entry.Name, Path: entry.Path, Reason: entry.Reason, Bytes: entry.Bytes,
		})
	}
	for _, entry := range slotRep.Retained {
		rep.Skipped = append(rep.Skipped, dirgc.Entry{
			Kind: "detached-slot", Name: entry.Name, Path: entry.Path, Reason: entry.Reason, Bytes: entry.Bytes,
		})
	}
	rep.DeferredCount += slotRep.DeferredCount
	rep.FreedBytes += slotRep.FreedBytes
	rep.Errors = append(rep.Errors, slotRep.Errors...)
	if slotErr != nil && len(slotRep.Errors) == 0 {
		rep.Errors = append(rep.Errors, slotErr.Error())
	}

	if *asJSON {
		raw, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return fail(drain.Internalf("encoding gc report: %v", err))
		}
		fmt.Println(string(raw))
		return record.ExitOK
	}

	verb := "pruned"
	if rep.DryRun {
		verb = "would prune"
	}
	fmt.Printf("gc: %s %d lane dir(s), %d terminal artifact(s), %d loop run dir(s), %d detached slot(s) (%s); kept %d loop run(s), skipped %d",
		verb,
		len(rep.PrunedLanes),
		len(rep.PrunedArtifacts),
		len(rep.PrunedLoopRuns),
		len(rep.PrunedDetachedSlots),
		worktreebudget.FormatBytes(rep.FreedBytes),
		rep.KeptLoopRuns,
		len(rep.Skipped),
	)
	if rep.DeferredCount > 0 {
		fmt.Printf(", deferred %d", rep.DeferredCount)
	}
	fmt.Println()
	for _, e := range rep.PrunedLanes {
		fmt.Printf("  %s lane %s (%s, %s)\n", verb, e.Name, e.Reason, worktreebudget.FormatBytes(e.Bytes))
	}
	for _, e := range rep.PrunedArtifacts {
		fmt.Printf("  %s artifact %s (%s, %s)\n", verb, e.Name, e.Reason, worktreebudget.FormatBytes(e.Bytes))
	}
	for _, e := range rep.PrunedLoopRuns {
		fmt.Printf("  %s loop-run %s (%s, %s)\n", verb, e.Name, e.Reason, worktreebudget.FormatBytes(e.Bytes))
	}
	for _, e := range rep.PrunedRollDirs {
		fmt.Printf("  %s roll-dir %s (%s, %s)\n", verb, e.Name, e.Reason, worktreebudget.FormatBytes(e.Bytes))
	}
	for _, e := range rep.PrunedDurableWorktrees {
		fmt.Printf("  %s durable-worktree %s (%s, %s)\n", verb, e.Name, e.Reason, worktreebudget.FormatBytes(e.Bytes))
	}
	for _, e := range rep.PrunedDetachedSlots {
		fmt.Printf("  %s detached-slot %s (%s, %s)\n", verb, e.Name, e.Reason, worktreebudget.FormatBytes(e.Bytes))
	}
	for _, errMsg := range rep.Errors {
		fmt.Fprintf(os.Stderr, "tillr-drain gc: %s\n", errMsg)
	}
	return record.ExitOK
}

func standaloneRunningAgentLimit(ctx context.Context, storePath string) (int, error) {
	stored, err := runtimeconfig.Read(ctx, storePath)
	if err != nil {
		return 0, fmt.Errorf("gc: reading runtime config: %w", err)
	}
	if row, ok := stored[runtimeconfig.OrdinaryLanes]; ok {
		return asInt(row.Value), nil
	}

	db, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return 0, fmt.Errorf("gc: opening store for running agent limit: %w", err)
	}
	defer db.Close()
	count := 0
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		var hasLanes string
		if err := r.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'lanes'`).Scan(&hasLanes); err != nil {
			return nil
		}
		return r.QueryRow(`SELECT COUNT(*) FROM lanes WHERE lane_id NOT LIKE 'express-%' AND lane_id NOT LIKE 'desk-%'`).Scan(&count)
	})
	if err != nil {
		return 0, fmt.Errorf("gc: counting ordinary lanes: %w", err)
	}
	if count > 0 {
		return count, nil
	}
	return 2, nil
}
