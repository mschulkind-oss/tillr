package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/rewritehistory"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// rewriteGateSteps records every gate call so a test can see the base/head each gate received,
// then delegates the gate to a real ProcessSteps, which bind-validates and consumes the gate
// records the gate program leaves in the run directory.
type rewriteGateSteps struct {
	rewrite20261125Steps
	gates []Candidate
	real  *ProcessSteps
}

func (s *rewriteGateSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.gates = append(s.gates, c)
	s.mu.Unlock()
	return s.real.Gate(ctx, c)
}

// rewriteWaitingCandidate is one waiting candidate seeded on lane-1 before a history rewrite.
type rewriteWaitingCandidate struct {
	itemID, runID, laneID, worktree string
	base, head                      string
}

// gateRecordBytes encodes one gate record envelope of kind with the given payload.
func gateRecordBytes(t *testing.T, kind, id string, payload map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	out, err := record.Encode(record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          kind,
		ID:            id,
		Producer:      record.Producer{System: record.System, Utility: "gate", Version: "0.1.0"},
		CreatedAt:     time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC),
		Payload:       raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// gatePairRecords encodes the gate.plan.json and gate.verdict.json a real gate writes for one
// base and tree; both carry planID so they bind to each other as well as to the candidate.
func gatePairRecords(t *testing.T, planID, base, tree string) ([]byte, []byte) {
	t.Helper()
	plan := gateRecordBytes(t, "gate.plan", planID, map[string]any{
		"plan_id": planID, "base_sha": base, "tree_sha": tree,
		"registry_digest": "digest-" + planID, "checks": []any{}, "in_process": []any{},
	})
	verdict := gateRecordBytes(t, "gate.verdict", "verdict-"+planID, map[string]any{
		"verdict_id": "verdict-" + planID, "plan_id": planID, "registry_digest": "digest-" + planID,
		"base_sha": base, "tree_sha": tree, "result": "pass", "checks": []any{},
	})
	return plan, verdict
}

// gateRecordSource writes raw into a temp file and returns its path, so a gate program can copy it.
func gateRecordSource(t *testing.T, name string, raw []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// recordingGateProgram is a gate program that appends its argv to argsLog and copies the plan
// and verdict sources into runDir, the way a real gate run leaves its records behind.
func recordingGateProgram(t *testing.T, argsLog, runDir, planSrc, verdictSrc string) string {
	t.Helper()
	return executable(t, `printf '%s\n' "$*" >> '`+argsLog+`'; `+
		`cp '`+planSrc+`' '`+filepath.Join(runDir, GatePlanRecord)+`'; `+
		`cp '`+verdictSrc+`' '`+filepath.Join(runDir, GateVerdictRecord)+`'`)
}

// gateFlagValue returns the value that follows flag in a recorded gate argv line.
func gateFlagValue(t *testing.T, line, flag string) string {
	t.Helper()
	fields := strings.Fields(line)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == flag {
			return fields[i+1]
		}
	}
	t.Fatalf("gate argv %q has no %s", line, flag)
	return ""
}

// readGateArgLines returns the argv lines the recording gate program appended, one per gate run.
func readGateArgLines(t *testing.T, argsLog string) []string {
	t.Helper()
	raw, err := os.ReadFile(argsLog)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// seedRewriteWaitingCandidate records a gated candidate for item-wait on top of tOld and then
// the planner events a waiting candidate may carry before a rewrite: retirement, a red-cap hold
// and a node advance that embeds the candidate. Its run directory holds the pre-rewrite gate
// plan and verdict bound to tOld, and the stale detached gate files a rewrite must clear.
func seedRewriteWaitingCandidate(t *testing.T, f refusalLoopFixture, tOld string) rewriteWaitingCandidate {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	c := rewriteWaitingCandidate{itemID: "item-wait", runID: "run-item-wait-a1", laneID: "lane-1"}
	c.worktree = filepath.Join(f.laneRoot, c.laneID, "worktree")
	c.base = tOld
	runGit(t, c.worktree, "checkout", "--force", "-B", LaneBranch(f.laneRoot, c.laneID), tOld)
	if err := os.WriteFile(filepath.Join(c.worktree, "wait.txt"), []byte("waiting candidate\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, c.worktree, "add", "wait.txt")
	runGit(t, c.worktree, "commit", "-m", "candidate item-wait")
	c.head = runGit(t, c.worktree, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", drainmodel.PinRef(c.runID), c.head)

	const sess = "00000000-0000-4000-8000-000000000101"
	runDir := RunDir(f.root, c.runID)
	if err := os.MkdirAll(runDir, 0755); err != nil {
		t.Fatal(err)
	}
	oldTree := runGit(t, f.root, "rev-parse", tOld+"^{tree}")
	plan, verdict := gatePairRecords(t, "plan-obsolete", tOld, oldTree)
	for name, body := range map[string][]byte{
		SessionIDFile:     []byte(sess + "\n"),
		ItemBaseSHAFile:   []byte(tOld + "\n"),
		GatePlanRecord:    plan,
		GateVerdictRecord: verdict,
		GateFaceFile:      []byte("{}"),
		GateDoneFile:      []byte("{}"),
		GateDetachedFile:  []byte("{}"),
		gateSpecFile:      []byte("{}"),
	} {
		if err := os.WriteFile(filepath.Join(runDir, name), body, 0644); err != nil {
			t.Fatal(err)
		}
	}
	cand := Candidate{
		ItemID: c.itemID, RunID: c.runID, LaneID: c.laneID, Worktree: c.worktree,
		BaseSHA: c.base, HeadSHA: c.head, ObservedTrunk: tOld,
		WorkerSession: &WorkerSession{SessionID: sess, HeadSHA: c.head},
	}
	req := &run.Request{RunID: c.runID, ItemID: c.itemID, LaneID: c.laneID, Backend: "fixture", WorkingDir: c.worktree}
	work := pendingWork{
		Decision: Decision{Action: ActionDispatch, ItemID: c.itemID, LaneID: c.laneID, RunRequest: req},
		BaseSHA:  tOld,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO trunk_history(id, observed_tip, lost_tip) VALUES (1, ?, '') ON CONFLICT(id) DO UPDATE SET observed_tip=excluded.observed_tip, lost_tip=''`, tOld); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, c.runID, work, now); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateGatedKind, c.runID, cand, now); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateRetirementKind, c.runID, cand, now); err != nil {
			return err
		}
		if err := appendEffect(tx, heavyproof.RedCapHeldKind, c.runID, internalplanner.RedCapHold{Root: f.root, Candidate: cand}, now); err != nil {
			return err
		}
		advanced := work
		advanced.Candidate = &cand
		if err := appendEffect(tx, nodeAdvancedKind, c.runID, advanced, now); err != nil {
			return err
		}
		if _, err := run.ClaimLease(ctx, tx, *req, c.laneID, now); err != nil {
			return err
		}
		return applyTerminal(tx, run.Record{
			RunID: c.runID, ItemID: c.itemID, LaneID: c.laneID, Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: now.Format(time.RFC3339), FinishedAt: now.Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		})
	})
	return c
}

// commitRewriteTrunkBase commits the trunk base both rewrite tests start from and returns its tip.
func commitRewriteTrunkBase(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, "trunk-base.txt"), []byte("trunk base\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "trunk-base.txt")
	runGit(t, f.root, "commit", "-m", "trunk base")
	return runGit(t, f.root, "rev-parse", "HEAD")
}

// rewriteTrunkHistory replaces tOld with a rewritten commit on the same tree and carries the
// candidate across it, returning the rewritten trunk tip and the replayed candidate head.
func rewriteTrunkHistory(t *testing.T, f refusalLoopFixture, tOld string, at time.Time) (string, string) {
	t.Helper()
	tNew := runGit(t, f.root, "commit-tree", tOld+"^{tree}", "-m", "rewritten trunk")
	runGit(t, f.root, "update-ref", "refs/heads/main", tNew)
	runGit(t, f.root, "checkout", "--force", "main")
	mapPath := filepath.Join(t.TempDir(), "map")
	if err := os.WriteFile(mapPath, []byte(tOld+" "+tNew+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := rewritehistory.RewriteHistory(context.Background(), rewritehistory.Request{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, CommitMapPath: mapPath, Now: at,
	})
	if err != nil {
		t.Fatalf("RewriteHistory: %v", err)
	}
	if len(res.CarriedCandidates) != 1 || len(res.ConflictedCandidates) != 0 {
		t.Fatalf("rewrite carried=%d conflicted=%d, want 1 and 0", len(res.CarriedCandidates), len(res.ConflictedCandidates))
	}
	return tNew, res.CarriedCandidates[0].HeadNew
}

// assertStaleGateRecordsArchived proves RewriteHistory moved the pre-rewrite gate plan and
// verdict aside and removed the stale detached gate files from runDir.
func assertStaleGateRecordsArchived(t *testing.T, runDir string) {
	t.Helper()
	for _, name := range []string{"gate.verdict.pre-rewrite.json", "gate.plan.pre-rewrite.json"} {
		if _, err := os.Stat(filepath.Join(runDir, name)); err != nil {
			t.Errorf("pre-rewrite record %s not archived: %v", name, err)
		}
	}
	for _, name := range []string{GateVerdictRecord, GatePlanRecord, GateFaceFile, GateDoneFile, GateDetachedFile, gateSpecFile} {
		if _, err := os.Stat(filepath.Join(runDir, name)); !os.IsNotExist(err) {
			t.Errorf("stale %s survived the rewrite (stat err %v)", name, err)
		}
	}
}

// realRewriteGate is the real ProcessSteps the restarted loop delegates its gate to.
func realRewriteGate(f refusalLoopFixture, program string) *ProcessSteps {
	return &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Now: time.Now, GateProgram: program}
}

// restartRewriteLoop builds a fresh loop over the rewritten store, wired to steps.
func restartRewriteLoop(t *testing.T, f refusalLoopFixture, steps *rewriteGateSteps) *Loop {
	t.Helper()
	trunk, err := land.OpenTrunk(f.root)
	if err != nil {
		t.Fatal(err)
	}
	steps.trunkSquash = trunk
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	holdWALKeeper(t, f.storePath)
	return l
}

// TestRewriteHistoryRestartGatesRewrittenPairAndLands carries a waiting candidate, with
// retirement, hold and node-advance events, across a history rewrite, restarts the loop wired
// to the real ProcessSteps.Gate and proves the gate receives only the rewritten pair, consumes
// the gate records it writes for that pair, and the candidate lands with no worker run.
func TestRewriteHistoryRestartGatesRewrittenPairAndLands(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-wait")
	tOld := commitRewriteTrunkBase(t, f)

	c := seedRewriteWaitingCandidate(t, f, tOld)
	tNew, newHead := rewriteTrunkHistory(t, f, tOld, time.Now().UTC().Add(time.Second))
	runDir := RunDir(f.root, c.runID)
	assertStaleGateRecordsArchived(t, runDir)

	// Reapplying the same rewrite is a no-op for the carried binding. It must not
	// append another candidate-carried event and force a second post-rewrite gate.
	mapPath := filepath.Join(t.TempDir(), "same-rewrite-map")
	if err := os.WriteFile(mapPath, []byte(tOld+" "+tNew+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repeated, err := rewritehistory.RewriteHistory(ctx, rewritehistory.Request{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, CommitMapPath: mapPath, Now: time.Now().UTC().Add(2 * time.Second),
	})
	if err != nil {
		t.Fatalf("repeat RewriteHistory: %v", err)
	}
	if len(repeated.CarriedCandidates) != 0 {
		t.Fatalf("repeat rewrite carried %d candidates, want 0: %+v", len(repeated.CarriedCandidates), repeated.CarriedCandidates)
	}

	// The gate's records bind the rewritten base and the replayed head's tree.
	newTree := runGit(t, c.worktree, "rev-parse", newHead+"^{tree}")
	plan, verdict := gatePairRecords(t, "plan-rewritten", tNew, newTree)
	argsLog := filepath.Join(t.TempDir(), "gate-args")
	program := recordingGateProgram(t, argsLog, runDir,
		gateRecordSource(t, GatePlanRecord, plan), gateRecordSource(t, GateVerdictRecord, verdict))

	steps := &rewriteGateSteps{rewrite20261125Steps: rewrite20261125Steps{root: f.root}, real: realRewriteGate(f, program)}
	l := restartRewriteLoop(t, f, steps)
	for i := 0; i < 5; i++ {
		var result LoopResult
		if _, err := l.pass(ctx, &result); err != nil {
			t.Fatalf("pass %d: %v", i+1, err)
		}
		l.examinations.Wait()
		steps.mu.Lock()
		done := len(steps.landed) >= 1
		steps.mu.Unlock()
		if done {
			break
		}
	}

	steps.mu.Lock()
	defer steps.mu.Unlock()
	if _, ok := steps.landed[c.itemID]; !ok {
		t.Fatalf("%s did not land after restart; gates=%d", c.itemID, len(steps.gates))
	}
	if steps.workerHits[c.itemID] != 0 {
		t.Errorf("%s had %d worker runs, want 0", c.itemID, steps.workerHits[c.itemID])
	}
	if len(steps.gates) != 1 {
		t.Fatalf("gate calls = %d, want exactly 1 for the rewritten pair", len(steps.gates))
	}
	g := steps.gates[0]
	if g.BaseSHA != tNew {
		t.Errorf("gate base = %s, want rewritten base %s (obsolete %s)", g.BaseSHA, tNew, tOld)
	}
	if g.HeadSHA != newHead {
		t.Errorf("gate head = %s, want the replayed head %s (obsolete %s)", g.HeadSHA, newHead, c.head)
	}
	// The gate program itself was handed only the rewritten pair.
	lines := readGateArgLines(t, argsLog)
	if len(lines) != 1 {
		t.Fatalf("gate program ran %d times, want 1: %q", len(lines), lines)
	}
	if got := gateFlagValue(t, lines[0], "--base"); got != tNew {
		t.Errorf("gate --base = %s, want rewritten %s", got, tNew)
	}
	if got := gateFlagValue(t, lines[0], "--head"); got != newHead {
		t.Errorf("gate --head = %s, want replayed %s (obsolete %s)", got, newHead, c.head)
	}
	if flt, ok := faultOf(t, f, c.itemID); ok {
		t.Errorf("unexpected fault after restart: %+v", flt)
	}
}

// TestRewriteHistoryRestartRefusesForeignVerdictFromObsoleteBase proves that a gate whose
// records bind the obsolete pre-rewrite base is refused by the real ProcessSteps.Gate as a
// binding conflict, and that the candidate never lands on that verdict.
func TestRewriteHistoryRestartRefusesForeignVerdictFromObsoleteBase(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-wait")
	tOld := commitRewriteTrunkBase(t, f)

	c := seedRewriteWaitingCandidate(t, f, tOld)
	tNew, newHead := rewriteTrunkHistory(t, f, tOld, time.Now().UTC().Add(time.Second))
	runDir := RunDir(f.root, c.runID)
	assertStaleGateRecordsArchived(t, runDir)

	// The gate leaves a plan and verdict bound to the obsolete tOld and its tree.
	oldTree := runGit(t, f.root, "rev-parse", tOld+"^{tree}")
	plan, verdict := gatePairRecords(t, "plan-obsolete", tOld, oldTree)
	argsLog := filepath.Join(t.TempDir(), "gate-args")
	program := recordingGateProgram(t, argsLog, runDir,
		gateRecordSource(t, GatePlanRecord, plan), gateRecordSource(t, GateVerdictRecord, verdict))

	steps := &rewriteGateSteps{rewrite20261125Steps: rewrite20261125Steps{root: f.root}, real: realRewriteGate(f, program)}

	// The real ProcessSteps.Gate refuses the foreign verdict for the rewritten candidate.
	got, err := steps.real.Gate(ctx, Candidate{
		ItemID: c.itemID, RunID: c.runID, LaneID: c.laneID, Worktree: c.worktree,
		BaseSHA: tNew, HeadSHA: newHead,
	})
	if err != nil {
		t.Fatalf("Gate error: %v", err)
	}
	if got.Outcome != GateErrored {
		t.Fatalf("foreign obsolete verdict answered %+v, want GateErrored", got)
	}
	if !strings.Contains(got.ErrorDetail, "gate record from another candidate binding") || !strings.Contains(got.ErrorDetail, tOld) {
		t.Errorf("ErrorDetail = %q, want a binding conflict naming obsolete base %s", got.ErrorDetail, tOld)
	}

	// Restarted passes never land on the obsolete verdict.
	l := restartRewriteLoop(t, f, steps)
	for i := 0; i < 3; i++ {
		var result LoopResult
		if _, err := l.pass(ctx, &result); err != nil {
			t.Fatalf("pass %d: %v", i+1, err)
		}
		l.examinations.Wait()
	}
	steps.mu.Lock()
	landed := len(steps.landed)
	steps.mu.Unlock()
	if landed != 0 {
		t.Errorf("candidate landed %d times on an obsolete verdict, want 0", landed)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/heads/main"); got != tNew {
		t.Errorf("trunk = %s, want rewritten %s (obsolete %s)", got, tNew, tOld)
	}
}

// TestRewriteHistoryRestartMismatchedCheckoutFaultsOnFirstPass proves that a carried candidate
// whose lane checkout no longer holds the rewritten head records an actionable candidate
// mismatch on pass 1, never re-gates, and keeps the authored commit in custody.
func TestRewriteHistoryRestartMismatchedCheckoutFaultsOnFirstPass(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-wait")
	tOld := commitRewriteTrunkBase(t, f)

	c := seedRewriteWaitingCandidate(t, f, tOld)
	tNew, newHead := rewriteTrunkHistory(t, f, tOld, time.Now().UTC().Add(time.Second))
	// The lane checkout drifts to the obsolete trunk, so it no longer holds the carried head.
	runGit(t, c.worktree, "checkout", "--force", "--detach", tOld)

	steps := &rewriteGateSteps{rewrite20261125Steps: rewrite20261125Steps{root: f.root}, real: realRewriteGate(f, executable(t, `exit 0`))}
	l := restartRewriteLoop(t, f, steps)

	var result LoopResult
	if _, err := l.pass(ctx, &result); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	l.examinations.Wait()

	flt, ok := faultOf(t, f, c.itemID)
	if !ok || flt.Reason != ReasonCandidateMismatch {
		t.Fatalf("pass 1 fault = %+v (%v), want %s", flt, ok, ReasonCandidateMismatch)
	}
	if !strings.Contains(flt.Detail, newHead) {
		t.Errorf("fault detail %q does not name the replayed candidate head %s", flt.Detail, newHead)
	}

	s := openFixture(t, f.storePath)
	defer s.Close()
	var noVerdict int
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM dispatches WHERE item_id=? AND reason=?`, c.itemID, ReasonGateNoVerdict).Scan(&noVerdict)
	})
	if noVerdict != 0 {
		t.Errorf("%s recorded %d %s holds, want 0", c.itemID, noVerdict, ReasonGateNoVerdict)
	}

	steps.mu.Lock()
	gates := len(steps.gates)
	steps.mu.Unlock()
	if gates != 0 {
		t.Errorf("mismatched candidate was gated %d times, want 0", gates)
	}
	// Custody: the authored head stays pinned and retrievable, and the rewritten base is untouched.
	if _, err := runGitOutput(f.root, "cat-file", "-e", c.head); err != nil {
		t.Errorf("authored head %s lost: %v", c.head, err)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/heads/main"); got != tNew {
		t.Errorf("trunk = %s, want rewritten %s", got, tNew)
	}
	if _, err := runGitOutput(f.root, "rev-parse", "--verify", drainmodel.PinRef(c.runID)); err != nil {
		t.Errorf("pin ref for %s missing: %v", c.runID, err)
	}
}
