package dirgc

import (
	"context"
	"encoding/binary"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr/heavy"
)

// PeriodicFingerprint observes the shallow inputs to the drain's periodic
// retention pass without measuring directory sizes. Changes deeper in a tree
// can still be found by the caller's fallback sweep.
func PeriodicFingerprint(root, laneRoot, loopDir string) (uint64, bool) {
	h := fnv.New64a()
	var buf [8]byte
	add := func(n uint64) {
		binary.LittleEndian.PutUint64(buf[:], n)
		_, _ = h.Write(buf[:])
	}
	for _, laneRoot := range CollectLaneRoots(root, laneRoot) {
		fp, ok := worktreebudget.LaneRootFingerprint(laneRoot, nil)
		if !ok {
			return 0, false
		}
		add(fp)
	}
	scan := func(dir string, match func(string) bool) bool {
		_, _ = h.Write([]byte(dir))
		entries, err := os.ReadDir(dir)
		if err != nil {
			return os.IsNotExist(err)
		}
		for _, ent := range entries {
			if !ent.IsDir() || !match(ent.Name()) {
				continue
			}
			info, err := ent.Info()
			if err != nil {
				return false
			}
			_, _ = h.Write([]byte(ent.Name()))
			add(uint64(info.ModTime().UnixNano()))
		}
		return true
	}
	if !scan(loopDir, func(name string) bool { return strings.HasPrefix(name, "run-") }) {
		return 0, false
	}
	for _, root := range DefaultRollScanRoots() {
		if !scan(root, IsStaleRollDirName) {
			return 0, false
		}
	}
	if roots := DefaultDurableWorktreeRoots(root); len(roots) != 0 {
		repoRoot, err := filepath.Abs(root)
		_, commonDir, ok := heavy.GitLayoutFast(repoRoot)
		if err != nil || !ok {
			return 0, false
		}
		for _, scanRoot := range roots {
			if err := walkOwnedDurableWorktrees(context.Background(), scanRoot, repoRoot, commonDir, func(path, gitdir string) error {
				info, err := os.Lstat(path)
				if err != nil {
					return err
				}
				_, _ = h.Write([]byte(path))
				add(uint64(info.ModTime().UnixNano()))
				// A Git worktree unlock does not update the checkout's mtime.
				if _, err := os.Lstat(filepath.Join(gitdir, "locked")); err == nil {
					add(1)
				} else if os.IsNotExist(err) {
					add(0)
				} else {
					return err
				}
				return nil
			}); err != nil {
				return 0, false
			}
		}
	}
	return h.Sum64(), true
}
