package planner

import (
	"os/exec"
	"strings"
	"time"

	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
)

// returnedJudgeLane binds a returned judge finding to the offered checkout still
// holding that exact candidate. A harness handle is not needed to own the work.
func (p *planner) returnedJudgeLane(itemID string, e *ReturnedEnding) string {
	if e == nil || e.Cause != runhistory.ReasonEvalFailed || e.Restart {
		return ""
	}
	ending := p.History.Endings[e.RunID]
	if ending.LaneID == "" || ending.HeadSHA == "" || !p.offersLane(ending.LaneID) {
		return ""
	}
	if p.Tick.ItemWorktrees && ending.LaneID != itemID {
		return ""
	}
	work := p.Works[itemID]
	if work == nil || work.Candidate == nil {
		return ""
	}
	c := work.Candidate
	if c.LaneID != ending.LaneID || c.HeadSHA != ending.HeadSHA || c.Worktree == "" {
		return ""
	}
	var headStr string
	fastStart := time.Now()
	if out, ferr, handled := boundaryPkg.RevParseFast(c.Worktree, "rev-parse", "HEAD"); handled {
		p.Tick.Profile.addSeam("git", time.Since(fastStart), 0)
		if p.Tick.Profile != nil {
			p.Tick.Profile.mu.Lock()
			p.Tick.Profile.Counters.GitBoundaries++
			p.Tick.Profile.mu.Unlock()
		}
		if ferr != nil {
			return ""
		}
		headStr = strings.TrimSpace(out)
	} else {
		start := time.Now()
		head, err := exec.Command("git", "-C", c.Worktree, "rev-parse", "HEAD").Output()
		p.Tick.Profile.addSeam("git", time.Since(start), 0)
		if p.Tick.Profile != nil {
			p.Tick.Profile.mu.Lock()
			p.Tick.Profile.Counters.GitBoundaries++
			p.Tick.Profile.mu.Unlock()
		}
		if err != nil {
			return ""
		}
		headStr = strings.TrimSpace(string(head))
	}
	if headStr != ending.HeadSHA {
		return ""
	}
	return ending.LaneID
}
