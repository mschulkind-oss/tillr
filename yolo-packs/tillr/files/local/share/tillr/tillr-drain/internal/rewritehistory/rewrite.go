package rewritehistory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	drainstop "github.com/mschulkind-oss/tillr-drain/stop"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	observedTrunkRef    = "refs/tillr/trunk-history/observed"
	lostTrunkRef        = "refs/tillr/trunk-history/lost"
	acceptedTrunkPrefix = "refs/tillr/trunk-history/accepted/"
	landedPrefix        = land.LandedRefPrefix
	publishedPrefix     = land.PublishedRefPrefix
	runsPrefix          = "refs/tillr/runs/"
	runsLongPrefix      = "refs/tillr/runs-long/"
	heldPrefix          = "refs/tillr/held/"
	recoveryPrefix      = "refs/tillr/recovery/"
	headsRecoveryPrefix = "refs/heads/recovery/"
	ownerRecoveryPrefix = land.RecoveryPrefix
	tillrBranchPrefix   = "refs/heads/tillr/"
)

// Request configures `tillr drain rewrite-history`.
type Request struct {
	Root                  string
	Store                 string
	LaneRoot              string
	CommitMapPath         string
	TrunkRef              string
	OldTip                string
	KeepRefsPrefix        string
	By                    string
	Why                   string
	Now                   time.Time
	AllowOldRefs          bool
	DropMissingCandidates bool
}

// CarriedCandidate records one waiting candidate carried onto B_new.
type CarriedCandidate struct {
	ItemID        string `json:"item_id"`
	RunID         string `json:"run_id"`
	LaneID        string `json:"lane_id"`
	BaseOld       string `json:"base_old"`
	BaseNew       string `json:"base_new"`
	HeadOld       string `json:"head_old"`
	HeadNew       string `json:"head_new"`
	WorkerHeadNew string `json:"worker_head_new,omitempty"`
	Adopted       bool   `json:"adopted,omitempty"`
}

// ConflictedCandidate records one waiting candidate that conflicted on replay.
type ConflictedCandidate struct {
	ItemID  string   `json:"item_id"`
	RunID   string   `json:"run_id"`
	LaneID  string   `json:"lane_id"`
	BaseOld string   `json:"base_old"`
	HeadOld string   `json:"head_old"`
	BaseNew string   `json:"base_new"`
	Paths   []string `json:"paths,omitempty"`
	Reason  string   `json:"reason"`
}

// PreservedRun records an interrupted run's dirty worktree snapshotted onto B_new.
type PreservedRun struct {
	RunID  string `json:"run_id"`
	ItemID string `json:"item_id"`
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
}

// Result summarizes what `RewriteHistory` carried, reset, and recorded.
type Result struct {
	OldTip               string                `json:"old_tip"`
	NewTip               string                `json:"new_tip"`
	OldTree              string                `json:"old_tree,omitempty"`
	NewTree              string                `json:"new_tree"`
	SameTipTree          bool                  `json:"same_tip_tree"`
	MappedCommits        int                   `json:"mapped_commits"`
	CarriedCandidates    []CarriedCandidate    `json:"carried_candidates,omitempty"`
	ConflictedCandidates []ConflictedCandidate `json:"conflicted_candidates,omitempty"`
	DroppedCandidates    []string              `json:"dropped_candidates,omitempty"`
	PreservedRuns        []PreservedRun        `json:"preserved_runs,omitempty"`
	DeletedRefs          []string              `json:"deleted_refs,omitempty"`
	MovedRefs            []string              `json:"moved_refs,omitempty"`
	ReplayedCustodyRefs  []string              `json:"replayed_custody_refs,omitempty"`
	GreenFrom            string                `json:"green_from,omitempty"`
	GreenTo              string                `json:"green_to,omitempty"`
	OrphanedDocCitations []Citation            `json:"orphaned_doc_citations,omitempty"`
	LoopDiffNotice       bool                  `json:"loop_diff_notice,omitempty"`
}

type pendingCandidateInfo struct {
	ItemID        string
	RunID         string
	LaneID        string
	Worktree      string
	BaseSHA       string
	HeadSHA       string
	WorkerHeadSHA string
	ObservedTrunk string
	HasCandidate  bool
	Done          bool
	CandidateRaw  map[string]any
	LastSeq       int64
}

// isScratchWorktree reports whether path is a scratch sub-worktree under
// .tillr/items/<item>/scratch/, which rewrite-history must never reset.
func isScratchWorktree(path string) bool {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for i := 0; i+3 < len(parts); i++ {
		if parts[i] == ".tillr" && parts[i+1] == "items" && parts[i+3] == "scratch" {
			return true
		}
	}
	return false
}

// RewriteHistory carries the store, waiting candidates, worktrees, and refs across a
// trunk history rewrite using `--commit-map` and Option A scrub-safe ref hygiene.
func RewriteHistory(ctx context.Context, req Request) (Result, error) {
	var res Result
	if strings.TrimSpace(req.Root) == "" {
		return res, fmt.Errorf("rewrite-history needs --root <repository>")
	}
	if strings.TrimSpace(req.CommitMapPath) == "" {
		return res, fmt.Errorf("rewrite-history needs --commit-map <path>")
	}
	if req.Store == "" {
		req.Store = filepath.Join(req.Root, ".tillr", "state.db")
	}
	if req.LaneRoot == "" {
		lanesDir := filepath.Join(req.Root, ".tillr", "lanes")
		if _, err := os.Stat(lanesDir); err == nil {
			req.LaneRoot = lanesDir
		} else {
			req.LaneRoot = filepath.Join(req.Root, ".tillr", "items")
		}
	}
	if req.By == "" {
		req.By = "operator"
	}
	if req.Why == "" {
		req.Why = "rewrite-history"
	}
	if req.Now.IsZero() {
		req.Now = time.Now().UTC()
	} else {
		req.Now = req.Now.UTC()
	}
	if req.TrunkRef == "" {
		req.TrunkRef = "refs/heads/main"
	}

	mapFile, err := os.Open(req.CommitMapPath)
	if err != nil {
		return res, fmt.Errorf("opening commit-map %s: %w", req.CommitMapPath, err)
	}
	commitMap, err := ParseCommitMap(mapFile)
	mapFile.Close()
	if err != nil {
		return res, err
	}

	repo := Repo{Dir: req.Root}
	commonDir, err := repo.CommonDir(ctx)
	if err != nil {
		return res, fmt.Errorf("resolving git-common-dir: %w", err)
	}

	// 1. Refuse before mutating Git refs or SQLite if loop, worker, or heavy-running.lock is live.
	if err := checkPreconditions(ctx, req.Store, commonDir, req.Now); err != nil {
		return res, err
	}

	// 2. Acquire land.lock before any Git mutation or s.WriteTx.
	unlock, err := acquireLandLock(ctx, commonDir)
	if err != nil {
		return res, err
	}
	defer unlock()

	// Re-check preconditions under land.lock in case a process started right before lock.
	if err := checkPreconditions(ctx, req.Store, commonDir, req.Now); err != nil {
		return res, err
	}

	newTip, err := repo.RevParse(ctx, req.TrunkRef)
	if err != nil {
		return res, fmt.Errorf("resolving trunk %s: %w", req.TrunkRef, err)
	}
	if newTip == "" {
		return res, fmt.Errorf("trunk ref %s does not resolve", req.TrunkRef)
	}
	newTree, err := repo.TreeOf(ctx, newTip)
	if err != nil {
		return res, fmt.Errorf("resolving tree of %s: %w", newTip, err)
	}
	trunkCommits, err := reachableCommits(ctx, repo, newTip)
	if err != nil {
		return res, fmt.Errorf("listing commits reachable from %s: %w", newTip, err)
	}

	// 3. Read store state read-only.
	sr, err := store.OpenRead(ctx, req.Store)
	if err != nil {
		return res, fmt.Errorf("opening store %s: %w", req.Store, err)
	}
	var observedTip, watermarkSHA, lastTipSHA string
	var hasRolling bool
	var pendingByRun map[string]*pendingCandidateInfo
	err = sr.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='trunk_history')`).Scan(&exists); err != nil {
			return err
		}
		if exists {
			err := r.QueryRow(`SELECT observed_tip FROM trunk_history WHERE id = 1`).Scan(&observedTip)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='rolling_state')`).Scan(&exists); err != nil {
			return err
		}
		if exists {
			err := r.QueryRow(`SELECT watermark_sha, last_tip_sha FROM rolling_state WHERE id = 1`).Scan(&watermarkSHA, &lastTipSHA)
			if err == nil {
				hasRolling = true
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		pendingByRun, err = readPendingCandidates(r)
		return err
	})
	sr.Close()
	if err != nil {
		return res, err
	}

	oldTip := req.OldTip
	if oldTip == "" {
		oldTip = observedTip
	}
	if oldTip == "" {
		oldTip, _ = repo.RevParse(ctx, observedTrunkRef)
	}
	var oldTree string
	if oldTip != "" && repo.Exists(ctx, oldTip) {
		oldTree, _ = repo.TreeOf(ctx, oldTip)
	}

	res.OldTip = oldTip
	res.NewTip = newTip
	res.OldTree = oldTree
	res.NewTree = newTree
	res.SameTipTree = oldTree != "" && oldTree == newTree

	// 4. Resolve commit map entries onto T_new (including pruned-to-ancestor).
	effectiveMap := make(map[string]string, commitMap.Len())
	effectiveEvidence := make(map[string]string, commitMap.Len())
	for _, oldSHA := range commitMap.Olds() {
		mapped, ev, rerr := commitMap.Resolve(ctx, repo.FirstParent, oldSHA)
		if rerr != nil {
			// If oldSHA was pruned and its parent is missing from git objects, only fail
			// if it was directly needed; otherwise skip unresolvable pruned entries.
			newDirect, wasPruned, _ := commitMap.Lookup(oldSHA)
			if !wasPruned && newDirect != "" {
				effectiveMap[oldSHA] = newDirect
				effectiveEvidence[oldSHA] = EvidenceMapped
			}
			continue
		}
		if mapped != "" {
			effectiveMap[oldSHA] = mapped
			effectiveEvidence[oldSHA] = ev
		}
	}
	res.MappedCommits = len(effectiveMap)

	rewrittenTargets := map[string]bool{}
	for oldSHA, newSHA := range effectiveMap {
		if effectiveEvidence[oldSHA] == EvidenceMapped && oldSHA != newSHA {
			rewrittenTargets[newSHA] = true
		}
	}

	resolveSHA := func(sha string) (string, error) {
		if sha == "" {
			return newTip, nil
		}
		if m, ok := effectiveMap[sha]; ok && m != "" {
			return m, nil
		}
		if m, _, err := commitMap.Resolve(ctx, repo.FirstParent, sha); err == nil && m != "" {
			return m, nil
		}
		if trunkCommits[sha] {
			return sha, nil
		}
		return "", fmt.Errorf("commit %s is neither in commit-map nor an ancestor of %s", sha, newTip)
	}

	keepByRun := map[string]string{}
	if req.KeepRefsPrefix != "" {
		keepRefs, err := repo.ListRefs(ctx, req.KeepRefsPrefix)
		if err != nil {
			return res, err
		}
		for _, kr := range keepRefs {
			id := strings.TrimPrefix(kr.Name, req.KeepRefsPrefix)
			id = strings.TrimPrefix(id, "/")
			if id != "" {
				keepByRun[id] = kr.OID
			}
		}
	}

	// 5. Plan candidate carries & conflicts (no ref mutations yet).
	type plannedCarry struct {
		info    *pendingCandidateInfo
		carried CarriedCandidate
		raw     map[string]any
		emit    bool
	}
	type plannedConflict struct {
		info     *pendingCandidateInfo
		conflict ConflictedCandidate
		dropped  bool
	}
	var carries []plannedCarry
	var conflicts []plannedConflict
	bindingChanged := func(info *pendingCandidateInfo, baseNew, headNew, workerHeadNew string) bool {
		return baseNew != info.BaseSHA || headNew != info.HeadSHA || workerHeadNew != info.WorkerHeadSHA
	}

	// A rewritten candidate or dirty worktree belongs to the item's latest run. Historical
	// attempts share the same item-owned worktree and must not replay or snapshot it repeatedly.
	pendingRuns := latestPendingRunsByItem(pendingByRun)
	for _, info := range pendingRuns {
		if info.Done {
			continue
		}
		if !info.HasCandidate {
			continue
		}
		bNew, err := resolveSHA(info.BaseSHA)
		if err != nil {
			if req.DropMissingCandidates {
				conflicts = append(conflicts, plannedConflict{
					info: info,
					conflict: ConflictedCandidate{
						ItemID: info.ItemID, RunID: info.RunID, LaneID: info.LaneID,
						BaseOld: info.BaseSHA, HeadOld: info.HeadSHA, BaseNew: newTip,
						Reason: "missing-base",
					},
					dropped: true,
				})
				continue
			}
			return res, fmt.Errorf("candidate %s (%s): %w", info.RunID, info.ItemID, err)
		}

		// Check keep-refs or commit-map or three-way replay.
		if keptOID, ok := keepByRun[info.RunID]; ok && keptOID != "" {
			if mapped, _, _ := commitMap.Lookup(info.HeadSHA); mapped == "" {
				// Adopt the kept commit, replaying it onto bNew. A paired retirement keeps
				// its worker commit replayed first, so the pair is re-bound together.
				kc := Candidate{BaseOld: info.BaseSHA, HeadOld: keptOID, WorkerHeadOld: info.WorkerHeadSHA, BaseNew: bNew, MessageFrom: rawString(info.CandidateRaw, takeInHeadKey)}
				if info.WorkerHeadSHA == "" || info.WorkerHeadSHA == keptOID {
					kc.WorkerHeadOld = ""
					kc.BaseOld, _ = repo.FirstParent(ctx, keptOID)
				}
				kept, aerr := adoptKeptHead(ctx, repo, keptOID, kc)
				if aerr != nil {
					return res, fmt.Errorf("adopting kept head of candidate %s (%s): %w", info.RunID, info.ItemID, aerr)
				}
				if kept.Conflict != nil {
					// Never adopt a kept head still parented on the old trunk under the new base:
					// that manufactures a non-ancestor gate refusal on every restart.
					conflicts = append(conflicts, plannedConflict{
						info: info,
						conflict: ConflictedCandidate{
							ItemID: info.ItemID, RunID: info.RunID, LaneID: info.LaneID,
							BaseOld: info.BaseSHA, HeadOld: info.HeadSHA, BaseNew: newTip,
							Paths: kept.Conflict.Paths, Reason: "rewrite-merge-conflict",
						},
					})
					continue
				}
				raw := copyMap(info.CandidateRaw)
				raw["base_sha"] = bNew
				raw["head_sha"] = kept.HeadNew
				raw["observed_trunk"] = newTip
				if err := translateCarriedRaw(ctx, repo, raw, kept); err != nil {
					return res, fmt.Errorf("candidate %s (%s): %w", info.RunID, info.ItemID, err)
				}
				changed := bindingChanged(info, bNew, kept.HeadNew, kept.WorkerHeadNew)
				raw["gate_binding_changed"] = changed
				carries = append(carries, plannedCarry{
					info: info,
					carried: CarriedCandidate{
						ItemID: info.ItemID, RunID: info.RunID, LaneID: info.LaneID,
						BaseOld: info.BaseSHA, BaseNew: bNew, HeadOld: info.HeadSHA, HeadNew: kept.HeadNew,
						WorkerHeadNew: kept.WorkerHeadNew,
						Adopted:       true,
					},
					raw:  raw,
					emit: changed || info.ObservedTrunk != newTip,
				})
				continue
			}
		}

		if !repo.Exists(ctx, info.HeadSHA) {
			if mapped, _, ok := commitMap.Lookup(info.HeadSHA); !ok || mapped == "" {
				if req.DropMissingCandidates {
					conflicts = append(conflicts, plannedConflict{
						info: info,
						conflict: ConflictedCandidate{
							ItemID: info.ItemID, RunID: info.RunID, LaneID: info.LaneID,
							BaseOld: info.BaseSHA, HeadOld: info.HeadSHA, BaseNew: newTip,
							Reason: "missing-head",
						},
						dropped: true,
					})
					continue
				}
				return res, fmt.Errorf("candidate %s (%s) head %s is missing from git objects and not in commit-map (pass --drop-missing-candidates to reset to in-queue)", info.RunID, info.ItemID, info.HeadSHA)
			}
		}

		replayed, err := repo.ReplayCandidate(ctx, commitMap, Candidate{
			BaseOld:       info.BaseSHA,
			HeadOld:       info.HeadSHA,
			WorkerHeadOld: info.WorkerHeadSHA,
			BaseNew:       bNew,
			MessageFrom:   rawString(info.CandidateRaw, takeInHeadKey),
		})
		if err != nil {
			return res, fmt.Errorf("replaying candidate %s (%s): %w", info.RunID, info.ItemID, err)
		}
		if replayed.Conflict != nil {
			conflicts = append(conflicts, plannedConflict{
				info: info,
				conflict: ConflictedCandidate{
					ItemID: info.ItemID, RunID: info.RunID, LaneID: info.LaneID,
					BaseOld: info.BaseSHA, HeadOld: info.HeadSHA, BaseNew: newTip,
					Paths: replayed.Conflict.Paths, Reason: "rewrite-merge-conflict",
				},
			})
			continue
		}
		raw := copyMap(info.CandidateRaw)
		raw["base_sha"] = replayed.BaseNew
		raw["head_sha"] = replayed.HeadNew
		raw["observed_trunk"] = newTip
		if err := translateCarriedRaw(ctx, repo, raw, replayed); err != nil {
			return res, fmt.Errorf("candidate %s (%s): %w", info.RunID, info.ItemID, err)
		}
		if replayed.Adopted {
			carryTakeIn(commitMap, info.CandidateRaw, raw)
		}
		changed := bindingChanged(info, replayed.BaseNew, replayed.HeadNew, replayed.WorkerHeadNew)
		raw["gate_binding_changed"] = changed
		carries = append(carries, plannedCarry{
			info: info,
			carried: CarriedCandidate{
				ItemID: info.ItemID, RunID: info.RunID, LaneID: info.LaneID,
				BaseOld: info.BaseSHA, BaseNew: replayed.BaseNew,
				HeadOld: info.HeadSHA, HeadNew: replayed.HeadNew,
				WorkerHeadNew: replayed.WorkerHeadNew,
				Adopted:       replayed.Adopted,
			},
			raw:  raw,
			emit: changed || info.ObservedTrunk != newTip,
		})
	}

	// 6. Snapshot any dirty stopped worktrees for interrupted runs onto B_new.
	type plannedPreserve struct {
		runID  string
		itemID string
		ref    string
		commit string
	}
	var preserves []plannedPreserve
	activePreservedRefs := map[string]bool{}
	for _, info := range pendingRuns {
		if info.Done || info.HasCandidate {
			continue
		}
		wtDir := ResolveDir(req.Root, info.Worktree)
		if wtDir == "" {
			wtDir = filepath.Join(req.LaneRoot, info.ItemID, "worktree")
		}
		if _, err := os.Stat(wtDir); err != nil {
			continue
		}
		dirty, err := repo.HasDirtyWorktree(ctx, wtDir)
		if err != nil {
			continue
		}
		wtHead, _ := Repo{Dir: wtDir}.RevParse(ctx, "HEAD")
		if !dirty && (wtHead == "" || wtHead == info.BaseSHA || repo.IsAncestor(ctx, wtHead, newTip)) {
			continue
		}
		bNew, err := resolveSHA(info.BaseSHA)
		if err != nil || bNew == "" {
			bNew = newTip
		}
		snapCommit, _, err := repo.SnapshotWorktreeOnto(ctx, wtDir, info.BaseSHA, bNew, info.RunID, info.ItemID, info.LaneID)
		if err != nil {
			return res, fmt.Errorf("snapshotting worktree for %s: %w", info.RunID, err)
		}
		if snapCommit != "" {
			ref := preserved.Prefix + info.RunID
			activePreservedRefs[ref] = true
			preserves = append(preserves, plannedPreserve{
				runID: info.RunID, itemID: info.ItemID, ref: ref, commit: snapCommit,
			})
		}
	}

	// 7. Inspect custody/recovery refs (ended/*, held/*, recovery/*, refs/heads/recovery/*, owner-recovery/*)
	// BEFORE mutating any Git ref or SQLite.
	custodyRefs, err := repo.ListRefs(ctx, preserved.EndedPrefix, heldPrefix, recoveryPrefix, headsRecoveryPrefix, ownerRecoveryPrefix)
	if err != nil {
		return res, err
	}
	type refMove struct {
		name string
		oid  string
	}
	var custodyMoves []refMove
	var unmappedOldRefs []string
	for _, cr := range custodyRefs {
		if trunkCommits[cr.OID] {
			continue
		}
		if mapped, err := resolveSHA(cr.OID); err == nil && mapped != "" {
			custodyMoves = append(custodyMoves, refMove{name: cr.Name, oid: mapped})
			continue
		}
		if repo.Exists(ctx, cr.OID) {
			parent, err := repo.FirstParent(ctx, cr.OID)
			if err == nil && parent != "" {
				if pNew, perr := resolveSHA(parent); perr == nil && pNew != "" {
					replayedOID, conflict, rerr := repo.replayOne(ctx, parent, pNew, cr.OID, "")
					if rerr == nil && conflict == nil && replayedOID != "" {
						custodyMoves = append(custodyMoves, refMove{name: cr.Name, oid: replayedOID})
						continue
					}
				}
			}
		}
		unmappedOldRefs = append(unmappedOldRefs, cr.Name)
	}
	if len(unmappedOldRefs) > 0 && !req.AllowOldRefs {
		sort.Strings(unmappedOldRefs)
		return res, fmt.Errorf("refusing rewrite-history: %d custody/recovery ref(s) still reach unmapped pre-rewrite commits (dispose them or pass --allow-old-refs): %s",
			len(unmappedOldRefs), strings.Join(unmappedOldRefs, ", "))
	}

	// 8. Inspect refs/tillr/green: carry to G_new on tree equality + fast commit-identity,
	// otherwise rewind to newest unrewritten proved ancestor or clear on root rewrite.
	greenOID, err := repo.RevParse(ctx, heavy.GreenRef)
	if err != nil {
		return res, err
	}
	var greenTarget string
	var greenCarryProof *heavy.GreenProof
	greenChange := false
	if greenOID != "" && !trunkCommits[greenOID] {
		greenChange = true
		if carried, ok := tryCarryGreenProof(ctx, repo, commonDir, greenOID, oldTip, newTip, resolveSHA, rewrittenTargets); ok {
			greenTarget = carried.Commit
			greenCarryProof = &carried
		} else {
			greenTarget = findNewestValidGreenAncestor(ctx, repo, commonDir, newTip)
		}
	}

	// 9. Mutate Git refs & worktrees (still under land.lock, before s.WriteTx).
	if err := repo.UpdateRef(ctx, observedTrunkRef, newTip); err != nil {
		return res, err
	}
	res.MovedRefs = append(res.MovedRefs, observedTrunkRef)

	if lostOID, _ := repo.RevParse(ctx, lostTrunkRef); lostOID != "" {
		if err := repo.DeleteRef(ctx, lostTrunkRef); err != nil {
			return res, err
		}
		res.DeletedRefs = append(res.DeletedRefs, lostTrunkRef)
	}
	acceptedRefs, err := repo.ListRefs(ctx, acceptedTrunkPrefix)
	if err != nil {
		return res, err
	}
	for _, ar := range acceptedRefs {
		if err := repo.DeleteRef(ctx, ar.Name); err != nil {
			return res, err
		}
		res.DeletedRefs = append(res.DeletedRefs, ar.Name)
	}

	if greenChange {
		res.GreenFrom = greenOID
		if greenTarget != "" {
			if greenCarryProof != nil {
				gateDir := filepath.Join(commonDir, "tillr-gate")
				if err := os.MkdirAll(gateDir, 0755); err != nil {
					return res, err
				}
				if err := fixer.PublishHeavyJSON(gateDir, "green-"+greenCarryProof.Commit+".json", *greenCarryProof); err != nil {
					return res, err
				}
			}
			if err := repo.UpdateRef(ctx, heavy.GreenRef, greenTarget); err != nil {
				return res, err
			}
			res.GreenTo = greenTarget
			res.MovedRefs = append(res.MovedRefs, heavy.GreenRef)
		} else {
			if err := repo.DeleteRef(ctx, heavy.GreenRef); err != nil {
				return res, err
			}
			res.DeletedRefs = append(res.DeletedRefs, heavy.GreenRef)
		}
	}

	// Move landed/* and published/* onto rewritten commits, or delete if pruned rootless/unmapped.
	markerRefs, err := repo.ListRefs(ctx, landedPrefix, publishedPrefix)
	if err != nil {
		return res, err
	}
	for _, mr := range markerRefs {
		if trunkCommits[mr.OID] {
			continue
		}
		if mapped, err := resolveSHA(mr.OID); err == nil && mapped != "" {
			if err := repo.UpdateRef(ctx, mr.Name, mapped); err != nil {
				return res, err
			}
			res.MovedRefs = append(res.MovedRefs, mr.Name)
		} else {
			if err := repo.DeleteRef(ctx, mr.Name); err != nil {
				return res, err
			}
			res.DeletedRefs = append(res.DeletedRefs, mr.Name)
		}
	}

	// Move custody/recovery refs that replayed or mapped cleanly.
	for _, cm := range custodyMoves {
		if err := repo.UpdateRef(ctx, cm.name, cm.oid); err != nil {
			return res, err
		}
		res.ReplayedCustodyRefs = append(res.ReplayedCustodyRefs, cm.name)
		res.MovedRefs = append(res.MovedRefs, cm.name)
	}

	// Update active run/item/node pins for carried candidates and preserved refs.
	activePinRefs := map[string]bool{}
	carriedByItem := map[string]plannedCarry{}
	carriedByBranch := map[string]plannedCarry{}
	laneScope := filepath.Base(filepath.Clean(req.LaneRoot))
	for _, pc := range carries {
		carriedByItem[pc.info.ItemID] = pc
		runPin := drainmodel.PinRef(pc.info.RunID)
		itemPin := drainmodel.ItemPinRef(pc.info.ItemID)
		activePinRefs[runPin] = true
		activePinRefs[itemPin] = true
		if err := repo.UpdateRef(ctx, runPin, pc.carried.HeadNew); err != nil {
			return res, err
		}
		if err := repo.UpdateRef(ctx, itemPin, pc.carried.HeadNew); err != nil {
			return res, err
		}
		res.MovedRefs = append(res.MovedRefs, runPin, itemPin)
		if pc.info.LaneID != "" {
			carriedByBranch["refs/heads/tillr/"+laneScope+"/"+pc.info.LaneID] = pc
		}
		carriedByBranch["refs/heads/tillr/"+laneScope+"/"+pc.info.ItemID] = pc
		for _, runDir := range []string{
			filepath.Join(req.Root, ".tillr", "runs", pc.info.RunID),
			filepath.Join(drainmodel.LoopDir(req.Root), pc.info.RunID),
		} {
			if _, serr := os.Stat(runDir); serr == nil {
				for _, name := range []string{"base_sha", "item_base_sha"} {
					p := filepath.Join(runDir, name)
					if _, berr := os.Stat(p); berr == nil {
						_ = os.WriteFile(p, []byte(pc.carried.BaseNew+"\n"), 0644)
					}
				}
				if err := archiveStaleGateRecords(runDir); err != nil {
					return res, fmt.Errorf("archiving gate records for %s: %w", pc.info.RunID, err)
				}
			}
		}
	}
	for _, pr := range preserves {
		if err := repo.UpdateRef(ctx, pr.ref, pr.commit); err != nil {
			return res, err
		}
		res.PreservedRuns = append(res.PreservedRuns, PreservedRun{
			RunID: pr.runID, ItemID: pr.itemID, Ref: pr.ref, Commit: pr.commit,
		})
		res.MovedRefs = append(res.MovedRefs, pr.ref)
	}

	// Delete settled pre-rewrite runs/*, runs-long/*, items/*, items-long/*, item-nodes/*,
	// item-nodes-long/*, and preserved/* pins.
	pinRefs, err := repo.ListRefs(ctx, runsPrefix, runsLongPrefix, drainmodel.ItemPinPrefix, drainmodel.ItemPinLongPrefix, drainmodel.NodePinPrefix, drainmodel.NodePinLongPrefix, preserved.Prefix)
	if err != nil {
		return res, err
	}
	for _, pr := range pinRefs {
		if activePinRefs[pr.Name] || activePreservedRefs[pr.Name] {
			continue
		}
		if trunkCommits[pr.OID] {
			continue
		}
		if err := repo.DeleteRef(ctx, pr.Name); err != nil {
			return res, err
		}
		res.DeletedRefs = append(res.DeletedRefs, pr.Name)
	}

	// Reset worktrees and refs/heads/tillr/* branches.
	worktrees, err := repo.Worktrees(ctx)
	if err != nil {
		return res, err
	}
	handledBranches := map[string]bool{}
	for _, wt := range worktrees {
		if filepath.Clean(wt.Path) == filepath.Clean(req.Root) {
			continue
		}
		if isScratchWorktree(wt.Path) {
			fmt.Fprintf(os.Stderr, "warning: rewrite-history skipping scratch worktree %s\n", wt.Path)
			continue
		}
		if wt.Prunable {
			fmt.Fprintf(os.Stderr, "warning: rewrite-history skipping prunable worktree %s\n", wt.Path)
			continue
		}
		if _, err := os.Stat(wt.Path); err != nil {
			fmt.Fprintf(os.Stderr, "warning: rewrite-history skipping missing worktree %s: %v\n", wt.Path, err)
			continue
		}
		isTillrWT := strings.HasPrefix(wt.Branch, tillrBranchPrefix) || strings.HasPrefix(filepath.Clean(wt.Path), filepath.Clean(req.LaneRoot)+string(filepath.Separator))
		if !isTillrWT {
			continue
		}
		if wt.Branch != "" {
			handledBranches[wt.Branch] = true
		}
		if pc, ok := carriedByBranch[wt.Branch]; ok {
			if err := repo.ResetWorktree(ctx, wt.Path, wt.Branch, pc.carried.HeadNew); err != nil {
				return res, err
			}
			writeBaseFiles(wt.Path, pc.carried.BaseNew)
			continue
		}
		// Check if wt.Path belongs to a carried item by worktree path, item-owned path, or pool lane path.
		var matchedCarry *plannedCarry
		for itemID, pc := range carriedByItem {
			cleanWT := filepath.Clean(wt.Path)
			candWT := filepath.Clean(ResolveDir(req.Root, pc.info.Worktree))
			if (pc.info.Worktree != "" && cleanWT == candWT) ||
				cleanWT == filepath.Clean(filepath.Join(req.LaneRoot, itemID, "worktree")) ||
				(pc.info.LaneID != "" && cleanWT == filepath.Clean(filepath.Join(req.LaneRoot, pc.info.LaneID, "worktree"))) {
				c := pc
				matchedCarry = &c
				break
			}
		}
		if matchedCarry != nil {
			if err := repo.ResetWorktree(ctx, wt.Path, wt.Branch, matchedCarry.carried.HeadNew); err != nil {
				return res, err
			}
			writeBaseFiles(wt.Path, matchedCarry.carried.BaseNew)
			continue
		}
		// Idle, conflicted, or pool worktree: reset cleanly to newTip.
		if err := repo.ResetWorktree(ctx, wt.Path, wt.Branch, newTip); err != nil {
			return res, err
		}
		writeBaseFiles(wt.Path, newTip)
	}
	// Any remaining refs/heads/tillr/* branch not attached to a worktree.
	tillrBranches, err := repo.ListRefs(ctx, tillrBranchPrefix)
	if err != nil {
		return res, err
	}
	for _, tb := range tillrBranches {
		if handledBranches[tb.Name] {
			continue
		}
		if pc, ok := carriedByBranch[tb.Name]; ok {
			if err := repo.UpdateRef(ctx, tb.Name, pc.carried.HeadNew); err != nil {
				return res, err
			}
			res.MovedRefs = append(res.MovedRefs, tb.Name)
			continue
		}
		if !trunkCommits[tb.OID] {
			if err := repo.UpdateRef(ctx, tb.Name, newTip); err != nil {
				return res, err
			}
			res.MovedRefs = append(res.MovedRefs, tb.Name)
		}
	}

	// Scan for orphaned doc citations in tracked Markdown (informational in t4).
	if len(effectiveMap) > 0 {
		olds := make([]string, 0, len(effectiveMap))
		for k := range effectiveMap {
			olds = append(olds, k)
		}
		res.OrphanedDocCitations, _ = repo.ScanOrphanedDocCitations(ctx, newTip, olds)
	}

	// Resolve Git-backed rolling bindings before opening the store writer. A slow
	// rewrite must not keep every loop/control-plane writer waiting on this work.
	newWatermark, newLastTip := "", ""
	if hasRolling {
		newWatermark = translateRollingWatermark(ctx, repo, commitMap, watermarkSHA, newTip)
		if lastTipSHA != "" {
			if m, err := resolveSHA(lastTipSHA); err == nil {
				newLastTip = m
			}
		}
	}

	// 10. Open s.WriteTx to update store atomically.
	s, err := store.Open(ctx, req.Store, true)
	if err != nil {
		return res, fmt.Errorf("opening store for write: %w", err)
	}
	defer s.Close()

	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(heavy.RewritesDDL); err != nil {
			return err
		}
		atStr := req.Now.Format(time.RFC3339)
		// Update trunk_rewrites transitively.
		for oldSHA, newSHA := range effectiveMap {
			ev := effectiveEvidence[oldSHA]
			if _, err := tx.Exec(`UPDATE trunk_rewrites SET new_sha = ?, recorded_at = ?, evidence = ? WHERE new_sha = ?`,
				newSHA, atStr, ev, oldSHA); err != nil {
				return err
			}
		}
		for oldSHA, newSHA := range effectiveMap {
			ev := effectiveEvidence[oldSHA]
			if _, err := tx.Exec(`INSERT INTO trunk_rewrites(old_sha, new_sha, recorded_at, evidence) VALUES(?, ?, ?, ?) ON CONFLICT(old_sha) DO UPDATE SET new_sha=excluded.new_sha, recorded_at=excluded.recorded_at, evidence=excluded.evidence`,
				oldSHA, newSHA, atStr, ev); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM trunk_rewrite_unmatched`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO trunk_history(id, observed_tip, lost_tip) VALUES(1, ?, '') ON CONFLICT(id) DO UPDATE SET observed_tip=excluded.observed_tip, lost_tip=excluded.lost_tip`, newTip); err != nil {
			return err
		}

		if hasRolling {
			if _, err := tx.Exec(`UPDATE rolling_state SET watermark_sha = ?, last_tip_sha = ? WHERE id = 1`, newWatermark, newLastTip); err != nil {
				return err
			}
		}

		for _, pc := range carries {
			if !pc.emit {
				continue
			}
			body, err := json.Marshal(pc.raw)
			if err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind:       runhistory.CandidateCarriedKind,
				ObjectType: "run",
				ObjectID:   &pc.info.RunID,
				Payload:    body,
				At:         req.Now,
			}); err != nil {
				return err
			}
			res.CarriedCandidates = append(res.CarriedCandidates, pc.carried)
		}

		for _, cf := range conflicts {
			body, err := json.Marshal(cf.conflict)
			if err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind:       runhistory.CandidateRewriteConflictKind,
				ObjectType: "run",
				ObjectID:   &cf.info.RunID,
				Payload:    body,
				At:         req.Now,
			}); err != nil {
				return err
			}
			refusalBody, err := json.Marshal(struct {
				Step          string   `json:"step"`
				ItemID        string   `json:"item_id"`
				LaneID        string   `json:"lane_id"`
				Detail        string   `json:"detail"`
				ConflictPaths []string `json:"conflict_paths,omitempty"`
				Restart       bool     `json:"restart"`
			}{
				Step:          "conflict",
				ItemID:        cf.info.ItemID,
				LaneID:        cf.info.LaneID,
				Detail:        strings.Join(cf.conflict.Paths, "\n"),
				ConflictPaths: cf.conflict.Paths,
				Restart:       true,
			})
			if err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{
				Kind:       storelog.RefusalKind,
				ObjectType: "run",
				ObjectID:   &cf.info.RunID,
				Payload:    refusalBody,
				At:         req.Now,
			}); err != nil {
				return err
			}
			if cf.info.LaneID != "" {
				if _, err := run.ReleaseLaneByRun(tx, cf.info.LaneID, cf.info.RunID, false, req.Now); err != nil {
					return err
				}
			}
			if cf.dropped {
				res.DroppedCandidates = append(res.DroppedCandidates, cf.info.RunID)
			} else {
				res.ConflictedCandidates = append(res.ConflictedCandidates, cf.conflict)
			}
		}

		auditPayload, err := json.Marshal(struct {
			OldTip               string     `json:"old_tip"`
			NewTip               string     `json:"new_tip"`
			OldTree              string     `json:"old_tree,omitempty"`
			NewTree              string     `json:"new_tree"`
			SameTipTree          bool       `json:"same_tip_tree"`
			MappedCommits        int        `json:"mapped_commits"`
			CarriedCandidates    int        `json:"carried_candidates"`
			ConflictedCandidates int        `json:"conflicted_candidates"`
			GreenFrom            string     `json:"green_from,omitempty"`
			GreenTo              string     `json:"green_to,omitempty"`
			OrphanedDocCitations []Citation `json:"orphaned_doc_citations,omitempty"`
			By                   string     `json:"by"`
			Why                  string     `json:"why"`
		}{
			OldTip:               res.OldTip,
			NewTip:               res.NewTip,
			OldTree:              res.OldTree,
			NewTree:              res.NewTree,
			SameTipTree:          res.SameTipTree,
			MappedCommits:        res.MappedCommits,
			CarriedCandidates:    len(res.CarriedCandidates),
			ConflictedCandidates: len(res.ConflictedCandidates),
			GreenFrom:            res.GreenFrom,
			GreenTo:              res.GreenTo,
			OrphanedDocCitations: res.OrphanedDocCitations,
			By:                   req.By,
			Why:                  req.Why,
		})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       runhistory.TrunkHistoryRewrittenKind,
			ObjectType: "trunk",
			ObjectID:   &newTip,
			Payload:    auditPayload,
			At:         req.Now,
		})
		return err
	})
	if err != nil {
		return res, err
	}

	if matches, _ := filepath.Glob(filepath.Join(drainmodel.LoopDir(req.Root), "*", "diff.patch")); len(matches) > 0 {
		res.LoopDiffNotice = true
	}
	return res, nil
}

func checkPreconditions(ctx context.Context, storePath, commonDir string, now time.Time) error {
	// 1. Check heavy-running.lock first.
	lockPath := filepath.Join(commonDir, "tillr-gate", heavy.RunningLockFile)
	if f, err := os.Open(lockPath); err == nil {
		flockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		if flockErr == nil {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			f.Close()
		} else {
			f.Close()
			if errors.Is(flockErr, syscall.EWOULDBLOCK) || errors.Is(flockErr, syscall.EAGAIN) {
				return fmt.Errorf("refusing rewrite-history: detached heavy proof holds %s; wait for it to finish or stop it before rewriting history", lockPath)
			}
			return fmt.Errorf("checking %s: %w", lockPath, flockErr)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("opening %s: %w", lockPath, err)
	}

	// 2. Check live loop sessions and active worker leases in store.
	if _, err := os.Stat(storePath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	sr, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return err
	}
	defer sr.Close()

	here, err := procguard.CurrentLoopOwner()
	if err != nil {
		return fmt.Errorf("identifying current loop owner: %w", err)
	}
	var liveErr error
	err = sr.ReadTx(ctx, func(r *store.Reader) error {
		var hasSessions bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_sessions')`).Scan(&hasSessions); err != nil {
			return err
		}
		if hasSessions {
			rows, err := r.Query(`SELECT session_id, loop_owner, next_pass_at FROM drain_sessions WHERE ended_at IS NULL AND loop_owner IS NOT NULL`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var sid string
				var raw []byte
				var nextPassAt int64
				if err := rows.Scan(&sid, &raw, &nextPassAt); err != nil {
					return err
				}
				var owner procguard.LoopOwner
				if json.Unmarshal(raw, &owner) != nil {
					continue
				}
				if owner.Domain == here.Domain && owner.UID == here.UID {
					dead, err := procguard.OwnerDead(&owner, here)
					if err != nil {
						return err
					}
					if !dead && owner.PID > 0 && pidAlive(owner.PID) {
						liveErr = fmt.Errorf("refusing rewrite-history: live loop session %s (pid %d) is running; run `tillr-drain stop` first", sid, owner.PID)
						return nil
					}
				} else if now.UnixMilli() <= nextPassAt+drainstop.SessionGrace.Milliseconds() {
					liveErr = fmt.Errorf("refusing rewrite-history: live foreign loop session %s is active; run `tillr-drain stop` first", sid)
					return nil
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}

		var hasLanes bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='lanes')`).Scan(&hasLanes); err != nil {
			return err
		}
		if hasLanes {
			rows, err := r.Query(`SELECT lane_id, COALESCE(run_id, ''), leased_until FROM lanes WHERE state = 'leased' AND run_id IS NOT NULL AND run_id != ''`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var laneID, runID string
				var leasedUntil sql.NullInt64
				if err := rows.Scan(&laneID, &runID, &leasedUntil); err != nil {
					return err
				}
				if leasedUntil.Valid && leasedUntil.Int64 > now.UnixMilli() {
					liveErr = fmt.Errorf("refusing rewrite-history: active worker run %s holds lane %s; stop it before rewriting history", runID, laneID)
					return nil
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if liveErr != nil {
		return liveErr
	}

	// 3. Check live worker processes in /proc for this store.
	if live, faces, err := procguard.LiveRunProcessIDs(storePath); err == nil {
		for id := range live {
			return fmt.Errorf("refusing rewrite-history: active worker process %s is running; stop it before rewriting history", id)
		}
		for id := range faces {
			return fmt.Errorf("refusing rewrite-history: active run face %s is running; stop it before rewriting history", id)
		}
	}
	return nil
}

func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func acquireLandLock(ctx context.Context, commonDir string) (func(), error) {
	lock, err := land.OpenLock(filepath.Join(commonDir, "land.lock"))
	if err != nil {
		return nil, err
	}
	if _, err := lock.Acquire(ctx, 0); err != nil {
		return nil, err
	}
	return lock.Release, nil
}

// pendingCandidateKinds are the planner events that bind a candidate to a run. Retirement and
// prepared events carry the candidate flat; holds, lanes, and advances carry it under "candidate".
var pendingCandidateKinds = []string{
	runhistory.DispatchStartedKind,
	runhistory.DispatchStagedKind,
	runhistory.CandidateReadyKind,
	runhistory.CandidatePreparedKind,
	runhistory.CandidateRetirementKind,
	runhistory.CandidateCarriedKind,
	runhistory.CandidateRewriteConflictKind,
	runhistory.ExaminationDoneKind,
	"drain.gated",
	"drain.judge.landed",
	"drain.candidate-assigned",
	"drain.candidate-discarded",
	"drain.candidate-regate",
	"drain.candidate-release-started",
	"drain.candidate-lane",
	"drain.red-cap",
	"drain.trunk-path-dirty",
	"drain.gate-stall",
	"drain.node-advanced",
	"drain.graph-changed",
}

func readPendingCandidates(r *store.Reader) (map[string]*pendingCandidateInfo, error) {
	events, err := r.EventsOfKind(0, pendingCandidateKinds...)
	if err != nil {
		return nil, err
	}
	return foldPendingCandidates(events), nil
}

// foldPendingCandidates folds candidate-bearing events in sequence order into the pending run map.
func foldPendingCandidates(events []event.Event) map[string]*pendingCandidateInfo {
	byRun := map[string]*pendingCandidateInfo{}
	// discarded runs ignore later dirty-trunk holds, as the planner's fold does.
	discarded := map[string]bool{}
	for _, e := range events {
		if e.ObjectID == nil {
			continue
		}
		switch e.Kind {
		case runhistory.DispatchStartedKind, "drain.node-advanced", "drain.graph-changed":
			var w struct {
				BaseSHA   string         `json:"base_sha"`
				Candidate map[string]any `json:"candidate"`
				Decision  struct {
					ItemID     string `json:"item_id"`
					LaneID     string `json:"lane_id"`
					RunRequest *struct {
						RunID    string `json:"run_id"`
						Worktree string `json:"worktree"`
					} `json:"run_request"`
				} `json:"decision"`
			}
			if json.Unmarshal(e.Payload, &w) != nil || w.Decision.RunRequest == nil {
				continue
			}
			next := &pendingCandidateInfo{
				ItemID:   w.Decision.ItemID,
				RunID:    w.Decision.RunRequest.RunID,
				LaneID:   w.Decision.LaneID,
				Worktree: w.Decision.RunRequest.Worktree,
				BaseSHA:  w.BaseSHA,
			}
			if prev := byRun[*e.ObjectID]; prev != nil && prev.HasCandidate && e.Kind != runhistory.DispatchStartedKind {
				// A node or graph advance re-derives the run record; keep the carried or prepared
				// candidate it does not restate, so a rewritten pair is not reverted to the stale one.
				copied := *prev
				next = &copied
			}
			if w.Candidate != nil {
				applyCandidateMap(next, w.Candidate)
			}
			byRun[*e.ObjectID] = next
		case runhistory.DispatchStagedKind:
			if info := byRun[*e.ObjectID]; info != nil {
				var st struct {
					BaseSHA      string `json:"base_sha"`
					WorktreePath string `json:"worktree_path"`
				}
				if json.Unmarshal(e.Payload, &st) == nil {
					if st.BaseSHA != "" {
						info.BaseSHA = st.BaseSHA
					}
					if st.WorktreePath != "" {
						info.Worktree = st.WorktreePath
					}
				}
			}
		case runhistory.CandidateReadyKind, runhistory.CandidatePreparedKind, runhistory.CandidateRetirementKind, runhistory.CandidateCarriedKind, "drain.gated", "drain.judge.landed":
			if info := byRun[*e.ObjectID]; info != nil {
				var raw map[string]any
				if json.Unmarshal(e.Payload, &raw) == nil {
					applyCandidateMap(info, raw)
				}
			}
		case "drain.red-cap", "drain.gate-stall", "drain.candidate-release-started", "drain.candidate-lane", "drain.candidate-assigned":
			if info := byRun[*e.ObjectID]; info != nil {
				applyEmbeddedCandidate(info, e.Payload)
			}
		case "drain.trunk-path-dirty":
			if info := byRun[*e.ObjectID]; info != nil && !discarded[*e.ObjectID] {
				applyEmbeddedCandidate(info, e.Payload)
			}
		case "drain.candidate-regate":
			if info := byRun[*e.ObjectID]; info != nil {
				info.Done = false
			}
		case runhistory.ExaminationDoneKind, runhistory.CandidateRewriteConflictKind:
			if info := byRun[*e.ObjectID]; info != nil {
				info.Done = true
			}
		case "drain.candidate-discarded":
			discarded[*e.ObjectID] = true
			if info := byRun[*e.ObjectID]; info != nil {
				info.Done = true
			}
		}
		if info := byRun[*e.ObjectID]; info != nil && e.Seq >= info.LastSeq {
			info.LastSeq = e.Seq
		}
	}
	return byRun
}

// latestPendingRunsByItem returns one deterministic operative run per item. The event fold
// retains history for evidence, but rewrite planning must not carry or snapshot superseded runs
// against the same item-owned worktree.
func latestPendingRunsByItem(byRun map[string]*pendingCandidateInfo) []*pendingCandidateInfo {
	runIDs := make([]string, 0, len(byRun))
	for runID := range byRun {
		runIDs = append(runIDs, runID)
	}
	sort.Strings(runIDs)

	latest := make(map[string]*pendingCandidateInfo)
	for _, runID := range runIDs {
		info := byRun[runID]
		key := info.ItemID
		if key == "" {
			key = "run:" + runID
		}
		if prev := latest[key]; prev == nil || info.LastSeq >= prev.LastSeq {
			latest[key] = info
		}
	}

	keys := make([]string, 0, len(latest))
	for key := range latest {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]*pendingCandidateInfo, 0, len(keys))
	for _, key := range keys {
		out = append(out, latest[key])
	}
	return out
}

// applyEmbeddedCandidate binds the candidate a payload wraps under "candidate", the shape
// the planner's hold, lane and assignment events share.
func applyEmbeddedCandidate(info *pendingCandidateInfo, payload []byte) {
	var wrap struct {
		Candidate map[string]any `json:"candidate"`
	}
	if json.Unmarshal(payload, &wrap) == nil && wrap.Candidate != nil {
		applyCandidateMap(info, wrap.Candidate)
	}
}

// adoptKeptHead replays a kept candidate onto c.BaseNew. An unpaired head already parented on
// c.BaseNew is adopted as is. A paired retirement always replays its worker commit first. A
// replay conflict is returned on the Replayed, never as an unreparented head.
func adoptKeptHead(ctx context.Context, repo Repo, keptOID string, c Candidate) (Replayed, error) {
	paired := c.WorkerHeadOld != "" && c.WorkerHeadOld != c.HeadOld
	if !paired {
		if !repo.Exists(ctx, keptOID) {
			return Replayed{}, fmt.Errorf("kept head %s is missing from git objects", keptOID)
		}
		if parent, _ := repo.FirstParent(ctx, keptOID); parent == c.BaseNew {
			return Replayed{BaseNew: c.BaseNew, HeadNew: keptOID, Adopted: true}, nil
		}
	}
	replayed, err := repo.ReplayCandidate(ctx, nil, c)
	if err != nil {
		return Replayed{}, err
	}
	if replayed.Conflict == nil && replayed.HeadNew == "" {
		return Replayed{}, fmt.Errorf("replay of kept head %s produced no head", keptOID)
	}
	return replayed, nil
}

// takeInHeadKey and takeInTipKey name a candidate's recorded trunk take-in: the worker head
// and the trunk tip its loop-owned merge joined.
const (
	takeInHeadKey = "take_in_head_sha"
	takeInTipKey  = "take_in_tip_sha"
)

func rawString(raw map[string]any, key string) string {
	v, _ := raw[key].(string)
	return v
}

// carryTakeIn maps the take-in of an adopted candidate, whose merge commit survived the
// rewrite with its parents. A take-in missing from the map stays dropped.
func carryTakeIn(m *CommitMap, old, raw map[string]any) {
	head, _, _ := m.Lookup(rawString(old, takeInHeadKey))
	tip, _, _ := m.Lookup(rawString(old, takeInTipKey))
	if head != "" && tip != "" {
		raw[takeInHeadKey], raw[takeInTipKey] = head, tip
	}
}

// translateCarriedRaw rewrites the pre-rewrite worker and retirement bindings of a carried
// candidate to the replayed commits. recoverRetirement checks retirement_tree_sha strictly against
// the replayed head. An unpaired replay has no retirement, so both stale bindings are dropped.
// A replay flattens a take-in merge into one commit that keeps the worker's message
// (Candidate.MessageFrom), so the take-in record is dropped too.
func translateCarriedRaw(ctx context.Context, repo Repo, raw map[string]any, replayed Replayed) error {
	delete(raw, takeInHeadKey)
	delete(raw, takeInTipKey)
	if replayed.WorkerHeadNew == "" {
		delete(raw, "worker_head_sha")
		delete(raw, "retirement_tree_sha")
		return nil
	}
	raw["worker_head_sha"] = replayed.WorkerHeadNew
	if rt, _ := raw["retirement_tree_sha"].(string); rt != "" {
		tree, err := repo.TreeOf(ctx, replayed.HeadNew)
		if err != nil {
			return fmt.Errorf("retirement tree of replayed head: %w", err)
		}
		raw["retirement_tree_sha"] = tree
	}
	return nil
}

// staleGateRecords are the detached supervisor gate files a trunk rewrite leaves behind; a
// re-gate must not read them as the pre-rewrite verdict's successors.
var staleGateRecords = []string{"gate.face.json", "gate.done.json", "gate.detached.json", "gate.spec.json"}

// archiveStaleGateRecords moves the gate plan and verdict aside as pre-rewrite records and
// removes the stale detached gate files. A missing file is not an error; any other failure is.
func archiveStaleGateRecords(runDir string) error {
	for _, name := range []string{storelog.GateVerdictRecord, storelog.GatePlanRecord} {
		src := filepath.Join(runDir, name)
		if _, err := os.Stat(src); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		dst := filepath.Join(runDir, strings.TrimSuffix(name, ".json")+".pre-rewrite.json")
		if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	for _, name := range staleGateRecords {
		if err := os.Remove(filepath.Join(runDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func applyCandidateMap(info *pendingCandidateInfo, raw map[string]any) {
	info.HasCandidate = true
	// Merge keys non-destructively: a later partial candidate keeps the bindings it does not restate.
	merged := copyMap(info.CandidateRaw)
	for k, v := range raw {
		merged[k] = v
	}
	if head := rawString(raw, "head_sha"); head != "" && head != info.HeadSHA && rawString(raw, takeInHeadKey) == "" {
		// A new head without a take-in was rewritten, which drops the earlier record.
		delete(merged, takeInHeadKey)
		delete(merged, takeInTipKey)
	}
	info.CandidateRaw = merged
	if v, ok := raw["base_sha"].(string); ok && v != "" {
		info.BaseSHA = v
	}
	if v, ok := raw["head_sha"].(string); ok && v != "" {
		info.HeadSHA = v
	}
	if v, ok := raw["worker_head_sha"].(string); ok {
		info.WorkerHeadSHA = v
	}
	if v, ok := raw["observed_trunk"].(string); ok {
		info.ObservedTrunk = v
	}
	if v, ok := raw["worktree"].(string); ok && v != "" {
		info.Worktree = v
	}
	if v, ok := raw["lane_id"].(string); ok && v != "" {
		info.LaneID = v
	}
	if v, ok := raw["item_id"].(string); ok && v != "" {
		info.ItemID = v
	}
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func writeBaseFiles(wtPath, baseSHA string) {
	for _, dir := range []string{wtPath, filepath.Dir(wtPath)} {
		for _, name := range []string{"base_sha", "item_base_sha"} {
			p := filepath.Join(dir, name)
			if _, err := os.Stat(p); err == nil {
				_ = os.WriteFile(p, []byte(baseSHA+"\n"), 0644)
			}
		}
	}
}

func reachableCommits(ctx context.Context, repo Repo, tip string) (map[string]bool, error) {
	out, err := repo.must(ctx, "rev-list", tip)
	if err != nil {
		return nil, err
	}
	commits := make(map[string]bool)
	for _, sha := range strings.Fields(out) {
		commits[sha] = true
	}
	return commits, nil
}

func findNewestValidGreenAncestor(ctx context.Context, repo Repo, commonDir, newTip string) string {
	out, err := repo.must(ctx, "rev-list", "--first-parent", "-n", "128", newTip)
	if err != nil || out == "" {
		return ""
	}
	for _, sha := range strings.Fields(out) {
		proofPath := filepath.Join(commonDir, "tillr-gate", "green-"+sha+".json")
		if _, err := os.Stat(proofPath); err == nil {
			return sha
		}
	}
	return ""
}

func tryCarryGreenProof(
	ctx context.Context,
	repo Repo,
	commonDir, greenOID, oldTip, newTip string,
	resolveSHA func(string) (string, error),
	rewrittenTargets map[string]bool,
) (heavy.GreenProof, bool) {
	gNew, err := resolveSHA(greenOID)
	if err != nil || gNew == "" || !repo.IsAncestor(ctx, gNew, newTip) {
		return heavy.GreenProof{}, false
	}

	gateDir := filepath.Join(commonDir, "tillr-gate")
	oldProof, proofErr := fixer.ReadGreenProofFile(gateDir, greenOID)
	if proofErr != nil || oldProof.Commit != greenOID {
		if raw, rerr := os.ReadFile(filepath.Join(gateDir, "green.json")); rerr == nil {
			var fallback heavy.GreenProof
			if json.Unmarshal(raw, &fallback) == nil && fallback.Commit == greenOID {
				oldProof = fallback
				proofErr = nil
			}
		}
	}
	if proofErr != nil || oldProof.Commit != greenOID {
		return heavy.GreenProof{}, false
	}

	oldTree := oldProof.TreeSHA
	if oldTree == "" && repo.Exists(ctx, greenOID) {
		oldTree, _ = repo.TreeOf(ctx, greenOID)
	}
	if oldTree == "" {
		return heavy.GreenProof{}, false
	}

	newTree, err := repo.TreeOf(ctx, gNew)
	if err != nil || newTree == "" || oldTree != newTree {
		return heavy.GreenProof{}, false
	}

	base := unrewrittenBase(ctx, repo, gNew, oldTip, rewrittenTargets)
	if ok, _ := verifyCommitIdentity(ctx, repo, gNew, base); !ok {
		return heavy.GreenProof{}, false
	}

	return heavy.GreenProof{
		Commit:      gNew,
		ProvedAt:    oldProof.ProvedAt,
		Passed:      append([]string(nil), oldProof.Passed...),
		TreeSHA:     newTree,
		CarriedFrom: greenOID,
	}, true
}

func unrewrittenBase(ctx context.Context, repo Repo, gNew, oldTip string, rewrittenTargets map[string]bool) string {
	out, err := repo.must(ctx, "rev-list", "--first-parent", gNew)
	if err != nil || out == "" {
		return ""
	}
	oldTipExists := oldTip != "" && repo.Exists(ctx, oldTip)
	for _, sha := range strings.Fields(out) {
		if rewrittenTargets[sha] {
			continue
		}
		if oldTipExists && !repo.IsAncestor(ctx, sha, oldTip) {
			continue
		}
		return sha
	}
	return ""
}

func verifyCommitIdentity(ctx context.Context, repo Repo, gNew, base string) (bool, string) {
	for _, key := range []string{"user.name", "user.email"} {
		res, err := repo.git(ctx, nil, "", "config", "--show-scope", "--get-all", key)
		if err != nil {
			if res.code == 1 {
				return false, fmt.Sprintf("landing identity is not configured (%s)", key)
			}
			return false, fmt.Sprintf("cannot read git config %s: %v", key, err)
		}
		var nonLocalVal string
		for _, line := range strings.Split(strings.TrimSpace(res.out), "\n") {
			if line == "" {
				continue
			}
			scope, val, _ := strings.Cut(line, "\t")
			if scope == "local" || scope == "worktree" {
				return false, fmt.Sprintf("%s %s overrides the deployed identity", scope, key)
			}
			nonLocalVal = strings.TrimSpace(val)
		}
		if nonLocalVal == "" {
			return false, fmt.Sprintf("landing identity is not configured (%s)", key)
		}
	}

	policyPath := strings.TrimSpace(os.Getenv("TILLR_IDENTITY_POLICY"))
	if policyPath == "" {
		policyPath = filepath.Join(repo.Dir, "tools", "gate", "allowed-commit-identities.json")
	}
	policyBytes, err := os.ReadFile(policyPath)
	if err != nil {
		return false, fmt.Sprintf("cannot read allowed-commit-identities policy: %v", err)
	}
	var allowedPairs [][]string
	if err := json.Unmarshal(policyBytes, &allowedPairs); err != nil {
		return false, fmt.Sprintf("cannot parse allowed-commit-identities policy: %v", err)
	}
	allowed := make(map[[2]string]bool, len(allowedPairs))
	for _, pair := range allowedPairs {
		if len(pair) >= 2 {
			allowed[[2]string{pair[0], pair[1]}] = true
		}
	}

	revRange := gNew
	if base != "" {
		revRange = base + ".." + gNew
	}
	logOut, err := repo.must(ctx, "log", "--format=%H%x1f%an%x1f%ae%x1f%cn%x1f%ce", revRange)
	if err != nil {
		return false, fmt.Sprintf("cannot read commits in %s: %v", revRange, err)
	}
	for _, line := range strings.Split(logOut, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\x1f")
		if len(parts) != 5 {
			continue
		}
		sha, an, ae, cn, ce := parts[0], parts[1], parts[2], parts[3], parts[4]
		if !allowed[[2]string{an, ae}] {
			return false, fmt.Sprintf("%s: author %s <%s> is not an allowed repository identity", sha, an, ae)
		}
		if !allowed[[2]string{cn, ce}] {
			return false, fmt.Sprintf("%s: committer %s <%s> is not an allowed repository identity", sha, cn, ce)
		}
	}
	return true, ""
}

func translateRollingWatermark(ctx context.Context, repo Repo, commitMap *CommitMap, oldWatermark, newTip string) string {
	if oldWatermark == "" {
		return ""
	}
	if repo.IsAncestor(ctx, oldWatermark, newTip) {
		return oldWatermark
	}
	if commitMap != nil {
		if mapped, _, err := commitMap.Resolve(ctx, repo.FirstParent, oldWatermark); err == nil && mapped != "" {
			if repo.IsAncestor(ctx, mapped, newTip) {
				oldTree, oerr := repo.TreeOf(ctx, oldWatermark)
				newTree, nerr := repo.TreeOf(ctx, mapped)
				if oerr == nil && nerr == nil && oldTree == newTree {
					return mapped
				}
			}
		}
	}
	// Rewind to newest unrewritten ancestor of newTip that existed before (or "" on root rewrite).
	out, err := repo.must(ctx, "rev-list", "--first-parent", "-n", "128", newTip)
	if err != nil || out == "" {
		return ""
	}
	mappedTargets := map[string]bool{}
	if commitMap != nil {
		for _, o := range commitMap.Olds() {
			if n, pruned, ok := commitMap.Lookup(o); ok && !pruned && n != "" {
				mappedTargets[n] = true
			}
		}
	}
	for _, sha := range strings.Fields(out) {
		if !mappedTargets[sha] {
			return sha
		}
	}
	return ""
}

var _ = sha256.Size
