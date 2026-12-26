package run

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

// LaneRebaseOptions configures an in-run `tillr-run lane-rebase` invocation.
type LaneRebaseOptions struct {
	Worktree   string
	LaneDir    string
	DurableDir string
	StagedBase string
	Reconcile  bool
}

// LaneRebaseResult is the structured outcome of `tillr-run lane-rebase`.
type LaneRebaseResult struct {
	Status               string   `json:"status"`
	StagedBaseSHA        string   `json:"staged_base_sha"`
	PreviousBaseSHA      string   `json:"previous_base_sha"`
	EffectiveBaseSHA     string   `json:"effective_base_sha"`
	EffectiveNodeBaseSHA string   `json:"effective_node_base_sha,omitempty"`
	RebasedFromHead      string   `json:"rebased_from_head"`
	RebasedToHead        string   `json:"rebased_to_head"`
	TrunkGreenSeq        int      `json:"trunk_green_seq"`
	TrunkOverlapSeq      int      `json:"trunk_overlap_seq,omitempty"`
	ConflictingPaths     []string `json:"conflicting_paths,omitempty"`
	ConflictingCommits   []string `json:"conflicting_commits,omitempty"`
	Message              string   `json:"message"`
}

type trunkGreenFile struct {
	Seq           int    `json:"seq"`
	State         string `json:"state"`
	StagedBaseSHA string `json:"staged_base_sha"`
	TargetSHA     string `json:"target_sha"`
}

// LaneRebase validates <lane>/trunk-green.json, rebases the lane worktree onto
// target_sha using --autostash, and atomically records rebased-base.json in
// run.DurableDir.
func LaneRebase(ctx context.Context, opts LaneRebaseOptions) (LaneRebaseResult, error) {
	worktree, laneDir, durableDir, stagedBase, stagedNodeBase, err := resolveLaneRebasePaths(opts)
	if err != nil {
		return LaneRebaseResult{}, err
	}

	// Parallel writer fan-out guard (D-GP16).
	if filepath.Base(filepath.Dir(filepath.Dir(worktree))) == "nodes" {
		return LaneRebaseResult{}, Usagef("lane-rebase is disabled inside parallel per-node checkouts")
	}

	gitBin, err := resolveRealGit()
	if err != nil {
		return LaneRebaseResult{}, Externalf("resolving real git binary: %v", err)
	}

	trunkRef, err := resolveLaneRebaseTrunkRef(worktree, laneDir)
	if err != nil {
		return LaneRebaseResult{}, err
	}

	tg, hasTG, err := readLaneTrunkGreenOptional(laneDir)
	if err != nil {
		return LaneRebaseResult{}, err
	}
	to, hasTO, err := ReadTrunkOverlap(laneDir)
	if err != nil {
		return LaneRebaseResult{}, Externalf("reading trunk-overlap.json in %s: %v", laneDir, err)
	}

	targetSHA := ""
	tgSeq := 0
	toSeq := 0
	if hasTG && strings.TrimSpace(tg.TargetSHA) != "" && tg.State != "base-proved" {
		targetSHA = strings.TrimSpace(tg.TargetSHA)
		tgSeq = tg.Seq
	}
	if hasTO && strings.TrimSpace(to.TargetSHA) != "" {
		toTarget := strings.TrimSpace(to.TargetSHA)
		if targetSHA == "" {
			targetSHA = toTarget
			toSeq = to.Seq
		} else if targetSHA == toTarget {
			toSeq = to.Seq
		} else if _, ancErr := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", targetSHA, toTarget); ancErr == nil {
			targetSHA = toTarget
			toSeq = to.Seq
		}
	}
	if targetSHA == "" {
		trunkSHA, trunkErr := gitOut(ctx, gitBin, worktree, "rev-parse", "--verify", trunkRef)
		if trunkErr != nil {
			if !hasTG && !hasTO {
				return LaneRebaseResult{}, Externalf("no trunk-green.json or trunk-overlap.json found in %s and %s could not be resolved: %v", laneDir, trunkRef, trunkErr)
			}
		} else {
			targetSHA = trunkSHA
		}
	}
	if targetSHA == "" {
		return LaneRebaseResult{}, Externalf("trunk-green.json and trunk-overlap.json have empty target_sha")
	}

	effectiveBase := ResolveEffectiveBase(durableDir, stagedBase)
	if effectiveBase == "" {
		return LaneRebaseResult{}, Usagef("staged base SHA is required (TILLR_GOAL_BASE or --base)")
	}
	// A restage after a refused landing pins the staged base at the refused lane commit, which is
	// not on the trunk. When that commit is not an ancestor of the target, the item's own base is
	// the lineage boundary, provided it sits below the pinned commit and the target.
	if _, ancErr := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", effectiveBase, targetSHA); ancErr != nil {
		if itemBase := readTrimmedFile(filepath.Join(laneDir, "item_base_sha")); itemBase != "" && itemBase != effectiveBase {
			_, belowPinned := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", itemBase, effectiveBase)
			_, belowTarget := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", itemBase, targetSHA)
			if belowPinned == nil && belowTarget == nil {
				effectiveBase = itemBase
				if stagedNodeBase == stagedBase {
					stagedNodeBase = itemBase
				}
			}
		}
	}
	effectiveNodeBase := ResolveEffectiveNodeBase(durableDir, stagedNodeBase)
	if effectiveNodeBase == "" {
		effectiveNodeBase = effectiveBase
	}
	if targetSHA == effectiveBase {
		if _, ancErr := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", effectiveBase, "HEAD"); ancErr == nil {
			return LaneRebaseResult{}, Externalf("target_sha (%s) is already the effective base", shortSHA(targetSHA))
		}
	}

	if err := checkNoActiveRebase(ctx, gitBin, worktree); err != nil {
		return LaneRebaseResult{}, err
	}

	rebaseFrom, err := validateTargetAndLineage(ctx, gitBin, worktree, trunkRef, effectiveBase, targetSHA)
	if err != nil {
		return LaneRebaseResult{}, err
	}

	origHead, err := gitOut(ctx, gitBin, worktree, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return LaneRebaseResult{}, Externalf("reading HEAD: %v", err)
	}

	multiNode := effectiveNodeBase != effectiveBase
	if rebaseFrom == targetSHA {
		var newNodeBase string
		if multiNode {
			if _, ancErr := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", effectiveNodeBase, targetSHA); ancErr == nil {
				newNodeBase = targetSHA
			} else {
				newNodeBase = effectiveNodeBase
			}
		}
		rb := RebasedBase{
			StagedBaseSHA:        stagedBase,
			PreviousBaseSHA:      effectiveBase,
			EffectiveBaseSHA:     targetSHA,
			EffectiveNodeBaseSHA: newNodeBase,
			RebasedFromHead:      origHead,
			RebasedToHead:        origHead,
			TrunkGreenSeq:        tgSeq,
			TrunkOverlapSeq:      toSeq,
		}
		if err := WriteRebasedBaseAtomic(durableDir, rb); err != nil {
			return LaneRebaseResult{}, Externalf("writing %s: %v", RebasedBaseFile, err)
		}
		return LaneRebaseResult{
			Status:               "rebased",
			StagedBaseSHA:        stagedBase,
			PreviousBaseSHA:      effectiveBase,
			EffectiveBaseSHA:     targetSHA,
			EffectiveNodeBaseSHA: newNodeBase,
			RebasedFromHead:      origHead,
			RebasedToHead:        origHead,
			TrunkGreenSeq:        tgSeq,
			TrunkOverlapSeq:      toSeq,
			Message:              fmt.Sprintf("HEAD %s already contains %s; advanced base from %s to %s", shortSHA(origHead), shortSHA(targetSHA), shortSHA(effectiveBase), shortSHA(targetSHA)),
		}, nil
	}

	var nodeAncestors []string
	nodeBaseAlreadyInTarget := false
	if multiNode {
		if _, err := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", effectiveBase, effectiveNodeBase); err != nil {
			return LaneRebaseResult{}, Externalf("item base %s is not an ancestor of node base %s", shortSHA(effectiveBase), shortSHA(effectiveNodeBase))
		}
		if _, err := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", effectiveNodeBase, "HEAD"); err != nil {
			return LaneRebaseResult{}, Externalf("node base %s is not an ancestor of HEAD", shortSHA(effectiveNodeBase))
		}
		if _, ancErr := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", effectiveNodeBase, targetSHA); ancErr == nil {
			nodeBaseAlreadyInTarget = true
		} else if out, err := gitOut(ctx, gitBin, worktree, "rev-list", "--reverse", rebaseFrom+".."+effectiveNodeBase); err == nil && out != "" {
			for _, line := range strings.Split(out, "\n") {
				if sha := strings.TrimSpace(line); sha != "" {
					nodeAncestors = append(nodeAncestors, sha)
				}
			}
		}
	}

	var rebaseErr error
	var rewriteMapPath string
	if multiNode && !nodeBaseAlreadyInTarget {
		var hooksDir string
		hooksDir, rewriteMapPath, err = createScratchPostRewriteHook()
		if err != nil {
			return LaneRebaseResult{}, Externalf("creating scratch post-rewrite hook: %v", err)
		}
		defer os.RemoveAll(hooksDir)
		_, rebaseErr = gitOut(ctx, gitBin, worktree, "-c", "core.hooksPath="+hooksDir, "rebase", "--autostash", "--onto", targetSHA, rebaseFrom)
	} else {
		_, rebaseErr = gitOut(ctx, gitBin, worktree, "rebase", "--autostash", "--onto", targetSHA, rebaseFrom)
	}
	if rebaseErr == nil {
		newHead, err := gitOut(ctx, gitBin, worktree, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return LaneRebaseResult{}, Externalf("reading rebased HEAD: %v", err)
		}
		var newNodeBase string
		if multiNode {
			if nodeBaseAlreadyInTarget {
				newNodeBase = targetSHA
			} else {
				newNodeBase, err = resolveMappedNodeBase(rewriteMapPath, effectiveNodeBase, nodeAncestors, targetSHA)
				if err != nil {
					return LaneRebaseResult{}, Externalf("mapping NodeBaseSHA %s: %v", shortSHA(effectiveNodeBase), err)
				}
			}
		}
		rb := RebasedBase{
			StagedBaseSHA:        stagedBase,
			PreviousBaseSHA:      effectiveBase,
			EffectiveBaseSHA:     targetSHA,
			EffectiveNodeBaseSHA: newNodeBase,
			RebasedFromHead:      origHead,
			RebasedToHead:        newHead,
			TrunkGreenSeq:        tgSeq,
			TrunkOverlapSeq:      toSeq,
		}
		if err := WriteRebasedBaseAtomic(durableDir, rb); err != nil {
			return LaneRebaseResult{}, Externalf("writing %s: %v", RebasedBaseFile, err)
		}
		if newHead == targetSHA {
			return LaneRebaseResult{
				Status:               "superseded",
				StagedBaseSHA:        stagedBase,
				PreviousBaseSHA:      effectiveBase,
				EffectiveBaseSHA:     targetSHA,
				EffectiveNodeBaseSHA: newNodeBase,
				RebasedFromHead:      origHead,
				RebasedToHead:        newHead,
				TrunkGreenSeq:        tgSeq,
				TrunkOverlapSeq:      toSeq,
				Message:              fmt.Sprintf("target_sha %s already contains every committed change from %s..%s (orig_head %s); base advanced to %s", shortSHA(targetSHA), shortSHA(rebaseFrom), shortSHA(origHead), shortSHA(origHead), shortSHA(targetSHA)),
			}, nil
		}
		return LaneRebaseResult{
			Status:               "rebased",
			StagedBaseSHA:        stagedBase,
			PreviousBaseSHA:      effectiveBase,
			EffectiveBaseSHA:     targetSHA,
			EffectiveNodeBaseSHA: newNodeBase,
			RebasedFromHead:      origHead,
			RebasedToHead:        newHead,
			TrunkGreenSeq:        tgSeq,
			TrunkOverlapSeq:      toSeq,
			Message:              fmt.Sprintf("rebased %s..%s onto %s (new HEAD %s)", shortSHA(rebaseFrom), shortSHA(origHead), shortSHA(targetSHA), shortSHA(newHead)),
		}, nil
	}

	// Rebase conflicted: capture conflicting paths and commits, then abort cleanly.
	conflicts := conflictingPaths(ctx, gitBin, worktree)
	commits := conflictingCommits(ctx, gitBin, worktree, rebaseFrom, targetSHA, conflicts)

	if _, abortErr := gitOut(ctx, gitBin, worktree, "rebase", "--abort"); abortErr != nil {
		return LaneRebaseResult{}, Externalf("rebase conflicted and git rebase --abort failed: %v (original error: %v)", abortErr, rebaseErr)
	}
	if headAfterAbort, headErr := gitOut(ctx, gitBin, worktree, "rev-parse", "--verify", "HEAD"); headErr == nil && headAfterAbort != origHead {
		_, _ = gitOut(ctx, gitBin, worktree, "reset", "--hard", origHead)
	}

	if !opts.Reconcile {
		res := LaneRebaseResult{
			Status:             "conflict",
			StagedBaseSHA:      stagedBase,
			PreviousBaseSHA:    effectiveBase,
			EffectiveBaseSHA:   effectiveBase,
			RebasedFromHead:    origHead,
			RebasedToHead:      origHead,
			TrunkGreenSeq:      tgSeq,
			TrunkOverlapSeq:    toSeq,
			ConflictingPaths:   conflicts,
			ConflictingCommits: commits,
			Message:            fmt.Sprintf("rebase onto %s conflicted on %d path(s); aborted cleanly back to %s", shortSHA(targetSHA), len(conflicts), shortSHA(origHead)),
		}
		return res, Externalf("lane-rebase onto %s conflicted (%s); aborted cleanly", shortSHA(targetSHA), strings.Join(conflicts, ", "))
	}

	return reconcileOntoTarget(ctx, gitBin, worktree, durableDir, stagedBase, effectiveBase, rebaseFrom, origHead, targetSHA, tgSeq, toSeq, conflicts, commits)
}

func reconcileOntoTarget(ctx context.Context, gitBin, worktree, durableDir, stagedBase, effectiveBase, rebaseFrom, origHead, targetSHA string, tgSeq, toSeq int, conflicts, commits []string) (LaneRebaseResult, error) {
	// Pin orig_head in the run's scratch notes without touching .git/refs/.
	notePath := filepath.Join(durableDir, "reconcile-orig-head")
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		return LaneRebaseResult{}, err
	}
	if err := os.WriteFile(notePath, []byte(origHead+"\n"), 0o644); err != nil {
		return LaneRebaseResult{}, err
	}

	statusOut, statusErr := gitOut(ctx, gitBin, worktree, "status", "--porcelain=v1", "--untracked-files=all")
	if statusErr != nil {
		return LaneRebaseResult{}, Externalf("checking worktree status before --reconcile: %v", statusErr)
	}

	stashed := false
	if strings.TrimSpace(statusOut) != "" {
		if _, stashErr := gitOut(ctx, gitBin, worktree, "stash", "push", "-u", "-m", "tillr-lane-rebase-reconcile"); stashErr != nil {
			return LaneRebaseResult{}, Externalf("stashing dirty work before --reconcile: %v", stashErr)
		}
		stashed = true
		cleanStatus, cleanErr := gitOut(ctx, gitBin, worktree, "status", "--porcelain=v1", "--untracked-files=all")
		if cleanErr != nil {
			return LaneRebaseResult{}, Externalf("checking clean worktree after stash before --reconcile: %v", cleanErr)
		}
		if strings.TrimSpace(cleanStatus) != "" {
			return LaneRebaseResult{}, Externalf("stash did not leave the worktree clean before --reconcile: %s", cleanStatus)
		}
	}

	if _, err := gitOut(ctx, gitBin, worktree, "reset", "--hard", targetSHA); err != nil {
		return LaneRebaseResult{}, Externalf("resetting onto %s for --reconcile: %v", shortSHA(targetSHA), err)
	}

	applyConflicted := false
	if origHead != rebaseFrom {
		diffCmd := exec.CommandContext(ctx, gitBin, "-C", worktree, "diff", "--binary", rebaseFrom, origHead)
		var diffOut, diffErr bytes.Buffer
		diffCmd.Stdout = &diffOut
		diffCmd.Stderr = &diffErr
		if err := diffCmd.Run(); err != nil {
			return LaneRebaseResult{}, Externalf("computing diff %s..%s: %v (%s)", shortSHA(rebaseFrom), shortSHA(origHead), err, strings.TrimSpace(diffErr.String()))
		}
		if diffOut.Len() > 0 {
			applyCmd := exec.CommandContext(ctx, gitBin, "-C", worktree, "apply", "--3way")
			applyCmd.Stdin = &diffOut
			var applyOut, applyErr bytes.Buffer
			applyCmd.Stdout = &applyOut
			applyCmd.Stderr = &applyErr
			if err := applyCmd.Run(); err != nil {
				diagnostic := commandDiagnostics(err, applyOut.String(), applyErr.String())
				updated, conflictErr := conflictingPathsChecked(ctx, gitBin, worktree)
				if conflictErr != nil {
					return LaneRebaseResult{}, Externalf("applying diff %s..%s during --reconcile failed: %s; checking unmerged paths also failed: %v (recovery note: %s)", shortSHA(rebaseFrom), shortSHA(origHead), diagnostic, conflictErr, notePath)
				}
				if len(updated) == 0 {
					return LaneRebaseResult{}, Externalf("applying diff %s..%s during --reconcile failed without unmerged paths: %s (recovery note: %s)", shortSHA(rebaseFrom), shortSHA(origHead), diagnostic, notePath)
				}
				conflicts = updated
				applyConflicted = true
			}
		}
	}

	// A stash retained after an apply conflict must not be mixed into the conflicted index.
	if stashed && !applyConflicted {
		if _, popErr := gitOut(ctx, gitBin, worktree, "stash", "pop"); popErr != nil {
			updated, conflictErr := conflictingPathsChecked(ctx, gitBin, worktree)
			if conflictErr != nil {
				return LaneRebaseResult{}, Externalf("restoring stashed work during --reconcile failed: %v; checking unmerged paths also failed: %v (recovery note: %s)", popErr, conflictErr, notePath)
			}
			if len(updated) == 0 {
				return LaneRebaseResult{}, Externalf("restoring stashed work during --reconcile failed without unmerged paths: %v (recovery note: %s)", popErr, notePath)
			}
			conflicts = updated
		}
	}

	rb := RebasedBase{
		StagedBaseSHA:    stagedBase,
		PreviousBaseSHA:  effectiveBase,
		EffectiveBaseSHA: targetSHA,
		RebasedFromHead:  origHead,
		RebasedToHead:    targetSHA,
		TrunkGreenSeq:    tgSeq,
		TrunkOverlapSeq:  toSeq,
		Reconciled:       true,
	}
	if err := WriteRebasedBaseAtomic(durableDir, rb); err != nil {
		return LaneRebaseResult{}, Externalf("writing %s: %v", RebasedBaseFile, err)
	}

	return LaneRebaseResult{
		Status:             "reconciled",
		StagedBaseSHA:      stagedBase,
		PreviousBaseSHA:    effectiveBase,
		EffectiveBaseSHA:   targetSHA,
		RebasedFromHead:    origHead,
		RebasedToHead:      targetSHA,
		TrunkGreenSeq:      tgSeq,
		TrunkOverlapSeq:    toSeq,
		ConflictingPaths:   conflicts,
		ConflictingCommits: commits,
		Message:            fmt.Sprintf("advanced base to %s and materialized conflict markers from %s (orig_head saved in %s)", shortSHA(targetSHA), shortSHA(origHead), notePath),
	}, nil
}

func resolveLaneRebasePaths(opts LaneRebaseOptions) (worktree, laneDir, durableDir, stagedBase, stagedNodeBase string, err error) {
	worktree = strings.TrimSpace(opts.Worktree)
	if worktree == "" {
		worktree = strings.TrimSpace(os.Getenv("TILLR_TARGET_DIR"))
	}
	if worktree == "" {
		worktree, err = os.Getwd()
		if err != nil {
			return "", "", "", "", "", err
		}
	}
	worktree, err = filepath.Abs(worktree)
	if err != nil {
		return "", "", "", "", "", err
	}

	durableDir = strings.TrimSpace(opts.DurableDir)
	if durableDir == "" {
		durableDir = strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR"))
	}
	if durableDir == "" {
		durableDir = strings.TrimSpace(os.Getenv("TILLR_SCRATCH_DIR"))
	}
	if durableDir == "" {
		return "", "", "", "", "", Usagef("run durable directory is required (YOLO_DURABLE_DIR or --durable-dir)")
	}
	durableDir, err = filepath.Abs(durableDir)
	if err != nil {
		return "", "", "", "", "", err
	}

	laneDir = strings.TrimSpace(opts.LaneDir)
	if laneDir == "" {
		laneRoot := strings.TrimSpace(os.Getenv("TILLR_LANE_ROOT"))
		laneID := strings.TrimSpace(os.Getenv("TILLR_LANE_ID"))
		if laneRoot != "" && laneID != "" {
			laneDir = filepath.Join(laneRoot, laneID)
		}
	}
	if laneDir == "" {
		parent := filepath.Dir(durableDir)
		base := filepath.Base(parent)
		if base == "scratch" || base == "durable" {
			laneDir = filepath.Dir(parent)
		}
	}
	if laneDir == "" {
		laneDir = filepath.Dir(worktree)
	}
	laneDir, err = filepath.Abs(laneDir)
	if err != nil {
		return "", "", "", "", "", err
	}

	stagedBase = strings.TrimSpace(opts.StagedBase)
	if stagedBase == "" {
		stagedBase = readTrimmedFile(filepath.Join(laneDir, "item_base_sha"))
	}
	if stagedBase == "" {
		stagedBase = strings.TrimSpace(os.Getenv("TILLR_GOAL_BASE"))
	}
	if stagedBase == "" {
		stagedBase = readTrimmedFile(filepath.Join(laneDir, "base_sha"))
	}

	stagedNodeBase = readTrimmedFile(filepath.Join(laneDir, "base_sha"))
	if stagedNodeBase == "" {
		stagedNodeBase = strings.TrimSpace(os.Getenv("TILLR_GOAL_BASE"))
	}
	if stagedNodeBase == "" {
		stagedNodeBase = stagedBase
	}
	return worktree, laneDir, durableDir, stagedBase, stagedNodeBase, nil
}

func resolveRebaseHooksBaseDir() string {
	if dir := strings.TrimSpace(os.Getenv("TILLR_EPHEMERAL_DIR")); dir != "" {
		return dir
	}
	return os.TempDir()
}

func createScratchPostRewriteHook() (hooksDir, mapPath string, err error) {
	baseDir := resolveRebaseHooksBaseDir()
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return "", "", err
	}
	hooksDir, err = os.MkdirTemp(baseDir, "lane-rebase-hooks-*")
	if err != nil {
		return "", "", err
	}
	mapPath = filepath.Join(hooksDir, "rewrite-map")
	quotedMap := "'" + strings.ReplaceAll(mapPath, "'", "'\\''") + "'"
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"rebase\" ]; then\n\tcat >> %s\nfi\n", quotedMap)
	hookPath := filepath.Join(hooksDir, "post-rewrite")
	if err := os.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		_ = os.RemoveAll(hooksDir)
		return "", "", err
	}
	return hooksDir, mapPath, nil
}

func resolveMappedNodeBase(rewriteMapPath, oldNodeBase string, nodeAncestors []string, targetSHA string) (string, error) {
	raw, err := os.ReadFile(rewriteMapPath)
	if err != nil {
		if os.IsNotExist(err) {
			return targetSHA, nil
		}
		return "", err
	}
	mapping := make(map[string]string)
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			mapping[fields[0]] = fields[1]
		}
	}
	if mapped := mapping[oldNodeBase]; mapped != "" {
		return mapped, nil
	}
	for i := len(nodeAncestors) - 1; i >= 0; i-- {
		if mapped := mapping[nodeAncestors[i]]; mapped != "" {
			return mapped, nil
		}
	}
	return targetSHA, nil
}

func readLaneTrunkGreenOptional(laneDir string) (trunkGreenFile, bool, error) {
	path := filepath.Join(laneDir, "trunk-green.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return trunkGreenFile{}, false, nil
		}
		return trunkGreenFile{}, false, err
	}
	var tg trunkGreenFile
	if err := json.Unmarshal(raw, &tg); err != nil {
		return trunkGreenFile{}, false, Externalf("decoding %s: %v", path, err)
	}
	return tg, true, nil
}

func resolveRealGit() (string, error) {
	shimBin := strings.TrimSpace(os.Getenv("TILLR_SHIM_BIN"))
	if shimBin != "" {
		if abs, err := filepath.Abs(shimBin); err == nil {
			shimBin = abs
		}
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		absDir, err := filepath.Abs(dir)
		if err != nil {
			absDir = dir
		}
		if shimBin != "" && absDir == shimBin {
			continue
		}
		candidate := filepath.Join(dir, "git")
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			continue
		}
		return candidate, nil
	}
	return exec.LookPath("git")
}

func checkNoActiveRebase(ctx context.Context, gitBin, worktree string) error {
	for _, rel := range []string{"rebase-merge", "rebase-apply"} {
		p, err := gitOut(ctx, gitBin, worktree, "rev-parse", "--git-path", rel)
		if err != nil {
			return Externalf("checking %s: %v", rel, err)
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(worktree, p)
		}
		if _, err := os.Stat(p); err == nil {
			return Externalf("rebase already in progress (%s exists)", rel)
		}
	}
	return nil
}

func resolveLaneRebaseTrunkRef(worktree, laneDir string) (string, error) {
	env := os.Environ()
	repoRoot := ""
	if commonDir := discoverGitCommonDir(worktree, env); commonDir != "" && filepath.Base(commonDir) == ".git" {
		repoRoot = filepath.Dir(commonDir)
	}
	if repoRoot == "" {
		if v := lookupEnvValue(env, "TILLR_REPO_ROOT"); v != "" {
			if abs, err := filepath.Abs(v); err == nil {
				repoRoot = abs
			} else {
				repoRoot = v
			}
		}
	}
	if repoRoot == "" && laneDir != "" {
		repoRoot = triageRepoRoot(filepath.Dir(laneDir), env)
	}
	if repoRoot == "" {
		return "refs/heads/" + settings.DefaultTrunkBranch, nil
	}
	cfg, err := settings.Read(repoRoot)
	if err != nil {
		return "", Externalf("reading repository settings in %s: %v", repoRoot, err)
	}
	return cfg.TrunkRef(), nil
}

func validateTargetAndLineage(ctx context.Context, gitBin, worktree, trunkRef, effectiveBase, targetSHA string) (string, error) {
	if _, err := gitOut(ctx, gitBin, worktree, "cat-file", "-e", targetSHA+"^{commit}"); err != nil {
		return "", Externalf("target_sha %s is not a valid commit in %s", targetSHA, worktree)
	}
	if _, err := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", targetSHA, trunkRef); err != nil {
		return "", Externalf("target_sha %s is not an ancestor of %s", targetSHA, trunkRef)
	}
	if _, err := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", effectiveBase, targetSHA); err != nil {
		return "", Externalf("effective base %s is not an ancestor of target_sha %s", shortSHA(effectiveBase), shortSHA(targetSHA))
	}
	if _, err := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", effectiveBase, "HEAD"); err == nil {
		mb, mbErr := gitOut(ctx, gitBin, worktree, "merge-base", "HEAD", targetSHA)
		if mbErr == nil && mb != "" {
			if _, ancErr := gitOut(ctx, gitBin, worktree, "merge-base", "--is-ancestor", effectiveBase, mb); ancErr == nil {
				return mb, nil
			}
		}
		return effectiveBase, nil
	}
	if _, err := gitOut(ctx, gitBin, worktree, "merge-base", effectiveBase, "HEAD"); err != nil {
		return "", Externalf("effective base %s shares no common history with HEAD", shortSHA(effectiveBase))
	}
	mb, err := gitOut(ctx, gitBin, worktree, "merge-base", "HEAD", targetSHA)
	if err != nil || mb == "" {
		return "", Externalf("HEAD shares no common history with target_sha %s", shortSHA(targetSHA))
	}
	return mb, nil
}

func gitOut(ctx context.Context, gitBin, worktree string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, gitBin, append([]string{"-C", worktree}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s", msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func commandDiagnostics(err error, stdout, stderr string) string {
	parts := []string{err.Error()}
	if out := strings.TrimSpace(stdout); out != "" {
		parts = append(parts, out)
	}
	if out := strings.TrimSpace(stderr); out != "" {
		parts = append(parts, out)
	}
	return strings.Join(parts, "; ")
}

func conflictingPaths(ctx context.Context, gitBin, worktree string) []string {
	paths, _ := conflictingPathsChecked(ctx, gitBin, worktree)
	return paths
}

func conflictingPathsChecked(ctx context.Context, gitBin, worktree string) ([]string, error) {
	out, err := gitOut(ctx, gitBin, worktree, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			paths = append(paths, line)
		}
	}
	return paths, nil
}

func conflictingCommits(ctx context.Context, gitBin, worktree, base, target string, paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	args := []string{"log", "--oneline", base + ".." + target, "--"}
	args = append(args, paths...)
	out, err := gitOut(ctx, gitBin, worktree, args...)
	if err != nil || out == "" {
		return nil
	}
	var commits []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			commits = append(commits, line)
		}
	}
	return commits
}

func readTrimmedFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
