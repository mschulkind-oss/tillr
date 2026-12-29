package dirgc

import (
	"encoding/binary"
	"hash/fnv"
	"os"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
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
	for _, root := range DefaultDurableWorktreeRoots(root) {
		if !scan(root, func(string) bool { return true }) {
			return 0, false
		}
	}
	return h.Sum64(), true
}
