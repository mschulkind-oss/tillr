package heavyrun

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/flakequarantine"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanicjob"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/disabledtests"
)

// extractHeavyFailingTests collects pinned failing tests from failed checks in a
// heavy proof run. Each returned FailingTest carries a valid selector when pinnable.
func extractHeavyFailingTests(ctx context.Context, checks []HeavyCheck) []flakequarantine.FailingTest {
	var out []flakequarantine.FailingTest
	seen := map[string]bool{}
	add := func(ft flakequarantine.FailingTest) {
		if ft.Selector == "" || seen[ft.Selector] {
			return
		}
		seen[ft.Selector] = true
		out = append(out, ft)
	}
	for _, check := range checks {
		isFail := classifyCheckCtx(ctx, checkresult.Observation{
			Check:  check.CheckID,
			Source: checkresult.HeavyCheckWord,
			Word:   check.Result,
		}).Outcome == checkresult.Fail
		if !isFail && len(check.Disabled) == 0 {
			continue
		}
		for _, d := range check.Disabled {
			add(flakequarantine.FailingTest{
				Selector:  d.Selector,
				CheckID:   check.CheckID,
				FirstLine: d.FirstLine,
				Output:    d.Output,
			})
		}
		if !isFail {
			continue
		}
		if len(check.FailingUnits) > 0 {
			for _, u := range check.FailingUnits {
				if disabledtests.ValidSelector(u) {
					add(flakequarantine.FailingTest{
						Selector:  u,
						CheckID:   check.CheckID,
						FirstLine: firstLineOf(check.Detail),
					})
				}
			}
		}
		if strings.HasPrefix(check.CheckID, GoTestPrefix) && disabledtests.ValidSelector(check.CheckID) {
			add(flakequarantine.FailingTest{
				Selector:  check.CheckID,
				CheckID:   check.CheckID,
				FirstLine: firstLineOf(check.Detail),
			})
		}
		for _, logPath := range []string{check.LogRef, check.LogPath} {
			if logPath == "" {
				continue
			}
			raw, err := os.ReadFile(logPath)
			if err != nil {
				continue
			}
			for _, ft := range parseTriageFailingTests(check.CheckID, string(raw)) {
				add(ft)
			}
			break
		}
	}
	return out
}

func firstLineOf(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

// parseTriageFailingTests extracts pinned go-test selectors from triage or go-test output.
func parseTriageFailingTests(checkID, text string) []flakequarantine.FailingTest {
	var out []flakequarantine.FailingTest
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "case ") && !strings.HasPrefix(line, "--- FAIL: ") {
			continue
		}
		if strings.HasPrefix(line, "case ") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && disabledtests.ValidSelector(fields[1]) {
				out = append(out, flakequarantine.FailingTest{
					Selector:  fields[1],
					CheckID:   checkID,
					FirstLine: line,
				})
			}
		}
	}
	return out
}

// settleHeavyRedChecks runs culprit bisection, judgment-based flake quarantine
// (bounded by <= 3 per proof run and global cap), auto-revert of culprit landings
// on multi-test or change-caused regressions, and culprit-deduplicated fixer filing.
func (r HeavyRunner) settleHeavyRedChecks(ctx context.Context, run *HeavyRun) error {
	var failingIndices []int
	for i := range run.Checks {
		c := &run.Checks[i]
		isFail := classifyCheckCtx(ctx, checkresult.Observation{
			Check:  c.CheckID,
			Source: checkresult.HeavyCheckWord,
			Word:   c.Result,
		}).Outcome == checkresult.Fail
		if isFail || len(c.Disabled) > 0 {
			failingIndices = append(failingIndices, i)
		}
	}
	if len(failingIndices) == 0 {
		return nil
	}
	// Host ENOSPC is environmental: bisecting, reverting, or filing a fixer would blame a commit.
	for _, idx := range failingIndices {
		if c := run.Checks[idx]; heavyHostNoSpace(c) {
			return Externalf("heavy %s failed on a host out of space (%s); environmental, no commit attributed", c.CheckID, hostNoSpaceText)
		}
	}

	// 1. Find culprit landing commit via FirstRed bisection when base != tip.
	culpritByCheck := make(map[string]string, len(failingIndices))
	attributed := make(map[string]bool, len(failingIndices))
	for _, idx := range failingIndices {
		c := &run.Checks[idx]
		if c.FirstRedLanding != "" {
			culpritByCheck[c.CheckID] = c.FirstRedLanding
			attributed[c.FirstRedLanding] = true
			continue
		}
		culprit := ""
		if run.BaseSHA != "" && run.BaseSHA != run.TipSHA && c.CheckID != "" && !c.GoTimedOut && c.Stalls < 2 {
			red, fault, reason, err := r.FindFirstRed(ctx, *run, *c)
			if err != nil {
				if ctx.Err() != nil || CleanupLost(err) {
					return err
				}
				if c.Detail == "" {
					c.Detail = err.Error()
				}
			} else if !fault && red != "" {
				culprit = red
				c.FirstRedLanding = red
				attributed[red] = true
			} else if reason != "" && c.Detail == "" {
				c.Detail = reason
			}
		}
		if culprit == "" {
			culprit = run.TipSHA
		}
		culpritByCheck[c.CheckID] = culprit
	}

	// Primary culprit for diff inspection: if all failing checks share one culprit,
	// inspect against that culprit's diff; otherwise inspect against the union of
	// changed paths across culprits (or tip if unknown).
	primaryCulprit := ""
	var culpritPaths []string
	seenPath := map[string]bool{}
	seenCulprit := map[string]bool{}
	for _, idx := range failingIndices {
		culprit := culpritByCheck[run.Checks[idx].CheckID]
		if primaryCulprit == "" {
			primaryCulprit = culprit
		}
		if culprit == "" || seenCulprit[culprit] {
			continue
		}
		seenCulprit[culprit] = true
		paths, err := heavyCommitChangedPaths(ctx, r.Root, culprit)
		if err == nil {
			for _, p := range paths {
				if p != "" && !seenPath[p] {
					seenPath[p] = true
					culpritPaths = append(culpritPaths, p)
				}
			}
		}
	}

	// 2. Judge whether the failing tests are unrelated flakes within caps.
	failingTests := extractHeavyFailingTests(ctx, run.Checks)
	checkReads := make(map[string][]string, len(run.Checks))
	for _, c := range run.Checks {
		if len(c.Reads) > 0 {
			checkReads[c.CheckID] = c.Reads
		}
	}
	judgeFn := flakequarantine.Judge
	if r.QuarantineJudge != nil {
		judgeFn = func(in flakequarantine.JudgmentInput) flakequarantine.JudgmentResult {
			res, err := r.QuarantineJudge(ctx, in)
			if err != nil {
				return flakequarantine.JudgmentResult{
					Verdict: flakequarantine.VerdictCausedByChange,
					Reason:  "flake judgment error: " + err.Error(),
					Source:  in.Source,
				}
			}
			return res
		}
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	currentQuarantined := flakequarantine.CountQuarantined(ctx, r.Root, run.TipSHA)
	judgment := judgeFn(flakequarantine.JudgmentInput{
		Source:             flakequarantine.SourcePostGate,
		ChangeSHA:          primaryCulprit,
		ChangedPaths:       culpritPaths,
		CheckReads:         checkReads,
		FailingTests:       failingTests,
		CurrentQuarantined: currentQuarantined,
		PerRunCap:          r.PerRunQuarantineCap,
		GlobalCap:          r.GlobalQuarantineCap,
		Now:                now(),
	})

	if judgment.Verdict == flakequarantine.VerdictUnrelated && len(judgment.QuarantineTargets) > 0 {
		if r.OnQuarantine != nil {
			r.OnQuarantine(ctx, judgment)
		}
		// Attach quarantined tests to the checks (if not already populated) and mark
		// the checks as pass so unrelated candidates can proceed.
		byCheck := map[string][]heavy.DisabledTest{}
		var fallback []heavy.DisabledTest
		for _, qt := range judgment.QuarantineTargets {
			dt := heavy.DisabledTest{
				Selector:  qt.Selector,
				FirstLine: qt.FirstLine,
				Output:    mechanicjob.Slice(qt.Output),
			}
			if qt.CheckID != "" {
				byCheck[qt.CheckID] = append(byCheck[qt.CheckID], dt)
			} else {
				fallback = append(fallback, dt)
			}
		}
		classifiedChecks := make([]checkresult.Result, 0, len(run.Checks))
		for i := range run.Checks {
			c := &run.Checks[i]
			if len(c.Disabled) == 0 {
				if dts := byCheck[c.CheckID]; len(dts) > 0 {
					c.Disabled = dts
				} else if len(fallback) > 0 {
					c.Disabled = fallback
					fallback = nil
				}
			}
			if len(c.Disabled) > 0 {
				c.Result = "pass"
				if c.Detail == "" {
					c.Detail = "quarantined unrelated flake: " + judgment.Reason
				}
			}
			classifiedChecks = append(classifiedChecks, classifyCheckCtx(ctx, checkresult.Observation{
				Check:  c.CheckID,
				Source: checkresult.HeavyCheckWord,
				Word:   c.Result,
			}))
		}
		run.Result = checkresult.Aggregate(checkresult.HeavyOrder, classifiedChecks).Detail
		return nil
	}

	// 3. Not an unrelated flake (multi-test > 3, global cap, unpinnable, or
	// caused by change): NEVER disable tests. Auto-revert culprit landing, or
	// file ONE fixer per culprit landing commit if revert is not possible.
	for i := range run.Checks {
		run.Checks[i].Disabled = nil
	}
	if r.OnQuarantine != nil && len(failingTests) > 0 {
		r.OnQuarantine(ctx, judgment)
	}

	byLanding := map[string][]HeavyCheck{}
	var order []string
	for _, idx := range failingIndices {
		c := run.Checks[idx]
		if classifyCheckCtx(ctx, checkresult.Observation{
			Check:  c.CheckID,
			Source: checkresult.HeavyCheckWord,
			Word:   c.Result,
		}).Outcome != checkresult.Fail {
			continue
		}
		culprit := culpritByCheck[c.CheckID]
		if culprit == "" {
			culprit = run.TipSHA
		}
		if len(byLanding[culprit]) == 0 {
			order = append(order, culprit)
		}
		byLanding[culprit] = append(byLanding[culprit], c)
	}

	var unRevertedOrder []string
	unRevertedByLanding := map[string][]HeavyCheck{}
	for _, culprit := range order {
		checks := byLanding[culprit]
		if r.Revert != nil && culprit != "" && attributed[culprit] {
			replay := func(rctx context.Context, sha, id string) (bool, error) {
				return r.Replay(rctx, sha, id, "revert-check")
			}
			out, err := r.Revert(ctx, run.TipSHA, culprit, checks, replay)
			if err != nil {
				return err
			}
			if out.Reverted != "" {
				for i := range run.Checks {
					if culpritByCheck[run.Checks[i].CheckID] == culprit {
						run.Checks[i].RevertedBy = out.Reverted
					}
				}
				continue
			}
			if out.Dropped != "" {
				continue
			}
			if out.Refused != "" {
				for i := range run.Checks {
					if culpritByCheck[run.Checks[i].CheckID] == culprit {
						run.Checks[i].RevertRefused = out.Refused
					}
				}
				for j := range checks {
					checks[j].RevertRefused = out.Refused
				}
			}
		}
		unRevertedOrder = append(unRevertedOrder, culprit)
		unRevertedByLanding[culprit] = checks
	}

	if r.Fix != nil && len(unRevertedOrder) > 0 {
		unRevertedOrder, err := r.RetainRedRepairs(ctx, run, unRevertedOrder, unRevertedByLanding)
		if err != nil {
			return err
		}
		unRevertedOrder = coalesceChecksByFailure(unRevertedOrder, unRevertedByLanding)
		for _, sha := range unRevertedOrder {
			if err := r.Fix(ctx, sha, unRevertedByLanding[sha]); err != nil {
				return err
			}
		}
	}
	return nil
}
