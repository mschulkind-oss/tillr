package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/rewritehistory"
	"github.com/mschulkind-oss/tillr/record"
)

// rewriteHistoryFace carries the store, waiting candidates, worktrees, and refs across a
// trunk history rewrite using `--commit-map` and scrub-safe ref hygiene.
func rewriteHistoryFace(args []string) int {
	fs := newFlagSet("rewrite-history")
	root := fs.String("root", "", "the repository whose trunk was rewritten (required)")
	path := fs.String("store", "", "the store holding the drain state (default <root>/.tillr/state.db)")
	laneRoot := fs.String("lane-root", "", "the lane/item worktree root (default <root>/.tillr/lanes or <root>/.tillr/items)")
	commitMap := fs.String("commit-map", "", "path to the `<old-sha> <new-sha>` commit map (required)")
	trunk := fs.String("trunk", "refs/heads/main", "the rewritten trunk ref")
	oldTip := fs.String("old-tip", "", "the pre-rewrite trunk tip (default from trunk_history.observed_tip)")
	keepRefs := fs.String("keep-refs", "", "optional ref prefix holding pre-rewritten candidate commits")
	by := fs.String("by", "operator", "who runs rewrite-history")
	why := fs.String("why", "rewrite-history", "why the rewrite was made")
	nowFlag := fs.String("now", "", "optional injected clock, RFC 3339")
	allowOldRefs := fs.Bool("allow-old-refs", false, "allow surviving ended/held/recovery refs that still reach unmapped pre-rewrite commits")
	dropMissing := fs.Bool("drop-missing-candidates", false, "reset candidates whose old head is missing and unmapped back to in-queue on the new trunk")
	jsonOut := fs.Bool("json", false, "emit JSON result")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *root == "" || *commitMap == "" {
		return fail(drain.Usagef("rewrite-history needs --root <repository> and --commit-map <path>"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(openFailure(err))
	}
	var at time.Time
	if *nowFlag != "" {
		parsed, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			return fail(drain.Usagef("--now %q is not an RFC 3339 timestamp: %v", *nowFlag, err))
		}
		at = parsed.UTC()
	}

	res, err := rewritehistory.RewriteHistory(context.Background(), rewritehistory.Request{
		Root:                  *root,
		Store:                 *path,
		LaneRoot:              *laneRoot,
		CommitMapPath:         *commitMap,
		TrunkRef:              *trunk,
		OldTip:                *oldTip,
		KeepRefsPrefix:        *keepRefs,
		By:                    *by,
		Why:                   *why,
		Now:                   at,
		AllowOldRefs:          *allowOldRefs,
		DropMissingCandidates: *dropMissing,
	})
	if err != nil {
		return fail(&drainmodel.ExitError{Code: 1, Msg: err.Error()})
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return fail(err)
		}
		return record.ExitOK
	}
	fmt.Printf("rewrote trunk history %s -> %s (%d mapped commits, %d carried, %d conflicted, %d preserved, %d refs deleted, %d refs moved)\n",
		res.OldTip, res.NewTip, res.MappedCommits, len(res.CarriedCandidates), len(res.ConflictedCandidates),
		len(res.PreservedRuns), len(res.DeletedRefs), len(res.MovedRefs))
	for _, c := range res.OrphanedDocCitations {
		fmt.Printf("orphaned doc citation: %s:%d: %s -> %s\n", c.Path, c.Line, c.Cited, c.Old)
	}
	if res.LoopDiffNotice {
		fmt.Println("note: gitignored local diff.patch files remain under .tillr/loop/ (not pushed by git)")
	}
	return record.ExitOK
}
