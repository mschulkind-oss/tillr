package planner

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/steps"
	"github.com/mschulkind-oss/tillr-drain/redcap"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const RepairHeldKind = "drain.repair-held"

func init() {
	if err := event.Register(RepairHeldKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

type DirtyHold struct {
	Root      string                `json:"root"`
	Candidate judgesettle.Candidate `json:"candidate"`
}

// Paths rechecks the candidate's change reapplied onto today's trunk, never the stale
// original path set. A conflict must reach Land's conflict handling; it is not
// evidence that owner dirt is still blocking a clean landing.
func (h *DirtyHold) Paths(ctx context.Context) ([]string, error) {
	return lanepool.DirtyHoldPaths(ctx, h.Root, h.Candidate.BaseRef, h.Candidate.BaseSHA, h.Candidate.HeadSHA, h.Candidate.RunID)
}

type RedCapHold struct {
	Root      string                `json:"root"`
	Store     string                `json:"store,omitempty"`
	Candidate judgesettle.Candidate `json:"candidate"`
	Cap       redcap.Hold           `json:"cap"`
}

func (h *RedCapHold) Current(ctx context.Context, _ *store.Reader, at time.Time) (*redcap.Hold, error) {
	ref := h.Candidate.BaseRef
	if ref == "" {
		ref = lanepool.TrunkBranchFor(h.Root)
	}
	if redcap.Exempt(ref, h.Candidate.ItemID) {
		return nil, nil
	}
	tip, err := gatespans.HeavyGitOutput(ctx, h.Root, "rev-parse", ref+"^{commit}")
	if err != nil {
		return nil, err
	}
	// The lander already found a nonempty change at ObservedTrunk. A different
	// tip may now carry that change; let the locked lander check supersession
	// once on each new tip rather than holding completed work until green moves.
	if tip != h.Candidate.ObservedTrunk {
		return nil, nil
	}
	policy, _, err := redcap.ReadGatePolicy(h.Root)
	if err != nil {
		return nil, err
	}
	if !policy.RedCap.Enabled {
		return nil, nil
	}
	dir, err := heavy.Directory(ctx, h.Root)
	if err != nil {
		return nil, err
	}
	activeChecks, _ := heavy.ReadActiveHeavyDeclarations(h.Root)
	wm, err := heavy.ReadCheckWatermarks(ctx, h.Root, dir, h.Store, activeChecks)
	if err != nil {
		return nil, err
	}
	if len(h.Cap.OverlappingChecks) > 0 {
		allGreen := true
		for _, id := range h.Cap.OverlappingChecks {
			c, ok := wm.Checks[id]
			if ok && c.Status != "green" {
				allGreen = false
				break
			}
		}
		if allGreen {
			return nil, nil
		}
	}
	if h.Candidate.BaseSHA == "" || h.Candidate.HeadSHA == "" {
		return &h.Cap, nil
	}
	diffOut, err := gatespans.HeavyGitOutput(ctx, h.Root, "diff-tree", "--no-commit-id", "--name-only", "-r", h.Candidate.BaseSHA, h.Candidate.HeadSHA)
	if err != nil {
		return nil, err
	}
	var scope []string
	for _, line := range strings.Split(diffOut, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			scope = append(scope, line)
		}
	}
	return redcap.CheckRepo(ctx, h.Root, h.Store, ref, tip, scope, nil, h.Candidate.ItemID, at)
}

type RepairHold struct {
	ItemID     string `json:"item_id"`
	Cause      string `json:"cause"`
	NextAction string `json:"next_action"`
	// TrunkSHA retains the third input to the original conflicted merge even
	// when later landings move the trunk before an operator inspects the cause.
	TrunkSHA     string                `json:"trunk_sha"`
	Candidate    judgesettle.Candidate `json:"candidate"`
	Conflict     steps.LandOutcome     `json:"conflict"`
	Inputs       runhistory.RunInputs  `json:"inputs"`
	Template     string                `json:"template,omitempty"`
	TemplateHash string                `json:"template_hash,omitempty"`
}

// RepairTemplateHash hashes the template file at path; missing/unreadable template
// inputs are themselves a stable value, so correcting them reopens the repair.
func RepairTemplateHash(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return drainmodel.InputHash(err.Error())
	}
	return drainmodel.InputHash(string(body))
}

func (h *RepairHold) Unchanged(inputs *runhistory.RunInputs, template *string) (bool, error) {
	path := h.Template
	if template != nil {
		path = *template
	}
	hash, err := RepairTemplateHash(path)
	return inputs == nil || (*inputs == h.Inputs && hash == h.TemplateHash), err
}
