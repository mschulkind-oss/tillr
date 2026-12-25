package planner

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
)

// TestUnleasedKeptWithoutWorktreeReleasesLaneHold pins the stranded-reservation case:
// a kept candidate with no live lease and no item worktree on disk must not hold its
// lane for dispatch, while any one of the three facts restoring the hold must keep it.
func TestUnleasedKeptWithoutWorktreeReleasesLaneHold(t *testing.T) {
	t.Parallel()
	kept := &PendingWork{Decision: Decision{ItemID: "item-a", LaneID: "item-a"}, Candidate: &judgesettle.Candidate{}, LaneKeepReason: "boundary violation needs the original checkout for inspection"}
	onDisk := &worktreebudget.Snapshot{Items: map[string]worktreebudget.ItemUsage{"item-a": {LaneID: "item-a", HasWorktree: true}}}
	gone := &worktreebudget.Snapshot{Items: map[string]worktreebudget.ItemUsage{}}
	tests := []struct {
		name  string
		tick  Pass
		work  *PendingWork
		lease bool
		want  bool
	}{
		{"zero lease, no worktree", Pass{ItemWorktrees: true, WorktreeSnapshot: gone}, kept, false, true},
		{"worktree still on disk", Pass{ItemWorktrees: true, WorktreeSnapshot: onDisk}, kept, false, false},
		{"live lease holds the lane", Pass{ItemWorktrees: true, WorktreeSnapshot: gone}, kept, true, false},
		{"not kept", Pass{ItemWorktrees: true, WorktreeSnapshot: gone}, &PendingWork{Decision: kept.Decision, Candidate: &judgesettle.Candidate{}}, false, false},
		{"no snapshot", Pass{ItemWorktrees: true}, kept, false, false},
		{"not item worktrees", Pass{WorktreeSnapshot: gone}, kept, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := unleasedKeptWithoutWorktree(tt.tick, tt.work, tt.lease); got != tt.want {
				t.Fatalf("unleasedKeptWithoutWorktree = %v, want %v", got, tt.want)
			}
		})
	}
}
