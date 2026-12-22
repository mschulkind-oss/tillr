package contextdag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// ErrNodeNotCached identifies a context node that cannot answer a cache-only request.
var ErrNodeNotCached = errors.New("context node is not cached")

// NodeNotCachedError preserves the operator-facing node while matching ErrNodeNotCached.
type NodeNotCachedError struct{ NodeID string }

func (e *NodeNotCachedError) Error() string {
	return fmt.Sprintf("context node %q is not cached for params", e.NodeID)
}
func (e *NodeNotCachedError) Unwrap() error { return ErrNodeNotCached }

// NodeMetrics is the persistent, best-effort activity count for one cached node.
type NodeMetrics struct {
	HitCount         int64     `json:"hit_count"`
	PassThroughCount int64     `json:"pass_through_count"`
	CompactionCount  int64     `json:"compaction_count"`
	LastCompaction   time.Time `json:"last_compaction,omitempty"`
}

// StatusNode is the operator-facing state of one cached context node.
type StatusNode struct {
	NodeID           string            `json:"node"`
	Params           map[string]string `json:"params"`
	ParamsHash       string            `json:"params_hash,omitempty"`
	BaseSHA          string            `json:"base_sha"`
	CommitsBehind    int               `json:"commits_behind"`
	LinesBehind      int               `json:"lines_behind"`
	Bytes            int               `json:"bytes"`
	LastCompaction   *time.Time        `json:"last_compaction,omitempty"`
	HitCount         int64             `json:"hit_count"`
	PassThroughCount int64             `json:"pass_through_count"`
	CompactionCount  int64             `json:"compaction_count"`
	Hits             int64             `json:"hits"`
	PassThroughs     int64             `json:"pass_throughs"`
	Compactions      int64             `json:"compactions"`
}

// CompactResult records that explicit compaction was durably queued.
type RunContextMetrics struct {
	BytesInjected int `json:"context_bytes_injected"`
	DeltaCommits  int `json:"context_delta_commits"`
	DeltaBytes    int `json:"context_delta_bytes"`
	CacheHits     int `json:"context_cache_hits"`
	CacheMisses   int `json:"context_cache_misses"`
	SkippedNodes  int `json:"context_cache_skips"`
}

type CompactResult struct {
	NodeID     string            `json:"node"`
	Params     map[string]string `json:"params,omitempty"`
	ParamsHash string            `json:"params_hash,omitempty"`
	HeadSHA    string            `json:"head_sha"`
	Queued     bool              `json:"queued"`
	Request    string            `json:"request"`
}

// MetricsMarker makes bundle accounting mechanically recoverable from a rendered brief
// without teaching the runner about Context DAG node formatting.
func MetricsMarker(bundle Bundle) string {
	if bundle.TotalBytes == 0 {
		return ""
	}
	commits := bundle.DeltaCommits
	if commits == 0 {
		for _, raw := range strings.Split(bundle.Rendered, "\n") {
			if !strings.HasPrefix(raw, "Delta since ") {
				continue
			}
			if open := strings.Index(raw, " ("); open >= 0 {
				var n int
				if _, err := fmt.Sscanf(raw[open+1:], "(%d commits", &n); err == nil {
					commits += n
				}
			}
		}
	}
	return fmt.Sprintf("<!-- tillr-context-metrics bytes=%d delta-commits=%d delta-bytes=%d cache-hits=%d cache-misses=%d cache-skips=%d -->\n", bundle.TotalBytes, commits, bundle.DeltaBytes, bundle.CacheHits, bundle.CacheMisses, bundle.SkippedNodes)
}

// RunMetricsFromBrief sums the marked Context DAG bundles injected into one brief.
func RunMetricsFromBrief(brief string) RunContextMetrics {
	var out RunContextMetrics
	for _, line := range strings.Split(brief, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "<!-- tillr-context-metrics ") {
			continue
		}
		var bytes, commits, deltaBytes, hits, misses, skips int
		if _, err := fmt.Sscanf(line, "<!-- tillr-context-metrics bytes=%d delta-commits=%d delta-bytes=%d cache-hits=%d cache-misses=%d cache-skips=%d -->", &bytes, &commits, &deltaBytes, &hits, &misses, &skips); err == nil {
			out.BytesInjected += bytes
			out.DeltaCommits += commits
			out.DeltaBytes += deltaBytes
			out.CacheHits += hits
			out.CacheMisses += misses
			out.SkippedNodes += skips
		}
	}
	return out
}

func (s *Store) metricsPath(nodeID, paramsHash string) string {
	return filepath.Join(s.cacheDir, "metrics", nodeKey(nodeID, paramsHash)+".json")
}

// RecordOutcome persists one resolution count. Cache observability is best-effort:
// failures remain warnings for callers rather than turning a seat launch into a cache failure.
func (s *Store) RecordOutcome(nodeID, paramsHash string, mode ResolveMode, queued bool) error {
	metrics, _, err := s.NodeMetrics(nodeID, paramsHash)
	if err != nil {
		return err
	}
	switch mode {
	case ResolveFresh:
		metrics.HitCount++
	case ResolvePassThrough, ResolveAsyncCompacting:
		metrics.PassThroughCount++
	}
	if queued {
		metrics.CompactionCount++
		metrics.LastCompaction = time.Now().UTC()
	}
	raw, err := json.MarshalIndent(metrics, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(s.metricsPath(nodeID, paramsHash), append(raw, '\n'), 0o644)
}

// NodeMetrics reads the counters for a cached node. Missing metrics mean zero.
func (s *Store) NodeMetrics(nodeID, paramsHash string) (NodeMetrics, bool, error) {
	raw, err := os.ReadFile(s.metricsPath(nodeID, paramsHash))
	if errors.Is(err, os.ErrNotExist) {
		return NodeMetrics{}, false, nil
	}
	if err != nil {
		return NodeMetrics{}, false, err
	}
	var metrics NodeMetrics
	if err := json.Unmarshal(raw, &metrics); err != nil {
		return NodeMetrics{}, false, err
	}
	return metrics, true, nil
}

// ListSnapshots lists every cached node pointer in stable node/params order.
func (s *Store) ListSnapshots() ([]Snapshot, error) {
	root := filepath.Join(s.cacheDir, nodesSubdir)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return []Snapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Snapshot
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.Contains(entry.Name(), ".metrics.") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, entry.Name()))
		if err != nil {
			return nil, err
		}
		var pointer Snapshot
		if err := json.Unmarshal(raw, &pointer); err != nil {
			return nil, err
		}
		snap, found, err := s.Get(pointer.NodeID, pointer.ParamsHash)
		if err != nil {
			return nil, err
		}
		if found {
			out = append(out, snap)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NodeID != out[j].NodeID {
			return out[i].NodeID < out[j].NodeID
		}
		return out[i].ParamsHash < out[j].ParamsHash
	})
	return out, nil
}

// Status resolves cache rows against HEAD and reports the compact observability surface.
func (s *Store) Status(ctx context.Context, headSHA string) ([]StatusNode, error) {
	snaps, err := s.ListSnapshots()
	if err != nil {
		return nil, err
	}
	out := make([]StatusNode, 0, len(snaps))
	for _, snap := range snaps {
		row := StatusNode{NodeID: snap.NodeID, Params: snap.Params, ParamsHash: snap.ParamsHash, BaseSHA: snap.BaseSHA, Bytes: len(snap.Body)}
		if headSHA != "" {
			delta, derr := ComputeDelta(ctx, s.repoRoot, snap.BaseSHA, headSHA, snap.WatchPaths, DefaultDeltaThresholds())
			if derr != nil {
				return nil, derr
			}
			row.CommitsBehind, row.LinesBehind = delta.Stats.Commits, delta.Stats.Lines
		}
		metrics, _, err := s.NodeMetrics(snap.NodeID, snap.ParamsHash)
		if err != nil {
			return nil, err
		}
		row.HitCount, row.PassThroughCount, row.CompactionCount = metrics.HitCount, metrics.PassThroughCount, metrics.CompactionCount
		row.Hits, row.PassThroughs, row.Compactions = metrics.HitCount, metrics.PassThroughCount, metrics.CompactionCount
		if !metrics.LastCompaction.IsZero() {
			last := metrics.LastCompaction
			row.LastCompaction = &last
		} else if !snap.CreatedAt.IsZero() {
			last := snap.CreatedAt
			row.LastCompaction = &last
		}
		out = append(out, row)
	}
	return out, nil
}

// Show renders the exact bundle section a seat receives for one node at HEAD.
func (s *Store) Show(ctx context.Context, nodeID string, params map[string]string, headSHA string) (string, Snapshot, error) {
	res, paramsHash, err := s.resolveShow(ctx, nodeID, params, headSHA)
	if err != nil {
		return "", Snapshot{}, err
	}
	entry := BundleEntry{NodeID: strings.TrimSpace(nodeID), ParamsHash: paramsHash, Content: res.Snapshot.Body, BaseSHA: res.Snapshot.BaseSHA, DeltaSummary: res.Delta.Summary}
	return formatBundleSection(entry), res.Snapshot, nil
}

// resolveShow resolves one node at headSHA exactly as the seat planner does: deterministic upstream
// leaves are resolved first and their live snapshots gate the dependent's staleness check.
func (s *Store) resolveShow(ctx context.Context, nodeID string, params map[string]string, headSHA string) (ResolveResult, string, error) {
	nodeID = strings.TrimSpace(nodeID)
	paramsHash := ""
	if len(params) > 0 {
		paramsHash = hashParams(params)
	}
	snap, found, err := s.Get(nodeID, paramsHash)
	if err != nil {
		return ResolveResult{}, "", err
	}
	kind := NodeKindLLMDigest
	if isBuiltInDeterministicLeaf(nodeID) {
		kind = NodeKindDeterministic
	}
	if !found && kind == NodeKindLLMDigest {
		return ResolveResult{}, "", &NodeNotCachedError{NodeID: nodeID}
	}
	cfg, _ := contextConfig(s.repoRoot)
	storePath := filepath.Join(s.repoRoot, ".tillr", "state.db")
	leafOpts := LeafOptions{RepoRoot: s.repoRoot, BaseSHA: headSHA, StorePath: storePath}
	dependsOn := defaultDependsOn(nodeID)
	if ov, ok := cfg.Nodes[nodeID]; ok && len(ov.DependsOn) > 0 {
		dependsOn = ov.DependsOn
	}
	if found {
		dependsOn = append(slices.Clone(dependsOn), sortedKeys(snap.DepHashes)...)
	}
	resolver := NewResolver(s, DefaultDeltaThresholds())
	upstream, _ := upstreamSnapshots(ctx, resolver, dependsOn, nodeID, headSHA, leafOpts, storePath, make(map[string]Snapshot))
	req := ResolveRequest{NodeID: nodeID, ParamsHash: paramsHash, Params: params, Kind: kind, HeadSHA: headSHA, MaxBytes: cfg.EffectiveNodeMaxBytes(nodeID), StalenessOptions: StalenessOptions{StorePath: storePath, Upstream: upstream}}
	if kind == NodeKindDeterministic {
		req.MaxBytes = 0
		req.DeterministicBuild = deterministicBuildFunc(nodeID, leafOpts)
	}
	if found {
		req.WatchPaths = snap.WatchPaths
	}
	res, err := resolver.Resolve(ctx, req)
	if err != nil {
		return ResolveResult{}, "", err
	}
	if res.Mode == ResolveMiss {
		return ResolveResult{}, "", &NodeNotCachedError{NodeID: nodeID}
	}
	return res, paramsHash, nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// QueueCompaction records an explicit durable request for the cache worker.
func (s *Store) QueueCompaction(nodeID string, params map[string]string, headSHA string) (CompactResult, error) {
	nodeID = strings.TrimSpace(nodeID)
	paramsHash := ""
	if len(params) > 0 {
		paramsHash = hashParams(params)
	}
	snap, found, err := s.Get(nodeID, paramsHash)
	if err != nil {
		return CompactResult{}, err
	}
	if !found {
		return CompactResult{}, &NodeNotCachedError{NodeID: nodeID}
	}
	if strings.TrimSpace(headSHA) == "" {
		return CompactResult{}, errors.New("HEAD is required to enqueue context compaction")
	}
	return s.queueCompactionSnapshot(snap, paramsHash, headSHA)
}

func (s *Store) queueCompactionSnapshot(snap Snapshot, paramsHash, headSHA string) (CompactResult, error) {
	if strings.TrimSpace(headSHA) == "" {
		return CompactResult{}, errors.New("HEAD is required to enqueue context compaction")
	}
	nodeID := snap.NodeID
	params := snap.Params
	key := sha256Hex([]byte(nodeID + "\x00" + paramsHash + "\x00" + headSHA))
	requestPath := filepath.Join(s.cacheDir, "compaction-requests", key+".json")
	raw, err := json.MarshalIndent(map[string]any{
		"node_id": nodeID, "params": params, "params_hash": paramsHash, "head_sha": headSHA,
		"base_sha": snap.BaseSHA, "requested_at": time.Now().UTC(),
	}, "", "  ")
	if err != nil {
		return CompactResult{}, err
	}
	if err := atomicWriteFile(requestPath, append(raw, '\n'), 0o644); err != nil {
		return CompactResult{}, err
	}
	return CompactResult{NodeID: nodeID, Params: params, ParamsHash: paramsHash, HeadSHA: headSHA, Queued: true, Request: requestPath}, nil
}

// QueueAllCompaction queues every currently cached node.
func (s *Store) QueueAllCompaction(headSHA string) ([]CompactResult, error) {
	snaps, err := s.ListSnapshots()
	if err != nil {
		return nil, err
	}
	out := make([]CompactResult, 0, len(snaps))
	for _, snap := range snaps {
		result, err := s.queueCompactionSnapshot(snap, snap.ParamsHash, headSHA)
		if err != nil {
			return nil, err
		}
		out = append(out, result)
	}
	return out, nil
}

// HeadSHA resolves the repository HEAD used by context commands.
func HeadSHA(ctx context.Context, repoRoot string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", repoRoot, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("context: resolving HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}
