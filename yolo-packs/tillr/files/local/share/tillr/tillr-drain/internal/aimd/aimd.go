package aimd

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
)

// State classifies the current local host/queue congestion regime.
type State string

const (
	StateHeadroom  State = "headroom"
	StateHold      State = "hold"
	StateCongested State = "congested"
)

const (
	DefaultMinLanes       = 2
	DefaultDecreaseFactor = 0.75
	DefaultCooldown       = 30 * time.Second

	// CPU oversubscription (2x-10x) affects individual task latency, not aggregate
	// throughput, so CPU PSI thresholds stay permissive while memory and I/O PSI
	// rails stay protective against thrashing (Operating Ruling 3.8).
	DefaultHeadroomCPUPSI    = 85.0
	DefaultHeadroomMemPSI    = 5.0
	DefaultHeadroomIOPSI     = 5.0
	DefaultHeadroomQueueWait = 15 * time.Second
	DefaultHeadroomStretch   = 1.5

	DefaultCongestedCPUPSI    = 92.0
	DefaultCongestedMemPSI    = 15.0
	DefaultCongestedIOPSI     = 15.0
	DefaultCongestedQueueWait = 60 * time.Second
	DefaultCongestedStretch   = 3.0
	DefaultCongestedTTLMisses = 3

	// MinimumCPUSampleMS prevents tiny CPU measurements from producing extreme,
	// noisy wall/CPU ratios that can misclassify otherwise healthy hosts.
	MinimumCPUSampleMS int64 = 1_000
)

// Config tunes the decentralized AIMD lane controller thresholds and pacing.
// Zero fields fall back to their Default* values.
type Config struct {
	MinLanes       int
	DecreaseFactor float64
	Cooldown       time.Duration

	HeadroomCPUPSI    float64
	HeadroomMemPSI    float64
	HeadroomIOPSI     float64
	HeadroomQueueWait time.Duration
	HeadroomStretch   float64

	CongestedCPUPSI    float64
	CongestedMemPSI    float64
	CongestedIOPSI     float64
	CongestedQueueWait time.Duration
	CongestedStretch   float64
	CongestedTTLMisses int
}

// DefaultConfig returns the Operating Ruling 3.8 AIMD defaults.
func DefaultConfig() Config {
	return Config{
		MinLanes:           DefaultMinLanes,
		DecreaseFactor:     DefaultDecreaseFactor,
		Cooldown:           DefaultCooldown,
		HeadroomCPUPSI:     DefaultHeadroomCPUPSI,
		HeadroomMemPSI:     DefaultHeadroomMemPSI,
		HeadroomIOPSI:      DefaultHeadroomIOPSI,
		HeadroomQueueWait:  DefaultHeadroomQueueWait,
		HeadroomStretch:    DefaultHeadroomStretch,
		CongestedCPUPSI:    DefaultCongestedCPUPSI,
		CongestedMemPSI:    DefaultCongestedMemPSI,
		CongestedIOPSI:     DefaultCongestedIOPSI,
		CongestedQueueWait: DefaultCongestedQueueWait,
		CongestedStretch:   DefaultCongestedStretch,
		CongestedTTLMisses: DefaultCongestedTTLMisses,
	}
}

func (c Config) withDefaults() Config {
	def := DefaultConfig()
	if c.MinLanes <= 0 {
		c.MinLanes = def.MinLanes
	}
	if c.DecreaseFactor <= 0 || c.DecreaseFactor >= 1 {
		c.DecreaseFactor = def.DecreaseFactor
	}
	if c.Cooldown <= 0 {
		c.Cooldown = def.Cooldown
	}
	if c.HeadroomCPUPSI <= 0 {
		c.HeadroomCPUPSI = def.HeadroomCPUPSI
	}
	if c.HeadroomMemPSI <= 0 {
		c.HeadroomMemPSI = def.HeadroomMemPSI
	}
	if c.HeadroomIOPSI <= 0 {
		c.HeadroomIOPSI = def.HeadroomIOPSI
	}
	if c.HeadroomQueueWait <= 0 {
		c.HeadroomQueueWait = def.HeadroomQueueWait
	}
	if c.HeadroomStretch <= 0 {
		c.HeadroomStretch = def.HeadroomStretch
	}
	if c.CongestedCPUPSI <= 0 {
		c.CongestedCPUPSI = def.CongestedCPUPSI
	}
	if c.CongestedMemPSI <= 0 {
		c.CongestedMemPSI = def.CongestedMemPSI
	}
	if c.CongestedIOPSI <= 0 {
		c.CongestedIOPSI = def.CongestedIOPSI
	}
	if c.CongestedQueueWait <= 0 {
		c.CongestedQueueWait = def.CongestedQueueWait
	}
	if c.CongestedStretch <= 0 {
		c.CongestedStretch = def.CongestedStretch
	}
	if c.CongestedTTLMisses <= 0 {
		c.CongestedTTLMisses = def.CongestedTTLMisses
	}
	return c
}

// WallCPUStretch derives wall/CPU stretch from millisecond measurements. Samples
// below MinimumCPUSampleMS are too small to produce a reliable ratio.
func WallCPUStretch(wallMS, totalCPUMS int64) (float64, bool) {
	if wallMS <= 0 || totalCPUMS < MinimumCPUSampleMS {
		return 0, false
	}
	return float64(wallMS) / float64(totalCPUMS), true
}

// Signals are the local host and queue measurements fed into each AIMD update.
type Signals struct {
	PSIAvailable         bool
	CPUPSIAvg60          float64
	MemPSIAvg60          float64
	IOPSIAvg60           float64
	WallCPUStretch       float64
	GateQueueWaitP50     time.Duration
	PromptCacheTTLMisses int
}

// Decision describes the outcome of one Controller.Update evaluation.
type Decision struct {
	PrevTarget   int
	Target       int
	MaxLanes     int
	PrevState    State
	State        State
	Changed      bool
	StateChanged bool
	Reason       string
}

// Controller regulates one jail's ordinary lane concurrency using purely local
// delay-based AIMD (Operating Ruling 3.8).
type Controller struct {
	mu           sync.Mutex
	cfg          Config
	initialized  bool
	target       int
	maxLanes     int
	state        State
	lastAdjustAt time.Time
}

// NewController returns a Controller configured with cfg (defaulting any zero
// fields). Its initial target adopts the first maxLanes passed to Update.
func NewController(cfg Config) *Controller {
	return &Controller{
		cfg:   cfg.withDefaults(),
		state: StateHeadroom,
	}
}

// NewControllerWithTarget returns a Controller pre-seeded with initialTarget
// bounded to [min(MinLanes, maxLanes), maxLanes].
func NewControllerWithTarget(cfg Config, initialTarget, maxLanes int) *Controller {
	c := NewController(cfg)
	if maxLanes < 0 {
		maxLanes = 0
	}
	floor := min(c.cfg.MinLanes, maxLanes)
	target := initialTarget
	if target < floor {
		target = floor
	}
	if target > maxLanes {
		target = maxLanes
	}
	c.initialized = true
	c.target = target
	c.maxLanes = maxLanes
	return c
}

// Target returns the controller's current effective lane target (0 before the
// first Update unless constructed with NewControllerWithTarget).
func (c *Controller) Target() int {
	return c.TargetOr(0)
}

// TargetOr returns fallback before initialization, preserving zero as a valid target.
func (c *Controller) TargetOr(fallback int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.initialized {
		return fallback
	}
	return c.target
}

// State returns the controller's last classified congestion state.
func (c *Controller) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *Controller) hasPSICorroboration(sig Signals) bool {
	return sig.CPUPSIAvg60 >= c.cfg.HeadroomCPUPSI ||
		sig.MemPSIAvg60 >= c.cfg.HeadroomMemPSI ||
		sig.IOPSIAvg60 >= c.cfg.HeadroomIOPSI
}

func (c *Controller) acceptsWallCPUStretch(sig Signals) bool {
	return !sig.PSIAvailable || c.hasPSICorroboration(sig)
}

// Classify maps local signals to headroom, hold (hysteresis), or congested,
// returning a concise human-readable reason string.
func (c *Controller) Classify(sig Signals) (State, string) {
	cfg := c.cfg
	var congested []string
	if sig.CPUPSIAvg60 >= cfg.CongestedCPUPSI {
		congested = append(congested, fmt.Sprintf("cpu_psi=%.1f%%>=%.0f%%", sig.CPUPSIAvg60, cfg.CongestedCPUPSI))
	}
	if sig.MemPSIAvg60 >= cfg.CongestedMemPSI {
		congested = append(congested, fmt.Sprintf("mem_psi=%.1f%%>=%.0f%%", sig.MemPSIAvg60, cfg.CongestedMemPSI))
	}
	if sig.IOPSIAvg60 >= cfg.CongestedIOPSI {
		congested = append(congested, fmt.Sprintf("io_psi=%.1f%%>=%.0f%%", sig.IOPSIAvg60, cfg.CongestedIOPSI))
	}
	if sig.GateQueueWaitP50 >= cfg.CongestedQueueWait {
		congested = append(congested, fmt.Sprintf("gate_wait=%s>=%s", sig.GateQueueWaitP50.Round(time.Second), cfg.CongestedQueueWait))
	}
	if sig.WallCPUStretch >= cfg.CongestedStretch && c.acceptsWallCPUStretch(sig) {
		reason := "PSI unavailable"
		if sig.PSIAvailable {
			reason = "PSI corroborated"
		}
		congested = append(congested, fmt.Sprintf("wall_cpu_stretch=%.2fx>=%.1fx (%s)", sig.WallCPUStretch, cfg.CongestedStretch, reason))
	}
	if sig.PromptCacheTTLMisses >= cfg.CongestedTTLMisses {
		congested = append(congested, fmt.Sprintf("ttl_misses=%d>=%d", sig.PromptCacheTTLMisses, cfg.CongestedTTLMisses))
	}
	if len(congested) > 0 {
		return StateCongested, strings.Join(congested, ", ")
	}

	var hold []string
	if sig.CPUPSIAvg60 >= cfg.HeadroomCPUPSI {
		hold = append(hold, fmt.Sprintf("cpu_psi=%.1f%%", sig.CPUPSIAvg60))
	}
	if sig.MemPSIAvg60 >= cfg.HeadroomMemPSI {
		hold = append(hold, fmt.Sprintf("mem_psi=%.1f%%", sig.MemPSIAvg60))
	}
	if sig.IOPSIAvg60 >= cfg.HeadroomIOPSI {
		hold = append(hold, fmt.Sprintf("io_psi=%.1f%%", sig.IOPSIAvg60))
	}
	if sig.GateQueueWaitP50 >= cfg.HeadroomQueueWait {
		hold = append(hold, fmt.Sprintf("gate_wait=%s", sig.GateQueueWaitP50.Round(time.Second)))
	}
	if sig.WallCPUStretch >= cfg.HeadroomStretch && c.acceptsWallCPUStretch(sig) {
		hold = append(hold, fmt.Sprintf("wall_cpu_stretch=%.2fx", sig.WallCPUStretch))
	}
	if sig.PromptCacheTTLMisses > 0 {
		hold = append(hold, fmt.Sprintf("ttl_misses=%d", sig.PromptCacheTTLMisses))
	}
	if len(hold) > 0 {
		return StateHold, strings.Join(hold, ", ")
	}

	return StateHeadroom, fmt.Sprintf("cpu_psi=%.1f%% mem_psi=%.1f%% io_psi=%.1f%% gate_wait=%s stretch=%.2fx ttl_misses=0",
		sig.CPUPSIAvg60, sig.MemPSIAvg60, sig.IOPSIAvg60, sig.GateQueueWaitP50.Round(time.Second), sig.WallCPUStretch)
}

// Update evaluates sig at timestamp now against the configured ceiling maxLanes
// and returns the resulting AIMD decision.
func (c *Controller) Update(now time.Time, maxLanes int, sig Signals) Decision {
	return c.UpdateWithFloor(now, c.cfg.MinLanes, maxLanes, sig)
}

// UpdateWithFloor uses the live floor in place of the configured default without
// resetting congestion state or cooldown. Zero is a valid floor.
func (c *Controller) UpdateWithFloor(now time.Time, minLanes, maxLanes int, sig Signals) Decision {
	c.mu.Lock()
	defer c.mu.Unlock()

	maxLanes = max(0, maxLanes)
	floor := min(max(0, minLanes), maxLanes)

	if !c.initialized {
		c.target = maxLanes
		c.maxLanes = maxLanes
		c.initialized = true
	}

	prevTarget := c.target
	prevState := c.state

	// Track dynamic ceiling changes from --lanes / ordinary_lanes.
	if maxLanes != c.maxLanes {
		if c.target > maxLanes {
			c.target = maxLanes
		} else if maxLanes > c.maxLanes && c.state == StateHeadroom && c.target == c.maxLanes {
			c.target = maxLanes
		}
		c.maxLanes = maxLanes
	}

	newState, reason := c.Classify(sig)
	cooldownElapsed := c.lastAdjustAt.IsZero() || now.Sub(c.lastAdjustAt) >= c.cfg.Cooldown

	if cooldownElapsed {
		switch newState {
		case StateCongested:
			if c.target > floor {
				next := int(math.Floor(float64(c.target) * c.cfg.DecreaseFactor))
				if next >= c.target {
					next = c.target - 1
				}
				if next < floor {
					next = floor
				}
				c.target = next
				c.lastAdjustAt = now
			}
		case StateHeadroom:
			if c.target < maxLanes {
				c.target++
				if c.target > maxLanes {
					c.target = maxLanes
				}
				c.lastAdjustAt = now
			}
		case StateHold:
			// Hysteresis band: hold steady to prevent oscillation.
		}
	}

	// Enforce hard [floor, maxLanes] bounds.
	if c.target < floor {
		c.target = floor
	}
	if c.target > maxLanes {
		c.target = maxLanes
	}
	c.state = newState

	return Decision{
		PrevTarget:   prevTarget,
		Target:       c.target,
		MaxLanes:     maxLanes,
		PrevState:    prevState,
		State:        c.state,
		Changed:      c.target != prevTarget,
		StateChanged: c.state != prevState,
		Reason:       reason,
	}
}
