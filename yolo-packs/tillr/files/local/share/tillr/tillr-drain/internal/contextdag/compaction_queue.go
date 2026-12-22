package contextdag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// compactionLeaseTTL bounds how long a crashed worker can hold a (node_id, params_hash) lease.
// Compactions are bounded by their scout timeout, which must stay below this value.
const compactionLeaseTTL = 10 * time.Minute

const (
	compactionRequestsSubdir = "compaction-requests"
	compactionLeasesSubdir   = "compaction-leases"
)

// CompactionRequest is one durable request for the topic-overview compaction worker. Requests
// are written by SeatBundle (cold build and stale hits) and by `tillr-drain context compact`.
type CompactionRequest struct {
	NodeID      string            `json:"node_id"`
	Params      map[string]string `json:"params,omitempty"`
	ParamsHash  string            `json:"params_hash,omitempty"`
	HeadSHA     string            `json:"head_sha"`
	BaseSHA     string            `json:"base_sha,omitempty"`
	Question    string            `json:"question,omitempty"`
	DependsOn   []string          `json:"depends_on,omitempty"`
	WatchPaths  []string          `json:"watch_paths,omitempty"`
	MaxBytes    int               `json:"max_bytes,omitempty"`
	Reason      string            `json:"reason,omitempty"`
	RequestedAt time.Time         `json:"requested_at"`
	Path        string            `json:"-"`
}

// CompactionDrainOptions wires the queue worker to its read-only scout and repository.
type CompactionDrainOptions struct {
	RepoRoot string
	Scout    ScoutRunner
	// Limit bounds the requests handled in one pass; zero drains everything queued.
	Limit int
}

// CompactionDrainReport summarises one worker pass.
type CompactionDrainReport struct {
	Succeeded int
	Failed    int
	Deferred  int
	Warnings  []string
}

func (s *Store) compactionRequestPath(nodeID, paramsHash string) string {
	return filepath.Join(s.cacheDir, compactionRequestsSubdir, nodeKey(nodeID, paramsHash)+".json")
}

func (s *Store) compactionLeasePath(nodeID, paramsHash string) string {
	return filepath.Join(s.cacheDir, compactionLeasesSubdir, nodeKey(nodeID, paramsHash)+".lock")
}

// EnqueueCompaction durably records a request. A request for the same (node_id, params_hash)
// replaces any older queued head_sha, so repeated misses never grow the queue.
func (s *Store) EnqueueCompaction(req CompactionRequest) (CompactionRequest, error) {
	req.NodeID = strings.TrimSpace(req.NodeID)
	if req.NodeID == "" {
		return CompactionRequest{}, errors.New("contextdag: compaction node_id is required")
	}
	if strings.TrimSpace(req.HeadSHA) == "" {
		return CompactionRequest{}, errors.New("HEAD is required to enqueue context compaction")
	}
	if req.RequestedAt.IsZero() {
		req.RequestedAt = time.Now().UTC()
	}
	req.Path = s.compactionRequestPath(req.NodeID, req.ParamsHash)
	raw, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return CompactionRequest{}, err
	}
	if err := atomicWriteFile(req.Path, append(raw, '\n'), 0o644); err != nil {
		return CompactionRequest{}, err
	}
	return req, nil
}

// compactionRequestForPlan turns a planned llm-digest node the seat could not serve fresh into a
// durable request carrying the full compaction spec, so the worker never has to re-plan it.
func compactionRequestForPlan(pn PlannedNode, headSHA string, mode ResolveMode) CompactionRequest {
	return CompactionRequest{
		NodeID:     pn.NodeID,
		Params:     pn.Params,
		ParamsHash: pn.ParamsHash,
		HeadSHA:    headSHA,
		Question:   pn.Question,
		DependsOn:  slices.Clone(pn.DependsOn),
		WatchPaths: slices.Clone(pn.WatchPaths),
		MaxBytes:   pn.MaxBytes,
		Reason:     string(mode),
	}
}

// PendingCompactions lists queued requests in stable order.
func (s *Store) PendingCompactions() ([]CompactionRequest, error) {
	dir := filepath.Join(s.cacheDir, compactionRequestsSubdir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []CompactionRequest
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var req CompactionRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("contextdag: decode compaction request %s: %w", entry.Name(), err)
		}
		req.Path = path
		out = append(out, req)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NodeID != out[j].NodeID {
			return out[i].NodeID < out[j].NodeID
		}
		return out[i].ParamsHash < out[j].ParamsHash
	})
	return out, nil
}

// acquireCompactionLease takes the single-writer lease for (nodeID, paramsHash). The lease is an
// O_EXCL file, so in-process goroutines and `tillr-drain context compact` serialize on it alike.
// A lease older than compactionLeaseTTL belongs to a dead worker and is reclaimed. The second
// return value is false when another live worker holds the lease.
func (s *Store) acquireCompactionLease(nodeID, paramsHash string) (func(), bool, error) {
	path := s.compactionLeasePath(nodeID, paramsHash)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339Nano))
			_ = f.Close()
			return func() { _ = os.Remove(path) }, true, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, false, err
		}
		info, statErr := os.Stat(path)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return nil, false, statErr
		}
		if time.Since(info.ModTime()) < compactionLeaseTTL {
			return nil, false, nil
		}
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, false, rmErr
		}
	}
	return nil, false, nil
}

// RecordCompactionFailure counts a failed or over-budget compaction. The prior snapshot is kept.
func (s *Store) RecordCompactionFailure(nodeID, paramsHash string) error {
	metrics, _, err := s.NodeMetrics(nodeID, paramsHash)
	if err != nil {
		return err
	}
	metrics.CompactionFailures++
	raw, err := json.MarshalIndent(metrics, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(s.metricsPath(nodeID, paramsHash), append(raw, '\n'), 0o644)
}

// DrainCompactions runs one bounded pass of the compaction worker. Each request is handled under
// its (node_id, params_hash) lease; a request whose lease is held elsewhere is deferred and left
// queued. A successful compaction is persisted atomically and the request is removed. A failed or
// over-budget compaction keeps the previous snapshot, records a failure metric, and removes the
// request so that the next seat miss or stale hit re-queues it instead of retrying in a loop.
func (s *Store) DrainCompactions(ctx context.Context, opts CompactionDrainOptions) (CompactionDrainReport, error) {
	var report CompactionDrainReport
	if opts.Scout == nil {
		return report, errors.New("contextdag: compaction worker requires a scout runner")
	}
	reqs, err := s.PendingCompactions()
	if err != nil {
		return report, err
	}
	for i, req := range reqs {
		if opts.Limit > 0 && i >= opts.Limit {
			break
		}
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		release, ok, err := s.acquireCompactionLease(req.NodeID, req.ParamsHash)
		if err != nil {
			return report, err
		}
		if !ok {
			report.Deferred++
			continue
		}
		err = s.compactOne(ctx, opts, req)
		release()
		if err != nil {
			report.Failed++
			report.Warnings = append(report.Warnings, fmt.Sprintf("compaction %s: %v", req.NodeID, err))
			continue
		}
		report.Succeeded++
	}
	return report, nil
}

func (s *Store) compactOne(ctx context.Context, opts CompactionDrainOptions, req CompactionRequest) error {
	// The request is removed once the attempt settles, success or failure. A failed attempt
	// keeps the prior snapshot; the next cold miss or stale hit re-queues it.
	defer func() { _ = os.Remove(req.Path) }()
	prev, found, err := s.Get(req.NodeID, req.ParamsHash)
	if err != nil {
		return s.compactionFailed(req, err)
	}
	req, err = s.completeCompactionSpec(req, opts.RepoRoot)
	if err != nil {
		return s.compactionFailed(req, err)
	}
	delta := GitDelta{HeadSHA: req.HeadSHA}
	if found {
		delta, err = ComputeDelta(ctx, opts.RepoRoot, prev.BaseSHA, req.HeadSHA, req.WatchPaths, DefaultDeltaThresholds())
		if err != nil {
			return s.compactionFailed(req, err)
		}
	} else {
		prev = Snapshot{}
	}
	spec := TopicOverviewSpec{NodeID: req.NodeID, ParamsHash: req.ParamsHash, Question: req.Question, DependsOn: req.DependsOn, WatchPaths: req.WatchPaths, MaxBytes: req.MaxBytes}
	compact := NewTopicOverviewCompactor(spec, s.leafLoader(opts.RepoRoot), opts.Scout)
	snap, err := compact(ctx, prev, delta)
	if err != nil {
		return s.compactionFailed(req, err)
	}
	snap.Params = req.Params
	snap.ParamsHash = req.ParamsHash
	if _, err := s.Put(snap); err != nil {
		return s.compactionFailed(req, err)
	}
	return s.recordCompactionSuccess(req.NodeID, req.ParamsHash)
}

func (s *Store) recordCompactionSuccess(nodeID, paramsHash string) error {
	metrics, _, err := s.NodeMetrics(nodeID, paramsHash)
	if err != nil {
		return err
	}
	metrics.CompactionCount++
	metrics.LastCompaction = time.Now().UTC()
	raw, err := json.MarshalIndent(metrics, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(s.metricsPath(nodeID, paramsHash), append(raw, '\n'), 0o644)
}

func (s *Store) compactionFailed(req CompactionRequest, cause error) error {
	if err := s.RecordCompactionFailure(req.NodeID, req.ParamsHash); err != nil {
		return fmt.Errorf("%v (and recording the failure: %v)", cause, err)
	}
	return cause
}

// completeCompactionSpec fills spec fields a request did not carry from the planned node for
// the configured topic, so an explicit `context compact` request needs only node and params.
func (s *Store) completeCompactionSpec(req CompactionRequest, repoRoot string) (CompactionRequest, error) {
	if req.Question == "" || req.MaxBytes <= 0 {
		cfg, _ := contextConfig(repoRoot)
		pn, ok, err := planQueryNode(RouteInput{RepoRoot: repoRoot, CacheRoot: s.cacheDir}, cfg, req.NodeID, req.Params)
		if err != nil {
			return req, err
		}
		if !ok {
			return req, fmt.Errorf("context node %q has no configured compaction spec", req.NodeID)
		}
		if req.Question == "" {
			req.Question = pn.Question
		}
		if len(req.DependsOn) == 0 {
			req.DependsOn = slices.Clone(pn.DependsOn)
		}
		if len(req.WatchPaths) == 0 {
			req.WatchPaths = slices.Clone(pn.WatchPaths)
		}
		if req.MaxBytes <= 0 {
			req.MaxBytes = pn.MaxBytes
		}
	}
	if req.MaxBytes <= 0 {
		req.MaxBytes = DefaultNodeMaxBytes
	}
	return req, nil
}

// leafLoader resolves declared deterministic upstream leaves at headSHA, the inputs the scout
// brief carries. An upstream that cannot be built at headSHA fails the compaction.
func (s *Store) leafLoader(repoRoot string) TopicOverviewLeafLoader {
	storePath := filepath.Join(repoRoot, ".tillr", "state.db")
	return func(ctx context.Context, nodeIDs []string, headSHA string) ([]Snapshot, error) {
		resolver := NewResolver(s, DefaultDeltaThresholds())
		leafOpts := LeafOptions{RepoRoot: repoRoot, BaseSHA: headSHA, StorePath: storePath}
		known := make(map[string]Snapshot)
		snaps, warnings := upstreamSnapshots(ctx, resolver, nodeIDs, "", headSHA, leafOpts, storePath, known)
		if len(warnings) > 0 {
			return nil, errors.New(strings.Join(warnings, "; "))
		}
		out := make([]Snapshot, 0, len(nodeIDs))
		for _, id := range nodeIDs {
			snap, ok := snaps[id]
			if !ok {
				return nil, fmt.Errorf("upstream %s is unavailable at %s", id, headSHA)
			}
			out = append(out, snap)
		}
		return out, nil
	}
}
