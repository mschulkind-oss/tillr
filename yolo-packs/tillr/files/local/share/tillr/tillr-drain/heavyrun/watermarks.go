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
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/heavy"
)

// WatermarkState holds the in-flight per-check watermark ledger for a
// loop-lock-authorized HeavyRunner attempt.
type WatermarkState struct {
	Dir              string
	Root             string
	Trunk            string
	TipSHA           string
	TipTreeSHA       string
	Store            string
	DeferSettlement  bool
	LastDerivedGreen string
	Now              func() time.Time
	Watermarks       heavy.CheckWatermarks
	ReadFault        error
}

// WatermarkStateKey is the context key carrying *WatermarkState during HeavyRunner.RunAttempt.
type WatermarkStateKey struct{}

func (ws *WatermarkState) now() time.Time {
	if ws != nil && ws.Now != nil {
		return ws.Now()
	}
	return time.Now()
}

// LoadWatermarkState loads or migrates check-watermarks.json at tip, evaluates
// carry-forward for unchanged green checks, and persists any migration or carry-forward.
func LoadWatermarkState(ctx context.Context, root, dir, storePath, tip string, now func() time.Time) (*WatermarkState, error) {
	if now == nil {
		now = time.Now
	}
	activeChecks, err := heavy.ReadActiveHeavyDeclarationsAtCommit(ctx, root, tip)
	if err != nil {
		return nil, err
	}
	_, statErr := os.Stat(filepath.Join(dir, heavy.CheckWatermarksFile))
	migrated := os.IsNotExist(statErr)

	wm, readFault := heavy.ReadCheckWatermarks(ctx, root, dir, storePath, activeChecks)
	if wm.Checks == nil {
		wm.Checks = map[string]heavy.CheckWatermark{}
	}
	if wm.Version == 0 {
		wm.Version = heavy.CheckWatermarksVersion
	}

	var tipTree string
	if root != "" && tip != "" {
		if tree, treeErr := heavy.GitOutput(ctx, root, "rev-parse", tip+"^{tree}"); treeErr == nil {
			tipTree = strings.TrimSpace(tree)
		}
	}

	needPublish := migrated && readFault == nil && len(wm.Checks) > 0
	diffCache := map[string][]string{}
	for id, c := range wm.Checks {
		if fixer.IsNamedGoTestSelector(id) || c.Status != "green" || c.LastJudgedCommit == "" || c.LastJudgedCommit == tip || tip == "" {
			continue
		}
		ancestor, ancErr := fixer.TrunkAncestor(ctx, root, c.LastJudgedCommit, tip)
		if ancErr != nil || !ancestor {
			continue
		}
		changed, ok := diffCache[c.LastJudgedCommit]
		if !ok {
			raw, diffErr := exec.CommandContext(ctx, "git", "-C", root, "diff", "--name-only", "--no-renames", "-z", c.LastJudgedCommit, tip, "--").Output()
			if diffErr != nil {
				continue
			}
			for _, name := range strings.Split(string(raw), "\x00") {
				if name != "" {
					changed = append(changed, name)
				}
			}
			diffCache[c.LastJudgedCommit] = changed
		}
		next := heavy.AdvanceWatermark(c, tip, tipTree, changed, heavy.WatermarkVerdict{}, now())
		if next.GreenCommit == tip && next.LastJudgedCommit == tip {
			wm.Checks[id] = next
			needPublish = true
		}
	}

	if needPublish {
		if err := settleTrunkRecord(ctx, root, "", tip, &wm, now()); err != nil {
			return nil, err
		}
		wm.UpdatedAt = now().UTC()
		if err := PublishHeavyJSON(dir, heavy.CheckWatermarksFile, wm); err != nil {
			return nil, err
		}
	}

	return &WatermarkState{
		Dir:        dir,
		Root:       root,
		TipSHA:     tip,
		TipTreeSHA: tipTree,
		Store:      storePath,
		Now:        now,
		Watermarks: wm,
		ReadFault:  readFault,
	}, nil
}

func (ws *WatermarkState) reportReadFault(ctx context.Context) {
	if ws.ReadFault != nil {
		fmt.Fprintf(heavyDiagWriter(ctx), "heavy: %s read fault: %v\n", heavy.CheckWatermarksFile, ws.ReadFault)
	}
}

func invalidNamedPass(check HeavyCheck) bool {
	return fixer.IsNamedGoTestSelector(check.CheckID) &&
		checkresult.Classify(checkresult.Observation{
			Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result,
		}).Outcome == checkresult.Pass && !ValidNamedSelectorPass(check)
}

// SaveWatermarkCheck updates check-watermarks.json atomically for one completed check
// when ctx carries a loop-lock-authorized WatermarkState.
func SaveWatermarkCheck(ctx context.Context, check HeavyCheck) error {
	if supersede := heavySupersedeFromContext(ctx); supersede != nil {
		supersede.observeCheck(check)
	}
	ws, _ := ctx.Value(WatermarkStateKey{}).(*WatermarkState)
	if ws == nil || check.CheckID == "" || invalidNamedPass(check) {
		return nil
	}
	classified := classifyCheckCtx(ctx, checkresult.Observation{
		Check:  check.CheckID,
		Source: checkresult.HeavyCheckWord,
		Word:   check.Result,
	})
	now := ws.now()
	prior := ws.Watermarks.Checks[check.CheckID]
	next := heavy.AdvanceWatermark(prior, ws.TipSHA, ws.TipTreeSHA, nil, heavy.WatermarkVerdict{
		CheckID:       check.CheckID,
		Outcome:       classified.Outcome,
		Reads:         check.Reads,
		ObservedReads: check.ObservedReads,
		Remember:      check.Remember,
		FailingUnits:  check.FailingUnits,
	}, now)
	ws.Watermarks.Checks[check.CheckID] = next
	if err := settleTrunkRecord(ctx, ws.Root, ws.Trunk, ws.TipSHA, &ws.Watermarks, now); err != nil {
		return err
	}
	ws.Watermarks.UpdatedAt = now.UTC()
	if err := PublishHeavyJSON(ws.Dir, heavy.CheckWatermarksFile, ws.Watermarks); err != nil {
		return err
	}
	if !ws.DeferSettlement {
		derived, err := DeriveGlobalGreen(ctx, ws.Root, ws.Dir, ws.Trunk, ws.Watermarks, now)
		if err != nil {
			return err
		}
		if derived != "" {
			ws.LastDerivedGreen = derived
		}
	}
	return nil
}

// RecordCheckProof advances check-watermarks.json for checks proved on commit (such as
// a fixer or revert landing). Only a loop-lock-authorized HeavyRunner may write.
func (r HeavyRunner) RecordCheckProof(ctx context.Context, commit string, checks []HeavyCheck) error {
	if len(checks) == 0 {
		return r.authorize(ctx)
	}
	_, err := r.RecordCheckProofAndDerive(ctx, commit, checks)
	return err
}

// RecordCheckProofAndDerive advances check-watermarks.json for checks proved on commit
// (or evaluates existing watermarks when checks is empty) and calls DeriveGlobalGreen.
// It returns the newly derived global green commit, or "" when refs/tillr/green did not
// advance. Only a loop-lock-authorized HeavyRunner may write.
func (r HeavyRunner) RecordCheckProofAndDerive(ctx context.Context, commit string, checks []HeavyCheck) (string, error) {
	return r.recordCheckProof(ctx, commit, checks, true)
}

// RecordCheckWatermarks saves targeted proof without substituting it for a full trunk proof.
func (r HeavyRunner) RecordCheckWatermarks(ctx context.Context, commit string, checks []HeavyCheck) error {
	_, err := r.recordCheckProof(ctx, commit, checks, false)
	return err
}

func (r HeavyRunner) recordCheckProof(ctx context.Context, commit string, checks []HeavyCheck, derive bool) (string, error) {
	if err := r.authorize(ctx); err != nil {
		return "", err
	}
	dir, err := HeavyDirectory(ctx, r.Root)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	nowFn := r.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	var ws *WatermarkState
	proofTree, err := heavy.GitOutput(ctx, r.Root, "rev-parse", commit+"^{tree}")
	if err != nil {
		return "", err
	}
	if derive {
		tip := commit
		if len(checks) == 0 || slices.ContainsFunc(checks, func(check HeavyCheck) bool { return fixer.IsNamedGoTestSelector(check.CheckID) }) {
			trunk := r.Trunk
			if trunk == "" {
				trunk, err = ConfiguredTrunkRef(r.Root)
				if err != nil {
					return "", err
				}
			}
			if !strings.HasPrefix(trunk, "refs/") {
				trunk = "refs/heads/" + trunk
			}
			tip, err = heavy.GitOutput(ctx, r.Root, "rev-parse", trunk+"^{commit}")
			if err != nil {
				return "", err
			}
		}
		ws, err = LoadWatermarkState(ctx, r.Root, dir, r.Store, tip, nowFn)
	} else {
		ws = &WatermarkState{}
		ws.Watermarks, err = heavy.ReadCheckWatermarks(ctx, r.Root, dir, r.Store, nil)
	}
	if err != nil {
		return "", err
	}
	ws.reportReadFault(ctx)
	var redRun HeavyRun
	if raw, err := os.ReadFile(filepath.Join(dir, "heavy.json")); err == nil {
		if err := json.Unmarshal(raw, &redRun); err != nil {
			return "", err
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	namedParents := map[string]bool{}
	if redRun.Result == "red" || redRun.Result == "unknown" {
		for _, check := range redRun.Checks {
			if check.ParentCheckID != "" && fixer.IsNamedGoTestSelector(check.CheckID) && UnresolvedRedCheck(ctx, check) {
				namedParents[check.ParentCheckID] = true
			}
		}
	}
	now := nowFn()
	updated := false
	for _, check := range checks {
		if check.CheckID == "" || invalidNamedPass(check) {
			continue
		}
		classified := classifyCheckCtx(ctx, checkresult.Observation{
			Check:  check.CheckID,
			Source: checkresult.HeavyCheckWord,
			Word:   check.Result,
		})
		// A landing's aggregate pass is not evidence that each named test ran.
		if classified.Outcome == checkresult.Pass && namedParents[check.CheckID] {
			continue
		}
		prior := ws.Watermarks.Checks[check.CheckID]
		if derive && fixer.IsNamedGoTestSelector(check.CheckID) && prior.LastJudgedCommit != "" {
			if _, err := heavy.GitOutput(ctx, r.Root, "merge-base", "--is-ancestor", prior.LastJudgedCommit, commit); err != nil {
				continue
			}
		}
		if !derive && prior.LastJudgedCommit != "" {
			// A resumed or out-of-order landing must not replace a newer verdict.
			if _, err := heavy.GitOutput(ctx, r.Root, "merge-base", "--is-ancestor", commit, prior.LastJudgedCommit); err == nil {
				continue
			}
		}
		ws.Watermarks.Checks[check.CheckID] = heavy.AdvanceWatermark(prior, commit, proofTree, nil, heavy.WatermarkVerdict{
			CheckID:       check.CheckID,
			Outcome:       classified.Outcome,
			Reads:         check.Reads,
			ObservedReads: check.ObservedReads,
			Remember:      check.Remember,
			FailingUnits:  check.FailingUnits,
		}, now)
		updated = true
	}
	if derive && ws.ReadFault == nil && (len(checks) == 0 || slices.ContainsFunc(checks, func(check HeavyCheck) bool {
		return fixer.IsNamedGoTestSelector(check.CheckID)
	})) {
		ws.Trunk = r.Trunk
		closed, err := ws.closeNamedSelectorParents(ctx, redRun, now)
		if err != nil {
			return "", err
		}
		updated = updated || closed
	}
	if updated {
		if err := settleTrunkRecord(ctx, r.Root, r.Trunk, ws.TipSHA, &ws.Watermarks, now); err != nil {
			return "", err
		}
		ws.Watermarks.UpdatedAt = now.UTC()
		if err := PublishHeavyJSON(dir, heavy.CheckWatermarksFile, ws.Watermarks); err != nil {
			return "", err
		}
	}
	if !derive {
		return "", nil
	}
	if r.RepairReproof {
		return deriveGlobalGreen(ctx, r.Root, dir, r.Trunk, ws.Watermarks, now, commit)
	}
	return DeriveGlobalGreen(ctx, r.Root, dir, r.Trunk, ws.Watermarks, now)
}

// settleTrunkRecord updates the current-tip color from complete required-check coverage.
func settleTrunkRecord(ctx context.Context, root, trunkRef, tip string, wm *heavy.CheckWatermarks, now time.Time) error {
	if tip == "" || wm == nil {
		return nil
	}
	if trunkRef == "" {
		var err error
		trunkRef, err = ConfiguredTrunkRef(root)
		if err != nil {
			return err
		}
	}
	if !strings.HasPrefix(trunkRef, "refs/") {
		trunkRef = "refs/heads/" + trunkRef
	}
	current, err := heavy.GitOutput(ctx, root, "rev-parse", trunkRef+"^{commit}")
	if err != nil {
		return err
	}
	if current != tip {
		return nil
	}
	decls, err := heavy.ReadActiveHeavyDeclarationsAtCommit(ctx, root, tip)
	if err != nil {
		return err
	}
	failing := []string{}
	allGreen := len(decls) > 0
	for id := range decls {
		check, ok := wm.Checks[id]
		if ok && check.Status == "red" && check.LastJudgedCommit == tip {
			failing = append(failing, id)
		}
		if !ok || check.Status != "green" || check.GreenCommit != tip {
			allGreen = false
		}
	}
	slices.Sort(failing)
	prior := wm.Trunk
	next := heavy.Trunk{TipSHA: tip, GreenSHA: prior.GreenSHA}
	if allGreen {
		next.Green = true
		next.GreenSHA = tip
	} else if len(failing) > 0 {
		next.RedSinceAt = now.UTC()
		if prior.TipSHA == tip && !prior.RedSinceAt.IsZero() {
			next.RedSinceAt = prior.RedSinceAt
		}
		next.FailingChecks = failing
	}
	wm.Trunk = next
	return nil
}

// closeNamedSelectorParents uses the complete red receipt, not just the selectors
// in this call. Keep that receipt unchanged; selector closure is ordinary validated proof.
func (ws *WatermarkState) closeNamedSelectorParents(ctx context.Context, run HeavyRun, now time.Time) (bool, error) {
	if run.TipSHA == "" || run.Result != "red" && run.Result != "unknown" || ws.TipTreeSHA == "" {
		return false, nil
	}
	groups := map[string][]HeavyCheck{}
	blocked := map[string]bool{}
	for _, check := range run.Checks {
		outcome := classifyCheckCtx(ctx, checkresult.Observation{
			Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result,
		}).Outcome
		if outcome != checkresult.Pass {
			blocked[check.CheckID] = true
		}
		if check.ParentCheckID != "" && strings.Contains(check.Detail, "Go test inventory incomplete:") {
			blocked[check.ParentCheckID] = true
		}
		if check.ParentCheckID != "" && UnresolvedRedCheck(ctx, check) {
			groups[check.ParentCheckID] = append(groups[check.ParentCheckID], check)
		}
	}
	if len(groups) == 0 {
		return false, nil
	}
	trunk := ws.Trunk
	if trunk == "" {
		var err error
		trunk, err = ConfiguredTrunkRef(ws.Root)
		if err != nil {
			return false, err
		}
	}
	if !strings.HasPrefix(trunk, "refs/") {
		trunk = "refs/heads/" + trunk
	}
	tree, err := heavy.GitOutput(ctx, ws.Root, "rev-parse", trunk+"^{tree}")
	if err != nil || tree != ws.TipTreeSHA {
		return false, err
	}
	active, err := heavy.ReadActiveHeavyDeclarationsAtCommit(ctx, ws.Root, ws.TipSHA)
	if err != nil {
		return false, err
	}
	updated := false
	for parent, selectors := range groups {
		decl, ok := active[parent]
		if !ok || blocked[parent] {
			continue
		}
		prior := ws.Watermarks.Checks[parent]
		if slices.ContainsFunc(selectors, func(check HeavyCheck) bool {
			redTip := check.CarriedRedFrom
			if redTip == "" {
				redTip = run.TipSHA
			}
			if prior.Status == "red" && prior.LastJudgedCommit != "" {
				if _, err := heavy.GitOutput(ctx, ws.Root, "merge-base", "--is-ancestor", prior.LastJudgedCommit, redTip); err != nil {
					return true
				}
			}
			return !fixer.IsNamedGoTestSelector(check.CheckID) ||
				!namedSelectorProved(ctx, ws.Root, ws.TipSHA, ws.TipTreeSHA, redTip, check, ws.Watermarks.Checks[check.CheckID])
		}) {
			continue
		}
		if prior.Status == "green" && prior.GreenCommit == ws.TipSHA {
			continue
		}
		closed := heavy.AdvanceWatermark(prior, ws.TipSHA, ws.TipTreeSHA, nil, heavy.WatermarkVerdict{
			CheckID: parent, Outcome: checkresult.Pass, Reads: decl.Reads, Remember: decl.Remember,
		}, now)
		ws.Watermarks.Checks[parent] = closed
		updated = true
	}
	return updated, nil
}

// Compare both refs in one Git transaction for an exact-tip proof. Landing uses
// a separate publication lock, so a prior rev-parse does not fence the write.
func updateGreenRef(ctx context.Context, root, trunk, tip, old, exactTip string) error {
	if exactTip == "" {
		_, err := heavy.GitOutput(ctx, root, "update-ref", GreenRef, tip, old)
		return err
	}
	if !strings.HasPrefix(trunk, "refs/") {
		trunk = "refs/heads/" + trunk
	}
	cmd := exec.CommandContext(ctx, "git", "-C", root, "update-ref", "--stdin")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("verify %s %s\nupdate %s %s %s\n", trunk, exactTip, GreenRef, tip, old))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("advancing exact-tip green ref: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// AdvanceGreenRef applies the runner's green compare-and-swap, also verifying
// the trunk ref when the verdict belongs to a repair reproof.
func (r HeavyRunner) AdvanceGreenRef(ctx context.Context, tip, old string) error {
	if err := r.authorize(ctx); err != nil {
		return err
	}
	exactTip := ""
	if r.RepairReproof {
		exactTip = tip
	}
	return updateGreenRef(ctx, r.Root, r.Trunk, tip, old, exactTip)
}

// DeriveGlobalGreen computes the oldest green_commit along trunk's first-parent history
// across active required heavy checks and advances refs/tillr/green, green-<commit>.json,
// and green.json only when strictly newer and no active required check has an empty green_commit.
func DeriveGlobalGreen(ctx context.Context, root, dir, trunk string, wm heavy.CheckWatermarks, now time.Time) (string, error) {
	return deriveGlobalGreen(ctx, root, dir, trunk, wm, now, "")
}

func deriveGlobalGreen(ctx context.Context, root, dir, trunk string, wm heavy.CheckWatermarks, now time.Time, exactTip string) (string, error) {
	if root == "" {
		return "", nil
	}
	trunkRef := trunk
	if trunkRef == "" {
		var cfgErr error
		if trunkRef, cfgErr = ConfiguredTrunkRef(root); cfgErr != nil {
			return "", cfgErr
		}
	}
	if !strings.HasPrefix(trunkRef, "refs/") {
		trunkRef = "refs/heads/" + trunkRef
	}

	tipSHA, err := heavy.GitOutput(ctx, root, "rev-parse", trunkRef+"^{commit}")
	if err != nil {
		return "", err
	}
	activeChecks, err := heavy.ReadActiveHeavyDeclarationsAtCommit(ctx, root, tipSHA)
	if err != nil {
		return "", err
	}
	if len(activeChecks) == 0 {
		return "", nil
	}
	requiredIDs := make([]string, 0, len(activeChecks))
	for id := range activeChecks {
		requiredIDs = append(requiredIDs, id)
	}
	slices.Sort(requiredIDs)

	needed := make(map[string]struct{}, len(requiredIDs))
	for _, id := range requiredIDs {
		c, ok := wm.Checks[id]
		if !ok || c.GreenCommit == "" {
			return "", nil
		}
		needed[c.GreenCommit] = struct{}{}
	}

	raw, err := heavy.GitOutput(ctx, root, "rev-list", "--first-parent", tipSHA)
	if err != nil {
		return "", err
	}
	commits := strings.Fields(raw)
	indexOf := make(map[string]int, len(commits))
	for i, sha := range commits {
		indexOf[sha] = i
	}
	oldestIdx := -1
	oldestSHA := ""
	for sha := range needed {
		idx, ok := indexOf[sha]
		if !ok {
			return "", nil
		}
		if idx > oldestIdx {
			oldestIdx = idx
			oldestSHA = sha
		}
	}
	if oldestSHA == "" || (exactTip != "" && (tipSHA != exactTip || oldestSHA != exactTip)) {
		return "", nil
	}

	old, err := heavy.Green(ctx, root)
	if err != nil {
		return "", err
	}
	isAnc := true
	if old != "" && old != oldestSHA {
		anc, ancErr := fixer.TrunkAncestor(ctx, root, old, oldestSHA)
		if ancErr != nil || !anc {
			isAnc = false
		}
	}
	in := heavy.AdvanceGreenRefInput{OldGreen: old, CandidateGreen: oldestSHA, TipCommit: tipSHA, IsAncestorOfOld: isAnc}
	var tr heavy.TransitionResult
	var stepErr error
	switch heavy.GreenRefStateForCommit(old, tipSHA, isAnc) {
	case heavy.StateGreenRefAbsent:
		tr, stepErr = heavy.Step(ctx, heavy.StateGreenRefAbsent, heavy.EventAdvanceGreenRef, in, heavy.DefaultHandlers{})
	case heavy.StateGreenRefAtTip:
		tr, stepErr = heavy.Step(ctx, heavy.StateGreenRefAtTip, heavy.EventAdvanceGreenRef, in, heavy.DefaultHandlers{})
	case heavy.StateGreenRefRewritten:
		tr, stepErr = heavy.Step(ctx, heavy.StateGreenRefRewritten, heavy.EventAdvanceGreenRef, in, heavy.DefaultHandlers{})
	default:
		tr, stepErr = heavy.Step(ctx, heavy.StateGreenRefBehind, heavy.EventAdvanceGreenRef, in, heavy.DefaultHandlers{})
	}
	if stepErr != nil {
		return "", stepErr
	}
	advOut, _ := tr.Output.(heavy.AdvanceGreenRefOutput)
	if !advOut.ShouldAdvance {
		return "", nil
	}

	treeSHA, err := heavy.GitOutput(ctx, root, "rev-parse", advOut.TargetCommit+"^{tree}")
	if err != nil {
		return "", err
	}
	if now.IsZero() {
		now = time.Now()
	}
	proof := heavy.GreenProof{
		Commit:   advOut.TargetCommit,
		ProvedAt: now.UTC(),
		Passed:   requiredIDs,
		TreeSHA:  strings.TrimSpace(treeSHA),
	}
	if err := PublishHeavyJSON(dir, "green-"+advOut.TargetCommit+".json", proof); err != nil {
		return "", err
	}
	if err := updateGreenRef(ctx, root, trunk, advOut.TargetCommit, advOut.CASOld, exactTip); err != nil {
		return "", err
	}
	if err := PublishHeavyJSON(dir, "green.json", proof); err != nil {
		return "", err
	}
	return advOut.TargetCommit, nil
}

// RecordFixerItems records the active fixer item ID on matching red checks in
// check-watermarks.json. Only a loop-lock-authorized HeavyRunner may write.
func (r HeavyRunner) RecordFixerItems(ctx context.Context, fixerID string, checks []HeavyCheck) error {
	if err := r.authorize(ctx); err != nil {
		return err
	}
	if fixerID == "" || len(checks) == 0 {
		return nil
	}
	dir, err := HeavyDirectory(ctx, r.Root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	nowFn := r.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	activeChecks, err := heavy.ReadActiveHeavyDeclarations(r.Root)
	if err != nil {
		return err
	}
	wm, _ := heavy.ReadCheckWatermarks(ctx, r.Root, dir, r.Store, activeChecks)
	if wm.Checks == nil {
		wm.Checks = map[string]heavy.CheckWatermark{}
	}
	if wm.Version == 0 {
		wm.Version = heavy.CheckWatermarksVersion
	}
	changed := false
	for _, check := range checks {
		if check.CheckID == "" {
			continue
		}
		c, ok := wm.Checks[check.CheckID]
		if ok && c.Status == "red" && c.FixerItem != fixerID {
			c.FixerItem = fixerID
			wm.Checks[check.CheckID] = c
			changed = true
		}
	}
	if !changed {
		return nil
	}
	wm.UpdatedAt = nowFn().UTC()
	return PublishHeavyJSON(dir, heavy.CheckWatermarksFile, wm)
}
