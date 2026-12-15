package contextdag

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxDeltaLines is the pass-through ceiling for changed lines in watched files.
	DefaultMaxDeltaLines = 400
	// DefaultMaxDeltaCommits is the pass-through ceiling for commits touching watched paths.
	DefaultMaxDeltaCommits = 15
	// DefaultMaxSnapshotAge is the default snapshot age ceiling before async compaction triggers.
	DefaultMaxSnapshotAge = 24 * time.Hour
	// DefaultStatOnlyCommits is the commit count above which delta summaries omit patch details.
	DefaultStatOnlyCommits = 50

	defaultMaxCommitSummaryLines = 25
	defaultMaxSummaryBytes       = 4096
	defaultCompactionTimeout     = 2 * time.Minute
)

// NodeKind distinguishes deterministic zero-LLM leaves from LLM-synthesized digests.
type NodeKind string

const (
	NodeKindDeterministic NodeKind = "deterministic"
	NodeKindLLMDigest     NodeKind = "llm-digest"
)

// DeltaThresholds configures when a stale snapshot passes through vs. triggers compaction.
type DeltaThresholds struct {
	MaxLines   int
	MaxCommits int
	MaxAge     time.Duration
	StatOnlyAt int
}

// DefaultDeltaThresholds returns the settled default pass-through and compaction thresholds.
func DefaultDeltaThresholds() DeltaThresholds {
	return DeltaThresholds{
		MaxLines:   DefaultMaxDeltaLines,
		MaxCommits: DefaultMaxDeltaCommits,
		MaxAge:     DefaultMaxSnapshotAge,
		StatOnlyAt: DefaultStatOnlyCommits,
	}
}

func (t DeltaThresholds) normalized() DeltaThresholds {
	if t.MaxLines <= 0 {
		t.MaxLines = DefaultMaxDeltaLines
	}
	if t.MaxCommits <= 0 {
		t.MaxCommits = DefaultMaxDeltaCommits
	}
	if t.StatOnlyAt <= 0 {
		t.StatOnlyAt = DefaultStatOnlyCommits
	}
	return t
}

// Exceeds reports whether the delta or snapshot age crosses any compaction threshold.
func (t DeltaThresholds) Exceeds(stats DeltaStats, age time.Duration, baseIsAncestor bool) (bool, string) {
	t = t.normalized()
	if !baseIsAncestor {
		return true, "history_rewrite"
	}
	if stats.Lines > t.MaxLines {
		return true, "lines_exceeded"
	}
	if stats.Commits > t.MaxCommits {
		return true, "commits_exceeded"
	}
	if t.MaxAge > 0 && age > t.MaxAge {
		return true, "age_exceeded"
	}
	return false, ""
}

// DeltaStats holds watch_paths-filtered git diff counts between base_sha and head_sha.
type DeltaStats struct {
	Commits      int
	Files        int
	Lines        int
	ChangedFiles []string
	CommitLines  []string
}

// GitDelta describes the scoped git delta between a cached snapshot's base_sha and head_sha.
type GitDelta struct {
	BaseSHA        string
	HeadSHA        string
	BaseIsAncestor bool
	Stats          DeltaStats
	StatOnly       bool
	Summary        string
}

// ComputeDelta computes the watch_paths-filtered git delta between baseSHA and headSHA.
func ComputeDelta(ctx context.Context, repoRoot, baseSHA, headSHA string, watchPaths []string, thresholds DeltaThresholds) (GitDelta, error) {
	baseSHA = strings.TrimSpace(baseSHA)
	headSHA = strings.TrimSpace(headSHA)
	if baseSHA == "" || headSHA == "" {
		return GitDelta{}, errors.New("contextdag: base_sha and head_sha are required")
	}
	thresholds = thresholds.normalized()

	if baseSHA == headSHA {
		return GitDelta{
			BaseSHA:        baseSHA,
			HeadSHA:        headSHA,
			BaseIsAncestor: true,
		}, nil
	}

	isAncestor, err := gitIsAncestor(ctx, repoRoot, baseSHA, headSHA)
	if err != nil {
		return GitDelta{}, err
	}
	if !isAncestor {
		return GitDelta{
			BaseSHA:        baseSHA,
			HeadSHA:        headSHA,
			BaseIsAncestor: false,
			Summary:        fmt.Sprintf("Delta since %s: history rewritten (base_sha is not an ancestor of %s); cold rebuild required.", shortSHA(baseSHA), shortSHA(headSHA)),
		}, nil
	}

	if len(watchPaths) == 0 {
		return GitDelta{
			BaseSHA:        baseSHA,
			HeadSHA:        headSHA,
			BaseIsAncestor: true,
		}, nil
	}

	files, lines, changedFiles, err := gitDiffNumstat(ctx, repoRoot, baseSHA, headSHA, watchPaths)
	if err != nil {
		return GitDelta{}, err
	}
	commits, commitLines, err := gitLogWatchPaths(ctx, repoRoot, baseSHA, headSHA, watchPaths)
	if err != nil {
		return GitDelta{}, err
	}

	stats := DeltaStats{
		Commits:      commits,
		Files:        files,
		Lines:        lines,
		ChangedFiles: changedFiles,
		CommitLines:  commitLines,
	}
	statOnly := commits > thresholds.StatOnlyAt
	return GitDelta{
		BaseSHA:        baseSHA,
		HeadSHA:        headSHA,
		BaseIsAncestor: true,
		Stats:          stats,
		StatOnly:       statOnly,
		Summary:        formatDeltaSummary(baseSHA, stats, statOnly),
	}, nil
}

func gitIsAncestor(ctx context.Context, repoRoot, baseSHA, headSHA string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "merge-base", "--is-ancestor", baseSHA, headSHA)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %w (%s)", baseSHA, headSHA, err, strings.TrimSpace(stderr.String()))
}

func gitDiffNumstat(ctx context.Context, repoRoot, baseSHA, headSHA string, watchPaths []string) (int, int, []string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "diff", "--numstat", "--no-renames", baseSHA+".."+headSHA)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return 0, 0, nil, fmt.Errorf("git diff --numstat %s..%s: %w (%s)", baseSHA, headSHA, err, strings.TrimSpace(stderr.String()))
	}

	var files, lines int
	var changed []string
	for _, rawLine := range strings.Split(stdout.String(), "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		filePath := strings.TrimSpace(parts[2])
		if !MatchesWatchPaths(filePath, watchPaths) {
			continue
		}
		files++
		changed = append(changed, filePath)
		lines += parseNumstatCount(parts[0]) + parseNumstatCount(parts[1])
	}
	return files, lines, changed, nil
}

func parseNumstatCount(s string) int {
	s = strings.TrimSpace(s)
	if s == "" || s == "-" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

const commitLinePrefix = "__CONTEXTDAG_COMMIT__ "

func gitLogWatchPaths(ctx context.Context, repoRoot, baseSHA, headSHA string, watchPaths []string) (int, []string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "log", "--format="+commitLinePrefix+"%h %s", "--name-only", baseSHA+".."+headSHA)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return 0, nil, fmt.Errorf("git log %s..%s: %w (%s)", baseSHA, headSHA, err, strings.TrimSpace(stderr.String()))
	}

	var commits int
	var commitLines []string
	currentCommit := ""
	currentMatched := false

	flushCommit := func() {
		if currentCommit != "" && currentMatched {
			commits++
			commitLines = append(commitLines, currentCommit)
		}
	}

	for _, rawLine := range strings.Split(stdout.String(), "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.HasPrefix(line, commitLinePrefix) {
			flushCommit()
			currentCommit = strings.TrimPrefix(line, commitLinePrefix)
			currentMatched = false
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || currentCommit == "" || currentMatched {
			continue
		}
		if MatchesWatchPaths(trimmed, watchPaths) {
			currentMatched = true
		}
	}
	flushCommit()

	return commits, commitLines, nil
}

func formatDeltaSummary(baseSHA string, stats DeltaStats, statOnly bool) string {
	if stats.Files == 0 && stats.Commits == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Delta since %s (%d commits, %d files, %d lines)\n", shortSHA(baseSHA), stats.Commits, stats.Files, stats.Lines)
	if statOnly {
		b.WriteString("Summary mode: --stat only (commit threshold exceeded)\n")
	}
	if len(stats.CommitLines) > 0 {
		b.WriteString("Commits:\n")
		limit := len(stats.CommitLines)
		if limit > defaultMaxCommitSummaryLines {
			limit = defaultMaxCommitSummaryLines
		}
		for i := 0; i < limit; i++ {
			b.WriteString("- ")
			b.WriteString(stats.CommitLines[i])
			b.WriteByte('\n')
		}
		if len(stats.CommitLines) > limit {
			fmt.Fprintf(&b, "... (%d more commits)\n", len(stats.CommitLines)-limit)
		}
	}
	if len(stats.ChangedFiles) > 0 {
		b.WriteString("Changed files:\n")
		for _, f := range stats.ChangedFiles {
			if b.Len()+len(f)+4 > defaultMaxSummaryBytes {
				b.WriteString("... (truncated)\n")
				break
			}
			b.WriteString("- ")
			b.WriteString(f)
			b.WriteByte('\n')
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// ResolveMode describes how a context node resolution was satisfied.
type ResolveMode string

const (
	ResolveFresh             ResolveMode = "fresh"
	ResolvePassThrough       ResolveMode = "pass_through"
	ResolveDeterministicSync ResolveMode = "deterministic_sync"
	ResolveAsyncCompacting   ResolveMode = "async_compacting"
	ResolveMiss              ResolveMode = "miss"
)

// DeterministicBuildFunc synchronously builds a fresh snapshot for a deterministic leaf node.
type DeterministicBuildFunc func(ctx context.Context) (Snapshot, error)

// CompactionFunc asynchronously compacts a stale snapshot with its scoped git delta.
type CompactionFunc func(ctx context.Context, prev Snapshot, delta GitDelta) (Snapshot, error)

// ResolveRequest describes one context node lookup and optional refresh/compaction hooks.
type ResolveRequest struct {
	NodeID             string
	Params             map[string]string
	ParamsHash         string
	Kind               NodeKind
	HeadSHA            string
	WatchPaths         []string
	MaxBytes           int
	StalenessOptions   StalenessOptions
	DeterministicBuild DeterministicBuildFunc
	Compact            CompactionFunc
}

// ResolveResult is the non-blocking result returned to a seat or caller.
type ResolveResult struct {
	Snapshot         Snapshot
	Delta            GitDelta
	Mode             ResolveMode
	CompactionQueued bool
	CompactionActive bool
	TriggerReason    string
	Notice           string
	Warning          string
}

// ResolverMetrics records pass-through, sync rebuild, and async compaction activity.
type ResolverMetrics struct {
	Hits                    int64
	PassThroughs            int64
	DeterministicSyncs      int64
	CompactionsQueued       int64
	CompactionsDeduplicated int64
	CompactionsSucceeded    int64
	CompactionsFailed       int64
	LastWarning             string
}

// Resolver serves cached context snapshots with incremental delta pass-through and
// single-writer async compaction.
type Resolver struct {
	store      *Store
	thresholds DeltaThresholds
	now        func() time.Time

	mu       sync.Mutex
	inflight map[string]struct{}
	metrics  ResolverMetrics
	wg       sync.WaitGroup
}

// NewResolver constructs a Resolver backed by store and thresholds.
func NewResolver(store *Store, thresholds DeltaThresholds) *Resolver {
	return &Resolver{
		store:      store,
		thresholds: thresholds.normalized(),
		now:        func() time.Time { return time.Now().UTC() },
		inflight:   make(map[string]struct{}),
	}
}

// Wait blocks until all currently queued async compaction jobs finish.
func (r *Resolver) Wait() {
	r.wg.Wait()
}

// Metrics returns a point-in-time copy of the resolver counters.
func (r *Resolver) Metrics() ResolverMetrics {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.metrics
}

// Resolve returns the latest usable snapshot paired with any incremental delta,
// triggering deterministic sync refresh or non-blocking async compaction when thresholds are exceeded.
func (r *Resolver) Resolve(ctx context.Context, req ResolveRequest) (ResolveResult, error) {
	if strings.TrimSpace(req.NodeID) == "" {
		return ResolveResult{}, errors.New("contextdag: node_id is required")
	}

	snap, found, err := r.store.Get(req.NodeID, req.ParamsHash)
	if err != nil {
		return ResolveResult{}, err
	}

	if !found {
		if req.Kind == NodeKindDeterministic && req.DeterministicBuild != nil {
			rebuilt, buildErr := req.DeterministicBuild(ctx)
			if buildErr != nil {
				return ResolveResult{}, buildErr
			}
			if req.MaxBytes > 0 && len(rebuilt.Body) > req.MaxBytes {
				return ResolveResult{}, fmt.Errorf("contextdag: deterministic node %s exceeds max_bytes (%d > %d)", req.NodeID, len(rebuilt.Body), req.MaxBytes)
			}
			saved, putErr := r.store.Put(rebuilt)
			if putErr != nil {
				return ResolveResult{}, putErr
			}
			r.recordMetric(func(m *ResolverMetrics) { m.DeterministicSyncs++ })
			return ResolveResult{
				Snapshot: saved,
				Mode:     ResolveDeterministicSync,
			}, nil
		}
		queued, active := false, false
		if req.Compact != nil {
			queued, active = r.enqueueCompaction(req, Snapshot{}, GitDelta{HeadSHA: req.HeadSHA})
		}
		return ResolveResult{
			Mode:             ResolveMiss,
			CompactionQueued: queued,
			CompactionActive: active,
		}, nil
	}

	stalenessSnap := snap
	if len(req.WatchPaths) > 0 {
		stalenessSnap.WatchPaths = req.WatchPaths
	}
	staleness, err := r.store.CheckStaleness(ctx, stalenessSnap, req.HeadSHA, req.StalenessOptions)
	if err != nil {
		return ResolveResult{}, err
	}

	if !staleness.Stale && snap.BaseSHA == req.HeadSHA {
		r.recordMetric(func(m *ResolverMetrics) { m.Hits++ })
		return ResolveResult{
			Snapshot: snap,
			Mode:     ResolveFresh,
		}, nil
	}

	watchPaths := req.WatchPaths
	if len(watchPaths) == 0 {
		watchPaths = snap.WatchPaths
	}

	delta, err := ComputeDelta(ctx, r.store.repoRoot, snap.BaseSHA, req.HeadSHA, watchPaths, r.thresholds)
	if err != nil {
		return ResolveResult{}, err
	}

	if !staleness.Stale && delta.BaseIsAncestor && delta.Stats.Files == 0 && delta.Stats.Commits == 0 {
		r.recordMetric(func(m *ResolverMetrics) { m.Hits++ })
		return ResolveResult{
			Snapshot: snap,
			Delta:    delta,
			Mode:     ResolveFresh,
		}, nil
	}

	age := r.now().Sub(snap.CreatedAt)
	exceeds, reason := r.thresholds.Exceeds(delta.Stats, age, delta.BaseIsAncestor)
	if staleness.Stale && !exceeds && delta.Stats.Files == 0 && delta.Stats.Commits == 0 {
		exceeds = true
		reason = staleness.Reason
	}
	if !exceeds {
		r.recordMetric(func(m *ResolverMetrics) { m.PassThroughs++ })
		return ResolveResult{
			Snapshot: snap,
			Delta:    delta,
			Mode:     ResolvePassThrough,
		}, nil
	}

	if req.Kind == NodeKindDeterministic && req.DeterministicBuild != nil {
		rebuilt, buildErr := req.DeterministicBuild(ctx)
		if buildErr == nil {
			if req.MaxBytes > 0 && len(rebuilt.Body) > req.MaxBytes {
				buildErr = fmt.Errorf("deterministic node %s exceeds max_bytes (%d > %d)", req.NodeID, len(rebuilt.Body), req.MaxBytes)
			} else if saved, putErr := r.store.Put(rebuilt); putErr == nil {
				r.recordMetric(func(m *ResolverMetrics) { m.DeterministicSyncs++ })
				return ResolveResult{
					Snapshot:      saved,
					Mode:          ResolveDeterministicSync,
					TriggerReason: reason,
				}, nil
			} else {
				buildErr = putErr
			}
		}
		warn := fmt.Sprintf("deterministic refresh failed (%v); serving cached snapshot with delta", buildErr)
		r.recordMetric(func(m *ResolverMetrics) {
			m.PassThroughs++
			m.LastWarning = warn
		})
		return ResolveResult{
			Snapshot:      snap,
			Delta:         delta,
			Mode:          ResolvePassThrough,
			TriggerReason: reason,
			Warning:       warn,
		}, nil
	}

	queued, active := false, false
	if req.Compact != nil {
		queued, active = r.enqueueCompaction(req, snap, delta)
	}
	notice := fmt.Sprintf("Delta exceeds compaction threshold (%s); serving cached snapshot at %s with delta while async compaction runs.", reason, shortSHA(snap.BaseSHA))
	return ResolveResult{
		Snapshot:         snap,
		Delta:            delta,
		Mode:             ResolveAsyncCompacting,
		CompactionQueued: queued,
		CompactionActive: active,
		TriggerReason:    reason,
		Notice:           notice,
	}, nil
}

func (r *Resolver) enqueueCompaction(req ResolveRequest, prev Snapshot, delta GitDelta) (queued bool, active bool) {
	key := nodeKey(req.NodeID, req.ParamsHash)

	r.mu.Lock()
	if _, exists := r.inflight[key]; exists {
		r.metrics.CompactionsDeduplicated++
		r.mu.Unlock()
		return false, true
	}
	r.inflight[key] = struct{}{}
	r.metrics.CompactionsQueued++
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer r.wg.Done()
		defer func() {
			r.mu.Lock()
			delete(r.inflight, key)
			r.mu.Unlock()
		}()

		compCtx, cancel := context.WithTimeout(context.Background(), defaultCompactionTimeout)
		defer cancel()

		compacted, err := req.Compact(compCtx, prev, delta)
		if err != nil {
			r.recordMetric(func(m *ResolverMetrics) {
				m.CompactionsFailed++
				m.LastWarning = fmt.Sprintf("async compaction failed for %s: %v", req.NodeID, err)
			})
			return
		}
		if req.MaxBytes > 0 && len(compacted.Body) > req.MaxBytes {
			r.recordMetric(func(m *ResolverMetrics) {
				m.CompactionsFailed++
				m.LastWarning = fmt.Sprintf("async compaction for %s exceeded max_bytes (%d > %d)", req.NodeID, len(compacted.Body), req.MaxBytes)
			})
			return
		}
		if compacted.NodeID == "" {
			compacted.NodeID = req.NodeID
		}
		if compacted.ParamsHash == "" {
			compacted.ParamsHash = req.ParamsHash
		}
		if compacted.Params == nil && len(req.Params) > 0 {
			compacted.Params = req.Params
		}
		if len(compacted.WatchPaths) == 0 {
			if len(req.WatchPaths) > 0 {
				compacted.WatchPaths = req.WatchPaths
			} else {
				compacted.WatchPaths = prev.WatchPaths
			}
		}
		if _, err := r.store.Put(compacted); err != nil {
			r.recordMetric(func(m *ResolverMetrics) {
				m.CompactionsFailed++
				m.LastWarning = fmt.Sprintf("async compaction store put failed for %s: %v", req.NodeID, err)
			})
			return
		}
		r.recordMetric(func(m *ResolverMetrics) {
			m.CompactionsSucceeded++
		})
	}()

	return true, true
}

func (r *Resolver) recordMetric(fn func(*ResolverMetrics)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(&r.metrics)
}
