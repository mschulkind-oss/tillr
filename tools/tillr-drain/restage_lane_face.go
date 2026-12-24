package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/record"
)

// restageLaneFace is `tillr-drain restage-lane` (D-OD22). With only --item and --run it prints
// the lane evidence and the exact acting command; with --head, --item-base and --trunk it acts.
func restageLaneFace(args []string) int {
	fs := newFlagSet("restage-lane")
	root := fs.String("root", ".", "the repository holding the held lane")
	path := fs.String("store", "", "the existing store (default <root>/.tillr/state.db)")
	laneRoot := fs.String("lane-root", "", "the lanes directory (default <root>/.tillr/items, or <root>/.tillr/lanes if it exists)")
	itemID := fs.String("item", "", "the item held by stale-base")
	runID := fs.String("run", "", "the held run the hold names")
	head := fs.String("head", "", "the lane HEAD the check printed (full commit ID)")
	itemBase := fs.String("item-base", "", "the lane item_base_sha the check printed (full commit ID)")
	trunk := fs.String("trunk", "", "the trunk tip the check printed (full commit ID)")
	why := fs.String("why", "", "the operator's explanation, retained in the record (acting form)")
	by := fs.String("by", "operator", "who acts, retained in the record")
	acknowledge := fs.String("acknowledge", "", "the outcome AuthorizeRetry requires for this run, passed through unchanged (gate-failed or unjudged)")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if strings.TrimSpace(*itemID) == "" || strings.TrimSpace(*runID) == "" {
		return fail(drain.Usagef("restage-lane needs --item <id> and --run <id>"))
	}
	if *root == "" {
		return fail(drain.Usagef("restage-lane needs --root <repository>"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	*laneRoot, _ = resolveLaneRoot(*root, *laneRoot)
	steps := &drain.ProcessSteps{Root: *root, Store: *path, LaneRoot: *laneRoot, Now: time.Now}
	stager := &drain.LaneStager{Root: *root, LaneRoot: *laneRoot, Store: *path, Now: time.Now}
	loop, err := drain.NewLoop(drain.LoopConfig{Root: *root, Store: *path, LaneRoot: *laneRoot, Lanes: []string{"recovery"}, ItemWorktrees: true, Policy: &drain.Policy{}, Steps: steps, Stage: stager, Now: time.Now, Report: os.Stderr})
	if err != nil {
		return fail(err)
	}
	res, err := loop.RestageLane(context.Background(), drain.RestageRequest{
		ItemID: *itemID, RunID: *runID, Head: *head, ItemBase: *itemBase, Trunk: *trunk, Why: *why, By: *by, Acknowledge: *acknowledge,
	})
	if err != nil {
		return fail(err)
	}
	if res.Acted {
		fmt.Printf("restaged lane %s onto trunk %s; its unlanded HEAD %s is saved at %s; one retry is authorized for run %s\n",
			res.Lane, shortCommit(res.Trunk), shortCommit(res.Head), res.PreservedRef, *runID)
		return record.ExitOK
	}
	fmt.Printf("lane %s is ready to restage; run this to act:\n  tillr-drain restage-lane --root %s --item %s --run %s --head %s --item-base %s --trunk %s --why %q\n",
		res.Lane, *root, *itemID, *runID, res.Head, res.ItemBase, res.Trunk, "<why this restage is right>")
	return record.ExitOK
}

func shortCommit(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
