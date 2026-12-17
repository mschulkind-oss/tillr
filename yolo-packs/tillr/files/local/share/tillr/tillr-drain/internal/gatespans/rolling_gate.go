package gatespans

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
)

type rollingGateKey struct {
	scope   string
	checkID string
}

type activeRollingGateRun struct {
	rev       string
	worktree  string
	isRolling bool
	cancel    context.CancelCauseFunc
	done      chan struct{}
}

type rollingGateCoordinator struct {
	mu     sync.Mutex
	active map[rollingGateKey]*activeRollingGateRun
	// slot holds one token while a heavy-tree run is in flight: every check, trunk proof,
	// loop revision and step examination alike, so this process starts at most one heavy run.
	slot chan struct{}
}

func newRollingGateCoordinator() *rollingGateCoordinator {
	return &rollingGateCoordinator{
		active: make(map[rollingGateKey]*activeRollingGateRun),
		slot:   make(chan struct{}, 1),
	}
}

var defaultRollingGateCoordinator = newRollingGateCoordinator()

type rollingSlotMeta struct {
	PID        int    `json:"pid"`
	StartTicks string `json:"start_ticks"`
	Rev        string `json:"rev"`
	CheckID    string `json:"check_id"`
}

func canonicalRollingPath(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return filepath.Clean(abs)
}

func isRollingWorktree(laneRoot, dir string) bool {
	if laneRoot == "" {
		return true
	}
	rollingDir := canonicalRollingPath(filepath.Join(laneRoot, ".rolling"))
	cleanDir := canonicalRollingPath(dir)
	if cleanDir == rollingDir {
		return true
	}
	return strings.HasPrefix(cleanDir, rollingDir+string(filepath.Separator))
}

func rollingSlotFileStem(checkID string) string {
	if checkID == "" {
		checkID = "__all__"
	}
	var b strings.Builder
	for i := 0; i < len(checkID) && i < 48; i++ {
		c := checkID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	sum := sha256.Sum256([]byte(checkID))
	return b.String() + "-" + hex.EncodeToString(sum[:6])
}

func readRollingSlotMeta(path string) (rollingSlotMeta, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return rollingSlotMeta{}, false
	}
	var meta rollingSlotMeta
	if json.Unmarshal(raw, &meta) != nil || meta.PID <= 0 {
		return rollingSlotMeta{}, false
	}
	return meta, true
}

func writeRollingSlotMeta(dir, name string, meta rollingSlotMeta) {
	_ = heavyrun.PublishHeavyJSON(dir, name, meta)
}

// acquireRollingGateSlot bounds concurrent --heavy-tree check executions to 1 per
// (laneRoot, checkID) and cancels any superseded <old-sha> rolling process group
// when HEAD advances to a newer SHA.
func acquireRollingGateSlot(ctx context.Context, laneRoot, dir, checkID, rev string, isRolling bool) (context.Context, func(), error) {
	return defaultRollingGateCoordinator.acquire(ctx, laneRoot, dir, checkID, rev, isRolling)
}

func (c *rollingGateCoordinator) acquire(ctx context.Context, laneRoot, dir, checkID, rev string, isRolling bool) (context.Context, func(), error) {
	scope := canonicalRollingPath(laneRoot)
	if scope == "" {
		scope = canonicalRollingPath(dir)
	}
	cleanDir := canonicalRollingPath(dir)
	if checkID == "" {
		checkID = "__all__"
	}
	key := rollingGateKey{scope: scope, checkID: checkID}

	var (
		runCtx    context.Context
		cancelRun context.CancelCauseFunc
		entry     *activeRollingGateRun
	)

	for {
		c.mu.Lock()
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return nil, nil, context.Cause(ctx)
		}
		if cur, ok := c.active[key]; ok {
			if cur.rev != rev && ((isRolling && cur.isRolling) || (cleanDir != "" && cur.worktree == cleanDir)) {
				cur.cancel(&heavyrun.HeavyCancelError{
					Reason: "superseded by " + heavyrun.ShortSHA(rev),
					Err:    heavyrun.ErrHeavySuperseded,
				})
			}
			waitCh := cur.done
			c.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, nil, context.Cause(ctx)
			}
		}
		runCtx, cancelRun = context.WithCancelCause(ctx)
		entry = &activeRollingGateRun{
			rev:       rev,
			worktree:  cleanDir,
			isRolling: isRolling,
			cancel:    cancelRun,
			done:      make(chan struct{}),
		}
		c.active[key] = entry
		c.mu.Unlock()
		break
	}

	select {
	case c.slot <- struct{}{}:
	case <-runCtx.Done():
		cancelRun(nil)
		c.mu.Lock()
		if c.active[key] == entry {
			delete(c.active, key)
		}
		close(entry.done)
		c.mu.Unlock()
		return nil, nil, context.Cause(runCtx)
	}

	releaseInProcess := sync.OnceFunc(func() {
		cancelRun(nil)
		<-c.slot
		c.mu.Lock()
		if c.active[key] == entry {
			delete(c.active, key)
		}
		close(entry.done)
		c.mu.Unlock()
	})

	if !isRolling || laneRoot == "" {
		return runCtx, releaseInProcess, nil
	}

	slotsDir := filepath.Join(canonicalRollingPath(laneRoot), ".rolling", "slots")
	if err := os.MkdirAll(slotsDir, 0o755); err != nil {
		// Fall back to in-process coordination if the slots directory cannot be created.
		return runCtx, releaseInProcess, nil
	}
	stem := rollingSlotFileStem(checkID)
	lockPath := filepath.Join(slotsDir, stem+".lock")
	metaName := stem + ".json"
	metaPath := filepath.Join(slotsDir, metaName)

	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return runCtx, releaseInProcess, nil
	}

	const (
		initialPollDelay = 20 * time.Millisecond
		maxPollDelay     = 500 * time.Millisecond
	)
	pollDelay := initialPollDelay
	var lastTermPID int
	for {
		err = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
			_ = lockFile.Close()
			return runCtx, releaseInProcess, nil
		}
		if meta, ok := readRollingSlotMeta(metaPath); ok && meta.Rev != "" && meta.Rev != rev && meta.PID != os.Getpid() {
			if meta.PID != lastTermPID {
				pollDelay = initialPollDelay
				lastTermPID = meta.PID
			}
			heavyrun.TerminateHeavySupervisorGroup(meta.PID, meta.StartTicks, heavyrun.CheckGroupGrace)
		}
		timer := time.NewTimer(pollDelay)
		select {
		case <-runCtx.Done():
			timer.Stop()
			_ = lockFile.Close()
			releaseInProcess()
			return nil, nil, context.Cause(runCtx)
		case <-timer.C:
		}
		if pollDelay < maxPollDelay {
			pollDelay *= 2
			if pollDelay > maxPollDelay {
				pollDelay = maxPollDelay
			}
		}
	}

	// Clean any stale superseded supervisor if meta still points at a live older rev.
	if meta, ok := readRollingSlotMeta(metaPath); ok && meta.Rev != "" && meta.Rev != rev && meta.PID != os.Getpid() {
		heavyrun.TerminateHeavySupervisorGroup(meta.PID, meta.StartTicks, heavyrun.CheckGroupGrace)
	}

	var recordedPID int
	var metaMu sync.Mutex
	runCtx = heavyrun.WithSupervisorStarted(runCtx, func(pid int) {
		startTicks, err := heavyrun.HeavyProcessStartTicks(pid)
		if err != nil || startTicks == "" {
			return
		}
		metaMu.Lock()
		recordedPID = pid
		writeRollingSlotMeta(slotsDir, metaName, rollingSlotMeta{
			PID:        pid,
			StartTicks: startTicks,
			Rev:        rev,
			CheckID:    checkID,
		})
		metaMu.Unlock()
	})

	release := sync.OnceFunc(func() {
		metaMu.Lock()
		if meta, ok := readRollingSlotMeta(metaPath); ok && (recordedPID == 0 || meta.PID == recordedPID) && meta.Rev == rev {
			_ = os.Remove(metaPath)
		}
		metaMu.Unlock()
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
		releaseInProcess()
	})

	return runCtx, release, nil
}
