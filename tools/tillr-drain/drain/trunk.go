package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/effectivebase"
	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanicjob"
	"github.com/mschulkind-oss/tillr-drain/internal/pathclaims"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// Broken-trunk detection and healing.
//
// This file is the loop's half of one rule: a red gate is a suspect until the failing
// checks are judged on the base the candidate was staged from. A check that is red
// there is the trunk's failure, not the candidate's, and the item is acquitted while one
// deduplicated fixer item is filed against the red sha. A check that is green on the base
// stays the candidate's problem and takes the ordinary gate refusal.
//
// The three words this file uses:
//
//   - *suspect*: a red gate whose failing checks have not been judged on the base yet.
//   - *trunk-already-red*: the replay reproduced the failure on the base, so the trunk is
//     red and the candidate is not at fault. The item is acquitted, never given a failing
//     verdict.
//   - *fixer*: the one item filed against a red trunk sha. It is a build item, ranked
//     first, fenced to what the suspect change and the failing checks can reach, and
//     forbidden from editing the gate's own code so it cannot pass by weakening the judge.
//
// A fixer cannot inherit a failure it was filed to repair. It rebases onto the trunk
// before its ordinary gate, then proves the named repairs on that candidate tree.

// DefaultRollingProgram is empty: the declared heavy checks are the after-merge proof,
// and no separate rolling program runs unless the operator names one with --rolling.
const DefaultRollingProgram = ""

// DefaultFixerGateProgram judges a named check after the ordinary candidate gate passes.
// The drain supplies the candidate flags and the proof's selector as --only.
const DefaultFixerGateProgram = loopAdapterProgram + " fixer-gate"

// DefaultReplayProgram re-runs a red gate's failing checks on the base, `{only}` being the
// comma-separated check ids. It is handed no candidate flags: it judges a revision.
const DefaultReplayProgram = "tillr-loop replay --only {only}"

func (l *Loop) fixerGateCodePaths() []string {
	checksDir := l.postLandingSettings().ChecksDir()
	if l.cfg.Root != "" {
		if configured, err := settings.ReadChecksDir(l.cfg.Root); err == nil {
			checksDir = configured
		}
	}
	return append(append([]string{}, GateCodePaths...), checksDir+"/")
}

// ReplayOutcome is what a replay of a set of checks answered on one revision.
//
// Known is the three-state honesty the rest of this repository uses: a replay program
// that is not there, or one that could not judge, answers Known=false, and the loop then
// refuses to acquit. Unknown is never "green": an unread replay leaves the gate's refusal
// standing, because the alternative is acquitting a candidate nobody cleared.
type ReplayOutcome struct {
	// Rev is the revision the replay ran on.
	Rev string
	// Red is the subset of the named checks that are red on Rev.
	Red []string
	// Known reports whether the replay actually ran.
	Known bool
	// CheckLogs maps a red check id to the output captured during replay.
	CheckLogs map[string]string
	Detail    string
}

// ReplayStep is the optional capability a Steps implementation may carry: replay a named
// set of checks on one revision without judging a candidate. ProcessSteps implements it;
// a stub that does not simply gets no acquittal, which is the conservative direction.
type ReplayStep interface {
	Replay(ctx context.Context, candidate Candidate, rev string, checks []string) (ReplayOutcome, error)
}

// RollingOutcome is one rolling run's answer.
type RollingOutcome struct {
	// Coverage preserves what was actually checked beside the judged tip.
	Coverage RollingCoverage
	// Green reports that every rolling check passed on the trunk range.
	Green bool
	// Stalled reports named checks with no output or CPU growth for sixty samples.
	Stalled bool
	// Known reports whether the rolling program reached a judgment. Unknown advances nothing.
	Known bool
	// ExitCode is the rolling program's exit code, or -1 when it could not start.
	ExitCode int
	// Detail is why the run did not judge: the program's stderr tail for any exit that is not
	// a verdict, or the start failure when there was no exit code to report.
	Detail string
	// FailingChecks is the checks that failed, when the program named them. A red run that
	// named none is Known=false: the loop files no fixer against a guess.
	FailingChecks []string
	// CheckWatches maps a failing check to its declared read and write paths.
	// The fence combines those paths with every commit in the red range.
	CheckWatches map[string][]string
	// SuspectPaths is the range the run examined, combined with the check watches.
	SuspectPaths []string
	// CheckLogs maps a failing check id to its log or triage file path.
	CheckLogs map[string]string
}

// RollingStep is the optional capability a Steps implementation may carry: run the rolling
// tier over a trunk range. ProcessSteps implements it; a stub without it means the loop
// asks for no rolling run and the watermark never advances.
type RollingStep interface {
	Rolling(ctx context.Context, baseSHA, tipSHA string) (RollingOutcome, error)
	// RollingConfigured reports whether a rolling program is named. A loop with none asks
	// for no run and writes no state, rather than spending a store write per tick to record
	// that it could not judge.
	RollingConfigured() bool
}

// rollingState is the watermark and the landings since it last advanced.
type rollingState struct {
	WatermarkSHA  string
	LandingsSince int
	LastRunAt     time.Time
	// LastTipSHA and LastOutcome remember the last run, so the forced run before
	// StopQueueDrained does not repeat a red run on a tip that has not moved. A red tip is
	// already held by its fixer; running the same range again would prove the same red.
	LastTipSHA  string
	LastOutcome string
}

// loadRollingState reads the one state row, answering the zero value when it is absent.
func (l *Loop) loadRollingState(ctx context.Context) (rollingState, error) {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return rollingState{}, Incompatiblef("%v", err)
	}
	defer s.Close()
	var (
		state rollingState
		last  int64
	)
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		row := r.QueryRow(`SELECT watermark_sha, landings_since, last_run_at, last_tip_sha, last_outcome FROM rolling_state WHERE id = 1`)
		scanErr := row.Scan(&state.WatermarkSHA, &state.LandingsSince, &last, &state.LastTipSHA, &state.LastOutcome)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return nil
		}
		return scanErr
	})
	if err != nil {
		return rollingState{}, readFailure(err)
	}
	if last > 0 {
		state.LastRunAt = time.UnixMilli(last).UTC()
	}
	return state, nil
}

// saveRollingState writes the one state row.
func (l *Loop) saveRollingState(ctx context.Context, state rollingState) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return Incompatiblef("%v", err)
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO rolling_state (id, watermark_sha, landings_since, last_run_at, last_tip_sha, last_outcome)
			 VALUES (1, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
			   watermark_sha = excluded.watermark_sha,
			   landings_since = excluded.landings_since,
			   last_run_at = excluded.last_run_at,
			   last_tip_sha = excluded.last_tip_sha,
			   last_outcome = excluded.last_outcome`,
			state.WatermarkSHA, state.LandingsSince, state.LastRunAt.UnixMilli(),
			state.LastTipSHA, state.LastOutcome,
		); err != nil {
			return Internalf("writing the rolling state: %v", err)
		}
		return nil
	})
}

const rollingOutcomeStalled = "stalled"

// recordRollingRun appends one rolling run to the log.
func (l *Loop) recordRollingRun(ctx context.Context, base, tip string, out RollingOutcome) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return Incompatiblef("%v", err)
	}
	defer s.Close()
	checks, err := json.Marshal(out.FailingChecks)
	if err != nil {
		return Internalf("encoding the rolling failing checks: %v", err)
	}
	skipped, err := json.Marshal(out.Coverage.SkippedChecks)
	if err != nil {
		return Internalf("encoding the rolling skipped checks: %v", err)
	}
	outcome := "red"
	if out.Green {
		outcome = "green"
	} else if out.Stalled {
		outcome = rollingOutcomeStalled
	} else if !out.Known {
		outcome = "unknown"
	}
	id := "rolling-" + stamp(l.cfg.Now().UTC()) + "-" + shortSHA(tip)
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO rolling_runs (run_id, base_sha, tip_sha, outcome, failing_checks, at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			id, base, tip, outcome, string(checks), l.cfg.Now().UTC().UnixMilli(),
		); err != nil {
			return Internalf("recording the rolling run: %v", err)
		}
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO rolling_coverage (run_id, spans_state, ran, cached, skipped_checks)
			 VALUES (?, ?, ?, ?, ?)`,
			id, out.Coverage.SpansState, out.Coverage.Ran, out.Coverage.Cached, string(skipped),
		); err != nil {
			return Internalf("recording the rolling coverage: %v", err)
		}
		return nil
	})
}

// rollingUnknownStreak is how many of the newest rolling runs in a row ended without a judgment.
func (l *Loop) rollingUnknownStreak(ctx context.Context) (int, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return 0, readFailure(err)
	}
	defer s.Close()
	streak := 0
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT outcome FROM rolling_runs ORDER BY at DESC, run_id DESC`)
		if err != nil {
			return readFailure(err)
		}
		defer rows.Close()
		for rows.Next() {
			var outcome string
			if err := rows.Scan(&outcome); err != nil {
				return readFailure(err)
			}
			if outcome != "unknown" {
				break
			}
			streak++
		}
		if err := rows.Err(); err != nil {
			return readFailure(err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return streak, nil
}

// bumpLandings advances the landing count the rolling trigger reads. It is called once per
// landed candidate, and it persists so a loop restarted mid-night does not forget how much
// trunk the rolling tier has not proved.
//
// It is one atomic UPSERT and not a read followed by a write: the count is taken inside a
// lane's goroutine, and a read transaction there would hold a shared lock against the
// other lane's gate verdict in the store's rollback-journal mode. One short write keeps
// the concurrency the two-lane case exists to prove.
func (l *Loop) bumpLandings(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			l.recordAlarmEvent(ctx, alarms.BumpLandingsFailed, "rolling", "rolling",
				alarms.BumpLandingsFailedKind, alarms.BumpLandingsClearedKind,
				err.Error(), nil)
			return
		}
		l.clearAlarmEvent(ctx, "rolling", "rolling", alarms.BumpLandingsFailedKind, alarms.BumpLandingsClearedKind)
	}()
	if l.gatePolicy.LandingStrategy == "after-merge" {
		tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return err
		}
		return l.startHeavy(ctx, tip)
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return Incompatiblef("%v", err)
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO rolling_state (id, landings_since) VALUES (1, 1)
			 ON CONFLICT(id) DO UPDATE SET landings_since = landings_since + 1`,
		); err != nil {
			return Internalf("recording a landing: %v", err)
		}
		return nil
	})
}

// rollingRuns is how many rolling runs this loop has made, green or red. The tick uses it
// to tell "the forced run happened" from "the forced run was not due", so it re-plans only
// when a run could have filed a fixer.
func (l *Loop) rollingRuns(result *LoopResult) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return result.RollingGreen + result.RollingRed
}

// trunkReading is what a trunk claim's proof lookup and replay found.
//
//   - Confirmed: every named check is red on the candidate's base and, when the trunk has
//     moved past that base, on the trunk tip too. RedSHA is the commit the fixer is filed
//     for: the tip when the base is behind it, the base otherwise.
//   - RepairedAt: the checks are red on the candidate's old base but not all red on the
//     tip, so the trunk is already repaired at that tip and no fixer is filed.
//   - Neither: the failure is the candidate's, or a replay could not judge.
//
// Red is the replay's red subset, so a caller can say what it saw.
type trunkReading struct {
	RedSHA          string
	BaseGreenChecks []string
	BaseReplay      *ReplayOutcome
	Red             []string
	Confirmed       bool
	RepairedAt      string
	CheckLogs       map[string]string
	Evidence        string // How the base (and tip, if needed) were judged.
	ReplayUnjudged  string
}

// trunkAlreadyRed judges the failing checks on the candidate's own base, and then on
// the current trunk tip. Only an all-red base replay can acquit: a newer
// trunk red does not erase the candidate's failure on a check that passed where it started;
// rolling files that newer trunk's independent fixer.
//
// The tip is the second question because work is always built against the latest trunk
// (the owner's ruling of 2026-11-18): a check red only on a base the trunk has moved past
// is a repair that already happened, and a fixer filed for that old base holds every item
// for nothing. On 2026-11-18 a run cut nine hours earlier filed fixer-main-1887afe2c948
// for a check the trunk had long since repaired. The tip run's recorded passes answer for
// the tip where they cover a check; only the rest is replayed there.
//
// A fixer cannot inherit any check it was filed to repair. A mixed refusal is
// returned whole, not split into a new verdict and an inherited failure.
// nonWrapperFailingChecks strips accompanying gate-wrapper entries (such as
// "gate:tillr-gate" emitted on a gate budget timeout) so base/tip replay
// confirming every real failing check was already red on trunk is not blocked
// by the wrapper entry.
func nonWrapperFailingChecks(checks []string) []string {
	var out []string
	for _, c := range checks {
		if strings.HasPrefix(c, "gate:") {
			continue
		}
		out = append(out, c)
	}
	return out
}

// heavyRepairTargetsCheck reports whether a heavy-repair-* item was filed to
// repair checkID (so it must never be acquitted on its own target check).
func heavyRepairTargetsCheck(itemID, checkID string) bool {
	if !IsHeavyRepairItem(itemID) || checkID == "" {
		return false
	}
	base := HeavyRepairBaseID(checkID)
	lower := strings.ToLower(itemID)
	return lower == base || strings.HasPrefix(lower, base+"-")
}

func (l *Loop) trunkAlreadyRed(ctx context.Context, candidate Candidate, gate GateOutcome) (trunkReading, error) {
	// A repair's replay base is outside the trunk proof's scope.
	if IsRemoteSyncItem(candidate.ItemID) {
		return trunkReading{}, nil
	}
	failingChecks := nonWrapperFailingChecks(gate.FailingChecks)
	if IsTrunkFixer(candidate.ItemID) {
		// A worker's trunk obstacle is not an ordinary gate verdict.
		if gate.Outcome != GateFailed {
			return trunkReading{}, nil
		}
		named, err := l.fixerNamedChecks(ctx, candidate.ItemID)
		if err != nil {
			return trunkReading{}, err
		}
		for _, failed := range failingChecks {
			for _, name := range named {
				if fixerCheckOverlaps(name, failed, candidate.Worktree) {
					return trunkReading{Evidence: "the fixer names " + name}, nil
				}
			}
		}
	}
	if IsHeavyRepairItem(candidate.ItemID) {
		if gate.Outcome != GateFailed {
			return trunkReading{}, nil
		}
		for _, failed := range failingChecks {
			if heavyRepairTargetsCheck(candidate.ItemID, failed) {
				return trunkReading{Evidence: "the heavy repair targets " + failed}, nil
			}
		}
	}
	replay, ok := l.cfg.Steps.(ReplayStep)
	if !ok || len(failingChecks) == 0 {
		return trunkReading{}, nil
	}
	base := candidate.BaseSHA
	if base == "" {
		base = l.laneBase(candidate.LaneID)
	}
	if base == "" {
		return trunkReading{}, nil
	}
	// A worker's trunk obstacle still requests a base replay. For an actual gate
	// failure, consult the proof first; a fork base is outside that proof's scope.
	useBaseProof := gate.Outcome == GateFailed && candidate.BaseRef == ""
	if gate.Outcome == GateFailed && len(gate.CheckLogs) > 0 {
		candidate.ReplayCheckLogs = gate.CheckLogs
	}
	baseCandidate := candidate
	if gate.Outcome == GateFailed && !IsRemoteSyncItem(candidate.ItemID) && !IsTrunkFixer(candidate.ItemID) && !candidate.ReenablesTests() {
		gateCopy := gate
		baseCandidate.FastReturnGate = &gateCopy
	}
	out, source, err := l.judgeTrunkChecks(ctx, replay, baseCandidate, base, failingChecks, useBaseProof)
	reading := trunkReading{Evidence: "base " + source}
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, errRestartPending) || cleanupLost(err) {
			return reading, err
		}
		cause := out.Detail
		if cause == "" {
			cause = err.Error()
		}
		l.recordAlarmEvent(ctx, alarms.TrunkReplayUnknown, "replay", "replay",
			alarms.TrunkReplayUnknownKind, alarms.TrunkReplayClearedKind,
			"trunk replay could not judge: "+cause, map[string]any{"rev": base})
		reading.ReplayUnjudged = cause
		reading.Evidence = "trunk replay could not judge: " + cause
		return reading, nil
	}
	if !out.Known {
		if source != "changed-package fast return" {
			cause := out.Detail
			if cause == "" {
				cause = fmt.Sprintf("replay on %s gave no verdict", shortSHA(base))
			}
			l.recordAlarmEvent(ctx, alarms.TrunkReplayUnknown, "replay", "replay",
				alarms.TrunkReplayUnknownKind, alarms.TrunkReplayClearedKind,
				"trunk replay could not judge: "+cause, map[string]any{"rev": base})
			reading.ReplayUnjudged = cause
			reading.Evidence = "trunk replay could not judge: " + cause
		}
		return reading, nil
	}
	if source != "proof record" {
		l.clearAlarmEvent(ctx, "replay", "replay", alarms.TrunkReplayUnknownKind, alarms.TrunkReplayClearedKind)
	}
	reading.BaseReplay = &out
	for _, check := range failingChecks {
		if !slices.Contains(out.Red, check) {
			reading.BaseGreenChecks = append(reading.BaseGreenChecks, check)
		}
	}
	reading.Red, reading.CheckLogs = out.Red, out.CheckLogs
	if IsTrunkFixer(candidate.ItemID) {
		reading.Red = failingChecks
	}
	if !allIn(failingChecks, out.Red) {
		return reading, nil
	}
	// A fork-series candidate's base is the fork's own HEAD, which the trunk tip does not
	// describe, so its base answers alone.
	if candidate.BaseRef != "" || l.cfg.Root == "" {
		reading.RedSHA, reading.Confirmed = base, true
		return reading, nil
	}
	tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return reading, err
	}
	if tip == "" || tip == base {
		reading.RedSHA, reading.Confirmed = base, true
		return reading, nil
	}
	tipOut, source, err := l.judgeTrunkChecks(ctx, replay, candidate, tip, failingChecks, true)
	reading.Evidence += "; tip " + source
	if err != nil || !tipOut.Known {
		// A tip nobody could judge confirms nothing: a fixer for the old base is the
		// defect this reading exists to prevent.
		return reading, err
	}
	if allIn(failingChecks, tipOut.Red) {
		reading.CheckLogs = joinCheckLogs(out.CheckLogs, tipOut.CheckLogs)
		reading.RedSHA, reading.Confirmed = tip, true
		if !IsTrunkFixer(candidate.ItemID) {
			reading.Red = tipOut.Red
		}
		return reading, nil
	}
	reading.RepairedAt, reading.CheckLogs = tip, nil
	return reading, nil
}

// redOnTip answers which of the checks are red on the trunk tip and whether that was judged.
func (l *Loop) redOnTip(ctx context.Context, replay ReplayStep, candidate Candidate, tip string, checks []string) ([]string, map[string]string, bool, error) {
	out, _, err := l.judgeTrunkChecks(ctx, replay, candidate, tip, checks, true)
	return out.Red, out.CheckLogs, out.Known, err
}

// goAffectedProofCheckID is the full check ID a green trunk proof covers. The bare
// goAffectedCheckID names only the check's family, so comparing a judged check list against
// it never matches.
const goAffectedProofCheckID = "go-affected/affected-tillr-go-test-packages-pass"

// judgeTrunkChecks uses only passes for the exact commit and exact check ID, plus
// green-<rev>.json whole-module coverage for go-affected/affected-tillr-go-test-packages-pass
// (which runs only at landing tier). Missing, unreadable, or red records cannot replace a replay.
func (l *Loop) judgeTrunkChecks(ctx context.Context, replay ReplayStep, candidate Candidate, rev string, checks []string, useProof bool) (ReplayOutcome, string, error) {
	rest := checks
	source := "replay"
	if useProof && l.cfg.Root != "" && filepath.Base(rev) == rev {
		if dir, err := heavyDirectory(ctx, l.cfg.Root); err == nil {
			passed := map[string]bool{}
			if green, err := readGreenProofFile(dir, rev); err == nil && !green.ProvedAt.IsZero() {
				greenPassed := map[string]bool{}
				for _, id := range green.Passed {
					if classifyCheckFromContext(ctx, checkresult.Observation{
						Check:  id,
						Commit: rev,
						Source: checkresult.CachedRecord,
						Word:   string(checkresult.Pass),
					}).Outcome == checkresult.Pass {
						passed[id] = true
						greenPassed[id] = true
					}
				}
				if !passed[goAffectedProofCheckID] && slices.Contains(checks, goAffectedProofCheckID) &&
					l.goAffectedCoveredByGreenProof(ctx, rev, candidate, greenPassed) &&
					classifyCheckFromContext(ctx, checkresult.Observation{
						Check:  goAffectedProofCheckID,
						Commit: rev,
						Source: checkresult.CachedRecord,
						Word:   string(checkresult.Pass),
					}).Outcome == checkresult.Pass {
					passed[goAffectedProofCheckID] = true
				}
			}
			if progress, err := readProgressCheckProof(dir, rev); err == nil {
				for id := range progress.At {
					if classifyCheckFromContext(ctx, checkresult.Observation{
						Check:  id,
						Commit: rev,
						Source: checkresult.CachedRecord,
						Word:   string(checkresult.Pass),
					}).Outcome == checkresult.Pass {
						passed[id] = true
					}
				}
			}
			rest = nil
			for _, id := range checks {
				if !passed[id] {
					rest = append(rest, id)
				}
			}
			if len(rest) == 0 {
				return ReplayOutcome{Rev: rev, Known: true}, "proof record", nil
			}
			if len(rest) != len(checks) {
				source = "proof record and replay"
			}
		}
	}
	rest = l.filterCandidateIntroducedChecks(ctx, candidate, rev, rest)
	if len(rest) == 0 {
		return ReplayOutcome{Rev: rev, Known: true}, "candidate-introduced check", nil
	}
	if candidate.FastReturnGate != nil && l.canFastReturnChangedPackages(ctx, candidate, *candidate.FastReturnGate, rest) {
		return ReplayOutcome{Rev: rev, Known: false}, "changed-package fast return", nil
	}
	if err := candidate.ReleaseLaneBeforeReplay(ctx); err != nil {
		return ReplayOutcome{}, source, err
	}
	out, err := restartWork(ctx, l, func(child context.Context) (ReplayOutcome, error) {
		return l.runReplay(child, replay, candidate, rev, rest)
	})
	if err != nil {
		return out, source, err
	}
	if !out.Known || out.Rev != "" && out.Rev != rev {
		if out.Detail == "" {
			out.Detail = fmt.Sprintf("replay of %s on %s gave no verdict", strings.Join(rest, ", "), shortSHA(rev))
		}
		out.Known = false
		return out, source, nil
	}
	return out, source, nil
}

// goAffectedCoveredByGreenProof answers whether green-<rev>.json's passed whole-module
// suites cover go-affected/affected-tillr-go-test-packages-pass at rev: either every
// tillr Go module present at rev passed its whole-suite check, or the candidate's
// go-affected failure summary names the failing packages and every module owning one
// passed its whole-suite check in green.Passed.
func (l *Loop) goAffectedCoveredByGreenProof(ctx context.Context, rev string, candidate Candidate, greenPassed map[string]bool) bool {
	if len(greenPassed) == 0 || l.cfg.Root == "" {
		return false
	}
	mods := tillrGoModulesAtRev(ctx, l.cfg.Root, rev)
	if len(mods) == 0 {
		return false
	}
	allModulesGreen := true
	for _, mod := range mods {
		if !greenPassed[tillrModuleProofCheckID(mod)] {
			allModulesGreen = false
			break
		}
	}
	if allModulesGreen {
		return true
	}
	if candidate.RunID == "" {
		return false
	}
	failingPkgs := readGoAffectedFailingPackages(l.cfg.Root, candidate.RunID)
	if len(failingPkgs) == 0 {
		return false
	}
	modPaths := make(map[string]string, len(mods))
	for _, mod := range mods {
		raw, err := heavyGitOutput(ctx, l.cfg.Root, "show", rev+":"+mod+"/go.mod")
		if err != nil {
			return false
		}
		mp := parseGoModPath(raw)
		if mp == "" {
			return false
		}
		modPaths[mod] = mp
	}
	for _, pkg := range failingPkgs {
		owner := ""
		ownerLen := -1
		for _, mod := range mods {
			if pkg == mod {
				owner = mod
				break
			}
			mp := modPaths[mod]
			if (pkg == mp || strings.HasPrefix(pkg, mp+"/")) && len(mp) > ownerLen {
				owner = mod
				ownerLen = len(mp)
			}
		}
		if owner == "" || !greenPassed[tillrModuleProofCheckID(owner)] {
			return false
		}
	}
	return true
}

func tillrModuleProofCheckID(mod string) string {
	kind := "go-tool"
	switch mod {
	case "tools/tillr":
		kind = "go-substrate"
	case "tools/tillr-gate":
		kind = "gate-runner"
	}
	return forkCheckDeclID(kind, mod+"'s whole suite passes", "")
}

func tillrGoModulesAtRev(ctx context.Context, root, rev string) []string {
	out, err := heavyGitOutput(ctx, root, "ls-tree", "-r", "--name-only", "-z", rev, "--", "tools")
	if err != nil || out == "" {
		return nil
	}
	seen := map[string]bool{}
	var mods []string
	for _, entry := range strings.Split(out, "\x00") {
		parts := strings.Split(entry, "/")
		if len(parts) != 3 || parts[0] != "tools" || parts[2] != "go.mod" {
			continue
		}
		if parts[1] != "tillr" && !strings.HasPrefix(parts[1], "tillr-") {
			continue
		}
		mod := "tools/" + parts[1]
		if !seen[mod] {
			seen[mod] = true
			mods = append(mods, mod)
		}
	}
	sort.Strings(mods)
	return mods
}

func readGoAffectedFailingPackages(root, runID string) []string {
	runDir := RunDir(root, runID)
	suffix := "-" + sanitizeLogComponent(goAffectedCheckID) + ".log"
	if entries, err := os.ReadDir(filepath.Join(runDir, "logs")); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), suffix) {
				continue
			}
			if raw, err := os.ReadFile(filepath.Join(runDir, "logs", entry.Name())); err == nil {
				if pkgs := parseGoAffectedFailingPackages(string(raw)); len(pkgs) > 0 {
					return pkgs
				}
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(runDir, "gate.stdout")); err == nil {
		if pkgs := parseGoAffectedFailingPackages(string(raw)); len(pkgs) > 0 {
			return pkgs
		}
	}
	return nil
}

func parseGoAffectedFailingPackages(text string) []string {
	var last []string
	var cur []string
	itemPrefix := ""
	inBlock := false
	valid := false
	flush := func() {
		if inBlock && valid && len(cur) > 0 {
			last = cur
		}
		cur = nil
		itemPrefix = ""
		inBlock = false
		valid = false
	}
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		switch line {
		case "go-affected: failing packages and tests:":
			flush()
			inBlock = true
			valid = true
			itemPrefix = "  "
			continue
		case "       | go-affected: failing packages and tests:":
			flush()
			inBlock = true
			valid = true
			itemPrefix = "       |   "
			continue
		}
		if !inBlock {
			continue
		}
		if !strings.HasPrefix(line, itemPrefix) || len(line) <= len(itemPrefix) || line[len(itemPrefix)] == ' ' {
			flush()
			continue
		}
		pkg, _, hasColon := strings.Cut(line[len(itemPrefix):], ": ")
		if !hasColon || pkg == "" || strings.ContainsAny(pkg, " \t") {
			valid = false
			continue
		}
		cur = append(cur, pkg)
	}
	flush()
	return last
}

func parseGoModPath(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line, _, _ = strings.Cut(line, "//")
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				return strings.Trim(fields[0], `"`)
			}
		}
	}
	return ""
}

// laneBasedOnTrunk reports whether the lane's recorded base is the trunk's: false for a
// fork-series lane, a workflow-node lane whose node base differs from its item base, and a
// non-landing loop.
func (l *Loop) laneBasedOnTrunk(lane string) bool {
	if l.nonLanding || l.laneForkTarget(lane) != "" {
		return false
	}
	itemBase := l.laneFile(lane, ItemBaseSHAFile)
	return itemBase == "" || itemBase == l.laneFile(lane, BaseSHAFile)
}

// moveLaneOntoTip rebases a returned worker's commits onto the trunk tip and records the
// tip as the lane's base, so the session it goes back to continues on the latest trunk. It
// answers the moved head, or "" when the lane is left as it was: a fork or workflow-node
// lane, whose base is not the trunk's, or a rebase that conflicts (aborted, with the lane
// reset to the head it had).
//
// from is the worker's own head; a gate candidate's lane also carries the loop's
// document-retirement commit, which is not the worker's to inherit.
func (l *Loop) moveLaneOntoTip(ctx context.Context, lane, from, tip string) (string, error) {
	if from == "" || !l.laneBasedOnTrunk(lane) {
		return "", nil
	}
	target := l.laneTarget(lane)
	original, err := l.revParse(ctx, target, "HEAD")
	if err != nil {
		return "", err
	}
	restore := func() {
		_, _ = l.git(ctx, target, "rebase", "--abort")
		_, _ = l.git(ctx, target, "reset", "-q", "--hard", original)
	}
	if original != from {
		if _, err := l.git(ctx, target, "reset", "-q", "--hard", from); err != nil {
			restore()
			return "", nil
		}
	}
	if _, err := l.git(ctx, target, "rebase", "-q", "--autostash", tip); err != nil {
		l.reportf("loop: lane %s could not be rebased onto %s: %v\n", lane, shortSHA(tip), err)
		restore()
		return "", nil
	}
	head, err := l.revParse(ctx, target, "HEAD")
	if err != nil {
		return "", err
	}
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(l.laneDirPath(lane), name), []byte(tip+"\n"), 0o644); err != nil {
			return "", Externalf("recording lane %s's base: %v", lane, err)
		}
	}
	return head, nil
}

// repairedAtTipDetail is what a worker is told when its trunk claim was red only on the
// base it started from.
func repairedAtTipDetail(checks []string, base, tip, moved string) string {
	detail := fmt.Sprintf("Checks %s are red on this run's base %s but pass on the trunk tip %s: the trunk is repaired at %s. Take in the latest trunk and continue.", strings.Join(checks, ", "), shortSHA(base), shortSHA(tip), shortSHA(tip))
	if moved != "" {
		return detail + fmt.Sprintf(" The loop rebased this lane's commits onto %s, so the lane's base is now %s.", shortSHA(tip), shortSHA(tip))
	}
	return detail + fmt.Sprintf(" The loop could not rebase this lane onto %s without a conflict, so the lane stays on %s.", shortSHA(tip), shortSHA(base))
}

func repairedAtTipReleasedDetail(checks []string, base, tip string) string {
	return fmt.Sprintf("Checks %s are red on this run's base %s but pass on the trunk tip %s: the trunk is repaired at %s. Take in the latest trunk and continue. The lane was released while checking the trunk, so the next run starts from the latest trunk.", strings.Join(checks, ", "), shortSHA(base), shortSHA(tip), shortSHA(tip))
}

func formatCheckList(checks []string) string {
	quoted := make([]string, len(checks))
	for i, c := range checks {
		quoted[i] = "`" + c + "`"
	}
	return strings.Join(quoted, ", ")
}

// undeclaredAtTipDetail formats the D-GP18 refusal opening and tip-rebase continuation
// when some or all failing checks of a gate refusal are no longer declared on the trunk tip.
func undeclaredAtTipDetail(undeclared, stillDeclared []string, base, tip, moved string) string {
	var cause string
	if len(undeclared) == 1 {
		cause = fmt.Sprintf("Check `%s` failed on this candidate's tree, but the trunk tip %s no longer declares it. This run started from %s, the last proved commit at the time, and the trunk has removed the check since. This is not a defect in the change.", undeclared[0], shortSHA(tip), shortSHA(base))
	} else {
		cause = fmt.Sprintf("Checks %s failed on this candidate's tree, but the trunk tip %s no longer declares them. This run started from %s, the last proved commit at the time, and the trunk has removed those checks since. This is not a defect in the change.", formatCheckList(undeclared), shortSHA(tip), shortSHA(base))
	}
	if len(stillDeclared) > 0 {
		if len(stillDeclared) == 1 {
			cause += fmt.Sprintf(" Check `%s` is still declared at the trunk tip and this change's to fix.", stillDeclared[0])
		} else {
			cause += fmt.Sprintf(" Checks %s are still declared at the trunk tip and this change's to fix.", formatCheckList(stillDeclared))
		}
	}
	if moved != "" {
		return cause + fmt.Sprintf(" The loop rebased this lane's commits onto %s, so the lane's base is now %s. Continue on the latest trunk.", shortSHA(tip), shortSHA(tip))
	}
	return cause + fmt.Sprintf(" The loop could not rebase this lane onto %s without a conflict, so the lane stays on %s.", shortSHA(tip), shortSHA(base))
}

// readDeclaredChecksAtCommit reads the check ids declared in checksDir/*.json on commit
// rev without checking out rev. It returns (nil, false) when rev, checksDir, or any
// declaration file cannot be read or parsed.
func readDeclaredChecksAtCommit(ctx context.Context, root, rev, checksDir string, env subprocenv.SubprocessEnvSpec) (map[string]bool, bool) {
	if root == "" || rev == "" || checksDir == "" {
		return nil, false
	}
	spec := rev + ":" + filepath.ToSlash(strings.TrimSuffix(checksDir, "/"))
	typCmd := exec.CommandContext(ctx, "git", "-C", root, "cat-file", "-t", spec)
	env.Apply(typCmd)
	typOut, err := typCmd.Output()
	if err != nil || strings.TrimSpace(string(typOut)) != "tree" {
		return nil, false
	}
	lsCmd := exec.CommandContext(ctx, "git", "-C", root, "ls-tree", "-z", spec)
	env.Apply(lsCmd)
	lsOut, err := lsCmd.Output()
	if err != nil {
		return nil, false
	}
	ids := map[string]bool{}
	for _, entry := range strings.Split(string(lsOut), "\x00") {
		if entry == "" {
			continue
		}
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok || !strings.HasSuffix(name, ".json") {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 3 || fields[1] != "blob" {
			continue
		}
		blobCmd := exec.CommandContext(ctx, "git", "-C", root, "cat-file", "-p", fields[2])
		env.Apply(blobCmd)
		raw, err := blobCmd.Output()
		if err != nil {
			return nil, false
		}
		var decl struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &decl); err != nil {
			return nil, false
		}
		if decl.ID != "" {
			ids[decl.ID] = true
		}
	}
	return ids, true
}

func (l *Loop) canHandleUndeclaredAtTip(candidate *Candidate) bool {
	return l != nil && candidate != nil && l.cfg.Root != "" && candidate.BaseRef == "" &&
		!IsRemoteSyncItem(candidate.ItemID) && !IsTrunkFixer(candidate.ItemID)
}

func (l *Loop) declaredChecksAtBaseAndTip(ctx context.Context, base, tip string) (baseChecks, tipChecks map[string]bool, ok bool) {
	if base == "" || tip == "" || base == tip {
		return nil, nil, false
	}
	checksDir := l.postLandingSettings().ChecksDir()
	if configured, err := settings.ReadChecksDir(l.cfg.Root); err == nil && configured != "" {
		checksDir = configured
	}
	if checksDir == "" {
		checksDir = "tools/gate/checks"
	}
	gitEnv := subprocenv.Git(nil, laneCeilingDir(l.cfg.LaneRoot)).WithMergeRaw(l.cfg.ChildEnv...)
	tipChecks, tipOK := readDeclaredChecksAtCommit(ctx, l.cfg.Root, tip, checksDir, gitEnv)
	if !tipOK {
		return nil, nil, false
	}
	baseChecks, baseOK := readDeclaredChecksAtCommit(ctx, l.cfg.Root, base, checksDir, gitEnv)
	if !baseOK {
		return nil, nil, false
	}
	return baseChecks, tipChecks, true
}

// failingChecksRemovedAtTip classifies a recorded gate failure against the declaration
// trees at the candidate base and the moved trunk tip. It deliberately requires both
// declaration trees to be readable: uncertainty must leave conflict/replay routing intact.
func (l *Loop) failingChecksRemovedAtTip(ctx context.Context, base, tip string, failing []string) (undeclared, stillDeclared []string, ok bool) {
	baseChecks, tipChecks, ok := l.declaredChecksAtBaseAndTip(ctx, base, tip)
	if !ok || len(failing) == 0 {
		return nil, nil, false
	}
	for _, id := range failing {
		if id == "" {
			return nil, nil, false
		}
		if baseChecks[id] && !tipChecks[id] {
			undeclared = append(undeclared, id)
		} else {
			stillDeclared = append(stillDeclared, id)
		}
	}
	return undeclared, stillDeclared, true
}

// filterCandidateIntroducedChecks drops failing checks that are declared on candidate
// but absent from rev's declaration tree, attributing them to the candidate rather than
// replaying an unknown check name on rev.
func (l *Loop) filterCandidateIntroducedChecks(ctx context.Context, candidate Candidate, rev string, checks []string) []string {
	if l == nil || l.cfg.Root == "" || rev == "" || len(checks) == 0 {
		return checks
	}
	if candidate.HeadSHA == "" && candidate.Worktree == "" {
		return checks
	}
	checksDir := l.postLandingSettings().ChecksDir()
	if configured, err := settings.ReadChecksDir(l.cfg.Root); err == nil && configured != "" {
		checksDir = configured
	}
	if checksDir == "" {
		checksDir = "tools/gate/checks"
	}
	gitEnv := subprocenv.Git(nil, laneCeilingDir(l.cfg.LaneRoot)).WithMergeRaw(l.cfg.ChildEnv...)
	revChecks, revOK := readDeclaredChecksAtCommit(ctx, l.cfg.Root, rev, checksDir, gitEnv)
	if !revOK {
		return checks
	}
	var candChecks map[string]bool
	var candOK bool
	if candidate.HeadSHA != "" {
		candChecks, candOK = readDeclaredChecksAtCommit(ctx, l.cfg.Root, candidate.HeadSHA, checksDir, gitEnv)
	}
	if !candOK && candidate.Worktree != "" {
		candChecks, candOK = readDeclaredChecksAtCommit(ctx, candidate.Worktree, "HEAD", checksDir, gitEnv)
	}
	if !candOK {
		return checks
	}
	var remaining []string
	for _, id := range checks {
		if !revChecks[id] && candChecks[id] {
			continue
		}
		remaining = append(remaining, id)
	}
	return remaining
}

// handleUndeclaredAtTipGateRefusal implements D-GP18: when one or more failing checks
// of a gate refusal were declared on the candidate's base and are absent from
// tools/gate/checks/ on the trunk tip (with tip != base and a readable tip declaration
// directory), it rebases the lane onto the tip via moveLaneOntoTip, attaches the D-GP18
// cause (naming any still-declared checks apart as this change's to fix) and
// continuation detail, and files no fixer for the removed checks. Doubt keeps the
// ordinary refusal.
func (l *Loop) handleUndeclaredAtTipGateRefusal(ctx context.Context, candidate *Candidate, gate GateOutcome) (bool, error) {
	if !l.canHandleUndeclaredAtTip(candidate) || gate.Outcome != GateFailed || len(gate.FailingChecks) == 0 {
		return false, nil
	}
	base := candidate.BaseSHA
	if base == "" {
		base = l.laneBase(candidate.LaneID)
	}
	if base == "" {
		return false, nil
	}
	tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil || tip == "" || tip == base {
		return false, nil
	}
	undeclared, stillDeclared, ok := l.failingChecksRemovedAtTip(ctx, base, tip, gate.FailingChecks)
	if !ok || len(undeclared) == 0 {
		return false, nil
	}
	// Bind the refusal evidence to the tested candidate before changing the
	// continuation base and head. The rebase has no verdict of its own.
	checks := candidate.RequiredFailures
	if len(checks) == 0 {
		checks = gateFailingChecksForCandidate(RunDir(l.cfg.Root, candidate.RunID), *candidate, l.cfg.Root)
	}
	from := candidate.WorkerHeadSHA
	if from == "" {
		from = candidate.HeadSHA
	}
	moved, err := l.moveLaneOntoTip(ctx, candidate.LaneID, from, tip)
	if err != nil {
		return false, err
	}
	detail := undeclaredAtTipDetail(undeclared, stillDeclared, base, tip, moved)
	if moved != "" {
		candidate.RequiredFailures = checks
		candidate.BaseSHA, candidate.HeadSHA, candidate.WorkerHeadSHA = tip, moved, moved
		candidate.ClearTakeIn()
	}
	candidate.RefusalDetail = strings.TrimSpace(candidate.RefusalDetail + " " + detail)
	candidate.TrunkMoved = true
	if len(stillDeclared) == 0 {
		l.reportf("loop: %s's failing gate checks (%s) are no longer declared at %s, so no fixer is filed\n", candidate.ItemID, strings.Join(undeclared, ", "), shortSHA(tip))
	} else {
		l.reportf("loop: %s's failing gate checks (%s) are no longer declared at %s (still declared: %s), so no fixer is filed for the removed checks\n", candidate.ItemID, strings.Join(undeclared, ", "), shortSHA(tip), strings.Join(stillDeclared, ", "))
	}
	return true, nil
}

// acquitTrunkAlreadyRed is the gate-failure fork: it answers true when the failure was
// the trunk's and the item has been acquitted (a refusal recorded, a fixer filed, the
// item held blocked), and false when the ordinary gate refusal should stand. A failure red
// only on a base the trunk has repaired since files no fixer: the lane is brought onto the
// tip and the ordinary refusal goes back to its worker saying so.
func (l *Loop) acquitTrunkAlreadyRed(ctx context.Context, candidate *Candidate, gate GateOutcome, result *LoopResult) (bool, error) {
	_, acquitted, err := l.settleTrunkAlreadyRed(ctx, candidate, gate, result)
	return acquitted, err
}

// gateRebasedRepaired is returned by settleTrunkAlreadyRed when a gate failure was red
// only on the candidate's old base and the candidate has been moved onto the repaired
// trunk tip for another gate without a worker run.
const gateRebasedRepaired = "rebased-repaired"

// settleTrunkAlreadyRed implements OQ-GP7:
//   - If the failing checks are not confirmed red on base and trunk tip, returns ("", false, nil)
//     (or returns gateRebasedRepaired when repaired on tip so the candidate is re-gated).
//   - If confirmed red on trunk tip:
//   - Compare candidate's changed paths against each red check's declared `reads`
//     (defaulting to ["."] when undeclared, matching checkfiles.go).
//   - If disjoint from every red check's declared reads, promote gate.verdict.json (if
//     present) to pass-inherited and return (GatePassedInherited, false, nil) so the
//     candidate lands.
//   - Otherwise, file/attach the fixer and hold the item behind the fixer with a reason
//     naming the check, fixer, and intersecting paths.
func (l *Loop) settleTrunkAlreadyRed(ctx context.Context, candidate *Candidate, gate GateOutcome, result *LoopResult) (string, bool, error) {
	// Every move below changes the candidate's binding, so the pair this failed gate judged
	// is recorded first: the refusal reads the verdict against that pair, not the moved one.
	recordGatedBinding(candidate)
	if handled, err := l.handleUndeclaredAtTipGateRefusal(ctx, candidate, gate); err != nil {
		return "", false, err
	} else if handled {
		return "", false, nil
	}
	reading, err := l.trunkAlreadyRed(ctx, *candidate, gate)
	candidate.BaseGreenChecks = reading.BaseGreenChecks
	if err != nil {
		return "", false, err
	}
	if reading.BaseReplay != nil {
		for i := range candidate.RequiredFailures {
			check := &candidate.RequiredFailures[i]
			if slices.Contains(reading.BaseReplay.Red, check.CheckID) {
				check.BaseResult, check.BaseLogRef = "fail", reading.BaseReplay.CheckLogs[check.CheckID]
			}
		}
	}

	if slices.ContainsFunc(gate.FailingChecks, exactOfferedCheck) {
		var offered bool
		if err := l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND json_extract(payload,'$.run_id')=?)`, callOffered, judgeWriterRun(*candidate)).Scan(&offered)
		}); err != nil {
			return "", false, err
		}
		if offered {
			// Attribution informs the return; it cannot waive this offer's
			// required proof or place the offer behind an unrelated trunk fix.
			return "", false, nil
		}
	}

	if !reading.Confirmed && (reading.RepairedAt == "" || strings.HasSuffix(reading.Evidence, "tip proof record")) {
		out, held, handled, err := l.settleOpenTrunkFixerCases(ctx, candidate, gate, result)
		if handled || err != nil {
			return out, held, err
		}
	}
	if reading.RepairedAt != "" {
		if recErr := recordTrunkRepair(ctx, l.cfg.Root, reading.RepairedAt, "trunk repaired at "+shortSHA(reading.RepairedAt)); recErr != nil {
			l.reportf("loop: %s trunk repair at %s not recorded: %v\n", candidate.ItemID, shortSHA(reading.RepairedAt), recErr)
		}
		oldBase := candidate.BaseSHA
		if candidate.LaneReleasedForReplay() {
			candidate.RestartOnTip = true
			l.reportf("loop: %s's gate failure is red only on its base %s; the trunk is repaired at %s, so no fixer is filed (rebased onto %s for re-gate)\n", candidate.ItemID, shortSHA(oldBase), shortSHA(reading.RepairedAt), shortSHA(reading.RepairedAt))
			return gateRebasedRepaired, false, nil
		}
		if l.cfg.Root != "" && candidate.Worktree != "" && l.laneBasedOnTrunk(candidate.LaneID) {
			rebased, err := l.rebaseCandidateOntoTip(ctx, *candidate, reading.RepairedAt)
			if err != nil {
				return "", false, err
			}
			*candidate = rebased
			l.reportf("loop: %s's gate failure is red only on its base %s; the trunk is repaired at %s, so no fixer is filed (rebased onto %s for re-gate)\n", candidate.ItemID, shortSHA(oldBase), shortSHA(reading.RepairedAt), shortSHA(reading.RepairedAt))
			return gateRebasedRepaired, false, nil
		}
		from := candidate.WorkerHeadSHA
		if from == "" {
			from = candidate.HeadSHA
		}
		moved, err := l.moveLaneOntoTip(ctx, candidate.LaneID, from, reading.RepairedAt)
		if err != nil {
			return "", false, err
		}
		detail := repairedAtTipDetail(gate.FailingChecks, oldBase, reading.RepairedAt, moved)
		if moved != "" {
			candidate.BaseSHA, candidate.HeadSHA, candidate.WorkerHeadSHA = reading.RepairedAt, moved, moved
			candidate.ClearTakeIn()
		}
		candidate.RefusalDetail = strings.TrimSpace(candidate.RefusalDetail + " " + detail)
		l.reportf("loop: %s's gate failure is red only on its base %s; the trunk is repaired at %s, so no fixer is filed\n", candidate.ItemID, shortSHA(oldBase), shortSHA(reading.RepairedAt))
		return "", false, nil
	}
	if !reading.Confirmed {
		evidence := reading.Evidence
		if evidence == "" {
			evidence = "not checked"
		}
		if reading.RepairedAt == "" {
			held, err := l.holdForOpenTestFix(ctx, candidate, gate, evidence)
			if err != nil {
				return "", false, err
			}
			if held {
				return "", true, nil
			}
			if !strings.HasPrefix(reading.Evidence, "the fixer names ") {
				if quarantined, qerr := l.tryPreGateFlakeQuarantine(ctx, candidate, gate); qerr != nil {
					return "", false, qerr
				} else if quarantined {
					return GatePassedInherited, false, nil
				}
			}
		}
		if reading.ReplayUnjudged != "" {
			msg := "trunk replay could not judge: " + reading.ReplayUnjudged
			candidate.RefusalDetail = strings.TrimSpace(candidate.RefusalDetail + " " + msg)
			l.reportf("loop: gate failed %s: recording a refusal, not a verdict (%s)\n", candidate.ItemID, msg)
			return "", false, nil
		}
		l.reportf("loop: gate failed %s: recording a refusal, not a verdict (trunk evidence: %s)\n", candidate.ItemID, evidence)
		return "", false, nil
	}
	changedPaths := gate.CandidateChangedPaths
	if len(changedPaths) == 0 {
		changedPaths = gate.SuspectPaths
	}
	if len(changedPaths) == 0 && candidate.BaseSHA != "" && candidate.Worktree != "" {
		if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
			var err error
			changedPaths, err = ps.changedPaths(*candidate)
			if err != nil {
				return "", false, err
			}
		}
	}
	checkReads := gate.CheckReads
	if checkReads == nil {
		checkReads = gate.CheckWatches
	}
	// Graphstore facts only hold on narrow reads. Without a fact, a live gate and
	// replay still follow OQ-GP7: whole-tree or undeclared reads cover every path.
	holdable := reading.Red
	if l.decoupleHeavyFailures(ctx) && len(holdable) > 0 {
		if _, heavy, _, invErr := l.gateCheckInventoryWithHeavy(ctx); invErr == nil && len(heavy) > 0 {
			var nonHeavy, decoupledHeavy []string
			for _, id := range holdable {
				if heavy[id] {
					decoupledHeavy = append(decoupledHeavy, id)
				} else {
					nonHeavy = append(nonHeavy, id)
				}
			}
			if len(decoupledHeavy) > 0 {
				logs := preferReplayCheckLogs(gate.CheckLogs, reading.CheckLogs)
				heavyChecks := make([]HeavyCheck, 0, len(decoupledHeavy))
				for _, id := range decoupledHeavy {
					heavyChecks = append(heavyChecks, HeavyCheck{
						CheckID: id,
						Result:  "fail",
						LogPath: logs[id],
					})
				}
				if repErr := l.fileBestEffortHeavyRepairs(ctx, reading.RedSHA, heavyChecks); repErr != nil {
					l.reportf("loop: %s best-effort heavy repair for %s failed: %v\n", candidate.ItemID, strings.Join(decoupledHeavy, ", "), repErr)
				}
				holdable = nonHeavy
				if len(holdable) == 0 {
					if err := l.promoteVerdictPassInherited(ctx, *candidate, reading.RedSHA, decoupledHeavy); err != nil {
						return "", false, err
					}
					l.reportf("loop: %s acquitted as pass-inherited: decoupled heavy check(s) (%s) on %s do not block ordinary landing\n",
						candidate.ItemID, strings.Join(decoupledHeavy, ", "), shortSHA(reading.RedSHA))
					return GatePassedInherited, false, nil
				}
			}
		}
	}
	if waits, ok := l.graphTrunkWaits(ctx, candidate.ItemID); ok {
		excluded := waits.Excluded()
		gate.RedMechanics = waits.RemedyItems()
		merged := make(map[string][]string, len(checkReads)+len(waits.Reds))
		for k, v := range checkReads {
			merged[k] = v
		}
		for _, r := range waits.Reds {
			if len(merged[r.CheckID]) == 0 && len(r.Reads) > 0 {
				merged[r.CheckID] = r.Reads
			}
			if !graphpolicy.NarrowReads(effectiveReads(r.CheckID, merged)) {
				excluded[r.CheckID] = true
			}
		}
		holdable = graphpolicy.DropChecks(holdable, excluded)
		checkReads = merged
	}
	intersecting := intersectingRedPaths(holdable, checkReads, changedPaths)
	isNonBlockingRepair := IsHeavyRepairItem(candidate.ItemID) || (!IsTrunkFixer(candidate.ItemID) && l.isTrunkRepairCandidate(ctx, candidate.ItemID))
	if (len(intersecting) == 0 && len(changedPaths) > 0) || isNonBlockingRepair {
		if err := l.promoteVerdictPassInherited(ctx, *candidate, reading.RedSHA, reading.Red); err != nil {
			return "", false, err
		}
		if isNonBlockingRepair && (len(intersecting) > 0 || len(changedPaths) == 0) {
			l.reportf("loop: %s acquitted as pass-inherited (non-blocking trunk repair): unrelated red checks (%s) on %s do not hold repair item\n",
				candidate.ItemID, strings.Join(reading.Red, ", "), shortSHA(reading.RedSHA))
		} else {
			l.reportf("loop: %s acquitted as pass-inherited: red checks (%s) on %s do not read %s\n",
				candidate.ItemID, strings.Join(reading.Red, ", "), shortSHA(reading.RedSHA), strings.Join(changedPaths, ", "))
		}
		return GatePassedInherited, false, nil
	}
	if len(gate.CheckLogs) > 0 && len(candidate.ReplayCheckLogs) == 0 {
		candidate.ReplayCheckLogs = gate.CheckLogs
	}
	trunkLogs := make(map[string]string, len(reading.CheckLogs)+len(holdable))
	for id, ref := range reading.CheckLogs {
		if ref != "" {
			trunkLogs[id] = ref
		}
	}
	for _, id := range holdable {
		if trunkLogs[id] != "" {
			continue
		}
		if reading.RedSHA != "" {
			if heavyLog := l.heavyLog(reading.RedSHA, id); heavyLog != "" {
				if _, statErr := os.Stat(heavyLog); statErr == nil {
					trunkLogs[id] = heavyLog
					continue
				}
			}
		}
		if candLog := gate.CheckLogs[id]; candLog != "" && !isCandidateOwnedLogPath(candLog, l.cfg.Root, *candidate) {
			trunkLogs[id] = candLog
		}
	}
	gate.CheckLogs = trunkLogs
	held, inherited, err := l.acquitRedWithPathsOutcome(ctx, candidate, gate, reading.RedSHA, holdable, intersecting, result, false)
	if err != nil {
		return "", false, err
	}
	if inherited {
		return GatePassedInherited, false, nil
	}
	return "", held, nil
}

// promoteVerdictPassInherited rewrites <runDir>/gate.verdict.json (when present) from
// "fail" to "pass-inherited" so tillr-land accepts the candidate with inherited failures
// recorded. If no verdict file exists (e.g. a stubbed test without verdict files), it is
// a no-op.
func (l *Loop) promoteVerdictPassInherited(ctx context.Context, candidate Candidate, tipSHA string, redChecks []string) error {
	return l.promoteVerdictPassInheritedWith(ctx, candidate, tipSHA, redChecks, false)
}

func (l *Loop) promoteVerdictPassInheritedWith(ctx context.Context, candidate Candidate, tipSHA string, redChecks []string, allowPass bool) error {
	if l.cfg.Root == "" || candidate.RunID == "" {
		return nil
	}
	verdictPath := filepath.Join(RunDir(l.cfg.Root, candidate.RunID), GateVerdictRecord)
	raw, err := os.ReadFile(verdictPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	env, err := record.Decode(raw)
	if err != nil {
		return err
	}
	var payload map[string]any
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return err
	}
	res, _ := payload["result"].(string)
	if res == "" || res == GatePassedInherited {
		return nil
	}
	outcome := classifyCheckFromContext(ctx, checkresult.Observation{
		Commit:   candidate.HeadSHA,
		Worktree: candidate.Worktree,
		Source:   checkresult.ResultWord,
		Word:     res,
	}).Outcome
	if outcome != checkresult.Fail && !(allowPass && outcome == checkresult.Pass) {
		return nil
	}
	if err := l.checkHintedGateFailure(ctx, candidate, payload); err != nil {
		return err
	}
	redSet := map[string]bool{}
	for _, c := range redChecks {
		redSet[c] = true
	}
	if checksRaw, ok := payload["checks"].([]any); ok {
		for _, item := range checksRaw {
			if m, ok := item.(map[string]any); ok {
				if id, _ := m["check_id"].(string); redSet[id] {
					r, _ := m["result"].(string)
					if r != "" && r != "inherited" && classifyCheckFromContext(ctx, checkresult.Observation{
						Check:    id,
						Commit:   candidate.HeadSHA,
						Worktree: candidate.Worktree,
						Source:   checkresult.ResultWord,
						Word:     r,
					}).Outcome == checkresult.Fail {
						m["result"] = "inherited"
					}
				}
			}
		}
	}
	inherited := make([]InheritedFailure, 0, len(redChecks))
	for _, c := range redChecks {
		inherited = append(inherited, InheritedFailure{
			CheckID: c,
			TipSHA:  tipSHA,
			Output:  fmt.Sprintf("%s failed on trunk tip %s", c, shortSHA(tipSHA)),
		})
	}
	payload["result"] = GatePassedInherited
	payload["inherited_failures"] = inherited
	encodedPayload, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	env.Payload = encodedPayload
	encodedEnv, err := record.Encode(env)
	if err != nil {
		return err
	}
	return os.WriteFile(verdictPath, encodedEnv, 0o644)
}

// acquitRed records a replay's red base against a candidate: the fixer filed or attached,
// the trunk refusal recorded, and the item held blocked behind the fixer.
func (l *Loop) acquitRed(ctx context.Context, candidate Candidate, gate GateOutcome, redSHA string, redChecks []string, result *LoopResult) error {
	_, err := l.acquitRedWithPaths(ctx, &candidate, gate, redSHA, redChecks, nil, result)
	return err
}

func (l *Loop) terminalTrunkFixerState(ctx context.Context, fixerID string) (state string, terminal bool, err error) {
	if fixerID == "" || l.cfg.Store == "" {
		return "", false, nil
	}
	err = l.readStore(ctx, func(r *store.Reader) error {
		declared, dErr := definition.ForReader(r)
		if dErr != nil {
			return dErr
		}
		if scanErr := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixerID).Scan(&state); scanErr != nil {
			return scanErr
		}
		terminal = finishedState(declared.Parsed, state)
		return nil
	})
	return state, terminal, err
}

func (l *Loop) acquitRedWithPaths(ctx context.Context, candidate *Candidate, gate GateOutcome, redSHA string, redChecks []string, intersectingPaths []string, result *LoopResult) (bool, error) {
	held, _, err := l.acquitRedWithPathsOutcome(ctx, candidate, gate, redSHA, redChecks, intersectingPaths, result, false)
	return held, err
}

func (l *Loop) acquitRedWithPathsOutcome(ctx context.Context, candidate *Candidate, gate GateOutcome, redSHA string, redChecks []string, intersectingPaths []string, result *LoopResult, allowPass bool) (held bool, inherited bool, err error) {
	// The candidate's diff starts at its red base; it cannot name the earlier
	// commits that broke that base. Include the whole range since proved green.
	var green string
	if l.gatePolicy.LandingStrategy == "after-merge" {
		var err error
		green, err = heavyGreen(ctx, l.cfg.Root)
		if err != nil {
			return false, false, err
		}
	} else {
		state, err := l.loadRollingState(ctx)
		if err != nil {
			return false, false, err
		}
		green = state.WatermarkSHA
	}
	suspectPaths, err := l.rangePaths(ctx, green, redSHA)
	if err != nil {
		return false, false, err
	}
	gate.SuspectPaths = append(gate.SuspectPaths, suspectPaths...)
	note := ""

	fixerID, err := l.routeTrunkFixer(ctx, redSHA, redChecks, gate, note, candidate.ItemID, candidate.ReplayCheckLogs)
	if err != nil {
		return false, false, err
	}
	if fixerState, terminal, stateErr := l.terminalTrunkFixerState(ctx, fixerID); stateErr != nil {
		return false, false, stateErr
	} else if terminal {
		if err := l.promoteVerdictPassInheritedWith(ctx, *candidate, redSHA, redChecks, allowPass); err != nil {
			return false, false, err
		}
		l.reportf("loop: %s acquitted as pass-inherited: existing trunk fixer %s is terminal (%s), so the candidate is not reattached to a completed hold\n",
			candidate.ItemID, fixerID, fixerState)
		return false, true, nil
	}
	if fixerID == candidate.ItemID {
		detail := fmt.Sprintf("%s already failed on trunk at %s and was added to this fixer because its change touches paths the check reads", strings.Join(redChecks, ", "), shortSHA(redSHA))
		l.reportf("loop: %s: %s\n", candidate.ItemID, detail)
		for _, check := range redChecks {
			if ref := gate.CheckLogs[check]; ref != "" {
				detail += "\n" + check + " output (" + ref + "): " + heavyBrief(legacyLogTail(ref))
			}
		}
		candidate.RefusalDetail = strings.TrimSpace(candidate.RefusalDetail + " " + detail)
		return false, false, nil
	}
	reason := graphpolicy.TrunkRedWaitReason(redChecks, fixerID, graphpolicy.MechanicOf(gate.RedMechanics, redChecks), intersectingPaths)
	err = l.holdBehindTrunkFixer(ctx, candidate, redSHA, redChecks, fixerID, reason, result)
	return err == nil, false, err
}

func (l *Loop) holdBehindTrunkFixer(ctx context.Context, candidate *Candidate, redSHA string, redChecks []string, fixerID, reason string, result *LoopResult) error {
	if err := l.recordTrunkRefusal(ctx, *candidate, redSHA, redChecks, fixerID); err != nil {
		return err
	}
	if err := l.cfg.Steps.ItemState(ctx, candidate.ItemID, candidate.RunID, StateBlocked, item.WaitingOn{Waiter: "item:" + fixerID, Reason: reason}); err != nil {
		return err
	}
	l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookBlocked, candidate.ItemID, StateBlocked, "")
	l.mu.Lock()
	result.TrunkAcquitted++
	l.mu.Unlock()
	l.reportf("loop: %s acquitted as trunk-already-red: %s red on %s, so %s is held blocked by %s\n",
		candidate.ItemID, strings.Join(redChecks, ", "), shortSHA(redSHA), candidate.ItemID, fixerID)
	candidate.TrunkAcquitted = true
	candidate.TrunkFixer = &trunkFixerHold{
		FixerID:       fixerID,
		RedSHA:        redSHA,
		FailingChecks: append([]string(nil), redChecks...),
	}
	return nil
}

// openFixerFor answers an unresolved trunk fixer that already names every one of checks.
func (l *Loop) openFixerFor(ctx context.Context, checks []string) (string, error) {
	if len(checks) == 0 {
		return "", nil
	}
	greenSHA := ""
	greenResolved := false
	found := ""
	err := l.readStore(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		rows, err := r.Query(`SELECT i.item_id,i.state,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id LIKE 'fixer-main-%' AND c.criterion_id='trunk-green' ORDER BY i.rank,i.item_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, state, text string
			if err := rows.Scan(&id, &state, &text); err != nil {
				return err
			}
			if !finishedState(declared.Parsed, state) && allIn(checks, fixerChecks(text)) {
				if !greenResolved {
					greenResolved = true
					if l.cfg.Root != "" {
						greenSHA, _ = resolveCommit(ctx, l.cfg.Root, GreenRef)
					}
				}
				if greenSHA != "" && fixerSupersededByGreenCommit(ctx, l.cfg.Root, greenSHA, id) {
					continue
				}
				found = id
				return nil
			}
		}
		return rows.Err()
	})
	return found, err
}

func (l *Loop) canFastReturnChangedPackages(ctx context.Context, candidate Candidate, gate GateOutcome, checks []string) bool {
	if len(checks) == 0 {
		return false
	}
	worktree := candidate.Worktree
	if worktree == "" && candidate.LaneID != "" {
		worktree = l.lanePath(candidate.LaneID)
	}
	if worktree == "" {
		worktree = l.cfg.Root
	}
	if l.cfg.Store != "" {
		overlaps, err := l.hasOpenFixerOverlappingChecks(ctx, checks, worktree)
		if err != nil || overlaps {
			return false
		}
	}
	changedPaths := gate.CandidateChangedPaths
	if len(changedPaths) == 0 {
		changedPaths = gate.SuspectPaths
	}
	if len(changedPaths) == 0 {
		changedPaths = candidate.CandidateChangedPaths
	}
	if len(changedPaths) == 0 && worktree != "" && candidate.BaseSHA != "" && candidate.HeadSHA != "" {
		changedPaths = candidateChangedPaths(ctx, Candidate{
			Worktree: worktree,
			BaseSHA:  candidate.BaseSHA,
			HeadSHA:  candidate.HeadSHA,
		})
	}
	if len(changedPaths) == 0 {
		return false
	}
	checkReads := gate.CheckReads
	if checkReads == nil {
		checkReads = gate.CheckWatches
	}
	checkLogs := gate.CheckLogs
	if checkLogs == nil {
		checkLogs = candidate.ReplayCheckLogs
	}
	return changedPackagesCoverFailingTests(ChangedPackageAttribution{
		Root:         l.cfg.Root,
		Worktree:     worktree,
		RunID:        candidate.RunID,
		Commit:       candidate.HeadSHA,
		Checks:       checks,
		ChangedPaths: changedPaths,
		CheckReads:   checkReads,
		CheckLogs:    checkLogs,
	})
}

func (l *Loop) hasOpenFixerOverlappingChecks(ctx context.Context, checks []string, worktree string) (bool, error) {
	if len(checks) == 0 {
		return false, nil
	}
	greenSHA := ""
	greenResolved := false
	overlaps := false
	err := l.readStore(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		rows, err := r.Query(`SELECT i.item_id,i.state,COALESCE(c.text,'') FROM items i LEFT JOIN item_criteria c ON i.item_id=c.item_id AND c.criterion_id='trunk-green' WHERE i.item_id LIKE 'fixer-main-%' ORDER BY i.rank,i.item_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, state, text string
			if err := rows.Scan(&id, &state, &text); err != nil {
				return err
			}
			if finishedState(declared.Parsed, state) {
				continue
			}
			if !greenResolved {
				greenResolved = true
				if l.cfg.Root != "" {
					greenSHA, _ = resolveCommit(ctx, l.cfg.Root, GreenRef)
				}
			}
			if greenSHA != "" && fixerSupersededByGreenCommit(ctx, l.cfg.Root, greenSHA, id) {
				continue
			}
			for _, named := range fixerChecks(text) {
				for _, failed := range checks {
					if fixerCheckOverlaps(named, failed, worktree) {
						overlaps = true
						return nil
					}
				}
			}
		}
		return rows.Err()
	})
	return overlaps, err
}

// recordTrunkRefusal appends the `drain.refusal` that names the red sha and the failing
// checks, and the fixer the item is held behind.
func (l *Loop) recordTrunkRefusal(ctx context.Context, candidate Candidate, redSHA string, redChecks []string, fixerID string) error {
	payload := refusalPayload{
		Step:          RefusalTrunkAlreadyRed,
		ItemID:        candidate.ItemID,
		LaneID:        candidate.LaneID,
		TickID:        candidate.TickID,
		RedSHA:        redSHA,
		FailingChecks: redChecks,
		BaseSHA:       candidate.GatedBinding.BaseSHA,
		HeadSHA:       candidate.GatedBinding.HeadSHA,
		Checks:        candidate.RequiredFailures,
		FixerItem:     fixerID,
	}
	payload.RefusalCauses = computeRefusalCauses(payload)
	return appendJudgment(ctx, l.cfg.Store, RefusalKind, "run", candidate.RunID, payload, l.cfg.Now().UTC())
}

// fileTrunkFixer creates a repair identified by its first red sha, or attaches a
// later observation to an unresolved repair for that sha or failing check. Attachment
// merges checks and paths without clearing owner holds. A terminal repair for the
// exact sha is retained rather than reopened.
//
// The item is written through item.Apply, the item package's one record→row mapping, so a
// fixer cannot be a state the item writer would refuse.
func (l *Loop) fileTrunkFixer(ctx context.Context, redSHA string, failing []string, gate GateOutcome) (string, error) {
	return l.fileTrunkFixerNoted(ctx, redSHA, failing, gate, "")
}

// fileTrunkFixerNoted is fileTrunkFixer with a sentence for the brief: how the red was
// (or could not be) attributed, and the failing check's recorded output. A new fixer
// carries it in its criteria; an attachment keeps the existing brief.
func (l *Loop) fileTrunkFixerNoted(ctx context.Context, redSHA string, failing []string, gate GateOutcome, note string) (string, error) {
	return l.routeTrunkFixer(ctx, redSHA, failing, gate, note, "")
}

func (l *Loop) routeTrunkFixer(ctx context.Context, redSHA string, failing []string, gate GateOutcome, note, waitingCandidate string, candidateLogs ...map[string]string) (string, error) {
	// Serialize creation, attachment, and fixer-to-fixer waits so simultaneous
	// settlements cannot observe or create divergent repair graphs.
	l.fixerWaitMu.Lock()
	defer l.fixerWaitMu.Unlock()
	l.markBrokenBase(redSHA)
	if len(failing) == 0 {
		id := TrunkFixerID(redSHA)
		return l.fileSingleScopedFixer(ctx, id, "", redSHA, nil, nil, gate, note, waitingCandidate)
	}
	inputs := make([]fixer.FailureInput, 0, len(failing))
	for _, id := range failing {
		logText := ""
		if logPath := strings.TrimSpace(gate.CheckLogs[id]); logPath != "" {
			if raw, err := os.ReadFile(logPath); err == nil {
				logText = string(raw)
			}
			if _, ok := fixer.ExtractFailingLine(logText, gate.RepairDetail, ""); !ok {
				l.recordUnextractableRedAlarm(ctx, redSHA, id)
				continue
			}
		}
		inputs = append(inputs, fixer.FailureInput{
			CheckID: id,
			LogText: logText,
			Detail:  gate.RepairDetail,
		})
	}
	scopes := fixer.GroupFailureScopes(inputs)
	if len(scopes) == 0 {
		return "", nil
	}
	firstID := ""
	for _, sc := range scopes {
		scopedID := fixer.ScopedTrunkFixerID(redSHA, sc.Key, len(scopes))
		fallbackID := fixer.ScopedTrunkFixerID(redSHA, sc.Key, 2)
		id, err := l.fileSingleScopedFixer(ctx, scopedID, fallbackID, redSHA, sc.Checks, sc.Checks, gate, note, waitingCandidate, candidateLogs...)
		if err != nil {
			return "", err
		}
		if firstID == "" || (waitingCandidate != "" && id == waitingCandidate) {
			firstID = id
		}
	}
	return firstID, nil
}

func (l *Loop) recordUnextractableRedAlarm(ctx context.Context, sha, checkID string) {
	detail := fmt.Sprintf("red check %s at %s had no extractable failing line in log or detail", checkID, shortSHA(sha))
	if l.cfg.Store == "" {
		l.reportf("loop: %s; no fixer item created\n", detail)
		return
	}
	l.recordAlarmEvent(ctx, alarms.TrunkReplayUnknown, "replay", "replay",
		alarms.TrunkReplayUnknownKind, alarms.TrunkReplayClearedKind,
		detail, map[string]any{"check_id": checkID, "tip": sha})
	l.reportf("loop: %s; recorded %s alarm instead of filing a fixer\n", detail, alarms.TrunkReplayUnknown)
}

func fixerTextOverlapsChecks(text string, checks []string, root string) bool {
	if len(checks) == 0 {
		return false
	}
	existing := fixer.FixerRecordedChecks(text)
	for _, check := range checks {
		if mechanicjob.Covers(text, check) {
			return true
		}
		for _, old := range existing {
			if old == check || fixerCheckOverlaps(old, check, root) {
				return true
			}
		}
	}
	return false
}

type heavyCheckAdmissionTipKey struct{}

func (l *Loop) fileSingleScopedFixer(ctx context.Context, fixerID, fallbackID, redSHA string, failing, scopeChecks []string, gate GateOutcome, note, waitingCandidate string, candidateLogs ...map[string]string) (string, error) {
	if fixerID == "" {
		fixerID = TrunkFixerID(redSHA)
	}
	var candidateLogRefs map[string]string
	if len(candidateLogs) != 0 {
		candidateLogRefs = candidateLogs[0]
	}
	failingCases := trunkFixerEvidenceCases(failing, scopeChecks, gate.CheckLogs, candidateLogRefs)
	paths, err := l.expandFixerPaths(ctx, redSHA, append(append([]string{}, gate.SuspectPaths...), CheckWatches(gate.CheckWatches, failing)...))
	if err != nil {
		return "", err
	}
	gatePaths := l.fixerGateCodePaths()
	fence, dropped := trunkFixerPathsWithGate(paths, nil, gatePaths)
	nextProof := "the next rolling run advances the watermark"
	if l.gatePolicy.LandingStrategy == "after-merge" {
		nextProof = "the next heavy run advances refs/tillr/green"
	}
	criteria := "the full gate is green at " + shortSHA(redSHA) + ", and " + nextProof
	if len(failing) > 0 {
		// The brief names what was red. A fixer told only the sha has to re-run the gate to
		// find out, and a rolling red already recorded its failing checks.
		criteria = "the full gate is green at " + shortSHA(redSHA) + " (red: " + strings.Join(failing, ", ") + "), and " + nextProof
	}
	if note = strings.TrimSpace(note); note != "" {
		criteria += ". " + note
	}
	if gate.RepairDetail != "" && !strings.Contains(criteria, gate.RepairDetail) {
		criteria += ". " + gate.RepairDetail
	}
	// A generated fixer has no body reference: its criteria are the whole brief body.
	if len(dropped) > 0 {
		criteria += ". Paths omitted from the repair hints: " + strings.Join(dropped, ", ")
	}
	buildEnv := func(id string) (record.Envelope, error) {
		payload, err := json.Marshal(map[string]any{
			"item_id":       id,
			"title":         "fix the broken trunk at " + shortSHA(redSHA),
			"state":         StateInQueue,
			"blocked_by":    []string{},
			"rank":          TrunkFixerRank,
			"express":       true,
			"allowed_paths": fence,
			"seat":          TrunkFixerSeat,
			"criteria": []map[string]string{{
				"criterion_id": "trunk-green",
				"text":         criteria,
				"state":        "not-done",
			}},
		})
		if err != nil {
			return record.Envelope{}, Internalf("encoding the fixer item: %v", err)
		}
		return record.Envelope{
			RecordVersion: 1,
			Kind:          item.RecordKind,
			ID:            "item-" + id,
			Producer:      record.Producer{System: "tillr", Utility: Utility, Version: Version},
			CreatedAt:     l.nowTimeUTC(),
			Payload:       payload,
		}, nil
	}
	if l.cfg.Root != "" && l.cfg.Store != "" {
		if err := l.resolveProvedFixers(ctx); err != nil {
			return "", err
		}
	}
	greenSHA := ""
	if l.cfg.Root != "" {
		greenSHA, _ = resolveCommit(ctx, l.cfg.Root, GreenRef)
	}
	var wm heavy.CheckWatermarks
	if l.cfg.Root != "" {
		if dir, err := heavy.Directory(ctx, l.cfg.Root); err == nil {
			if _, statErr := os.Stat(filepath.Join(dir, heavy.CheckWatermarksFile)); statErr == nil {
				if loaded, wmErr := heavy.ReadCheckWatermarks(ctx, l.cfg.Root, dir, l.cfg.Store, nil); wmErr == nil {
					wm = loaded
				}
			}
		}
	}
	supersededOpen := map[string]bool{}
	if l.cfg.Root != "" && l.cfg.Store != "" && (greenSHA != "" || len(wm.Checks) > 0) {
		type openFixerCandidate struct{ id, text string }
		var candidates []openFixerCandidate
		_ = l.readStore(ctx, func(r *store.Reader) error {
			declared, err := definition.ForReader(r)
			if err != nil {
				return err
			}
			rows, err := r.Query(`SELECT i.item_id,i.state,COALESCE(c.text,'') FROM items i LEFT JOIN item_criteria c ON i.item_id=c.item_id AND c.criterion_id='trunk-green' WHERE i.item_id LIKE 'fixer-main-%'`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, state, text string
				if err := rows.Scan(&id, &state, &text); err != nil {
					return err
				}
				if !finishedState(declared.Parsed, state) {
					candidates = append(candidates, openFixerCandidate{id: id, text: text})
				}
			}
			return rows.Err()
		})
		for _, c := range candidates {
			if (greenSHA != "" && fixerSupersededByGreenCommit(ctx, l.cfg.Root, greenSHA, c.id)) || fixerSupersededByWatermarks(ctx, l.cfg.Root, wm, c.id, c.text) {
				supersededOpen[c.id] = true
			}
		}
	}
	incomingChecks := scopeChecks
	if len(incomingChecks) == 0 {
		incomingChecks = failing
	}
	checkLogs := l.snapshotCheckLogs(filepath.Join(".fixers", fixerID), filterCheckLogs(gate.CheckLogs, failing))
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return "", Incompatiblef("%v", err)
	}
	defer s.Close()
	created := false
	attachedExisting := false
	alreadyExistsState := ""
	var closedDuplicates []string
	nowFn := l.cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	file := func(tx *store.Tx) error {
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		// Check identity outlives a red tip, but an active item fault can prevent
		// even an in-queue fixer from running. Read only active holds in this write
		// transaction so a faulted fixer is neither updated nor merged away.
		holdRows, err := tx.Query(`SELECT item_id FROM holds WHERE state='active' AND cause=?`, item.HoldCauseItemFault)
		if err != nil {
			return err
		}
		faultHeld := make(map[string]bool)
		for holdRows.Next() {
			var id string
			if err := holdRows.Scan(&id); err != nil {
				holdRows.Close()
				return err
			}
			faultHeld[id] = true
		}
		holdRows.Close()
		if err := holdRows.Err(); err != nil {
			return err
		}

		rows, err := tx.Query(`SELECT i.item_id,i.state,i.allowed_paths,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE (i.item_id LIKE 'fixer-main-%' OR i.item_id LIKE 'repair-disabled-%') AND c.criterion_id='trunk-green' ORDER BY i.rank,i.item_id`)
		if err != nil {
			return err
		}
		type openFixerMatch struct {
			id, state, fence, text string
		}
		var matches []openFixerMatch
		var selfFallback *openFixerMatch
		var heldExactRepeat openFixerMatch
		for rows.Next() {
			var id, state, paths, text string
			if err := rows.Scan(&id, &state, &paths, &text); err != nil {
				rows.Close()
				return err
			}
			if finishedState(declared.Parsed, state) {
				continue
			}
			if supersededOpen[id] {
				continue
			}
			if faultHeld[id] {
				if heldExactRepeat.id == "" && fixerExactRepeat(id, fixerID, text, redSHA, incomingChecks) {
					heldExactRepeat = openFixerMatch{id: id, state: state}
				}
				continue
			}
			if state == StateBlocked && !fixerExactRepeat(id, fixerID, text, redSHA, incomingChecks) && !l.unresolvedReplayFixerOverlap(ctx, id, redSHA, text, incomingChecks) {
				continue
			}
			if (id == fixerID && len(scopeChecks) == 0) || fixerTextOverlapsChecks(text, scopeChecks, l.cfg.Root) {
				matches = append(matches, openFixerMatch{id: id, state: state, fence: paths, text: text})
			} else if id == fixerID && id == waitingCandidate {
				selfFallback = &openFixerMatch{id: id, state: state, fence: paths, text: text}
			}
		}
		readErr := rows.Err()
		rows.Close()
		if readErr != nil {
			return readErr
		}
		pickMatch := func() (openFixerMatch, bool) {
			if len(matches) == 0 {
				if selfFallback != nil {
					return *selfFallback, true
				}
				return openFixerMatch{}, false
			}
			for _, m := range matches {
				if waitingCandidate != "" && m.id == waitingCandidate {
					return m, true
				}
			}
			for _, m := range matches {
				if m.state == StateInProgress {
					return m, true
				}
			}
			for _, m := range matches {
				if m.state != StateBlocked {
					return m, true
				}
			}
			return matches[0], true
		}
		chosen, _ := pickMatch()
		attached, oldFence, oldText := chosen.id, chosen.fence, chosen.text
		if IsTrunkFixer(waitingCandidate) && attached != "" && attached != waitingCandidate {
			cycle, err := fixerWaitReaches(tx.Reader(), attached, waitingCandidate)
			if err != nil {
				return err
			}
			if cycle {
				if faultHeld[waitingCandidate] {
					attached = ""
				} else {
					attached = waitingCandidate
					matches = nil
					if err := tx.QueryRow(`SELECT i.allowed_paths,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id=? AND c.criterion_id='trunk-green'`, attached).Scan(&oldFence, &oldText); err != nil {
						return err
					}
				}
			}
		}
		if attached != "" {
			fixerID = attached
			var paths []string
			if strings.TrimSpace(oldFence) != "" {
				if err := json.Unmarshal([]byte(oldFence), &paths); err != nil {
					return err
				}
			}
			paths = TrunkFixerFenceWithGate(paths, fence, gatePaths)
			seen := map[string]bool{}
			checks := []string{}
			for _, check := range append(fixerChecks(oldText), failing...) {
				if !seen[check] {
					checks = append(checks, check)
					seen[check] = true
				}
			}
			text := oldText
			for _, dup := range matches {
				if dup.id == fixerID {
					continue
				}
				var dupPaths []string
				if strings.TrimSpace(dup.fence) != "" {
					_ = json.Unmarshal([]byte(dup.fence), &dupPaths)
				}
				paths = TrunkFixerFenceWithGate(paths, dupPaths, gatePaths)
				for _, check := range fixerChecks(dup.text) {
					if !seen[check] {
						checks = append(checks, check)
						seen[check] = true
					}
				}
				for _, line := range strings.Split(dup.text, "\n") {
					if sel, ok := strings.CutPrefix(line, mechanicjob.SelectorLabel); ok {
						sel = strings.TrimSpace(sel)
						if sel != "" && !mechanicjob.Covers(text, sel) {
							text += "\n" + mechanicjob.SelectorLabel + sel
						}
					}
				}
				if dup.state != StateInProgress {
					if _, err := item.Close(ctx, tx, dup.id, "superseded by "+fixerID, Utility, nowFn().UTC()); err != nil {
						return err
					}
					closedDuplicates = append(closedDuplicates, dup.id)
				}
			}
			raw, err := json.Marshal(paths)
			if err != nil {
				return err
			}
			sort.Strings(checks)
			if len(checks) > 0 {
				label := "(red: " + strings.Join(checks, ", ") + ")"
				start := strings.Index(text, "(red: ")
				if start >= 0 && strings.Contains(text[start:], ")") {
					end := strings.Index(text[start:], ")") + start + 1
					text = text[:start] + label + text[end:]
				} else {
					text += " " + label
				}
			}
			if gate.RepairDetail != "" && !strings.Contains(text, gate.RepairDetail) {
				text += ". " + gate.RepairDetail
			}
			if err := item.UpdateAllowedPaths(tx, fixerID, string(raw)); err != nil {
				return err
			}
			if err := item.SetCriterionText(tx, fixerID, "trunk-green", text); err != nil {
				return err
			}
			if len(checkLogs) > 0 || len(failingCases) > 0 {
				if err := appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": redSHA, "check_logs": checkLogs, "failing_cases": failingCases}, nowFn()); err != nil {
					return err
				}
			}
			attachedExisting = true
			return appendEffect(tx, FixerAttachedKind, fixerID, map[string]any{"item_id": fixerID, "fixer_item": fixerID, "red_sha": redSHA, "failing_checks": failing, "kept_candidate": false}, nowFn())
		}
		// Deduplicate an exact repeat without appending evidence to the held item.
		if heldExactRepeat.id != "" {
			fixerID = heldExactRepeat.id
			alreadyExistsState = heldExactRepeat.state
			return nil
		}
		var state string
		scanErr := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, fixerID).Scan(&state)
		switch {
		case scanErr == nil:
			if fallbackID != "" && fallbackID != fixerID {
				fixerID = fallbackID
				scanErr = tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, fixerID).Scan(&state)
			}
			if scanErr == nil {
				// A fixer for this sha and scope already exists.
				alreadyExistsState = state
				return nil
			}
			if !errors.Is(scanErr, sql.ErrNoRows) {
				return readFailure(scanErr)
			}
		case errors.Is(scanErr, sql.ErrNoRows):
		default:
			return readFailure(scanErr)
		}
		env, err := buildEnv(fixerID)
		if err != nil {
			return err
		}
		if _, err := item.ApplyFiledAsRepair(ctx, tx, env, Utility, cutoffadmission.RepairTrunkFixer); err != nil {
			return err
		}
		if len(checkLogs) > 0 || len(failingCases) > 0 {
			if err := appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": redSHA, "check_logs": checkLogs, "failing_cases": failingCases}, nowFn()); err != nil {
				return err
			}
		}
		created = true
		return nil
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := file(tx); err != nil {
			return err
		}
		if tip, _ := ctx.Value(heavyCheckAdmissionTipKey{}).(string); tip != "" {
			for _, check := range scopeChecks {
				if err := admitHeavyCheck(tx, tip, check, fixerID, nowFn()); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", classifyWrite(err)
	}
	for _, dupID := range closedDuplicates {
		l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookClose, dupID, "closed", "")
	}
	if created {
		l.reportf("loop: filed %s for the broken trunk at %s (path hints: %s)\n",
			fixerID, shortSHA(redSHA), strings.Join(fence, ", "))
	} else if attachedExisting {
		l.reportf("loop: no new fixer created for %s at %s: attached to open fixer %s\n",
			strings.Join(failing, ", "), shortSHA(redSHA), fixerID)
	} else if alreadyExistsState != "" {
		l.reportf("loop: no new fixer created for %s at %s: fixer %s already exists (%s)\n",
			strings.Join(failing, ", "), shortSHA(redSHA), fixerID, alreadyExistsState)
	}
	return fixerID, nil
}

func (l *Loop) snapshotCheckLogs(location string, checkLogs map[string]string) map[string]string {
	if len(checkLogs) == 0 {
		return nil
	}
	if l.cfg.LaneRoot == "" {
		return checkLogs
	}
	dstDir := filepath.Join(l.cfg.LaneRoot, location)
	ids := make([]string, 0, len(checkLogs))
	for id := range checkLogs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make(map[string]string, len(ids))
	seenNames := map[string]bool{}
	for idx, id := range ids {
		ref := checkLogs[id]
		name := filepath.Base(ref)
		if name == "" || name == "." || name == "/" || seenNames[name] {
			suffix := ".log"
			if strings.HasSuffix(ref, ".triage.log") {
				suffix = ".triage.log"
			}
			name = fmt.Sprintf("%02d-%s%s", idx, sanitizeLogComponent(id), suffix)
		}
		seenNames[name] = true
		if copied, ok := copyLogWithWhole(l.cfg.Root, ref, dstDir, name); ok {
			out[id] = copied
		} else {
			out[id] = ref
		}
	}
	return out
}

func fixerSupersededByWatermarks(ctx context.Context, root string, wm heavy.CheckWatermarks, itemID, text string) bool {
	if root == "" || len(wm.Checks) == 0 || !IsTrunkFixer(itemID) {
		return false
	}
	sha := TrunkFixerSHA(itemID)
	if sha == "" {
		return false
	}
	red, err := resolveCommit(ctx, root, sha)
	if err != nil || red == "" {
		return false
	}
	checks := fixer.FixerRecordedChecks(text)
	if len(checks) == 0 {
		return false
	}
	for _, chk := range checks {
		cw, ok := wm.Checks[chk]
		if !ok || cw.Status != "green" || cw.GreenCommit == "" {
			return false
		}
		if cw.GreenCommit != red {
			ok, err := containsCommit(ctx, root, red, cw.GreenCommit)
			if err != nil || !ok {
				return false
			}
		}
	}
	return true
}

// unresolvedReplayFixerOverlap lets synthetic replay identities share one blocked repair.
// Real commit tips remain distinguishable: a later commit must not inherit an owner hold.
func (l *Loop) unresolvedReplayFixerOverlap(ctx context.Context, id, redSHA, text string, incoming []string) bool {
	if len(redSHA) != 40 || !fixerTextOverlapsChecks(text, incoming, l.cfg.Root) {
		return false
	}
	for _, ch := range redSHA {
		if !('0' <= ch && ch <= '9') && !('a' <= ch && ch <= 'f') && !('A' <= ch && ch <= 'F') {
			return false
		}
	}
	oldSHA := TrunkFixerSHA(id)
	if oldSHA == "" || l.cfg.Root == "" {
		return true
	}
	old, oldErr := resolveCommit(ctx, l.cfg.Root, oldSHA)
	new, newErr := resolveCommit(ctx, l.cfg.Root, redSHA)
	return oldErr != nil || newErr != nil || old == "" || new == ""
}

func fixerExactRepeat(id, fixerID, text, redSHA string, incoming []string) bool {
	if IsTrunkFixer(id) {
		fixerSHA := TrunkFixerSHA(id)
		redPrefix := TrunkFixerSHA(TrunkFixerID(redSHA))
		if fixerSHA == "" || !strings.EqualFold(fixerSHA, redPrefix) {
			return false
		}
	} else if id != fixerID {
		return false
	}
	existing := fixer.FixerRecordedChecks(text)
	if len(incoming) == 0 {
		return len(existing) == 0
	}
	seenIncoming := make(map[string]bool, len(incoming))
	for _, chk := range incoming {
		chk = strings.TrimSpace(chk)
		if chk == "" {
			continue
		}
		seenIncoming[chk] = true
		if !containsString(existing, chk) && !mechanicjob.Covers(text, chk) {
			return false
		}
	}
	for _, old := range existing {
		if !seenIncoming[old] {
			return false
		}
	}
	return true
}

func fixerSupersededByGreenCommit(ctx context.Context, root, greenSHA, itemID string) bool {
	if root == "" || greenSHA == "" || !IsTrunkFixer(itemID) {
		return false
	}
	sha := TrunkFixerSHA(itemID)
	if sha == "" {
		return false
	}
	red, err := resolveCommit(ctx, root, sha)
	if err != nil || red == "" || red == greenSHA {
		return false
	}
	ok, err := containsCommit(ctx, root, red, greenSHA)
	return err == nil && ok
}

// maybeRolling runs the rolling tier when its cadence says so, and files the same fixer
// when it is red. force runs it before the queue drains, which is the one cadence the
// landing count and the clock cannot express: the trunk must be proved green before the
// service goes idle, or a red range waits until someone arrives.
//
// A green run advances the watermark to the tip it judged and resets the landing count. A
// red run advances neither: the watermark is the newest trunk commit the rolling tier has
// proved, and a red range proves nothing. An unknown run — the program was not there or
// could not judge — likewise advances nothing.
func (l *Loop) maybeRolling(ctx context.Context, mainSHA string, force bool, result *LoopResult) error {
	if l.nonLanding {
		return nil
	}
	if l.gatePolicy.LandingStrategy == "after-merge" {
		status, err := ReadHeavyStatusForBranch(ctx, l.cfg.Root, l.cfg.Store, l.trunkRef())
		if err != nil {
			return err
		}
		line := heavyStatusLine(status)
		if key := heavyStatusProofKey(status); key != l.heavyState.LastStatus {
			l.reportf("loop: %s\n", line)
			l.heavyState.LastStatus = key
		}
		return l.startHeavy(ctx, mainSHA)
	}
	if pending, err := l.buildRestartPending(ctx); pending || err != nil {
		if err != nil {
			return err
		}
		return errRestartPending
	}
	step, ok := l.cfg.Steps.(RollingStep)
	if !ok || !step.RollingConfigured() || mainSHA == "" {
		return nil
	}
	state, err := l.loadRollingState(ctx)
	if err != nil {
		return err
	}
	now := l.cfg.Now().UTC()
	due := force ||
		state.LandingsSince >= RollingEveryLandings ||
		state.LastRunAt.IsZero() ||
		now.Sub(state.LastRunAt) >= RollingEvery
	if !due || state.WatermarkSHA == mainSHA {
		return nil
	}
	// Do not repeat an unchanged red or unknown judgment on a forced idle check.
	// Another immediate attempt would change nothing; the waiting daemon can poll many times
	// before a new tip arrives. Ordinary clock and landing cadence still retry.
	if force && state.LastTipSHA == mainSHA && (state.LastOutcome == "red" || state.LastOutcome == "red-unfiled" || state.LastOutcome == "unknown") {
		return nil
	}
	base := state.WatermarkSHA
	out, err := restartWork(ctx, l, func(child context.Context) (RollingOutcome, error) {
		defer l.trackPressureActivity(&l.activity.otherGates)()
		return step.Rolling(child, base, mainSHA)
	})
	if err != nil {
		return err
	}
	state.LastRunAt = now
	state.LastTipSHA = mainSHA
	state.LastOutcome = "red"
	fixerChecks := out.FailingChecks
	if out.Stalled {
		repeated, err := l.repeatedRollingStalls(ctx, base, mainSHA, out.FailingChecks)
		if err != nil {
			return err
		}
		l.reportf("loop: rolling run stalled over %s..%s (%s); watermark stays at %s; %s\n",
			shortSHA(base), shortSHA(mainSHA), strings.Join(out.FailingChecks, ", "), shortSHA(base), strings.TrimSpace(out.Detail))
		if len(repeated) == 0 {
			state.LastOutcome = "stalled"
			if err := l.recordRollingRun(ctx, base, mainSHA, out); err != nil {
				return err
			}
			return l.saveRollingState(ctx, state)
		}
		// Keep every observed check in the rolling record, including newly stalled
		// checks that can qualify on the next run. Only the fixer uses the intersection.
		fixerChecks = repeated
		// A repeated stall files the same deduplicated fixer as a red check, but
		// the rolling evidence remains stalled, never a content-failure verdict.
		out.Known = true
	}
	if !out.Known || (!out.Green && len(out.FailingChecks) == 0) {
		out.Known = false
		state.LastOutcome = "unknown"
		if err := l.recordRollingRun(ctx, base, mainSHA, out); err != nil {
			return err
		}
		// The streak is read back from the log just written, so it counts across loop
		// restarts. A tier that has never judged is the one an operator needs to see: it
		// advances nothing and files nothing, so a red trunk would go unnoticed behind it.
		streak, err := l.rollingUnknownStreak(ctx)
		if err != nil {
			return err
		}
		where := "the watermark stays at " + shortSHA(state.WatermarkSHA)
		span := shortSHA(base) + ".." + shortSHA(mainSHA)
		if base == "" {
			where = "there is no watermark yet, because no rolling run has judged the trunk"
			span = "the whole tree up to " + shortSHA(mainSHA)
		}
		l.reportf("loop: the rolling run over %s could not judge (exit %d); %s; %s; continuing dispatch. %s\n",
			span, out.ExitCode, where, out.Coverage.Line(), strings.TrimSpace(out.Detail))
		alarmDetail := fmt.Sprintf("rolling run over %s could not judge (exit %d): %s", span, out.ExitCode, strings.TrimSpace(out.Detail))
		l.recordAlarmEvent(ctx, alarms.RollingUnknown, "rolling", "rolling",
			alarms.RollingUnknownKind, alarms.RollingUnknownClearedKind,
			alarmDetail, map[string]any{"base": base, "tip": mainSHA, "exit_code": out.ExitCode})
		if streak > 1 || (streak == 1 && base == "") {
			noun := "runs have"
			if streak == 1 {
				noun = "run has"
			}
			l.reportf("loop: %d consecutive rolling %s not judged the trunk, so the rolling tier is giving no protection until one does\n", streak, noun)
		}
		return l.saveRollingState(ctx, state)
	}
	l.clearAlarmEvent(ctx, "rolling", "rolling", alarms.RollingUnknownKind, alarms.RollingUnknownClearedKind)
	if out.Green {
		l.clearAlarmEvent(ctx, "rolling", "rolling", alarms.RollingRedUnfiledKind, alarms.RollingRedFiledKind)
		state.WatermarkSHA = mainSHA
		state.LandingsSince = 0
		state.LastOutcome = "green"
		if err := l.recordRollingRun(ctx, base, mainSHA, out); err != nil {
			return err
		}
		if err := l.saveRollingState(ctx, state); err != nil {
			return err
		}
		l.mu.Lock()
		result.RollingGreen++
		l.mu.Unlock()
		l.reportf("loop: rolling run green over %s..%s; watermark advances to %s; %s\n",
			shortSHA(base), shortSHA(mainSHA), shortSHA(mainSHA), out.Coverage.Line())
		return nil
	}
	// Red: file the fixer for the tip and leave the watermark where it was.
	//
	// The failing checks' watched paths are the fence when the run named them; the range is
	// the fallback for a run that named no path. A first run has no range at all, so the
	// whole tree is the fence — and that is a broad fence deliberately, because a narrower
	// guess would leave the actual breakage outside the one item allowed to repair it.
	rangeSuspects, err := l.rangePaths(ctx, base, mainSHA)
	if err != nil {
		return err
	}
	suspect := append(out.SuspectPaths, rangeSuspects...)
	fixerGate := GateOutcome{SuspectPaths: suspect, FailingChecks: fixerChecks, CheckWatches: out.CheckWatches, CheckLogs: filterCheckLogs(out.CheckLogs, fixerChecks)}
	var fixerID string
	var fixerErr error
	if out.Stalled {
		// A repeated stall is one unpinnable range-level cause. Keep its identity
		// on the tip so later observations can extend the same repair without
		// splitting A, A+B, and B into duplicate scoped items.
		fixerID = TrunkFixerID(mainSHA)
		previous, readErr := l.fixerNamedChecks(ctx, fixerID)
		if readErr != nil {
			return readErr
		}
		seen := make(map[string]bool, len(previous)+len(fixerChecks))
		merged := make([]string, 0, len(previous)+len(fixerChecks))
		for _, check := range append(previous, fixerChecks...) {
			if check != "" && !seen[check] {
				seen[check] = true
				merged = append(merged, check)
			}
		}
		fixerChecks = merged
		fixerGate.FailingChecks = merged
		fixerID, fixerErr = l.fileSingleScopedFixer(ctx, fixerID, "", mainSHA, merged, merged, fixerGate, "", "")
	} else {
		fixerID, fixerErr = l.fileTrunkFixer(ctx, mainSHA, fixerChecks, fixerGate)
	}
	if fixerErr != nil {
		l.reportf("loop: could not file %s: %v; continuing dispatch\n", TrunkFixerID(mainSHA), fixerErr)
		// There is no fixer holding the queue. Remember the red judgment and the
		// refused filing separately so the report never claims an item holds it.
		state.LastOutcome = "red-unfiled"
		l.recordAlarmEvent(ctx, alarms.RollingRedUnfiled, "rolling", "rolling",
			alarms.RollingRedUnfiledKind, alarms.RollingRedFiledKind,
			fmt.Sprintf("could not file %s: %v", TrunkFixerID(mainSHA), fixerErr),
			map[string]any{"tip": mainSHA, "fixer_id": TrunkFixerID(mainSHA)})
	} else {
		l.clearAlarmEvent(ctx, "rolling", "rolling", alarms.RollingRedUnfiledKind, alarms.RollingRedFiledKind)
	}
	if err := l.recordRollingRun(ctx, base, mainSHA, out); err != nil {
		return err
	}
	if err := l.saveRollingState(ctx, state); err != nil {
		return err
	}
	l.mu.Lock()
	result.RollingRed++
	l.mu.Unlock()
	if fixerErr == nil {
		l.reportf("loop: rolling run RED over %s..%s (%s); watermark stays at %s and the queue is held behind %s; %s\n",
			shortSHA(base), shortSHA(mainSHA), strings.Join(fixerChecks, ", "),
			shortSHA(state.WatermarkSHA), fixerID, out.Coverage.Line())
	}
	return nil
}

// repeatedRollingStalls reads the last observation, so consecutive stalls survive
// a restart and only the same check on the same range files a fixer.
func (l *Loop) repeatedRollingStalls(ctx context.Context, base, tip string, checks []string) ([]string, error) {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var oldBase, oldTip, outcome, raw string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT base_sha, tip_sha, outcome, failing_checks FROM rolling_runs ORDER BY at DESC, rowid DESC LIMIT 1`).Scan(&oldBase, &oldTip, &outcome, &raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, readFailure(err)
	}
	if oldBase != base || oldTip != tip || outcome != rollingOutcomeStalled {
		return nil, nil
	}
	var previous []string
	if err := json.Unmarshal([]byte(raw), &previous); err != nil {
		return nil, err
	}
	var repeated []string
	for _, check := range checks {
		for _, old := range previous {
			if check == old {
				repeated = append(repeated, check)
				break
			}
		}
	}
	return repeated, nil
}

// rangePaths is the changed-path list between two revisions, used as the rolling run's
// suspect paths when the rolling program did not name them.
//
// An empty base is the first rolling run: nothing has been proved yet, so every tracked
// path is a suspect, and the fixer's fence is the whole tree minus the gate's own code.
// That is a broad fence and deliberately so — a narrower guess on the first run would
// leave the actual breakage outside the one item allowed to repair it.
func (l *Loop) rangePaths(ctx context.Context, base, tip string) ([]string, error) {
	args := []string{"log", "--format=", "--name-only", "--no-renames", "--diff-merges=first-parent", base + ".." + tip}
	if base == "" {
		if l.cfg.Report != nil {
			l.reportf("loop: rangePaths at %s has no proved base; widening to all tracked files\n", shortSHA(tip))
		}
		args = []string{"ls-tree", "-r", "--name-only", tip}
	}
	out, err := l.git(ctx, l.cfg.Root, args...)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0)
	for _, line := range strings.Split(out, "\n") {
		if path := strings.TrimSpace(line); path != "" {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

// preRebaseFixer rebases a fixer branch onto the current trunk before it is gated only
// when trunk modified a path overlapping the fixer's diff or failing check's reads, or
// when a squash merge onto the trunk tip would conflict. When trunk moved on disjoint
// paths, the fixer stays on its base and Trunk.Squash three-way merges it on landing.
//
// A fixer that cannot be rebased cleanly answers a *fixerRebaseConflict, with the rebase
// aborted and the lane back on the fixer's own head: the trunk moved under it, and the
// verify step treats that as a landing conflict (fixerRebaseConflicted), never as the
// loop's fault.
func (l *Loop) preRebaseFixer(ctx context.Context, candidate Candidate) (Candidate, error) {
	if !IsTrunkFixer(candidate.ItemID) || l.cfg.Root == "" || candidate.Worktree == "" {
		return candidate, nil
	}
	mainSHA, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return candidate, err
	}
	if mainSHA == "" || mainSHA == candidate.BaseSHA {
		return candidate, nil
	}
	mergeBase := candidate.BaseSHA
	if candidate.BaseSHA != "" && candidate.HeadSHA != "" {
		if mb, err := effectivebase.EffectiveBase(ctx, candidate.Worktree, candidate.BaseSHA, candidate.HeadSHA, mainSHA); err != nil {
			return candidate, err
		} else if mb != "" {
			mergeBase = mb
		}
	}
	if mergeBase == mainSHA {
		return candidate, nil
	}
	rebaseNeeded, err := l.shouldPreRebaseFixer(ctx, candidate, mergeBase, mainSHA)
	if err != nil || !rebaseNeeded {
		return candidate, err
	}
	var rebaseArgs []string
	if mergeBase != "" {
		rebaseArgs = []string{"rebase", "--onto", mainSHA, mergeBase}
	} else {
		rebaseArgs = []string{"rebase", mainSHA}
	}
	if _, err := l.git(ctx, candidate.Worktree, rebaseArgs...); err != nil {
		return candidate, l.abortFixerRebase(ctx, candidate, mainSHA, err)
	}
	head, err := l.revParse(ctx, candidate.Worktree, "HEAD")
	if err != nil {
		return candidate, err
	}
	candidate.BaseSHA = mainSHA
	candidate.HeadSHA = head
	// The loop moved this branch, not the worker. Persist that binding before
	// the gate can hold it, so restart/clearance compares against the prepared
	// head rather than falsely convicting the loop's own rebase.
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return candidate, err
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, candidatePreparedKind, candidate.RunID, candidate, l.cfg.Now().UTC())
	})
	s.Close()
	if err != nil {
		return candidate, err
	}
	l.reportf("loop: pre-rebased %s onto %s so the gated tree is the landed tree\n",
		candidate.ItemID, shortSHA(mainSHA))
	return candidate, nil
}

func (l *Loop) shouldPreRebaseFixer(ctx context.Context, candidate Candidate, mergeBase, mainSHA string) (bool, error) {
	if mergeBase != "" {
		behind, err := trunkAncestor(ctx, l.cfg.Root, mergeBase, mainSHA)
		if err != nil {
			return false, err
		}
		if behind {
			diffPaths := pathclaims.CandidatePaths(l.cfg.Root, mergeBase, candidate.HeadSHA, nil)
			if pathclaims.TrunkOverlaps(l.cfg.Root, mergeBase, mainSHA, diffPaths) {
				return true, nil
			}
			if overlaps, err := l.fixerReadsOverlap(ctx, candidate, mergeBase, mainSHA); err != nil {
				return false, err
			} else if overlaps {
				return true, nil
			}
		}
	}
	conflicts, err := l.checkTrunkSquashConflict(ctx, mainSHA, candidate)
	if err != nil {
		return false, err
	}
	return len(conflicts) > 0, nil
}

func (l *Loop) fixerReadsOverlap(ctx context.Context, candidate Candidate, mergeBase, mainSHA string) (bool, error) {
	if l.cfg.Store == "" || candidate.Worktree == "" {
		return false, nil
	}
	trunkPaths := pathclaims.DiffPaths(l.cfg.Root, mergeBase, mainSHA)
	if len(trunkPaths) == 0 {
		return false, nil
	}
	checks, err := l.fixerNamedChecks(ctx, candidate.ItemID)
	if err != nil || len(checks) == 0 {
		return false, err
	}
	readsMap := (&ProcessSteps{Root: l.cfg.Root}).gateCheckReads(candidate, nil)
	if len(readsMap) == 0 {
		return false, nil
	}
	for _, checkID := range checks {
		reads := readsMap[checkID]
		if len(reads) == 0 {
			continue
		}
		for _, p := range trunkPaths {
			if readsCoverPath(reads, p) {
				return true, nil
			}
		}
	}
	return false, nil
}

// retitleIntermittentFixer rewrites a live intermittent fixer's commit message so the
// landed squash commit is titled as a fix for an intermittent check while keeping the
// worker's original commit message in the body.
func (l *Loop) retitleIntermittentFixer(ctx context.Context, candidate Candidate) (Candidate, error) {
	if !IsTrunkFixer(candidate.ItemID) || l.cfg.Store == "" || candidate.Worktree == "" ||
		candidate.BaseSHA == "" || candidate.HeadSHA == "" || candidate.BaseSHA == candidate.HeadSHA {
		return candidate, nil
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return candidate, err
	}
	var intermittent bool
	var checks []string
	err = r.ReadTx(ctx, func(rd *store.Reader) error {
		var e error
		intermittent, checks, e = readIntermittentFixer(rd, candidate.ItemID)
		return e
	})
	r.Close()
	if err != nil || !intermittent {
		return candidate, err
	}
	source := candidate.WorkerHeadSHA
	if source == "" {
		source = candidate.HeadSHA
	}
	revs, err := l.git(ctx, candidate.Worktree, "rev-list", "--reverse", candidate.BaseSHA+".."+source)
	if err != nil {
		return candidate, err
	}
	fields := strings.Fields(revs)
	first := source
	if len(fields) > 0 {
		first = fields[0]
	} else {
		fields = []string{source}
	}
	var msgParts []string
	for _, rev := range fields {
		part, err := l.git(ctx, candidate.Worktree, "log", "-1", "--format=%B", rev)
		if err != nil {
			return candidate, err
		}
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			msgParts = append(msgParts, trimmed)
		}
	}
	origMsg := strings.Join(msgParts, "\n\n")
	firstLine, _, _ := strings.Cut(origMsg, "\n")
	if strings.HasPrefix(firstLine, "fix: intermittent check") {
		return candidate, nil
	}
	title := "fix: intermittent check"
	if len(checks) > 0 {
		joined := strings.Join(checks, ", ")
		if len(title)+1+len(joined) <= 72 {
			title += " " + joined
		}
	}
	msg := title + "\n"
	if origMsg != "" {
		msg = title + "\n\n" + origMsg + "\n"
	}
	meta, err := l.git(ctx, candidate.Worktree, "log", "-1", "--format=%an%n%ae%n%aI", first)
	if err != nil {
		return candidate, err
	}
	lines := strings.Split(strings.TrimSpace(meta), "\n")
	an, ae, ai := "", "", l.cfg.Now().UTC().Format(time.RFC3339)
	if len(lines) >= 3 {
		an = strings.TrimSpace(lines[0])
		ae = strings.TrimSpace(lines[1])
		if strings.TrimSpace(lines[2]) != "" {
			ai = strings.TrimSpace(lines[2])
		}
	}
	cfgName, _ := l.git(ctx, candidate.Worktree, "config", "user.name")
	cfgEmail, _ := l.git(ctx, candidate.Worktree, "config", "user.email")
	cfgName = strings.TrimSpace(cfgName)
	cfgEmail = strings.TrimSpace(cfgEmail)
	if an == "" {
		an = cfgName
	}
	if ae == "" {
		ae = cfgEmail
	}
	if an == "" || ae == "" {
		return candidate, Externalf("retitling intermittent fixer %s: git user.name/user.email not configured", candidate.ItemID)
	}
	cn, ce := cfgName, cfgEmail
	if cn == "" {
		cn = an
	}
	if ce == "" {
		ce = ae
	}
	tree, err := l.git(ctx, candidate.Worktree, "rev-parse", candidate.HeadSHA+"^{tree}")
	if err != nil {
		return candidate, err
	}
	cmd := exec.CommandContext(ctx, "git", "-C", candidate.Worktree, "commit-tree", strings.TrimSpace(tree), "-p", candidate.BaseSHA, "-m", msg)
	subprocenv.Git(nil, "").WithMergeRaw(
		"GIT_AUTHOR_NAME="+an,
		"GIT_AUTHOR_EMAIL="+ae,
		"GIT_AUTHOR_DATE="+ai,
		"GIT_COMMITTER_NAME="+cn,
		"GIT_COMMITTER_EMAIL="+ce,
		"GIT_COMMITTER_DATE="+l.cfg.Now().UTC().Format(time.RFC3339),
	).Apply(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return candidate, Externalf("retitling intermittent fixer %s: %v (%s)", candidate.ItemID, err, strings.TrimSpace(string(out)))
	}
	newHead := strings.TrimSpace(string(out))
	if _, err := l.git(ctx, candidate.Worktree, "reset", "-q", "--hard", newHead); err != nil {
		return candidate, err
	}
	candidate.HeadSHA = newHead
	if candidate.WorkerHeadSHA != "" {
		candidate.WorkerHeadSHA = newHead
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return candidate, err
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, candidatePreparedKind, candidate.RunID, candidate, l.cfg.Now().UTC())
	})
	s.Close()
	if err != nil {
		return candidate, err
	}
	l.reportf("loop: retitled intermittent fixer %s (%s) as %q\n", candidate.ItemID, shortSHA(newHead), title)
	return candidate, nil
}

type activeRedHeavyState struct {
	redSHA     string
	checkIDs   []string
	checkReads map[string][]string
	openFixers map[string][]string
	// mechanics maps each graphstore-recorded red check to its linked mechanic item.
	mechanics map[string]string
}

// activeRedHeavyChecks lists the red trunk checks a candidate of itemID may wait on, from
// heavy.json, the open trunk fixers, and graphstore's trunk-red facts. Checks the owner
// released for itemID, disabled checks, and checks cleared by a later proof are dropped
// from the list whichever source named them.
func (l *Loop) activeRedHeavyChecks(ctx context.Context, itemID string, gate GateOutcome) (activeRedHeavyState, error) {
	state := activeRedHeavyState{
		checkReads: map[string][]string{},
		openFixers: map[string][]string{},
		mechanics:  map[string]string{},
	}
	if l.cfg.Root == "" {
		return state, nil
	}
	seenCheck := map[string]bool{}
	addCheck := func(id string, reads []string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if !seenCheck[id] {
			seenCheck[id] = true
			state.checkIDs = append(state.checkIDs, id)
		}
		if len(reads) > 0 && len(state.checkReads[id]) == 0 {
			state.checkReads[id] = append([]string(nil), reads...)
		}
	}

	mainSHA, _ := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	greenSHA, _ := resolveCommit(ctx, l.cfg.Root, GreenRef)
	repairedSHA := ""
	if mainSHA != "" {
		repairedSHA, _ = recordedTrunkRepair(ctx, l.cfg.Root, mainSHA)
	}

	if dir, err := heavy.Directory(ctx, l.cfg.Root); err == nil && dir != "" {
		if raw, err := os.ReadFile(filepath.Join(dir, "heavy.json")); err == nil {
			var run HeavyRun
			if err := json.Unmarshal(raw, &run); err == nil {
				stale := false
				if run.TipSHA != "" && greenSHA != "" {
					if greenSHA == run.TipSHA {
						stale = true
					} else if ok, err := containsCommit(ctx, l.cfg.Root, run.TipSHA, greenSHA); err == nil && ok {
						stale = true
					}
				}
				if !stale && run.TipSHA != "" && repairedSHA != "" && repairedSHA != run.TipSHA {
					if ok, err := containsCommit(ctx, l.cfg.Root, run.TipSHA, repairedSHA); err == nil && ok {
						stale = true
					}
				}
				if !stale {
					for _, check := range run.Checks {
						classified := classifyCheckFromContext(ctx, checkresult.Observation{
							Check:    check.CheckID,
							Commit:   run.TipSHA,
							Worktree: l.cfg.Root,
							Source:   checkresult.HeavyCheckWord,
							Word:     check.Result,
						})
						if classified.Outcome == checkresult.Fail {
							if state.redSHA == "" && run.TipSHA != "" {
								state.redSHA = run.TipSHA
							}
							addCheck(check.CheckID, check.Reads)
						}
					}
				}
			}
		}
	}

	if l.cfg.Store != "" {
		err := l.readStore(ctx, func(r *store.Reader) error {
			declared, err := definition.ForReader(r)
			if err != nil {
				return err
			}
			rows, err := r.Query(`SELECT i.item_id, i.state, COALESCE(c.text, '') FROM items i LEFT JOIN item_criteria c ON i.item_id=c.item_id AND c.criterion_id='trunk-green' WHERE i.item_id LIKE 'fixer-main-%' ORDER BY i.item_id`)
			if err != nil {
				if strings.Contains(err.Error(), "no such table") {
					return nil
				}
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, itemState, text string
				if err := rows.Scan(&id, &itemState, &text); err != nil {
					return err
				}
				if finishedState(declared.Parsed, itemState) || closedState(declared.Parsed, itemState) {
					continue
				}
				ids := fixer.FixerChecks(text)
				if len(ids) == 0 {
					continue
				}
				state.openFixers[id] = ids
				if state.redSHA == "" {
					if sha := TrunkFixerSHA(id); sha != "" {
						if resolved, rerr := resolveCommit(ctx, l.cfg.Root, sha); rerr == nil && resolved != "" {
							state.redSHA = resolved
						} else {
							state.redSHA = sha
						}
					}
				}
				for _, chk := range ids {
					addCheck(chk, nil)
				}
			}
			return rows.Err()
		})
		if err != nil {
			return state, err
		}
	}

	if waits, ok := l.graphTrunkWaits(ctx, itemID); ok {
		for _, r := range waits.Reds {
			addCheck(r.CheckID, r.Reads)
			state.mechanics[r.CheckID] = r.RemedyItemID
		}
		excluded := waits.Excluded()
		state.checkIDs = graphpolicy.DropChecks(state.checkIDs, excluded)
		for id := range excluded {
			delete(state.checkReads, id)
		}
	}
	if len(state.checkIDs) == 0 {
		return state, nil
	}
	if state.redSHA == "" {
		state.redSHA = mainSHA
	}
	decls, _ := heavy.ReadActiveHeavyDeclarations(l.cfg.Root)
	for _, id := range state.checkIDs {
		if len(state.checkReads[id]) > 0 {
			continue
		}
		if decl, ok := decls[id]; ok && len(decl.Reads) > 0 {
			state.checkReads[id] = append([]string(nil), decl.Reads...)
			continue
		}
		if reads := gate.CheckReads[id]; len(reads) > 0 {
			state.checkReads[id] = append([]string(nil), reads...)
			continue
		}
		if watches := gate.CheckWatches[id]; len(watches) > 0 {
			state.checkReads[id] = append([]string(nil), watches...)
			continue
		}
		state.checkReads[id] = goTestSelectorReads(id)
	}
	return state, nil
}

// goTestSelectorReads matches trunkland.IntersectingRedPaths for undeclared selectors.
func goTestSelectorReads(id string) []string {
	if selector, ok := strings.CutPrefix(id, "go-test:"); ok {
		module, _, hasScope := strings.Cut(selector, ":")
		if hasScope && filepath.IsLocal(module) && filepath.Clean(module) != "." {
			return []string{module}
		}
	}
	return nil
}

func (l *Loop) settleGatePassedRedHeavy(ctx context.Context, candidate *Candidate, gate *GateOutcome, result *LoopResult) (bool, bool, error) {
	if l.nonLanding || l.cfg.Root == "" || candidate.BaseRef != "" ||
		IsTrunkFixer(candidate.ItemID) || IsHeavyRepairItem(candidate.ItemID) || l.isTrunkRepairCandidate(ctx, candidate.ItemID) ||
		IsRevertItem(candidate.ItemID) || IsDisableItem(candidate.ItemID) ||
		candidate.ReenablesTests() || IsRemoteSyncItem(candidate.ItemID) {
		return false, false, nil
	}
	redState, err := l.activeRedHeavyChecks(ctx, candidate.ItemID, *gate)
	if err != nil || len(redState.checkIDs) == 0 {
		return false, false, err
	}
	changedPaths := gate.CandidateChangedPaths
	if len(changedPaths) == 0 {
		changedPaths = gate.SuspectPaths
	}
	if len(changedPaths) == 0 && candidate.BaseSHA != "" && candidate.Worktree != "" {
		if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
			changedPaths, err = ps.changedPaths(*candidate)
			if err != nil {
				return false, false, err
			}
		} else {
			changedPaths = candidateChangedPaths(ctx, *candidate)
		}
	}
	var touched []string
	var untouched []string
	for _, id := range redState.checkIDs {
		reads := redState.checkReads[id]
		overlap, _ := heavy.ScopesOverlap(changedPaths, reads)
		if overlap {
			touched = append(touched, id)
		} else {
			untouched = append(untouched, id)
		}
	}
	if len(touched) == 0 {
		if err := l.promoteVerdictPassInheritedWith(ctx, *candidate, redState.redSHA, redState.checkIDs, true); err != nil {
			return false, false, err
		}
		gate.Outcome = GatePassedInherited
		l.reportf("loop: %s acquitted as pass-inherited: active red checks (%s) on %s do not read %s\n",
			candidate.ItemID, strings.Join(redState.checkIDs, ", "), shortSHA(redState.redSHA), strings.Join(changedPaths, ", "))
		return false, false, nil
	}
	reqStep, hasReq := l.cfg.Steps.(RequiredCheckStep)
	replayStep, hasReplay := l.cfg.Steps.(ReplayStep)
	if !hasReq && !hasReplay {
		l.reportf("loop: %s touches active red check(s) %s, but configured steps cannot run them before landing\n",
			candidate.ItemID, strings.Join(touched, ", "))
		return false, false, nil
	}
	var passedTouched []string
	var failedTouched []string
	if gate.CheckLogs == nil {
		gate.CheckLogs = map[string]string{}
	}
	if gate.CheckReads == nil {
		gate.CheckReads = map[string][]string{}
	}
	for _, id := range touched {
		gate.CheckReads[id] = redState.checkReads[id]
		if hasReq {
			finish := l.trackPressureActivity(&l.activity.otherGates)
			chk, jerr := reqStep.JudgeRequired(withRequiredChange(ctx, candidate.BaseSHA, candidate.HeadSHA), candidate.Worktree, id, "")
			finish()
			if jerr != nil {
				if ctx.Err() != nil {
					return false, false, jerr
				}
				l.reportf("loop: %s active red check %s gave no verdict: %v\n", candidate.ItemID, id, jerr)
				continue
			}
			classified := classifyCheckFromContext(ctx, checkresult.Observation{
				Check:    id,
				Commit:   candidate.HeadSHA,
				Worktree: candidate.Worktree,
				Source:   checkresult.HeavyCheckWord,
				Word:     chk.Result,
			})
			switch classified.Outcome {
			case checkresult.Pass:
				passedTouched = append(passedTouched, id)
			case checkresult.Fail:
				failedTouched = append(failedTouched, id)
				if chk.LogRef != "" {
					gate.CheckLogs[id] = chk.LogRef
				} else if chk.LogPath != "" {
					gate.CheckLogs[id] = chk.LogPath
				}
				if chk.Detail != "" {
					gate.RepairDetail = joinDetail(gate.RepairDetail, id+": "+heavyBrief(chk.Detail))
				}
			default:
				l.reportf("loop: %s active red check %s answered %s, not a verdict\n", candidate.ItemID, id, chk.Result)
			}
			continue
		}
		finish := l.trackPressureActivity(&l.activity.otherGates)
		out, rerr := replayStep.Replay(ctx, *candidate, candidate.HeadSHA, []string{id})
		finish()
		if rerr != nil {
			if ctx.Err() != nil {
				return false, false, rerr
			}
			l.reportf("loop: %s active red check %s replay gave no verdict: %v\n", candidate.ItemID, id, rerr)
			continue
		}
		if !out.Known {
			continue
		}
		if len(out.Red) == 0 {
			passedTouched = append(passedTouched, id)
		} else {
			failedTouched = append(failedTouched, id)
			for k, v := range out.CheckLogs {
				gate.CheckLogs[k] = v
			}
			if out.Detail != "" {
				gate.RepairDetail = joinDetail(gate.RepairDetail, id+": "+heavyBrief(out.Detail))
			}
		}
	}
	// A failing check whose reads are missing or whole-tree gives no candidate-specific
	// evidence, so its failure is inherited and never holds the candidate.
	narrowFailed, wideFailed := graphpolicy.SplitNarrowChecks(failedTouched, redState.checkReads)
	untouched = append(untouched, wideFailed...)
	if intersecting := intersectingRedPaths(narrowFailed, redState.checkReads, changedPaths); len(intersecting) > 0 {
		gate.CandidateChangedPaths = changedPaths
		if len(candidate.CandidateChangedPaths) == 0 {
			candidate.CandidateChangedPaths = append([]string(nil), changedPaths...)
		}
		if len(gate.CheckLogs) > 0 && len(candidate.ReplayCheckLogs) == 0 {
			candidate.ReplayCheckLogs = gate.CheckLogs
		}
		gate.RedMechanics = redState.mechanics
		held, inherited, err := l.acquitRedWithPathsOutcome(ctx, candidate, *gate, redState.redSHA, narrowFailed, intersecting, result, true)
		if err != nil {
			return false, false, err
		}
		if held {
			if candidate.TrunkFixer != nil && l.cfg.Store != "" && candidate.RunID != "" {
				if err := l.recordKeptCandidateFixerAttached(ctx, *candidate, *candidate.TrunkFixer); err != nil {
					return false, false, err
				}
			}
			return true, false, nil
		}
		if inherited {
			gate.Outcome = GatePassedInherited
		} else {
			// Auto-revert repaired trunk and moved candidate onto it: refuse so the item
			// returns to the queue on the reverted tip rather than landing ungated or
			// abandoning the lane.
			return false, true, nil
		}
	}
	if len(untouched) > 0 {
		if err := l.promoteVerdictPassInheritedWith(ctx, *candidate, redState.redSHA, untouched, true); err != nil {
			return false, false, err
		}
		gate.Outcome = GatePassedInherited
	}
	if len(passedTouched) > 0 {
		candidate.RedHeavyPassed = append([]string(nil), passedTouched...)
		if len(redState.openFixers) > 0 {
			candidate.RedHeavyFixers = make(map[string][]string, len(redState.openFixers))
			for k, v := range redState.openFixers {
				candidate.RedHeavyFixers[k] = append([]string(nil), v...)
			}
		}
	}
	return false, false, nil
}

func (l *Loop) resolveFixersFromPassedCandidate(ctx context.Context, candidate Candidate, passedChecks []string, openFixers map[string][]string) error {
	if l.cfg.Store == "" || l.cfg.Root == "" || len(passedChecks) == 0 || len(openFixers) == 0 {
		return nil
	}
	passedSet := make(map[string]bool, len(passedChecks))
	for _, c := range passedChecks {
		passedSet[c] = true
	}
	tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil || tip == "" {
		tip = candidate.HeadSHA
	}
	for fixerID, tracked := range openFixers {
		if len(tracked) == 0 {
			continue
		}
		allPassed := true
		for _, chk := range tracked {
			if !passedSet[chk] {
				allPassed = false
				break
			}
		}
		if !allPassed {
			continue
		}
		reason := fmt.Sprintf("candidate %s passed %s and landed at %s", candidate.ItemID, strings.Join(tracked, ", "), shortSHA(tip))
		if err := l.resolveFixerPassingOnTip(ctx, fixerID, tip, tracked, reason); err != nil {
			return err
		}
	}
	return nil
}

// graphTrunkWaits reads the waiting rule's trunk facts for itemID from graphstore. When the
// read fails it reports the failure and returns false, so the heavy.json and open-fixer
// sources still decide.
func (l *Loop) graphTrunkWaits(ctx context.Context, itemID string) (graphwire.TrunkWaits, bool) {
	if l.cfg.Store == "" || l.cfg.Root == "" {
		return graphwire.TrunkWaits{}, false
	}
	waits, err := graphwire.Writer{Path: l.cfg.Store}.ReadTrunkWaits(ctx, itemID, l.trunkRef())
	if err != nil {
		l.reportf("loop: %s could not read trunk facts from graphstore: %v; using heavy.json and open fixers only\n", itemID, err)
		return graphwire.TrunkWaits{}, false
	}
	return waits, true
}

// fixerFailingCase is durable case evidence in an item-scoped drain.fixer-logs event.
type fixerFailingCase struct {
	CheckID   string `json:"check_id"`
	Package   string `json:"package,omitempty"`
	Case      string `json:"case"`
	Where     string `json:"where,omitempty"`
	Assertion string `json:"assertion,omitempty"`
}

var trunkFixerGoTestName = regexp.MustCompile(`^(Test|Example|Fuzz)[\pL\pN_]*(/[^[:space:]]*)*$`)

func trunkFixerSelectorCases(checks []string) []fixerFailingCase {
	var cases []fixerFailingCase
	for _, check := range checks {
		selector, ok := strings.CutPrefix(check, "go-test:")
		parts := strings.Split(selector, ":")
		if ok && len(parts) == 3 && parts[1] != "" && trunkFixerGoTestName.MatchString(parts[2]) {
			cases = append(cases, fixerFailingCase{CheckID: check, Package: parts[1], Case: parts[2]})
		}
	}
	return cases
}

func trunkFixerEvidenceCases(checks, scopeChecks []string, replayLogs, candidateLogs map[string]string) []fixerFailingCase {
	var cases []fixerFailingCase
	for _, check := range appendUniqueStrings(slices.Clone(checks), scopeChecks...) {
		ref := replayLogs[check]
		if ref == "" {
			ref = candidateLogs[check]
		}
		found, _ := trunkFixerLogCases(check, ref)
		for _, selected := range trunkFixerSelectorCases([]string{check}) {
			if !slices.ContainsFunc(found, func(c fixerFailingCase) bool {
				return c.Case == selected.Case && c.Package == selected.Package
			}) {
				found = append(found, selected)
			}
		}
		if candidateLogs[check] != "" && candidateLogs[check] != ref {
			// Candidate logs may supply locations and assertions, never additional case identities.
			observed, _ := trunkFixerLogCases(check, candidateLogs[check])
			for i, c := range found {
				for _, f := range observed {
					if c.Case != f.Case || (c.Package != "" && f.Package != "" && c.Package != f.Package) {
						continue
					}
					if found[i].Where == "" {
						found[i].Where = f.Where
					}
					if found[i].Assertion == "" {
						found[i].Assertion = f.Assertion
					}
				}
			}
		}
		cases = append(cases, found...)
	}
	return cases
}

// Return the named cases even if some evidence is incomplete, so a partial match
// can refuse the candidate without allowing a different fallback to acquit it.
func trunkFixerLogCases(check, ref string) ([]fixerFailingCase, bool) {
	if ref == "" {
		return nil, false
	}
	raw, err := os.ReadFile(ref)
	if err != nil {
		return nil, false
	}
	complete := !strings.Contains(string(raw), "more failing case(s) not listed") &&
		!strings.Contains(string(raw), "no case named in the output;")
	whole := raw
	if stem, ok := strings.CutSuffix(ref, ".triage.log"); ok {
		if data, err := os.ReadFile(stem + ".log"); err == nil {
			whole = data
		}
	}
	for line := range strings.SplitSeq(string(whole), "\n") {
		if goBuildFailRe.MatchString(strings.TrimSpace(line)) {
			complete = false
		}
	}
	goFailures := readGoTestFailures(ref).Failures
	var cases []fixerFailingCase
	for _, failure := range goFailures {
		if failure.Test == "" {
			complete = false
			continue
		}
		cases = append(cases, fixerFailingCase{CheckID: check, Package: failure.Package, Case: failure.Test})
	}
	for _, triage := range readTriageBlock(ref) {
		if len(triage.Cases) == 0 {
			complete = false
		}
		for _, tc := range triage.Cases {
			if !isTestName(tc.Name) {
				complete = false
				continue
			}
			pkg := ""
			if trunkFixerGoTestName.MatchString(tc.Name) && trunkFixerGoCheck(check) && trunkFixerCaseFile(tc.Where) == "" {
				pkg, _, _ = strings.Cut(tc.Where, " (")
			}
			found := false
			for i := range cases {
				if cases[i].Case == tc.Name && (pkg == "" || cases[i].Package == pkg) {
					cases[i].Where, cases[i].Assertion = tc.Where, tc.Assertion
					found = true
				}
			}
			if !found {
				cases = append(cases, fixerFailingCase{CheckID: check, Package: pkg, Case: tc.Name, Where: tc.Where, Assertion: tc.Assertion})
			}
		}
	}
	return cases, complete && len(cases) > 0
}

func trunkFixerGoCheck(check string) bool {
	return check == goAffectedProofCheckID || strings.HasPrefix(check, "go-test:") ||
		strings.HasPrefix(check, "go-tool/") || strings.HasPrefix(check, "go-substrate/") || strings.HasPrefix(check, "gate-runner/")
}

var trunkFixerFileLocation = regexp.MustCompile(`^(.+\.[[:alnum:]_]+)(?::\d+){0,2}$`)

func trunkFixerCaseFile(where string) string {
	where, _, _ = strings.Cut(strings.TrimSpace(where), " (")
	m := trunkFixerFileLocation.FindStringSubmatch(where)
	if len(m) == 0 || !filepath.IsLocal(m[1]) {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(m[1]))
}

func trunkFixerCasesMatch(c, f fixerFailingCase, worktree string) bool {
	if c.Case != f.Case && !strings.HasPrefix(c.Case, f.Case+"/") && !strings.HasPrefix(f.Case, c.Case+"/") {
		return false
	}
	if c.Package != "" && f.Package != "" {
		if c.Package != f.Package {
			return false
		}
	} else if a, b := trunkFixerCaseFile(c.Where), trunkFixerCaseFile(f.Where); a != "" && b != "" && a != b {
		return false
	}
	return fixerCheckOverlaps(f.CheckID, c.CheckID, worktree) ||
		(c.Package != "" && c.Package == f.Package && trunkFixerGoCheck(c.CheckID) && trunkFixerGoCheck(f.CheckID))
}

type openTrunkFixerCases struct {
	id, redSHA string
	checks     []string
	cases      []fixerFailingCase
}

func readOpenTrunkFixerCases(r *store.Reader) ([]openTrunkFixerCases, error) {
	declared, err := definition.ForReader(r)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(`SELECT i.item_id, i.state, c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id LIKE 'fixer-main-%' AND c.criterion_id='trunk-green' ORDER BY i.rank,i.item_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fixers []openTrunkFixerCases
	for rows.Next() {
		var f openTrunkFixerCases
		var state, text string
		if err := rows.Scan(&f.id, &state, &text); err != nil {
			return nil, err
		}
		if finishedState(declared.Parsed, state) || closedState(declared.Parsed, state) {
			continue
		}
		f.redSHA = TrunkFixerSHA(f.id)
		f.checks = fixerChecks(text)
		f.cases = trunkFixerSelectorCases(f.checks)
		fixers = append(fixers, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range fixers {
		if err := fixers[i].readEvents(r); err != nil {
			return nil, err
		}
	}
	return fixers, nil
}

func (f *openTrunkFixerCases) readEvents(r *store.Reader) error {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? ORDER BY seq`, FixerLogsKind, f.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var event struct {
			RedSHA string             `json:"red_sha"`
			Cases  []fixerFailingCase `json:"failing_cases"`
		}
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return err
		}
		if event.RedSHA != "" {
			f.redSHA = event.RedSHA
		}
		f.cases = append(f.cases, event.Cases...)
	}
	return rows.Err()
}

func (l *Loop) settleOpenTrunkFixerCases(ctx context.Context, c *Candidate, gate GateOutcome, result *LoopResult) (out string, held, handled bool, err error) {
	if l.cfg.Store == "" || gate.Outcome != GateFailed || len(gate.FailingChecks) == 0 {
		return "", false, false, nil
	}
	worktree := c.Worktree
	if worktree == "" || c.LaneReleasedForReplay() {
		worktree = l.cfg.Root
	}
	logs := gate.CheckLogs
	for _, check := range gate.FailingChecks {
		if logs[check] != "" {
			continue
		}
		logs = make(map[string]string, len(gate.CheckLogs))
		for _, vc := range gateFailingChecksForCandidate(RunDir(l.cfg.Root, c.RunID), *c, l.cfg.Root) {
			logs[vc.CheckID] = vc.LogRef
		}
		for id, ref := range gate.CheckLogs {
			if ref != "" {
				logs[id] = ref
			}
		}
		break
	}
	var cases []fixerFailingCase
	complete := true
	for _, check := range gate.FailingChecks {
		found, ok := trunkFixerLogCases(check, logs[check])
		cases = append(cases, found...)
		complete = complete && ok
	}
	if len(cases) == 0 {
		return "", false, false, nil
	}
	// Serialize case-based wait edges with trunk fixer routing and other case matches.
	l.fixerWaitMu.Lock()
	defer l.fixerWaitMu.Unlock()
	matches := func(c fixerFailingCase, f openTrunkFixerCases) bool {
		return slices.ContainsFunc(f.cases, func(fc fixerFailingCase) bool { return trunkFixerCasesMatch(c, fc, worktree) })
	}
	var match openTrunkFixerCases
	err = l.readStore(ctx, func(r *store.Reader) error {
		fixers, err := readOpenTrunkFixerCases(r)
		if err != nil {
			return err
		}
		for _, f := range fixers {
			if f.id == c.ItemID && (fixerCheckOverlapsAny(f.checks, gate.FailingChecks, worktree) || slices.ContainsFunc(cases, func(c fixerFailingCase) bool { return matches(c, f) })) {
				handled = true
				return nil
			}
		}
		for _, f := range fixers {
			if f.id == c.ItemID || f.redSHA == "" {
				continue
			}
			count := 0
			for _, c := range cases {
				if matches(c, f) {
					count++
				}
			}
			handled = handled || count > 0
			if !complete || count != len(cases) {
				continue
			}
			cycle, err := wouldCreateWaitCycle(r, c.ItemID, f.id)
			if err != nil {
				return err
			}
			if !cycle && IsTrunkFixer(c.ItemID) {
				cycle, err = fixerWaitReaches(r, f.id, c.ItemID)
				if err != nil {
					return err
				}
			}
			if !cycle {
				match = f
				break
			}
		}
		return nil
	})
	if err != nil || match.id == "" {
		return "", false, handled, err
	}
	if worktree != "" && len(match.redSHA) < 40 {
		if full, err := resolveCommit(ctx, worktree, match.redSHA); err == nil && full != "" {
			match.redSHA = full
		}
	}
	changed := gate.CandidateChangedPaths
	if len(changed) == 0 {
		changed = gate.SuspectPaths
	}
	reads := gate.CheckReads
	if reads == nil {
		reads = gate.CheckWatches
	}
	if c.BaseSHA == "" || c.HeadSHA == "" || worktree == "" {
		return "", false, true, nil
	}
	// Use the tested Git pair for the edit predicate, not the path hints from the gate.
	diffPaths, err := l.git(ctx, worktree, "diff", "--name-only", "-z", "--no-renames", c.BaseSHA+".."+c.HeadSHA, "--")
	if err != nil {
		return "", false, true, nil
	}
	paths := strings.FieldsFunc(diffPaths, func(r rune) bool { return r == 0 })
	if len(changed) == 0 {
		changed = paths
	}
	var caseNames []string
	for _, failure := range cases {
		if touched := l.touchedTrunkFixerCase(ctx, *c, failure, worktree, reads, paths); touched != "" {
			l.reportf("loop: %s failed %s, named by %s, and changed its test in %s\n", c.ItemID, failure.Case, match.id, touched)
			return "", false, true, nil
		}
		caseNames = appendUniqueStrings(caseNames, failure.Case)
	}
	intersecting := intersectingRedPaths(gate.FailingChecks, reads, changed)
	if len(intersecting) == 0 && len(changed) > 0 {
		return GatePassedInherited, false, true, l.promoteVerdictPassInherited(ctx, *c, match.redSHA, gate.FailingChecks)
	}
	reason := fmt.Sprintf("trunk-already-red: %s (fixer %s; cases: %s; paths: %s)", strings.Join(gate.FailingChecks, ", "), match.id, strings.Join(caseNames, ", "), strings.Join(intersecting, ", "))
	err = l.holdBehindTrunkFixer(ctx, c, match.redSHA, gate.FailingChecks, match.id, reason, result)
	return "", err == nil, true, err
}

func (l *Loop) touchedTrunkFixerCase(ctx context.Context, c Candidate, failure fixerFailingCase, worktree string, reads map[string][]string, paths []string) string {
	if failure.Package != "" && trunkFixerGoTestName.MatchString(failure.Case) {
		if !slices.ContainsFunc(paths, func(path string) bool { return strings.HasSuffix(path, "_test.go") }) {
			return ""
		}
		mod, rel, ok := resolveReplayGoPackage(indexReplayGoModules(worktree), failure.Package)
		if !ok {
			return "an unresolved Go test package"
		}
		dir, err := filepath.Rel(worktree, filepath.Join(mod, rel))
		if err != nil {
			return "an unresolved Go test package"
		}
		for _, path := range paths {
			if filepath.Dir(path) == dir && strings.HasSuffix(path, "_test.go") && l.touchedTrunkFixerGoTest(ctx, c, worktree, path, testRootName(failure.Case)) {
				return path
			}
		}
		return ""
	}
	if path := trunkFixerCaseFile(failure.Where); path != "" {
		if slices.Contains(paths, path) {
			return path
		}
		return ""
	}
	for _, path := range intersectingRedPaths([]string{failure.CheckID}, reads, paths) {
		name := filepath.Base(path)
		if strings.Contains(name, "_test.") || strings.Contains(name, ".test.") || strings.Contains(name, ".spec.") || strings.HasPrefix(name, "test_") {
			return path
		}
	}
	return ""
}

var trunkFixerDiffHunk = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func (l *Loop) touchedTrunkFixerGoTest(ctx context.Context, c Candidate, worktree, path, test string) bool {
	patch, err := l.git(ctx, worktree, "--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--unified=0", "--no-renames", c.BaseSHA+".."+c.HeadSHA, "--", path)
	if err != nil {
		return true
	}
	var bounds [2][2]int
	for i, rev := range []string{c.BaseSHA, c.HeadSHA} {
		if strings.Contains(patch, []string{"\n--- /dev/null\n", "\n+++ /dev/null\n"}[i]) {
			continue
		}
		blob, err := l.git(ctx, worktree, "cat-file", "blob", rev+":"+path)
		if err != nil {
			return true
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, blob, parser.SkipObjectResolution)
		if err != nil {
			return true
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == test {
				bounds[i] = [2]int{files.Position(fn.Pos()).Line, files.Position(fn.End()).Line}
				break
			}
		}
	}
	if bounds[0][0] == 0 || bounds[1][0] == 0 {
		return bounds[0][0] != bounds[1][0]
	}
	for line := range strings.SplitSeq(patch, "\n") {
		m := trunkFixerDiffHunk.FindStringSubmatch(line)
		if len(m) == 0 {
			continue
		}
		for i, b := range bounds {
			start, _ := strconv.Atoi(m[1+2*i])
			count := 1
			if m[2+2*i] != "" {
				count, _ = strconv.Atoi(m[2+2*i])
			}
			if (count == 0 && b[0] < start && start < b[1]) || (count > 0 && start <= b[1] && start+count-1 >= b[0]) {
				return true
			}
		}
	}
	return false
}

func isCandidateOwnedLogPath(logPath, root string, candidate Candidate) bool {
	if logPath == "" {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(logPath))
	if candidate.RunID != "" && strings.Contains(clean, "/"+candidate.RunID+"/") {
		return true
	}
	if candidate.ItemID != "" && strings.Contains(clean, "/"+candidate.ItemID+"/") {
		return true
	}
	if candidate.Worktree != "" {
		wt := filepath.ToSlash(filepath.Clean(candidate.Worktree))
		if strings.HasPrefix(clean, wt+"/") {
			return true
		}
	}
	if root != "" && candidate.RunID != "" {
		runDir := filepath.ToSlash(filepath.Clean(RunDir(root, candidate.RunID)))
		if strings.HasPrefix(clean, runDir+"/") {
			return true
		}
	}
	return false
}
