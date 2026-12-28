package heavyrun

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/checkresult"
	sharedheavy "github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const redReproofAttemptsFile = "heavy-red-reproof-attempts.json"

// RedReproof contains the unresolved receipt evidence and the checks eligible at the proposed tip.
type RedReproof struct {
	Only              []string
	NamedRecovery     bool
	Selectors         []string
	CloseNamedParents bool
	Unresolved        []heavy.HeavyCheck
}

// PlanRedReproof does not spend an attempt. The loop-lock holder rechecks the plan
// and claims each selected check before starting a detached checkout.
func PlanRedReproof(ctx context.Context, root, dir, storePath, tip string) (RedReproof, error) {
	var plan RedReproof
	raw, err := os.ReadFile(filepath.Join(dir, "heavy.json"))
	if os.IsNotExist(err) {
		return plan, nil
	}
	if err != nil {
		return plan, err
	}
	var run heavy.HeavyRun
	if err := json.Unmarshal(raw, &run); err != nil {
		return plan, err
	}
	if run.TipSHA == "" || run.Result != "red" && run.Result != "unknown" {
		return plan, nil
	}
	wm, err := heavy.ReadCheckWatermarks(ctx, root, dir, storePath, nil)
	for _, check := range run.Checks {
		if !UnresolvedRedCheck(ctx, check) || ReceiptRedCheckProved(ctx, root, tip, run.TipSHA, check, wm.Checks) {
			continue
		}
		if check.CarriedRedFrom == "" {
			check.CarriedRedFrom = run.TipSHA
		}
		plan.Unresolved = append(plan.Unresolved, check)
	}
	if err != nil || tip == "" {
		return plan, err
	}
	ledger, err := ReadSelectorReconciliations(dir)
	if err != nil {
		return plan, err
	}
	incompleteParents := map[string]bool{}
	for _, check := range plan.Unresolved {
		if check.ParentCheckID != "" && strings.Contains(check.Detail, "Go test inventory incomplete:") {
			incompleteParents[check.ParentCheckID] = true
		}
	}
	seen := map[string]bool{}
	for _, check := range plan.Unresolved {
		if !fixer.IsNamedGoTestSelector(check.CheckID) {
			continue
		}
		plan.NamedRecovery = true
		if seen[check.CheckID] {
			continue
		}
		seen[check.CheckID] = true
		prior := wm.Checks[check.CheckID]
		if RedCheckProved(ctx, root, tip, check.CarriedRedFrom, check, prior) {
			if check.ParentCheckID != "" && !incompleteParents[check.ParentCheckID] {
				plan.CloseNamedParents = true
			}
			continue
		}
		base := check.CarriedRedFrom
		if prior.LastJudgedCommit != "" && prior.LastJudgedCommit != base {
			if advanced, _ := fixer.TrunkAncestor(ctx, root, base, prior.LastJudgedCommit); advanced {
				base = prior.LastJudgedCommit
			}
		}
		reads := prior.EffectiveReads
		if len(reads) == 0 {
			reads = heavy.EffectiveCheckReads("red", check.Reads, check.ObservedReads)
		}
		affected, err := sharedheavy.NamedSelectorAffected(ctx, root, base, tip, reads)
		if err == nil && (affected || base == tip && tip == check.CarriedRedFrom && check.ParentCheckID == "") &&
			!ledger.attemptedWithoutNewImpact(ctx, root, check.CheckID, base, tip, reads) {
			plan.Selectors = append(plan.Selectors, check.CheckID)
		}
	}
	// A cancelled rolling run can persist a named failure before publishing
	// a receipt. Replay it, but don't infer a parent from a watermark alone.
	for id, prior := range wm.Checks {
		if seen[id] || prior.Status != "red" || !fixer.IsNamedGoTestSelector(id) {
			continue
		}
		plan.NamedRecovery = true
		base := prior.LastJudgedCommit
		if base == "" {
			base = prior.RedSinceCommit
		}
		if affected, err := sharedheavy.NamedSelectorAffected(ctx, root, base, tip, prior.EffectiveReads); err == nil && (affected || base == tip) &&
			!ledger.attemptedWithoutNewImpact(ctx, root, id, base, tip, prior.EffectiveReads) {
			plan.Selectors = append(plan.Selectors, id)
		}
	}
	if plan.NamedRecovery {
		if len(plan.Selectors) == 0 && !plan.CloseNamedParents && len(incompleteParents) > 0 && tip != run.TipSHA {
			// All known named selectors are proved green, but the prior inventory
			// was incomplete so parent closure is blocked. Fall through
			// to one targeted discovery proof of the incomplete parent suite(s).
			plan.NamedRecovery = false
			attempts, err := readRedReproofAttempts(dir)
			if err != nil {
				return plan, err
			}
			for parent := range incompleteParents {
				if !slices.Contains(attempts[tip], parent) {
					plan.Only = append(plan.Only, parent)
				}
			}
			slices.Sort(plan.Only)
			plan.Only = slices.Compact(plan.Only)
			return plan, nil
		}
		slices.Sort(plan.Selectors)
		return plan, nil
	}
	if tip == run.TipSHA || len(plan.Unresolved) == 0 {
		return plan, nil
	}
	if advanced, err := fixer.TrunkAncestor(ctx, root, run.TipSHA, tip); err != nil || !advanced {
		return plan, err
	}
	attempts, err := readRedReproofAttempts(dir)
	if err != nil {
		return plan, err
	}
	decls, err := heavy.ReadActiveHeavyDeclarations(root)
	if err != nil {
		return plan, err
	}
	_, statErr := os.Stat(filepath.Join(dir, heavy.CheckWatermarksFile))
	legacy := os.IsNotExist(statErr)
	diffs := map[string][]string{}
	for _, check := range plan.Unresolved {
		id := check.CheckID
		if id == "" || slices.Contains(attempts[tip], id) {
			continue
		}
		base := check.CarriedRedFrom
		changed, ok := diffs[base]
		if !ok {
			cmd := exec.CommandContext(ctx, "git", "-C", root, "diff", "--name-only", "--no-renames", "-z", base, tip, "--")
			subprocenv.Git(nil, "").Apply(cmd)
			raw, err := cmd.Output()
			if err != nil {
				return plan, err
			}
			changed = strings.Split(string(raw), "\x00")
			diffs[base] = changed
		}
		reads := wm.Checks[id].EffectiveReads
		if len(reads) == 0 || legacy && len(check.Reads) == 0 && len(check.ObservedReads) == 0 {
			reads = decls[id].Reads
		}
		if overlap, _ := heavy.ScopesOverlap(changed, reads); overlap {
			plan.Only = append(plan.Only, id)
		}
	}
	slices.Sort(plan.Only)
	plan.Only = slices.Compact(plan.Only)
	return plan, nil
}

const SelectorReconciliationFile = "selector-reconciliation.json"

type SelectorDisposition struct {
	FailingTip string    `json:"failing_tip"`
	Selector   string    `json:"selector"`
	Tree       string    `json:"tree"`
	Status     string    `json:"status"`
	Reason     string    `json:"reason"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type SelectorReconciliations struct {
	Version      int                            `json:"version"`
	UpdatedAt    time.Time                      `json:"updated_at"`
	Dispositions map[string]SelectorDisposition `json:"dispositions"`
}

func SelectorDispositionKey(tip, selector, tree string) string {
	return tip + "\x00" + selector + "\x00" + tree
}

// ReadSelectorReconciliations reads bounded-attempt evidence separately from proof watermarks.
func ReadSelectorReconciliations(dir string) (SelectorReconciliations, error) {
	ledger := SelectorReconciliations{Version: 1, Dispositions: map[string]SelectorDisposition{}}
	raw, err := os.ReadFile(filepath.Join(dir, SelectorReconciliationFile))
	if os.IsNotExist(err) {
		return ledger, nil
	}
	if err != nil {
		return ledger, err
	}
	if err := json.Unmarshal(raw, &ledger); err != nil {
		return ledger, fmt.Errorf("decode %s: %w", SelectorReconciliationFile, err)
	}
	if ledger.Version != 1 || ledger.Dispositions == nil {
		return ledger, fmt.Errorf("invalid %s version or dispositions", SelectorReconciliationFile)
	}
	return ledger, nil
}

func (l SelectorReconciliations) attemptedWithoutNewImpact(ctx context.Context, root, selector, redTip, tip string, reads []string) bool {
	for _, d := range l.Dispositions {
		// Pending and superseded checks may never have started. They can't suppress a retry.
		if d.Selector != selector || d.Status != "failed" {
			continue
		}
		if _, err := heavy.GitOutput(ctx, root, "merge-base", "--is-ancestor", redTip, d.FailingTip); err != nil {
			continue
		}
		if affected, err := sharedheavy.NamedSelectorAffected(ctx, root, d.FailingTip, tip, reads); err == nil && !affected {
			return true
		}
	}
	return false
}

func readRedReproofAttempts(dir string) (map[string][]string, error) {
	attempts := map[string][]string{}
	raw, err := os.ReadFile(filepath.Join(dir, redReproofAttemptsFile))
	if os.IsNotExist(err) {
		return attempts, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &attempts); err != nil {
		return nil, err
	}
	if attempts == nil {
		attempts = map[string][]string{}
	}
	return attempts, nil
}

// ValidNamedSelectorPass rejects receipts that did not actually finish the test.
func ValidNamedSelectorPass(check HeavyCheck) bool {
	return checkresult.Classify(checkresult.Observation{
		Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result,
	}).Outcome == checkresult.Pass && !check.GoTimedOut && !check.GateFault && check.OutputReadError == "" &&
		check.UnboundPath == "" && check.CarriedRedFrom == "" && (check.Detail == "" || check.Detail == checkresult.DetailPassed)
}

// UnresolvedRedCheck reports whether a heavy check word records a failure or an error:
// the checks a red record must see proved green before the gate clears.
func UnresolvedRedCheck(ctx context.Context, check heavy.HeavyCheck) bool {
	if check.ParentCheckID != "" && fixer.IsNamedGoTestSelector(check.CheckID) {
		return !ValidNamedSelectorPass(check)
	}
	result := classifyCheckCtx(ctx, checkresult.Observation{
		Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result,
	})
	return result.Outcome == checkresult.Fail || result.Detail == checkresult.DetailError
}

// ReceiptRedCheckProved keeps the entire attributed selector group in a red
// receipt until its parent is proved. A targeted aggregate run must not drop
// siblings which passed on its tree but might need replay on the next tree.
func ReceiptRedCheckProved(ctx context.Context, root, tip, redTip string, check HeavyCheck, checks map[string]heavy.CheckWatermark) bool {
	if check.ParentCheckID != "" {
		parent := checks[check.ParentCheckID]
		if parent.Status != "green" || parent.GreenCommit == "" {
			return false
		}
		// The parent is already closed. A later tree is cadence work, not a
		// reason to reopen its old selector failures.
		return namedSelectorProved(ctx, root, tip, parent.GreenTreeSHA, redTip, check, parent)
	}
	return RedCheckProved(ctx, root, tip, redTip, check, checks[check.CheckID])
}

func namedSelectorProved(ctx context.Context, root, tip, tree, redTip string, check HeavyCheck, proof heavy.CheckWatermark) bool {
	if check.CarriedRedFrom != "" {
		redTip = check.CarriedRedFrom
	}
	return sharedheavy.NamedSelectorProofCovers(ctx, root, tip, tree, redTip, proof)
}

// RedCheckProved reports whether the check has covering green watermark evidence.
func RedCheckProved(ctx context.Context, root, tip, redTip string, check heavy.HeavyCheck, proof heavy.CheckWatermark) bool {
	if fixer.IsNamedGoTestSelector(check.CheckID) {
		tree, err := heavy.GitOutput(ctx, root, "rev-parse", tip+"^{tree}")
		return err == nil && namedSelectorProved(ctx, root, tip, tree, redTip, check, proof)
	}
	if proof.Status != "green" || proof.GreenCommit == "" {
		return false
	}
	if check.CarriedRedFrom != "" {
		redTip = check.CarriedRedFrom
	}
	if proof.GreenCommit == redTip {
		runTree, err := heavy.GitOutput(ctx, root, "rev-parse", redTip+"^{tree}")
		currentTree, currentErr := heavy.GitOutput(ctx, root, "rev-parse", tip+"^{tree}")
		if err != nil || currentErr != nil || proof.GreenTreeSHA == "" || proof.GreenTreeSHA != runTree || runTree != currentTree {
			return false
		}
	} else if _, err := heavy.GitOutput(ctx, root, "merge-base", "--is-ancestor", redTip, proof.GreenCommit); err != nil {
		return false
	}
	_, err := heavy.GitOutput(ctx, root, "merge-base", "--is-ancestor", proof.GreenCommit, tip)
	return err == nil
}

func (r HeavyRunner) judgeRedReproof(ctx context.Context, proofDir string, run HeavyRun, unresolved []HeavyCheck) (HeavyRun, error) {
	attempts, err := readRedReproofAttempts(proofDir)
	if err != nil {
		return run, err
	}
	judged := map[string]bool{}
	red := false
	err = r.inTree(ctx, run.TipSHA, func(dir string) error {
		for _, id := range run.TargetedChecks {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Spend the attempt before starting the check, even if the worker dies
			// before it can write a verdict. RunAttempt holds the proof lock.
			attempts[run.TipSHA] = append(attempts[run.TipSHA], id)
			if err := PublishHeavyJSON(proofDir, redReproofAttemptsFile, attempts); err != nil {
				return err
			}
			checks, err := r.Judge(ctx, dir, id)
			if err != nil {
				return err
			}
			if len(checks) != 1 || checks[0].CheckID != id {
				return Externalf("targeted heavy check %s gave no verdict", id)
			}
			check := checks[0]
			outcome := classifyCheckCtx(ctx, checkresult.Observation{Check: id, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome
			if outcome != checkresult.Pass && outcome != checkresult.Fail {
				HeavyStoreWholeStepCheck(ctx, check)
				r.progressf("loop: targeted heavy check %s at %s gave no verdict (%s); keeping prior red evidence\n", id, ShortSHA(run.TipSHA), check.Result)
				continue
			}
			emitted := []HeavyCheck{check}
			if outcome == checkresult.Fail && strings.HasPrefix(id, "go-test") && check.Stalls < 2 && r.SplitGoSuite != nil {
				if split := r.SplitGoSuite(ctx, dir, id, check); len(split) > 0 {
					emitted = split
				}
			}
			if emitted[0].ParentCheckID == id {
				if err := SaveHeavyCheck(ctx, check); err != nil {
					return err
				}
			}
			for _, emittedCheck := range emitted {
				if err := SaveHeavyCheck(ctx, emittedCheck); err != nil {
					return err
				}
				HeavyStoreWholeStepCheck(ctx, emittedCheck)
				run.Checks = append(run.Checks, emittedCheck)
			}
			judged[id] = true
			red = red || outcome == checkresult.Fail
		}
		return nil
	})
	if err != nil {
		return run, err
	}
	for _, check := range unresolved {
		if !judged[check.CheckID] && !judged[check.ParentCheckID] {
			run.Checks = append(run.Checks, check)
			red = true
		}
	}
	run.Result = "green"
	if red {
		run.Result = "red"
	}
	return run, nil
}
