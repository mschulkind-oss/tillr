package drain

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/joinmerge"
)

// RetryCandidate is the recorded work and hold an operator retry supersedes.
// Missing commits keep their hold text, but start fresh on the current trunk.
type RetryCandidate struct {
	RunID         string         `json:"run_id"`
	Cause         string         `json:"cause"`
	Detail        string         `json:"detail"`
	BaseSHA       string         `json:"base_sha,omitempty"`
	HeadSHA       string         `json:"head_sha,omitempty"`
	Available     bool           `json:"available"`
	CommitsLost   bool           `json:"commits_lost,omitempty"`
	WorkerSession *WorkerSession `json:"worker_session,omitempty"`
	// ReplayedFrom is the kept head and KeptBaseSHA its recorded item base when the kept
	// work was replayed onto the moved trunk; HeadSHA and BaseSHA are then the replay.
	ReplayedFrom string `json:"replayed_from,omitempty"`
	KeptBaseSHA  string `json:"kept_base_sha,omitempty"`
	// ReplayConflict names the paths where the kept work would not replay onto the moved
	// trunk. The candidate is then unavailable, and the retry starts the item's workflow
	// again from its first step rather than finishing a piece on the bare trunk.
	ReplayConflict []string `json:"replay_conflict,omitempty"`
}

// operatorRetryCandidate is the work an operator retry restores. Beyond retryCandidate's
// judge and obstacle holds, a boundary refusal of a later writing piece of a multi-piece
// workflow keeps the pieces before it: the retried piece starts from the item's kept head,
// replayed onto the trunk when the trunk moved (keptPieceCandidate).
func (p *planner) operatorRetryCandidate(itemID, runID string) *RetryCandidate {
	if c := p.retryCandidate(itemID, runID); c != nil {
		return c
	}
	return p.keptPieceCandidate(itemID, runID)
}

// keptPieceCandidate answers the kept work of a writing piece, after the first, that the
// boundary refused: the refused run's head (pinned when it was abandoned), its item base,
// and the piece's own start, so the boundary measures only the retried piece again. Nil
// keeps the earlier answer — a fresh attempt — when the run was not such a piece or its
// commits are gone.
func (p *planner) keptPieceCandidate(itemID, runID string) *RetryCandidate {
	e, ok := p.history.endings[runID]
	if !ok || e.Step != RefusalFence || e.Restart || (e.ItemID != "" && e.ItemID != itemID) || p.documentRoot == "" {
		return nil
	}
	d := p.inputDecision(runID)
	if d.Workflow == nil || d.NodeIndex <= 0 || d.NodeIndex >= len(d.Workflow.Stages) || d.Workflow.Stages[d.NodeIndex].Access != "write" {
		return nil
	}
	git := func(args ...string) string {
		raw, err := exec.Command("git", append([]string{"-C", p.documentRoot}, args...)...).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
	runFile := func(name string) string {
		raw, _ := os.ReadFile(filepath.Join(RunDir(p.documentRoot, runID), name))
		return strings.TrimSpace(string(raw))
	}
	head := git("rev-parse", "--verify", "--quiet", pinRef(runID)+"^{commit}")
	if head == "" {
		head = git("rev-parse", "--verify", "--quiet", e.HeadSHA+"^{commit}")
	}
	base := runFile(ItemBaseSHAFile)
	if base == "" {
		base = e.BaseSHA
	}
	nodeBase := d.NodeBaseSHA
	if nodeBase == "" {
		nodeBase = runFile(BaseSHAFile)
	}
	if head == "" || base == "" || nodeBase == "" || nodeBase == base {
		return nil
	}
	// The kept pieces must be a line from the item base through the piece's start.
	for _, pair := range [][2]string{{base, nodeBase}, {nodeBase, head}} {
		if exec.Command("git", "-C", p.documentRoot, "merge-base", "--is-ancestor", pair[0], pair[1]).Run() != nil {
			return nil
		}
	}
	c := &RetryCandidate{RunID: runID, Cause: e.Step, Detail: e.Detail, BaseSHA: base, HeadSHA: head, Available: true}
	c.WorkerSession = &WorkerSession{RunID: runID, Workflow: d.Workflow, NodeIndex: d.NodeIndex, NodeBaseSHA: nodeBase, Attempt: d.Attempt, BaseSHA: base, HeadSHA: head}
	tip := ""
	if p.tick.startRefs != nil {
		tip = p.tick.startRefs.tip
	}
	if tip == "" {
		tip = git("rev-parse", "--verify", "--quiet", trunkBranchFor(p.documentRoot)+"^{commit}")
	}
	if tip == "" || tip == base || exec.Command("git", "-C", p.documentRoot, "merge-base", "--is-ancestor", tip, base).Run() == nil {
		return c
	}
	// The trunk moved past the kept work's base: replay the earlier pieces, then the
	// refused piece, so the piece's start is still the earlier pieces' replayed head.
	ctx := context.Background()
	replayedBase, conflict, err := joinmerge.ReplayRange(ctx, p.documentRoot, base, nodeBase, tip)
	replayedHead := ""
	if err == nil && len(conflict) == 0 {
		replayedHead, conflict, err = joinmerge.ReplayRange(ctx, p.documentRoot, nodeBase, head, replayedBase)
	}
	if err != nil {
		return nil
	}
	c.ReplayedFrom, c.KeptBaseSHA = head, base
	if len(conflict) > 0 {
		c.Available, c.ReplayConflict = false, conflict
		c.WorkerSession = nil
		return c
	}
	c.BaseSHA, c.HeadSHA = tip, replayedHead
	c.WorkerSession.BaseSHA, c.WorkerSession.HeadSHA, c.WorkerSession.NodeBaseSHA = tip, replayedHead, replayedBase
	return c
}

func (p *planner) retryCandidate(itemID, runID string) *RetryCandidate {
	e := p.history.endings[runID]
	// Only a recorded judge refusal or obstacle hold restores candidate work.
	// A no-op can carry an unchanged refused head without being an obstacle.
	hold, held := p.history.obstacleEndings[runID]
	held = held && hold.ItemID == itemID
	if e.Restart || e.Step == RefusalReverted || (!held && e.Step != ReasonEvalFailed) {
		return nil
	}
	c := &RetryCandidate{RunID: runID, Cause: e.Step, Detail: e.Detail, BaseSHA: e.BaseSHA, HeadSHA: e.HeadSHA}
	if held && c.Detail == "" {
		c.Detail = hold.Reason
		c.HeadSHA = hold.HeadSHA
	}
	if e.WorkerSession != nil {
		c.BaseSHA, c.HeadSHA = e.WorkerSession.BaseSHA, e.WorkerSession.HeadSHA
		c.WorkerSession = e.WorkerSession
	}
	if c.WorkerSession == nil {
		writer := runID
		if id := p.history.judgeWriters[runID]; id != "" {
			writer = id
		}
		if d := p.inputDecision(writer); d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.Workflow.Stages[d.NodeIndex].Access == "write" {
			c.WorkerSession = &WorkerSession{RunID: writer, Workflow: d.Workflow, NodeIndex: d.NodeIndex, NodeBaseSHA: d.NodeBaseSHA, Attempt: d.Attempt, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA}
		}
	}
	if held {
		// Legacy obstacle holds recorded only a base; abandon kept their commit pinned.
		if c.BaseSHA == "" {
			c.BaseSHA = hold.BaseSHA
		}
		if c.HeadSHA == "" {
			if raw, err := exec.Command("git", "-C", p.documentRoot, "rev-parse", "--verify", pinRef(runID)).Output(); err == nil {
				c.HeadSHA = strings.TrimSpace(string(raw))
			}
		}
		for _, name := range []string{ItemBaseSHAFile, BaseSHAFile} {
			if raw, err := os.ReadFile(filepath.Join(RunDir(p.documentRoot, runID), name)); err == nil && strings.TrimSpace(string(raw)) != "" {
				c.BaseSHA = strings.TrimSpace(string(raw))
				break
			}
		}
	}
	if c.BaseSHA != "" && c.HeadSHA != "" && c.BaseSHA != c.HeadSHA {
		baseErr := exec.Command("git", "-C", p.documentRoot, "cat-file", "-e", c.BaseSHA+"^{commit}").Run()
		headErr := exec.Command("git", "-C", p.documentRoot, "cat-file", "-e", c.HeadSHA+"^{commit}").Run()
		c.Available = baseErr == nil && headErr == nil
		c.CommitsLost = !c.Available
	}
	return c
}

func retryCandidateBrief(c *RetryCandidate) string {
	if c == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n## Retried candidate\n\nPrevious run: %s.\n\nPrevious hold:\n\n%s\n\n", c.RunID, quoteBriefLines(c.Detail))
	if len(c.ReplayConflict) > 0 {
		fmt.Fprintf(&b, "The kept work at %s (original base %s) does not replay cleanly onto the current trunk; it conflicts in:\n\n", c.ReplayedFrom, c.KeptBaseSHA)
		for _, path := range c.ReplayConflict {
			fmt.Fprintf(&b, "- `%s`\n", path)
		}
		b.WriteString("\nThis retry starts the item's workflow again from its first step on the current trunk; the kept commits stay pinned for reference.\n")
		return b.String()
	}
	if c.Available && c.ReplayedFrom != "" {
		fmt.Fprintf(&b, "The trunk moved after this work was kept: kept candidate %s (original base %s) was replayed onto the current trunk %s. ", c.ReplayedFrom, c.KeptBaseSHA, c.BaseSHA)
	}
	if c.Available {
		fmt.Fprintf(&b, "This retry starts from candidate %s with original item base %s. Recheck or repair this work; a new code commit is not required when the recorded findings can be answered by evidence.\n", c.HeadSHA, c.BaseSHA)
	} else if c.CommitsLost {
		fmt.Fprintf(&b, "The previous candidate commits are unreadable (recorded head: %s; original base: %s).\n", c.HeadSHA, c.BaseSHA)
	} else if c.HeadSHA != "" && c.HeadSHA == c.BaseSHA {
		b.WriteString("The previous run left no candidate commit. This retry starts fresh from the current trunk with the recorded hold and the operator's retry reason.\n")
	} else {
		fmt.Fprintf(&b, "The previous candidate is unavailable (recorded head: %s; original base: %s). This retry starts fresh from the current trunk; use the previous hold and the operator's retry reason to finish the work.\n", c.HeadSHA, c.BaseSHA)
	}
	return b.String()
}
