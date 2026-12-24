package trunkgreen

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/heavy"
)

const (
	// RebasedBaseFile is the durable receipt written by `tillr-run lane-rebase`
	// in run.DurableDir.
	RebasedBaseFile = "rebased-base.json"

	baseSHAFile     = "base_sha"
	itemBaseSHAFile = "item_base_sha"
)

// RebasedBase is the JSON payload stored in <durableDir>/rebased-base.json.
type RebasedBase struct {
	StagedBaseSHA        string `json:"staged_base_sha"`
	PreviousBaseSHA      string `json:"previous_base_sha"`
	EffectiveBaseSHA     string `json:"effective_base_sha"`
	EffectiveNodeBaseSHA string `json:"effective_node_base_sha,omitempty"`
	RebasedFromHead      string `json:"rebased_from_head"`
	RebasedToHead        string `json:"rebased_to_head"`
	TrunkGreenSeq        int    `json:"trunk_green_seq"`
	TrunkOverlapSeq      int    `json:"trunk_overlap_seq,omitempty"`
	Reconciled           bool   `json:"reconciled,omitempty"`
}

// RebasedBaseSettlement summarizes the verification and base-file update for a run.
type RebasedBaseSettlement struct {
	Present              bool
	Advanced             bool
	PreviousBaseSHA      string
	EffectiveBaseSHA     string
	EffectiveNodeBaseSHA string
	RebasedFromHead      string
	TrunkGreenSeq        int
	TrunkOverlapSeq      int
	Reconciled           bool
}

// ReadRebasedBase reads <durableDir>/rebased-base.json. Returns (RebasedBase{}, false, nil) when absent.
func ReadRebasedBase(durableDir string) (RebasedBase, bool, error) {
	if strings.TrimSpace(durableDir) == "" {
		return RebasedBase{}, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(durableDir, RebasedBaseFile))
	if err != nil {
		if os.IsNotExist(err) {
			return RebasedBase{}, false, nil
		}
		return RebasedBase{}, false, err
	}
	var rb RebasedBase
	if err := json.Unmarshal(raw, &rb); err != nil {
		return RebasedBase{}, false, fmt.Errorf("decoding %s: %w", RebasedBaseFile, err)
	}
	return rb, true, nil
}

// MatchesStagedBase checks only the receipt's staged-base lineage. An off-trunk
// staged base can move the bases only when it is the recorded lane pin and the
// item base is shared by both histories. Once both bases match the result,
// the original pin is no longer present, but re-verification cannot move either base.
func (rb RebasedBase) MatchesStagedBase(ctx context.Context, worktree, laneBase, itemBase string) bool {
	staged := strings.TrimSpace(rb.StagedBaseSHA)
	eff := strings.TrimSpace(rb.EffectiveBaseSHA)
	if isAncestor(ctx, worktree, staged, eff) {
		return true
	}
	if staged == "" || eff == "" || itemBase == "" {
		return false
	}
	if laneBase == rb.effectiveNodeBase() && itemBase == eff {
		return true
	}
	return laneBase == staged && isAncestor(ctx, worktree, itemBase, staged) && isAncestor(ctx, worktree, itemBase, eff)
}

func (rb RebasedBase) effectiveNodeBase() string {
	if nodeBase := strings.TrimSpace(rb.EffectiveNodeBaseSHA); nodeBase != "" {
		return nodeBase
	}
	return strings.TrimSpace(rb.EffectiveBaseSHA)
}

// VerifyAndSettleRebasedBase verifies <durableDir>/rebased-base.json against
// <laneDir>/trunk-green.json, refs/heads/main, and HEAD, then updates base_sha
// and item_base_sha in laneDir (and runDir if present) when advancing.
func VerifyAndSettleRebasedBase(ctx context.Context, worktree, laneDir, durableDir, runDir, mainSHA string) (RebasedBaseSettlement, error) {
	return verifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, runDir, mainSHA, false)
}

// SettleRebasedBaseIgnoringStaleResult is VerifyAndSettleRebasedBase for automatic
// recovery. A rebased_to_head that is no longer an ancestor of HEAD is an obsolete
// result of an earlier rebase; the receipt's effective base is still verified and
// settled, and the stale result head is not required to be on HEAD. Landing-offer
// validation keeps the strict check through VerifyAndSettleRebasedBase.
func SettleRebasedBaseIgnoringStaleResult(ctx context.Context, worktree, laneDir, durableDir, runDir, mainSHA string) (RebasedBaseSettlement, error) {
	return verifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, runDir, mainSHA, true)
}

func verifyAndSettleRebasedBase(ctx context.Context, worktree, laneDir, durableDir, runDir, mainSHA string, ignoreStaleResult bool) (RebasedBaseSettlement, error) {
	rb, ok, err := ReadRebasedBase(durableDir)
	if err != nil || !ok {
		return RebasedBaseSettlement{}, err
	}
	eff := strings.TrimSpace(rb.EffectiveBaseSHA)
	staged := strings.TrimSpace(rb.StagedBaseSHA)
	if eff == "" {
		return RebasedBaseSettlement{}, fmt.Errorf("%s has empty effective_base_sha", RebasedBaseFile)
	}
	if staged == "" {
		return RebasedBaseSettlement{}, fmt.Errorf("%s has empty staged_base_sha", RebasedBaseFile)
	}

	tg, hasTG, err := Read(laneDir)
	if err != nil {
		return RebasedBaseSettlement{}, fmt.Errorf("reading %s: %w", FileName, err)
	}
	if hasTG && strings.TrimSpace(tg.TargetSHA) == "" {
		return RebasedBaseSettlement{}, fmt.Errorf("%s has empty target_sha for %s", FileName, RebasedBaseFile)
	}
	to, hasTO, err := ReadOverlap(laneDir)
	if err != nil {
		return RebasedBaseSettlement{}, fmt.Errorf("reading %s: %w", OverlapFileName, err)
	}
	if hasTO && strings.TrimSpace(to.TargetSHA) == "" {
		return RebasedBaseSettlement{}, fmt.Errorf("%s has empty target_sha for %s", OverlapFileName, RebasedBaseFile)
	}

	if !gitObjectExists(ctx, worktree, eff+"^{commit}") {
		return RebasedBaseSettlement{}, fmt.Errorf("%s effective_base_sha %s is not a valid commit", RebasedBaseFile, eff)
	}

	trunkTip := "refs/heads/main"
	if !gitObjectExists(ctx, worktree, trunkTip+"^{commit}") {
		if strings.TrimSpace(mainSHA) != "" {
			trunkTip = strings.TrimSpace(mainSHA)
		} else {
			return RebasedBaseSettlement{}, fmt.Errorf("refs/heads/main does not exist to verify %s", RebasedBaseFile)
		}
	}
	if !isAncestor(ctx, worktree, eff, trunkTip) {
		return RebasedBaseSettlement{}, fmt.Errorf("%s effective_base_sha %s is not an ancestor of %s", RebasedBaseFile, eff, trunkTip)
	}
	curBase := readTrimmed(filepath.Join(laneDir, baseSHAFile))
	curItemBase := readTrimmed(filepath.Join(laneDir, itemBaseSHAFile))
	if curItemBase != "" {
		if !isAncestor(ctx, worktree, curItemBase, "HEAD") {
			return RebasedBaseSettlement{}, fmt.Errorf("item_base_sha %s is not an ancestor of HEAD", curItemBase)
		}
		// D-OD19 rule 1: an item base behind the effective base settles forward whether or not
		// it is behind the staged base. Ahead and diverged item bases are settled by the drain
		// (settleItemBaseOnTrunkHistory) before this check; here they still refuse.
		if curItemBase != eff && !isAncestor(ctx, worktree, curItemBase, eff) {
			return RebasedBaseSettlement{}, fmt.Errorf("item_base_sha %s is not on the staged/effective base lineage", curItemBase)
		}
	}
	previous := strings.TrimSpace(rb.PreviousBaseSHA)
	if previous != "" {
		if !gitObjectExists(ctx, worktree, previous+"^{commit}") {
			return RebasedBaseSettlement{}, fmt.Errorf("%s previous_base_sha %s is not a valid commit", RebasedBaseFile, previous)
		}
		if !isAncestor(ctx, worktree, previous, eff) {
			return RebasedBaseSettlement{}, fmt.Errorf("%s previous_base_sha %s is not an ancestor of effective_base_sha %s", RebasedBaseFile, previous, eff)
		}
	}
	if from := strings.TrimSpace(rb.RebasedFromHead); from != "" {
		if !gitObjectExists(ctx, worktree, from+"^{commit}") {
			return RebasedBaseSettlement{}, fmt.Errorf("%s rebased_from_head %s is not a valid commit", RebasedBaseFile, from)
		}
		if !isAncestor(ctx, worktree, staged, from) {
			return RebasedBaseSettlement{}, fmt.Errorf("%s staged_base_sha %s is not an ancestor of rebased_from_head %s", RebasedBaseFile, staged, from)
		}
	}
	if to := strings.TrimSpace(rb.RebasedToHead); to != "" {
		if !gitObjectExists(ctx, worktree, to+"^{commit}") {
			return RebasedBaseSettlement{}, fmt.Errorf("%s rebased_to_head %s is not a valid commit", RebasedBaseFile, to)
		}
		if !ignoreStaleResult && !isAncestor(ctx, worktree, to, "HEAD") {
			return RebasedBaseSettlement{}, fmt.Errorf("%s rebased_to_head %s is not an ancestor of HEAD", RebasedBaseFile, to)
		}
	}
	if !rb.MatchesStagedBase(ctx, worktree, curBase, curItemBase) {
		return RebasedBaseSettlement{}, fmt.Errorf("%s staged_base_sha %s is not an ancestor of effective_base_sha %s", RebasedBaseFile, staged, eff)
	}
	authTarget := ""
	authSource := FileName
	if hasTG && strings.TrimSpace(tg.TargetSHA) != "" && tg.State != StateBaseProved {
		tgTarget := strings.TrimSpace(tg.TargetSHA)
		if isAncestor(ctx, worktree, tgTarget, trunkTip) {
			authTarget = tgTarget
		}
	}
	staleOverlap := false
	if hasTO && strings.TrimSpace(to.TargetSHA) != "" {
		toTarget := strings.TrimSpace(to.TargetSHA)
		if isAncestor(ctx, worktree, toTarget, trunkTip) {
			if authTarget == "" || isAncestor(ctx, worktree, authTarget, toTarget) {
				authTarget = toTarget
				authSource = OverlapFileName
			}
		} else {
			staleOverlap = true
		}
	}
	if authTarget != "" {
		if !isAncestor(ctx, worktree, eff, authTarget) {
			return RebasedBaseSettlement{}, fmt.Errorf("%s effective_base_sha %s is not at or behind %s target_sha %s", RebasedBaseFile, eff, authSource, authTarget)
		}
	}
	if !isAncestor(ctx, worktree, eff, "HEAD") {
		return RebasedBaseSettlement{}, fmt.Errorf("%s effective_base_sha %s is not an ancestor of HEAD", RebasedBaseFile, eff)
	}

	nodeEff := rb.effectiveNodeBase()
	if nodeEff != eff {
		if !gitObjectExists(ctx, worktree, nodeEff+"^{commit}") {
			return RebasedBaseSettlement{}, fmt.Errorf("%s effective_node_base_sha %s is not a valid commit", RebasedBaseFile, nodeEff)
		}
		if !isAncestor(ctx, worktree, eff, nodeEff) {
			return RebasedBaseSettlement{}, fmt.Errorf("%s effective_base_sha %s is not an ancestor of effective_node_base_sha %s", RebasedBaseFile, eff, nodeEff)
		}
		if !isAncestor(ctx, worktree, nodeEff, "HEAD") {
			return RebasedBaseSettlement{}, fmt.Errorf("%s effective_node_base_sha %s is not an ancestor of HEAD", RebasedBaseFile, nodeEff)
		}
	}

	prev := curItemBase
	if prev == "" {
		prev = curBase
	}
	if prev == "" {
		prev = strings.TrimSpace(rb.PreviousBaseSHA)
	}
	if prev == "" {
		prev = staged
	}

	advanced := curBase != nodeEff || curItemBase != eff
	if advanced {
		if err := writeAtomic(laneDir, baseSHAFile, []byte(nodeEff+"\n")); err != nil {
			return RebasedBaseSettlement{}, err
		}
		if err := writeAtomic(laneDir, itemBaseSHAFile, []byte(eff+"\n")); err != nil {
			return RebasedBaseSettlement{}, err
		}
		if runDir != "" {
			if info, statErr := os.Stat(runDir); statErr == nil && info.IsDir() {
				if err := writeAtomic(runDir, baseSHAFile, []byte(nodeEff+"\n")); err != nil {
					return RebasedBaseSettlement{}, err
				}
				if err := writeAtomic(runDir, itemBaseSHAFile, []byte(eff+"\n")); err != nil {
					return RebasedBaseSettlement{}, err
				}
			}
		}
	}

	if staleOverlap {
		_ = ResetOverlap(laneDir)
	}

	return RebasedBaseSettlement{
		Present:              true,
		Advanced:             advanced,
		PreviousBaseSHA:      prev,
		EffectiveBaseSHA:     eff,
		EffectiveNodeBaseSHA: nodeEff,
		RebasedFromHead:      strings.TrimSpace(rb.RebasedFromHead),
		TrunkGreenSeq:        rb.TrunkGreenSeq,
		TrunkOverlapSeq:      rb.TrunkOverlapSeq,
		Reconciled:           rb.Reconciled,
	}, nil
}

func isAncestor(ctx context.Context, root, ancestor, descendant string) bool {
	if ancestor == "" || descendant == "" {
		return false
	}
	if _, err, handled := heavy.RevParseFast(root, "merge-base", "--is-ancestor", ancestor, descendant); handled {
		return err == nil
	}
	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", root, "merge-base", "--is-ancestor", ancestor, descendant)
	return cmd.Run() == nil
}

func readTrimmed(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}
