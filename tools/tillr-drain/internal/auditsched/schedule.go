package auditsched

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// DefaultLoopID is the loop configuration ID scheduled by this package.
	DefaultLoopID = "bug-class-audit"

	// DefaultActor is the actor recorded when closing scheduled audit cycles.
	DefaultActor = "tillr-drain"

	// DefaultRetryDelay is the wait before retrying after a non-blocking error.
	DefaultRetryDelay = 5 * time.Minute
)

// DefaultConfigRelPath is the repository-relative path to the bug-class-audit config.
var DefaultConfigRelPath = filepath.Join("config", "tillr", "loops", "bug-class-audit.json")

// RunFunc runs one bug-class-audit pass against a writable store.
type RunFunc func(ctx context.Context, s *store.Store, cfg loops.Config, input *loops.ScanInput, actor string, now time.Time) (loops.AuditRunResult, error)

// StepResult describes the outcome of one scheduler evaluation step.
type StepResult struct {
	Ran           bool
	SkipReason    string
	TriggerReason string
	NextDelay     time.Duration
	CycleID       string
	BriefsEmitted int
}

// Scheduler evaluates bug-class-audit schedule triggers and invokes
// loops.RunBugClassAudit when either trigger.interval or trigger.every_landings
// has elapsed since the latest closed cycle.
type Scheduler struct {
	root       string
	storePath  string
	configPath string
	now        func() time.Time
	actor      string
	runFn      RunFunc
}

// Option configures a Scheduler.
type Option func(*Scheduler)

// WithConfigPath overrides the loop config path (default: <root>/config/tillr/loops/bug-class-audit.json).
func WithConfigPath(path string) Option {
	return func(s *Scheduler) {
		s.configPath = path
	}
}

// WithActor overrides the actor name recorded when closing a scheduled cycle.
func WithActor(actor string) Option {
	return func(s *Scheduler) {
		if actor != "" {
			s.actor = actor
		}
	}
}

// WithRunFunc overrides the audit runner (default: loops.RunBugClassAudit).
func WithRunFunc(fn RunFunc) Option {
	return func(s *Scheduler) {
		if fn != nil {
			s.runFn = fn
		}
	}
}

// New constructs a Scheduler for the given repository root and store path.
func New(root, storePath string, now func() time.Time, opts ...Option) *Scheduler {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	cfgPath := ""
	if root != "" {
		cfgPath = filepath.Join(root, DefaultConfigRelPath)
	}
	s := &Scheduler{
		root:       root,
		storePath:  storePath,
		configPath: cfgPath,
		now:        now,
		actor:      DefaultActor,
		runFn:      loops.RunBugClassAudit,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Step checks whether bug-class-audit is due and, if so, runs loops.RunBugClassAudit.
// Missing config files skip cleanly with no error. Errors from loading config,
// reading the store, or running the audit are returned alongside a positive
// NextDelay so callers can log and continue without blocking lane dispatch.
func (s *Scheduler) Step(ctx context.Context) (StepResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.configPath == "" {
		return StepResult{SkipReason: "config-missing"}, nil
	}
	if s.storePath == "" {
		return StepResult{SkipReason: "store-missing"}, nil
	}

	cfg, err := loops.LoadConfig(s.configPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return StepResult{SkipReason: "config-missing"}, nil
		}
		return StepResult{NextDelay: DefaultRetryDelay}, fmt.Errorf("auditsched: loading config: %w", err)
	}
	if cfg.Trigger.Type != "schedule" {
		return StepResult{SkipReason: "not-scheduled"}, nil
	}

	var interval time.Duration
	if cfg.Trigger.Interval != "" {
		interval, err = time.ParseDuration(cfg.Trigger.Interval)
		if err != nil {
			return StepResult{NextDelay: DefaultRetryDelay}, fmt.Errorf("auditsched: invalid trigger.interval %q: %w", cfg.Trigger.Interval, err)
		}
	}
	everyLandings := cfg.Trigger.EveryLandings
	if interval <= 0 && everyLandings <= 0 {
		return StepResult{SkipReason: "no-trigger-thresholds"}, nil
	}

	now := s.now().UTC()
	lastClosedAt, landingsSince, err := readScheduleState(ctx, s.storePath, cfg.ID)
	if err != nil {
		return StepResult{NextDelay: DefaultRetryDelay}, err
	}

	triggerReason, due := EvaluateTrigger(now, lastClosedAt, landingsSince, interval, everyLandings)
	if !due {
		return StepResult{
			SkipReason: "threshold-not-elapsed",
			NextDelay:  nextCheckDelay(now, lastClosedAt, interval),
		}, nil
	}

	ws, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return StepResult{NextDelay: DefaultRetryDelay}, fmt.Errorf("auditsched: opening store for audit: %w", err)
	}
	defer ws.Close()

	runRes, err := s.runFn(ctx, ws, cfg, nil, s.actor, now)
	if err != nil {
		return StepResult{NextDelay: DefaultRetryDelay}, fmt.Errorf("auditsched: running %s: %w", cfg.ID, err)
	}

	return StepResult{
		Ran:           true,
		TriggerReason: triggerReason,
		NextDelay:     interval,
		CycleID:       runRes.Cycle.CycleID,
		BriefsEmitted: len(runRes.EmitResult.Emitted),
	}, nil
}

// EvaluateTrigger reports whether either the time-interval or landing-count
// threshold has elapsed since lastClosedAtMilli.
func EvaluateTrigger(now time.Time, lastClosedAtMilli int64, landingsSince int, interval time.Duration, everyLandings int) (reason string, due bool) {
	if interval > 0 && (lastClosedAtMilli <= 0 || now.Sub(time.UnixMilli(lastClosedAtMilli)) >= interval) {
		return "interval", true
	}
	if everyLandings > 0 && landingsSince >= everyLandings {
		return "every_landings", true
	}
	return "", false
}

func nextCheckDelay(now time.Time, lastClosedAtMilli int64, interval time.Duration) time.Duration {
	if interval <= 0 || lastClosedAtMilli <= 0 {
		return 0
	}
	rem := interval - now.Sub(time.UnixMilli(lastClosedAtMilli))
	if rem < time.Second {
		return time.Second
	}
	return rem
}

func readScheduleState(ctx context.Context, storePath, loopID string) (lastClosedAtMilli int64, landingsSince int, err error) {
	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return 0, 0, fmt.Errorf("auditsched: opening store read-only: %w", err)
	}
	defer rs.Close()

	err = rs.ReadTx(ctx, func(r *store.Reader) error {
		if tableExists(r, "audit_cycles") {
			if qerr := r.QueryRow(
				`SELECT COALESCE(MAX(closed_at), 0) FROM audit_cycles WHERE loop_id = ? AND state = ?`,
				loopID, loops.CycleStateClosed,
			).Scan(&lastClosedAtMilli); qerr != nil {
				return fmt.Errorf("auditsched: reading latest closed cycle: %w", qerr)
			}
		}

		if tableExists(r, "landings") {
			if lastClosedAtMilli <= 0 {
				if qerr := r.QueryRow(`SELECT COUNT(*) FROM landings WHERE result = 'landed'`).Scan(&landingsSince); qerr != nil {
					return fmt.Errorf("auditsched: counting landings: %w", qerr)
				}
			} else if tableExists(r, "events") {
				if qerr := r.QueryRow(
					`SELECT COUNT(*) FROM landings l JOIN events e ON e.seq = l.event_seq WHERE l.result = 'landed' AND e.ts > ?`,
					lastClosedAtMilli,
				).Scan(&landingsSince); qerr != nil {
					return fmt.Errorf("auditsched: counting landings since %d: %w", lastClosedAtMilli, qerr)
				}
			}
		}
		return nil
	})
	return lastClosedAtMilli, landingsSince, err
}

func tableExists(r *store.Reader, name string) bool {
	var count int
	err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&count)
	return err == nil && count > 0
}
