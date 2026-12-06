package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/contradictions"
	"github.com/mschulkind-oss/tillr-drain/internal/flakequarantine"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanicjob"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func (l *Loop) gateResultsStoreDir(ctx context.Context) (string, error) {
	if l.cfg.GateResultsStore != "" {
		return l.cfg.GateResultsStore, nil
	}
	if l.cfg.Root == "" {
		return "", nil
	}
	dotGit := filepath.Join(l.cfg.Root, ".git")
	if info, err := os.Stat(dotGit); err == nil && info.IsDir() {
		return filepath.Join(dotGit, "tillr-gate", "results"), nil
	}
	if _, commonDir, ok := boundaryPkg.GitLayoutFast(l.cfg.Root); ok {
		return filepath.Join(commonDir, "tillr-gate", "results"), nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", l.cfg.Root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	raw, err := cmd.Output()
	if err != nil {
		return "", err
	}
	commonDir := strings.TrimSpace(string(raw))
	if commonDir == "" {
		return "", nil
	}
	return filepath.Join(commonDir, "tillr-gate", "results"), nil
}

// migrateDisabledMarkers moves any pre-existing `<results-store>/disabled/*.json`
// whole-check markers into the trunk tip's `[gate] disabled_tests` list once, then
// deletes the store markers, copied logs, and legacy `enabled/` / `resolved/` directories.
func (l *Loop) migrateDisabledMarkers(ctx context.Context) {
	if l == nil || l.nonLanding || l.cfg.Root == "" || l.isRestartReplaced() {
		return
	}
	migrateCtx := context.WithoutCancel(ctx)
	storeDir, err := l.gateResultsStoreDir(migrateCtx)
	if err != nil || storeDir == "" {
		return
	}
	disabledDir := filepath.Join(storeDir, "disabled")
	dirEntries, err := os.ReadDir(disabledDir)
	if err != nil || len(dirEntries) == 0 {
		return
	}
	var jsonNames []string
	for _, entry := range dirEntries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		jsonNames = append(jsonNames, name)
	}
	if len(jsonNames) == 0 {
		return
	}
	sort.Strings(jsonNames)

	type pendingMarker struct {
		path   string
		marker checkresult.DisabledMarker
		entry  disabledtests.Entry
	}
	var pending []pendingMarker
	for _, name := range jsonNames {
		fullPath := filepath.Join(disabledDir, name)
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var marker checkresult.DisabledMarker
		if err := json.Unmarshal(raw, &marker); err != nil {
			l.reportf("loop: ignoring unreadable disabled marker %s: %v\n", name, err)
			continue
		}
		marker.CheckID = strings.TrimSpace(marker.CheckID)
		if marker.CheckID == "" || !disabledtests.ValidSelector(marker.CheckID) {
			continue
		}
		pending = append(pending, pendingMarker{
			path:   fullPath,
			marker: marker,
			entry: disabledtests.Entry{
				Selector:  marker.CheckID,
				Source:    disabledtests.SourceTrunkProof,
				FirstLine: firstNonEmptyLine(marker.FailLogRef),
			},
		})
	}
	if len(pending) == 0 {
		return
	}

	tip, err := heavyGitOutput(migrateCtx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
	if err != nil {
		return
	}
	tipCfg := settings.Settings{}
	if tomlBytes, terr := exec.CommandContext(migrateCtx, "git", "-C", l.cfg.Root, "show", tip+":.tillr.toml").Output(); terr == nil {
		if tmpDir, derr := os.MkdirTemp("", "tillr-migrate-cfg-"); derr == nil {
			if os.WriteFile(filepath.Join(tmpDir, ".tillr.toml"), tomlBytes, 0o644) == nil {
				if parsedCfg, rerr := settings.Read(tmpDir); rerr == nil {
					tipCfg = parsedCfg
				}
			}
			_ = os.RemoveAll(tmpDir)
		}
	}
	tipList, err := disabledListAt(migrateCtx, l.cfg.Root, tip, filepath.ToSlash(tipCfg.DisabledTestsPath()))
	if err != nil {
		l.reportf("loop: migrating disabled markers: reading %s at %s: %v\n", tipCfg.DisabledTestsPath(), shortSHA(tip), err)
		return
	}
	toAdd := make([]disabledtests.Entry, 0, len(pending))
	for _, p := range pending {
		toAdd = append(toAdd, p.entry)
	}
	_, added := tipList.Add(toAdd)

	if len(added) > 0 {
		if l.cfg.LaneRoot == "" || l.cfg.Steps == nil {
			return
		}
		l.heavyState.RevertMu.Lock()
		tip, err = heavyGitOutput(migrateCtx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
		if err != nil {
			l.heavyState.RevertMu.Unlock()
			l.reportf("loop: migrating disabled markers: reading %s: %v\n", l.trunkRef(), err)
			return
		}
		work := filepath.Join(l.cfg.LaneRoot, ".disable", "migrate-worktree")
		_ = l.removeRevertTree(work)
		if mkErr := os.MkdirAll(filepath.Dir(work), 0o755); mkErr != nil {
			l.heavyState.RevertMu.Unlock()
			l.reportf("loop: migrating disabled markers: %v\n", mkErr)
			return
		}
		if wtErr := withWorktreeRegistryLock(migrateCtx, l.cfg.Root, func() error {
			_, addErr := heavyGitOutput(migrateCtx, l.cfg.Root, "worktree", "add", "--detach", work, tip)
			return addErr
		}); wtErr != nil {
			l.heavyState.RevertMu.Unlock()
			l.reportf("loop: migrating disabled markers: checking out %s: %v\n", shortSHA(tip), wtErr)
			return
		}
		cleanupWork := func() {
			_ = l.removeRevertTree(work)
			l.heavyState.RevertMu.Unlock()
		}
		cfg, cfgErr := settings.Read(work)
		if cfgErr != nil {
			cleanupWork()
			l.reportf("loop: migrating disabled markers: reading settings at %s: %v\n", shortSHA(tip), cfgErr)
			return
		}
		listPath := filepath.Join(work, filepath.FromSlash(cfg.DisabledTestsPath()))
		list, loadErr := disabledtests.Load(listPath)
		if loadErr != nil {
			cleanupWork()
			l.reportf("loop: migrating disabled markers: %v\n", loadErr)
			return
		}
		next, addedNow := list.Add(toAdd)
		if len(addedNow) > 0 {
			data, mErr := next.Marshal()
			if mErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", mErr)
				return
			}
			if mkErr := os.MkdirAll(filepath.Dir(listPath), 0o755); mkErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", mkErr)
				return
			}
			if wErr := os.WriteFile(listPath, data, 0o644); wErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", wErr)
				return
			}
			var body strings.Builder
			for _, e := range addedNow {
				body.WriteString("- " + e.Selector)
				if e.FirstLine != "" {
					body.WriteString(": " + e.FirstLine)
				}
				body.WriteString("\n")
			}
			message := fmt.Sprintf("chore(gate): disable tests that failed the trunk proof of %s\n\n%s\n%s: trunk-proof %s\n", shortSHA(tip), body.String(), DisableTrailer, tip)
			if _, aErr := heavyGitOutput(migrateCtx, work, "add", "--", filepath.ToSlash(cfg.DisabledTestsPath())); aErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: staging list: %v\n", aErr)
				return
			}
			if _, cErr := heavyGitOutput(migrateCtx, work, "commit", "-q", "-m", message); cErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: committing list: %v\n", cErr)
				return
			}
			head, hErr := heavyGitOutput(migrateCtx, work, "rev-parse", "HEAD")
			if hErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", hErr)
				return
			}
			candidate := Candidate{
				ItemID:   DisableItemID(tip),
				LaneID:   "disable",
				RunID:    "run-disable-" + shortSHA(tip) + "-" + shortSHA(tip),
				Worktree: work,
				BaseSHA:  tip,
				HeadSHA:  head,
			}
			gate, gErr := l.cfg.Steps.Gate(migrateCtx, candidate)
			if gErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: fast gate error: %v\n", gErr)
				return
			}
			if gate.Outcome != GatePassed && gate.Outcome != GatePassedInherited {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: fast gate did not pass (%s)\n", gate.Outcome)
				return
			}
			if candidate.ObservedTrunk, err = heavyGitOutput(migrateCtx, l.cfg.Root, "rev-parse", l.trunkRef()); err != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", err)
				return
			}
			landed, lErr := l.landWithActions(migrateCtx, candidate)
			if lErr != nil || landed.Result != LandLanded {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: landing failed (%v / %s)\n", lErr, landed.Result)
				return
			}
			l.reportf("loop: migrated %d store disabled marker(s) into %s\n", len(addedNow), shortSHA(landed.TrunkAfter))
		}
		cleanupWork()
	}

	// All readable markers' CheckIDs are now on the trunk tip's list: delete the
	// store markers, copied logs, and legacy enabled/ and resolved/ directories.
	for _, p := range pending {
		_ = os.Remove(p.path)
		for _, logRef := range []string{p.marker.PassLogRef, p.marker.FailLogRef} {
			if logRef != "" && isSubpath(logRef, disabledDir) {
				_ = os.Remove(logRef)
			}
		}
	}
	if remaining, err := os.ReadDir(disabledDir); err == nil {
		for _, entry := range remaining {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".log") {
				_ = os.Remove(filepath.Join(disabledDir, entry.Name()))
			}
		}
	}
	_ = os.Remove(disabledDir)
	_ = os.RemoveAll(filepath.Join(storeDir, "enabled"))
	_ = os.RemoveAll(filepath.Join(storeDir, "resolved"))
}

func (l *Loop) judgeFlakes(ctx context.Context, in flakequarantine.JudgmentInput) flakequarantine.JudgmentResult {
	if l.cfg.FlakeJudge != nil {
		res, err := l.cfg.FlakeJudge(ctx, in)
		if err != nil {
			return flakequarantine.JudgmentResult{
				Verdict: flakequarantine.VerdictCausedByChange,
				Reason:  "flake judgment error: " + err.Error(),
				Source:  in.Source,
			}
		}
		return res
	}
	return flakequarantine.Judge(in)
}

func (l *Loop) recordFlakeJudgmentEvent(ctx context.Context, itemID, runID string, res flakequarantine.JudgmentResult) {
	if l.cfg.Store == "" {
		return
	}
	kind := flakequarantine.FlakeClaimRejectedKind
	if res.Verdict == flakequarantine.VerdictUnrelated {
		kind = flakequarantine.FlakeQuarantineEventKind
	}
	targets := res.QuarantineTargets
	if len(targets) == 0 {
		targets = res.CausedTargets
	}
	selectors := make([]string, 0, len(targets))
	for _, t := range targets {
		selectors = append(selectors, t.Selector)
	}
	objType, objID := "trunk", res.ChangeSHA
	if itemID != "" {
		objType, objID = "item", itemID
	} else if objID == "" {
		objID = res.Source
	}
	payloadMap := map[string]any{
		"source":        res.Source,
		"verdict":       string(res.Verdict),
		"reason":        res.Reason,
		"change_sha":    res.ChangeSHA,
		"changed_paths": res.ChangedPaths,
		"selectors":     selectors,
	}
	if itemID != "" {
		payloadMap["item_id"] = itemID
	}
	if runID != "" {
		payloadMap["run_id"] = runID
	}
	if res.WorkerEvidence != "" {
		payloadMap["worker_evidence"] = res.WorkerEvidence
	}
	payload, err := json.Marshal(payloadMap)
	if err != nil {
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return
	}
	defer s.Close()
	now := l.nowTimeUTC()
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       kind,
			ObjectType: objType,
			ObjectID:   &objID,
			At:         now,
			Payload:    payload,
		})
		return err
	})
}

// disableContradictedTests lands the tests a landing gate or replay saw pass and fail on the
// identical unit content key (D-GR21) in the tracked disabled list, files their repair, and
// clears each outbox record once its tests are landed. A record that cannot land stays for
// the next pass.
func (l *Loop) disableContradictedTests(ctx context.Context) {
	if l.cfg.Root == "" {
		return
	}
	dir, err := contradictions.Dir(ctx, l.cfg.Root)
	if err != nil {
		return
	}
	for _, rec := range contradictions.Pending(dir) {
		res := flakequarantine.JudgmentResult{
			Verdict:        flakequarantine.VerdictUnrelated,
			Reason:         "the identical unit content key passed and failed (D-GR21)",
			Source:         flakequarantine.SourceContradiction,
			EvaluatedAt:    l.nowTimeUTC(),
			WorkerEvidence: "unit key " + rec.Key,
		}
		for _, t := range rec.Tests {
			res.QuarantineTargets = append(res.QuarantineTargets, flakequarantine.FailingTest{
				Selector: t.Selector, FirstLine: t.FirstLine, Output: t.Output,
			})
		}
		if err := l.quarantineJudgedFlakes(ctx, "", "", "", res); err != nil {
			l.reportf("loop: contradiction on unit key %s not disabled yet: %v\n", rec.Key, err)
			continue
		}
		contradictions.Clear(rec)
	}
}

// quarantineJudgedFlakes records judgment evidence, quarantines the unrelated failing
// tests in disabled-tests.json (when root/trunk is available), and files one
// deduplicated flake-repair item.
func (l *Loop) quarantineJudgedFlakes(ctx context.Context, itemID, runID, tipSHA string, res flakequarantine.JudgmentResult) error {
	l.recordFlakeJudgmentEvent(ctx, itemID, runID, res)
	if res.Verdict != flakequarantine.VerdictUnrelated || len(res.QuarantineTargets) == 0 {
		return nil
	}
	dts := make([]heavy.DisabledTest, 0, len(res.QuarantineTargets))
	for _, qt := range res.QuarantineTargets {
		out := qt.Output
		if out == "" && res.WorkerEvidence != "" {
			out = "worker evidence: " + res.WorkerEvidence
		}
		if out == "" {
			out = res.Reason
		}
		dts = append(dts, heavy.DisabledTest{
			Selector:  qt.Selector,
			FirstLine: qt.FirstLine,
			Output:    mechanicjob.Slice(out),
		})
	}
	if tipSHA == "" && l.cfg.Root != "" {
		tipSHA, _ = heavyGitOutput(ctx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
	}
	if tipSHA == "" {
		tipSHA = res.ChangeSHA
	}
	run := HeavyRun{
		TipSHA: tipSHA,
		Checks: []HeavyCheck{{
			CheckID:  "flake-quarantine",
			Result:   "pass",
			Disabled: dts,
		}},
	}
	return l.landDisabledTests(ctx, run)
}

func (l *Loop) preGateChangedPaths(ctx context.Context, candidate Candidate, gate GateOutcome) []string {
	if len(gate.CandidateChangedPaths) > 0 {
		return gate.CandidateChangedPaths
	}
	if len(gate.SuspectPaths) > 0 {
		return gate.SuspectPaths
	}
	if len(candidate.CandidateChangedPaths) > 0 {
		return candidate.CandidateChangedPaths
	}
	if candidate.BaseSHA != "" && candidate.Worktree != "" {
		if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
			if paths, err := ps.changedPaths(candidate); err == nil && len(paths) > 0 {
				return paths
			}
		} else if paths := candidateChangedPaths(ctx, candidate); len(paths) > 0 {
			return paths
		}
	}
	return nil
}

func (l *Loop) tryPreGateFlakeQuarantine(ctx context.Context, candidate *Candidate, gate GateOutcome) (bool, error) {
	if candidate == nil {
		return false, nil
	}
	var failing []flakequarantine.FailingTest
	seen := map[string]bool{}
	add := func(ft flakequarantine.FailingTest) {
		if ft.Selector == "" || seen[ft.Selector] {
			return
		}
		seen[ft.Selector] = true
		failing = append(failing, ft)
	}
	claimBySel := map[string]FlakeClaimEntry{}
	var evidenceParts []string
	for _, cl := range candidate.FlakeClaims {
		if cl.Selector != "" {
			claimBySel[cl.Selector] = cl
		}
		if strings.TrimSpace(cl.Evidence) != "" {
			evidenceParts = append(evidenceParts, cl.Selector+": "+strings.TrimSpace(cl.Evidence))
		}
	}
	for _, id := range gate.FailingChecks {
		if logPath := strings.TrimSpace(gate.CheckLogs[id]); logPath != "" {
			for _, fc := range readTriageBlock(logPath) {
				for _, c := range fc.Cases {
					sel := c.Name
					if !disabledtests.ValidSelector(sel) && strings.HasPrefix(id, goTestPrefix) {
						sel = id + ":" + c.Name
					}
					if disabledtests.ValidSelector(sel) {
						ft := flakequarantine.FailingTest{
							Selector:  sel,
							CheckID:   id,
							FirstLine: c.Assertion,
						}
						if cl, ok := claimBySel[sel]; ok && ft.Output == "" {
							ft.Output = cl.Output
						}
						add(ft)
					}
				}
			}
		}
		if disabledtests.ValidSelector(id) {
			ft := flakequarantine.FailingTest{
				Selector:  id,
				CheckID:   id,
				FirstLine: gate.RepairDetail,
			}
			if cl, ok := claimBySel[id]; ok {
				ft.Output = cl.Output
			}
			add(ft)
		}
	}
	for _, cl := range candidate.FlakeClaims {
		if disabledtests.ValidSelector(cl.Selector) {
			add(flakequarantine.FailingTest{
				Selector:  cl.Selector,
				FirstLine: firstLineStr(cl.Output),
				Output:    cl.Output,
			})
		}
	}
	if len(failing) == 0 {
		return false, nil
	}
	changedPaths := l.preGateChangedPaths(ctx, *candidate, gate)
	checkReads := gate.CheckReads
	if checkReads == nil {
		checkReads = gate.CheckWatches
	}
	source := flakequarantine.SourcePreGate
	if len(candidate.FlakeClaims) > 0 {
		source = flakequarantine.SourceWorker
	}
	res := l.judgeFlakes(ctx, flakequarantine.JudgmentInput{
		Source:             source,
		ChangeSHA:          candidate.HeadSHA,
		ChangedPaths:       changedPaths,
		CheckReads:         checkReads,
		FailingTests:       failing,
		CurrentQuarantined: flakequarantine.CountQuarantined(ctx, l.cfg.Root, candidate.BaseSHA),
		WorkerEvidence:     strings.Join(evidenceParts, "; "),
		Now:                l.nowTimeUTC(),
	})
	if res.Verdict != flakequarantine.VerdictUnrelated {
		if len(candidate.FlakeClaims) > 0 || l.cfg.FlakeJudge != nil {
			l.recordFlakeJudgmentEvent(ctx, candidate.ItemID, candidate.RunID, res)
		}
		return false, nil
	}
	if err := l.quarantineJudgedFlakes(ctx, candidate.ItemID, candidate.RunID, candidate.BaseSHA, res); err != nil {
		return false, err
	}
	if err := l.promoteVerdictPassInherited(ctx, *candidate, candidate.BaseSHA, gate.FailingChecks); err != nil {
		return false, err
	}
	l.reportf("loop: %s pre-gate quarantined unrelated flake(s) [%s] (%s)\n",
		candidate.ItemID, strings.Join(gate.FailingChecks, ", "), res.Reason)
	return true, nil
}

func (l *Loop) evaluateWorkerFlakeClaims(ctx context.Context, candidate Candidate) error {
	if len(candidate.FlakeClaims) == 0 {
		return nil
	}
	var failing []flakequarantine.FailingTest
	var evidenceParts []string
	for _, cl := range candidate.FlakeClaims {
		if strings.TrimSpace(cl.Selector) == "" {
			continue
		}
		failing = append(failing, flakequarantine.FailingTest{
			Selector:  cl.Selector,
			FirstLine: firstLineStr(cl.Output),
			Output:    cl.Output,
		})
		if strings.TrimSpace(cl.Evidence) != "" {
			evidenceParts = append(evidenceParts, cl.Selector+": "+strings.TrimSpace(cl.Evidence))
		}
	}
	if len(failing) == 0 {
		return nil
	}
	changedPaths := l.preGateChangedPaths(ctx, candidate, GateOutcome{})
	res := l.judgeFlakes(ctx, flakequarantine.JudgmentInput{
		Source:             flakequarantine.SourceWorker,
		ChangeSHA:          candidate.HeadSHA,
		ChangedPaths:       changedPaths,
		FailingTests:       failing,
		CurrentQuarantined: flakequarantine.CountQuarantined(ctx, l.cfg.Root, candidate.BaseSHA),
		WorkerEvidence:     strings.Join(evidenceParts, "; "),
		Now:                l.nowTimeUTC(),
	})
	if res.Verdict != flakequarantine.VerdictUnrelated {
		l.recordFlakeJudgmentEvent(ctx, candidate.ItemID, candidate.RunID, res)
		return nil
	}
	return l.quarantineJudgedFlakes(ctx, candidate.ItemID, candidate.RunID, candidate.BaseSHA, res)
}
