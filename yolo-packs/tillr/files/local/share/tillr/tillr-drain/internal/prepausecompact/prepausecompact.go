package prepausecompact

import (
	"context"
	"sync"
	"time"
)

const (
	// WarmCacheWindow is the maximum age since the lane's last LLM turn for
	// its prompt cache to still be considered warm (< 4m30s).
	WarmCacheWindow = 4*time.Minute + 30*time.Second

	// MinPauseDuration is the minimum predicted pause duration (>= 5m) that
	// justifies spending one warm-cache compaction / resume-brief turn.
	MinPauseDuration = 5 * time.Minute

	// DefaultTimeout bounds one best-effort pre-pause compaction turn so a
	// slow compactor never stalls the lane indefinitely.
	DefaultTimeout = 30 * time.Second

	// EventKind is the telemetry event kind emitted when pre-pause compaction
	// triggers.
	EventKind = "drain.prepause-compact"

	StatusCompacted = "compacted"
	StatusError     = "error"

	ReasonGateWait   = "gate-wait"
	ReasonQuotaPause = "quota-pause"
	ReasonScalePause = "scale-pause"
)

// ShouldPrePauseCompact reports whether a lane with a warm prompt cache should
// run a single cheap compaction / resume-brief turn before pausing.
//
// It returns true when:
//   - alreadyCompacted is false (at most once per pause / LLM turn),
//   - lastLLMTurnAt is known and cache age (now - lastLLMTurnAt) is in [0, 4m30s),
//   - expectedPause is at least 5m.
func ShouldPrePauseCompact(lastLLMTurnAt, now time.Time, expectedPause time.Duration, alreadyCompacted bool) bool {
	if alreadyCompacted || lastLLMTurnAt.IsZero() {
		return false
	}
	age := now.Sub(lastLLMTurnAt)
	if age < 0 || age >= WarmCacheWindow {
		return false
	}
	return expectedPause >= MinPauseDuration
}

// Request describes a lane entering a predicted pause/backoff/gate-wait.
type Request struct {
	RunID         string
	ItemID        string
	LaneID        string
	SessionID     string
	Transcript    string
	Reason        string
	LastLLMTurnAt time.Time
	ExpectedPause time.Duration
	WorkDir       string
	Command       []string
}

// Receipt holds the measured result of one pre-pause compaction / resume-brief turn.
type Receipt struct {
	TokensBefore *int     `json:"tokens_before,omitempty"`
	TokensAfter  *int     `json:"tokens_after,omitempty"`
	Tokens       *int64   `json:"tokens,omitempty"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	SummaryPath  string   `json:"summary_path,omitempty"`
}

// EventPayload is the compact telemetry payload recorded for drain.prepause-compact.
type EventPayload struct {
	RunID           string   `json:"run_id"`
	ItemID          string   `json:"item_id,omitempty"`
	LaneID          string   `json:"lane_id,omitempty"`
	SessionID       string   `json:"session_id,omitempty"`
	Reason          string   `json:"reason"`
	CacheAgeMS      int64    `json:"cache_age_ms"`
	ExpectedPauseMS int64    `json:"expected_pause_ms"`
	TokensBefore    *int     `json:"tokens_before,omitempty"`
	TokensAfter     *int     `json:"tokens_after,omitempty"`
	Tokens          *int64   `json:"tokens,omitempty"`
	CostUSD         *float64 `json:"cost_usd,omitempty"`
	SummaryPath     string   `json:"summary_path,omitempty"`
	Status          string   `json:"status"`
	Error           string   `json:"error,omitempty"`
}

// CompactFunc runs one warm-cache compaction or resume-brief turn.
type CompactFunc func(ctx context.Context, req Request) (Receipt, error)

// RecordEventFunc persists one drain.prepause-compact telemetry event.
type RecordEventFunc func(ctx context.Context, payload EventPayload, at time.Time) error

// Compactor coordinates idempotent, best-effort warm-cache pre-pause compaction
// across lanes. Compaction errors are logged and recorded as telemetry but never
// fault the lane.
type Compactor struct {
	compact CompactFunc
	record  RecordEventFunc
	now     func() time.Time
	reportf func(format string, args ...any)

	mu        sync.Mutex
	compacted map[string]time.Time
}

// NewCompactor constructs a Compactor with injected execution, telemetry, clock,
// and logging hooks.
func NewCompactor(compact CompactFunc, record RecordEventFunc, now func() time.Time, reportf func(string, ...any)) *Compactor {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Compactor{
		compact:   compact,
		record:    record,
		now:       now,
		reportf:   reportf,
		compacted: make(map[string]time.Time),
	}
}

func dedupeKey(req Request) string {
	if req.RunID != "" {
		return req.RunID
	}
	if req.SessionID != "" {
		return req.SessionID
	}
	return req.ItemID
}

// AlreadyCompacted reports whether runKey has already been compacted for lastLLMTurnAt.
func (c *Compactor) AlreadyCompacted(runKey string, lastLLMTurnAt time.Time) bool {
	if c == nil || runKey == "" || lastLLMTurnAt.IsZero() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	prev, ok := c.compacted[runKey]
	return ok && prev.Equal(lastLLMTurnAt)
}

// Forget removes runKey from the idempotency map once a run completes.
func (c *Compactor) Forget(runKey string) {
	if c == nil || runKey == "" {
		return
	}
	c.mu.Lock()
	delete(c.compacted, runKey)
	c.mu.Unlock()
}

// MaybeCompact evaluates ShouldPrePauseCompact and, when eligible, runs a single
// best-effort compaction turn and records telemetry. It returns (true, receipt)
// when compaction succeeded, and (false, Receipt{}) when skipped or degraded on
// error. Errors never propagate to fault the lane.
func (c *Compactor) MaybeCompact(ctx context.Context, req Request) (bool, Receipt) {
	if c == nil || c.compact == nil {
		return false, Receipt{}
	}
	key := dedupeKey(req)
	if key == "" {
		return false, Receipt{}
	}
	now := c.now().UTC()

	c.mu.Lock()
	prev, ok := c.compacted[key]
	already := ok && prev.Equal(req.LastLLMTurnAt)
	if !ShouldPrePauseCompact(req.LastLLMTurnAt, now, req.ExpectedPause, already) {
		c.mu.Unlock()
		return false, Receipt{}
	}
	// Mark before releasing the lock so concurrent triggers for the same pause
	// are strictly idempotent (at most once per turn).
	c.compacted[key] = req.LastLLMTurnAt
	c.mu.Unlock()

	payload := EventPayload{
		RunID:           req.RunID,
		ItemID:          req.ItemID,
		LaneID:          req.LaneID,
		SessionID:       req.SessionID,
		Reason:          req.Reason,
		CacheAgeMS:      now.Sub(req.LastLLMTurnAt).Milliseconds(),
		ExpectedPauseMS: req.ExpectedPause.Milliseconds(),
	}

	receipt, err := c.compact(ctx, req)
	if err != nil {
		payload.Status = StatusError
		payload.Error = err.Error()
		if c.reportf != nil {
			c.reportf("loop: pre-pause compact %s (%s) skipped on error: %v\n", key, req.Reason, err)
		}
		if c.record != nil {
			if recErr := c.record(ctx, payload, now); recErr != nil && c.reportf != nil {
				c.reportf("loop: pre-pause compact telemetry for %s failed: %v\n", key, recErr)
			}
		}
		return false, Receipt{}
	}

	payload.Status = StatusCompacted
	payload.TokensBefore = receipt.TokensBefore
	payload.TokensAfter = receipt.TokensAfter
	payload.Tokens = receipt.Tokens
	payload.CostUSD = receipt.CostUSD
	payload.SummaryPath = receipt.SummaryPath

	if c.reportf != nil {
		if receipt.TokensBefore != nil && receipt.TokensAfter != nil {
			c.reportf("loop: pre-pause compact %s (%s): %d -> %d tokens\n", key, req.Reason, *receipt.TokensBefore, *receipt.TokensAfter)
		} else {
			c.reportf("loop: pre-pause compact %s (%s): brief recorded\n", key, req.Reason)
		}
	}
	if c.record != nil {
		if recErr := c.record(ctx, payload, now); recErr != nil && c.reportf != nil {
			c.reportf("loop: pre-pause compact telemetry for %s failed: %v\n", key, recErr)
		}
	}
	return true, receipt
}
