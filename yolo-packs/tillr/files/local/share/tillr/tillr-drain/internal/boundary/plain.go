// tillr-arch: layer=1 imports=drainmodel
package boundary

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

const (
	DefaultPlainMaxEntries = 100_000
	DefaultPlainMaxBytes   = int64(2) << 30 // 2 GiB
)

var plainTargetMetadataFiles = []string{
	"brief.md",
	"session-id",
	"ending_capability",
	"brace_literals",
}

// defaultPlainRootExcludeDirs lists heavy/ignored directory names skipped during
// <root> walks in TakePlainBoundary so non-landing repos with large build,
// dependency, or tool-state trees do not trip the 2 GiB walk cap.
var defaultPlainRootExcludeDirs = map[string]bool{
	".git":          true,
	".venv":         true,
	"node_modules":  true,
	".yolo":         true,
	".tillr":        true,
	"target":        true,
	"dist":          true,
	"build":         true,
	"out":           true,
	"vendor":        true,
	"venv":          true,
	".cache":        true,
	".cargo":        true,
	".gradle":       true,
	".next":         true,
	".nuxt":         true,
	".svelte-kit":   true,
	".turbo":        true,
	"__pycache__":   true,
	".pytest_cache": true,
	".mypy_cache":   true,
	".ruff_cache":   true,
	".parcel-cache": true,
	".zig-cache":    true,
	"zig-out":       true,
}

// defaultPlainLaneRootExcludeDirs lists loop-managed Tier-2 directories under
// <lane-root> that the loop itself may create lazily while launching a step
// (shared language caches and warm lane pool slots), so their appearance during
// a bracket is not a run's host-boundary violation.
var defaultPlainLaneRootExcludeDirs = map[string]bool{
	".caches":     true,
	".pool-lanes": true,
}

// PlainBoundarySpec describes the directory trees a Git-free plain boundary
// snapshot covers.
type PlainBoundarySpec struct {
	Root        string
	LaneRoot    string
	Store       string
	Targets     []string
	Lanes       []string
	SiblingDirs []string
	WorkingDir  string
	RunID       string
	Dir         string
	MaxEntries  int
	MaxBytes    int64
}

// PlainEntry is one filesystem entry recorded without following symlinks.
type PlainEntry struct {
	Path       string `json:"path"`
	Kind       string `json:"kind"` // "regular", "dir", "symlink", "special"
	Mode       uint32 `json:"mode,omitempty"`
	Size       int64  `json:"size,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	LinkTarget string `json:"link_target,omitempty"`
}

// PlainTree is one walked root and its sorted entries.
type PlainTree struct {
	Root    string       `json:"root"`
	Entries []PlainEntry `json:"entries"`
}

// PlainBoundary is a Git-free, SHA-256 filesystem snapshot.
type PlainBoundary struct {
	Root        string               `json:"root,omitempty"`
	LaneRoot    string               `json:"lane_root,omitempty"`
	Store       string               `json:"store,omitempty"`
	Targets     []string             `json:"targets,omitempty"`
	Lanes       []string             `json:"lanes,omitempty"`
	SiblingDirs []string             `json:"sibling_dirs,omitempty"`
	WorkingDir  string               `json:"working_dir,omitempty"`
	RunID       string               `json:"run_id,omitempty"`
	Trees       map[string]PlainTree `json:"trees"`
}

type plainWalkBudget struct {
	entries    int
	bytes      int64
	maxEntries int
	maxBytes   int64
}

func (b *plainWalkBudget) addEntry() error {
	b.entries++
	if b.entries > b.maxEntries {
		return fmt.Errorf("plain boundary walk exceeded %d entries (tip: for non-landing charters, pass a dedicated empty --root directory)", b.maxEntries)
	}
	return nil
}

func (b *plainWalkBudget) addBytes(n int64) error {
	b.bytes += n
	if b.bytes > b.maxBytes {
		return fmt.Errorf("plain boundary walk exceeded %d bytes (tip: for non-landing charters, pass a dedicated empty --root directory)", b.maxBytes)
	}
	return nil
}

// TakePlainBoundary walks the configured trees using os.Lstat + os.Readlink
// and SHA-256 hashing for regular files. It fails closed on any read error or
// safety-bound overflow.
func TakePlainBoundary(ctx context.Context, spec PlainBoundarySpec) (*PlainBoundary, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	maxEntries := spec.MaxEntries
	if maxEntries <= 0 {
		maxEntries = DefaultPlainMaxEntries
	}
	maxBytes := spec.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultPlainMaxBytes
	}
	budget := &plainWalkBudget{maxEntries: maxEntries, maxBytes: maxBytes}
	out := &PlainBoundary{
		Root:        spec.Root,
		LaneRoot:    spec.LaneRoot,
		Store:       spec.Store,
		Targets:     append([]string(nil), spec.Targets...),
		Lanes:       append([]string(nil), spec.Lanes...),
		SiblingDirs: append([]string(nil), spec.SiblingDirs...),
		WorkingDir:  spec.WorkingDir,
		RunID:       spec.RunID,
		Trees:       map[string]PlainTree{},
	}

	if spec.Dir != "" {
		absDir, err := absCleanPath(spec.Dir)
		if err != nil {
			return nil, err
		}
		entries, err := walkPlainTree(ctx, absDir, nil, nil, budget)
		if err != nil {
			return nil, err
		}
		out.Trees["target"] = PlainTree{Root: absDir, Entries: entries}
		return out, nil
	}

	if spec.Root == "" && spec.LaneRoot == "" {
		return nil, fmt.Errorf("plain boundary requires Root, LaneRoot, or Dir")
	}

	if spec.Root != "" {
		absRoot, err := absCleanPath(spec.Root)
		if err != nil {
			return nil, err
		}
		excludes := []string{drainmodel.LoopDir(absRoot)}
		if spec.Store != "" {
			absStore, err := absCleanPath(spec.Store)
			if err != nil {
				return nil, err
			}
			excludes = append(excludes, absStore, absStore+"-wal", absStore+"-shm", absStore+"-journal")
		}
		if spec.LaneRoot != "" {
			absLaneRoot, err := absCleanPath(spec.LaneRoot)
			if err != nil {
				return nil, err
			}
			excludes = append(excludes, absLaneRoot)
		}
		entries, err := walkPlainTree(ctx, absRoot, excludes, defaultPlainRootExcludeDirs, budget)
		if err != nil {
			return nil, err
		}
		out.Trees["root"] = PlainTree{Root: absRoot, Entries: entries}
	}

	if spec.LaneRoot != "" {
		absLaneRoot, err := absCleanPath(spec.LaneRoot)
		if err != nil {
			return nil, err
		}
		targetSet, err := canonicalPathSet(spec.Targets)
		if err != nil {
			return nil, err
		}
		siblingSet, err := canonicalPathSet(spec.SiblingDirs)
		if err != nil {
			return nil, err
		}
		laneSet, err := canonicalPathSet(spec.Lanes)
		if err != nil {
			return nil, err
		}

		// The caller already supplies the bounded active lane set from the lane
		// directory index. Snapshot those paths directly instead of listing every
		// historical top-level entry under the lane root.
		activeAtRoot := map[string]bool{}
		for laneDir := range laneSet {
			if filepath.Dir(laneDir) == absLaneRoot {
				activeAtRoot[laneDir] = true
			}
		}
		for target := range targetSet {
			if filepath.Dir(target) == absLaneRoot {
				activeAtRoot[target] = true
			}
		}
		var laneRootEntries []PlainEntry
		for full := range activeAtRoot {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if siblingSet[full] {
				continue
			}
			entry, err := statPlainEntry(filepath.Base(full), full, budget)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			laneRootEntries = append(laneRootEntries, entry)
		}
		sortPlainEntries(laneRootEntries)
		out.Trees["lane_root"] = PlainTree{Root: absLaneRoot, Entries: laneRootEntries}

		// Watch idle lanes recursively.
		for laneDir := range laneSet {
			if targetSet[laneDir] || siblingSet[laneDir] {
				continue
			}
			entries, err := walkPlainTree(ctx, laneDir, nil, nil, budget)
			if err != nil {
				return nil, err
			}
			out.Trees["lane:"+laneDir] = PlainTree{Root: laneDir, Entries: entries}
		}

		// Watch target staging metadata files while excusing working_dir, scratch, durable, nodes.
		for targetDir := range targetSet {
			metaEntries, err := statTargetMetadata(ctx, targetDir, budget)
			if err != nil {
				return nil, err
			}
			out.Trees["target_meta:"+targetDir] = PlainTree{Root: targetDir, Entries: metaEntries}
		}
	}

	return out, nil
}

func statTargetMetadata(ctx context.Context, targetDir string, budget *plainWalkBudget) ([]PlainEntry, error) {
	info, err := os.Lstat(targetDir)
	if err != nil {
		return nil, fmt.Errorf("stating target lane %s: %w", targetDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("target lane %s is not a directory", targetDir)
	}
	var entries []PlainEntry
	for _, name := range plainTargetMetadataFiles {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		full := filepath.Join(targetDir, name)
		if _, err := os.Lstat(full); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("stating target metadata %s: %w", full, err)
		}
		entry, err := statPlainEntry(name, full, budget)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	sortPlainEntries(entries)
	return entries, nil
}

func absCleanPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func canonicalPathSet(paths []string) (map[string]bool, error) {
	set := make(map[string]bool, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		abs, err := absCleanPath(p)
		if err != nil {
			return nil, err
		}
		set[abs] = true
	}
	return set, nil
}

func walkPlainTree(ctx context.Context, root string, excludes []string, excludeDirNames map[string]bool, budget *plainWalkBudget) ([]PlainEntry, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return nil, fmt.Errorf("stating %s: %w", root, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", root)
	}
	var entries []PlainEntry
	var walk func(dir, relPrefix string) error
	walk = func(dir, relPrefix string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		des, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("reading directory %s: %w", dir, err)
		}
		if excludeDirNames != nil && relPrefix != "" {
			for _, de := range des {
				if name := de.Name(); name == "CACHEDIR.TAG" || name == ".nobackup" {
					return nil
				}
			}
		}
		for _, de := range des {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			full := filepath.Join(dir, de.Name())
			if (de.IsDir() && excludeDirNames[de.Name()]) || isPlainExcluded(full, excludes) {
				continue
			}
			rel := de.Name()
			if relPrefix != "" {
				rel = relPrefix + "/" + de.Name()
			}
			entry, err := statPlainEntry(rel, full, budget)
			if err != nil {
				return err
			}
			entries = append(entries, entry)
			if entry.Kind == "dir" {
				if err := walk(full, rel); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root, ""); err != nil {
		return nil, err
	}
	sortPlainEntries(entries)
	return entries, nil
}

func isPlainExcluded(full string, excludes []string) bool {
	for _, ex := range excludes {
		if full == ex || strings.HasPrefix(full, ex+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func statPlainEntry(relPath, fullPath string, budget *plainWalkBudget) (PlainEntry, error) {
	if err := budget.addEntry(); err != nil {
		return PlainEntry{}, err
	}
	info, err := os.Lstat(fullPath)
	if err != nil {
		return PlainEntry{}, fmt.Errorf("lstat %s: %w", fullPath, err)
	}
	rel := filepath.ToSlash(relPath)
	mode := info.Mode()
	switch {
	case mode&os.ModeSymlink != 0:
		target, err := os.Readlink(fullPath)
		if err != nil {
			return PlainEntry{}, fmt.Errorf("readlink %s: %w", fullPath, err)
		}
		return PlainEntry{
			Path:       rel,
			Kind:       "symlink",
			LinkTarget: target,
		}, nil
	case info.IsDir():
		return PlainEntry{
			Path: rel,
			Kind: "dir",
			Mode: uint32(mode.Perm()),
		}, nil
	case mode.IsRegular():
		sum, n, err := hashPlainFile(fullPath, budget)
		if err != nil {
			return PlainEntry{}, err
		}
		return PlainEntry{
			Path:   rel,
			Kind:   "regular",
			Mode:   uint32(mode.Perm()),
			Size:   n,
			SHA256: sum,
		}, nil
	default:
		return PlainEntry{
			Path: rel,
			Kind: "special",
			Mode: uint32(mode),
		}, nil
	}
}

func hashPlainFile(path string, budget *plainWalkBudget) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("opening %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	var total int64
	buf := make([]byte, 32*1024)
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			total += int64(n)
			if err := budget.addBytes(int64(n)); err != nil {
				return "", 0, err
			}
			_, _ = h.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", 0, fmt.Errorf("reading %s: %w", path, readErr)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

func sortPlainEntries(entries []PlainEntry) {
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})
}

// ComparePlain compares two PlainBoundary snapshots and returns every difference
// as a Violation. It fails closed if either snapshot is nil or missing Trees.
func ComparePlain(before, after *PlainBoundary) ([]Violation, error) {
	if before == nil || after == nil || before.Trees == nil || after.Trees == nil {
		return nil, fmt.Errorf("plain boundary comparison requires two complete snapshots")
	}
	keysMap := map[string]bool{}
	for k := range before.Trees {
		keysMap[k] = true
	}
	for k := range after.Trees {
		keysMap[k] = true
	}
	keys := make([]string, 0, len(keysMap))
	for k := range keysMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var violations []Violation
	for _, k := range keys {
		bt, bok := before.Trees[k]
		at, aok := after.Trees[k]
		where := bt.Root
		if where == "" {
			where = at.Root
		}
		if !bok {
			violations = append(violations, Violation{
				Kind:   "path",
				Where:  where,
				Detail: fmt.Sprintf("watched tree %s appeared", k),
			})
			continue
		}
		if !aok {
			violations = append(violations, Violation{
				Kind:   "path",
				Where:  where,
				Detail: fmt.Sprintf("watched tree %s disappeared", k),
			})
			continue
		}
		violations = append(violations, comparePlainTree(where, bt.Entries, at.Entries)...)
	}
	return violations, nil
}

func comparePlainTree(where string, before, after []PlainEntry) []Violation {
	var violations []Violation
	i, j := 0, 0
	for i < len(before) && j < len(after) {
		b, a := before[i], after[j]
		switch {
		case b.Path < a.Path:
			violations = append(violations, Violation{
				Kind:   "path",
				Where:  where,
				Detail: fmt.Sprintf("deleted %s (%s)", b.Path, b.Kind),
			})
			i++
		case a.Path < b.Path:
			violations = append(violations, Violation{
				Kind:   "path",
				Where:  where,
				Detail: fmt.Sprintf("created %s (%s)", a.Path, a.Kind),
			})
			j++
		default:
			if diff := plainEntryDiff(b, a); diff != "" {
				violations = append(violations, Violation{
					Kind:   "path",
					Where:  where,
					Detail: fmt.Sprintf("modified %s (%s)", a.Path, diff),
				})
			}
			i++
			j++
		}
	}
	for ; i < len(before); i++ {
		b := before[i]
		violations = append(violations, Violation{
			Kind:   "path",
			Where:  where,
			Detail: fmt.Sprintf("deleted %s (%s)", b.Path, b.Kind),
		})
	}
	for ; j < len(after); j++ {
		a := after[j]
		violations = append(violations, Violation{
			Kind:   "path",
			Where:  where,
			Detail: fmt.Sprintf("created %s (%s)", a.Path, a.Kind),
		})
	}
	return violations
}

func plainEntryDiff(b, a PlainEntry) string {
	if b.Kind != a.Kind {
		return fmt.Sprintf("kind %s -> %s", b.Kind, a.Kind)
	}
	switch b.Kind {
	case "regular":
		if b.SHA256 != a.SHA256 {
			return fmt.Sprintf("sha256 %s -> %s", shortHex(b.SHA256), shortHex(a.SHA256))
		}
		if b.Mode != a.Mode {
			return fmt.Sprintf("mode %04o -> %04o", b.Mode, a.Mode)
		}
	case "dir":
		if b.Mode != a.Mode {
			return fmt.Sprintf("mode %04o -> %04o", b.Mode, a.Mode)
		}
	case "symlink":
		if b.LinkTarget != a.LinkTarget {
			return fmt.Sprintf("symlink %q -> %q", b.LinkTarget, a.LinkTarget)
		}
	case "special":
		if b.Mode != a.Mode {
			return fmt.Sprintf("mode %04o -> %04o", b.Mode, a.Mode)
		}
	}
	return ""
}

func shortHex(s string) string {
	if len(s) <= 12 {
		return s
	}
	return s[:12]
}

// SnapshotPlainDir snapshots a single target working directory.
func SnapshotPlainDir(ctx context.Context, dir string) (*PlainBoundary, error) {
	return TakePlainBoundary(ctx, PlainBoundarySpec{Dir: dir})
}

// SnapshotPlainDirWithBackup snapshots dir and copies its contents into backupDir
// so a read_only violation can restore dir to its exact pre-run state.
func SnapshotPlainDirWithBackup(ctx context.Context, dir, backupDir string) (*PlainBoundary, error) {
	snap, err := SnapshotPlainDir(ctx, dir)
	if err != nil {
		return nil, err
	}
	if backupDir != "" {
		if err := copyPlainTree(dir, backupDir, snap.Trees["target"].Entries); err != nil {
			return nil, err
		}
	}
	return snap, nil
}

func copyPlainTree(srcRoot, dstRoot string, entries []PlainEntry) error {
	if err := os.RemoveAll(dstRoot); err != nil {
		return err
	}
	if err := os.MkdirAll(dstRoot, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		src := filepath.Join(srcRoot, filepath.FromSlash(e.Path))
		dst := filepath.Join(dstRoot, filepath.FromSlash(e.Path))
		switch e.Kind {
		case "dir":
			if err := os.MkdirAll(dst, fs.FileMode(e.Mode)|0o700); err != nil {
				return err
			}
		case "symlink":
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(e.LinkTarget, dst); err != nil {
				return err
			}
		case "regular":
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := copyFileContents(src, dst, fs.FileMode(e.Mode)); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyFileContents(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode|0o200)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}

// RestorePlainDir restores targetDir to match before using backupDir for regular files.
func RestorePlainDir(before *PlainBoundary, backupDir, targetDir string) error {
	if before == nil || before.Trees == nil {
		return fmt.Errorf("restore plain dir requires a pre-run snapshot")
	}
	tree, ok := before.Trees["target"]
	if !ok {
		return fmt.Errorf("restore plain dir: snapshot has no target tree")
	}
	// Remove everything currently in targetDir, then recreate from backupDir / snapshot.
	des, err := os.ReadDir(targetDir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, de := range des {
		if err := os.RemoveAll(filepath.Join(targetDir, de.Name())); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return err
	}
	for _, e := range tree.Entries {
		dst := filepath.Join(targetDir, filepath.FromSlash(e.Path))
		switch e.Kind {
		case "dir":
			if err := os.MkdirAll(dst, fs.FileMode(e.Mode)|0o700); err != nil {
				return err
			}
		case "symlink":
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(e.LinkTarget, dst); err != nil {
				return err
			}
		case "regular":
			if backupDir == "" {
				return fmt.Errorf("cannot restore regular file %s without backup directory", e.Path)
			}
			src := filepath.Join(backupDir, filepath.FromSlash(e.Path))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := copyFileContents(src, dst, fs.FileMode(e.Mode)); err != nil {
				return err
			}
		}
	}
	// Apply directory modes deepest-first after files are written.
	for i := len(tree.Entries) - 1; i >= 0; i-- {
		e := tree.Entries[i]
		if e.Kind == "dir" {
			_ = os.Chmod(filepath.Join(targetDir, filepath.FromSlash(e.Path)), fs.FileMode(e.Mode))
		}
	}
	return nil
}

// CheckPlainWriteScope validates changed paths in a non-landing "write" node against
// explicit write_scope prefixes, common deny-list entries, and symlinks escaping targetDir.
func CheckPlainWriteScope(before, after *PlainBoundary, targetDir string, writeScope []string, root string) (string, error) {
	if before == nil || after == nil {
		return "", fmt.Errorf("plain write_scope check requires before and after snapshots")
	}
	beforeTree := before.Trees["target"]
	afterTree := after.Trees["target"]

	// 1. Refuse any symlink in afterTree that escapes targetDir.
	if errDetail, err := checkPlainSymlinkEscapes(targetDir, afterTree.Entries); err != nil || errDetail != "" {
		return errDetail, err
	}

	changed := changedPlainPaths(beforeTree.Entries, afterTree.Entries)
	if len(changed) == 0 {
		return "", nil
	}

	// 2. Check common deny-list entries under root/config/tillr/deny-list.json.
	if root != "" {
		if detail, err := checkPlainDenyList(root, changed); err != nil || detail != "" {
			return detail, err
		}
	}

	// 3. Check explicit write_scope prefixes if declared.
	if len(writeScope) > 0 {
		for _, p := range changed {
			if !insidePlainWriteScope(p, writeScope) {
				return fmt.Sprintf("%s: %s is outside write_scope (%s)",
					drainmodel.ReasonBoundaryScopeEscape, p, strings.Join(writeScope, ", ")), nil
			}
		}
	}
	return "", nil
}

func checkPlainSymlinkEscapes(targetDir string, entries []PlainEntry) (string, error) {
	absTarget, err := absCleanPath(targetDir)
	if err != nil {
		return "", err
	}
	evalTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		evalTarget = absTarget
	}
	for _, e := range entries {
		if e.Kind != "symlink" {
			continue
		}
		if symlinkTargetEscapes(absTarget, evalTarget, e.Path, e.LinkTarget) {
			return fmt.Sprintf("%s: symlink %s -> %q escapes %s",
				drainmodel.ReasonBoundaryScopeEscape, e.Path, e.LinkTarget, targetDir), nil
		}
	}
	return "", nil
}

func symlinkTargetEscapes(absTarget, evalTarget, relLinkPath, linkTarget string) bool {
	if filepath.IsAbs(linkTarget) {
		clean := filepath.Clean(linkTarget)
		return !isPathWithin(absTarget, clean) && !isPathWithin(evalTarget, clean)
	}
	linkFull := filepath.Join(absTarget, filepath.FromSlash(relLinkPath))
	joined := filepath.Clean(filepath.Join(filepath.Dir(linkFull), linkTarget))
	if !isPathWithin(absTarget, joined) {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(linkFull); err == nil {
		if !isPathWithin(evalTarget, resolved) && !isPathWithin(absTarget, resolved) {
			return true
		}
	}
	return false
}

func isPathWithin(base, candidate string) bool {
	rel, err := filepath.Rel(base, candidate)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func changedPlainPaths(before, after []PlainEntry) []string {
	var changed []string
	i, j := 0, 0
	for i < len(before) && j < len(after) {
		b, a := before[i], after[j]
		switch {
		case b.Path < a.Path:
			changed = append(changed, b.Path)
			i++
		case a.Path < b.Path:
			changed = append(changed, a.Path)
			j++
		default:
			if plainEntryDiff(b, a) != "" {
				changed = append(changed, a.Path)
			}
			i++
			j++
		}
	}
	for ; i < len(before); i++ {
		changed = append(changed, before[i].Path)
	}
	for ; j < len(after); j++ {
		changed = append(changed, after[j].Path)
	}
	return changed
}

func checkPlainDenyList(root string, changed []string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, DenyListPath))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("reading %s: %w", DenyListPath, err)
	}
	var cfg struct {
		Entries []denyEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", fmt.Errorf("decoding %s: %w", DenyListPath, err)
	}
	for _, p := range changed {
		for _, entry := range cfg.Entries {
			if entry.Path == "" {
				continue
			}
			prefix := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(entry.Path)), "/")
			if p == prefix || strings.HasPrefix(p, prefix+"/") {
				return fmt.Sprintf("%s: %s matches denied entry %q (%s)",
					drainmodel.ReasonBoundaryScopeEscape, p, entry.Path, entry.Reason), nil
			}
		}
	}
	return "", nil
}

func insidePlainWriteScope(path string, scope []string) bool {
	for _, raw := range scope {
		prefix := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(raw)), "/")
		if prefix == "." || prefix == "" || path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}
