package contextdag

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"strings"
)

// SeatBundle plans the context nodes for input under seat, resolves each through the cache and
// delta resolver, and packs the result under the seat's byte cap. baseSHA builds deterministic
// leaves on a cache miss; headSHA is the commit cached snapshots are resolved against, and a
// stale snapshot is served as its cached body plus a delta block since its base.
// Uncached llm-digest nodes are skipped, never built synchronously. The bundle never fails the seat.
func SeatBundle(ctx context.Context, seat string, input RouteInput, baseSHA, headSHA string) Bundle {
	input.Seat = seat
	var warnings []string

	if strings.TrimSpace(headSHA) == "" {
		out, err := exec.CommandContext(ctx, "git", "-C", input.RepoRoot, "rev-parse", "HEAD").Output()
		if err == nil {
			headSHA = strings.TrimSpace(string(out))
		} else {
			warnings = append(warnings, fmt.Sprintf("could not resolve HEAD for context cache: %v", err))
		}
	}

	cacheRoot := strings.TrimSpace(input.CacheRoot)
	if cacheRoot == "" {
		cacheRoot = input.RepoRoot
	}

	cfg, err := LoadConfig(input.RepoRoot)
	if err != nil {
		cfg = DefaultConfig()
		warnings = append(warnings, fmt.Sprintf("context config unreadable, using built-in defaults: %v", err))
	}

	resolver := NewResolver(NewStoreAt(input.RepoRoot, filepath.Join(cacheRoot, DefaultCacheDir)), DefaultDeltaThresholds())
	leafBaseSHA := strings.TrimSpace(headSHA)
	if leafBaseSHA == "" {
		leafBaseSHA = strings.TrimSpace(baseSHA)
	}
	leafOpts := LeafOptions{RepoRoot: input.RepoRoot, BaseSHA: leafBaseSHA, StorePath: input.StorePath}

	var entries []BundleEntry
	var cacheHits, cacheMisses, skippedNodes int
	for _, pn := range PlanNodes(input, cfg) {
		req := ResolveRequest{
			NodeID:           pn.NodeID,
			Params:           pn.Params,
			ParamsHash:       pn.ParamsHash,
			Kind:             pn.Kind,
			HeadSHA:          headSHA,
			WatchPaths:       pn.WatchPaths,
			StalenessOptions: StalenessOptions{StorePath: input.StorePath},
		}
		if pn.Kind == NodeKindDeterministic && leafBaseSHA != "" {
			nodeID := pn.NodeID
			req.DeterministicBuild = func(ctx context.Context) (Snapshot, error) {
				return BuildDeterministicLeaf(ctx, nodeID, leafOpts)
			}
		}

		res, err := resolver.Resolve(ctx, req)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped node %s: %v", pn.NodeID, err))
			continue
		}
		if res.Warning != "" {
			warnings = append(warnings, fmt.Sprintf("node %s: %s", pn.NodeID, res.Warning))
		}
		if res.Mode == ResolveFresh {
			cacheHits++
		}
		if res.Mode == ResolveMiss || res.Mode == ResolveDeterministicSync {
			cacheMisses++
		}
		if res.Mode == ResolveMiss {
			skippedNodes++
			warnings = append(warnings, fmt.Sprintf("skipped node %s: not cached", pn.NodeID))
			continue
		}
		_ = resolver.store.RecordOutcome(pn.NodeID, pn.ParamsHash, res.Mode, res.CompactionQueued)
		entries = append(entries, BundleEntry{
			NodeID:       pn.NodeID,
			ParamsHash:   pn.ParamsHash,
			Priority:     pn.Priority,
			Required:     pn.Required,
			Content:      res.Snapshot.Body,
			BaseSHA:      res.Snapshot.BaseSHA,
			DeltaSummary: res.Delta.Summary,
			DeltaCommits: res.Delta.Stats.Commits,
		})
	}

	b := AssembleBundle(seat, cfg, entries)
	if b.Truncated {
		log.Printf("contextdag: seat %s context truncated to %d-byte budget; dropped %v; truncated %v", seat, b.BudgetBytes, b.DroppedNodes, b.TruncatedNodes)
	}
	b.Warnings = append(warnings, b.Warnings...)
	b.CacheHits, b.CacheMisses, b.SkippedNodes = cacheHits, cacheMisses, skippedNodes
	return b
}
