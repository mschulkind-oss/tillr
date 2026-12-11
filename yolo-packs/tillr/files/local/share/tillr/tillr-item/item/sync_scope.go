// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package item

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr/store"
)

// ReadRoadmapDocuments resolves explicit --roadmap flags or <root>/.tillr.toml's
// (and optional <root>/.tillr/local.toml's) [sync] roadmaps setting, validates
// every selected roadmap and its direct tracked Markdown links before a caller
// opens a writer, and reads all tracked regular docs/**/*.md files when scoped
// so out-of-scope blocks can be reported as skipped.
// Paths are repository-relative; explicit roadmaps need not be named roadmap.md.
func ReadRoadmapDocuments(root string, roadmaps []string) ([]SyncDocument, []string, error) {
	var designDirs []string
	if root != "" {
		syncCfg, err := ReadSyncSettings(root)
		if err != nil {
			if len(roadmaps) == 0 {
				return nil, nil, Usagef("%s", err)
			}
		} else {
			designDirs = syncCfg.EffectiveDesignDirs()
			if len(roadmaps) == 0 {
				roadmaps = syncCfg.Roadmaps
			}
		}
	}
	if len(roadmaps) == 0 {
		docs, err := ReadSyncDocuments(root)
		return docs, nil, err
	}
	paths, err := docshare.TrackedPathsForDirs(root, designDirs)
	if err != nil {
		var subdir docshare.SubdirectoryError
		if errors.As(err, &subdir) {
			return nil, nil, Usagef("%s", err)
		}
		return nil, nil, Externalf("%s", err)
	}
	tracked := map[string]bool{}
	for _, p := range paths {
		tracked[p] = true
	}
	selected := []string{}
	seen := map[string]bool{}
	for _, given := range roadmaps {
		p := filepath.ToSlash(filepath.Clean(given))
		if filepath.IsAbs(given) || p == "." || p == ".." || strings.HasPrefix(p, "../") || !strings.HasSuffix(p, ".md") {
			return nil, nil, Usagef("--roadmap %q must name a tracked Markdown file", given)
		}
		if tracked[p] {
			// Already verified as tracked in docs/ or configured design_dirs.
		} else if strings.HasPrefix(p, "docs/") {
			return nil, nil, Usagef("--roadmap %q must name a tracked Markdown file", given)
		} else {
			ok, err := isTrackedFile(root, p)
			if err != nil {
				return nil, nil, Externalf("%s", err)
			}
			if !ok {
				return nil, nil, Usagef("--roadmap %q must name a tracked Markdown file", given)
			}
		}
		if err := checkSyncFile(root, p); err != nil {
			return nil, nil, Usagef("--roadmap %q must name an existing regular tracked Markdown file: %v", given, err)
		}
		if !seen[p] {
			selected = append(selected, p)
			seen[p] = true
		}
	}
	readByPath := map[string][]byte{}
	selectedDocs := make([]SyncDocument, 0, len(selected))
	for _, p := range selected {
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			return nil, nil, Externalf("reading %s: %v", p, err)
		}
		readByPath[p] = content
		selectedDocs = append(selectedDocs, SyncDocument{Path: p, Content: content})
	}
	checkedLinks := map[string]bool{}
	var linkedOutside []string
	loadOutsideLink := func(p string) error {
		if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") || !strings.HasSuffix(p, ".md") {
			return nil
		}
		if tracked[p] || seen[p] || checkedLinks[p] || strings.HasPrefix(p, "docs/") {
			return nil
		}
		checkedLinks[p] = true
		ok, err := isTrackedFile(root, p)
		if err != nil {
			return Externalf("%s", err)
		}
		if !ok {
			return nil
		}
		if err := checkSyncFile(root, p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return Usagef("scoped document %q must be a regular tracked file without symlink traversal: %v", p, err)
		}
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return Externalf("reading %s: %v", p, err)
		}
		readByPath[p] = content
		linkedOutside = append(linkedOutside, p)
		return nil
	}
	for _, doc := range selectedDocs {
		var linkErr error
		roadmapLines(doc, func(_ int, text string, _ bool) {
			if linkErr != nil {
				return
			}
			for _, m := range linkTarget.FindAllStringSubmatch(text, -1) {
				p := roadmapLink(doc.Path, m[1])
				if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") || !strings.HasSuffix(p, ".md") {
					continue
				}
				if seen[p] || checkedLinks[p] {
					continue
				}
				if tracked[p] {
					checkedLinks[p] = true
					if err := checkSyncFile(root, p); err != nil && !errors.Is(err, os.ErrNotExist) {
						linkErr = Usagef("scoped document %q must be a regular tracked file without symlink traversal: %v", p, err)
						return
					}
					continue
				}
				if err := loadOutsideLink(p); err != nil {
					linkErr = err
					return
				}
				if _, loaded := readByPath[p]; loaded && !strings.HasSuffix(p, "-plan.md") {
					if err := loadOutsideLink(companionPlanPath(p)); err != nil {
						linkErr = err
						return
					}
				}
			}
		})
		if linkErr != nil {
			return nil, nil, linkErr
		}
	}
	docs := make([]SyncDocument, 0, len(paths)+len(selected)+len(linkedOutside))
	for _, p := range paths {
		if content, ok := readByPath[p]; ok {
			docs = append(docs, SyncDocument{Path: p, Content: content})
			continue
		}
		if err := checkSyncFile(root, p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if _, isUsage := RejectionOf(err); isUsage {
				continue
			}
			return nil, nil, Externalf("statting %s: %v", p, err)
		}
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, Externalf("reading %s: %v", p, err)
		}
		docs = append(docs, SyncDocument{Path: p, Content: content})
	}
	for _, p := range selected {
		if !tracked[p] {
			docs = append(docs, SyncDocument{Path: p, Content: readByPath[p]})
		}
	}
	for _, p := range linkedOutside {
		docs = append(docs, SyncDocument{Path: p, Content: readByPath[p]})
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].Path < docs[j].Path })
	return docs, selected, nil
}

func skippedRoadmapLinkMessage(root, rawLink, target string) string {
	if target == ".." || strings.HasPrefix(target, "../") {
		return fmt.Sprintf("linked Markdown %q resolves outside the repository and was skipped", rawLink)
	}
	if root != "" {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(target))); err == nil {
			return fmt.Sprintf("linked Markdown %q was skipped (untracked or outside sync scope)", target)
		}
		return fmt.Sprintf("linked Markdown %q was skipped (file does not exist or is not tracked)", target)
	}
	return fmt.Sprintf("linked Markdown %q was skipped (not present in tracked sync documents)", target)
}

func isTrackedFile(root, p string) (bool, error) {
	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--", p)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("checking tracked path %s in %s with git: %v: %s", p, root, err, strings.TrimSpace(stderr.String()))
	}
	for _, name := range strings.Split(string(out), "\x00") {
		if name == p {
			return true, nil
		}
	}
	return false, nil
}

// A tracked symlink is not the Markdown it points to; neither an explicit
// roadmap nor a direct link may import blocks from an untracked target.
func checkSyncFile(root, file string) error {
	parts := strings.Split(file, "/")
	current := root
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return Usagef("%s is a symlink", file)
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() {
			return Usagef("%s is not a regular file", file)
		}
		if i < len(parts)-1 && !info.IsDir() {
			return Usagef("%s has a non-directory parent", file)
		}
	}
	return nil
}

func unreadRankRefusal(id string) error {
	return Usagef("narrowed sync cannot change unread item %q's rank; placement needs a sync of every document", id)
}

// scopedPlacementRefusal is the refusal for a placement beside its source that would
// re-key an item the narrowed sync did not read. It names the item being placed, its
// source, the neighbors whose keys left no gap and the first unread item the re-key
// reaches, so the stop points at the placement rather than at an arbitrary item. A
// nil keys slice (a single new key) never refuses.
func scopedPlacementRefusal(target, from string, rest []orderedItem, pos int, keys []string, allowed map[string]bool) error {
	if allowed == nil || keys == nil {
		return nil
	}
	final := append(append(append([]orderedItem{}, rest[:pos]...), orderedItem{id: target}), rest[pos:]...)
	for i, v := range final {
		if v.id == target || allowed[v.id] || v.rank == keys[i] {
			continue
		}
		neighbors := []string{}
		if pos > 0 {
			neighbors = append(neighbors, fmt.Sprintf("%q (key %q)", rest[pos-1].id, rest[pos-1].rank))
		}
		if pos < len(rest) {
			neighbors = append(neighbors, fmt.Sprintf("%q (key %q)", rest[pos].id, rest[pos].rank))
		}
		return Usagef("narrowed sync cannot place item %q after its source %q: its neighbors %s left no key gap, and re-keying unread item %q needs a sync of every document",
			target, from, strings.Join(neighbors, " and "), v.id)
	}
	return nil
}

func allowedDocuments(in SyncInput) map[string]bool {
	if !in.Partial {
		return nil
	}
	allowed := map[string]bool{}
	for _, d := range in.Documents {
		allowed[d.Path] = true
	}
	return allowed
}

// Source and saved-order placement may need to rewrite crowded rank keys. A
// narrowed transaction must refuse that operation rather than rewrite an unread
// item. Returning an error rolls back the caller's entire sync transaction.
func protectUnreadRanks(r *store.Reader, allowed map[string]bool) (func(*store.Reader) error, error) {
	noop := func(*store.Reader) error { return nil }
	if allowed == nil {
		return noop, nil
	}
	ranks := map[string]string{}
	rows, err := r.Query(`SELECT item_id, rank, rank_before, roadmap_file FROM items`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, rank, rankBefore, roadmapFile string
		if err := rows.Scan(&id, &rank, &rankBefore, &roadmapFile); err != nil {
			rows.Close()
			return nil, err
		}
		if !allowed[id] && (rankBefore == "" || roadmapFile != "") {
			ranks[id] = rank
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return func(after *store.Reader) error {
		for id, before := range ranks {
			var rank string
			if err := after.QueryRow(`SELECT rank FROM items WHERE item_id=?`, id).Scan(&rank); err != nil {
				return err
			}
			if rank != before {
				return unreadRankRefusal(id)
			}
		}
		return nil
	}, nil
}

// Partial reports deliberately encode null, not zero, for observations that
// require every document. Keep integer fields for whole-sync Go consumers.
func (report SyncReport) MarshalJSON() ([]byte, error) {
	if report.SkippedBlocks == nil {
		report.SkippedBlocks = []SyncSkippedBlock{}
	}
	type alias SyncReport
	if !report.Partial {
		return json.Marshal(alias(report))
	}
	return json.Marshal(struct {
		alias
		UnsharedOpen   *int `json:"unshared_open"`
		StaleDocBlocks *int `json:"stale_doc_blocks"`
	}{alias: alias(report)})
}
