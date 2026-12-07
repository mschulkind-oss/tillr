package liverun

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	minEnvBackoff = 30 * time.Second
	maxEnvBackoff = 300 * time.Second

	// PreexistingRedRuleID is the episode rule ID opened when baseline B0 fails.
	PreexistingRedRuleID = "live-check-preexisting-red"
)

// Config configures a live-run Coordinator.
type Config struct {
	Root        string
	Store       string
	LaneRoot    string
	ChecksDir   string
	GateProgram string
	Now         func() time.Time
	Runner      RunFunc
	// SkipWorktree disables git worktree checkout when unit tests drive fake runners
	// without real git repositories.
	SkipWorktree bool
}

// Summary reports what one RunOnce / Step pass executed.
type Summary struct {
	Checked       int      `json:"checked"`
	Passed        int      `json:"passed"`
	Failed        int      `json:"failed"`
	EnvErrors     int      `json:"env_errors"`
	Preexisting   int      `json:"preexisting"`
	BusySkipped   int      `json:"busy_skipped"`
	CoveredItems  []string `json:"covered_items,omitempty"`
	ConvictedItem string   `json:"convicted_item,omitempty"`
}

type envState struct {
	failures  int
	nextProbe time.Time
	inError   bool
}

// Coordinator executes owed live-run checks serialized per environment.
type Coordinator struct {
	cfg Config

	mu     sync.Mutex
	envMap map[string]*envState
	seeded bool
	runSeq int64
}

// NewCoordinator constructs a Coordinator for cfg.
func NewCoordinator(cfg Config) *Coordinator {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Runner == nil {
		cfg.Runner = DefaultRunner(cfg.GateProgram)
	}
	return &Coordinator{
		cfg:    cfg,
		envMap: make(map[string]*envState),
	}
}

// RunOnce runs all currently owed live checks (optionally filtered by environment),
// bypassing any backoff timer so on-demand `tillr drain live-run` executes immediately.
func RunOnce(ctx context.Context, cfg Config, envFilter string) (Summary, error) {
	c := NewCoordinator(cfg)
	sum, _, err := c.step(ctx, envFilter, true)
	return sum, err
}

// Step checks owed live proofs once and returns the delay until the next
// scheduled probe (0 when idle or waiting only for wakes).
func (c *Coordinator) Step(ctx context.Context) (time.Duration, error) {
	_, delay, err := c.step(ctx, "", false)
	return delay, err
}

// EnvBackoffForTest returns the current backoff state for env (for unit tests).
func (c *Coordinator) EnvBackoffForTest(env string) (failures int, nextProbe time.Time, inError bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.envMap[env]
	if st == nil {
		return 0, time.Time{}, false
	}
	return st.failures, st.nextProbe, st.inError
}

func (c *Coordinator) step(ctx context.Context, envFilter string, bypassBackoff bool) (Summary, time.Duration, error) {
	var sum Summary
	if c.cfg.Root == "" || c.cfg.Store == "" {
		return sum, 0, nil
	}
	owed, err := ReadOwedProofs(ctx, c.cfg.Store)
	if err != nil {
		return sum, 0, err
	}
	if len(owed) == 0 {
		// Sleep with zero spawned processes when owed_proofs is empty.
		return sum, 0, nil
	}

	c.seedEnvErrors(ctx)

	decls, err := LoadLiveChecks(c.cfg.Root, c.cfg.ChecksDir)
	if err != nil {
		return sum, 0, err
	}

	byCheck := make(map[string][]OwedItem)
	for _, it := range owed {
		byCheck[it.LiveCheck] = append(byCheck[it.LiveCheck], it)
	}
	checkIDs := make([]string, 0, len(byCheck))
	for id := range byCheck {
		checkIDs = append(checkIDs, id)
	}
	sort.Strings(checkIDs)

	var minDelay time.Duration
	recordDelay := func(d time.Duration) {
		if d <= 0 {
			return
		}
		if minDelay == 0 || d < minDelay {
			minDelay = d
		}
	}

	for _, checkID := range checkIDs {
		if ctx.Err() != nil {
			return sum, minDelay, ctx.Err()
		}
		decl, ok := decls[checkID]
		if !ok {
			continue
		}
		if envFilter != "" && decl.Environment != envFilter {
			continue
		}

		now := c.cfg.Now().UTC()
		if !bypassBackoff {
			if wait := c.remainingBackoff(decl.Environment, now); wait > 0 {
				recordDelay(wait)
				continue
			}
		}

		lease, err := TryAcquireLease(c.cfg.Root, decl.Environment)
		if err != nil {
			if errors.Is(err, ErrLeaseBusy) {
				sum.BusySkipped++
				recordDelay(5 * time.Second)
				continue
			}
			return sum, minDelay, err
		}

		batchSum, batchDelay, batchErr := c.processBatch(ctx, decl, byCheck[checkID])
		_ = lease.Release()

		sum.Checked += batchSum.Checked
		sum.Passed += batchSum.Passed
		sum.Failed += batchSum.Failed
		sum.EnvErrors += batchSum.EnvErrors
		sum.Preexisting += batchSum.Preexisting
		sum.CoveredItems = append(sum.CoveredItems, batchSum.CoveredItems...)
		if batchSum.ConvictedItem != "" && sum.ConvictedItem == "" {
			sum.ConvictedItem = batchSum.ConvictedItem
		}
		recordDelay(batchDelay)
		if batchErr != nil {
			return sum, minDelay, batchErr
		}
	}

	return sum, minDelay, nil
}

func (c *Coordinator) processBatch(ctx context.Context, decl LiveCheckDecl, items []OwedItem) (Summary, time.Duration, error) {
	var sum Summary
	if len(items) == 0 {
		return sum, 0, nil
	}
	k := len(items)
	last := items[k-1]

	tipSHA := c.resolveTargetTip(ctx, last.LandedSHA)
	tipRes, logPath, err := c.executeAt(ctx, decl, tipSHA)
	if err != nil {
		return sum, 0, err
	}
	sum.Checked++

	if isEnvFault(tipRes.Outcome) {
		delay := c.handleEnvFault(ctx, decl, tipSHA, tipRes, logPath, itemIDs(items))
		sum.EnvErrors++
		return sum, delay, nil
	}

	c.clearEnvError(ctx, decl, tipSHA)

	if tipRes.Outcome == OutcomePass {
		covered := itemIDs(items)
		if err := c.appendLivePass(ctx, storelog.LiveRunPayload{
			LiveRunID:       c.nextRunID(),
			CheckID:         decl.ID,
			Environment:     decl.Environment,
			Result:          "pass",
			EvaluatedCommit: tipSHA,
			CoveredItems:    covered,
			LogPath:         logPath,
			ExitCode:        tipRes.ExitCode,
			DurationMS:      tipRes.DurationMS,
		}, items); err != nil {
			return sum, 0, err
		}
		sum.Passed++
		sum.CoveredItems = append(sum.CoveredItems, covered...)
		return sum, 0, nil
	}

	// Tip failed.
	// When k == 1 and no non-owed commit after L1 touched decl.Reads, convict immediately.
	if k == 1 {
		touched := false
		if tipSHA != last.LandedSHA && !c.cfg.SkipWorktree {
			var tErr error
			touched, tErr = CommitTouchesReads(ctx, c.cfg.Root, last.LandedSHA, tipSHA, decl.Reads)
			if tErr != nil {
				touched = true
			}
		}
		if !touched {
			// Section 4.2: evaluated_commit = L_1 if T = L_1, else verified once at L_1.
			l1Res, l1Log := tipRes, logPath
			if tipSHA != last.LandedSHA {
				var l1Err error
				l1Res, l1Log, l1Err = c.executeAt(ctx, decl, last.LandedSHA)
				if l1Err != nil {
					return sum, 0, l1Err
				}
				sum.Checked++
				if isEnvFault(l1Res.Outcome) {
					delay := c.handleEnvFault(ctx, decl, last.LandedSHA, l1Res, l1Log, itemIDs(items))
					sum.EnvErrors++
					return sum, delay, nil
				}
			}
			result := "fail"
			if l1Res.Outcome == OutcomePass {
				result = "pass"
			}
			l1Payload := storelog.LiveRunPayload{
				LiveRunID:       c.nextRunID(),
				CheckID:         decl.ID,
				Environment:     decl.Environment,
				Result:          result,
				EvaluatedCommit: last.LandedSHA,
				ItemID:          last.ItemID,
				CoveredItems:    []string{last.ItemID},
				LogPath:         l1Log,
				ExitCode:        l1Res.ExitCode,
				DurationMS:      l1Res.DurationMS,
				Detail:          l1Res.Detail,
			}
			if result == "pass" {
				err = c.appendLivePass(ctx, l1Payload, []OwedItem{last})
			} else {
				err = c.appendLiveFail(ctx, l1Payload, last)
			}
			if err != nil {
				return sum, 0, err
			}
			if result == "pass" {
				sum.Passed++
				sum.CoveredItems = append(sum.CoveredItems, last.ItemID)
				return sum, 0, nil
			}
			sum.Failed++
			sum.ConvictedItem = last.ItemID
			return sum, 0, nil
		}
	}

	// k > 1 (or commits after L_k touched decl.Reads): verify L_k if T != L_k.
	lkRes := tipRes
	lkLog := logPath
	if tipSHA != last.LandedSHA {
		lkRes, lkLog, err = c.executeAt(ctx, decl, last.LandedSHA)
		if err != nil {
			return sum, 0, err
		}
		sum.Checked++
		if isEnvFault(lkRes.Outcome) {
			delay := c.handleEnvFault(ctx, decl, last.LandedSHA, lkRes, lkLog, itemIDs(items))
			sum.EnvErrors++
			return sum, delay, nil
		}
		if lkRes.Outcome == OutcomePass {
			covered := itemIDs(items)
			if err := c.appendLivePass(ctx, storelog.LiveRunPayload{
				LiveRunID:       c.nextRunID(),
				CheckID:         decl.ID,
				Environment:     decl.Environment,
				Result:          "pass",
				EvaluatedCommit: last.LandedSHA,
				CoveredItems:    covered,
				LogPath:         lkLog,
				ExitCode:        lkRes.ExitCode,
				DurationMS:      lkRes.DurationMS,
			}, items); err != nil {
				return sum, 0, err
			}
			sum.Passed++
			sum.CoveredItems = append(sum.CoveredItems, covered...)
			return sum, 0, nil
		}
	}

	// Verify baseline B0 = parent(L1), skipped if B0 already has a recorded pass for decl.ID.
	if b0, ok := c.parentCommit(ctx, items[0].LandedSHA); ok && b0 != "" {
		if !c.hasRecordedPass(ctx, decl.ID, b0) {
			b0Res, b0Log, err := c.executeAt(ctx, decl, b0)
			if err != nil {
				return sum, 0, err
			}
			sum.Checked++
			if isEnvFault(b0Res.Outcome) {
				delay := c.handleEnvFault(ctx, decl, b0, b0Res, b0Log, itemIDs(items))
				sum.EnvErrors++
				return sum, delay, nil
			}
			if b0Res.Outcome == OutcomeFail {
				if err := c.appendLiveRun(ctx, storelog.LiveRunPayload{
					LiveRunID:       c.nextRunID(),
					CheckID:         decl.ID,
					Environment:     decl.Environment,
					Result:          "fail",
					EvaluatedCommit: b0,
					CoveredItems:    itemIDs(items),
					Attribution:     "pre-existing",
					LogPath:         b0Log,
					ExitCode:        b0Res.ExitCode,
					DurationMS:      b0Res.DurationMS,
					Detail:          b0Res.Detail,
				}); err != nil {
					return sum, 0, err
				}
				sum.Preexisting++
				return sum, 0, nil
			}
		}
	}

	// Bisect L_0 .. L_{k-1} in ceil(log2(k)) runs to find the earliest failing landing.
	lo, hi := 0, k-1
	failRes := lkRes
	failLog := lkLog
	for lo < hi {
		mid := (lo + hi) / 2
		midItem := items[mid]
		midRes, midLog, err := c.executeAt(ctx, decl, midItem.LandedSHA)
		if err != nil {
			return sum, 0, err
		}
		sum.Checked++
		if isEnvFault(midRes.Outcome) {
			delay := c.handleEnvFault(ctx, decl, midItem.LandedSHA, midRes, midLog, itemIDs(items))
			sum.EnvErrors++
			return sum, delay, nil
		}
		if midRes.Outcome == OutcomePass {
			lo = mid + 1
		} else {
			hi = mid
			failRes = midRes
			failLog = midLog
		}
	}

	if lo > 0 {
		passedItems := itemIDs(items[:lo])
		if err := c.appendLivePass(ctx, storelog.LiveRunPayload{
			LiveRunID:       c.nextRunID(),
			CheckID:         decl.ID,
			Environment:     decl.Environment,
			Result:          "pass",
			EvaluatedCommit: items[lo-1].LandedSHA,
			CoveredItems:    passedItems,
			LogPath:         failLog,
		}, items[:lo]); err != nil {
			return sum, 0, err
		}
		sum.Passed++
		sum.CoveredItems = append(sum.CoveredItems, passedItems...)
	}

	convicted := items[lo]
	if err := c.appendLiveFail(ctx, storelog.LiveRunPayload{
		LiveRunID:       c.nextRunID(),
		CheckID:         decl.ID,
		Environment:     decl.Environment,
		Result:          "fail",
		EvaluatedCommit: convicted.LandedSHA,
		ItemID:          convicted.ItemID,
		CoveredItems:    []string{convicted.ItemID},
		LogPath:         failLog,
		ExitCode:        failRes.ExitCode,
		DurationMS:      failRes.DurationMS,
		Detail:          failRes.Detail,
	}, convicted); err != nil {
		return sum, 0, err
	}
	sum.Failed++
	sum.ConvictedItem = convicted.ItemID
	return sum, 0, nil
}

func (c *Coordinator) executeAt(ctx context.Context, decl LiveCheckDecl, sha string) (RunResult, string, error) {
	wt := WorktreePath(c.cfg.Root, c.cfg.LaneRoot, decl.Environment)
	if !c.cfg.SkipWorktree {
		var err error
		wt, err = EnsureWorktree(ctx, c.cfg.Root, c.cfg.LaneRoot, decl.Environment, sha)
		if err != nil {
			return RunResult{
				Outcome:   OutcomeUnavailable,
				ExitCode:  4,
				Detail:    err.Error(),
				RawOutput: err.Error(),
			}, "", nil
		}
	}
	res := c.cfg.Runner(ctx, RunRequest{
		Root:      c.cfg.Root,
		Worktree:  wt,
		ChecksDir: c.cfg.ChecksDir,
		Check:     decl,
		CommitSHA: sha,
	})
	logPath := ""
	if res.RawOutput != "" || res.Detail != "" {
		raw := res.RawOutput
		if raw == "" {
			raw = res.Detail
		}
		var err error
		logPath, err = WriteScrubbedLog(c.cfg.Root, decl.Environment, sha, decl.ID, raw)
		if err != nil {
			return res, "", err
		}
	}
	return res, logPath, nil
}

func (c *Coordinator) resolveTargetTip(ctx context.Context, lastSHA string) string {
	if c.cfg.SkipWorktree {
		return lastSHA
	}
	out, err := runGit(ctx, c.cfg.Root, "rev-parse", "HEAD")
	if err != nil {
		return lastSHA
	}
	tip := strings.TrimSpace(out)
	if tip == "" || tip == lastSHA {
		return lastSHA
	}
	if _, err, handled := heavy.RevParseFast(c.cfg.Root, "merge-base", "--is-ancestor", lastSHA, tip); handled {
		if err == nil {
			return tip
		}
		return lastSHA
	}
	cmd := exec.CommandContext(ctx, "git", "-C", c.cfg.Root, "merge-base", "--is-ancestor", lastSHA, tip)
	if cmd.Run() == nil {
		return tip
	}
	return lastSHA
}

func (c *Coordinator) parentCommit(ctx context.Context, sha string) (string, bool) {
	if c.cfg.SkipWorktree {
		// In SkipWorktree unit-test mode, only treat explicit "<sha>^" or non-empty
		// parent if a git repo actually exists; otherwise test callers can set up
		// a real git repo or SkipWorktree skips git rev-parse.
		out, err := runGit(ctx, c.cfg.Root, "rev-parse", sha+"^")
		if err != nil {
			return "", false
		}
		return strings.TrimSpace(out), true
	}
	out, err := runGit(ctx, c.cfg.Root, "rev-parse", sha+"^")
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(out), true
}

func (c *Coordinator) hasRecordedPass(ctx context.Context, checkID, sha string) bool {
	st, err := store.Open(ctx, c.cfg.Store, false)
	if err != nil {
		return false
	}
	defer st.Close()
	var ok bool
	_ = st.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`
			SELECT EXISTS (
				SELECT 1 FROM events
				WHERE kind = ?
				  AND json_extract(payload, '$.check_id') = ?
				  AND json_extract(payload, '$.evaluated_commit') = ?
				  AND json_extract(payload, '$.result') = 'pass'
			)`, storelog.LiveRunKind, checkID, sha).Scan(&ok)
	})
	return ok
}

func (c *Coordinator) seedEnvErrors(ctx context.Context) {
	c.mu.Lock()
	if c.seeded {
		c.mu.Unlock()
		return
	}
	c.seeded = true
	c.mu.Unlock()

	st, err := store.Open(ctx, c.cfg.Store, false)
	if err != nil {
		return
	}
	defer st.Close()
	active := make(map[string]bool)
	_ = st.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind, COALESCE(object_id, '') FROM events WHERE kind IN (?, ?) ORDER BY seq`,
			storelog.LiveEnvErrorKind, storelog.LiveEnvOKKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind, env string
			if err := rows.Scan(&kind, &env); err != nil {
				return err
			}
			if env == "" {
				continue
			}
			if kind == storelog.LiveEnvErrorKind {
				active[env] = true
			} else {
				delete(active, env)
			}
		}
		return rows.Err()
	})

	c.mu.Lock()
	for env := range active {
		st := c.ensureEnvStateLocked(env)
		st.inError = true
	}
	c.mu.Unlock()
}

func (c *Coordinator) ensureEnvStateLocked(env string) *envState {
	st, ok := c.envMap[env]
	if !ok {
		st = &envState{}
		c.envMap[env] = st
	}
	return st
}

func (c *Coordinator) remainingBackoff(env string, now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.envMap[env]
	if st == nil || st.nextProbe.IsZero() || !now.Before(st.nextProbe) {
		return 0
	}
	return st.nextProbe.Sub(now)
}

func (c *Coordinator) handleEnvFault(ctx context.Context, decl LiveCheckDecl, sha string, res RunResult, logPath string, covered []string) time.Duration {
	now := c.cfg.Now().UTC()
	c.mu.Lock()
	st := c.ensureEnvStateLocked(decl.Environment)
	st.failures++
	delay := minEnvBackoff
	for i := 1; i < st.failures; i++ {
		delay *= 2
		if delay >= maxEnvBackoff {
			delay = maxEnvBackoff
			break
		}
	}
	st.nextProbe = now.Add(delay)
	emitTransition := !st.inError
	st.inError = true
	c.mu.Unlock()

	_ = c.appendLiveRun(ctx, storelog.LiveRunPayload{
		LiveRunID:       c.nextRunID(),
		CheckID:         decl.ID,
		Environment:     decl.Environment,
		Result:          string(res.Outcome),
		EvaluatedCommit: sha,
		CoveredItems:    covered,
		LogPath:         logPath,
		ExitCode:        res.ExitCode,
		DurationMS:      res.DurationMS,
		Detail:          res.Detail,
	})
	if emitTransition {
		_ = c.appendLiveEnv(ctx, storelog.LiveEnvErrorKind, storelog.LiveEnvPayload{
			Environment:     decl.Environment,
			CheckID:         decl.ID,
			Result:          string(res.Outcome),
			Reason:          res.Detail,
			EvaluatedCommit: sha,
			LogPath:         logPath,
		})
	}
	return delay
}

func (c *Coordinator) clearEnvError(ctx context.Context, decl LiveCheckDecl, sha string) {
	c.mu.Lock()
	st := c.ensureEnvStateLocked(decl.Environment)
	emitOK := st.inError
	st.inError = false
	st.failures = 0
	st.nextProbe = time.Time{}
	c.mu.Unlock()

	if emitOK {
		_ = c.appendLiveEnv(ctx, storelog.LiveEnvOKKind, storelog.LiveEnvPayload{
			Environment:     decl.Environment,
			CheckID:         decl.ID,
			Result:          "ok",
			EvaluatedCommit: sha,
		})
	}
}

func (c *Coordinator) appendLiveRun(ctx context.Context, payload storelog.LiveRunPayload) error {
	st, err := store.Open(ctx, c.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		return storelog.AppendLiveRun(tx, payload, c.cfg.Now().UTC())
	})
}

func (c *Coordinator) appendLiveEnv(ctx context.Context, kind string, payload storelog.LiveEnvPayload) error {
	st, err := store.Open(ctx, c.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		return storelog.AppendLiveEnvEvent(tx, kind, payload, c.cfg.Now().UTC())
	})
}

func (c *Coordinator) nextRunID() string {
	c.mu.Lock()
	c.runSeq++
	seq := c.runSeq
	c.mu.Unlock()
	return fmt.Sprintf("live-run-%d-%d", c.cfg.Now().UTC().UnixNano(), seq)
}

func isEnvFault(o Outcome) bool {
	return o == OutcomeUnavailable || o == OutcomeStalled
}

func itemIDs(items []OwedItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ItemID
	}
	return out
}
