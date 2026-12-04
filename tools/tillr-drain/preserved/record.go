package preserved

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	Kind       = "drain.work-preserved"
	PrunedKind = "drain.work-pruned"
	Prefix     = "refs/tillr/preserved/"
	// EndedKind is the event kind recording work saved from an ended item's lane.
	EndedKind = "drain.ended-work-saved"
	// EndedPrefix is the ref namespace for that work.
	EndedPrefix = "refs/tillr/ended/"
	// MaxEventFiles caps the files lists written to SQLite events. The full lists
	// stay in the commit message of the ref.
	MaxEventFiles = 64
	// MaxTopDirs caps top_untracked_dirs.
	MaxTopDirs = 5
)

// UntrackedInventory describes the non-ignored untracked paths found before staging.
type UntrackedInventory struct {
	Files   int64
	Bytes   int64
	TopDirs []string
	// Skipped are paths that are neither regular files, symlinks nor directories
	// (sockets, FIFOs, device nodes); they are left out of staging.
	Skipped []string
	// MaxFileBytes is the largest single regular file found.
	MaxFileBytes int64
	// Paths are the regular files, symlinks and directories to stage, in listing order.
	Paths []string
}

// UntrackedBounds are the limits a save's untracked files must stay within before any of
// them is hashed into .git/objects/. A zero field takes its default.
type UntrackedBounds struct {
	MaxFiles, MaxFileBytes, MaxTotalBytes int64
}

// WithDefaults fills each zero bound with its default: 256 files, 2 MiB for one file and
// 16 MiB in all.
func (b UntrackedBounds) WithDefaults() UntrackedBounds {
	if b.MaxFiles <= 0 {
		b.MaxFiles = 256
	}
	if b.MaxFileBytes <= 0 {
		b.MaxFileBytes = 2 << 20
	}
	if b.MaxTotalBytes <= 0 {
		b.MaxTotalBytes = 16 << 20
	}
	return b
}

// Exceeded answers which bound the inventory passes, or "" when it is within all three.
func (inv UntrackedInventory) Exceeded(b UntrackedBounds) string {
	b = b.WithDefaults()
	var over []string
	if inv.Files > b.MaxFiles {
		over = append(over, fmt.Sprintf("%d files exceeds %d", inv.Files, b.MaxFiles))
	}
	if inv.MaxFileBytes > b.MaxFileBytes {
		over = append(over, fmt.Sprintf("a %d-byte file exceeds %d bytes", inv.MaxFileBytes, b.MaxFileBytes))
	}
	if inv.Bytes > b.MaxTotalBytes {
		over = append(over, fmt.Sprintf("%d bytes exceeds %d bytes in all", inv.Bytes, b.MaxTotalBytes))
	}
	return strings.Join(over, "; ")
}

// InventoryUntracked lstats each path (relative to dir) from git ls-files --others
// --exclude-standard -z. Top directories are the first path component, most files first.
func InventoryUntracked(dir string, paths []string) UntrackedInventory {
	var inv UntrackedInventory
	counts := map[string]int{}
	for _, path := range paths {
		info, err := os.Lstat(filepath.Join(dir, path))
		if err != nil {
			continue
		}
		mode := info.Mode()
		if !mode.IsRegular() && mode&os.ModeSymlink == 0 && !mode.IsDir() {
			inv.Skipped = append(inv.Skipped, path)
			continue
		}
		inv.Files++
		inv.Paths = append(inv.Paths, path)
		if mode.IsRegular() {
			inv.Bytes += info.Size()
			inv.MaxFileBytes = max(inv.MaxFileBytes, info.Size())
		}
		top := "."
		if first, _, ok := strings.Cut(strings.TrimSuffix(path, "/"), "/"); ok {
			top = first
		}
		counts[top]++
	}
	for d := range counts {
		inv.TopDirs = append(inv.TopDirs, d)
	}
	sort.Slice(inv.TopDirs, func(i, j int) bool {
		a, b := inv.TopDirs[i], inv.TopDirs[j]
		if counts[a] != counts[b] {
			return counts[a] > counts[b]
		}
		return a < b
	})
	if len(inv.TopDirs) > MaxTopDirs {
		inv.TopDirs = inv.TopDirs[:MaxTopDirs]
	}
	return inv
}

// CapFiles returns at most MaxEventFiles entries and how many were left out.
func CapFiles(files []PreservedFile) ([]PreservedFile, int) {
	if len(files) <= MaxEventFiles {
		return files, 0
	}
	return files[:MaxEventFiles], len(files) - MaxEventFiles
}

// EndedWorkSaved is drain.ended-work-saved's payload. The commit message of
// refs/tillr/ended/<run> holds the full record; the event caps Files and IndexFiles.
type EndedWorkSaved struct {
	RunID      string          `json:"run_id"`
	ItemID     string          `json:"item_id"`
	ItemState  string          `json:"item_state"`
	LaneID     string          `json:"lane_id"`
	Ref        string          `json:"ref"`
	IndexRef   string          `json:"index_ref,omitempty"`
	Repository string          `json:"repository"`
	Reason     string          `json:"reason"`
	KeptFiles  int64           `json:"kept_files"`
	KeptBytes  int64           `json:"kept_bytes"`
	Files      []PreservedFile `json:"files"`
	IndexFiles []PreservedFile `json:"index_files,omitempty"`
	Unmerged   []string        `json:"unmerged,omitempty"`
	Summary    string          `json:"summary"`

	FilesTotal       int      `json:"files_total,omitempty"`
	FilesOmitted     int      `json:"files_omitted,omitempty"`
	IndexFilesOmit   int      `json:"index_files_omitted,omitempty"`
	UntrackedFiles   int64    `json:"untracked_files,omitempty"`
	UntrackedBytes   int64    `json:"untracked_bytes,omitempty"`
	TopUntrackedDirs []string `json:"top_untracked_dirs,omitempty"`
	SkippedSpecial   []string `json:"skipped_special,omitempty"`
}

// ForEvent returns the payload with its file lists capped.
func (p EndedWorkSaved) ForEvent() EndedWorkSaved {
	p.FilesTotal = len(p.Files)
	p.Files, p.FilesOmitted = CapFiles(p.Files)
	p.IndexFiles, p.IndexFilesOmit = CapFiles(p.IndexFiles)
	return p
}

// ForEvent returns the record with its file lists capped.
func (p PreservedWork) ForEvent() PreservedWork {
	p.FilesTotal = len(p.Files)
	p.Files, p.FilesOmitted = CapFiles(p.Files)
	p.IndexFiles, p.IndexFilesOmit = CapFiles(p.IndexFiles)
	return p
}

// ReadEndedWork projects drain.ended-work-saved events in append order.
func ReadEndedWork(r *store.Reader) ([]EndedWorkSaved, error) {
	events, err := r.EventsOfKind(0, EndedKind)
	if err != nil {
		return nil, err
	}
	out := []EndedWorkSaved{}
	for _, e := range events {
		if e.Kind != EndedKind {
			continue
		}
		var p EndedWorkSaved
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func init() {
	for _, kind := range []string{Kind, PrunedKind} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

// PreservedFile describes the difference from the lane's HEAD. A dash means
// Git counted a binary change rather than text lines. OutsideFence is evidence,
// not permission to land the file.
type PreservedFile struct {
	Path         string `json:"path"`
	Added        string `json:"added"`
	Deleted      string `json:"deleted"`
	OutsideFence bool   `json:"outside_fence"`
}

// PreservedWork is a settlement record for earlier uncommitted work. Its ref is
// recovery evidence only: it is never a candidate, gated tree or landing input.
type PreservedWork struct {
	ItemID     string          `json:"item_id"`
	RunID      string          `json:"run_id"`
	LaneID     string          `json:"lane_id"`
	Ref        string          `json:"ref"`
	Repository string          `json:"repository"`
	Reason     string          `json:"reason"`
	Summary    string          `json:"summary"`
	Files      []PreservedFile `json:"files"`
	IndexRef   string          `json:"index_ref,omitempty"`
	IndexFiles []PreservedFile `json:"index_files,omitempty"`
	// Unmerged names the paths the lane's index held unmerged; the snapshot took them
	// from the working copy.
	Unmerged []string `json:"unmerged,omitempty"`
	Pruned   bool     `json:"pruned,omitempty"`

	FilesTotal       int      `json:"files_total,omitempty"`
	FilesOmitted     int      `json:"files_omitted,omitempty"`
	IndexFilesOmit   int      `json:"index_files_omitted,omitempty"`
	UntrackedFiles   int64    `json:"untracked_files,omitempty"`
	UntrackedBytes   int64    `json:"untracked_bytes,omitempty"`
	TopUntrackedDirs []string `json:"top_untracked_dirs,omitempty"`
	SkippedSpecial   []string `json:"skipped_special,omitempty"`
}

// ReadPreservedWork projects settlement and retention events in append order.
// Pruned records remain visible to history readers, but not to a later brief.
func ReadPreservedWork(r *store.Reader) ([]PreservedWork, error) {
	events, err := r.EventsOfKind(0, Kind, PrunedKind)
	if err != nil {
		return nil, err
	}
	out := []PreservedWork{}
	for _, e := range events {
		switch e.Kind {
		case Kind:
			var p PreservedWork
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, err
			}
			out = append(out, p)
		case PrunedKind:
			var p PreservedWork
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, err
			}
			for i := range out {
				if out[i].Ref == p.Ref && out[i].Repository == p.Repository {
					out[i].Pruned = true
				}
			}
		}
	}
	return out, nil
}
