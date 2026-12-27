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
	fmt.Print(restageLaneReport(restageReport{
		Lane: res.Lane, Head: res.Head, ItemBase: res.ItemBase, Trunk: res.Trunk,
		PreservedRef: res.PreservedRef, Recorded: res.Recorded, Resumed: res.Resumed,
	}, *root, *itemID, *runID))
	return record.ExitOK
}

// restageReport is the non-acting outcome restage-lane prints. It is a local copy of the fields
// the face reads, so this file does not name a drain type that the drain contract would have to list.
type restageReport struct {
	Lane, Head, ItemBase, Trunk, PreservedRef string
	Recorded, Resumed                         bool
}

// restageLaneReport is what restage-lane prints when it did not act: the recorded result of a
// finished restage (D-OD22 rule 6, nothing is written), the command that finishes an interrupted
// one (rule 5), or the acting command for a fresh check (rule 1).
func restageLaneReport(res restageReport, root, itemID, runID string) string {
	if res.Recorded {
		return fmt.Sprintf("run %s was already restaged: lane %s is on trunk %s; its unlanded HEAD %s is saved at %s; the one retry was already authorized. Nothing was written.\n",
			runID, res.Lane, shortCommit(res.Trunk), shortCommit(res.Head), res.PreservedRef)
	}
	command := fmt.Sprintf("tillr-drain restage-lane --root %s --item %s --run %s --head %s --item-base %s --trunk %s --why %q",
		root, itemID, runID, res.Head, res.ItemBase, res.Trunk, "<why this restage is right>")
	if res.Resumed {
		return fmt.Sprintf("an interrupted restage of run %s is open for lane %s; run this to finish it:\n  %s\n", runID, res.Lane, command)
	}
	return fmt.Sprintf("lane %s is ready to restage; run this to act:\n  %s\n", res.Lane, command)
}

func shortCommit(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
