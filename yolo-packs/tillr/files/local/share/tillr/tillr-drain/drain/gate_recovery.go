package drain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-gate/checkdecl"
	"github.com/mschulkind-oss/tillr-gate/gate"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/goflags"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const (
	// GateRecoveryKind is the disclosure event emitted when a gate-fenced candidate's
	// own tillr-gate build binds gate.verdict after an installed-gate fault (OQ-GR4, B).
	GateRecoveryKind = "drain.gate-recovery"

	gateBinaryDefectCommand = "tillr-gate"
)

// gateBinaryDefectPaths is the fence for the deduplicated defect item filed when
// direct execution proves the installed tillr-gate binary is at fault.
var gateBinaryDefectPaths = []string{
	"tools/tillr-gate/",
	"yolo-packs/tillr/files/local/share/tillr/tillr-gate/",
}

type gateRecoveryEvent struct {
	ItemID          string `json:"item_id"`
	RunID           string `json:"run_id"`
	LaneID          string `json:"lane_id"`
	HeadSHA         string `json:"head_sha"`
	Trigger         string `json:"trigger"`
	InstalledDigest string `json:"installed_digest"`
	CandidateDigest string `json:"candidate_digest"`
}

// candidateGateRunner is an optional Steps capability that runs the full landing gate
// using a candidate-built tillr-gate binary (OQ-GR4 option B recovery path).
type candidateGateRunner interface {
	GateWithBinary(ctx context.Context, candidate Candidate, gateBin string) (GateOutcome, error)
}

func init() {
	if err := event.Register(GateRecoveryKind, Utility); err != nil {
		panic(err)
	}
}

// InstalledGateDigest returns the SHA-256 hex digest of the installed tillr-gate binary
// on PATH, or "" when tillr-gate cannot be located or read.
func InstalledGateDigest() string {
	path, err := exec.LookPath("tillr-gate")
	if err != nil {
		return ""
	}
	return fileDigest(path)
}

func (l *Loop) installedGateDigest() string {
	if len(l.cfg.ChildEnv) > 0 {
		if path, err := lookPathInEnv("tillr-gate", l.cfg.ChildEnv); err == nil {
			return fileDigest(path)
		}
		if _, ok := envLookup(l.cfg.ChildEnv, "PATH"); ok {
			return ""
		}
	}
	return InstalledGateDigest()
}

// releaseAdvancedGateDigestFaults clears active gate-stalled, gate-harness-error, and
// installed-gate-fault holds whose recorded installed tillr-gate digest differs from the
// current installed binary's digest (OQ-GR4 option B), as well as installed-gate-fault
// holds whose candidate later reached a gate verdict.
func (l *Loop) releaseAdvancedGateDigestFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	var digestCached string
	var digestLoaded bool
	getDigest := func() string {
		if !digestLoaded {
			digestCached = l.installedGateDigest()
			digestLoaded = true
		}
		return digestCached
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var toClear []ItemFault
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		toClear, err = releasableGateFaultsLazy(tx, getDigest)
		return err
	})
	r.Close()
	if err != nil || len(toClear) == 0 {
		return err
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []ItemFault
	var clearedInstalled bool
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		current, err := releasableGateFaultsLazy(tx.Reader(), getDigest)
		if err != nil {
			return err
		}
		for _, f := range current {
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			if err := clearItemFaultHolds(tx, f.ItemID, at); err != nil {
				return err
			}
			if f.Reason == ReasonInstalledGateFault {
				clearedInstalled = true
			}
			cleared = append(cleared, f)
		}
		if clearedInstalled {
			if err := clearInstalledGateFaultAlarmIfIdleTx(tx, at); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && len(cleared) > 0 {
		currentDigest := getDigest()
		for _, f := range cleared {
			if currentDigest != "" && f.GateDigest != "" && f.GateDigest != currentDigest {
				l.reportf("loop: cleared %s hold on %s: installed tillr-gate digest advanced (%s -> %s)\n",
					f.Reason, f.ItemID, shortSHA(f.GateDigest), shortSHA(currentDigest))
			} else {
				l.reportf("loop: cleared %s hold on %s: a later gate on the candidate reached a verdict\n",
					f.Reason, f.ItemID)
			}
		}
	}
	return err
}

func releasableGateFaultsLazy(r *store.Reader, digestFn func() string) ([]ItemFault, error) {
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	var out []ItemFault
	for _, f := range faults {
		if f.Reason != ReasonGateStalled && f.Reason != StopGateHarnessError && f.Reason != ReasonInstalledGateFault {
			continue
		}
		if f.GateDigest != "" {
			if currentDigest := digestFn(); currentDigest != "" && f.GateDigest != currentDigest {
				out = append(out, f)
				continue
			}
		}
		if f.Reason == ReasonInstalledGateFault && hasLaterGateVerdict(r, f) {
			out = append(out, f)
		}
	}
	return out, nil
}

func hasLaterGateVerdict(r *store.Reader, f ItemFault) bool {
	if f.RunID == "" {
		return false
	}
	var count int
	err := r.QueryRow(`SELECT COUNT(*) FROM events
WHERE kind IN (?, ?) AND seq > ? AND object_id = ?
  AND json_extract(payload, '$.result') IN ('pass', 'fail', 'inherited-pass')`,
		GateVerdictKind, LegacyGateVerdictKind, f.Seq, f.RunID).Scan(&count)
	return err == nil && count > 0
}

// runDirectGateChecks reads the candidate worktree's configured checks_dir and runs
// every fast declaration (tier == "fast") and landing check (scope == "change", passing
// base and head, respecting declared reads when applicable) directly in the candidate
// worktree without invoking the installed tillr-gate binary. It returns passed=true
// only when declarations are loaded and every executed check classifies as Pass.
func runDirectGateChecks(ctx context.Context, worktree, baseSHA, headSHA, laneRoot string) (bool, string, error) {
	if worktree == "" {
		return false, "no candidate worktree", nil
	}
	configured, err := settings.ReadChecksDir(worktree)
	if err != nil {
		return false, fmt.Sprintf("reading .tillr.toml in %s: %v", worktree, err), nil
	}
	checksDir := filepath.Join(worktree, filepath.FromSlash(configured))
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		return false, fmt.Sprintf("reading check directory %s: %v", checksDir, err), nil
	}
	var decls []checkdecl.File
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		path := filepath.Join(checksDir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			return false, fmt.Sprintf("reading check declaration %s: %v", path, err), nil
		}
		decl, err := checkdecl.Parse(raw)
		if err != nil {
			return false, fmt.Sprintf("check declaration %s: %v", path, err), nil
		}
		if decl.Tier == "fast" || decl.Scope == "change" {
			decls = append(decls, decl)
		}
	}
	if len(decls) == 0 {
		return false, fmt.Sprintf("no fast or landing check declarations in %s", checksDir), nil
	}

	var changedPaths []string
	hasChangedPaths := false
	if baseSHA != "" && headSHA != "" {
		diffCmd := exec.CommandContext(ctx, "git", "-C", worktree, "diff", "--name-only", "-z", baseSHA+".."+headSHA)
		subprocenv.Git(nil, laneCeilingDir(laneRoot)).Apply(diffCmd)
		out, diffErr := diffCmd.Output()
		if ctx.Err() != nil {
			return false, "", ctx.Err()
		}
		if diffErr == nil {
			hasChangedPaths = true
			for _, p := range strings.Split(string(out), "\x00") {
				if p = strings.TrimSpace(p); p != "" {
					changedPaths = append(changedPaths, p)
				}
			}
		}
	}

	baseEnv := subprocenv.WorkerIsolated(nil).WithStrip(append([]string{"PYTHONDONTWRITEBYTECODE"}, workerRunEnv...)...).WithSet("PYTHONDONTWRITEBYTECODE", "1").Build()
	laneSpec := childSpec(baseEnv, laneRoot)

	for _, decl := range decls {
		if hasChangedPaths && len(decl.Reads) > 0 && !directReadsMatch(decl.Reads, changedPaths) {
			continue
		}
		if len(decl.Command) == 0 {
			return false, fmt.Sprintf("direct check %s has no command", decl.ID), nil
		}
		for _, need := range decl.Needs {
			if strings.HasPrefix(need, "ref:") {
				continue
			}
			needPath := need
			if !filepath.IsAbs(needPath) {
				needPath = filepath.Join(worktree, needPath)
			}
			if _, statErr := os.Stat(needPath); statErr != nil {
				return false, fmt.Sprintf("direct check %s missing needed path %s: %v", decl.ID, need, statErr), nil
			}
		}
		argv := append([]string(nil), decl.Command...)
		if decl.Scope == "change" {
			if baseSHA == "" || headSHA == "" {
				return false, fmt.Sprintf("direct check %s requires base and head commits", decl.ID), nil
			}
			argv = append(argv, baseSHA, headSHA)
		}
		prog := argv[0]
		if strings.Contains(prog, "/") && !filepath.IsAbs(prog) {
			prog = filepath.Join(worktree, prog)
		}
		cmd := exec.CommandContext(ctx, prog, argv[1:]...)
		cmd.Dir = worktree
		laneSpec.Apply(cmd)
		var outBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &outBuf
		runErr := cmd.Run()
		if ctx.Err() != nil {
			return false, "", ctx.Err()
		}
		obs := checkresult.Observation{
			Check:    decl.ID,
			Commit:   headSHA,
			Worktree: worktree,
			Source:   checkresult.CheckCommand,
		}
		if runErr == nil {
			zero := 0
			obs.ExitCode = &zero
		} else {
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) {
				rc := exitErr.ExitCode()
				obs.ExitCode = &rc
			} else {
				obs.ProcessError = true
			}
		}
		res := classifyCheckFromContext(ctx, obs)
		if res.Outcome != checkresult.Pass {
			msg := fmt.Sprintf("direct check %s did not pass (%s: %s)", decl.ID, res.Outcome, res.Detail)
			if tail := strings.TrimSpace(outBuf.String()); tail != "" {
				msg += ": " + clip(tail, 300)
			}
			return false, msg, nil
		}
	}
	return true, "", nil
}

func directReadsMatch(reads, changedPaths []string) bool {
	for _, p := range changedPaths {
		if readsCoverPath(reads, p) {
			return true
		}
	}
	return false
}

// candidateFenceEntries reads the candidate's fence from its lane fence file, falling
// back to items.allowed_paths in the store when no lane fence file is present.
func (l *Loop) candidateFenceEntries(ctx context.Context, c Candidate) []string {
	if c.LaneID != "" && l.cfg.LaneRoot != "" {
		if fencePath, err := l.itemFencePath(c.LaneID); err == nil && fencePath != "" {
			if body, err := os.ReadFile(fencePath); err == nil {
				if entries := fenceEntries(string(body)); len(entries) > 0 {
					return entries
				}
			}
		}
	}
	if l.cfg.Store != "" && c.ItemID != "" {
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err == nil {
			defer s.Close()
			var raw string
			_ = s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT COALESCE(allowed_paths, '[]') FROM items WHERE item_id = ?`, c.ItemID).Scan(&raw)
			})
			if raw != "" {
				var entries []string
				if json.Unmarshal([]byte(raw), &entries) == nil {
					return entries
				}
			}
		}
	}
	return nil
}

func isUnrestrictedFence(fence []string) bool {
	if len(fence) == 0 {
		return true
	}
	for _, entry := range fence {
		clean := filepath.ToSlash(strings.TrimSpace(entry))
		if clean == "." || clean == "./" {
			return true
		}
	}
	return false
}

func fencePermitsGateSource(fence []string) bool {
	for _, entry := range fence {
		clean := filepath.ToSlash(strings.TrimSpace(entry))
		if clean == "" {
			continue
		}
		if insideFence("tools/tillr-gate/main.go", []string{clean}) ||
			strings.HasPrefix(clean, gateBinaryDir) {
			return true
		}
	}
	return false
}

func pathsTouchGateSource(paths []string) bool {
	for _, p := range paths {
		if strings.HasPrefix(filepath.ToSlash(strings.TrimSpace(p)), gateBinaryDir) {
			return true
		}
	}
	return false
}

// candidatePermitsGateSource answers whether c's fence permits tools/tillr-gate/.
// When the fence is unrestricted or empty, it requires that the candidate actually
// touches tools/tillr-gate/.
func (l *Loop) candidatePermitsGateSource(ctx context.Context, c Candidate) bool {
	fence := l.candidateFenceEntries(ctx, c)
	if isUnrestrictedFence(fence) {
		return pathsTouchGateSource(candidateChangedPaths(ctx, c))
	}
	return fencePermitsGateSource(fence)
}

func gateRecoveryDir(root, storePath, worktree, runID string) string {
	return filepath.Join(detachedGateDir(root, storePath, worktree, runID), "gate-recovery")
}

// attemptGateRecovery implements the OQ-GR4 option B candidate-build recovery path
// when the installed tillr-gate stalls, errors, or disagrees with its wrapper on a
// candidate whose fence permits tools/tillr-gate/.
func (l *Loop) attemptGateRecovery(ctx context.Context, c Candidate, trigger string) (GateOutcome, bool, error) {
	if c.Worktree == "" || !l.candidatePermitsGateSource(ctx, c) {
		return GateOutcome{}, false, nil
	}
	gateSrcDir := filepath.Join(c.Worktree, "tools", "tillr-gate")
	if _, err := os.Stat(filepath.Join(gateSrcDir, "go.mod")); err != nil {
		return GateOutcome{}, false, nil
	}
	runner, ok := l.cfg.Steps.(candidateGateRunner)
	if !ok {
		return GateOutcome{}, false, nil
	}

	// (a) Direct execution of every fast declaration and landing check must pass.
	directOK, detail, err := runDirectGateChecks(ctx, c.Worktree, c.BaseSHA, c.HeadSHA, l.cfg.LaneRoot)
	if err != nil {
		return GateOutcome{}, false, err
	}
	if !directOK {
		l.reportf("loop: gate recovery on %s skipped (%s): direct checks did not pass: %s\n", c.ItemID, trigger, detail)
		return GateOutcome{}, false, nil
	}

	// (b) Build the candidate's own tillr-gate into a run-local scratch dir.
	recoveryDir := gateRecoveryDir(l.cfg.Root, l.cfg.Store, c.Worktree, c.RunID)
	if err := os.MkdirAll(recoveryDir, 0o755); err != nil {
		l.reportf("loop: gate recovery on %s failed creating scratch dir: %v\n", c.ItemID, err)
		return GateOutcome{}, false, nil
	}
	candidateBin := filepath.Join(recoveryDir, "tillr-gate")
	buildSpec := subprocenv.Tool(nil)
	buildSpec.EnsureTrimpath = true
	buildEnv := buildSpec.Build()
	buildArgs := []string{"build"}
	if goflags.TrimpathEnabledSlice(buildEnv) {
		buildArgs = append(buildArgs, "-trimpath")
	}
	buildArgs = append(buildArgs, "-o", candidateBin, ".")
	buildCmd := exec.CommandContext(ctx, "go", buildArgs...)
	buildCmd.Dir = gateSrcDir
	buildSpec.Apply(buildCmd)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return GateOutcome{}, false, ctx.Err()
		}
		l.reportf("loop: gate recovery on %s failed building candidate tillr-gate: %v (%s)\n", c.ItemID, err, clip(string(out), 300))
		return GateOutcome{}, false, nil
	}
	candidateDigest := fileDigest(candidateBin)
	if candidateDigest == "" {
		return GateOutcome{}, false, nil
	}

	// (c) Run the full landing gate under the candidate-built tillr-gate binary.
	gatePermit, semErr := l.acquireGateSlot(ctx, c, false)
	if semErr != nil {
		return GateOutcome{}, false, semErr
	}
	finish := l.trackPressureActivity(&l.activity.otherGates)
	outcome, err := runner.GateWithBinary(ctx, c, candidateBin)
	finish()
	gatePermit.Release()
	if err != nil {
		if ctx.Err() != nil {
			return GateOutcome{}, false, err
		}
		l.reportf("loop: gate recovery on %s failed under candidate tillr-gate: %v\n", c.ItemID, err)
		return GateOutcome{}, false, nil
	}
	if outcome.Outcome != GatePassed && outcome.Outcome != GatePassedInherited {
		l.reportf("loop: gate recovery on %s did not pass under candidate tillr-gate (outcome %s)\n", c.ItemID, outcome.Outcome)
		return GateOutcome{}, false, nil
	}

	// (d) Both (a) and (c) passed: record disclosure event with both binary digests.
	installedDigest := l.installedGateDigest()
	ev := gateRecoveryEvent{
		ItemID:          c.ItemID,
		RunID:           c.RunID,
		LaneID:          c.LaneID,
		HeadSHA:         c.HeadSHA,
		Trigger:         trigger,
		InstalledDigest: installedDigest,
		CandidateDigest: candidateDigest,
	}
	if l.cfg.Store != "" {
		if err := appendJudgment(ctx, l.cfg.Store, GateRecoveryKind, "run", c.RunID, ev, l.cfg.Now().UTC()); err != nil {
			return GateOutcome{}, false, err
		}
	}
	l.reportf("loop: gate recovery succeeded on %s (trigger=%s, installed=%s, candidate=%s)\n",
		c.ItemID, trigger, shortSHA(installedDigest), shortSHA(candidateDigest))
	return outcome, true, nil
}

// GateWithBinary runs the landing gate using a candidate-built tillr-gate binary,
// passing --tillr-gate when invoking tillr-loop and prepending the binary's directory
// to PATH so the candidate build writes and binds gate.verdict.
func (s *ProcessSteps) GateWithBinary(ctx context.Context, candidate Candidate, gateBin string) (GateOutcome, error) {
	if err := CheckTrunkWorktree(ctx, s.Root); err != nil {
		return GateOutcome{}, err
	}
	program := s.GateProgram
	fork := strings.TrimPrefix(candidate.BaseRef, "refs/heads/patch/")
	if s.hooks == nil && fork != candidate.BaseRef {
		program = "tillr-drain fork-gate --fork " + fork
	}
	if program == "" {
		return GateOutcome{}, Usagef("the loop was given no program for this step: it cannot judge a candidate without one")
	}
	env := append(s.forkRootEnv(), "PYTHONDONTWRITEBYTECODE=1")
	if s.Root != "" {
		runDir := RunDir(s.Root, candidate.RunID)
		for _, name := range []string{GateVerdictRecord, GatePlanRecord, GateSpansFile, GateFastVerdictFile, GateChecksFile, filepath.Join("change-logs", GateChecksFile)} {
			if err := os.Remove(filepath.Join(runDir, name)); err != nil && !os.IsNotExist(err) {
				return GateOutcome{}, Externalf("clearing preceding gate measurements: %v", err)
			}
		}
		env = append(env, "TILLR_GATE_SPANS_OUT="+filepath.Join(runDir, GateSpansFile),
			"TILLR_FAST_VERDICT_OUT="+filepath.Join(runDir, GateFastVerdictFile))
	}
	pathVal := filepath.Dir(gateBin)
	if cur := s.childEnvValue("PATH"); cur != "" {
		pathVal += string(os.PathListSeparator) + cur
	}
	env = append(env, "PATH="+pathVal, "TILLR_FORK_DRIFT=1", "TILLR_ORDINARY_GATE_TIMING=")

	var extra []string
	if s.standardAdapterArg(s.programArgv(program, candidate)) >= 0 {
		extra = append(extra, "--tillr-gate", gateBin)
	}

	code, _, span, err := s.programWithEnv(ctx, "gate", candidate.Worktree, program, candidate, env, extra...)
	if err != nil {
		return GateOutcome{}, err
	}
	classified := classifyCheckFromContext(ctx, checkresult.Observation{
		Commit:   candidate.HeadSHA,
		Worktree: candidate.Worktree,
		Source:   checkresult.JudgingProgram,
		ExitCode: &code,
	})
	outcome := GateOutcome{
		Outcome:    GateErrored,
		DurationMS: span.FinishedAtMS - span.StartedAtMS,
	}
	if classified.Outcome == checkresult.Pass {
		// A pass is recorded only when the verdict the candidate-built gate wrote binds
		// this candidate; a verdict bound to another base or tree is never accepted.
		bindingErr := ""
		if s.Root != "" {
			bindingErr = gateRecordBindingConflict(candidate, RunDir(s.Root, candidate.RunID), s.Root)
		}
		if bindingErr != "" {
			outcome.ErrorDetail = "gate record from another candidate binding: " + bindingErr
			return outcome, nil
		}
		outcome.Outcome = GatePassed
		if s.Root != "" {
			if raw, err := os.ReadFile(filepath.Join(RunDir(s.Root, candidate.RunID), GateVerdictRecord)); err == nil {
				if _, v, err := gate.DecodeVerdict(raw); err == nil && v.Result == GatePassedInherited {
					outcome.Outcome = GatePassedInherited
					outcome.InheritedFailures = v.InheritedFailures
				}
			}
		}
		judgment := gateStepJudgment{
			TickID:     candidate.TickID,
			Run:        runRef{RunID: candidate.RunID, ItemID: candidate.ItemID, LaneID: candidate.LaneID},
			Outcome:    outcome.Outcome,
			Program:    span.Argv,
			ExitCode:   exitCode(span),
			DurationMS: outcome.DurationMS,
		}
		if err := s.recordGateJudgment(ctx, candidate, judgment); err != nil {
			return GateOutcome{}, err
		}
	}
	return outcome, nil
}

// gateBinaryDefectID returns the deduplicated defect item id for an installed
// tillr-gate binary fault. Scoping by the installed digest (when known) deduplicates
// all items hitting the same faulty binary while allowing a future distinct binary
// fault to file a fresh defect item after the earlier one landed.
func (l *Loop) gateBinaryDefectID() string {
	key := gateBinaryDefectCommand
	if digest := l.installedGateDigest(); digest != "" {
		key += "@" + shortSHA(digest)
	}
	return DefectItemID(key)
}

func mergeGateDefectPaths(existing, add []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{existing, add} {
		for _, p := range list {
			if p = strings.TrimSpace(p); p != "" && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	sort.Strings(out)
	return out
}

// fileGateBinaryDefectItem files or attaches to ONE deduplicated defect item fenced
// to the gate's source (tools/tillr-gate/ and its pack mirror), preserving gate paths
// and keeping IsDefectItem true so releaseTrunkAcquittals releases acquitted items.
func (l *Loop) fileGateBinaryDefectItem(ctx context.Context, reporter, trigger, evidence string) (string, error) {
	id := l.gateBinaryDefectID()
	paths := mergeGateDefectPaths(nil, gateBinaryDefectPaths)
	criterionText := fmt.Sprintf(
		"The installed `%s` binary judges candidates without %s, and the failure below no longer reproduces. Evidence from %s (direct execution passed):\n\n%s",
		gateBinaryDefectCommand, trigger, reporter, clip(evidence, defectEvidenceLimit),
	)
	payload, err := json.Marshal(map[string]any{
		"item_id":       id,
		"title":         "repair installed `tillr-gate` binary fault",
		"state":         StateInQueue,
		"blocked_by":    []string{},
		"rank":          TrunkFixerRank,
		"allowed_paths": paths,
		"seat":          TrunkFixerSeat,
		"criteria": []map[string]string{{
			"criterion_id": DefectCriterion,
			"text":         criterionText,
			"state":        "not-done",
		}},
	})
	if err != nil {
		return "", Internalf("encoding the gate defect item: %v", err)
	}
	env := record.Envelope{
		RecordVersion: 1,
		Kind:          item.RecordKind,
		ID:            "item-" + id,
		Producer:      record.Producer{System: "tillr", Utility: Utility, Version: Version},
		CreatedAt:     l.cfg.Now().UTC(),
		Payload:       payload,
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return "", Incompatiblef("%v", err)
	}
	defer s.Close()
	created := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var state, fence string
		scanErr := tx.QueryRow(`SELECT state, COALESCE(allowed_paths, '[]') FROM items WHERE item_id = ?`, id).Scan(&state, &fence)
		switch {
		case scanErr == nil:
			declared, err := definition.ForReader(tx.Reader())
			if err != nil {
				return err
			}
			if finishedState(declared.Parsed, state) {
				return nil
			}
			var old []string
			if err := json.Unmarshal([]byte(fence), &old); err != nil {
				return err
			}
			// OQ-TSM1 (R-VO2): do not widen per-item allowed_paths on existing items.
			return appendEffect(tx, FixerAttachedKind, id, map[string]any{
				"item_id":        id,
				"defect_item":    id,
				"reporter":       reporter,
				"kept_candidate": false,
			}, l.cfg.Now())
		case errors.Is(scanErr, sql.ErrNoRows):
		default:
			return readFailure(scanErr)
		}
		if _, err := item.ApplyFiledAsRepair(ctx, tx, env, Utility, cutoffadmission.RepairDefect); err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil {
		return "", classifyWrite(err)
	}
	if created {
		l.reportf("loop: filed %s for the installed tillr-gate binary fault seen on %s (fence %s)\n", id, reporter, strings.Join(paths, ", "))
	}
	return id, nil
}

// hasGateSource reports whether the operated repository holds tillr-gate's source
// at tools/tillr-gate/.
func (l *Loop) hasGateSource(worktree string) bool {
	root := l.cfg.Root
	if root == "" {
		root = worktree
	}
	if root == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(root, "tools", "tillr-gate"))
	return err == nil && info.IsDir()
}

const installedGateFaultAlertObjectID = "tillr-gate"

func (l *Loop) holdConsumerInstalledGateFault(ctx context.Context, c Candidate, trigger, detail string) error {
	installedDigest := l.installedGateDigest()
	digestLabel := installedDigest
	if digestLabel == "" {
		digestLabel = "unknown"
	}
	faultDetail := fmt.Sprintf("fault is in the installed tillr build (trigger=%s, installed_digest=%s, direct checks passed): %s",
		trigger, digestLabel, clip(detail, defectEvidenceLimit))
	if err := l.holdItemFault(ctx, c, ReasonInstalledGateFault, faultDetail); err != nil {
		return err
	}
	l.reportf("loop: %s mover: %s\n", c.ItemID, holdrules.For(ReasonInstalledGateFault).Mover)
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var active int
		err := tx.Reader().QueryRow(`SELECT COUNT(*) FROM events
WHERE kind = ?
  AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)`,
			alarms.InstalledGateFaultKind, alarms.InstalledGateFaultClearedKind).Scan(&active)
		if err != nil {
			return err
		}
		if active > 0 {
			return nil
		}
		payload, err := json.Marshal(map[string]any{
			"item_id":          c.ItemID,
			"run_id":           c.RunID,
			"lane_id":          c.LaneID,
			"head_sha":         c.HeadSHA,
			"trigger":          trigger,
			"installed_digest": installedDigest,
			"detail":           detail,
			"message":          faultDetail,
			"remedy":           "install a repaired build or fix the consumer's check declaration",
		})
		if err != nil {
			return err
		}
		objID := installedGateFaultAlertObjectID
		_, err = tx.Append(event.Event{
			Kind:       alarms.InstalledGateFaultKind,
			ObjectType: "gate",
			ObjectID:   &objID,
			Payload:    payload,
			At:         at,
		})
		return err
	})
}

func clearInstalledGateFaultAlarmIfIdleTx(tx *store.Tx, at time.Time) error {
	faults, err := ReadItemFaults(tx.Reader())
	if err != nil {
		return err
	}
	for _, f := range faults {
		if f.Reason == ReasonInstalledGateFault {
			return nil
		}
	}
	var active int
	if err := tx.Reader().QueryRow(`SELECT COUNT(*) FROM events
WHERE kind = ?
  AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)`,
		alarms.InstalledGateFaultKind, alarms.InstalledGateFaultClearedKind).Scan(&active); err != nil || active == 0 {
		return err
	}
	objID := installedGateFaultAlertObjectID
	_, err = tx.Append(event.Event{
		Kind:       alarms.InstalledGateFaultClearedKind,
		ObjectType: "gate",
		ObjectID:   &objID,
		Payload:    []byte("{}"),
		At:         at,
	})
	return err
}

func (l *Loop) clearInstalledGateFault(ctx context.Context, itemID string) {
	if l.cfg.Store == "" || itemID == "" {
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		if f, ok := faults[itemID]; ok && f.Reason == ReasonInstalledGateFault {
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			if err := clearItemFaultHolds(tx, f.ItemID, at); err != nil {
				return err
			}
		}
		return clearInstalledGateFaultAlarmIfIdleTx(tx, at)
	})
}

// acquitInstalledGateFault verifies whether direct execution passes on c's worktree
// (proving the installed tillr-gate binary is at fault). When it passes:
//   - If the operated repository holds tools/tillr-gate/, it files or attaches to
//     the deduplicated gate defect item and acquits c behind it, keeping the finished
//     candidate for re-gating once the defect is resolved.
//   - Otherwise (consumer repository without tools/tillr-gate/), it files no defect
//     item, dispatches no worker, records the fault with its evidence, raises an
//     operator alert, and holds the candidate with an operator mover.
func (l *Loop) acquitInstalledGateFault(ctx context.Context, c *Candidate, trigger, detail string) (bool, error) {
	if l.cfg.Store == "" || c.Worktree == "" {
		return false, nil
	}
	if l.hasGateSource(c.Worktree) && c.ItemID == l.gateBinaryDefectID() {
		return false, nil
	}
	directOK, _, err := runDirectGateChecks(ctx, c.Worktree, c.BaseSHA, c.HeadSHA, l.cfg.LaneRoot)
	if err != nil {
		return false, err
	}
	if !directOK {
		return false, nil
	}
	if !l.hasGateSource(c.Worktree) {
		if err := l.holdConsumerInstalledGateFault(ctx, *c, trigger, detail); err != nil {
			return false, err
		}
		c.TrunkAcquitted = true
		return true, nil
	}
	defectID, err := l.fileGateBinaryDefectItem(ctx, c.ItemID, trigger, detail)
	if err != nil {
		return false, err
	}
	if err := l.holdBehindDefect(ctx, *c, defectID, gateBinaryDefectCommand); err != nil {
		return false, err
	}
	c.TrunkAcquitted = true
	l.reportf("loop: acquitted %s behind %s after %s (direct checks passed)\n", c.ItemID, defectID, trigger)
	return true, nil
}

func gateNoVerdictAttempts(r *store.Reader, c *Candidate) (int, error) {
	if c == nil || c.ItemID == "" || c.BaseSHA == "" || c.HeadSHA == "" {
		return 0, nil
	}
	var count int
	err := r.QueryRow(
		`SELECT COUNT(*) FROM events
		 WHERE kind=? AND object_type='run'
		   AND json_extract(payload, '$.item_id')=?
		   AND json_extract(payload, '$.base_sha')=?
		   AND json_extract(payload, '$.head_sha')=?
		   AND ts > COALESCE((
		     SELECT MAX(ts) FROM events
		     WHERE object_type='run' AND object_id=? AND kind=?
		   ), 0)`,
		gateNoVerdictKind, c.ItemID, c.BaseSHA, c.HeadSHA, c.RunID, CandidateRegateKind,
	).Scan(&count)
	return count, err
}

func gateNoVerdictExhausted(r *store.Reader, c *Candidate) (bool, error) {
	count, err := gateNoVerdictAttempts(r, c)
	return count >= gateNoVerdictAttemptLimit, err
}

func (l *Loop) gateNoVerdictExhausted(ctx context.Context, c *Candidate) (bool, error) {
	if l.cfg.Store == "" {
		return false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var exhausted bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		exhausted, err = gateNoVerdictExhausted(r, c)
		return err
	})
	return exhausted, err
}

// hasPriorGateNoVerdict reports whether this exact candidate/base binding has
// already reached no verdict since its last explicit re-gate. A same-tree
// preparation or retirement does not erase an observed outcome.
func (l *Loop) hasPriorGateNoVerdict(ctx context.Context, c Candidate) (bool, error) {
	if l.cfg.Store == "" {
		return false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var count int
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		count, err = gateNoVerdictAttempts(r, &c)
		return err
	})
	return count > 0, err
}
