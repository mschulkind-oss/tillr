package procguard

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// TmpUsageKind records /tmp occupancy and top writers once per minute.
const TmpUsageKind = "drain.tmp-usage"

const (
	tmpUsageInterval = time.Minute
	tmpfsMagic       = 0x01021994
	btrfsMagic       = 0x9123683e
	ext4Magic        = 0xef53
	xfsMagic         = 0x58465342
	overlayfsMagic   = 0x794c7630
	defaultTmpPath   = "/tmp"
	topWritersLimit  = 10
)

func init() {
	if err := event.Register(TmpUsageKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// TmpWriterEntry summarizes one top-level entry under TmpPath.
type TmpWriterEntry struct {
	Name       string `json:"name"`
	Files      int    `json:"files"`
	Entries    int    `json:"entries"`
	Bytes      int64  `json:"bytes"`
	AllocBytes int64  `json:"alloc_bytes"`
}

// TmpUsageFact is the payload of a TmpUsageKind event.
type TmpUsageFact struct {
	SessionID      string           `json:"session_id"`
	WindowMS       int64            `json:"window_ms"`
	TmpPath        string           `json:"tmp_path"`
	FSType         string           `json:"fstype"`
	TmpUsedBytes   int64            `json:"tmp_used_bytes"`
	TreeBytes      int64            `json:"tree_bytes"`
	TreeAllocBytes int64            `json:"tree_alloc_bytes"`
	FSUsedBytes    int64            `json:"fs_used_bytes"`
	FSTotalBytes   int64            `json:"fs_total_bytes"`
	FileCount      int              `json:"file_count"`
	EntryCount     int              `json:"entry_count"`
	TopWriter      string           `json:"top_writer"`
	TopWriterBytes int64            `json:"top_writer_bytes"`
	TopWriters     []TmpWriterEntry `json:"top_writers"`
}

// TmpStatfs holds filesystem-level accounting for TmpPath.
type TmpStatfs struct {
	FSType       string
	FSUsedBytes  int64
	FSTotalBytes int64
}

type tmpInodeKey struct {
	dev uint64
	ino uint64
}

func resolveTmpPath(tmpPath string) string {
	if tmpPath != "" {
		return filepath.Clean(tmpPath)
	}
	return defaultTmpPath
}

func fsTypeName(fsType int64) string {
	switch fsType {
	case tmpfsMagic:
		return "tmpfs"
	case btrfsMagic:
		return "btrfs"
	case ext4Magic:
		return "ext4"
	case xfsMagic:
		return "xfs"
	case overlayfsMagic:
		return "overlayfs"
	default:
		return fmt.Sprintf("0x%x", uint64(fsType))
	}
}

func readTmpStatfs(tmpPath string) (TmpStatfs, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(tmpPath, &st); err != nil {
		return TmpStatfs{}, err
	}
	return tmpStatfsFromRaw(int64(st.Type), int64(st.Bsize), st.Blocks, st.Bfree), nil
}

func tmpStatfsFromRaw(fsType, bsize int64, blocks, bfree uint64) TmpStatfs {
	name := fsTypeName(fsType)
	var totalBytes int64
	if bsize > 0 && blocks > 0 {
		totalBytes = int64(blocks) * bsize
	}
	var usedBytes int64
	if name == "tmpfs" && bsize > 0 && blocks >= bfree {
		usedBytes = int64(blocks-bfree) * bsize
	}
	return TmpStatfs{
		FSType:       name,
		FSUsedBytes:  usedBytes,
		FSTotalBytes: totalBytes,
	}
}

func SampleTmpUsage(sessionID string, window time.Duration, tmpPath string, statfsFn func(string) (TmpStatfs, error)) (TmpUsageFact, bool) {
	resolved := resolveTmpPath(tmpPath)
	if statfsFn == nil {
		statfsFn = readTmpStatfs
	}
	fsInfo, err := statfsFn(resolved)
	if err != nil {
		return TmpUsageFact{}, false
	}
	if fsInfo.FSType != "tmpfs" {
		fsInfo.FSUsedBytes = 0
	}

	entries, err := os.ReadDir(resolved)
	if err != nil {
		return TmpUsageFact{}, false
	}

	fact := TmpUsageFact{
		SessionID:    sessionID,
		WindowMS:     window.Milliseconds(),
		TmpPath:      resolved,
		FSType:       fsInfo.FSType,
		FSUsedBytes:  fsInfo.FSUsedBytes,
		FSTotalBytes: fsInfo.FSTotalBytes,
	}

	seenInodes := make(map[tmpInodeKey]struct{})
	writers := make([]TmpWriterEntry, 0, len(entries))

	for _, top := range entries {
		w := TmpWriterEntry{Name: top.Name()}
		topFull := filepath.Join(resolved, top.Name())
		_ = filepath.WalkDir(topFull, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if errors.Is(walkErr, os.ErrNotExist) {
					return nil
				}
				return nil
			}
			w.Entries++
			fact.EntryCount++
			if !d.Type().IsRegular() {
				return nil
			}
			info, infoErr := d.Info()
			if infoErr != nil {
				return nil
			}
			w.Files++
			fact.FileCount++

			size := info.Size()
			alloc := size
			counted := true
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
				if st.Blocks >= 0 {
					alloc = st.Blocks * 512
				}
				if st.Nlink > 1 {
					key := tmpInodeKey{dev: uint64(st.Dev), ino: uint64(st.Ino)}
					if _, dup := seenInodes[key]; dup {
						counted = false
					} else {
						seenInodes[key] = struct{}{}
					}
				}
			}
			w.Bytes += size
			w.AllocBytes += alloc
			if counted {
				fact.TreeBytes += size
				fact.TreeAllocBytes += alloc
			}
			return nil
		})
		writers = append(writers, w)
	}

	slices.SortFunc(writers, func(a, b TmpWriterEntry) int {
		if c := cmp.Compare(b.AllocBytes, a.AllocBytes); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Bytes, a.Bytes); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	if len(writers) > 0 {
		fact.TopWriter = writers[0].Name
		fact.TopWriterBytes = writers[0].AllocBytes
	}
	if len(writers) > topWritersLimit {
		writers = writers[:topWritersLimit]
	}
	fact.TopWriters = writers
	fact.TmpUsedBytes = max(fact.TreeAllocBytes, fact.FSUsedBytes)
	return fact, true
}

func recordTmpUsageIfDue(ctx context.Context, p CPUTrackerParams, snap *ProcessCPUSnapshot, at time.Time) {
	if snap == nil {
		return
	}
	if p.TmpPath == "" && len(os.Args) > 0 && strings.HasSuffix(os.Args[0], ".test") {
		return
	}
	if !snap.hasTmpUsageBaseline {
		snap.lastTmpUsageAt = at
		snap.hasTmpUsageBaseline = true
		return
	}
	elapsed := at.Sub(snap.lastTmpUsageAt)
	if elapsed < tmpUsageInterval || p.StorePath == "" {
		return
	}

	var id string
	var initialized bool
	if p.SessionInfo != nil {
		id, initialized = p.SessionInfo()
	}
	if id == "" {
		id = "loop"
	}

	fact, ok := SampleTmpUsage(id, elapsed, p.TmpPath, p.TmpStatfs)
	if !ok {
		return
	}
	body, err := json.Marshal(fact)
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: tmp usage was not recorded: %v\n", err)
		}
		return
	}

	s, err := store.Open(ctx, p.StorePath, !initialized, p.SessionOptions...)
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: tmp usage was not recorded: %v\n", err)
		}
		return
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		tx.SuppressNotify()
		_, err := tx.Append(event.Event{
			Kind:       TmpUsageKind,
			ObjectType: "session",
			ObjectID:   &id,
			Payload:    body,
			At:         at,
		})
		return err
	})
	if closeErr := s.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: tmp usage was not recorded: %v\n", err)
		}
		return
	}
	snap.lastTmpUsageAt = at
	snap.hasTmpUsageBaseline = true
}
