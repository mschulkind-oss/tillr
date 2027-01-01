package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/fixerloop"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func fixerCheckOverlaps(a, b, root string) bool {
	return fixer.FixerCheckOverlaps(a, b, root, forkCheckDeclID)
}

func fixerWaitReaches(r *store.Reader, from, target string) (bool, error) {
	return fixer.FixerWaitReaches(r, from, target)
}

// fixerUpstreamDropped is the named replay protocol's explicit omission, not a pass.
const fixerUpstreamDropped = 77

// fixerCheckStep runs one proof selector against the candidate's checked out tree.
type fixerCheckStep interface {
	fixerCheck(context.Context, Candidate, string) (result, output string)
}

func (s *ProcessSteps) fixerCheckHintEnv(ctx context.Context, c Candidate, id string) []string {
	env := []string{"TILLR_GATE_FAIL_FAST=1"}
	units := s.fixerPriorityUnits(ctx, c, id)
	if len(units) == 0 {
		return env
	}
	scratchDir := ""
	switch {
	case s.LaneRoot != "" && c.LaneID != "" && c.RunID != "":
		scratchDir = run.ScratchDir(filepath.Join(s.LaneRoot, c.LaneID), c.RunID)
	case s.Root != "" && c.RunID != "":
		scratchDir = RunDir(s.Root, c.RunID)
	default:
		scratchDir = os.TempDir()
	}
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		return env
	}
	unitsPath := filepath.Join(scratchDir, "fixer-priority-units.json")
	if err := writeJSONAtomic(unitsPath, units); err != nil {
		return env
	}
	if abs, err := filepath.Abs(unitsPath); err == nil {
		unitsPath = abs
	}
	return append(env, "TILLR_GATE_PRIORITY_UNITS="+unitsPath)
}

func (s *ProcessSteps) fixerPriorityUnits(ctx context.Context, c Candidate, id string) []string {
	var units []string
	seen := map[string]struct{}{}
	add := func(entries []string) {
		for _, u := range entries {
			u = strings.TrimSpace(u)
			if u == "" {
				continue
			}
			if _, ok := seen[u]; ok {
				continue
			}
			seen[u] = struct{}{}
			units = append(units, u)
		}
	}
	repoRoot := s.Root
	if repoRoot == "" {
		repoRoot = c.Worktree
	}
	if repoRoot != "" {
		if dir, err := heavy.Directory(ctx, repoRoot); err == nil {
			if _, statErr := os.Stat(filepath.Join(dir, heavy.CheckWatermarksFile)); statErr == nil {
				if wm, wmErr := heavy.ReadCheckWatermarks(ctx, repoRoot, dir, s.Store, nil); wmErr == nil {
					if chk, ok := wm.Checks[id]; ok {
						add(chk.FailingUnits)
					}
				}
			}
		}
	}
	if s.Store != "" && c.ItemID != "" {
		if st, err := store.Open(ctx, s.Store, false); err == nil {
			var raw string
			qErr := st.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(
					`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`,
					FixerLogsKind, c.ItemID,
				).Scan(&raw)
			})
			_ = st.Close()
			if qErr == nil && raw != "" {
				var payload struct {
					FailingUnits        []string            `json:"failing_units"`
					FailingUnitsByCheck map[string][]string `json:"failing_units_by_check"`
				}
				if json.Unmarshal([]byte(raw), &payload) == nil {
					add(payload.FailingUnits)
					if len(payload.FailingUnitsByCheck) > 0 {
						add(payload.FailingUnitsByCheck[id])
					}
				}
			}
		}
	}
	return units
}

func (s *ProcessSteps) fixerCheck(ctx context.Context, c Candidate, id string) (string, string) {
	if _, err := settings.ReadChecksDir(c.Worktree); err != nil {
		return "error", err.Error()
	}
	hintEnv := s.fixerCheckHintEnv(ctx, c, id)
	// Use the focused proof judge for heavy tree declarations and named Go tests.
	if IsHeavyRepairItem(c.ItemID) || strings.HasPrefix(id, goTestPrefix) || fixerHeavyDeclaration(c.Worktree, id) {
		repairCtx := gatespans.WithFixerExtraEnv(context.WithValue(ctx, heavyRepairKey{}, true), hintEnv...)
		check, err := s.JudgeRequired(withRequiredChange(repairCtx, c.BaseSHA, c.HeadSHA), c.Worktree, id, "")
		if err != nil {
			return "error", err.Error()
		}
		switch check.Detail {
		case goTestAbsent, checkresult.DetailPackageAbsent:
			return "absent", check.Detail
		case goTestSkipped:
			return "error", check.Detail
		}
		if fixer.IsNamedGoTestSelector(id) &&
			checkresult.Classify(checkresult.Observation{Check: id, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome == checkresult.Pass &&
			!heavyrun.ValidNamedSelectorPass(check) {
			return "error", "focused check did not complete: " + check.Detail
		}
		for _, path := range []string{check.LogRef, check.LogPath} {
			if raw, err := os.ReadFile(path); err == nil {
				return check.Result, string(raw)
			}
		}
		return check.Result, check.Detail
	}
	if s.FixerGateProgram == "" {
		return "error", "no named-check program configured"
	}
	fixerEnv := s.checkProcessEnv(nil, hintEnv...)
	code, out, span, err := s.programWithEnv(ctx, "fixer-gate", c.Worktree, s.FixerGateProgram, c, fixerEnv, "--only", id)
	output := strings.TrimSpace(out + "\n" + span.StderrTail)
	if err != nil {
		return "error", strings.TrimSpace(output + "\n" + err.Error())
	}
	classified := classifyCheckFromContext(ctx, checkresult.Observation{
		Check:    id,
		Commit:   c.HeadSHA,
		Worktree: c.Worktree,
		Source:   checkresult.JudgingProgram,
		ExitCode: &code,
	})
	switch classified.Outcome {
	case checkresult.Pass:
		return string(checkresult.Pass), output
	case checkresult.Fail:
		return string(checkresult.Fail), output
	case checkresult.Unavailable:
		if classified.Detail == checkresult.DetailDropped {
			return checkresult.DetailDropped, output
		}
	}
	return checkresult.DetailError, fmt.Sprintf("exit %d: %s", code, output)
}

func fixerHeavyDeclaration(dir, id string) bool {
	return fixer.FixerHeavyDeclaration(dir, id)
}

type fixerPhase1Outcome struct {
	checks     []map[string]string
	wholeLog   string
	durationMS int64
}

func (l *Loop) priorFixerFailedCheck(ctx context.Context, itemID string) string {
	if l.cfg.Store == "" || itemID == "" {
		return ""
	}
	var priorRunID string
	if err := l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(
			`SELECT object_id FROM events WHERE kind = ? AND object_type = 'run' AND json_extract(payload, '$.item_id') = ? AND json_extract(payload, '$.step') = ? ORDER BY seq DESC LIMIT 1`,
			RefusalKind, itemID, RefusalGate,
		).Scan(&priorRunID)
	}); err != nil || priorRunID == "" {
		return ""
	}
	var checksJSON string
	_ = l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(
			`SELECT COALESCE(json_extract(payload, '$.checks'), '') FROM events WHERE kind IN (?, ?) AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
			GateVerdictKind, LegacyGateVerdictKind, priorRunID,
		).Scan(&checksJSON)
	})
	extractFailed := func(raw json.RawMessage) string {
		var checks []struct {
			CheckID string `json:"check_id"`
			Result  string `json:"result"`
		}
		if json.Unmarshal(raw, &checks) != nil {
			return ""
		}
		for _, chk := range checks {
			if chk.Result == string(checkresult.Fail) && chk.CheckID != "" {
				return chk.CheckID
			}
		}
		return ""
	}
	if checksJSON != "" {
		if id := extractFailed(json.RawMessage(checksJSON)); id != "" {
			return id
		}
	}
	if l.cfg.Root != "" {
		if payload, ok := readRecordPayload(filepath.Join(RunDir(l.cfg.Root, priorRunID), GateVerdictRecord)); ok {
			var body struct {
				Checks json.RawMessage `json:"checks"`
			}
			if json.Unmarshal(payload, &body) == nil {
				return extractFailed(body.Checks)
			}
		}
	}
	return ""
}

func (l *Loop) recordPhase1GateVerdict(ctx context.Context, c Candidate, outcome string, durationMS int64) error {
	if l.cfg.Store == "" || c.RunID == "" {
		return nil
	}
	obs := storelog.GateStepObservation{
		Run: storelog.RunRef{
			RunID:  c.RunID,
			ItemID: c.ItemID,
			LaneID: c.LaneID,
		},
		TickID:     c.TickID,
		Program:    []string{"fixer-phase1"},
		Outcome:    outcome,
		DurationMS: durationMS,
	}
	payload, err := storelog.GateJudgmentPayload(l.cfg.Root, GateVerdictKind, obs, GateVerdictRecord)
	if err != nil {
		return err
	}
	return appendJudgment(ctx, l.cfg.Store, GateVerdictKind, "run", c.RunID, payload, l.cfg.Now())
}

func (l *Loop) repairNamedChecks(ctx context.Context, itemID string) ([]string, error) {
	if !IsHeavyRepairItem(itemID) {
		return l.fixerNamedChecks(ctx, itemID)
	}
	if l.cfg.Store == "" {
		return nil, nil
	}
	var text string
	if err := l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='heavy-repair'`, itemID).Scan(&text)
	}); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	text, ok := strings.CutPrefix(text, "heavy check(s) ")
	names, _, found := strings.Cut(text, " pass on trunk (observed failing at ")
	if !ok || !found {
		return nil, nil
	}
	var ids []string
	for _, name := range strings.Split(names, ",") {
		if id := strings.TrimSpace(name); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// runFixerPhase1 runs Phase 1 of repair verification: targeted named checks
// sorted narrowest-first (and toward the prior attempt's failing check), stopping
// immediately on the first Fail or Unavailable outcome before Phase 2 starts.
func (l *Loop) runFixerPhase1(ctx context.Context, c *Candidate, result *LoopResult, gate *GateOutcome) (*fixerPhase1Outcome, bool, error) {
	ids, err := l.repairNamedChecks(ctx, c.ItemID)
	if err != nil {
		return nil, false, err
	}
	if len(ids) == 0 {
		return nil, true, nil
	}
	ids = fixer.SortFixerChecks(ids, l.priorFixerFailedCheck(ctx, c.ItemID))
	runDir := RunDir(l.cfg.Root, c.RunID)
	verdictPath := filepath.Join(runDir, GateVerdictRecord)
	logDir := filepath.Join(runDir, "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return nil, false, err
	}
	wholeLog := filepath.Join(logDir, "fixer-named.log")
	log, err := os.OpenFile(wholeLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return nil, false, err
	}
	defer log.Close()

	writePhase1Verdict := func(verdictResult string, checks []map[string]string) error {
		if _, statErr := os.Stat(verdictPath); statErr == nil {
			writeVerdict, _, err := pendingFixerVerdict(verdictPath)
			if err != nil {
				return err
			}
			if err := writeVerdict(verdictResult, checks); err != nil {
				return err
			}
		} else if err := fixer.WriteFixerPhase1Verdict(verdictPath, c.RunID, c.BaseSHA, verdictResult, checks); err != nil {
			return err
		}
		if gate != nil && gate.Finish != nil {
			gate.Outcome = verdictResult
			return gate.FinishJudgment()
		}
		return nil
	}

	step, _ := l.cfg.Steps.(fixerCheckStep)
	var checks []map[string]string
	var totalDurationMS int64
	for i, id := range ids {
		answer, output := "error", "no named-check runner configured"
		if step != nil {
			permit, semErr := l.acquireFixerGateSlot(ctx, *c)
			if semErr != nil {
				return nil, false, semErr
			}
			started := time.Now()
			finish := l.trackPressureActivity(&l.activity.otherGates)
			answer, output = step.fixerCheck(ctx, *c, id)
			finish()
			permit.Release()
			dur := time.Since(started).Milliseconds()
			totalDurationMS += dur
			if gate != nil {
				gate.DurationMS += dur
			}
		}
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		classified := classifyCheckFromContext(ctx, checkresult.Observation{
			Check:    id,
			Commit:   c.HeadSHA,
			Worktree: c.Worktree,
			Source:   checkresult.FixerCheckWord,
			Word:     answer,
		})
		if classified.Outcome == checkresult.Unavailable && !IsHeavyRepairItem(c.ItemID) {
			reason := "reads upstream"
			if classified.Detail == checkresult.DetailAbsent {
				reason, output = output, ""
			}
			if _, err := fmt.Fprintf(log, "fixer named check %s: dropped (%s)\n%s\n", id, reason, output); err != nil {
				return nil, false, err
			}
			continue
		}
		verdictWord, label := string(checkresult.Pass), string(checkresult.Pass)
		switch classified.Outcome {
		case checkresult.Pass:
		case checkresult.Fail:
			verdictWord, label = string(checkresult.Fail), string(checkresult.Fail)
		default:
			verdictWord, label = checkresult.DetailError, "could not judge"
		}
		line := fmt.Sprintf("fixer named check %s: %s\n%s\n", id, label, output)
		if _, err := io.WriteString(log, line); err != nil {
			return nil, false, err
		}
		checkLog := filepath.Join(logDir, fmt.Sprintf("fixer-named-%02d.log", i))
		if err := os.WriteFile(checkLog, []byte(line), 0644); err != nil {
			return nil, false, err
		}
		entry := map[string]string{"check_id": id, "result": verdictWord, "log_ref": checkLog}
		checks = append(checks, entry)

		if classified.Outcome == checkresult.Fail {
			if IsTrunkFixer(c.ItemID) && !fixer.HasNamedGoTests(ids) {
				tRef, logMap, pinnedScopes := l.extractFixerRefusalTests(ctx, *c, []string{id}, map[string]string{id: checkLog})
				decision := fixer.ClassifyFixerRefusal(fixer.RefusalSplitInput{
					TOwn:         ids,
					TOwnPassed:   false,
					TRef:         tRef,
					PinnedScopes: pinnedScopes,
				}, c.Worktree, forkCheckDeclID)
				if decision.Case == fixer.RefusalSplitUnpinnableNarrowed {
					redSHA := c.BaseSHA
					if l.cfg.Root != "" {
						if tip, tipErr := l.revParse(ctx, l.cfg.Root, l.trunkRef()); tipErr == nil && tip != "" {
							redSHA = tip
						}
					}
					firstID, splitErr := l.fileSplitFixers(ctx, redSHA, tRef, logMap, GateOutcome{})
					if splitErr != nil {
						if holdErr := l.holdItemFault(ctx, *c, ReasonSettleFailed, "split fixer filing failed: "+splitErr.Error()); holdErr != nil {
							return nil, false, holdErr
						}
						return nil, false, errItemFaultHeld
					}
					hadFinish := gate != nil && gate.Finish != nil
					if err := writePhase1Verdict(GateFailed, checks); err != nil {
						return nil, false, err
					}
					if !hadFinish {
						if err := l.recordPhase1GateVerdict(ctx, *c, GateFailed, totalDurationMS); err != nil {
							return nil, false, err
						}
					}
					if err := l.resolveNarrowedParentFixer(ctx, c.ItemID, firstID, "narrowed into scoped fixers (first: "+firstID+")"); err != nil {
						return nil, false, err
					}
					c.TrunkAcquitted = true
					return nil, false, nil
				}
			}
			hadFinish := gate != nil && gate.Finish != nil
			if err := writePhase1Verdict(GateFailed, checks); err != nil {
				return nil, false, err
			}
			if !hadFinish {
				if err := l.recordPhase1GateVerdict(ctx, *c, GateFailed, totalDurationMS); err != nil {
					return nil, false, err
				}
			}
			c.RefusalDetail = "the fixer's named check failed: " + id + "; log: " + checkLog + "; output: " + wholeLog
			return nil, false, l.refuse(ctx, *c, result, RefusalGate)
		}
		if classified.Outcome != checkresult.Pass {
			hadFinish := gate != nil && gate.Finish != nil
			if err := writePhase1Verdict(GateErrored, checks); err != nil {
				return nil, false, err
			}
			if !hadFinish {
				if err := l.recordPhase1GateVerdict(ctx, *c, GateErrored, totalDurationMS); err != nil {
					return nil, false, err
				}
			}
			return nil, false, l.gateFault(ctx, *c, "named checks could not judge: "+id+": "+heavyBrief(output)+"; output: "+wholeLog)
		}
	}
	outcome := &fixerPhase1Outcome{checks: checks, wholeLog: wholeLog, durationMS: totalDurationMS}
	if l.cfg.Root != "" && c.RunID != "" {
		if err := writeJSONAtomic(filepath.Join(runDir, fixerPhase1File), persistedFixerPhase1{
			RunID:      c.RunID,
			BaseSHA:    c.BaseSHA,
			HeadSHA:    c.HeadSHA,
			Checks:     checks,
			WholeLog:   wholeLog,
			DurationMS: totalDurationMS,
		}); err != nil {
			return nil, false, err
		}
	}
	return outcome, true, nil
}

const fixerPhase1File = "fixer-phase1.json"

type persistedFixerPhase1 struct {
	RunID      string              `json:"run_id"`
	BaseSHA    string              `json:"base_sha"`
	HeadSHA    string              `json:"head_sha"`
	Checks     []map[string]string `json:"checks,omitempty"`
	WholeLog   string              `json:"whole_log,omitempty"`
	DurationMS int64               `json:"duration_ms,omitempty"`
}

func (l *Loop) loadFixerPhase1(c Candidate) *fixerPhase1Outcome {
	if l.cfg.Root == "" || c.RunID == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, c.RunID), fixerPhase1File))
	if err != nil {
		return nil
	}
	var p persistedFixerPhase1
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil
	}
	if p.RunID != c.RunID || p.BaseSHA != c.BaseSHA || p.HeadSHA != c.HeadSHA {
		return nil
	}
	return &fixerPhase1Outcome{
		checks:     p.Checks,
		wholeLog:   p.WholeLog,
		durationMS: p.DurationMS,
	}
}

func (l *Loop) finishFixerPhase2(ctx context.Context, c *Candidate, gate *GateOutcome, phase1 *fixerPhase1Outcome) error {
	if phase1 != nil && len(phase1.checks) > 0 {
		verdictPath := filepath.Join(RunDir(l.cfg.Root, c.RunID), GateVerdictRecord)
		writeVerdict, _, err := pendingFixerVerdict(verdictPath)
		if err != nil {
			return err
		}
		if err := writeVerdict("", phase1.checks); err != nil {
			return err
		}
		gate.DurationMS += phase1.durationMS
	}
	return gate.FinishJudgment()
}

// settleFixerGate executes two-phase trunk fixer verification: Phase 1 runs targeted
// named checks first and stops on the first Fail or Unavailable; Phase 2 runs the
// ordinary pre-merge gate only after Phase 1 passes (or directly when len(ids) == 0).
func (l *Loop) settleFixerGate(ctx context.Context, c *Candidate, gate *GateOutcome, result *LoopResult) (bool, error) {
	phase1, accepted, err := l.runFixerPhase1(ctx, c, result, gate)
	if err != nil || !accepted {
		return false, err
	}
	if gate.Outcome == "" && l.cfg.Steps != nil {
		g, err := l.runStepsGate(ctx, *c)
		if err != nil {
			if ExitCode(err) == record.ExitExternal {
				return false, l.gateFault(ctx, *c, err.Error())
			}
			return false, err
		}
		*gate = g
		switch gate.Outcome {
		case GateFailed:
			outcome, acquitted, err := l.settleFixerPhase2Refusal(ctx, c, gate, result, phase1)
			if err != nil {
				return false, err
			}
			if outcome == GatePassedInherited {
				gate.Outcome = GatePassedInherited
				return true, l.finishFixerPhase2(ctx, c, gate, phase1)
			}
			if acquitted {
				if gate.Finish != nil {
					_ = gate.FinishJudgment()
				}
				return false, nil
			}
			if phase1 != nil && len(phase1.checks) > 0 {
				verdictPath := filepath.Join(RunDir(l.cfg.Root, c.RunID), GateVerdictRecord)
				if writeVerdict, _, err := pendingFixerVerdict(verdictPath); err == nil {
					_ = writeVerdict(GateFailed, phase1.checks)
				}
				c.RefusalDetail = strings.TrimSpace("phase 1 targeted checks passed; phase 2 ordinary pre-merge gate failed: " + c.RefusalDetail)
			}
			if err := gate.FinishJudgment(); err != nil {
				return false, err
			}
			return false, l.refuse(ctx, *c, result, RefusalGate)
		case GateErrored, GateStalled:
			if err := gate.FinishJudgment(); err != nil {
				return false, err
			}
			if gate.Outcome == GateErrored && (gate.PreconditionError || isGateNonAncestorDetail(gate.ErrorDetail)) {
				detail := gate.ErrorDetail
				if detail == "" {
					detail = gateNonAncestorDetail(c.BaseSHA, c.HeadSHA, "", "")
				}
				return false, l.candidateFault(ctx, *c, detail)
			}
			return false, l.gateFault(ctx, *c, gate.ErrorDetail)
		}
	}
	return true, l.finishFixerPhase2(ctx, c, gate, phase1)
}

func pendingFixerVerdict(path string) (func(string, []map[string]string) error, string, error) {
	return fixer.PendingFixerVerdict(path)
}

// Words a repair check answers. Absent and skipped are refusals of their own: a
// removed entry re-enables a test, so the test must exist and run.
const (
	repairPass    = "pass"
	repairFail    = "fail"
	repairAbsent  = "absent"
	repairSkipped = "skipped"
	repairError   = "error"
)

// repairCheckStep runs one re-enabled selector once against the candidate's tree.
type repairCheckStep interface {
	repairCheck(context.Context, Candidate, string) (answer, output string)
}

// repairCheck runs a removed go-test selector with `go test -count=1 -run`, which never
// reads the disabled list (so it needs no --prove-disabled), and a removed whole-check
// entry through the fixer's named-check runner.
func (s *ProcessSteps) repairCheck(ctx context.Context, c Candidate, id string) (string, string) {
	if !strings.HasPrefix(id, goTestPrefix) {
		answer, output := s.fixerCheck(ctx, c, id)
		switch answer {
		case repairPass, repairFail:
			return answer, output
		case repairAbsent, checkresult.DetailDropped:
			return repairAbsent, output
		}
		return repairError, output
	}
	check, err := s.JudgeRequired(withRequiredChange(context.WithValue(ctx, heavyRepairKey{}, true), c.BaseSHA, c.HeadSHA), c.Worktree, id, "")
	if err != nil {
		return repairError, err.Error()
	}
	switch check.Detail {
	case goTestAbsent, checkresult.DetailPackageAbsent:
		return repairAbsent, check.Detail
	case goTestSkipped:
		return repairSkipped, check.Detail
	}
	output := check.Detail
	for _, path := range []string{check.LogRef, check.LogPath} {
		if raw, err := os.ReadFile(path); err == nil {
			output = string(raw)
			break
		}
	}
	switch check.Result {
	case repairPass, repairFail:
		return check.Result, output
	}
	return repairError, output
}

// reenabledSelectors returns the entries of the disabled list at base that the list at
// head no longer holds, in the base list's order. The list path is the trunk's own
// `[gate] disabled_tests`, so a candidate cannot move the list out of the gate's sight:
// a candidate that deletes or moves the file removes every entry. A fork-series
// candidate delivers to a fork, whose tree has no tillr list.
func (l *Loop) reenabledSelectors(ctx context.Context, c Candidate) ([]string, error) {
	if c.BaseRef != "" || c.BaseSHA == "" || c.HeadSHA == "" {
		return nil, nil
	}
	return fixerloop.RemovedSelectors(ctx, l.cfg.Root, c.BaseSHA, c.HeadSHA)
}

// settleRepairGate is the one-run repair gate (D-TPF4, OQ-TPF3): after the ordinary gate
// passes, a candidate that removes entries from the disabled list runs each removed
// selector once. One pass of each accepts. A failure, or a removed test that is absent
// or skipped, refuses the candidate back to its worker. When the candidate is also a
// trunk fixer, the fixer gate finishes the judgment after this one.
func (l *Loop) settleRepairGate(ctx context.Context, c *Candidate, gate *GateOutcome, result *LoopResult) (bool, error) {
	if c.ReenabledErr != nil {
		if err := gate.FinishFailed(); err != nil {
			return false, err
		}
		c.RefusalDetail = "the disabled-test list could not be read: " + c.ReenabledErr.Error()
		return false, l.refuse(ctx, *c, result, RefusalGate)
	}
	ids := c.Reenabled
	if len(ids) == 0 {
		return true, nil
	}
	runDir := RunDir(l.cfg.Root, c.RunID)
	writeVerdict, _, err := pendingFixerVerdict(filepath.Join(runDir, GateVerdictRecord))
	if err != nil {
		return false, err
	}
	finalize := func(outcome, verdict string, checks []map[string]string) error {
		if err := writeVerdict(verdict, checks); err != nil {
			return err
		}
		gate.Outcome = outcome
		return gate.FinishJudgment()
	}
	logDir := filepath.Join(runDir, "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return false, err
	}
	wholeLog := filepath.Join(logDir, "repair-reenabled.log")
	log, err := os.OpenFile(wholeLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return false, err
	}
	defer log.Close()
	step, _ := l.cfg.Steps.(repairCheckStep)
	var failed, refused, unknown []string
	var checks []map[string]string
	for i, id := range ids {
		answer, output := repairError, "no repair-check runner configured"
		if step != nil {
			started := time.Now()
			answer, output = step.repairCheck(ctx, *c, id)
			gate.DurationMS += time.Since(started).Milliseconds()
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		line := fmt.Sprintf("re-enabled test %s: %s\n%s\n", id, answer, output)
		if _, err := io.WriteString(log, line); err != nil {
			return false, err
		}
		entry := map[string]string{"check_id": id, "result": string(checkresult.Pass)}
		switch answer {
		case repairPass:
		case repairFail, repairAbsent, repairSkipped:
			entry["result"] = string(checkresult.Fail)
			checkLog := filepath.Join(logDir, fmt.Sprintf("repair-reenabled-%02d.log", i))
			if err := os.WriteFile(checkLog, []byte(line), 0644); err != nil {
				return false, err
			}
			entry["log_ref"] = checkLog
			if answer == repairFail {
				failed = append(failed, id)
			} else {
				refused = append(refused, id+" ("+answer+")")
			}
		default:
			entry["result"] = checkresult.DetailError
			unknown = append(unknown, id+": "+heavyBrief(output))
		}
		checks = append(checks, entry)
	}
	if len(unknown) > 0 {
		if err := finalize(GateErrored, "error", checks); err != nil {
			return false, err
		}
		return false, l.gateFault(ctx, *c, "re-enabled tests could not be judged: "+strings.Join(unknown, "; ")+"; output: "+wholeLog)
	}
	if len(failed) > 0 || len(refused) > 0 {
		if err := finalize(GateFailed, GateFailed, checks); err != nil {
			return false, err
		}
		var parts []string
		if len(failed) > 0 {
			parts = append(parts, "a re-enabled test failed its one run: "+strings.Join(failed, ", "))
		}
		if len(refused) > 0 {
			parts = append(parts, "a re-enabled test must exist and run; deleting, renaming or skipping it needs an owner obstacle: "+strings.Join(refused, ", "))
		}
		c.RefusalDetail = strings.Join(parts, "; ") + "; output: " + wholeLog
		return false, l.refuse(ctx, *c, result, RefusalGate)
	}
	if err := writeVerdict("", checks); err != nil {
		return false, err
	}
	if IsTrunkFixer(c.ItemID) {
		return true, nil
	}
	return true, gate.FinishJudgment()
}

// reenablesTests reports whether the candidate removes disabled-list entries, or whether
// the list could not be read, so the repair gate must answer before the gate verdict.

// splitFixerFileHook is a test-only fault injection hook for split-fixer filing errors.
var splitFixerFileHook func(ctx context.Context, redSHA string, failing []string) error

func fixerCheckOverlapsAny(a, b []string, root string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y || fixerCheckOverlaps(x, y, root) {
				return true
			}
		}
	}
	return false
}

func (l *Loop) extractFixerRefusalTests(ctx context.Context, c Candidate, checks []string, checkLogs map[string]string) ([]string, map[string]string, []fixer.FailureScope) {
	logs := make(map[string]string, len(checkLogs))
	for k, v := range checkLogs {
		logs[k] = v
	}
	seen := make(map[string]bool, len(checks))
	var tRef []string
	add := func(id, logPath string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		tRef = append(tRef, id)
		if logPath != "" && logs[id] == "" {
			logs[id] = logPath
		}
	}
	for _, id := range checks {
		if _, ok := fixer.ParseGoTestSelector(id); ok {
			add(id, logs[id])
			continue
		}
		logPath := logs[id]
		if (strings.HasPrefix(id, "go-test") || id == goAffectedCheckID) && logPath != "" && c.Worktree != "" {
			pinned := gatespans.DeclarationGoSuiteFailures(ctx, l.cfg.LaneRoot, c.Worktree, id, gatespans.HeavyDeclaration{}, gatespans.HeavyCheck{
				CheckID: id,
				Result:  "fail",
				LogRef:  logPath,
				LogPath: logPath,
			})
			allGo := len(pinned) > 0
			for _, chk := range pinned {
				if _, ok := fixer.ParseGoTestSelector(chk.CheckID); !ok {
					allGo = false
					break
				}
			}
			if allGo {
				for _, chk := range pinned {
					lp := chk.LogRef
					if lp == "" {
						lp = chk.LogPath
					}
					if lp == "" {
						lp = logPath
					}
					add(chk.CheckID, lp)
				}
				continue
			}
		}
		add(id, logPath)
	}
	if len(tRef) == 0 {
		return nil, logs, nil
	}
	allPinned := true
	inputs := make([]fixer.FailureInput, 0, len(tRef))
	for _, id := range tRef {
		if _, ok := fixer.ParseGoTestSelector(id); !ok {
			allPinned = false
		}
		var logText string
		if lp := logs[id]; lp != "" {
			if raw, err := os.ReadFile(lp); err == nil {
				logText = string(raw)
			}
		}
		inputs = append(inputs, fixer.FailureInput{CheckID: id, LogText: logText})
	}
	var pinnedScopes []fixer.FailureScope
	if allPinned {
		pinnedScopes = fixer.GroupFailureScopes(inputs)
	}
	return tRef, logs, pinnedScopes
}

func (l *Loop) priorFixerRefusalCases(ctx context.Context, itemID string) []string {
	if l.cfg.Store == "" || itemID == "" {
		return nil
	}
	var payloadRaw string
	if err := l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(
			`SELECT payload FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ? AND json_extract(payload, '$.step') = ? ORDER BY seq DESC LIMIT 1`,
			RefusalKind, itemID, RefusalGate,
		).Scan(&payloadRaw)
	}); err != nil || payloadRaw == "" {
		return nil
	}
	var body struct {
		FailingChecks []string `json:"failing_checks"`
		Checks        []struct {
			CheckID string `json:"check_id"`
			Result  string `json:"result"`
		} `json:"checks"`
	}
	if json.Unmarshal([]byte(payloadRaw), &body) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range body.FailingChecks {
		add(id)
	}
	for _, chk := range body.Checks {
		if chk.Result == string(checkresult.Fail) {
			add(chk.CheckID)
		}
	}
	return out
}

func (l *Loop) checkNewCasesOnTip(ctx context.Context, c Candidate, tNew []string, checkLogs map[string]string) (map[string]bool, string, map[string]string, string, error) {
	onTip := make(map[string]bool, len(tNew))
	tipLogs := make(map[string]string, len(checkLogs))
	for k, v := range checkLogs {
		tipLogs[k] = v
	}
	tip := c.BaseSHA
	if l.cfg.Root != "" {
		if t, err := l.revParse(ctx, l.cfg.Root, l.trunkRef()); err == nil && t != "" {
			tip = t
		}
	}
	var remaining []string
	for _, id := range tNew {
		openID, err := l.openFixerFor(ctx, []string{id})
		if err == nil && openID != "" && openID != c.ItemID {
			onTip[id] = true
			continue
		}
		remaining = append(remaining, id)
	}
	if len(remaining) == 0 || tip == "" {
		return onTip, tip, tipLogs, "", nil
	}
	if replay, ok := l.cfg.Steps.(ReplayStep); ok {
		out, _, err := l.judgeTrunkChecks(ctx, replay, c, tip, remaining, true)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, errRestartPending) || cleanupLost(err) {
				return nil, tip, tipLogs, "", err
			}
			return onTip, tip, tipLogs, err.Error(), nil
		}
		if !out.Known {
			detail := out.Detail
			if detail == "" {
				detail = fmt.Sprintf("replay on %s gave no verdict", shortSHA(tip))
			}
			return onTip, tip, tipLogs, detail, nil
		}
		for _, id := range remaining {
			onTip[id] = slices.Contains(out.Red, id)
		}
		tipLogs = preferReplayCheckLogs(tipLogs, out.CheckLogs)
		return onTip, tip, tipLogs, "", nil
	}
	if reqStep, ok := l.cfg.Steps.(RequiredCheckStep); ok && l.cfg.Root != "" {
		if work, releaseWork, addErr := l.acquireDetachedWorktree(ctx, tip); addErr == nil {
			defer releaseWork()
			for _, id := range remaining {
				if !strings.HasPrefix(id, goTestPrefix) && !fixerHeavyDeclaration(work, id) {
					continue
				}
				finish := l.trackPressureActivity(&l.activity.otherGates)
				chk, jerr := reqStep.JudgeRequired(context.WithValue(ctx, heavyRepairKey{}, true), work, id, "")
				finish()
				if jerr != nil {
					continue
				}
				switch chk.Result {
				case string(checkresult.Fail):
					onTip[id] = true
					if chk.LogRef != "" {
						tipLogs[id] = chk.LogRef
					} else if chk.LogPath != "" {
						tipLogs[id] = chk.LogPath
					}
				case string(checkresult.Pass):
					onTip[id] = false
				}
			}
		}
	}
	return onTip, tip, tipLogs, "", nil
}

func (l *Loop) resolveNarrowedParentFixer(ctx context.Context, fixerID, resolvesViaItemID, reason string) error {
	if l.cfg.Store == "" || fixerID == "" {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixerID).Scan(&state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if finishedState(declared.Parsed, state) {
			return nil
		}
		resolvesVia := "commit:" + shortSHA(fixerID)
		if resolvesViaItemID != "" {
			resolvesVia = "item:" + resolvesViaItemID
		}
		_, err = item.SetStateWithReceipt(ctx, tx, fixerID, StateResolvedElsewhere, at, item.MoveReceipt{
			Reason:      reason,
			By:          Utility,
			ResolvesVia: resolvesVia,
		})
		return err
	})
}

func (l *Loop) fileSplitFixers(ctx context.Context, redSHA string, failing []string, checkLogs map[string]string, gate GateOutcome) (string, error) {
	if splitFixerFileHook != nil {
		if err := splitFixerFileHook(ctx, redSHA, failing); err != nil {
			return "", err
		}
	}
	gate.FailingChecks = failing
	gate.CheckLogs = preferReplayCheckLogs(gate.CheckLogs, checkLogs)
	return l.routeTrunkFixer(ctx, redSHA, failing, gate, "", "")
}

func (l *Loop) settleFixerPhase2Refusal(ctx context.Context, c *Candidate, gate *GateOutcome, result *LoopResult, phase1 *fixerPhase1Outcome) (string, bool, error) {
	tOwn, err := l.fixerNamedChecks(ctx, c.ItemID)
	if err != nil {
		return "", false, err
	}
	tRef, checkLogs, pinnedScopes := l.extractFixerRefusalTests(ctx, *c, gate.FailingChecks, gate.CheckLogs)
	tOwnPassed := !fixerCheckOverlapsAny(tOwn, tRef, c.Worktree)
	tNew := fixer.SubtractOwnChecks(tRef, tOwn, c.Worktree, forkCheckDeclID)
	priorCases := l.priorFixerRefusalCases(ctx, c.ItemID)

	// Case 2: Unpinnable-to-pinnable narrowing across two or more packages or signatures.
	if !fixer.HasNamedGoTests(tOwn) && len(pinnedScopes) >= 2 {
		decision := fixer.ClassifyFixerRefusal(fixer.RefusalSplitInput{
			TOwn:              tOwn,
			TOwnPassed:        tOwnPassed,
			TRef:              tRef,
			PriorRefusalCases: priorCases,
			PinnedScopes:      pinnedScopes,
		}, c.Worktree, forkCheckDeclID)
		if decision.Case == fixer.RefusalSplitUnpinnableNarrowed {
			redSHA := c.BaseSHA
			if l.cfg.Root != "" {
				if tip, tipErr := l.revParse(ctx, l.cfg.Root, l.trunkRef()); tipErr == nil && tip != "" {
					redSHA = tip
				}
			}
			firstID, splitErr := l.fileSplitFixers(ctx, redSHA, tRef, checkLogs, *gate)
			if splitErr != nil {
				if holdErr := l.holdItemFault(ctx, *c, ReasonSettleFailed, "split fixer filing failed: "+splitErr.Error()); holdErr != nil {
					return "", false, holdErr
				}
				return "", false, errItemFaultHeld
			}
			if phase1 != nil && len(phase1.checks) > 0 && l.cfg.Root != "" {
				verdictPath := filepath.Join(RunDir(l.cfg.Root, c.RunID), GateVerdictRecord)
				if writeVerdict, _, vErr := pendingFixerVerdict(verdictPath); vErr == nil {
					_ = writeVerdict(GateFailed, phase1.checks)
				}
			}
			if err := l.resolveNarrowedParentFixer(ctx, c.ItemID, firstID, "narrowed into scoped fixers (first: "+firstID+")"); err != nil {
				return "", false, err
			}
			c.TrunkAcquitted = true
			return "", true, nil
		}
	}

	var onTip map[string]bool
	var redSHA string
	var tipLogs map[string]string
	var unjudged string
	if tOwnPassed && len(tNew) > 0 {
		var tipErr error
		onTip, redSHA, tipLogs, unjudged, tipErr = l.checkNewCasesOnTip(ctx, *c, tNew, checkLogs)
		if tipErr != nil {
			return "", false, tipErr
		}
	}

	decision := fixer.ClassifyFixerRefusal(fixer.RefusalSplitInput{
		TOwn:              tOwn,
		TOwnPassed:        tOwnPassed,
		TRef:              tRef,
		NewCasesOnTip:     onTip,
		PriorRefusalCases: priorCases,
		PinnedScopes:      pinnedScopes,
	}, c.Worktree, forkCheckDeclID)

	switch decision.Case {
	case fixer.RefusalSplitPreExisting:
		splitLogs := preferReplayCheckLogs(checkLogs, tipLogs)
		firstID, splitErr := l.fileSplitFixers(ctx, redSHA, decision.NewCases, splitLogs, *gate)
		if splitErr != nil {
			if holdErr := l.holdItemFault(ctx, *c, ReasonSettleFailed, "split fixer filing failed: "+splitErr.Error()); holdErr != nil {
				return "", false, holdErr
			}
			return "", false, errItemFaultHeld
		}
		changedPaths := gate.CandidateChangedPaths
		if len(changedPaths) == 0 {
			changedPaths = gate.SuspectPaths
		}
		if len(changedPaths) == 0 {
			changedPaths = c.CandidateChangedPaths
		}
		if len(changedPaths) == 0 && c.BaseSHA != "" && c.Worktree != "" {
			if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
				var pErr error
				changedPaths, pErr = ps.changedPaths(*c)
				if pErr != nil {
					return "", false, pErr
				}
			}
		}
		if len(changedPaths) > 0 {
			if err := l.promoteVerdictPassInherited(ctx, *c, redSHA, decision.NewCases); err != nil {
				return "", false, err
			}
			l.reportf("loop: %s acquitted as pass-inherited after splitting pre-existing %s to %s\n",
				c.ItemID, strings.Join(decision.NewCases, ", "), firstID)
			return GatePassedInherited, false, nil
		}
		if err := l.recordTrunkRefusal(ctx, *c, redSHA, decision.NewCases, firstID); err != nil {
			return "", false, err
		}
		reason := "trunk-already-red: " + strings.Join(decision.NewCases, ", ") + " (fixer " + firstID + ")"
		if err := l.cfg.Steps.ItemState(ctx, c.ItemID, c.RunID, StateBlocked, item.WaitingOn{Waiter: "item:" + firstID, Reason: reason}); err != nil {
			return "", false, err
		}
		l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookBlocked, c.ItemID, StateBlocked, "")
		c.TrunkAcquitted = true
		c.TrunkFixer = &trunkFixerHold{
			FixerID:       firstID,
			RedSHA:        redSHA,
			FailingChecks: append([]string(nil), decision.NewCases...),
		}
		l.mu.Lock()
		result.TrunkAcquitted++
		l.mu.Unlock()
		return "", true, nil

	case fixer.RefusalSplitDisjointSwapS11:
		c.FailingChecks = append([]string(nil), tRef...)
		if !slices.Contains(c.SplitSignals, "S11") {
			c.SplitSignals = append(c.SplitSignals, "S11")
		}
		return "", false, nil

	case fixer.RefusalSplitCandidateRegression:
		c.FailingChecks = append([]string(nil), tRef...)
		if unjudged != "" {
			c.RefusalDetail = strings.TrimSpace(c.RefusalDetail + " trunk replay could not judge: " + unjudged)
		}
		return "", false, nil
	}
	c.FailingChecks = append([]string(nil), tRef...)
	return "", false, nil
}
