package heavyrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr/procgroup"
	"golang.org/x/sys/unix"
)

const (
	HeavyAttemptSpecFile  = "heavy-attempt.spec.json"
	HeavyAttemptFaceFile  = "heavy-attempt.face.json"
	HeavyAttemptDoneFile  = "heavy-attempt.done.json"
	HeavyEarlyRequestFile = "heavy-early.request.json"
	HeavyEarlyAnswerFile  = "heavy-early.answer.json"
	HeavyEarlyFixFile     = "heavy-early-fixes.json"
)

// HeavyEarlyFixBatch carries a set of failing checks from --tillr-heavy-proof to the
// active Loop as soon as a check exits red, before the remaining checks finish.
type HeavyEarlyFixBatch struct {
	TipSHA string       `json:"tip_sha"`
	Checks []HeavyCheck `json:"checks"`
}

// HeavyProofSpec is the serialized configuration handed to --tillr-heavy-proof.
type HeavyProofSpec struct {
	Root                     string `json:"root"`
	Work                     string `json:"work"`
	Trunk                    string `json:"trunk"`
	Store                    string `json:"store"`
	LaneRoot                 string `json:"lane_root"`
	RequestedTip             string `json:"requested_tip,omitempty"`
	ReuseRed                 bool   `json:"reuse_red,omitempty"`
	NoSupersedeOrdinary      bool   `json:"no_supersede_ordinary,omitempty"`
	OwnerPID                 int    `json:"owner_pid"`
	OwnerStartTicks          string `json:"owner_start_ticks"`
	OwnerPollMS              int64  `json:"owner_poll_ms,omitempty"` // owner poll period; 0 means 50 ms
	HeavyGateBin             string `json:"heavy_gate_bin,omitempty"`
	RollingProgram           string `json:"rolling_program,omitempty"`
	ReplayProgram            string `json:"replay_program,omitempty"`
	GateProgram              string `json:"gate_program,omitempty"`
	SelfExe                  string `json:"self_exe,omitempty"`
	HeavyLogSampleIntervalMS int64  `json:"heavy_log_sample_interval_ms,omitempty"`
	NiceTarget               *int   `json:"nice_target,omitempty"`
	Dir                      string `json:"dir"`
	FaceFile                 string `json:"face_file"`
	DoneFile                 string `json:"done_file"`
	EarlyRequestFile         string `json:"early_request_file"`
	EarlyAnswerFile          string `json:"early_answer_file"`
}

// HeavyProofFace is published atomically by --tillr-heavy-proof while it runs.
type HeavyProofFace struct {
	PID             int    `json:"pid"`
	StartTicks      string `json:"start_ticks"`
	OwnerPID        int    `json:"owner_pid"`
	OwnerStartTicks string `json:"owner_start_ticks"`
	Root            string `json:"root"`
	Trunk           string `json:"trunk"`
	Store           string `json:"store"`
	BaseSHA         string `json:"base_sha,omitempty"`
	TipSHA          string `json:"tip_sha,omitempty"`
	StartedAtMS     int64  `json:"started_at_ms"`
}

// HeavyFixPlan records the post-run fixer inputs deferred from --tillr-heavy-proof to Loop.
type HeavyFixPlan struct {
	TipSHA            string                  `json:"tip_sha"`
	Order             []string                `json:"order,omitempty"`
	ByLanding         map[string][]HeavyCheck `json:"by_landing,omitempty"`
	UnrecordedCommits []string                `json:"unrecorded_commits,omitempty"`
}

// HeavyProofDone is published atomically by --tillr-heavy-proof when the attempt ends.
type HeavyProofDone struct {
	Attempt      HeavyAttempt   `json:"attempt"`
	FixPlans     []HeavyFixPlan `json:"fix_plans,omitempty"`
	Error        string         `json:"error,omitempty"`
	CleanupLost  bool           `json:"cleanup_lost,omitempty"`
	Interrupted  bool           `json:"interrupted,omitempty"`
	CancelReason string         `json:"cancel_reason,omitempty"`
	FinishedAtMS int64          `json:"finished_at_ms"`
	CPUTimeMS    *int64         `json:"cpu_time_ms,omitempty"`
	CPUSource    string         `json:"cpu_source,omitempty"`
}

// HeavyEarlyRequest asks the active Loop to execute l.revertLanding for a culprit. No
// proof makes one now (the trunk proof reverts nothing); the Loop still answers one a proof
// started by an earlier build makes after a restart, so that proof is not left waiting.
type HeavyEarlyRequest struct {
	RequestID   string       `json:"request_id"`
	TipSHA      string       `json:"tip_sha"`
	LandingSHA  string       `json:"landing_sha"`
	Checks      []HeavyCheck `json:"checks"`
	CreatedAtMS int64        `json:"created_at_ms"`
}

// HeavyEarlyAnswer carries the Loop's revert outcome back to --tillr-heavy-proof.
type HeavyEarlyAnswer struct {
	RequestID    string        `json:"request_id"`
	Outcome      RevertOutcome `json:"outcome"`
	Error        string        `json:"error,omitempty"`
	CleanupLost  bool          `json:"cleanup_lost,omitempty"`
	AnsweredAtMS int64         `json:"answered_at_ms"`
}

// HeavyProofCallbacks supplies drain-layer hooks to --tillr-heavy-proof without
// importing drain from heavyrun (D-GR47).
type HeavyProofCallbacks struct {
	MakeJudge                func(HeavyProofSpec) (func(context.Context, string, string) ([]HeavyCheck, error), error)
	WithWorktreeRegistryLock func(context.Context, string, func() error) error
	UnlockRegisteredWorktree func(context.Context, string, string, string) (string, time.Time, bool, error)
}

func ReadHeavyProofFace(dir string) (HeavyProofFace, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, HeavyAttemptFaceFile))
	if err != nil {
		return HeavyProofFace{}, false
	}
	var face HeavyProofFace
	if json.Unmarshal(raw, &face) != nil || face.PID <= 0 {
		return HeavyProofFace{}, false
	}
	return face, true
}

func ReadHeavyProofDone(dir string) (HeavyProofDone, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, HeavyAttemptDoneFile))
	if err != nil {
		return HeavyProofDone{}, false
	}
	var done HeavyProofDone
	if json.Unmarshal(raw, &done) != nil || done.FinishedAtMS == 0 {
		return HeavyProofDone{}, false
	}
	return done, true
}

func ReadHeavyEarlyRequest(dir string) (HeavyEarlyRequest, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, HeavyEarlyRequestFile))
	if err != nil {
		return HeavyEarlyRequest{}, false
	}
	var req HeavyEarlyRequest
	if json.Unmarshal(raw, &req) != nil || req.RequestID == "" {
		return HeavyEarlyRequest{}, false
	}
	return req, true
}

func ReadHeavyEarlyAnswer(dir string) (HeavyEarlyAnswer, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, HeavyEarlyAnswerFile))
	if err != nil {
		return HeavyEarlyAnswer{}, false
	}
	var ans HeavyEarlyAnswer
	if json.Unmarshal(raw, &ans) != nil || ans.RequestID == "" {
		return HeavyEarlyAnswer{}, false
	}
	return ans, true
}

func WriteHeavyEarlyAnswer(dir string, ans HeavyEarlyAnswer) error {
	return PublishHeavyJSON(dir, HeavyEarlyAnswerFile, ans)
}

func ReadHeavyEarlyFixes(dir string) ([]HeavyEarlyFixBatch, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, HeavyEarlyFixFile))
	if err != nil {
		return nil, false
	}
	var batches []HeavyEarlyFixBatch
	if json.Unmarshal(raw, &batches) != nil || len(batches) == 0 {
		return nil, false
	}
	return batches, true
}

func HeavyProofRunning(face HeavyProofFace) bool {
	if face.PID <= 0 || face.StartTicks == "" {
		return false
	}
	running, err := HeavySupervisorRunning(face.PID, face.StartTicks)
	return err == nil && running
}

// SuperviseHeavyProof runs one detached trunk proof and SearchFirstRed culprit
// search in its own session, bound to (OwnerPID, OwnerStartTicks) so it survives
// syscall.Exec and reaps its descendant tree within 50 ms on owner exit.
func SuperviseHeavyProof(args []string, cb HeavyProofCallbacks) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "heavy proof supervisor needs a spec path")
		return 2
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	ready := os.NewFile(3, "heavy proof ready pipe")
	raw, err := os.ReadFile(args[0])
	if err != nil {
		_ = ready.Close()
		fmt.Fprintln(os.Stderr, "heavy proof supervisor reading spec:", err)
		return 4
	}
	var spec HeavyProofSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		_ = ready.Close()
		fmt.Fprintln(os.Stderr, "heavy proof supervisor decoding spec:", err)
		return 4
	}
	if err := PrepareHeavyTree(); err != nil {
		_ = ready.Close()
		fmt.Fprintln(os.Stderr, "heavy proof supervisor subreaper:", err)
		return 4
	}
	if spec.NiceTarget != nil {
		if err := procgroup.ApplyNiceBestEffort(0, *spec.NiceTarget); err != nil {
			_ = ready.Close()
			_ = FinishHeavyTree()
			_ = PublishHeavyJSON(spec.Dir, HeavyAttemptDoneFile, HeavyProofDone{
				Error:        fmt.Sprintf("setpriority(%d): %v", *spec.NiceTarget, err),
				FinishedAtMS: time.Now().UnixMilli(),
			})
			return 0
		}
	}
	ioPol := procgroup.ResolvePriorityPolicy(0, nil, []string{"TILLR_DRAIN_IONICE"})
	_ = procgroup.ApplyIONiceBestEffort(0, ioPol.IONiceClass, ioPol.IONiceLevel)
	pid, startTicks, err := HeavySupervisorIdentity()
	if err != nil {
		_ = ready.Close()
		fmt.Fprintln(os.Stderr, "heavy proof supervisor identity:", err)
		return 4
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)

	hold, busy, holdErr := AcquireLoopLock(ctx, spec.Root)
	if holdErr != nil {
		_ = ready.Close()
		_ = FinishHeavyTree()
		_ = PublishHeavyJSON(spec.Dir, HeavyAttemptDoneFile, HeavyProofDone{
			Attempt:      HeavyAttempt{PendingTip: spec.RequestedTip},
			Error:        holdErr.Error(),
			FinishedAtMS: time.Now().UnixMilli(),
		})
		return 0
	}
	if busy {
		_ = ready.Close()
		_ = FinishHeavyTree()
		_ = PublishHeavyJSON(spec.Dir, HeavyAttemptDoneFile, HeavyProofDone{
			Attempt:      HeavyAttempt{HeavyOutcome: HeavyOutcome{Busy: true}, PendingTip: spec.RequestedTip},
			FinishedAtMS: time.Now().UnixMilli(),
		})
		return 0
	}
	defer hold.Close()

	baseSHA, _ := heavy.Green(ctx, spec.Root)
	tipSHA := spec.RequestedTip
	if tipSHA == "" {
		trunk := spec.Trunk
		if trunk == "" {
			var terr error
			if trunk, terr = ConfiguredTrunkRef(spec.Root); terr != nil {
				_ = ready.Close()
				fmt.Fprintln(os.Stderr, "heavy proof supervisor reading trunk:", terr)
				return 4
			}
		}
		tipSHA, _ = heavy.GitOutput(ctx, spec.Root, "rev-parse", trunk+"^{commit}")
	}

	face := HeavyProofFace{
		PID:             pid,
		StartTicks:      startTicks,
		OwnerPID:        spec.OwnerPID,
		OwnerStartTicks: spec.OwnerStartTicks,
		Root:            spec.Root,
		Trunk:           spec.Trunk,
		Store:           spec.Store,
		BaseSHA:         baseSHA,
		TipSHA:          tipSHA,
		StartedAtMS:     time.Now().UnixMilli(),
	}
	if err := PublishHeavyJSON(spec.Dir, HeavyAttemptFaceFile, face); err != nil {
		_ = ready.Close()
		fmt.Fprintln(os.Stderr, "heavy proof supervisor writing face:", err)
		return 4
	}
	_ = ready.Close()

	var interrupted atomic.Bool
	var cancelReasonMu sync.Mutex
	var cancelReason string
	setCancelReason := func(reason string) {
		cancelReasonMu.Lock()
		if cancelReason == "" {
			cancelReason = reason
		}
		cancelReasonMu.Unlock()
	}
	getCancelReason := func() string {
		cancelReasonMu.Lock()
		defer cancelReasonMu.Unlock()
		return cancelReason
	}
	ownerWatch := NewOwnerWatch(spec.OwnerPID, spec.OwnerStartTicks, OwnerGoneGrace)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		poll := 50 * time.Millisecond
		if spec.OwnerPollMS > 0 {
			poll = time.Duration(spec.OwnerPollMS) * time.Millisecond
		}
		ticker := time.NewTicker(poll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case sig := <-sigCh:
				reason := "operator signal"
				if s, ok := sig.(syscall.Signal); ok {
					if name := unix.SignalName(s); name != "" {
						reason = "operator signal: " + name
					}
				}
				setCancelReason(reason)
				interrupted.Store(true)
				cancel(CancelHeavyError(reason))
				return
			case <-ticker.C:
				if spec.OwnerPID > 0 && spec.OwnerStartTicks != "" {
					if ownerWatch.Gone() {
						const reason = "loop stopped or restarted"
						setCancelReason(reason)
						interrupted.Store(true)
						cancel(CancelHeavyError(reason))
						return
					}
				}
			}
		}
	}()

	var judgeFn func(context.Context, string, string) ([]HeavyCheck, error)
	var makeErr error
	if cb.MakeJudge != nil {
		judgeFn, makeErr = cb.MakeJudge(spec)
	} else {
		makeErr = Usagef("heavy proof supervisor has no judge factory")
	}
	if makeErr != nil {
		cancel(nil)
		<-watchDone
		_ = FinishHeavyTree()
		_ = PublishHeavyJSON(spec.Dir, HeavyAttemptDoneFile, HeavyProofDone{
			Attempt:      HeavyAttempt{PendingTip: spec.RequestedTip},
			Error:        makeErr.Error(),
			Interrupted:  interrupted.Load(),
			CancelReason: getCancelReason(),
			FinishedAtMS: time.Now().UnixMilli(),
		})
		return 0
	}

	var fixMu sync.Mutex
	fixPlan := HeavyFixPlan{
		TipSHA:    tipSHA,
		ByLanding: map[string][]HeavyCheck{},
	}
	var earlyFixes []HeavyEarlyFixBatch

	pool := detachedpool.New(detachedpool.Config{
		RepoRoot:         spec.Root,
		LaneRoot:         spec.LaneRoot,
		WithRegistryLock: cb.WithWorktreeRegistryLock,
		UnlockWorktree:   cb.UnlockRegisteredWorktree,
	})
	defer pool.Close()

	runner := HeavyRunner{
		Root:                     spec.Root,
		Work:                     spec.Work,
		DetachedPool:             pool,
		Trunk:                    spec.Trunk,
		Store:                    spec.Store,
		Lock:                     hold,
		ReuseRed:                 spec.ReuseRed,
		NoSupersedeOrdinary:      spec.NoSupersedeOrdinary,
		DeferSettlement:          true,
		Judge:                    judgeFn,
		WithWorktreeRegistryLock: cb.WithWorktreeRegistryLock,
		UnlockRegisteredWorktree: cb.UnlockRegisteredWorktree,
		OnUnrecorded: func(_ context.Context, sha string) {
			fixMu.Lock()
			fixPlan.UnrecordedCommits = append(fixPlan.UnrecordedCommits, sha)
			fixMu.Unlock()
		},
		Fix: func(_ context.Context, sha string, checks []HeavyCheck) error {
			fixMu.Lock()
			if len(fixPlan.ByLanding[sha]) == 0 {
				fixPlan.Order = append(fixPlan.Order, sha)
			}
			fixPlan.ByLanding[sha] = append(fixPlan.ByLanding[sha], checks...)
			earlyFixes = append(earlyFixes, HeavyEarlyFixBatch{
				TipSHA: sha,
				Checks: append([]HeavyCheck(nil), checks...),
			})
			_ = PublishHeavyJSON(spec.Dir, HeavyEarlyFixFile, earlyFixes)
			fixMu.Unlock()
			return nil
		},
		Revert: func(rctx context.Context, tip, landing string, checks []HeavyCheck, _ HeavyReplay) (RevertOutcome, error) {
			reqID := fmt.Sprintf("rev-%s-%d", ShortSHA(landing), time.Now().UnixNano())
			req := HeavyEarlyRequest{
				RequestID:   reqID,
				TipSHA:      tip,
				LandingSHA:  landing,
				Checks:      append([]HeavyCheck(nil), checks...),
				CreatedAtMS: time.Now().UnixMilli(),
			}
			if err := PublishHeavyJSON(spec.Dir, HeavyEarlyRequestFile, req); err != nil {
				return RevertOutcome{}, err
			}
			ticker := time.NewTicker(50 * time.Millisecond)
			defer ticker.Stop()
			for {
				if ans, ok := ReadHeavyEarlyAnswer(spec.Dir); ok && ans.RequestID == reqID {
					if ans.Error != "" {
						return ans.Outcome, errors.New(ans.Error)
					}
					return ans.Outcome, nil
				}
				select {
				case <-rctx.Done():
					return RevertOutcome{}, rctx.Err()
				case <-ticker.C:
				}
			}
		},
	}
	attempt, runErr := runner.RunAttempt(ctx, spec.RequestedTip)
	cancel(nil)
	<-watchDone
	_ = FinishHeavyTree()

	reason := getCancelReason()
	wasInterrupted := interrupted.Load()
	if !wasInterrupted && IsHeavyCancelled(runErr) {
		wasInterrupted = true
	}
	if reason == "" && wasInterrupted {
		reason = HeavyCancelReason(ctx, runErr)
	}
	cpuMS, cpuSource := supervisorProcessTreeCPUMS()
	done := HeavyProofDone{
		Attempt:      attempt,
		Interrupted:  wasInterrupted,
		CancelReason: reason,
		FinishedAtMS: time.Now().UnixMilli(),
		CPUTimeMS:    cpuMS,
		CPUSource:    cpuSource,
	}
	fixMu.Lock()
	if len(attempt.Runs) > 0 {
		fixPlan.TipSHA = attempt.Runs[len(attempt.Runs)-1].TipSHA
	}
	if len(fixPlan.Order) > 0 || len(fixPlan.UnrecordedCommits) > 0 {
		done.FixPlans = []HeavyFixPlan{fixPlan}
	}
	fixMu.Unlock()
	if runErr != nil {
		done.Error = runErr.Error()
		done.CleanupLost = CleanupLost(runErr)
	}
	_ = PublishHeavyJSON(spec.Dir, HeavyAttemptDoneFile, done)
	return 0
}

func supervisorProcessTreeCPUMS() (*int64, string) {
	var self, children syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &self); err != nil {
		return nil, ""
	}
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children); err != nil {
		return nil, ""
	}
	totalUS := (int64(self.Utime.Sec)+int64(self.Stime.Sec)+int64(children.Utime.Sec)+int64(children.Stime.Sec))*1_000_000 +
		int64(self.Utime.Usec) + int64(self.Stime.Usec) + int64(children.Utime.Usec) + int64(children.Stime.Usec)
	ms := totalUS / 1000
	if ms < 0 {
		ms = 0
	}
	return &ms, "process rusage"
}
