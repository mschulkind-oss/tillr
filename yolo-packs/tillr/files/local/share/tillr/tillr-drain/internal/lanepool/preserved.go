package lanepool

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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
}

// BaseInCheckout answers base when the lane's checkout holds it as a commit, and the
// lane's own recorded base otherwise.
func (h RepoHost) BaseInCheckout(ctx context.Context, lane, base string) string {
	if base == "" {
		return base
	}
	if _, err := h.git(ctx, h.laneTarget(lane), "cat-file", "-e", base+"^{commit}"); err != nil {
		return h.laneBase(lane)
	}
	return base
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

func (h RepoHost) PreserveWorkFromBase(ctx context.Context, lane, runID, base, reason string) error {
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
	base = h.BaseInCheckout(ctx, lane, base)
	base = h.WorkStartBase(ctx, lane, runID, target, base)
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
		return drainmodel.Externalf("preserved ref %s is missing without a retention record; retain lane %s", ref, lane)
	}
	// A lock a killed git left would refuse the lane's reset after this (index_lock.go).
	if err := h.clearStaleIndexLock(ctx, lane, runID); err != nil {
		return err
	}
	status, err := h.git(ctx, target, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if strings.TrimSpace(status) != "" {
		snapshot, err := h.SnapshotWork(ctx, lane, runID)
		if err != nil {
			return err
		}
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
				if err != nil && !os.IsNotExist(err) {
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
				return nil
			}
			p = preserved.PreservedWork{RunID: runID, LaneID: lane, Ref: ref, Repository: target, Reason: reason, Files: snapshot.Files, Summary: snapshot.Summary, Unmerged: snapshot.Unmerged,
				UntrackedFiles: snapshot.Untracked.Files, UntrackedBytes: snapshot.Untracked.Bytes, TopUntrackedDirs: snapshot.Untracked.TopDirs, SkippedSpecial: snapshot.Untracked.Skipped}
			p.ItemID, err = h.PreservationItem(ctx, runID)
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
			fenceBody, err := os.ReadFile(filepath.Join(h.laneDirPath(lane), FenceFile))
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			fence := FenceEntries(string(fenceBody))
			prefix := h.fencePrefix(ctx, target)
			stats, err := h.git(ctx, target, "diff", "--numstat", "-z", "--no-renames", base, head)
			if err != nil {
				return err
			}
			files, summary, err := SnapshotSummary(stats, prefix, fence)
			if err != nil {
				return err
			}
			p = preserved.PreservedWork{RunID: runID, LaneID: lane, Ref: ref, Repository: target, Reason: reason, Files: files, Summary: summary}
			p.ItemID, err = h.PreservationItem(ctx, runID)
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
		return nil
	}
	if err := h.CopyPreservedRef(ctx, target, p); err != nil {
		return err
	}
	if err := storelog.AppendJudgment(ctx, h.Store, WorkPreservedKind, "run", runID, p.ForEvent(), h.now().UTC()); err != nil {
		return err
	}
	h.reportf("loop: earlier work exists at %s: %s (%s)\n", p.Ref, p.Summary, p.Reason)
	return nil
}

func (h RepoHost) PreservationItem(ctx context.Context, runID string) (string, error) {
	s, err := store.OpenRead(ctx, h.Store)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var itemID string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		err := r.QueryRow(`SELECT item_id FROM runs WHERE run_id = ?`, runID).Scan(&itemID)
		if err == sql.ErrNoRows {
			err = r.QueryRow(`SELECT item_id FROM dispatches WHERE run_id = ? ORDER BY dispatched_at DESC LIMIT 1`, runID).Scan(&itemID)
		}
		if err == sql.ErrNoRows {
			var hasNodeRuns bool
			if tableErr := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='node_runs')`).Scan(&hasNodeRuns); tableErr == nil && hasNodeRuns {
				err = r.QueryRow(`SELECT item_id FROM node_runs WHERE run_id = ? LIMIT 1`, runID).Scan(&itemID)
			}
		}
		if err == sql.ErrNoRows {
			err = r.QueryRow(`SELECT json_extract(payload, '$.decision.item_id') FROM events WHERE kind IN (?, ?) AND object_type = 'run' AND object_id = ? AND json_extract(payload, '$.decision.item_id') IS NOT NULL ORDER BY seq DESC LIMIT 1`, runhistory.DispatchStartedKind, "drain.node-advanced", runID).Scan(&itemID)
		}
		return err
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
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", target}, args...)...)
	cmd.Stdin = bytes.NewReader(body)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	sha, err := cmd.Output()
	if err != nil {
		return drainmodel.Externalf("writing %s (%d files, %d staged files): git commit-tree in %s: %v: %s", p.Ref, len(p.Files), len(p.IndexFiles), target, err, strings.TrimSpace(stderr.String()))
	}
	_, err = h.git(ctx, target, "update-ref", p.Ref, strings.TrimSpace(string(sha)), "")
	return err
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
	return old, terminal, err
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
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", target}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index, "GIT_OPTIONAL_LOCKS=0")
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
	listed, err := h.git(ctx, target, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return snapshot, err
	}
	var untrackedPaths []string
	for _, path := range strings.Split(listed, "\x00") {
		if path != "" {
			untrackedPaths = append(untrackedPaths, path)
		}
	}
	snapshot.Untracked = preserved.InventoryUntracked(target, untrackedPaths)
	addArgs := []string{"add", "-A", "--", "."}
	for _, path := range snapshot.Untracked.Skipped {
		addArgs = append(addArgs, ":(exclude,literal)"+path)
	}
	if _, err := git(addArgs...); err != nil {
		return snapshot, err
	}
	tree, err := git("write-tree")
	if err != nil {
		return snapshot, err
	}
	snapshot.Tree = strings.TrimSpace(tree)
	fenceBody, err := os.ReadFile(filepath.Join(h.laneDirPath(lane), FenceFile))
	if err != nil && !os.IsNotExist(err) {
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
	if snapshot.IndexTree == "" {
		snapshot.IndexTree = snapshot.Tree
	}
	stats, err = git("diff", "--numstat", "-z", "--no-renames", snapshot.Head, snapshot.IndexTree)
	if err != nil {
		return snapshot, err
	}
	snapshot.IndexFiles, snapshot.IndexSummary, err = SnapshotSummary(stats, prefix, fence)
	return snapshot, err
}

func (h RepoHost) StagedSnapshot(ctx context.Context, target, dir string, snapshot *WorkSnapshot, withIndex func(string, ...string) (string, error)) error {
	snapshot.IndexTree = snapshot.Head
	out, err := h.git(ctx, target, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return err
	}
	body, err := os.ReadFile(strings.TrimSpace(out))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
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
	unreadable := func(err error) error {
		snapshot.IndexTree = ""
		snapshot.IndexNote = "the lane's index could not be read (" + gatespans.HeavyBrief(err.Error()) + "), so no staged snapshot was kept apart from the working copy's"
		return nil
	}
	listed, err := withIndex(name, "ls-files", "-u", "-z")
	if err != nil {
		return unreadable(err)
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
			return unreadable(err)
		}
	}
	tree, err := withIndex(name, "write-tree")
	if err != nil {
		return unreadable(err)
	}
	snapshot.IndexTree = strings.TrimSpace(tree)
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
		if file.Added == "-" {
			binary++
		} else {
			a, _ := strconv.Atoi(file.Added)
			d, _ := strconv.Atoi(file.Deleted)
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

func PreservedFacts(ctx context.Context, storePath, itemID string) (string, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var b strings.Builder
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		saved, err := preserved.ReadPreservedWork(r)
		if err != nil {
			return err
		}
		for _, p := range saved {
			if p.ItemID != itemID || p.Pruned {
				continue
			}
			fmt.Fprintf(&b, "\nEarlier work exists at %s in %s from run %s: %s. That run stopped: %s. Inspect it before starting over; this is recovery evidence, not a candidate to gate or land.\n", p.Ref, p.Repository, p.RunID, p.Summary, p.Reason)
			if p.IndexRef != "" {
				fmt.Fprintf(&b, "The staged index's different contents are preserved at %s.\n", p.IndexRef)
			}
		}
		ended, err := preserved.ReadEndedWork(r)
		if err != nil {
			return err
		}
		disposed, err := endeddispose.ReadDisposed(r)
		if err != nil {
			return err
		}
		pruned, err := endeddispose.ReadPrunedRuns(r)
		if err != nil {
			return err
		}
		cited := map[string]bool{}
		for _, e := range ended {
			d, hasDisp := disposed[e.RunID]
			promoted := hasDisp && d.Disposition == endeddispose.Promote && d.TargetItem == itemID
			if (e.ItemID != itemID && !promoted) || pruned[e.RunID] || cited[e.Ref] {
				continue
			}
			cited[e.Ref] = true
			fmt.Fprintf(&b, "\nEarlier ended-item work is saved at %s in %s from run %s: %s. Inspect it with `git -C %s show --stat %s`; recover files with `git -C %s checkout %s -- <path>`. This is recovery evidence, not a candidate to gate or land.\n", e.Ref, e.Repository, e.RunID, e.Summary, e.Repository, e.Ref, e.Repository, e.Ref)
			if e.IndexRef != "" {
				fmt.Fprintf(&b, "The staged index's different contents are preserved at %s.\n", e.IndexRef)
			}
		}
		return nil
	})
	return b.String(), err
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

func (h RepoHost) ApplyPreservedWork(ctx context.Context, lane, target string, p preserved.PreservedWork) (*PreservedConflict, error) {
	if p.Ref == "" {
		return nil, nil
	}
	if _, err := h.git(ctx, target, "rev-parse", "--verify", "--quiet", p.Ref); err != nil {
		return nil, nil
	}
	status, err := h.git(ctx, target, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	if status != "" {
		first, _, _ := strings.Cut(status, "\n")
		return nil, LaneRefusalf(lane, drainmodel.ReasonLaneUncommittedWork, "commit or remove the files, or reset the lane deliberately",
			"lane %s holds uncommitted work (%s)", lane, first)
	}

	parentSHA, parentErr := h.git(ctx, target, "rev-parse", "--verify", "--quiet", p.Ref+"^1")
	if parentErr == nil && strings.TrimSpace(parentSHA) != "" {
		parent := strings.TrimSpace(parentSHA)
		if _, ancErr := h.git(ctx, target, "merge-base", "--is-ancestor", parent, "HEAD"); ancErr != nil {
			if _, ffErr := h.git(ctx, target, "merge-base", "--is-ancestor", "HEAD", parent); ffErr == nil {
				if _, err := h.git(ctx, target, "merge", "--ff-only", parent); err != nil {
					return nil, err
				}
			} else if mergeBase, mbErr := h.git(ctx, target, "merge-base", "HEAD", parent); mbErr == nil {
				mb := strings.TrimSpace(mergeBase)
				if mb != "" && mb != parent {
					if _, cpErr := h.git(ctx, target, "cherry-pick", mb+".."+parent); cpErr != nil {
						unmerged, _ := h.git(ctx, target, "diff", "--name-only", "--diff-filter=U", "-z")
						var paths []string
						for _, path := range strings.Split(strings.TrimSuffix(unmerged, "\x00"), "\x00") {
							if path != "" && !slices.Contains(paths, path) {
								paths = append(paths, path)
							}
						}
						_, _ = h.git(ctx, target, "cherry-pick", "--abort")
						if len(paths) > 0 {
							return h.FinishPreservedReplay(ctx, target, p.Ref, paths, nil)
						}
						return nil, drainmodel.Externalf("applying preserved commit (%s..%s): %v", mb, parent, cpErr)
					}
				}
			}
		}
	}

	from := p.Ref + "^1"
	if p.IndexRef != "" {
		if _, err := h.git(ctx, target, "rev-parse", "--verify", "--quiet", p.IndexRef); err == nil {
			paths, err := h.ApplyPreservedDiff(ctx, target, p.IndexRef+"^1", p.IndexRef, true)
			if err != nil || len(paths) > 0 {
				return h.FinishPreservedReplay(ctx, target, p.Ref, paths, err)
			}
			from = p.IndexRef
		}
	}
	paths, err := h.ApplyPreservedDiff(ctx, target, from, p.Ref, false)
	return h.FinishPreservedReplay(ctx, target, p.Ref, paths, err)
}

func (h RepoHost) FinishPreservedReplay(ctx context.Context, target, ref string, paths []string, err error) (*PreservedConflict, error) {
	if err == nil && len(paths) == 0 {
		return nil, nil
	}
	if _, resetErr := h.git(ctx, target, "reset", "--hard", "HEAD"); resetErr != nil {
		return nil, drainmodel.Externalf("rolling back preserved work %s: %v (apply error: %v)", ref, resetErr, err)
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
	args := []string{"-C", target, "apply"}
	if index {
		args = append(args, "--index")
	}
	apply := func(args []string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
		cmd.Stdin = strings.NewReader(patch)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stderr.String(), err
	}
	if _, err := apply(args); err == nil {
		return nil, nil
	}
	stderr, err := apply(append(args, "--3way"))
	if err == nil {
		return nil, nil
	}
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
