package lanepool

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/store"
)

// PreservedLaneDirtyCovered permits discarding only dirty bytes already retained
// for this checkout's original run. Incoming item ownership is irrelevant: the
// committed head is admitted separately by refuseUnlandedCommit.
func (h RepoHost) PreservedLaneDirtyCovered(ctx context.Context, lane, worktree string) (bool, error) {
	return h.preservedLaneDirtyCovered(ctx, lane, worktree, "")
}

// PreservedLaneDirtyCoveredAtBase also recognizes a checkout moved to the exact
// base being staged while its already-preserved dirty bytes remained in place.
func (h RepoHost) PreservedLaneDirtyCoveredAtBase(ctx context.Context, lane, worktree, base string) (bool, error) {
	return h.preservedLaneDirtyCovered(ctx, lane, worktree, strings.TrimSpace(base))
}

func (h RepoHost) preservedLaneDirtyCovered(ctx context.Context, lane, worktree, base string) (bool, error) {
	if h.Store == "" {
		return false, nil
	}
	db, err := store.OpenRead(ctx, h.Store)
	if err != nil {
		return false, err
	}
	var saved []preserved.PreservedWork
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		saved, err = preserved.ReadPreservedWork(r)
		return err
	})
	db.Close()
	if err != nil {
		return false, err
	}
	head, err := h.git(ctx, worktree, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	if filepath.Clean(h.laneTarget(lane)) != filepath.Clean(worktree) {
		return false, nil
	}
	// clearWorktree removes ignored files too, but preservation never snapshots
	// them. Their presence cannot borrow a proof about the visible dirty paths.
	ignored, err := h.git(ctx, worktree, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return false, err
	}
	if ignored != "" {
		return false, nil
	}
	for _, p := range saved {
		if p.Pruned || p.LaneID != lane || p.RunID == "" || p.Ref != PreservedPrefix+p.RunID || (filepath.Clean(p.Repository) != filepath.Clean(h.Root) && filepath.Clean(p.Repository) != filepath.Clean(worktree)) {
			continue
		}
		parent, err := h.git(ctx, worktree, "rev-parse", "--verify", p.Ref+"^1")
		if err != nil || (strings.TrimSpace(parent) != strings.TrimSpace(head) && (base == "" || strings.TrimSpace(head) != base)) {
			continue
		}
		if p.FilesOmitted > 0 || p.IndexFilesOmit > 0 {
			// The event caps its lists; the commit message holds the full record.
			body, err := h.git(ctx, worktree, "show", "-s", "--format=%B", p.Ref)
			if err != nil {
				continue
			}
			var full preserved.PreservedWork
			if json.Unmarshal([]byte(body), &full) != nil {
				continue
			}
			p.Files, p.IndexFiles = full.Files, full.IndexFiles
		}
		snapshot, err := h.SnapshotWork(ctx, lane, p.RunID)
		if err != nil {
			return false, err
		}
		if snapshot.IndexNote != "" || len(snapshot.Unmerged) != 0 || !PreservedPathsCover(p.Files, snapshot.Files) {
			continue
		}
		indexRef, indexFiles := p.IndexRef, p.IndexFiles
		if indexRef == "" {
			indexRef, indexFiles = p.Ref, p.Files
		}
		if indexRef != p.Ref && indexRef != p.Ref+"^2" {
			continue
		}
		if !PreservedPathsCover(indexFiles, snapshot.IndexFiles) {
			continue
		}
		if err := h.SnapshotCovered(ctx, worktree, p.Ref, snapshot.Tree, snapshot.Files); err != nil {
			continue
		}
		if err := h.SnapshotCovered(ctx, worktree, indexRef, snapshot.IndexTree, snapshot.IndexFiles); err != nil {
			continue
		}
		return true, nil
	}
	return false, nil
}

func PreservedPathsCover(saved, current []preserved.PreservedFile) bool {
	paths := map[string]bool{}
	for _, file := range saved {
		paths[file.Path] = true
	}
	for _, file := range current {
		if !paths[file.Path] {
			return false
		}
	}
	return true
}
