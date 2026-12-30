package contextdag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/tlog"
)

// SeatBundle plans the context nodes for input under seat, resolves each through the cache and
// delta resolver, and packs the result under the seat's byte cap. baseSHA builds deterministic
// leaves on a cache miss; headSHA is the commit cached snapshots are resolved against, and a
// stale snapshot is served as its cached body plus a delta block since its base.
// Uncached llm-digest nodes are skipped, never built synchronously. The bundle never fails the seat.
func SeatBundle(ctx context.Context, seat string, input RouteInput, baseSHA, headSHA string) Bundle {
	cfg, warnings := contextConfig(input.RepoRoot)
	input.Seat = seat
	return resolvePlannedBundle(ctx, seat, input, cfg, PlanNodes(input, cfg), baseSHA, headSHA, warnings)
}

// ErrInvalidQueryParams identifies invalid parameters supplied to a Context DAG query.
var ErrInvalidQueryParams = errors.New("invalid context query parameters")

// UnknownNodeError refuses an expansion request whose node cannot be produced by the built-in
// or repo-local DAG definition. ValidIDs gives a discoverable, non-guessing next step.
type UnknownNodeError struct {
	NodeID   string
	ValidIDs []string
}

func (e *UnknownNodeError) Error() string {
	return fmt.Sprintf("unknown context node %q; valid node ids: %s", e.NodeID, strings.Join(e.ValidIDs, ", "))
}

// QueryNodeBundle returns one node through the same planner, resolver and renderer used by
// SeatBundle. Deterministic leaves may be rebuilt on a miss; uncached synthesized digests are
// refused rather than built synchronously in a seat's critical path.
func QueryNodeBundle(ctx context.Context, seat string, input RouteInput, nodeID string, params map[string]string, baseSHA, headSHA string) (Bundle, error) {
	cfg, warnings := contextConfig(input.RepoRoot)
	input.Seat = seat
	pn, valid, err := planQueryNode(input, cfg, nodeID, params)
	if err != nil {
		return Bundle{}, err
	}
	if !valid {
		ids := validQueryNodeIDs(input, cfg)
		return Bundle{}, &UnknownNodeError{NodeID: nodeID, ValidIDs: ids}
	}
	b := resolvePlannedBundle(ctx, seat, input, cfg, []PlannedNode{pn}, baseSHA, headSHA, warnings)
	if len(b.IncludedNodes) == 0 {
		for _, warning := range b.Warnings {
			if strings.Contains(warning, "not cached") {
				return Bundle{}, &NodeNotCachedError{NodeID: nodeID}
			}
		}
		return Bundle{}, fmt.Errorf("context node %q could not be resolved", nodeID)
	}
	return b, nil
}

func contextConfig(repoRoot string) (Config, []string) {
	cfg, err := LoadConfig(repoRoot)
	if err == nil {
		return cfg, nil
	}
	return DefaultConfig(), []string{fmt.Sprintf("context config unreadable, using built-in defaults: %v", err)}
}

func resolvePlannedBundle(ctx context.Context, seat string, input RouteInput, cfg Config, plans []PlannedNode, baseSHA, headSHA string, warnings []string) Bundle {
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
	resolver := NewResolver(NewStoreAt(input.RepoRoot, filepath.Join(cacheRoot, DefaultCacheDir)), DefaultDeltaThresholds())
	leafBaseSHA := strings.TrimSpace(headSHA)
	if leafBaseSHA == "" {
		leafBaseSHA = strings.TrimSpace(baseSHA)
	}
	leafOpts := LeafOptions{RepoRoot: input.RepoRoot, BaseSHA: leafBaseSHA, StorePath: input.StorePath}

	var entries []BundleEntry
	var cacheHits, cacheMisses, skippedNodes int
	leafSnaps := make(map[string]Snapshot)
	for _, pn := range deterministicFirst(plans) {
		upstream, upWarnings := upstreamSnapshots(ctx, resolver, pn.DependsOn, pn.NodeID, headSHA, leafOpts, input.StorePath, leafSnaps)
		warnings = append(warnings, upWarnings...)
		req := ResolveRequest{NodeID: pn.NodeID, Params: pn.Params, ParamsHash: pn.ParamsHash, Kind: pn.Kind, HeadSHA: headSHA, WatchPaths: pn.WatchPaths, MaxBytes: pn.MaxBytes, StalenessOptions: StalenessOptions{StorePath: input.StorePath, Upstream: upstream}}
		if pn.Kind == NodeKindDeterministic && leafBaseSHA != "" {
			req.DeterministicBuild = deterministicBuildFunc(pn.NodeID, leafOpts)
		}
		res, err := resolver.Resolve(ctx, req)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped node %s: %v", pn.NodeID, err))
			continue
		}
		if pn.Kind == NodeKindLLMDigest && (res.Mode == ResolveMiss || res.Mode == ResolveAsyncCompacting) {
			// Durable and non-blocking: the seat launches with the prior snapshot or none, and
			// the compaction worker drains the request later.
			if _, qErr := resolver.store.EnqueueCompaction(compactionRequestForPlan(pn, headSHA, res.Mode)); qErr != nil {
				warnings = append(warnings, fmt.Sprintf("could not queue compaction for node %s: %v", pn.NodeID, qErr))
			}
		}
		if pn.Kind == NodeKindDeterministic && res.Mode != ResolveMiss {
			leafSnaps[pn.NodeID] = res.Snapshot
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
		entries = append(entries, BundleEntry{NodeID: pn.NodeID, ParamsHash: pn.ParamsHash, Priority: pn.Priority, Required: pn.Required, Content: res.Snapshot.Body, BaseSHA: res.Snapshot.BaseSHA, DeltaSummary: res.Delta.Summary, DeltaCommits: res.Delta.Stats.Commits})
	}
	b := AssembleBundle(seat, cfg, entries)
	if b.Truncated {
		tlog.Event(ctx, tlog.DrainPlan, tlog.Warn, "contextdag.context_truncated",
			tlog.Str("seat", seat),
			tlog.Int("budget_bytes", b.BudgetBytes),
			tlog.Int("dropped_nodes", len(b.DroppedNodes)),
			tlog.Int("truncated_nodes", len(b.TruncatedNodes)))
	}
	b.Warnings = append(warnings, b.Warnings...)
	b.CacheHits, b.CacheMisses, b.SkippedNodes = cacheHits, cacheMisses, skippedNodes
	return b
}

func planQueryNode(input RouteInput, cfg Config, nodeID string, params map[string]string) (PlannedNode, bool, error) {
	nodeID = strings.TrimSpace(nodeID)
	paramsHash := ""
	if len(params) > 0 {
		paramsHash = hashParams(params)
	}
	if isBuiltInDeterministicLeaf(nodeID) {
		return applyPlanDefaults(cfg, PlannedNode{NodeID: nodeID, Params: params, ParamsHash: paramsHash, Kind: NodeKindDeterministic, Priority: 1000, Required: true}), true, nil
	}
	if nodeID == "topic-overview" {
		topic := strings.TrimSpace(params["topic"])
		if topic == "" {
			return PlannedNode{}, false, fmt.Errorf("context topic-overview query requires --param topic=<tag>: %w", ErrInvalidQueryParams)
		}
		plannedInput := input
		plannedInput.ExplicitTags = []string{topic}
		for _, pn := range PlanNodes(plannedInput, cfg) {
			if pn.NodeID == nodeID && pn.ParamsHash == paramsHash {
				pn.Required = true
				return pn, true, nil
			}
		}
		cacheRoot := input.CacheRoot
		if cacheRoot == "" {
			cacheRoot = input.RepoRoot
		}
		store := NewStoreAt(input.RepoRoot, filepath.Join(cacheRoot, DefaultCacheDir))
		if snap, found, err := store.Get(nodeID, paramsHash); err != nil {
			return PlannedNode{}, false, err
		} else if found {
			return applyPlanDefaults(cfg, PlannedNode{NodeID: nodeID, Params: params, ParamsHash: paramsHash, Kind: NodeKindLLMDigest, WatchPaths: snap.WatchPaths, Priority: 500, Required: true, Question: topicOverviewQuestion(topic)}), true, nil
		}
		return applyPlanDefaults(cfg, PlannedNode{NodeID: nodeID, Params: params, ParamsHash: paramsHash, Kind: NodeKindLLMDigest, Priority: 500, Required: true, Question: topicOverviewQuestion(topic)}), true, nil
	}
	if ov, ok := cfg.Nodes[nodeID]; ok {
		kind := ov.Kind
		if kind == "" {
			kind = NodeKindLLMDigest
		}
		return applyPlanDefaults(cfg, PlannedNode{NodeID: nodeID, Params: params, ParamsHash: paramsHash, Kind: kind, WatchPaths: ov.WatchPaths, Priority: ov.Priority, Required: true, DependsOn: slices.Clone(ov.DependsOn), Question: ov.Question, MaxBytes: ov.MaxBytes}), true, nil
	}
	cacheRoot := input.CacheRoot
	if cacheRoot == "" {
		cacheRoot = input.RepoRoot
	}
	store := NewStoreAt(input.RepoRoot, filepath.Join(cacheRoot, DefaultCacheDir))
	if snap, found, err := store.Get(nodeID, paramsHash); err != nil {
		return PlannedNode{}, false, err
	} else if found {
		kind := NodeKindLLMDigest
		if isBuiltInDeterministicLeaf(nodeID) {
			kind = NodeKindDeterministic
		}
		return applyPlanDefaults(cfg, PlannedNode{NodeID: nodeID, Params: params, ParamsHash: paramsHash, Kind: kind, WatchPaths: snap.WatchPaths, Priority: 1000, Required: true}), true, nil
	}
	return PlannedNode{}, false, nil
}

// deterministicFirst orders plans so deterministic leaves resolve before the llm digests that depend on them.
func deterministicFirst(plans []PlannedNode) []PlannedNode {
	out := slices.Clone(plans)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Kind == NodeKindDeterministic && out[j].Kind != NodeKindDeterministic
	})
	return out
}

// deterministicBuildFunc returns the cache-miss builder for a deterministic leaf.
func deterministicBuildFunc(nodeID string, leafOpts LeafOptions) DeterministicBuildFunc {
	return func(ctx context.Context) (Snapshot, error) {
		return BuildDeterministicLeaf(ctx, nodeID, leafOpts)
	}
}

// upstreamSnapshots resolves each declared upstream leaf of nodeID at headSHA and returns the
// current snapshots keyed by ID, the input CheckStaleness compares cached DepHashes against.
// Leaves already resolved in this bundle are reused from known. Non-deterministic upstreams are
// not built here; they are omitted, so a dependent that recorded them reads as dep_hash_mismatch.
func upstreamSnapshots(ctx context.Context, resolver *Resolver, depIDs []string, nodeID, headSHA string, leafOpts LeafOptions, storePath string, known map[string]Snapshot) (map[string]Snapshot, []string) {
	if len(depIDs) == 0 {
		return nil, nil
	}
	var warnings []string
	out := make(map[string]Snapshot, len(depIDs))
	for _, depID := range depIDs {
		if snap, ok := known[depID]; ok {
			out[depID] = snap
			continue
		}
		if !isBuiltInDeterministicLeaf(depID) {
			continue
		}
		res, err := resolver.Resolve(ctx, ResolveRequest{
			NodeID: depID, Kind: NodeKindDeterministic, HeadSHA: headSHA,
			DeterministicBuild: deterministicBuildFunc(depID, leafOpts),
			StalenessOptions:   StalenessOptions{StorePath: storePath},
		})
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("upstream %s of node %s: %v", depID, nodeID, err))
			continue
		}
		if res.Mode == ResolveMiss {
			continue
		}
		known[depID] = res.Snapshot
		out[depID] = res.Snapshot
	}
	return out, warnings
}

func validQueryNodeIDs(input RouteInput, cfg Config) []string {
	seen := make(map[string]bool)
	for _, id := range DeterministicLeafIDs() {
		seen[id] = true
	}
	seen["topic-overview"] = true
	for id := range cfg.Nodes {
		seen[id] = true
	}
	for _, sb := range cfg.SeatBudgets {
		for _, id := range sb.AlwaysInclude {
			seen[id] = true
		}
	}
	for _, rule := range cfg.TopicRules {
		for _, id := range rule.Nodes {
			seen[id] = true
		}
	}
	cacheRoot := input.CacheRoot
	if cacheRoot == "" {
		cacheRoot = input.RepoRoot
	}
	if snaps, err := NewStoreAt(input.RepoRoot, filepath.Join(cacheRoot, DefaultCacheDir)).ListSnapshots(); err == nil {
		for _, snap := range snaps {
			seen[snap.NodeID] = true
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		if strings.TrimSpace(id) != "" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

const spikeResultNode = "spike-result"

// SpikeReference pins the object and its episode/question binding. A cache
// pointer alone is mutable and therefore not proof of this result.
type SpikeReference struct {
	Episode  string `json:"episode"`
	Question string `json:"question"`
	SHA256   string `json:"sha256"`
}

type SpikeResult struct {
	Question string   `json:"question"`
	Summary  string   `json:"summary"`
	Sources  []string `json:"sources"`
	Limits   string   `json:"limits"`
}

func (s *Store) PutSpikeResult(episode, child, runID string, version int, base string, result SpikeResult) (SpikeReference, error) {
	provenance := map[string]string{"episode": episode, "question": result.Question, "child": child, "run": runID, "contract_version": strconv.Itoa(version), "base": base}
	body, err := json.Marshal(spikeObject{Provenance: provenance, SpikeResult: result})
	if err != nil {
		return SpikeReference{}, err
	}
	ref := SpikeReference{Episode: episode, Question: result.Question}
	snap, err := s.Put(Snapshot{NodeID: spikeResultNode, ParamsHash: episode, BaseSHA: base, Body: string(body), Params: provenance})
	ref.SHA256 = snap.ContentSHA256
	return ref, err
}

type spikeObject struct {
	Provenance map[string]string `json:"provenance"`
	SpikeResult
}

func (s *Store) SpikeResultPath(ref SpikeReference) (Snapshot, string, error) {
	snap, ok, err := s.Get(spikeResultNode, ref.Episode)
	if err != nil {
		return Snapshot{}, "", err
	}
	var body spikeObject
	if !ok || snap.ContentSHA256 != ref.SHA256 || json.Unmarshal([]byte(snap.Body), &body) != nil || body.Provenance["episode"] != ref.Episode || body.Question != ref.Question || !maps.Equal(snap.Params, body.Provenance) || snap.BaseSHA != body.Provenance["base"] {
		return Snapshot{}, "", fmt.Errorf("missing or mismatched spike result for %s", ref.Episode)
	}
	return snap, s.objectPath(snap.ContentSHA256), nil
}
