package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// obstacleSteps records the item states a route asks for and answers a base replay.
type obstacleSteps struct {
	*recordingSteps
	states []string
	red    []string
	known  bool
	// byRev, when set, answers each revision's red checks instead of red, and revs
	// records which revisions were replayed.
	byRev map[string][]string
	revs  []string
}

func (s *obstacleSteps) ItemState(_ context.Context, id, _, state string, waiting ...item.WaitingOn) error {
	entry := id + "=" + state
	if len(waiting) > 0 {
		entry += " " + waiting[0].Waiter + " (" + waiting[0].Reason + ")"
	}
	s.states = append(s.states, entry)
	return nil
}

func (s *obstacleSteps) Replay(_ context.Context, _ Candidate, rev string, _ []string) (ReplayOutcome, error) {
	s.revs = append(s.revs, rev)
	if s.byRev != nil {
		return ReplayOutcome{Rev: rev, Red: s.byRev[rev], Known: s.known}, nil
	}
	return ReplayOutcome{Rev: rev, Red: s.red, Known: s.known}, nil
}

// obstacleFixture claims item-a on a base that carries its block, the way a real dispatch
// does, and answers the loop and the claimed work.
func obstacleFixture(t *testing.T, steps *obstacleSteps, ids ...string) (refusalLoopFixture, *Loop, *pendingWork) {
	t.Helper()
	f := newRefusalLoopFixture(t, ids...)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = 'briefs/' || item_id || '.md'`)
		return err
	})
	steps.recordingSteps = &recordingSteps{}
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"documents":[]}}'`}
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: "fixture"}, "stronger": {Adapter: "fixture"}}
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture"}
	holdWALKeeper(t, f.storePath)
	base := commitBlock(t, f.root, ids[0], "- **c1:** the only version")
	runGit(t, f.root, "update-ref", GreenRef, base)
	p := decisionFor(t, l, ids[0])
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", err, ok)
	}
	seedRunRecordFiles(t, f.root, l.laneDirPath(work.Decision.LaneID), work.Decision.RunRequest.RunID, "", base)
	// The fake stager records metadata but does not update the checkout. Match
	// real staging so a clean lane is not mistaken for a stale completed run.
	runGit(t, l.laneTarget(work.Decision.LaneID), "merge", "--ff-only", base)
	writeForkFile(t, filepath.Join(l.laneDirPath(work.Decision.LaneID), FenceFile), "")
	return f, l, work
}

func settleReport(t *testing.T, f refusalLoopFixture, l *Loop, work *pendingWork, report string) {
	t.Helper()
	d := work.Decision
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	outcome := l.settle(context.Background(), d, rec, report, work.BaseSHA, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
	if outcome.err != nil {
		t.Fatalf("settle: %+v: %v", outcome, outcome.err)
	}
	if err := l.markExamined(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

func refusalOf(t *testing.T, f refusalLoopFixture, runID string) refusalPayload {
	t.Helper()
	var p refusalPayload
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var raw []byte
		if err := tx.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal(raw, &p)
	})
	return p
}

// A report that is neither the commit nor a complete obstacle is a missing output: no
// conflict is raised, and the run goes back to its worker told what the two endings are.
func TestAnIncompleteObstacleGoesBackToItsWorker(t *testing.T) {
	for _, report := range []string{
		"Cannot finish this.\nRESULT: blocked\n",
		"I read the files and gave up.\nRESULT: failed\n",
		"OBSTACLE: fence\nEVIDENCE: needs more paths\nRESULT: blocked\n",
	} {
		t.Run(strings.SplitN(report, "\n", 2)[0], func(t *testing.T) {
			f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
			// The run committed nothing: its lane is still at its base.
			runGit(t, l.laneTarget(work.Decision.LaneID), "reset", "-q", "--hard", work.BaseSHA)
			settleReport(t, f, l, work, report)
			if c, ok := conflictOf(t, f, "item-a"); ok {
				t.Fatalf("an incomplete ending raised a conflict: %+v", c)
			}
			p := refusalOf(t, f, work.Decision.RunRequest.RunID)
			if p.Step != RefusalNoOp || !strings.Contains(p.Detail, "OBSTACLE: <kind>") {
				t.Fatalf("refusal %+v", p)
			}
		})
	}
}

// With the fence obstacle retired (owner ruling 2026-11-19), an old report naming
// OBSTACLE: fence is read as a missing output and returned to the worker, raising no conflict.
func TestAFenceObstacleAsksTheDesignSeatToWidenOrSplit(t *testing.T) {
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	runGit(t, l.laneTarget(work.Decision.LaneID), "reset", "-q", "--hard", work.BaseSHA)
	settleReport(t, f, l, work, "OBSTACLE: fence\nPATHS: tools/tillr-view/waiting.go\nEVIDENCE: the view must show the hold\nRESULT: blocked\n")
	if c, ok := conflictOf(t, f, "item-a"); ok {
		t.Fatalf("retired fence obstacle raised a conflict: %+v", c)
	}
	p := refusalOf(t, f, work.Decision.RunRequest.RunID)
	if p.Step != RefusalNoOp || !strings.Contains(p.Detail, "OBSTACLE: <kind>") {
		t.Fatalf("refusal %+v, want missing-output return to worker", p)
	}
}

// An owner obstacle goes to the design seat with its question, never to a direct owner hold.
func TestAnOwnerObstacleGoesToTheDesignSeatWithItsQuestion(t *testing.T) {
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	settleReport(t, f, l, work, "OBSTACLE: owner\nQUESTION: may the drain push to the remote?\nRESULT: blocked\n")
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.WaitingOn != "design" || !strings.Contains(c.Text, "may the drain push to the remote?") {
		t.Fatalf("conflict %+v", c)
	}
}

// A trunk obstacle the base replay confirms holds the item behind the trunk's repair; one
// it does not confirm goes back to the worker with what the replay found.
func TestATrunkObstacleIsReplayedOnTheBase(t *testing.T) {
	report := "OBSTACLE: trunk\nCHECKS: go-build\nBASE: 0123\nRESULT: blocked\n"
	t.Run("confirmed", func(t *testing.T) {
		steps := &obstacleSteps{red: []string{"go-build"}, known: true}
		f, l, work := obstacleFixture(t, steps, "item-a")
		settleReport(t, f, l, work, report)
		p := refusalOf(t, f, work.Decision.RunRequest.RunID)
		if p.Step != RefusalTrunkAlreadyRed || !IsTrunkFixer(p.FixerItem) {
			t.Fatalf("refusal %+v", p)
		}
		if len(steps.states) != 1 || !strings.Contains(steps.states[0], "item:"+p.FixerItem) {
			t.Fatalf("states %v", steps.states)
		}
		if _, ok := conflictOf(t, f, "item-a"); ok {
			t.Fatal("a confirmed trunk obstacle raised a conflict")
		}
	})
	t.Run("refuted", func(t *testing.T) {
		steps := &obstacleSteps{known: true}
		f, l, work := obstacleFixture(t, steps, "item-a")
		settleReport(t, f, l, work, report)
		p := refusalOf(t, f, work.Decision.RunRequest.RunID)
		if p.Step != RefusalNoOp || !strings.Contains(p.Detail, "none of them red") || len(steps.states) != 0 {
			t.Fatalf("refusal %+v, states %v", p, steps.states)
		}
	})
	t.Run("refreshes the staged base and bypasses replay memory", func(t *testing.T) {
		steps := &obstacleSteps{known: true}
		f, l, work := obstacleFixture(t, steps, "item-a")
		lane := work.Decision.LaneID
		oldBase := work.BaseSHA

		// A prior base replay is normally reusable. A trunk obstacle must still run
		// the check again, then stage its returned worker on the newer trunk.
		seed, err := l.runReplay(context.Background(), steps, Candidate{
			ItemID: "item-a", RunID: "memo-seed", LaneID: lane, BaseSHA: oldBase,
		}, oldBase, []string{"go-build"})
		if err != nil || !seed.Known {
			t.Fatalf("seed replay = %+v, %v", seed, err)
		}

		writeForkFile(t, filepath.Join(f.root, "trunk-advanced.txt"), "fresh trunk\n")
		runGit(t, f.root, "add", "trunk-advanced.txt")
		runGit(t, f.root, "commit", "-qm", "trunk: advance after worker staging")
		freshBase := runGit(t, f.root, "rev-parse", TrunkRef)

		settleReport(t, f, l, work, report)
		if len(steps.revs) != 2 {
			t.Fatalf("replays = %v, want one seed plus one fresh obstacle replay", steps.revs)
		}
		if got := steps.revs[len(steps.revs)-1]; got != oldBase {
			t.Fatalf("obstacle replay base = %s, want the run base %s (fresh return is %s)", got, oldBase, freshBase)
		}
		for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
			if got := l.laneFile(lane, name); got != freshBase {
				t.Fatalf("%s = %s, want %s", name, got, freshBase)
			}
		}
	})
}

// A tooling obstacle files one defect item per command, holds the item behind it with the
// tooling as mover, and the planner holds the item for that reason until it lands.
func TestAToolingObstacleWaitsOnOneDefectItem(t *testing.T) {
	steps := &obstacleSteps{}
	f, l, work := obstacleFixture(t, steps, "item-a")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/tillr-drain/drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "tools/tillr-drain/drain/hang_test.go"), []byte("package drain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := "OBSTACLE: tooling\nCOMMAND: go test ./tools/tillr-drain/...\nEVIDENCE:\npanic: test timed out after 10m0s\nPATHS: tools/tillr-drain/drain/hang_test.go\nRESULT: blocked\n"
	settleReport(t, f, l, work, report)
	defect := DefectItemIDFor("go test ./tools/tillr-drain/...", []string{"tools/tillr-drain/drain/hang_test.go"})
	p := refusalOf(t, f, work.Decision.RunRequest.RunID)
	if p.Step != RefusalToolingDefect || p.DefectItem != defect {
		t.Fatalf("refusal %+v", p)
	}
	if len(steps.states) != 1 || !strings.Contains(steps.states[0], "item:"+defect+" ("+RefusalToolingDefect+": ") {
		t.Fatalf("states %v", steps.states)
	}
	var paths, criterion, rank string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := tx.QueryRow(`SELECT allowed_paths, rank FROM items WHERE item_id=?`, defect).Scan(&paths, &rank); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id=?`, defect, DefectCriterion).Scan(&criterion)
	})
	if !strings.Contains(paths, "hang_test.go") || rank != TrunkFixerRank || !strings.Contains(criterion, "no longer reproduces") || !strings.Contains(criterion, "timed out") || strings.Contains(strings.ToLower(criterion), "report") {
		t.Fatalf("defect item paths %s rank %s criterion %q", paths, rank, criterion)
	}
	// A second report of the same command attaches: one item.
	again := Obstacle{Kind: ObstacleTooling, Fields: map[string]string{"COMMAND": "go test  ./tools/tillr-drain/...", "EVIDENCE": "hung again", "PATHS": "tools/tillr-drain/drain/hang_test.go"}}
	if id, err := l.fileDefectItem(context.Background(), "item-b", again); err != nil || id != defect {
		t.Fatalf("attach: %q %v", id, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var count int
		if err := tx.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("%d defect items", count)
		}
		return tx.QueryRow(`SELECT allowed_paths FROM items WHERE item_id=?`, defect).Scan(&paths)
	})
	if !strings.Contains(paths, "hang_test.go") {
		t.Fatalf("attached fence %s", paths)
	}
}

// A tested seat obstacle routes directly to the design seat (raising a design conflict
// asking for a plan or split) without writing drain.seat-escalated, and historical
// drain.seat-escalated events do not override the planner's backend selection.
func TestASeatObstacleRoutesDirectlyToDesignSeat(t *testing.T) {
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	// A seat obstacle needs a real attempt to preserve for the design seat.
	target := l.laneTarget(work.Decision.LaneID)
	writeForkFile(t, filepath.Join(l.laneDirPath(work.Decision.LaneID), FenceFile), "attempt.txt\n")
	writeForkFile(t, filepath.Join(target, "attempt.txt"), "attempted lock order\n")
	runGit(t, target, "add", "attempt.txt")
	runGit(t, target, "commit", "-qm", "try lock order")
	report := "OBSTACLE: seat\nTRIED: two designs for the lock order\nMISSING: a way to keep both locks\nRESULT: blocked\n"
	settleReport(t, f, l, work, report)

	// No drain.seat-escalated event is written.
	fixtureRead(t, f, func(r *store.Reader) error {
		esc, err := readEscalations(r)
		if err != nil {
			return err
		}
		if len(esc) != 0 {
			t.Fatalf("unexpected seat escalations recorded: %+v", esc)
		}
		return nil
	})

	// A design conflict is raised and the planner routes directly to the design seat.
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "raised" || c.WaitingOn != "design" || c.ObstacleKind != ObstacleSeat {
		t.Fatalf("conflict = %+v (ok=%v), want raised/design/seat", c, ok)
	}
	if !strings.Contains(c.Text, "plan") || !strings.Contains(c.Text, "split") {
		t.Fatalf("conflict text lacks plan/split instruction:\n%s", c.Text)
	}
	next := decisionFor(t, l, "item-a")
	if next.decision.Action != ActionDispatch || next.decision.Seat != "design" || next.decision.Reason != ReasonConflictDesign {
		t.Fatalf("next dispatch = %+v, want dispatch to design for conflict", next.decision)
	}

	// Historical drain.seat-escalated events do not override a seat's backend in plan.go.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, SeatEscalatedKind, "run", work.Decision.RunRequest.RunID, seatEscalation{
			ItemID: "item-a",
			RunID:  work.Decision.RunRequest.RunID,
			From:   "fixture",
			To:     "stronger",
		}, l.cfg.Now().UTC())
	})
	if got := decisionFor(t, l, "item-a"); got.decision.RunRequest != nil && got.decision.RunRequest.Backend == "stronger" {
		t.Fatalf("historical drain.seat-escalated overrode backend: %+v", got.decision)
	}
}

func TestMovedBaseAccessObstacleSettlesAsObstacleWithoutIdenticalRepeat(t *testing.T) {
	steps := &obstacleSteps{known: true}
	f, l, work := obstacleFixture(t, steps, "item-a")
	d := work.Decision
	lane := l.laneDirPath(d.LaneID)
	if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, d.RunRequest.RunID), endingCapabilityFile), []byte(run.EndingCallSuspends+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, SessionIDFile), []byte("11111111-1111-4111-8111-111111111111\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeLandingArtifact(run.DurableDir(lane, d.RunRequest.RunID), landingOfferFile, landingOffer{
		CallID: "call-moved-access",
		Tool:   "obstacle",
		Base:   "0000000000000000000000000000000000000000",
		Obstacle: &landingOfferObstacle{Kind: ObstacleAccess, Fields: map[string]string{
			"missing":  "AWS_PROFILE host credential",
			"evidence": "aws sts exited 253: access denied",
		}},
	}); err != nil {
		t.Fatal(err)
	}

	settleReport(t, f, l, work, "")
	fixtureRead(t, f, func(r *store.Reader) error {
		var refusal, conflict int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, RefusalKind, d.RunRequest.RunID).Scan(&refusal); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, item.ConflictKind, d.ItemID).Scan(&conflict); err != nil {
			return err
		}
		if refusal != 0 || conflict != 0 {
			t.Fatalf("typed obstacle recorded refusal/conflict = %d/%d", refusal, conflict)
		}
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		hold, ok := active[d.ItemID]
		if !ok || hold.Kind != ObstacleAccess || hold.ReasonCode() != ReasonObstacleAccess {
			t.Fatalf("active obstacle hold = %+v (ok=%v)", hold, ok)
		}
		return nil
	})
}

// A seat obstacle from a run that changed nothing is a missing output: its evidence is the
// attempt, so the run goes back to its worker and the item stays on its backend.
func TestASeatObstacleWithNoAttemptGoesBackToItsWorker(t *testing.T) {
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	runGit(t, l.laneTarget(work.Decision.LaneID), "reset", "-q", "--hard", work.BaseSHA)
	settleReport(t, f, l, work, "OBSTACLE: seat\nTRIED: read the code\nMISSING: the integration\nRESULT: blocked\n")
	p := refusalOf(t, f, work.Decision.RunRequest.RunID)
	if p.Step != RefusalNoOp || !strings.Contains(p.Detail, "names no attempt") {
		t.Fatalf("refusal %+v", p)
	}
	if next := decisionFor(t, l, "item-a"); next.decision.RunRequest != nil && next.decision.RunRequest.Backend == "stronger" {
		t.Fatalf("a seat obstacle with no attempt escalated: %+v", next.decision)
	}
}

// An obstacle submitted as a tool call routes identically to the same obstacle in a footer,
// and replies (design answers and refuted trunk claims) reach the session as the call result.
func TestObstacleCallRoutesEqualToFooterAndDeliversReplies(t *testing.T) {
	rawCases, err := os.ReadFile(filepath.Join("..", "..", "tillr-run", "backends", "pi", "testdata", "obstacle-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string `json:"name"`
		Report string `json:"report"`
		Ending bool   `json:"ending"`
		Kind   string `json:"kind"`
	}
	if err := json.Unmarshal(rawCases, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if !c.Ending || c.Kind == "" {
			continue
		}
		t.Run("route/"+c.Name, func(t *testing.T) {
			obs := parseObstacle(c.Report)
			runForm := func(useTool bool) (string, string, string) {
				steps := &obstacleSteps{known: true}
				if obs.Kind == ObstacleTrunk {
					steps.red = []string{"go-build"}
				}
				f, l, work := obstacleFixture(t, steps, "item-a")
				d := work.Decision
				report := c.Report
				if useTool {
					dir := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(RunDir(f.root, d.RunRequest.RunID), endingCapabilityFile), []byte(run.EndingCallSuspends+"\n"), 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(l.laneDirPath(d.LaneID), SessionIDFile), []byte("11111111-1111-4111-8111-111111111111\n"), 0600); err != nil {
						t.Fatal(err)
					}
					fields := make(map[string]string, len(obs.Fields))
					for k, v := range obs.Fields {
						fields[strings.ToLower(k)] = v
					}
					if err := writeLandingArtifact(dir, landingOfferFile, landingOffer{
						CallID:   "call-obs",
						Tool:     "obstacle",
						Base:     work.BaseSHA,
						Obstacle: &landingOfferObstacle{Kind: obs.Kind, Fields: fields},
					}); err != nil {
						t.Fatal(err)
					}
					report = ""
				}
				settleReport(t, f, l, work, report)
				var conflictWaiting, refusalStep string
				if conf, ok := conflictOf(t, f, "item-a"); ok {
					conflictWaiting = conf.WaitingOn
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					var s string
					_ = tx.QueryRow(`SELECT COALESCE(json_extract(payload,'$.step'),'') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, d.RunRequest.RunID).Scan(&s)
					refusalStep = s
					return nil
				})
				var state string
				if len(steps.states) > 0 {
					state = steps.states[0]
				}
				return conflictWaiting, refusalStep, state
			}
			w1, r1, s1 := runForm(false)
			w2, r2, s2 := runForm(true)
			if w1 != w2 || r1 != r2 || (s1 != "") != (s2 != "") {
				t.Fatalf("footer=(%q,%q,%q) != tool=(%q,%q,%q)", w1, r1, s1, w2, r2, s2)
			}
		})
	}

	t.Run("reply/refuted-trunk", func(t *testing.T) {
		steps := &obstacleSteps{known: true}
		f, l, work := obstacleFixture(t, steps, "item-a")
		declareWorkerResumeFixture(t, l)
		d := work.Decision
		lane := l.laneDirPath(d.LaneID)
		if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(RunDir(f.root, d.RunRequest.RunID), endingCapabilityFile), []byte(run.EndingCallSuspends+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		seedRunRecordFiles(t, f.root, lane, d.RunRequest.RunID, "22222222-2222-4222-8222-222222222222", work.BaseSHA)
		dir := run.DurableDir(lane, d.RunRequest.RunID)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := writeLandingArtifact(dir, landingOfferFile, landingOffer{
			CallID:     "call-trunk",
			Tool:       "obstacle",
			Base:       work.BaseSHA,
			Transcript: "/tmp/trunk.jsonl",
			Obstacle:   &landingOfferObstacle{Kind: ObstacleTrunk, Fields: map[string]string{"checks": "go-build", "base": work.BaseSHA}},
		}); err != nil {
			t.Fatal(err)
		}
		settleReport(t, f, l, work, "")
		p := mustPlan(t, l)[0]
		if p.decision.RunRequest == nil || !p.decision.RunRequest.SessionTurn {
			t.Fatalf("refuted trunk did not plan session turn: %+v", p.decision)
		}
		l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
		next := applyReturnedTurn(t, l, p, work.BaseSHA)
		raw, err := os.ReadFile(filepath.Join(run.DurableDir(lane, next.RunRequest.RunID), landingAnswerFile))
		if err != nil {
			t.Fatal(err)
		}
		var ans landingAnswer
		if err := json.Unmarshal(raw, &ans); err != nil {
			t.Fatal(err)
		}
		if ans.CallID != "call-trunk" || ans.Kind != "obstacle-answer" || !strings.Contains(ans.Text, "none of them red") {
			t.Fatalf("unexpected trunk reply: %+v", ans)
		}
	})

	t.Run("reply/design-answer", func(t *testing.T) {
		f, l, _, base := designAnswerFixture(t)
		declareWorkerResumeFixture(t, l)
		// designAnswerFixture already raised conflict-a on item-a; record an obstacle call for its raising run.
		c, ok := conflictOf(t, f, "item-a")
		if !ok {
			t.Fatal("missing conflict")
		}
		lane := l.laneDirPath("lane-1")
		if err := os.MkdirAll(lane, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lane, SessionIDFile), []byte("33333333-3333-4333-8333-333333333333\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lane, BaseSHAFile), []byte(base+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		backend := "fixture"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendEffect(tx, dispatchStartedKind, c.RunID, pendingWork{Done: true, Decision: Decision{ItemID: "item-a", RunRequest: &run.Request{RunID: c.RunID, Backend: backend}}}, l.cfg.Now()); err != nil {
				return err
			}
			if err := appendEffect(tx, examinationDoneKind, c.RunID, struct{}{}, l.cfg.Now()); err != nil {
				return err
			}
			return appendLandingCallEvent(tx, callOffered, "call-def", landingCall{
				landingOffer: landingOffer{CallID: "call-def", Tool: "obstacle", Base: base, Transcript: "/tmp/def.jsonl"},
				ItemID:       "item-a",
				RunID:        c.RunID,
				SessionID:    "33333333-3333-4333-8333-333333333333",
				RunLog:       filepath.Join(lane, c.RunID+".log"),
				Worktree:     l.laneTarget("lane-1"),
				Capability:   run.EndingCallSuspends,
				Tool:         "obstacle",
			}, l.cfg.Now())
		})
		cand := Candidate{ItemID: "item-a", RunID: "run-design-1", BaseSHA: base, HeadSHA: base, BlockConflict: &c}
		if err := l.recordBlockAnswer(context.Background(), cand); err != nil {
			t.Fatal(err)
		}
		nextPlan := mustPlan(t, l)[0]
		if nextPlan.decision.RunRequest == nil || !nextPlan.decision.RunRequest.SessionTurn || nextPlan.decision.Reason != ReasonConflictAnswered {
			t.Fatalf("expected resumed build turn for answered obstacle, got %+v", nextPlan.decision)
		}
		l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
		next := applyReturnedTurn(t, l, nextPlan, base)
		raw, err := os.ReadFile(filepath.Join(run.DurableDir(lane, next.RunRequest.RunID), landingAnswerFile))
		if err != nil {
			t.Fatal(err)
		}
		var ans landingAnswer
		if err := json.Unmarshal(raw, &ans); err != nil {
			t.Fatal(err)
		}
		if ans.CallID != "call-def" || ans.Kind != "design-answer" || !strings.Contains(ans.Text, "Design answer commit:") {
			t.Fatalf("unexpected design answer reply: %+v", ans)
		}
	})
}

func TestRouteObstaclePlainCommandHoldsForOperator(t *testing.T) {
	const cmd = "pytest tests/test_api.py"
	f, l, work := obstacleFixture(t, &obstacleSteps{known: true}, "item-a")
	settleReport(t, f, l, work, "OBSTACLE: trunk\nCHECKS: "+cmd+"\nBASE: "+work.BaseSHA+"\nRESULT: blocked\n")
	if d := planFor(t, l, "item-a"); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
		t.Fatalf("expected operator trunk hold, got %+v", d)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		h, ok := active["item-a"]
		if !ok {
			t.Fatalf("missing obstacle hold for item-a")
		}
		if h.Kind != ObstacleTrunk || h.Mover != "operator" || !strings.Contains(h.Reason, cmd) {
			t.Fatalf("hold = %+v, want kind=trunk mover=operator reason~=%q", h, cmd)
		}
		return nil
	})
}

func TestToolingObstaclesWithSameToolAndErrorTextShareOneDefectItem(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	for _, rel := range []string{"tools/tillr-run/shims/bin/go", "tools/tillr-run/shims/lib/go.sh"} {
		if err := os.MkdirAll(filepath.Join(f.root, filepath.Dir(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.root, rel), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// `just format` is a repository recipe the shim proves safe, so its report has a
	// reproduction and files the same defect as `go version`.
	if err := os.WriteFile(filepath.Join(f.root, "justfile"), []byte("format:\n\tgofmt -l .\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	idA := fileFixtureRequestWith(t, f, "First item hitting broken go shim\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	idB := fileFixtureRequestWith(t, f, "Second item hitting broken go shim\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	steps := &obstacleRequestSteps{
		t: t, f: f,
		report: func(req run.Request) (string, *landingOffer) {
			if req.ItemID == idA {
				return wrapExtractedReport(req.RunID,
					"OBSTACLE: tooling\n"+
						"COMMAND: go version\n"+
						"EVIDENCE:\nmise ERROR shim fallback recursion detected for go: /workspace/.tillr/lanes/"+idA+"/scratch/"+req.RunID+"/shims/bin/go keeps resolving back through mise.\n"+
						"PATHS: tools/tillr-run/shims/bin/go, tools/tillr-run/shims/lib/go.sh\n"+
						"RESULT: blocked\n"), nil
			}
			return wrapExtractedReport(req.RunID,
				"OBSTACLE: tooling\n"+
					"COMMAND: just format\n"+
					"EVIDENCE:\nmise ERROR shim fallback recursion detected for go: /workspace/.tillr/lanes/"+idB+"/scratch/"+req.RunID+"/shims/bin/go keeps resolving back through mise.\n"+
					"PATHS: tools/tillr-run/shims/lib/go.sh\n"+
					"RESULT: blocked\n"), nil
		},
	}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
		var blockedCount int
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM items WHERE item_id IN (?, ?) AND state = ?`, idA, idB, StateBlocked).Scan(&blockedCount)
		})
		if blockedCount == 2 {
			break
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id, allowed_paths FROM items WHERE item_id LIKE 'defect-%'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var defects []string
		var allowed string
		for rows.Next() {
			var id, ap string
			if err := rows.Scan(&id, &ap); err != nil {
				return err
			}
			defects = append(defects, id)
			allowed = ap
		}
		if len(defects) != 1 {
			t.Fatalf("got %d defect items %v, want 1", len(defects), defects)
		}
		defectID := defects[0]
		// OQ-TSM1 (R-VO2): joining an open defect does not widen allowed_paths;
		// whichever reporter created the defect first supplies its shim path(s).
		if !strings.Contains(allowed, "tools/tillr-run/shims/lib/go.sh") {
			t.Fatalf("defect %s allowed_paths = %s, want tools/tillr-run/shims/lib/go.sh", defectID, allowed)
		}
		for _, id := range []string{idA, idB} {
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
				return err
			}
			waiting, _, err := item.ReadWaitingOn(r, id)
			if err != nil {
				return err
			}
			if state != StateBlocked || waiting == nil || waiting.Waiter != "item:"+defectID {
				t.Fatalf("%s: state=%q waiting=%+v, want blocked on item:%s", id, state, waiting, defectID)
			}
			var edges int
			if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=?`, id, defectID).Scan(&edges); err != nil {
				return err
			}
			if edges != 1 {
				t.Fatalf("%s: item_edges to %s = %d, want 1", id, defectID, edges)
			}
		}
		return nil
	})
}

func TestRaisingItemDispatchedAgainInPassAfterDefectLands(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "tools/foo/bar.go"), []byte("package foo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "tools/foo/bar.go")
	runGit(t, f.root, "commit", "-qm", "add broken tool")
	runGit(t, f.root, "update-ref", GreenRef, runGit(t, f.root, "rev-parse", "HEAD"))
	l.gatePolicy.LaneBase = "tip"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Fix feature after tooling is repaired\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	defectFixed := false
	var defectID string
	steps := &obstacleRequestSteps{
		t: t, f: f,
		report: func(req run.Request) (string, *landingOffer) {
			if strings.HasPrefix(req.ItemID, DefectItemPrefix) {
				defectID = req.ItemID
				target := l.laneTarget(req.LaneID)
				if err := os.MkdirAll(filepath.Join(target, "tools/foo"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(target, "tools/foo/bar.go"), []byte("package foo\n// fixed\n"), 0644); err != nil {
					t.Fatal(err)
				}
				runGit(t, target, "add", "tools/foo/bar.go")
				runGit(t, target, "commit", "-qm", "fix tool")
				defectFixed = true
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			}
			if !defectFixed {
				return wrapExtractedReport(req.RunID,
					"OBSTACLE: tooling\n"+
						"COMMAND: go test ./tools/foo/...\n"+
						"EVIDENCE: broken tool\n"+
						"PATHS: tools/foo/bar.go\n"+
						"RESULT: blocked\n"), nil
			}
			target := l.laneTarget(req.LaneID)
			if err := os.WriteFile(filepath.Join(target, "a.go"), []byte("package a\n"), 0644); err != nil {
				t.Fatal(err)
			}
			runGit(t, target, "add", "a.go")
			runGit(t, target, "commit", "-qm", "complete item")
			return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
		},
	}
	l.cfg.Steps = steps
	result := &LoopResult{}

	// Advance until the defect item lands.
	for i := 0; i < 12; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
		if defectID != "" && itemStateOf(t, f.storePath, defectID) == StateLanded {
			break
		}
	}
	if defectID == "" || itemStateOf(t, f.storePath, defectID) != StateLanded {
		var refs []string
		fixtureRead(t, f, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT kind, object_id, payload FROM events WHERE kind IN (?, ?, ?) ORDER BY seq`, RefusalKind, GateVerdictKind, "land.landing")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var k, o, p string
				_ = rows.Scan(&k, &o, &p)
				refs = append(refs, k+":"+o+":"+p)
			}
			return nil
		})
		t.Fatalf("defect item %q state=%q did not land; runs=%v events=%v", defectID, itemStateOf(t, f.storePath, defectID), steps.runs, refs)
	}
	runsBeforePass := len(steps.runs)

	// In the very next pass after the defect lands, the raising item must be dispatched again.
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	var redispatched bool
	for _, r := range steps.runs[runsBeforePass:] {
		if strings.HasPrefix(r, "run-"+id+"-") {
			redispatched = true
			break
		}
	}
	if !redispatched {
		t.Fatalf("raising item %s was not dispatched in the pass after %s landed; new runs=%v", id, defectID, steps.runs[runsBeforePass:])
	}
}

func TestTrunkObstacleWithProseReplayedAndUnknownFirstWordRejected(t *testing.T) {
	t.Run("known-id-followed-by-prose-replayed", func(t *testing.T) {
		steps := &obstacleSteps{red: []string{"go-tool/unit"}, known: true}
		f, l, work := obstacleFixture(t, steps, "item-a")
		putTrunkObstacleChecks(t, f.root)
		d := work.Decision
		var replayedChecks []string
		steps.revs = nil
		// Capture the checks passed to Replay via a wrapper step.
		origSteps := l.cfg.Steps
		l.cfg.Steps = &captureReplayChecksSteps{
			Steps: origSteps,
			onReplay: func(checks []string) {
				replayedChecks = append([]string(nil), checks...)
			},
		}
		report := "OBSTACLE: trunk\nCHECKS: go-tool/unit passes when run alone\nBASE: " + work.BaseSHA + "\nRESULT: blocked\n"
		outcome, handled := l.routeObstacle(context.Background(), d, *d.RunRequest, d.LaneID, "tick", work.BaseSHA, parseObstacle(report), &LoopResult{})
		if !handled || outcome.err != nil {
			t.Fatalf("routeObstacle = (%+v, handled=%v), want handled with no err", outcome, handled)
		}
		if len(replayedChecks) != 1 || replayedChecks[0] != "go-tool/unit" {
			t.Fatalf("replayed checks = %v, want [go-tool/unit]", replayedChecks)
		}
		p := refusalOf(t, f, d.RunRequest.RunID)
		if p.Step == RefusalNoOp {
			t.Fatalf("unexpected no-op refusal: %+v", p)
		}
		if p.Step != RefusalTrunkAlreadyRed || !IsTrunkFixer(p.FixerItem) {
			t.Fatalf("refusal = %+v, want %s behind fixer", p, RefusalTrunkAlreadyRed)
		}
	})

	t.Run("unknown-first-word-rejected-with-existing-detail", func(t *testing.T) {
		obs := parseObstacle("OBSTACLE: trunk\nCHECKS: no-such-check passes when run alone\nBASE: 0123\nRESULT: blocked\n")
		classified := triage.ClassifyTrunkObstacle(obs, map[string]bool{"go-tool/unit": true}, map[string]string{})
		if classified.Kind != triage.TrunkObstacleInvalid {
			t.Fatalf("kind = %v, want TrunkObstacleInvalid", classified.Kind)
		}
		detail := triage.InvalidTrunkObstacleDetail(obs, classified.Rejected...)
		if !strings.Contains(detail, "not a check id or command") {
			t.Fatalf("detail = %q, want 'not a check id or command'", detail)
		}
	})
}

type captureReplayChecksSteps struct {
	Steps
	onReplay func(checks []string)
}

func (s *captureReplayChecksSteps) Replay(ctx context.Context, c Candidate, rev string, checks []string) (ReplayOutcome, error) {
	if s.onReplay != nil {
		s.onReplay(checks)
	}
	return s.Steps.(ReplayStep).Replay(ctx, c, rev, checks)
}

// TestConsumerRepoToolingObstacleHoldsForOperatorWithoutFilingDefect verifies that a
// tooling obstacle naming paths absent from the operated repository (such as tools/tillr-gate
// in a consumer repo) holds the item for operator triage instead of filing an unactionable
// defect-* item.
func TestConsumerRepoToolingObstacleHoldsForOperatorWithoutFilingDefect(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Consumer request hitting installed gate fault\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	steps := &obstacleRequestSteps{t: t, f: f, report: func(req run.Request) (string, *landingOffer) {
		return wrapExtractedReport(req.RunID, "OBSTACLE: tooling\nCOMMAND: tillr-gate check\nEVIDENCE:\nopen /tmp/tc-123-1: no such file or directory\nPATHS: tools/tillr-gate\nRESULT: blocked\n"), nil
	}}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 5 && len(steps.runs) == 0; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	fixtureRead(t, f, func(r *store.Reader) error {
		var defects, edges int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id = ?`, id).Scan(&edges); err != nil {
			return err
		}
		if defects != 0 || edges != 0 {
			t.Fatalf("defects=%d edges=%d, want 0/0", defects, edges)
		}
		waiting, _, err := item.ReadWaitingOn(r, id)
		if err != nil {
			return err
		}
		if waiting != nil && strings.HasPrefix(waiting.Waiter, "item:defect-") {
			t.Fatalf("item waiting on defect item %+v, want operator hold", waiting)
		}
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		hold, ok := active[id]
		if !ok || hold.ReasonCode() != ReasonObstacleTooling || hold.Mover != "operator" {
			t.Fatalf("active hold = %+v (ok=%v), want %s with mover=operator", hold, ok, ReasonObstacleTooling)
		}
		return nil
	})
}

func TestRouteObstacleToolingMissingPathsHoldsForOperator(t *testing.T) {
	steps := &obstacleSteps{}
	f, l, work := obstacleFixture(t, steps, "item-a")
	report := "OBSTACLE: tooling\nCOMMAND: tillr-gate check\nEVIDENCE:\noffer-check failed\nPATHS: tools/tillr-gate\nRESULT: blocked\n"
	settleReport(t, f, l, work, report)
	fixtureRead(t, f, func(r *store.Reader) error {
		var defects int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
			return err
		}
		if defects != 0 {
			t.Fatalf("defects=%d, want 0", defects)
		}
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		hold, ok := active["item-a"]
		if !ok || hold.ReasonCode() != ReasonObstacleTooling || hold.Mover != "operator" {
			t.Fatalf("active hold = %+v (ok=%v), want %s with mover=operator", hold, ok, ReasonObstacleTooling)
		}
		return nil
	})
}
