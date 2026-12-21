package drain

import (
	"fmt"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-run/extract"
	"github.com/mschulkind-oss/tillr-run/run"
)

// partialUsageForRun finds the per-run backend log left in a lane. Workflow
// writes place it under nodes/<node>; the other layouts are retained for
// ordinary and read-only runs. Reclamation runs after the process is gone, so
// the file is an evidence snapshot rather than a live stream.
func (l *Loop) partialUsageForRun(laneID, runID string) (*run.Usage, error) {
	laneDir := l.laneDirPath(laneID)
	patterns := []string{
		filepath.Join(laneDir, runID+".log"),
		filepath.Join(laneDir, "nodes", runID, runID+".log"),
		filepath.Join(laneDir, "nodes", "*", runID+".log"),
	}
	seen := map[string]bool{}
	var best *run.Usage
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, fmt.Errorf("finding reclaimed run log %s: %w", pattern, err)
		}
		for _, path := range matches {
			if seen[path] {
				continue
			}
			seen[path] = true
			found, err := extract.ReadPartialUsage(path)
			if err != nil {
				return nil, fmt.Errorf("reading reclaimed run log %s: %w", path, err)
			}
			if found == nil {
				continue
			}
			usage := &run.Usage{
				Tokens: found.Tokens, CostUSD: found.Cost, Details: found.UsageDetails,
				PartialTokens: found.Tokens != nil, PartialCost: found.Cost != nil,
			}
			if best == nil || partialUsageScore(usage) > partialUsageScore(best) {
				best = usage
			}
		}
	}
	return best, nil
}

func partialUsageScore(usage *run.Usage) int64 {
	if usage == nil {
		return 0
	}
	if usage.Tokens != nil {
		return *usage.Tokens
	}
	if usage.CostUSD != nil {
		return int64(*usage.CostUSD * 1_000_000_000_000)
	}
	return 0
}
