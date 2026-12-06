package worktreebudget

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DirBytes records the measured disk usage of one worktree or scratch subdirectory.
type DirBytes struct {
	Path   string `json:"path"`
	ItemID string `json:"item_id,omitempty"`
	RunID  string `json:"run_id,omitempty"`
	Bytes  int64  `json:"bytes"`
	InUse  bool   `json:"in_use"`
}

// ItemUsage holds measured worktree and scratch usage for one directory under LaneRoot.
type ItemUsage struct {
	LaneID        string
	HasWorktree   bool
	InUse         bool
	WorktreeBytes int64
	ScratchBytes  int64
	TotalBytes    int64
	ScratchDirs   []DirBytes
	ModTime       time.Time
}

// Snapshot summarizes worktree count, worktree+scratch bytes, and run log bytes.
type Snapshot struct {
	OnDisk           int                  `json:"on_disk"`
	InUse            int                  `json:"in_use"`
	Idle             int                  `json:"idle"`
	CountLimit       int                  `json:"count_limit"`
	WorktreeBytes    int64                `json:"worktree_bytes"`
	ScratchBytes     int64                `json:"scratch_bytes"`
	TotalBytes       int64                `json:"total_bytes"`
	DiskBudgetBytes  int64                `json:"disk_budget_bytes"`
	RunLogBytes      int64                `json:"run_log_bytes"`
	Items            map[string]ItemUsage `json:"-"`
	LargestWorktrees []DirBytes           `json:"largest_worktrees,omitempty"`
	LargestScratch   []DirBytes           `json:"largest_scratch,omitempty"`
}

// DiskBoundHolding returns true when the disk budget is reached and no idle
// worktree is available to collect, matching the disk-bound condition in
// planner.worktreeBoundReached.
func (s Snapshot) DiskBoundHolding() bool {
	if s.Idle > 0 {
		return false
	}
	return s.DiskBudgetBytes > 0 && s.TotalBytes >= s.DiskBudgetBytes
}

// MeasureLaneRoot walks <laneRoot>/* and measures worktree, scratch+durable,
// top-level item-*/*.log, and dot-directory bytes.
// Missing directories or files that vanish mid-walk do not fail the measurement.
func MeasureLaneRoot(laneRoot string, inUse map[string]bool) (Snapshot, error) {
	snap := Snapshot{
		Items: map[string]ItemUsage{},
	}
	if laneRoot == "" {
		return snap, nil
	}
	entries, err := os.ReadDir(laneRoot)
	if os.IsNotExist(err) {
		return snap, nil
	}
	if err != nil {
		return snap, err
	}

	var allWorktrees []DirBytes
	var allScratch []DirBytes
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), ".") {
			snap.TotalBytes += dirBytes(filepath.Join(laneRoot, entry.Name()))
			continue
		}
		laneID := entry.Name()
		laneDir := filepath.Join(laneRoot, laneID)
		info, err := entry.Info()
		var modTime time.Time
		if err == nil {
			modTime = info.ModTime()
		}
		usage := ItemUsage{
			LaneID:  laneID,
			InUse:   inUse[laneID],
			ModTime: modTime,
		}
		wtPath := filepath.Join(laneDir, "worktree")
		if st, err := os.Stat(wtPath); err == nil && st.IsDir() {
			usage.HasWorktree = true
			usage.WorktreeBytes = dirBytes(wtPath)
			allWorktrees = append(allWorktrees, DirBytes{
				Path:   wtPath,
				ItemID: laneID,
				Bytes:  usage.WorktreeBytes,
				InUse:  usage.InUse,
			})
			if st.ModTime().After(usage.ModTime) {
				usage.ModTime = st.ModTime()
			}
		}
		for _, sub := range []string{"scratch", "durable"} {
			subPath := filepath.Join(laneDir, sub)
			subEntries, err := os.ReadDir(subPath)
			if err != nil {
				continue
			}
			for _, se := range subEntries {
				p := filepath.Join(subPath, se.Name())
				var b int64
				if se.IsDir() {
					b = dirBytes(p)
					db := DirBytes{Path: p, ItemID: laneID, RunID: se.Name(), Bytes: b, InUse: usage.InUse}
					usage.ScratchDirs = append(usage.ScratchDirs, db)
					allScratch = append(allScratch, db)
				} else if fi, err := se.Info(); err == nil {
					b = fi.Size()
				}
				usage.ScratchBytes += b
			}
		}
		var logBytes int64
		if strings.HasPrefix(laneID, "item-") {
			if laneEntries, err := os.ReadDir(laneDir); err == nil {
				for _, le := range laneEntries {
					if le.IsDir() || !strings.HasSuffix(le.Name(), ".log") {
						continue
					}
					if fi, err := le.Info(); err == nil {
						logBytes += fi.Size()
					}
				}
			}
		}
		usage.TotalBytes = usage.WorktreeBytes + usage.ScratchBytes + logBytes
		snap.WorktreeBytes += usage.WorktreeBytes
		snap.ScratchBytes += usage.ScratchBytes
		snap.TotalBytes += usage.TotalBytes
		if usage.HasWorktree {
			snap.OnDisk++
			if usage.InUse {
				snap.InUse++
			} else {
				snap.Idle++
			}
		}
		// Walk active per-node checkouts and scratch under <laneDir>/nodes/*.
		nodesDir := filepath.Join(laneDir, "nodes")
		if nodeEntries, err := os.ReadDir(nodesDir); err == nil {
			for _, ne := range nodeEntries {
				if !ne.IsDir() || strings.HasPrefix(ne.Name(), ".") {
					continue
				}
				nodeDir := filepath.Join(nodesDir, ne.Name())
				nodeWT := filepath.Join(nodeDir, "worktree")
				if st, err := os.Stat(nodeWT); err == nil && st.IsDir() {
					usage.HasWorktree = true
					b := dirBytes(nodeWT)
					usage.WorktreeBytes += b
					usage.TotalBytes += b
					snap.WorktreeBytes += b
					snap.TotalBytes += b
					allWorktrees = append(allWorktrees, DirBytes{
						Path:   nodeWT,
						ItemID: laneID,
						Bytes:  b,
						InUse:  usage.InUse,
					})
					if st.ModTime().After(usage.ModTime) {
						usage.ModTime = st.ModTime()
					}
					snap.OnDisk++
					if usage.InUse {
						snap.InUse++
					} else {
						snap.Idle++
					}
				}
				for _, sub := range []string{"scratch", "durable"} {
					subPath := filepath.Join(nodeDir, sub)
					subEntries, err := os.ReadDir(subPath)
					if err != nil {
						continue
					}
					for _, se := range subEntries {
						p := filepath.Join(subPath, se.Name())
						var b int64
						if se.IsDir() {
							b = dirBytes(p)
							db := DirBytes{Path: p, ItemID: laneID, RunID: se.Name(), Bytes: b, InUse: usage.InUse}
							usage.ScratchDirs = append(usage.ScratchDirs, db)
							allScratch = append(allScratch, db)
						} else if fi, err := se.Info(); err == nil {
							b = fi.Size()
						}
						usage.ScratchBytes += b
						usage.TotalBytes += b
						snap.ScratchBytes += b
						snap.TotalBytes += b
					}
				}
			}
		}
		snap.Items[laneID] = usage
	}

	sort.Slice(allWorktrees, func(i, j int) bool {
		if allWorktrees[i].Bytes != allWorktrees[j].Bytes {
			return allWorktrees[i].Bytes > allWorktrees[j].Bytes
		}
		return allWorktrees[i].Path < allWorktrees[j].Path
	})
	if len(allWorktrees) > 5 {
		allWorktrees = allWorktrees[:5]
	}
	snap.LargestWorktrees = allWorktrees

	sort.Slice(allScratch, func(i, j int) bool {
		if allScratch[i].Bytes != allScratch[j].Bytes {
			return allScratch[i].Bytes > allScratch[j].Bytes
		}
		return allScratch[i].Path < allScratch[j].Path
	})
	if len(allScratch) > 5 {
		allScratch = allScratch[:5]
	}
	snap.LargestScratch = allScratch
	return snap, nil
}

// MeasureRunLogs sums bytes under <root>/.tillr/loop.
func MeasureRunLogs(root string) int64 {
	if root == "" {
		return 0
	}
	return dirBytes(filepath.Join(root, ".tillr", "loop"))
}

// FormatDirList formats worktree or scratch directory entries with their size
// and whether each is in use or idle.
func FormatDirList(dirs []DirBytes) string {
	if len(dirs) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(dirs))
	for _, d := range dirs {
		state := "idle"
		if d.InUse {
			state = "in use"
		}
		parts = append(parts, fmt.Sprintf("%s (%s, %s)", d.Path, FormatBytes(d.Bytes), state))
	}
	return strings.Join(parts, ", ")
}

// FormatBytes formats a byte count in human-readable binary units.
func FormatBytes(n int64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
		tib = 1024 * gib
	)
	switch {
	case n >= tib:
		return fmt.Sprintf("%.1f TiB", float64(n)/float64(tib))
	case n >= gib:
		return fmt.Sprintf("%.1f GiB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	case n >= kib:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kib))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func dirBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}
