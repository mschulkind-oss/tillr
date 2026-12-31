package lanepool

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/endeddispose"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const (
	WorkPreservedKind = preserved.Kind
	WorkPrunedKind    = preserved.PrunedKind
	PreservedPrefix   = preserved.Prefix

	// FenceFile is the run's fence, one repo-relative prefix per line.
	FenceFile = "fence.txt"
)

// RepoHost supplies repository, lane-layout, and loop callbacks to lanepool operations.
type RepoHost struct {
	Root                  string
	LaneRoot              string
	Store                 string
	NonLanding            bool
	Now                   func() time.Time
	Git                   func(ctx context.Context, dir string, args ...string) (string, error)
	RevParse              func(ctx context.Context, dir, rev string) (string, error)
	LaneDirPath           func(lane string) string
	LaneTarget            func(lane string) string
	LaneBase              func(lane string) string
	LaneWorktreeMissing   func(lane string) bool
	ClearStaleIndexLock   func(ctx context.Context, lane, runID string) error
	SettleMissingWorktree func(ctx context.Context, lane, runID, reason string) error
	Reportf               func(format string, args ...any)
	TrunkRef              func() string
	GitEnv                []string
	// Bounds are the untracked-file limits of a save; zero fields take the defaults.
	Bounds preserved.UntrackedBounds
}

func (h RepoHost) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h RepoHost) git(ctx context.Context, dir string, args ...string) (string, error) {
	if h.Git != nil {
		return h.Git(ctx, dir, args...)
	}
	return gatespans.HeavyGitOutput(ctx, dir, args...)
}

func (h RepoHost) revParse(ctx context.Context, dir, rev string) (string, error) {
	if h.RevParse != nil {
		return h.RevParse(ctx, dir, rev)
	}
	out, err := h.git(ctx, dir, "rev-parse", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (h RepoHost) laneDirPath(lane string) string {
	if h.LaneDirPath != nil {
		return h.LaneDirPath(lane)
	}
	return filepath.Join(h.LaneRoot, lane)
}

func (h RepoHost) laneTarget(lane string) string {
	if h.LaneTarget != nil {
		return h.LaneTarget(lane)
	}
	return filepath.Join(h.laneDirPath(lane), run.WorktreeDir)
}

func (h RepoHost) laneBase(lane string) string {
	if h.LaneBase != nil {
		return h.LaneBase(lane)
	}
	return ""
}

func (h RepoHost) laneWorktreeMissing(lane string) bool {
	if h.LaneWorktreeMissing != nil {
		return h.LaneWorktreeMissing(lane)
	}
	if h.NonLanding || lane == "" {
		return false
	}
	target := h.laneTarget(lane)
	if target == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(target, ".git"))
	return os.IsNotExist(err)
}

func (h RepoHost) clearStaleIndexLock(ctx context.Context, lane, runID string) error {
	if h.ClearStaleIndexLock != nil {
		return h.ClearStaleIndexLock(ctx, lane, runID)
	}
	return nil
}

func (h RepoHost) reportf(format string, args ...any) {
	if h.Reportf != nil {
		h.Reportf(format, args...)
	}
}

func (h RepoHost) trunkRef() string {
	if h.TrunkRef != nil {
		return h.TrunkRef()
	}
	return TrunkBranchFor(h.Root)
}

func (h RepoHost) commonDir(ctx context.Context, dir string) (string, bool) {
	out, err := h.git(ctx, dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", false
	}
	common := strings.TrimSpace(out)
	if common == "" {
		return "", false
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	if resolved, err := filepath.EvalSymlinks(common); err == nil {
		common = resolved
	}
	return filepath.Clean(common), true
}

func (h RepoHost) sharesRepository(ctx context.Context, worktree string) (bool, bool) {
	mine, ok := h.commonDir(ctx, worktree)
	if !ok {
		return false, false
	}
	theirs, ok := h.commonDir(ctx, h.Root)
	if !ok {
		return false, false
	}
	return mine == theirs, true
}

func (h RepoHost) fencePrefix(ctx context.Context, worktree string) string {
	rel, err := filepath.Rel(h.Root, worktree)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	if same, ok := h.sharesRepository(ctx, worktree); !ok || same {
		return ""
	}
	return filepath.ToSlash(rel) + "/"
}

func FenceEntries(body string) []string {
	entries := []string{}
	for _, line := range strings.Split(body, "\n") {
		if entry := strings.TrimSpace(line); entry != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

func CheckRunID(runID string) error {
	if runID == "" {
		return drainmodel.Usagef("staging needs a run id: it names the directory the run's brief, fence and base sha are kept in")
	}
	if runID == "." || runID == ".." || strings.ContainsAny(runID, `/\`) {
		return drainmodel.Usagef("the run id %q cannot name a directory: a run's records live at <root>/.tillr/loop/<run-id>", runID)
	}
	return nil
}

type WorkSnapshot struct {
	Head, Tree, IndexTree string
	Files, IndexFiles     []preserved.PreservedFile
	Summary, IndexSummary string
	// Unmerged are the paths the lane's index held unmerged, preserved from the working
	// copy; IndexNote says why no staged snapshot was kept apart, when none was.
	Unmerged  []string
	IndexNote string
	Untracked preserved.UntrackedInventory
	// OverBound names the untracked bound the worktree passed. When set, the snapshot
	// holds tracked edits only: no untracked file was staged or hashed.
	OverBound string
}

// UntrackedBoundError is a save that kept tracked edits but not the untracked files,
// because they passed a [preservation] bound. The checkout must stay as it is.
type UntrackedBoundError struct {
	RunID, LaneID, Exceeded string
	Files, Bytes            int64
	TopDirs                 []string
}

func (e *UntrackedBoundError) Error() string {
	return fmt.Sprintf("untracked files left unsaved and on disk (%s): %d files, %d bytes, top directories %s",
		e.Exceeded, e.Files, e.Bytes, strings.Join(e.TopDirs, ", "))
}

// AsUntrackedBound answers the over-bound error in err's chain, or nil.
func AsUntrackedBound(err error) *UntrackedBoundError {
	var e *UntrackedBoundError
	if errors.As(err, &e) {
		return e
	}
	return nil
}

// BoundError is the hold a snapshot's over-bound worktree asks for, or nil within bounds.
func (s WorkSnapshot) BoundError(lane, runID string) error {
	if s.OverBound == "" {
		return nil
	}
	return &UntrackedBoundError{RunID: runID, LaneID: lane, Exceeded: s.OverBound, Files: s.Untracked.Files, Bytes: s.Untracked.Bytes, TopDirs: s.Untracked.TopDirs}
}

// BaseInCheckout answers base when the lane's checkout holds it as a commit, and
// returns an error naming git's failure otherwise.
func (h RepoHost) BaseInCheckout(ctx context.Context, lane, base string) (string, error) {
	if base == "" {
		return base, nil
	}
	if _, err := h.git(ctx, h.laneTarget(lane), "cat-file", "-e", base+"^{commit}"); err != nil {
		return "", fmt.Errorf("reading recorded base %s in %s: %w", base, h.laneTarget(lane), err)
	}
	return base, nil
}

// NodeBaseOnCandidate returns nodeBase when it lies on the candidate's current
// itemBase..head lineage, and head otherwise.
func NodeBaseOnCandidate(ctx context.Context, target, itemBase, head, nodeBase string) string {
	if nodeBase == "" || target == "" || head == "" || nodeBase == head {
		return nodeBase
	}
	onHead, err := ContainsCommit(ctx, target, nodeBase, head)
	if err != nil || !onHead {
		return head
	}
	if itemBase != "" {
		afterBase, err := ContainsCommit(ctx, target, itemBase, nodeBase)
		if err != nil || !afterBase {
			return head
		}
	}
	return nodeBase
}

// WorkStartBase answers the commit the lane's work started at.
func (h RepoHost) WorkStartBase(ctx context.Context, lane, runID, target, base string) string {
	if base == "" {
		return base
	}
	head, err := h.revParse(ctx, target, "HEAD")
	if err != nil {
		return base
	}
	if onHead, err := ContainsCommit(ctx, target, base, head); err != nil || onHead {
		return base
	}
	if itemID, err := h.PreservationItem(ctx, runID); err == nil {
		if pin, err := h.revParse(ctx, target, drainmodel.ItemPinRef(itemID)+"^{commit}"); err == nil {
			if onHead, err := ContainsCommit(ctx, target, pin, head); err == nil && onHead {
				return pin
			}
		}
	}
	return head
}

func (h RepoHost) missingPreservedWorkIsLive(ctx context.Context, lane, runID, target, base string, old preserved.PreservedWork) (bool, error) {
	if old.IndexRef != "" && !strings.ContainsAny(old.IndexRef, "^~") {
		refs, err := h.git(ctx, target, "for-each-ref", "--format=%(refname)", old.IndexRef)
		if err != nil {
			return false, err
		}
		for _, ref := range strings.Split(refs, "\n") {
			if ref == old.IndexRef {
				return true, nil
			}
		}
	}
	s, err := store.OpenRead(ctx, h.Store)
	if err != nil {
		return false, err
	}
	var candidate bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`
			SELECT
				COALESCE((
					SELECT MAX(seq) FROM events
					WHERE kind IN (?, ?, ?, ?, ?) AND object_type = 'run' AND object_id = ?
				), 0) > COALESCE((
					SELECT MAX(seq) FROM events
					WHERE kind IN (?, ?, ?, ?) AND object_type = 'run' AND object_id = ?
				), 0)`,
			runhistory.CandidateReadyKind, runhistory.CandidateRetirementKind, runhistory.CandidatePreparedKind, runhistory.CandidateCarriedKind, storelog.CandidateRegateKind, runID,
			runhistory.ExaminationDoneKind, runhistory.CandidateRewriteConflictKind, "drain.candidate-discarded", "drain.candidate-superseded", runID).Scan(&candidate)
	})
	s.Close()
	if err != nil || candidate {
		return candidate, err
	}
	status, err := h.git(ctx, target, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(status) != "" {
		return true, nil
	}
	head, err := h.revParse(ctx, target, "HEAD")
	if err != nil {
		return false, err
	}
	// Only the host's own trunk is a trusted baseline. A fork worktree's local
	// branch can hold the unlanded work itself, so it falls back to the recorded base.
	if same, ok := h.sharesRepository(ctx, target); ok && same {
		if trunk, err := h.revParse(ctx, h.Root, h.trunkRef()); err == nil {
			contained, err := ContainsCommit(ctx, target, head, trunk)
			if err != nil {
				return false, err
			}
			return !contained, nil
		}
	}
	if base == "" {
		return true, nil
	}
	contained, err := ContainsCommit(ctx, target, head, base)
	if err != nil {
		return false, err
	}
	return !contained, nil
}

func (h RepoHost) pruneMissingPreservedWork(ctx context.Context, p preserved.PreservedWork) error {
	s, err := store.Open(ctx, h.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return runhistory.AppendEffect(tx, WorkPrunedKind, p.RunID, p, h.now())
	})
}

func (h RepoHost) PreserveWorkFromBase(ctx context.Context, lane, runID, base, reason string) error {
	return h.preserveWorkForItemFromBase(ctx, lane, runID, "", base, reason)
}

// PreserveWorkForItemFromBase is the candidate-recovery form of preservation. The caller's
// candidate record supplies the item when a retry has no historical dispatch row to look up.
func (h RepoHost) PreserveWorkForItemFromBase(ctx context.Context, lane, runID, itemID, base, reason string) error {
	return h.preserveWorkForItemFromBase(ctx, lane, runID, itemID, base, reason)
}

func (h RepoHost) preserveWorkForItemFromBase(ctx context.Context, lane, runID, itemID, base, reason string) error {
	if runID == "" {
		return nil
	}
	if err := CheckRunID(runID); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainmodel.PinTimeout)
	defer cancel()
	// Retention is authoritative even when a crash left settlement pending. Do not
	// recreate a dropped ref from untracked files left behind by a successful reset.
	old, terminal, err := h.PreservationDisposition(ctx, runID)
	if err != nil {
		return err
	}
	if terminal || (old != nil && old.Pruned) {
		return nil
	}
	if h.laneWorktreeMissing(lane) {
		if h.SettleMissingWorktree != nil {
			return h.SettleMissingWorktree(ctx, lane, runID, reason)
		}
		return nil
	}
	target := h.laneTarget(lane)
	base, err = h.BaseInCheckout(ctx, lane, base)
	if err != nil {
		return err
	}
	ref := PreservedPrefix + runID
	refs, err := h.git(ctx, target, "for-each-ref", "--format=%(refname)", ref)
	if err != nil {
		return err
	}
	exists := false
	for _, name := range strings.Split(refs, "\n") {
		if name == ref {
			exists = true
		}
	}
	var p preserved.PreservedWork
	if exists {
		body, err := h.git(ctx, target, "show", "-s", "--format=%B", ref)
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			return fmt.Errorf("reading preserved work %s: %w", ref, err)
		}
		if p.RunID != runID || p.Ref != ref {
			return drainmodel.Externalf("preserved ref %s names a different run", ref)
		}
	} else if old != nil {
		live, err := h.missingPreservedWorkIsLive(ctx, lane, runID, target, base, *old)
		if err != nil {
			return err
		}
		if live {
			return drainmodel.Externalf("preserved ref %s is missing while lane %s still has work to preserve", ref, lane)
		}
		if err := h.pruneMissingPreservedWork(ctx, *old); err != nil {
			return err
		}
		return nil
	}
	// A lock a killed git left would refuse the lane's reset after this (index_lock.go).
	if err := h.clearStaleIndexLock(ctx, lane, runID); err != nil {
		return err
	}
	// A timed-out or interrupted worker can leave an in-progress merge, rebase,
	// cherry-pick, or revert with unmerged (UU) index entries. Abort any in-progress
	// operation only when unmerged entries exist (preserving a clean mid-rebase
	// checkout whose worker already resolved and staged edits so SnapshotWork and
	// resetForkWork can pin them), then reset any remaining unmerged index entries
	// before snapshotting so preservation never wedges in preserve-incomplete.
	if !exists {
		if hasUnmerged, err := h.hasUnmergedIndex(ctx, target); err != nil {
			return err
		} else if hasUnmerged {
			h.AbortInProgress(ctx, target)
			if err := h.resetUnmergedIndex(ctx, target); err != nil {
				return err
			}
		}
	}
	base = h.WorkStartBase(ctx, lane, runID, target, base)
	status, err := h.git(ctx, target, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return err
	}
	var boundErr error
	if strings.TrimSpace(status) != "" {
		snapshot, err := h.SnapshotWork(ctx, lane, runID)
		if err != nil {
			return err
		}
		boundErr = snapshot.BoundError(lane, runID)
		if exists {
			if err := h.SnapshotCovered(ctx, target, ref, snapshot.Tree, snapshot.Files); err != nil {
				return err
			}
			indexRef := p.IndexRef
			if indexRef == "" {
				indexRef = ref
			}
			if err := h.SnapshotCovered(ctx, target, indexRef, snapshot.IndexTree, snapshot.IndexFiles); err != nil {
				return err
			}
		} else {
			if base != "" && base != snapshot.Head {
				fenceBody, err := os.ReadFile(filepath.Join(h.laneDirPath(lane), FenceFile))
				if err != nil {
					return err
				}
				fence := FenceEntries(string(fenceBody))
				prefix := h.fencePrefix(ctx, target)
				stats, err := h.git(ctx, target, "diff", "--numstat", "-z", "--no-renames", base, snapshot.Tree)
				if err != nil {
					return err
				}
				snapshot.Files, snapshot.Summary, err = SnapshotSummary(stats, prefix, fence)
				if err != nil {
					return err
				}
			}
			if len(snapshot.Files) == 0 && len(snapshot.IndexFiles) == 0 {
				return boundErr
			}
			p = preserved.PreservedWork{RunID: runID, LaneID: lane, Ref: ref, Repository: target, Reason: reason, Files: snapshot.Files, Summary: snapshot.Summary, Unmerged: snapshot.Unmerged,
				UntrackedFiles: snapshot.Untracked.Files, UntrackedBytes: snapshot.Untracked.Bytes, TopUntrackedDirs: snapshot.Untracked.TopDirs, SkippedSpecial: snapshot.Untracked.Skipped}
			p.ItemID, err = h.preservationItem(ctx, runID, itemID)
			if err != nil {
				return err
			}
			p.Repository = h.PreservedRepository(ctx, target)
			args := []string{"commit-tree", snapshot.Tree, "-p", snapshot.Head}
			if snapshot.IndexTree != snapshot.Head && snapshot.IndexTree != snapshot.Tree {
				staged, err := h.git(ctx, target, "commit-tree", snapshot.IndexTree, "-p", snapshot.Head, "-m", "Staged contents of settled run "+runID)
				if err != nil {
					return err
				}
				args = append(args, "-p", strings.TrimSpace(staged))
				p.IndexRef = ref + "^2"
				p.IndexFiles = snapshot.IndexFiles
				p.Summary += "; staged index: " + snapshot.IndexSummary
			}
			if len(snapshot.Unmerged) > 0 {
				p.Summary += "; unmerged in the lane's index: " + strings.Join(snapshot.Unmerged, ", ") + " (kept as the working copy has them)"
			}
			if snapshot.IndexNote != "" {
				p.Summary += "; " + snapshot.IndexNote
			}
			if boundErr != nil {
				p.Summary += "; " + boundErr.Error()
			}
			if err := h.WritePreservedRef(ctx, target, p, args...); err != nil {
				return err
			}
			exists = true
		}
	} else if base != "" && !exists {
		head, err := h.revParse(ctx, target, "HEAD")
		if err != nil {
			return err
		}
		if head != base {
			var files []preserved.PreservedFile
			summary := "committed candidate retained"
			fenceBody, fenceErr := os.ReadFile(filepath.Join(h.laneDirPath(lane), FenceFile))
			if fenceErr == nil {
				fence := FenceEntries(string(fenceBody))
				prefix := h.fencePrefix(ctx, target)
				stats, err := h.git(ctx, target, "diff", "--numstat", "-z", "--no-renames", base, head)
				if err != nil {
					return err
				}
				files, summary, err = SnapshotSummary(stats, prefix, fence)
				if err != nil {
					return err
				}
			} else if itemID == "" || !errors.Is(fenceErr, os.ErrNotExist) {
				return fenceErr
			}
			p = preserved.PreservedWork{RunID: runID, LaneID: lane, Ref: ref, Repository: target, Reason: reason, Files: files, Summary: summary}
			p.ItemID, err = h.preservationItem(ctx, runID, itemID)
			if err != nil {
				return err
			}
			p.Repository = h.PreservedRepository(ctx, target)
			headTree, err := h.revParse(ctx, target, "HEAD^{tree}")
			if err != nil {
				return err
			}
			if err := h.WritePreservedRef(ctx, target, p, "commit-tree", headTree, "-p", head); err != nil {
				return err
			}
			exists = true
		}
	}
	if !exists || old != nil {
		return boundErr
	}
	if err := h.CopyPreservedRef(ctx, target, p); err != nil {
		return err
	}
	if err := storelog.AppendJudgment(ctx, h.Store, WorkPreservedKind, "run", runID, p.ForEvent(), h.now().UTC()); err != nil {
		if !strings.Contains(err.Error(), "store:") {
			return fmt.Errorf("store: recording preserved work %s: %w", runID, err)
		}
		return err
	}
	h.reportf("loop: earlier work exists at %s: %s (%s)\n", p.Ref, p.Summary, p.Reason)
	return boundErr
}

func (h RepoHost) preservationItem(ctx context.Context, runID, candidateItemID string) (string, error) {
	if candidateItemID != "" {
		return candidateItemID, nil
	}
	return h.PreservationItem(ctx, runID)
}

func (h RepoHost) PreservationItem(ctx context.Context, runID string) (string, error) {
	s, err := store.OpenRead(ctx, h.Store)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var itemID string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM dispatches WHERE run_id = ? ORDER BY dispatched_at DESC LIMIT 1`, runID).Scan(&itemID)
	})
	if err != nil {
		return "", fmt.Errorf("identifying dirty run %s: %w", runID, err)
	}
	return itemID, nil
}

// PreservedRepository names where a preserved ref is kept: the main repository.
func (h RepoHost) PreservedRepository(ctx context.Context, target string) string {
	if _, ok := h.sharesRepository(ctx, target); ok {
		return h.Root
	}
	return target
}

// CopyPreservedRef fetches p.Ref, with the commits it holds, from a separate lane checkout
// into p.Repository.
func (h RepoHost) CopyPreservedRef(ctx context.Context, target string, p preserved.PreservedWork) error {
	if p.Repository == "" || filepath.Clean(p.Repository) == filepath.Clean(target) {
		return nil
	}
	if same, ok := h.sharesRepository(ctx, target); !ok || same {
		return nil
	}
	if _, err := h.git(ctx, p.Repository, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", target, p.Ref+":"+p.Ref); err != nil {
		return drainmodel.Externalf("copying %s from %s into %s: %v", p.Ref, target, p.Repository, err)
	}
	return nil
}

// WritePreservedRef keeps the full per-file record in the commit message, never in
// argv or diagnostics.
func (h RepoHost) WritePreservedRef(ctx context.Context, target string, p preserved.PreservedWork, args ...string) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	cmd := gitCommandContext(ctx, h.GitEnv, append([]string{"-C", target}, args...)...)
	cmd.Stdin = bytes.NewReader(body)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	sha, err := cmd.Output()
	if err != nil {
		return drainmodel.Externalf("writing %s (%d files, %d staged files): git commit-tree in %s: %v: %s", p.Ref, len(p.Files), len(p.IndexFiles), target, err, strings.TrimSpace(stderr.String()))
	}
	newSHA := strings.TrimSpace(string(sha))
	_, err = h.git(ctx, target, "update-ref", p.Ref, newSHA, "")
	if err == nil {
		return nil
	}
	return h.verifyExistingPreservedRef(ctx, target, p, newSHA, err)
}

func (h RepoHost) verifyExistingPreservedRef(ctx context.Context, target string, p preserved.PreservedWork, newSHA string, updateErr error) error {
	existingSHA, err := h.revParse(ctx, target, p.Ref+"^{commit}")
	if err != nil || existingSHA == "" {
		return updateErr
	}
	if body, err := h.git(ctx, target, "show", "-s", "--format=%B", p.Ref); err == nil {
		var existing preserved.PreservedWork
		if json.Unmarshal([]byte(body), &existing) == nil && existing.RunID != "" {
			if existing.RunID == p.RunID && (existing.Ref == "" || existing.Ref == p.Ref) {
				return nil
			}
			return drainmodel.Externalf("preserved ref %s names a different run (%s): %v", p.Ref, existing.RunID, updateErr)
		}
	}
	existingTree, err1 := h.revParse(ctx, target, p.Ref+"^{tree}")
	newTree, err2 := h.revParse(ctx, target, newSHA+"^{tree}")
	if err1 == nil && err2 == nil && existingTree != "" && existingTree == newTree {
		return nil
	}
	return updateErr
}

func (h RepoHost) PreservationDisposition(ctx context.Context, runID string) (*preserved.PreservedWork, bool, error) {
	s, err := store.OpenRead(ctx, h.Store)
	if err != nil {
		return nil, false, err
	}
	defer s.Close()
	var old *preserved.PreservedWork
	terminal := false
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		saved, err := preserved.ReadPreservedWork(r)
		if err != nil {
			return err
		}
		for i := range saved {
			if saved[i].RunID == runID {
				old = &saved[i]
			}
		}
		if old != nil {
			var state string
			err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, old.ItemID).Scan(&state)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			declared, readErr := definition.ForReader(r)
			if readErr != nil {
				return readErr
			}
			terminal = err == sql.ErrNoRows || docintake.FinishedState(declared.Parsed, state)
		}
		return nil
	})
	if err != nil && !strings.Contains(err.Error(), "store:") {
		return old, terminal, fmt.Errorf("store: reading preservation disposition for %s: %w", runID, err)
	}
	return old, terminal, err
}

func (h RepoHost) listUntrackedPaths(ctx context.Context, target string) ([]string, error) {
	args := []string{"ls-files", "--others", "--exclude-standard"}
	if h.Root != "" && filepath.Clean(target) != filepath.Clean(h.Root) {
		rootIgnore := filepath.Join(h.Root, ".gitignore")
		if _, err := os.Stat(rootIgnore); err == nil {
			if same, ok := h.sharesRepository(ctx, target); ok && same {
				args = append(args, "--exclude-from="+rootIgnore)
			}
		}
	}
	args = append(args, "-z")
	listed, err := h.git(ctx, target, args...)
	if err != nil {
		return nil, err
	}
	var untrackedPaths []string
	for _, path := range strings.Split(listed, "\x00") {
		if path != "" {
			untrackedPaths = append(untrackedPaths, path)
		}
	}
	return untrackedPaths, nil
}

// UntrackedOverBound reports the untracked bound exceeded in lane's target worktree, or "".
func (h RepoHost) UntrackedOverBound(ctx context.Context, lane string) (string, error) {
	target := h.laneTarget(lane)
	if target == "" {
		return "", nil
	}
	paths, err := h.listUntrackedPaths(ctx, target)
	if err != nil {
		return "", err
	}
	return preserved.InventoryUntracked(target, paths).Exceeded(h.Bounds), nil
}

func (h RepoHost) SnapshotWork(ctx context.Context, lane, runID string) (WorkSnapshot, error) {
	target := h.laneTarget(lane)
	var snapshot WorkSnapshot
	head, err := h.git(ctx, target, "rev-parse", "HEAD")
	if err != nil {
		return snapshot, err
	}
	snapshot.Head = strings.TrimSpace(head)
	dir := run.DurableDir(h.laneDirPath(lane), runID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return snapshot, err
	}
	index, err := os.CreateTemp(dir, "preserve-index-")
	if err != nil {
		return snapshot, err
	}
	name := index.Name()
	if err := index.Close(); err != nil {
		return snapshot, err
	}
	if err := os.Remove(name); err != nil {
		return snapshot, err
	}
	defer os.Remove(name)
	withIndex := func(index string, args ...string) (string, error) {
		cmd := gitCommandContext(ctx, h.GitEnv, append([]string{"-C", target}, args...)...)
		subprocenv.Git(nil, "").WithMergeRaw(h.GitEnv...).WithMergeRaw("GIT_INDEX_FILE="+index, "GIT_OPTIONAL_LOCKS=0").Apply(cmd)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", drainmodel.Externalf("preserving %s: git %s: %v: %s", runID, strings.Join(args, " "), err, stderr.String())
		}
		return string(out), nil
	}
	git := func(args ...string) (string, error) { return withIndex(name, args...) }
	if err := h.StagedSnapshot(ctx, target, dir, &snapshot, withIndex); err != nil {
		return snapshot, err
	}
	if _, err := git("read-tree", snapshot.Head); err != nil {
		return snapshot, err
	}
	untrackedPaths, err := h.listUntrackedPaths(ctx, target)
	if err != nil {
		return snapshot, err
	}
	snapshot.Untracked = preserved.InventoryUntracked(target, untrackedPaths)
	changedTracked, err := h.git(ctx, target, "diff", "--name-only", "--no-renames", "--diff-filter=MDT", "-z", snapshot.Head)
	if err != nil {
		return snapshot, err
	}
	var tracked []string
	for _, path := range strings.Split(changedTracked, "\x00") {
		if path != "" {
			tracked = append(tracked, path)
		}
	}
	if len(tracked) > 0 {
		if _, err := h.updateTrackedPaths(ctx, target, name, tracked); err != nil {
			return snapshot, drainmodel.Externalf("preserving %s: staging tracked updates: %v", runID, err)
		}
	}
	// The temporary index starts at HEAD, so a file the lane staged as new is untracked to
	// it; its working copy joins the paths below. Staging already hashed those files.
	stagedNew, err := h.git(ctx, target, "diff", "--cached", "--name-only", "--no-renames", "--diff-filter=A", "-z")
	if err != nil {
		return snapshot, err
	}
	var add []string
	for _, path := range strings.Split(stagedNew, "\x00") {
		if info, err := os.Lstat(filepath.Join(target, path)); path != "" && err == nil && (info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
			add = append(add, path)
		}
	}
	if snapshot.OverBound = snapshot.Untracked.Exceeded(h.Bounds); snapshot.OverBound == "" {
		add = append(add, snapshot.Untracked.Paths...)
	}
	if len(add) > 0 {
		if _, err := h.addPaths(ctx, target, name, add); err != nil {
			return snapshot, drainmodel.Externalf("preserving %s: staging files: %v", runID, err)
		}
	}
	tree, err := git("write-tree")
	if err != nil {
		return snapshot, err
	}
	snapshot.Tree = strings.TrimSpace(tree)
	fenceBody, err := os.ReadFile(filepath.Join(h.laneDirPath(lane), FenceFile))
	if err != nil {
		return snapshot, err
	}
	fence := FenceEntries(string(fenceBody))
	prefix := h.fencePrefix(ctx, target)
	stats, err := git("diff", "--numstat", "-z", "--no-renames", snapshot.Head, snapshot.Tree)
	if err != nil {
		return snapshot, err
	}
	snapshot.Files, snapshot.Summary, err = SnapshotSummary(stats, prefix, fence)
	if err != nil {
		return snapshot, err
	}
	stats, err = git("diff", "--numstat", "-z", "--no-renames", snapshot.Head, snapshot.IndexTree)
	if err != nil {
		return snapshot, err
	}
	snapshot.IndexFiles, snapshot.IndexSummary, err = SnapshotSummary(stats, prefix, fence)
	return snapshot, err
}

// addPaths stages exactly paths (never a pathspec pattern) into the index file.
func (h RepoHost) addPaths(ctx context.Context, target, index string, paths []string) (string, error) {
	return h.runIndexPathspec(ctx, target, index, paths, "add", "--pathspec-from-file=-", "--pathspec-file-nul")
}

// updateTrackedPaths stages modified, deleted, and type-changed tracked paths into the index file.
func (h RepoHost) updateTrackedPaths(ctx context.Context, target, index string, paths []string) (string, error) {
	return h.runIndexPathspec(ctx, target, index, paths, "add", "-u", "--pathspec-from-file=-", "--pathspec-file-nul")
}

func (h RepoHost) runIndexPathspec(ctx context.Context, target, index string, paths []string, args ...string) (string, error) {
	const maxAttempts = 3
	var (
		out []byte
		err error
	)
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		cmd := gitCommandContext(ctx, h.GitEnv, append([]string{"-C", target, "--literal-pathspecs"}, args...)...)
		subprocenv.Git(nil, "").WithMergeRaw(h.GitEnv...).WithMergeRaw("GIT_INDEX_FILE="+index, "GIT_OPTIONAL_LOCKS=0").Apply(cmd)
		cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00") + "\x00")
		out, err = cmd.CombinedOutput()
		if err == nil || attempt == maxAttempts || !strings.Contains(err.Error(), "signal: killed") || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func (h RepoHost) StagedSnapshot(ctx context.Context, target, dir string, snapshot *WorkSnapshot, withIndex func(string, ...string) (string, error)) error {
	out, err := h.git(ctx, target, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return &PreserveHoldError{Reason: drainmodel.ReasonPreserveIncomplete, Err: fmt.Errorf("locating staged index: %w", err)}
	}
	indexPath := strings.TrimSpace(out)
	body, err := os.ReadFile(indexPath)
	if err != nil {
		return &PreserveHoldError{Reason: drainmodel.ReasonPreserveIncomplete, Err: fmt.Errorf("reading staged index %s: %w", indexPath, err)}
	}
	copied, err := os.CreateTemp(dir, "preserve-staged-")
	if err != nil {
		return err
	}
	name := copied.Name()
	defer os.Remove(name)
	defer os.Remove(name + ".lock")
	if _, err := copied.Write(body); err != nil {
		copied.Close()
		return err
	}
	if err := copied.Close(); err != nil {
		return err
	}
	listed, err := withIndex(name, "ls-files", "-u", "-z")
	if err != nil {
		return &PreserveHoldError{Reason: drainmodel.ReasonPreserveIncomplete, Err: fmt.Errorf("reading staged index %s: %w", indexPath, err)}
	}
	seen := map[string]bool{}
	for _, entry := range strings.Split(listed, "\x00") {
		if _, path, ok := strings.Cut(entry, "\t"); ok && !seen[path] {
			seen[path] = true
			snapshot.Unmerged = append(snapshot.Unmerged, path)
		}
	}
	if len(snapshot.Unmerged) > 0 {
		if _, err := withIndex(name, append([]string{"--literal-pathspecs", "add", "-A", "--"}, snapshot.Unmerged...)...); err != nil {
			return &PreserveHoldError{Reason: drainmodel.ReasonPreserveIncomplete, Err: fmt.Errorf("resolving unmerged paths in staged index %s: %w", indexPath, err)}
		}
	}
	tree, err := withIndex(name, "write-tree")
	if err != nil {
		return &PreserveHoldError{Reason: drainmodel.ReasonPreserveIncomplete, Err: fmt.Errorf("writing staged index %s: %w", indexPath, err)}
	}
	snapshot.IndexTree = strings.TrimSpace(tree)
	return nil
}

func (h RepoHost) hasUnmergedIndex(ctx context.Context, target string) (bool, error) {
	listed, err := h.git(ctx, target, "ls-files", "-u", "-z")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(listed) != "", nil
}

// resetUnmergedIndex resets any unmerged index entries to HEAD without modifying
// working-tree files or other staged entries.
func (h RepoHost) resetUnmergedIndex(ctx context.Context, target string) error {
	listed, err := h.git(ctx, target, "ls-files", "-u", "-z")
	if err != nil {
		return err
	}
	var paths []string
	seen := map[string]bool{}
	for _, entry := range strings.Split(listed, "\x00") {
		if _, path, ok := strings.Cut(entry, "\t"); ok && path != "" && !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	args := append([]string{"--literal-pathspecs", "reset", "--"}, paths...)
	if _, err := h.git(ctx, target, args...); err != nil {
		return err
	}
	h.reportf("loop: reset %d unmerged index path(s) in %s before preserving\n", len(paths), target)
	return nil
}

func SnapshotSummary(stats, prefix string, fence []string) ([]preserved.PreservedFile, string, error) {
	files := []preserved.PreservedFile{}
	added, deleted, outside, binary := 0, 0, 0, 0
	for _, line := range strings.Split(stats, "\x00") {
		if line == "" {
			continue
		}
		cells := strings.SplitN(line, "\t", 3)
		if len(cells) != 3 {
			return nil, "", fmt.Errorf("invalid preservation numstat: %q", line)
		}
		file := preserved.PreservedFile{Path: cells[2], Added: cells[0], Deleted: cells[1], OutsideFence: len(fence) > 0 && !workflow.InsideFence(prefix+cells[2], fence)}
		files = append(files, file)
		if file.OutsideFence {
			outside++
		}
		if file.Added == "-" && file.Deleted == "-" {
			binary++
		} else {
			a, err := strconv.Atoi(file.Added)
			if err != nil {
				return nil, "", fmt.Errorf("invalid preservation numstat %q: %w", line, err)
			}
			d, err := strconv.Atoi(file.Deleted)
			if err != nil {
				return nil, "", fmt.Errorf("invalid preservation numstat %q: %w", line, err)
			}
			added += a
			deleted += d
		}
	}
	return files, fmt.Sprintf("%d files, +%d -%d lines; %d binary files; %d outside fence", len(files), added, deleted, binary, outside), nil
}

func (h RepoHost) SnapshotCovered(ctx context.Context, target, ref, tree string, files []preserved.PreservedFile) error {
	if len(files) == 0 {
		return nil
	}
	changed, err := h.git(ctx, target, "diff", "--name-only", "-z", "--no-renames", ref, tree, "--")
	if err != nil {
		return err
	}
	paths := make(map[string]bool)
	for _, name := range strings.Split(changed, "\x00") {
		paths[name] = true
	}
	uncovered := 0
	for _, file := range files {
		if paths[file.Path] {
			uncovered++
		}
	}
	if uncovered > 0 {
		return drainmodel.Externalf("lane contains newer dirty contents not covered by %s; retain it rather than discard %d changed files", ref, uncovered)
	}
	return nil
}

// PreservedFactEntry is one visible preserved-work listing entry for an item's brief.
// Entries are ordered newest save first (D-ORPD3).
type PreservedFactEntry struct {
	Ref        string // exact Git ref (p.Ref or e.Ref)
	RunID      string // originating run ID (p.RunID or e.RunID)
	Repository string // normalized repository path
	Live       bool   // true for drain.work-preserved; false for drain.ended-work-saved
	Text       string // trimmed full formatted entry body
	Compact    string // single-line bounded entry without unbounded Summary/Reason prose
}

type preservedFactCandidate struct {
	seq   int64
	live  *preserved.PreservedWork
	ended *preserved.EndedWorkSaved
}

// PreservedFactsListFromReader lists the item's visible preserved and ended-work saves,
// newest save event first, from the caller's read snapshot.
func PreservedFactsListFromReader(r *store.Reader, itemID string) ([]PreservedFactEntry, error) {
	events, err := r.EventsOfKind(0, preserved.Kind, preserved.PrunedKind, preserved.EndedKind)
	if err != nil {
		return nil, err
	}
	var cands []*preservedFactCandidate
	for _, e := range events {
		switch e.Kind {
		case preserved.Kind:
			var p preserved.PreservedWork
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, err
			}
			cands = append(cands, &preservedFactCandidate{seq: e.Seq, live: &p})
		case preserved.PrunedKind:
			var p preserved.PreservedWork
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, err
			}
			for _, c := range cands {
				if c.live != nil && c.live.Ref == p.Ref && c.live.Repository == p.Repository {
					c.live.Pruned = true
				}
			}
		case preserved.EndedKind:
			var ended preserved.EndedWorkSaved
			if err := json.Unmarshal(e.Payload, &ended); err != nil {
				return nil, err
			}
			cands = append(cands, &preservedFactCandidate{seq: e.Seq, ended: &ended})
		}
	}
	disposed, err := endeddispose.ReadDisposed(r)
	if err != nil {
		return nil, err
	}
	pruned, err := endeddispose.ReadPrunedRuns(r)
	if err != nil {
		return nil, err
	}
	out := []PreservedFactEntry{}
	seenLive := map[string]bool{}
	seenEnded := map[string]bool{}
	for i := len(cands) - 1; i >= 0; i-- {
		c := cands[i]
		if c.live != nil {
			p := c.live
			if p.ItemID != itemID || p.Pruned {
				continue
			}
			key := filepath.Clean(p.Repository) + "\x00" + p.Ref
			if seenLive[key] {
				continue
			}
			seenLive[key] = true
			out = append(out, livePreservedEntry(*p))
			continue
		}
		e := c.ended
		d, hasDisp := disposed[e.RunID]
		promoted := hasDisp && d.Disposition == endeddispose.Promote && d.TargetItem == itemID
		if (e.ItemID != itemID && !promoted) || pruned[e.RunID] || seenEnded[e.Ref] {
			continue
		}
		seenEnded[e.Ref] = true
		out = append(out, endedPreservedEntry(*e))
	}
	return out, nil
}

func livePreservedEntry(p preserved.PreservedWork) PreservedFactEntry {
	var b strings.Builder
	fmt.Fprintf(&b, "Earlier work exists at %s in %s from run %s: %s. That run stopped: %s. Inspect it before starting over; this is recovery evidence, not a candidate to gate or land.", p.Ref, p.Repository, p.RunID, p.Summary, p.Reason)
	compact := fmt.Sprintf("Earlier work exists at %s in %s from run %s. Inspect it before starting over; this is recovery evidence, not a candidate to gate or land.", p.Ref, p.Repository, p.RunID)
	if p.IndexRef != "" {
		fmt.Fprintf(&b, "\nThe staged index's different contents are preserved at %s.", p.IndexRef)
		compact += " Staged index at " + p.IndexRef + "."
	}
	return PreservedFactEntry{Ref: p.Ref, RunID: p.RunID, Repository: filepath.Clean(p.Repository), Live: true, Text: strings.TrimSpace(b.String()), Compact: compact}
}

func endedPreservedEntry(e preserved.EndedWorkSaved) PreservedFactEntry {
	var b strings.Builder
	fmt.Fprintf(&b, "Earlier ended-item work is saved at %s in %s from run %s: %s. Inspect it with `git -C %s show --stat %s`; recover files with `git -C %s checkout %s -- <path>`. This is recovery evidence, not a candidate to gate or land.", e.Ref, e.Repository, e.RunID, e.Summary, e.Repository, e.Ref, e.Repository, e.Ref)
	compact := fmt.Sprintf("Earlier ended-item work is saved at %s in %s from run %s. This is recovery evidence, not a candidate to gate or land.", e.Ref, e.Repository, e.RunID)
	if e.IndexRef != "" {
		fmt.Fprintf(&b, "\nThe staged index's different contents are preserved at %s.", e.IndexRef)
		compact += " Staged index at " + e.IndexRef + "."
	}
	return PreservedFactEntry{Ref: e.Ref, RunID: e.RunID, Repository: filepath.Clean(e.Repository), Live: false, Text: strings.TrimSpace(b.String()), Compact: compact}
}

// PreservedFactsList is PreservedFactsListFromReader in its own read snapshot.
func PreservedFactsList(ctx context.Context, storePath, itemID string) ([]PreservedFactEntry, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var entries []PreservedFactEntry
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		entries, rerr = PreservedFactsListFromReader(r, itemID)
		return rerr
	})
	return entries, err
}

// PreservedFacts renders the newest-first preserved listing as brief text.
func PreservedFacts(ctx context.Context, storePath, itemID string) (string, error) {
	entries, err := PreservedFactsList(ctx, storePath, itemID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&b, "\n%s\n", e.Text)
	}
	return b.String(), nil
}

type PreservedConflict struct {
	Ref   string
	Paths []string
}

func (c PreservedConflict) Brief() string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nKept work at %s could not be applied. No partial replay was kept in this checkout. Inspect the kept ref and reconcile its changes with this checkout before continuing.\n", c.Ref)
	for _, path := range c.Paths {
		fmt.Fprintf(&b, "- Kept-work conflict: %q\n", path)
	}
	return b.String()
}

// CleanUntrackedNoBackup removes an untracked 0-byte `.nobackup` marker file
// inside a git worktree so legacy worktrees created before the worktree guard
// do not trip `lane-holds-uncommitted-work (?? .nobackup)`. Tracked or
// non-empty `.nobackup` files are never removed.
func CleanUntrackedNoBackup(ctx context.Context, gitFn func(context.Context, string, ...string) (string, error), worktree string) {
	if gitFn == nil || worktree == "" {
		return
	}
	nb := filepath.Join(worktree, ".nobackup")
	info, err := os.Lstat(nb)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		return
	}
	if _, err := gitFn(ctx, worktree, "--no-optional-locks", "ls-files", "--error-unmatch", "--", ".nobackup"); err == nil {
		return
	}
	_ = os.Remove(nb)
}

func (h RepoHost) ApplyPreservedWork(ctx context.Context, lane, target string, p preserved.PreservedWork) (*PreservedConflict, error) {
	if p.Ref == "" {
		return nil, nil
	}
	if _, err := h.git(ctx, target, "rev-parse", "--verify", "--quiet", p.Ref); err != nil {
		return nil, &PreserveHoldError{Reason: drainmodel.ReasonPreservedWorkMissing, Err: fmt.Errorf("preserved work ref %s is missing in %s: %w", p.Ref, target, err)}
	}
	CleanUntrackedNoBackup(ctx, h.git, target)
	status, err := h.git(ctx, target, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return nil, err
	}
	if status != "" {
		first, _, _ := strings.Cut(status, "\n")
		return nil, LaneRefusalf(lane, drainmodel.ReasonLaneUncommittedWork, "commit or remove the files, or reset the lane deliberately",
			"lane %s holds uncommitted work (%s)", lane, first)
	}

	origHead, headErr := h.git(ctx, target, "rev-parse", "--verify", "HEAD")
	if headErr != nil {
		return nil, headErr
	}
	origHead = strings.TrimSpace(origHead)
	parentSHA, parentErr := h.git(ctx, target, "rev-parse", "--verify", "--quiet", p.Ref+"^1")
	if parentErr == nil && strings.TrimSpace(parentSHA) != "" {
		parent := strings.TrimSpace(parentSHA)
		if _, ancErr := h.git(ctx, target, "merge-base", "--is-ancestor", parent, "HEAD"); ancErr != nil {
			if _, ffErr := h.git(ctx, target, "merge-base", "--is-ancestor", "HEAD", parent); ffErr == nil {
				if _, err := h.git(ctx, target, "merge", "--ff-only", parent); err != nil {
					return h.FinishPreservedReplay(ctx, target, p.Ref, nil, err, origHead)
				}
			} else if mergeBase, mbErr := h.git(ctx, target, "merge-base", "HEAD", parent); mbErr == nil {
				mb := strings.TrimSpace(mergeBase)
				if mb != "" && mb != parent {
					if _, cpErr := h.git(ctx, target, "cherry-pick", "--empty=drop", mb+".."+parent); cpErr != nil {
						unmerged, _ := h.git(ctx, target, "diff", "--name-only", "--diff-filter=U", "-z")
						var paths []string
						for _, path := range strings.Split(strings.TrimSuffix(unmerged, "\x00"), "\x00") {
							if path != "" && !slices.Contains(paths, path) {
								paths = append(paths, path)
							}
						}
						_, _ = h.git(ctx, target, "cherry-pick", "--abort")
						if len(paths) > 0 {
							return h.FinishPreservedReplay(ctx, target, p.Ref, paths, nil, origHead)
						}
						return h.FinishPreservedReplay(ctx, target, p.Ref, nil, drainmodel.Externalf("applying preserved commit (%s..%s): %v", mb, parent, cpErr), origHead)
					}
				}
			}
		}
	}

	from := p.Ref + "^1"
	if p.IndexRef != "" {
		if _, err := h.git(ctx, target, "rev-parse", "--verify", "--quiet", p.IndexRef); err != nil {
			return nil, &PreserveHoldError{Reason: drainmodel.ReasonPreservedWorkMissing, Err: fmt.Errorf("preserved staged ref %s is missing in %s: %w", p.IndexRef, target, err)}
		}
		paths, err := h.ApplyPreservedDiff(ctx, target, p.IndexRef+"^1", p.IndexRef, true)
		if err != nil || len(paths) > 0 {
			return h.FinishPreservedReplay(ctx, target, p.Ref, paths, err, origHead)
		}
		from = p.IndexRef
	}
	paths, err := h.ApplyPreservedDiff(ctx, target, from, p.Ref, false)
	return h.FinishPreservedReplay(ctx, target, p.Ref, paths, err, origHead)
}

// FinishPreservedReplay settles one replay step. A clean replay returns nil. Any
// content conflict or error rolls the checkout back to origHead, dropping every partial
// change, and then reports the conflict or the error. The preserved ref is never deleted.
func (h RepoHost) FinishPreservedReplay(ctx context.Context, target, ref string, paths []string, err error, origHead string) (*PreservedConflict, error) {
	if err == nil && len(paths) == 0 {
		return nil, nil
	}
	_, _ = h.git(ctx, target, "cherry-pick", "--abort")
	reset := []string{"reset", "--hard", "HEAD"}
	if origHead != "" {
		reset = []string{"reset", "--hard", origHead}
	}
	if _, resetErr := h.git(ctx, target, reset...); resetErr != nil {
		return nil, drainmodel.Externalf("rolling back preserved work %s: %v (apply error: %v)", ref, resetErr, err)
	}
	if _, cleanErr := h.git(ctx, target, "clean", "-fd"); cleanErr != nil {
		return nil, drainmodel.Externalf("cleaning preserved work %s: %v (apply error: %v)", ref, cleanErr, err)
	}
	if err != nil {
		return nil, err
	}
	return &PreservedConflict{Ref: ref, Paths: paths}, nil
}

func (h RepoHost) ApplyPreservedDiff(ctx context.Context, target, from, to string, index bool) ([]string, error) {
	patch, err := h.git(ctx, target, "diff", "--binary", from, to)
	if err != nil || patch == "" {
		return nil, err
	}
	args := []string{"-C", target, "apply", "--3way"}
	if index {
		args = append(args, "--index")
	}
	cmd := gitCommandContext(ctx, h.GitEnv, args...)
	subprocenv.Git(nil, "").WithMergeRaw(h.GitEnv...).WithMergeRaw("GIT_OPTIONAL_LOCKS=0", "LC_ALL=C").Apply(cmd)
	cmd.Stdin = strings.NewReader(patch)
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf
	err = cmd.Run()
	if err == nil {
		return nil, nil
	}
	stderr := stderrBuf.String()
	paths, contentFailure := ApplyMismatchPaths(stderr)
	if ctx.Err() == nil && contentFailure {
		unmerged, err := h.git(ctx, target, "diff", "--name-only", "--diff-filter=U", "-z")
		if err != nil {
			return nil, err
		}
		for _, path := range strings.Split(strings.TrimSuffix(unmerged, "\x00"), "\x00") {
			if path != "" && !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
		if len(paths) > 0 {
			return paths, nil
		}
	}
	return nil, drainmodel.Externalf("applying preserved work (%s..%s): %v: %s", from, to, err, strings.TrimSpace(stderr))
}

func ApplyMismatchPaths(stderr string) (paths []string, contentFailure bool) {
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "fatal: ") {
			return nil, false
		}
		if path, ok := strings.CutPrefix(line, "Applied patch to '"); ok {
			if path, ok := strings.CutSuffix(path, "' with conflicts."); ok {
				paths = append(paths, path)
			}
			continue
		}
		msg, ok := strings.CutPrefix(line, "error: ")
		if !ok || strings.HasPrefix(msg, "patch failed: ") {
			continue
		}
		matched := false
		for _, suffix := range []string{": patch does not apply", ": does not exist in index", ": already exists in index", ": already exists in working directory", ": does not match index", ": wrong type"} {
			if path, ok := strings.CutSuffix(msg, suffix); ok {
				if !slices.Contains(paths, path) {
					paths = append(paths, path)
				}
				matched = true
				break
			}
		}
		if !matched {
			return nil, false
		}
	}
	return paths, true
}
