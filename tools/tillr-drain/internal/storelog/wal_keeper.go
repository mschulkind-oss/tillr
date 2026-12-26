package storelog

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// CheckpointNotRestartedKind records a checkpoint cycle that ended
// log.not-restarted (neither restarted nor skipped for WriterBusy/PinBusy).
// A checkpoint that restarts the log appends nothing new and resets the loop's
// consecutive-cycle count.
const CheckpointNotRestartedKind = "drain.checkpoint-not-restarted"

func init() {
	if err := event.Register(CheckpointNotRestartedKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// CheckpointNotRestartedFact is the payload of a CheckpointNotRestartedKind event. The last
// four fields name this process's reads that were in the missed cycle's way
// (docs/reference/store-checkpoint-restart.md, section 3): whether a read outlasted the cycle's
// read-fence budget, how many top-level reads began during the cycle, those reads by call
// site, and the reads still open by call site. A missed cycle with no timeout, no reads begun
// and no read open was held back by a reader outside this process.
type CheckpointNotRestartedFact struct {
	LogFrames         int                   `json:"log_frames"`
	LogBytes          int64                 `json:"log_bytes"`
	ConsecutiveCycles int                   `json:"consecutive_cycles"`
	SessionID         string                `json:"session_id,omitempty"`
	FenceTimedOut     bool                  `json:"fence_timed_out"`
	ReadStartsTotal   int                   `json:"read_starts_total"`
	ReadStarts        []store.ReadStartSite `json:"read_starts"`
	OpenReads         []store.OpenReadSite  `json:"open_reads"`
}

// CheckpointInterval is how often a running Loop's heartbeat checkpoints the store.
const CheckpointInterval = time.Minute

// CheckpointAllowance is how far ahead the heartbeat just before a checkpoint announces the
// next pass.
const CheckpointAllowance = 30 * time.Second

// LogReportFrames is the write-ahead log length, in frames since the last restart (about
// 64 MiB at the store's 4 KiB page size), past which a Loop whose checkpoint cycles keep
// missing the log's restart reports it, and again each time the frame count doubles.
const LogReportFrames = 16384

// WALReadFenceWait gives in-flight planner and poll reads time to finish before a heartbeat's
// checkpoint starts. It is deliberately longer than a normal pass-plans transaction but
// still bounds a defective reader.
const WALReadFenceWait = 5 * time.Second

type walReadFence struct {
	mu            sync.Mutex
	readers       int
	writerPending bool
	writerActive  bool
	changed       chan struct{}
}

var walReadFences sync.Map

func walReadFenceFor(path string) *walReadFence {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	fence, _ := walReadFences.LoadOrStore(filepath.Clean(path), &walReadFence{changed: make(chan struct{})})
	return fence.(*walReadFence)
}

func (f *walReadFence) signal() {
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *walReadFence) acquireReader(ctx context.Context) (func(), error) {
	for {
		f.mu.Lock()
		if !f.writerPending && !f.writerActive {
			f.readers++
			f.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					f.mu.Lock()
					f.readers--
					f.signal()
					f.mu.Unlock()
				})
			}, nil
		}
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (f *walReadFence) acquireWriter(ctx context.Context) (func(), error) {
	for {
		f.mu.Lock()
		if !f.writerPending && !f.writerActive {
			f.writerPending = true
			f.signal()
			f.mu.Unlock()
			break
		}
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	timer := time.NewTimer(WALReadFenceWait)
	defer timer.Stop()
	for {
		f.mu.Lock()
		if f.readers == 0 || ctx.Err() != nil {
			cancelled := ctx.Err() != nil
			f.writerPending = false
			if cancelled {
				f.signal()
				f.mu.Unlock()
				return nil, ctx.Err()
			}
			f.writerActive = true
			f.signal()
			f.mu.Unlock()
			break
		}
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			f.mu.Lock()
			f.writerPending = false
			f.signal()
			f.mu.Unlock()
			return nil, ctx.Err()
		case <-timer.C:
			// A stuck reader must not hold the heartbeat forever. Let SQLite's own
			// checkpoint fence make its bounded attempt, while this fence keeps new
			// planner and poll readers behind the checkpoint.
			f.mu.Lock()
			if f.writerPending {
				f.writerPending = false
				f.writerActive = true
				f.signal()
			}
			f.mu.Unlock()
			goto acquired
		}
	}

acquired:
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			f.writerActive = false
			f.signal()
			f.mu.Unlock()
		})
	}, nil
}

// ReadWALFenced lets an in-flight planner or poll read finish before a checkpoint.
// Once a checkpoint requests the fence, new reads wait until the cycle ends.
func ReadWALFenced(ctx context.Context, path string, read func() error) error {
	if path == "" {
		return read()
	}
	release, err := walReadFenceFor(path).acquireReader(ctx)
	if err != nil {
		return err
	}
	defer release()
	return read()
}

// OpenWALKeeper takes checkpoint ownership of the store at path.
func OpenWALKeeper(ctx context.Context, path string) (*store.CheckpointOwner, error) {
	return store.CreateAndOwnCheckpoints(ctx, path)
}

// CheckpointRetryDelay answers how long CheckpointIfDue waits before retrying after
// notRestarted consecutive log.not-restarted cycles: 0 after the first miss so the next
// heartbeat tries again at once, and then exponential backoff (2s, 4s, 8s, 16s, 32s)
// capped at CheckpointInterval while misses repeat.
func CheckpointRetryDelay(notRestarted int, passInterval time.Duration) time.Duration {
	if notRestarted <= 1 {
		return 0
	}
	delay := passInterval
	for i := 1; i < notRestarted; i++ {
		if delay >= CheckpointInterval/2 {
			return CheckpointInterval
		}
		delay *= 2
	}
	return min(delay, CheckpointInterval)
}

// CheckpointDue reports whether a checkpoint cycle should run at now.
func CheckpointDue(hasKeeper, restartPending bool, lastCheckpoint time.Time, retryWait time.Duration, now time.Time) bool {
	if !hasKeeper {
		return false
	}
	if !restartPending {
		return now.Sub(lastCheckpoint) >= CheckpointInterval
	}
	return retryWait <= 0 || now.Sub(lastCheckpoint) >= retryWait
}

// RecordCheckpoint computes the updated checkpoint tracking state after one cycle.
func RecordCheckpoint(now time.Time, c store.Checkpointed, notRestarted int, passInterval time.Duration) (lastCheckpoint time.Time, restartPending bool, nextNotRestarted int, retryWait time.Duration, consecutive int) {
	lastCheckpoint, restartPending = now, !c.Restarted
	switch {
	case c.Restarted:
		return lastCheckpoint, restartPending, 0, 0, 0
	case c.WriterBusy || c.PinBusy:
		return lastCheckpoint, restartPending, notRestarted, 0, 0
	default:
		nextNotRestarted = notRestarted + 1
		retryWait = CheckpointRetryDelay(nextNotRestarted, passInterval)
		return lastCheckpoint, restartPending, nextNotRestarted, retryWait, nextNotRestarted
	}
}

// CheckpointParams supplies the state accessors and callbacks for CheckpointIfDue.
// WaitClaimGate, when set, must return nil once the cycle may start; a non-nil answer (the
// context ended, or the owner stopped waiting) ends the cycle without running it.
type CheckpointParams struct {
	Owner          *store.CheckpointOwner
	FencePath      string
	Due            bool
	Now            time.Time
	WaitClaimGate  func(ctx context.Context) error
	RefreshSession func(ctx context.Context, next time.Time) error
	// RefreshBusy, when set, receives a RefreshSession error that is SQLite's busy answer
	// (store.IsBusy) and how long the refresh waited; the cycle is then not run this tick
	// and CheckpointIfDue answers nil. When nil, a busy refresh is returned like any other.
	RefreshBusy         func(err error, waited time.Duration)
	BeforeCheckpoint    func()
	AfterCheckpoint     func(store.Checkpointed)
	ReportTruncateError func(error)
	RecordState         func(now time.Time, c store.Checkpointed) int
	RecordMissed        func(ctx context.Context, c store.Checkpointed, consecutive int, at time.Time)
	Report              func(c store.Checkpointed)
}

// CheckpointIfDue runs one checkpoint cycle when due, using callbacks for
// claim-gate waiting, session refresh, state recording, and reporting.
func CheckpointIfDue(ctx context.Context, p CheckpointParams) error {
	if !p.Due || p.Owner == nil {
		return nil
	}
	if p.WaitClaimGate != nil {
		if err := p.WaitClaimGate(ctx); err != nil {
			return err
		}
	}
	if p.FencePath != "" {
		release, err := walReadFenceFor(p.FencePath).acquireWriter(ctx)
		if err != nil {
			return err
		}
		defer release()
	}
	if p.RefreshSession != nil {
		// A refresh that meets another connection's write lock is the same liveness write
		// the heartbeat's beat makes, and is treated as that beat is: reported, not a fault.
		// The cycle stays due, so the next heartbeat runs it.
		start := time.Now()
		if err := p.RefreshSession(ctx, p.Now.Add(CheckpointAllowance)); err != nil {
			if p.RefreshBusy != nil && store.IsBusy(err) && ctx.Err() == nil {
				p.RefreshBusy(err, time.Since(start))
				return nil
			}
			return err
		}
	}
	if p.BeforeCheckpoint != nil {
		p.BeforeCheckpoint()
	}
	var c store.Checkpointed
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		c, err = p.Owner.Checkpoint(ctx)
		if err != nil {
			return err
		}
		truncated, truncateErr := p.Owner.TruncateOwnedLog(ctx)
		if truncateErr != nil {
			if p.ReportTruncateError != nil {
				p.ReportTruncateError(truncateErr)
			}
		} else if truncated.TruncateAttempted {
			c.TruncateAttempted, c.TruncateBusy = true, truncated.TruncateBusy
			c.TruncateBefore, c.Truncated, c.LogBytes = truncated.TruncateBefore, truncated.Truncated, truncated.LogBytes
		}
		if p.AfterCheckpoint != nil {
			p.AfterCheckpoint(c)
		}
		// A missed restart with no in-process read in the way usually means a writer
		// committed between the bulk checkpoint and the restart probe. The owner has
		// already fenced its reads, so one immediate second cycle is the same bounded
		// operation rather than another heartbeat a minute later. Fence timeouts and
		// explicit SQLite busy answers remain visible to the caller and normal backoff.
		if c.Restarted || c.WriterBusy || c.PinBusy || c.FenceTimedOut || len(c.OpenReads) != 0 {
			break
		}
	}
	var consecutive int
	if p.RecordState != nil {
		consecutive = p.RecordState(p.Now, c)
	}
	if consecutive > 0 && p.RecordMissed != nil {
		p.RecordMissed(ctx, c, consecutive, p.Now.UTC())
	}
	if p.Report != nil {
		p.Report(c)
	}
	return nil
}

// CheckpointNotRestartedFactOf is the payload recorded for missed cycle c. The read lists
// are always arrays, empty when the cycle named no read.
func CheckpointNotRestartedFactOf(c store.Checkpointed, consecutive int, sessionID string) CheckpointNotRestartedFact {
	fact := CheckpointNotRestartedFact{
		LogFrames:         c.LogFrames,
		LogBytes:          c.LogBytes,
		ConsecutiveCycles: consecutive,
		SessionID:         sessionID,
		FenceTimedOut:     c.FenceTimedOut,
		ReadStartsTotal:   c.ReadStartsTotal,
		ReadStarts:        c.ReadStarts,
		OpenReads:         c.OpenReads,
	}
	if fact.ReadStarts == nil {
		fact.ReadStarts = []store.ReadStartSite{}
	}
	if fact.OpenReads == nil {
		fact.OpenReads = []store.OpenReadSite{}
	}
	return fact
}

// RecordCheckpointNotRestarted appends one CheckpointNotRestartedKind event for a
// checkpoint cycle that ended log.not-restarted. A failed write is logged and never
// faults the loop.
func RecordCheckpointNotRestarted(ctx context.Context, storePath string, initialized bool, sessionOptions []store.OpenOption, sessionID string, c store.Checkpointed, consecutive int, at time.Time, reportf func(string, ...any)) {
	id := sessionID
	if id == "" {
		id = "loop"
	}
	body, err := json.Marshal(CheckpointNotRestartedFactOf(c, consecutive, id))
	if err != nil {
		if ctx.Err() == nil && reportf != nil {
			reportf("loop: the missed checkpoint restart was not recorded: %v\n", err)
		}
		return
	}
	s, err := store.Open(ctx, storePath, !initialized, sessionOptions...)
	if err != nil {
		if ctx.Err() == nil && reportf != nil {
			reportf("loop: the missed checkpoint restart was not recorded: %v\n", err)
		}
		return
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		tx.SuppressNotify()
		_, err := tx.Append(event.Event{
			Kind:       CheckpointNotRestartedKind,
			ObjectType: "session",
			ObjectID:   &id,
			Payload:    body,
			At:         at,
		})
		return err
	})
	if closeErr := s.Close(); err == nil {
		err = closeErr
	}
	if err != nil && ctx.Err() == nil && reportf != nil {
		reportf("loop: the missed checkpoint restart was not recorded: %v\n", err)
	}
}

// ReportCheckpoint reports one checkpoint cycle's outcome and returns the updated
// missedRestarts and reportedLogFrames counters.
func ReportCheckpoint(c store.Checkpointed, missedRestarts, reportedLogFrames int, reportf func(string, ...any)) (int, int) {
	if c.TruncateAttempted && reportf != nil {
		outcome := "not-truncated"
		if c.Truncated {
			outcome = "truncated"
		}
		reportf("loop: size-gated WAL TRUNCATE %s (before %d bytes, after %d bytes; busy=%t)\n", outcome, c.TruncateBefore, c.LogBytes, c.TruncateBusy)
	}
	switch {
	case c.Restarted:
		if missedRestarts > 0 && reportf != nil {
			reportf("loop: the write-ahead log restarted after %d missed checkpoint cycles (log file %d bytes)\n", missedRestarts, c.LogBytes)
		}
		return 0, 0
	case c.WriterBusy:
		if reportf != nil {
			reportf("loop: the checkpoint's own write waited out SQLite's busy timeout behind another writer (TILLR_SQLITE_TRACE=1 names it); the cycle is skipped and tried again at the next heartbeat\n")
		}
	case c.PinBusy:
		if reportf != nil {
			reportf("loop: the checkpoint's read pin waited out SQLite's busy timeout (another connection held the store's exclusive lock, as a recovery does); the cycle is skipped and tried again at the next heartbeat\n")
		}
	case missedRestarts == 0:
		if reportf != nil {
			reportf("loop: the checkpoint did not restart the write-ahead log (%d log frames, %d copied, log file %d bytes): a commit came between the checkpoint and the loop's write, or a reader held frames back; trying again at the next heartbeat\n", c.LogFrames, c.CopiedFrames, c.LogBytes)
		}
	}
	missedRestarts++
	if threshold := max(reportedLogFrames*2, LogReportFrames); c.LogFrames >= threshold {
		reportedLogFrames = c.LogFrames
		if reportf != nil {
			reportf("loop: the write-ahead log has grown to %d log frames (log file %d bytes) without a restart in %d checkpoint cycles: writers are leaving no gap for one\n", c.LogFrames, c.LogBytes, missedRestarts)
		}
	}
	return missedRestarts, reportedLogFrames
}

// CloseWALKeeper closes owner if non-nil and reports any incomplete closing checkpoint.
func CloseWALKeeper(owner *store.CheckpointOwner, reportf func(string, ...any)) {
	if owner == nil {
		return
	}
	checkpointed, err := owner.Close(context.Background())
	if reportf == nil {
		return
	}
	switch {
	case err != nil:
		reportf("loop: the closing checkpoint failed: %v\n", err)
	case checkpointed.WriterBusy:
		reportf("loop: the closing checkpoint's own write waited out SQLite's busy timeout behind another writer (TILLR_SQLITE_TRACE=1 names it); the log stays for the next checkpoint\n")
	case checkpointed.PinBusy:
		reportf("loop: the closing checkpoint's read pin waited out SQLite's busy timeout (another connection held the store's exclusive lock); the log stays for the next checkpoint\n")
	case !checkpointed.Complete():
		reportf("loop: the closing checkpoint copied %d of %d log frames; the rest stay in the write-ahead log\n",
			checkpointed.CopiedFrames, checkpointed.LogFrames)
	}
}
