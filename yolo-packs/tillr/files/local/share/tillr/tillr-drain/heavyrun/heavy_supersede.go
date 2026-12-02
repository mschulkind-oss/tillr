package heavyrun

import (
	"context"
	"database/sql"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/store"
)

const defaultSupersedePoll = 200 * time.Millisecond

type heavySupersedeKey struct{}
type stopSupersedeKey struct{}

type heavySupersedeState struct {
	mu           sync.Mutex
	failed       map[string]HeavyCheck
	supersededTo string
}

func withHeavySupersede(ctx context.Context, s *heavySupersedeState) context.Context {
	return context.WithValue(ctx, heavySupersedeKey{}, s)
}

func heavySupersedeFromContext(ctx context.Context) *heavySupersedeState {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(heavySupersedeKey{}).(*heavySupersedeState)
	return s
}

func newHeavySupersedeState(ctx context.Context, r HeavyRunner, tip string, ws *WatermarkState) *heavySupersedeState {
	s := &heavySupersedeState{
		failed: make(map[string]HeavyCheck),
	}
	if ws == nil || tip == "" {
		return s
	}
	for id, c := range ws.Watermarks.Checks {
		if c.Status != "red" {
			continue
		}
		if r.watermarkKnownRedAtTip(ctx, tip, c) {
			s.failed[id] = HeavyCheck{
				CheckID:       id,
				Result:        "fail",
				Reads:         slices.Clone(c.Reads),
				ObservedReads: slices.Clone(c.ObservedReads),
			}
		}
	}
	return s
}

func (r HeavyRunner) watermarkKnownRedAtTip(ctx context.Context, tip string, c heavy.CheckWatermark) bool {
	if c.LastJudgedCommit == tip {
		return true
	}
	if r.Root == "" {
		return c.RedSinceCommit == tip && tip != ""
	}
	if c.LastJudgedCommit != "" && c.RedSinceCommit != "" {
		beforeOrAtLast, err := fixer.TrunkAncestor(ctx, r.Root, tip, c.LastJudgedCommit)
		if err == nil && beforeOrAtLast {
			if c.RedSinceCommit == tip {
				return true
			}
			atOrAfterRed, err := fixer.TrunkAncestor(ctx, r.Root, c.RedSinceCommit, tip)
			if err == nil && atOrAfterRed {
				return true
			}
		}
	}
	anchor := c.LastJudgedCommit
	if anchor == "" {
		anchor = c.RedSinceCommit
	}
	if anchor == "" {
		return false
	}
	if anchor == tip {
		return true
	}
	anchorBeforeTip, err := fixer.TrunkAncestor(ctx, r.Root, anchor, tip)
	if err != nil || !anchorBeforeTip {
		return false
	}
	if r.hasFixerLandingInRange(ctx, anchor, tip) {
		return false
	}
	changed, err := diffChangedPaths(ctx, r.Root, anchor, tip)
	if err != nil {
		return false
	}
	overlap, _ := heavy.WatermarkScopesOverlap(changed, c)
	return !overlap
}

func (s *heavySupersedeState) observeCheck(check HeavyCheck) {
	if s == nil || check.CheckID == "" {
		return
	}
	classified := ClassifyCheck(checkresult.Observation{
		Check:  check.CheckID,
		Source: checkresult.HeavyCheckWord,
		Word:   check.Result,
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	switch classified.Outcome {
	case checkresult.Fail:
		s.failed[check.CheckID] = check
	case checkresult.Pass:
		delete(s.failed, check.CheckID)
	}
}

func (s *heavySupersedeState) failingChecks() []HeavyCheck {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.failed) == 0 {
		return nil
	}
	out := make([]HeavyCheck, 0, len(s.failed))
	for _, c := range s.failed {
		out = append(out, c)
	}
	return out
}

func (s *heavySupersedeState) setSupersededBy(sha string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.supersededTo = sha
	s.mu.Unlock()
}

func (s *heavySupersedeState) supersededBy() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.supersededTo
}

func (r HeavyRunner) startSupersedeWatcher(ctx context.Context, cancelAttempt context.CancelCauseFunc, tip string, state *heavySupersedeState) func() {
	if r.Root == "" || r.Trunk == "" || tip == "" || state == nil {
		return func() {}
	}
	poll := r.SupersedePoll
	if poll <= 0 {
		poll = defaultSupersedePoll
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(poll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				failing := state.failingChecks()
				if len(failing) == 0 {
					if r.onSupersedeTick != nil {
						r.onSupersedeTick()
					}
					continue
				}
				newest, err := heavy.GitOutput(ctx, r.Root, "rev-parse", r.Trunk+"^{commit}")
				if err != nil || newest == "" || newest == tip {
					if r.onSupersedeTick != nil {
						r.onSupersedeTick()
					}
					continue
				}
				if !r.commitSupersedesRedTip(ctx, tip, newest, failing) {
					if r.onSupersedeTick != nil {
						r.onSupersedeTick()
					}
					continue
				}
				state.setSupersededBy(newest)
				cancelAttempt(&HeavyCancelError{
					Reason: "superseded by " + ShortSHA(newest),
					Err:    ErrHeavySuperseded,
				})
				return
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stop)
		<-done
	})
}

func (r HeavyRunner) commitSupersedesRedTip(ctx context.Context, tip, newest string, failing []HeavyCheck) bool {
	onTrunk, err := fixer.TrunkAncestor(ctx, r.Root, tip, newest)
	if err == nil && !onTrunk {
		return true
	}
	if err != nil {
		return false
	}
	if r.hasFixerLandingInRange(ctx, tip, newest) {
		return true
	}
	changed, err := diffChangedPaths(ctx, r.Root, tip, newest)
	if err != nil {
		return false
	}
	for _, fc := range failing {
		effective := heavy.EffectiveCheckReads("red", fc.Reads, fc.ObservedReads)
		if overlap, _ := heavy.ScopesOverlap(changed, effective); overlap {
			return true
		}
	}
	return false
}

func (r HeavyRunner) hasFixerLandingInRange(ctx context.Context, base, tip string) bool {
	if r.Store == "" || r.Root == "" || base == "" || tip == "" || base == tip {
		return false
	}
	commits, err := heavyFirstParentCommits(ctx, r.Root, base, tip)
	if err != nil || len(commits) == 0 {
		return false
	}
	s, err := store.OpenRead(ctx, r.Store)
	if err != nil {
		return false
	}
	defer s.Close()
	var found bool
	_ = s.ReadTx(ctx, func(reader *store.Reader) error {
		in, args := heavy.InList(commits)
		var one int
		err := reader.QueryRow(`SELECT 1 FROM landings WHERE item_id LIKE 'fixer-main-%' AND result = 'landed' AND trunk_after IN `+in+` LIMIT 1`, args...).Scan(&one)
		if err == nil {
			found = true
			return nil
		}
		if errors.Is(err, sql.ErrNoRows) || strings.Contains(err.Error(), "no such table") {
			return nil
		}
		return err
	})
	return found
}

func diffChangedPaths(ctx context.Context, root, base, tip string) ([]string, error) {
	raw, err := exec.CommandContext(ctx, "git", "-C", root, "diff", "--name-only", "--no-renames", "-z", base, tip, "--").Output()
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, name := range strings.Split(string(raw), "\x00") {
		if name != "" {
			changed = append(changed, name)
		}
	}
	return changed, nil
}
