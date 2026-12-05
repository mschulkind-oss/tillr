package goaffected

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	// DefaultInvocationWallTimeout is the maximum wall-clock duration for a single guarded invocation.
	DefaultInvocationWallTimeout = 15 * time.Minute
	// DefaultInvocationMaxScratchBytes is the maximum scratch directory size (1 GiB) for a single guarded invocation.
	DefaultInvocationMaxScratchBytes = int64(1 << 30)
	// DefaultScratchPollInterval is how often a guarded invocation checks scratch directory size.
	DefaultScratchPollInterval = 5 * time.Second

	// guardDrainGrace is how long output is still collected after the guard exits.
	guardDrainGrace = 2 * time.Second
)

// GuardOptions configures wall-clock and scratch-size bounds for RunGuardedCommandBounded.
// Zero values leave the corresponding bound disabled.
type GuardOptions struct {
	WallTimeout         time.Duration
	MaxScratchBytes     int64
	ScratchDir          string
	ScratchPollInterval time.Duration
}

// DefaultGuardOptions returns GuardOptions with the default wall-clock timeout and
// scratch poll interval. MaxScratchBytes and ScratchDir are populated only when
// scratchDir is non-empty.
func DefaultGuardOptions(scratchDir string) GuardOptions {
	opts := GuardOptions{
		WallTimeout:         DefaultInvocationWallTimeout,
		ScratchPollInterval: DefaultScratchPollInterval,
	}
	if scratchDir != "" {
		opts.ScratchDir = scratchDir
		opts.MaxScratchBytes = DefaultInvocationMaxScratchBytes
	}
	return opts
}

func dirSizeBytes(root string) int64 {
	if root == "" {
		return 0
	}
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
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}
