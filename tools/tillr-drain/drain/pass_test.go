package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// hangGuard is how long a test waits for an event that is certain to happen before it
// concludes the code deadlocked. It is a deadlock detector and never an expectation: no
// passing run reaches it however loaded the machine is, and no test may assert that
// something happened "quickly". It is kept below the suite's own timeout so that a hang
// fails the one test with a message instead of killing the whole package.
const hangGuard = 5 * time.Minute

// procExited reports whether pid has already exited (missing from /proc or a zombie),
// without reaping it so a caller can still call cmd.Wait() later.
func procExited(pid int) bool {
	if pid <= 0 {
		return true
	}
	statRaw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return true
	}
	statStr := string(statRaw)
	idx := strings.LastIndex(statStr, ") ")
	if idx < 0 {
		return false
	}
	fields := strings.Fields(statStr[idx+2:])
	return len(fields) > 0 && fields[0] == "Z"
}

func fixtureAdapterPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeForkFile(t, filepath.Join(dir, "ending-capability"), "footer\n")
	return filepath.Join(dir, "fixture")
}

func passFixture(t *testing.T, ids ...string) (refusalLoopFixture, *Loop) {
	t.Helper()
	f := newRefusalLoopFixture(t, ids...)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.TmpUsagePath = t.TempDir()
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	holdWALKeeper(t, f.storePath)
	return f, l
}

func mustPlan(t *testing.T, l *Loop) []plannedApplication {
	t.Helper()
	plans, _, err := l.passPlans(context.Background(), l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	return plans
}

func fixtureWrite(t *testing.T, f refusalLoopFixture, change func(*store.Tx) error) {
	t.Helper()
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), change); err != nil {
		t.Fatal(err)
	}
}

func TestInputVersionSnapshotMatchesPerItemReads(t *testing.T) {
	ids := []string{"item-a", "item-b", "item-c", "item-d", "item-e"}
	f, _ := passFixture(t, ids...)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES
			('nullable-run',NULL,'lane-1','fixture','exited',5,5,99),
			('a-earlier-start','item-a','lane-1','fixture','exited',1,1,99),
			('a-earlier-seq','item-a','lane-1','fixture','exited',2,2,1),
			('a-earlier-rowid','item-a','lane-1','fixture','exited',2,2,2),
			('a-latest','item-a','lane-1','fixture','exited',2,2,2)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET express=1, roadmap_milestone='m1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria (item_id,criterion_id,text,state,claim_class) VALUES ('item-a','owner','review','open','owner-only')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`WITH RECURSIVE history(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM history WHERE n<2000)
			INSERT INTO items(item_id,title,state,seat,updated_at)
			SELECT 'history-'||n, 'History', 'in-queue', 'build', 1 FROM history`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id LIKE 'history-%'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at)
			SELECT 'run-'||item_id, item_id, 'lane-1', 'fixture', 'exited', 3, 3 FROM items WHERE state='landed'`)
		return err
	})
	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		legacy, err := readVersionFolds(r)
		if err != nil {
			return err
		}
		bulk, err := readVersionFoldsForItems(r, ids)
		if err != nil {
			return err
		}
		if len(bulk.inputs.items) != len(ids) || len(bulk.inputs.runs) != len(ids) {
			t.Fatalf("snapshot loaded %d items and %d run slots for %d decisions", len(bulk.inputs.items), len(bulk.inputs.runs), len(ids))
		}
		if latest := bulk.inputs.runs["item-a"].id.String; latest != "a-latest" {
			t.Fatalf("latest run = %s, want a-latest", latest)
		}
		if facts := bulk.inputs.items["item-a"].facts; !facts.Express || facts.RoadmapMilestone != "m1" || !bulk.inputs.ownerOwed["item-a"] {
			t.Fatalf("missing express, milestone or owner-only criterion: %+v", facts)
		}
		for _, id := range ids {
			d := Decision{ItemID: id, Action: ActionHold, Reason: ReasonNoLane}
			want, err := inputVersionFrom(r, d, legacy)
			if err != nil {
				return err
			}
			got, err := inputVersionFrom(r, d, bulk)
			if err != nil {
				return err
			}
			if got != want {
				t.Errorf("input version for %s changed\n got: %s\nwant: %s", id, got, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAPassDeclinesDispatchWhenItemRunOrLeaseChanges(t *testing.T) {
	for _, change := range []string{"item", "run", "lease"} {
		t.Run(change, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			plan := mustPlan(t, l)[0]
			fixtureWrite(t, f, func(tx *store.Tx) error {
				switch change {
				case "item":
					_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateBlocked, plan.decision.ItemID)
					return err
				case "run":
					return applyTerminal(tx, run.Record{RunID: "foreign", ItemID: plan.decision.ItemID, LaneID: plan.decision.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), ArtifactRefs: []run.ArtifactRef{}})
				case "lease":
					_, err := run.ClaimLease(context.Background(), tx, run.Request{RunID: "foreign", ItemID: plan.decision.ItemID, Backend: "fixture"}, plan.decision.LaneID, l.cfg.Now())
					return err
				}
				return nil
			})
			before := eventCount(t, f.storePath)
			ok, _, err := l.applyPlan(context.Background(), plan, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
			if err != nil || ok {
				t.Fatalf("stale %s applied: %v / %v", change, ok, err)
			}
			assertOnlyDispatchDecline(t, f.storePath, before, plan.decision, "item or lane state changed since planning")
			s := openFixture(t, f.storePath)
			defer s.Close()
			s.ReadTx(context.Background(), func(r *store.Reader) error {
				var n int
				if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches`).Scan(&n); err != nil {
					return err
				}
				if n != 0 {
					t.Errorf("stale application wrote %d decisions", n)
				}
				return nil
			})
			next := mustPlan(t, l)[0]
			if next.version == plan.version && next.decision.LaneID == plan.decision.LaneID && next.decision.Action == plan.decision.Action {
				t.Fatal("next pass did not re-read changed inputs")
			}
			if change != "lease" && next.decision.Action == ActionDispatch {
				t.Fatalf("next pass dispatched changed %s: %+v", change, next.decision)
			}
		})
	}
}

// A declined dispatch records why the drain refused the plan for `tillr why`.
// This observation must be the only event: it is not a dispatch or a lane claim.
func assertOnlyDispatchDecline(t *testing.T, path string, before int, d Decision, reason string) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	events, err := s.Events(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != before+1 {
		t.Fatalf("cancelled dispatch appended %d events, want exactly one %s", len(events)-before, dispatchDeclinedKind)
	}
	e := events[before]
	if e.Kind != dispatchDeclinedKind || e.ObjectType != "item" || e.ObjectID == nil || *e.ObjectID != d.ItemID {
		t.Fatalf("cancelled dispatch appended %+v, want %s for %s", e, dispatchDeclinedKind, d.ItemID)
	}
	var decline dispatchDecline
	if err := json.Unmarshal(e.Payload, &decline); err != nil {
		t.Fatal(err)
	}
	if decline.DecisionID != d.DecisionID || decline.LaneID != d.LaneID || decline.RunID != d.RunRequest.RunID || !holdReasonMatches(decline.Reason, reason) {
		t.Fatalf("decline payload %s, want decision %s, lane %s, run %s, reason %q", e.Payload, d.DecisionID, d.LaneID, d.RunRequest.RunID, reason)
	}
}

func eventCount(t *testing.T, path string) int {
	t.Helper()
	s := openFixture(t, path)
	defer s.Close()
	count := 0
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error { events, err := r.Events(0); count = len(events); return err }); err != nil {
		t.Fatal(err)
	}
	return count
}

func applyTerminal(tx *store.Tx, rec run.Record) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = run.Apply(context.Background(), tx, record.Envelope{RecordVersion: 1, Kind: run.RecordKind, ID: rec.RunID, CreatedAt: time.Now().UTC(), Payload: raw})
	return err
}

type persistentSteps struct {
	recordingSteps
	store       string
	started     chan struct{}
	release     chan struct{}
	gated       chan struct{}
	gateRelease chan struct{}
}

func (s *persistentSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	close(s.started)
	select {
	case <-s.release:
	case <-ctx.Done():
		return run.Record{}, "", ctx.Err()
	}
	dir := req.WorkingDir
	// The fixture request uses a relative working_dir. The runner, like run exec,
	// is given the lane's actual worktree through the test's explicit path.
	if err := os.WriteFile(filepath.Join(dir, "candidate.txt"), []byte("candidate\n"), 0o644); err != nil {
		return run.Record{}, "", err
	}
	// The graph executor reads the footer from the run's report.
	reportPath := filepath.Join(filepath.Dir(s.store), "reports", req.RunID+".md")
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o755); err != nil {
		return run.Record{}, "", err
	}
	if err := os.WriteFile(reportPath, []byte("Done.\nRESULT: done\n"), 0o644); err != nil {
		return run.Record{}, "", err
	}
	// Git's fixture helper is used by the test to commit before releasing the runner.
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: time.Now().UTC().Format(time.RFC3339), FinishedAt: time.Now().UTC().Format(time.RFC3339), ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}}
	st, err := store.Open(ctx, s.store, true)
	if err != nil {
		return rec, "", err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, "", err
}

func (s *persistentSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	if s.gated != nil {
		close(s.gated)
		select {
		case <-s.gateRelease:
		case <-ctx.Done():
			return GateOutcome{}, ctx.Err()
		}
	}
	return GateOutcome{Outcome: GatePassed}, nil
}

func drainOwned(t *testing.T, l *Loop, result *LoopResult) {
	t.Helper()
	for len(l.active) > 0 {
		c, ok := l.waitCompletion(hangGuard)
		if !ok {
			t.Fatalf("owned transition did not finish%s", ownedTransitionTimeoutDiagnostic())
		}
		if stop, err := l.takeCompletion(c, result); stop != "" || err != nil {
			t.Fatalf("completion %s / %v", stop, err)
		}
	}
}

func TestTheGateReclaimsItsLaneUntilItAnswers(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &persistentSteps{store: f.storePath, gated: make(chan struct{}), gateRelease: make(chan struct{})}
	l.cfg.Steps = steps
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths = '["candidate.txt"]', body_ref = ''`)
		return err
	})
	plan := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, _, err := l.applyPlan(context.Background(), plan, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch %v / %v", ok, err)
	}
	lane := l.lanePath("lane-1")
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "candidate.txt\n")
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), plan.decision.RunRequest.RunID, "", base)
	writeForkFile(t, filepath.Join(lane, "candidate.txt"), "candidate\n")
	runGit(t, lane, "add", "candidate.txt")
	runGit(t, lane, "commit", "-qm", "candidate")
	reportPath := filepath.Join(run.DurableDir(l.laneDirPath("lane-1"), plan.decision.RunRequest.RunID), "report.md")
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, reportPath, "Done.\nRESULT: done\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: plan.decision.RunRequest.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}})
	})
	var result LoopResult
	finished := make(chan laneOutcome, 1)
	go func() {
		stop, err := l.pass(context.Background(), &result)
		finished <- laneOutcome{stop: stop, err: err}
	}()
	select {
	case <-steps.gated:
	case <-time.After(hangGuard):
		close(steps.gateRelease)
		t.Fatal("gate did not start")
	}
	other := f.loop(t, &recordingSteps{}, &itemContentStager{})
	other.cfg.Policy.Backends = l.cfg.Policy.Backends
	other.cfg.Lanes = l.cfg.Lanes
	// The gate runs in this process under the real owner. The other pass is a
	// separate process, so it runs under a foreign owner that cannot see this
	// loop's in-memory examinations.
	owner := foreignOwner(t)
	other.cfg.CurrentLoopOwner = func() (*LoopOwner, error) { return &owner, nil }
	plans, leases, err := other.passPlans(context.Background(), other.cfg.Now())
	if err != nil {
		close(steps.gateRelease)
		t.Fatal(err)
	}
	if len(leases) != 1 || leases[0].LaneID != "lane-1" || leases[0].LeasedUntil != nil {
		t.Errorf("gate lost its lease: %+v", leases)
	}
	for _, p := range plans {
		if p.decision.Action != ActionHold {
			t.Errorf("another pass offered gate's lane: %+v", p.decision)
		}
	}
	close(steps.gateRelease)
	outcome := <-finished
	if outcome.err != nil || outcome.stop != "" {
		t.Fatalf("judge %s / %v", outcome.stop, outcome.err)
	}
	drainOwned(t, l, &result)
	plans = mustPlan(t, other)
	if plans[1].decision.Action != ActionDispatch || plans[1].decision.LaneID != "lane-1" {
		t.Fatalf("lane not offered after gate: %+v", plans[1].decision)
	}
}

func TestAReplacementLoopHonorsTheStoredBoundaryRefusal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	plan := mustPlan(t, l)[0]
	ok, _, err := l.applyPlan(context.Background(), plan, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch %v / %v", ok, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: plan.decision.RunRequest.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), ArtifactRefs: []run.ArtifactRef{}})
	})
	if err := l.recordBoundaryCheck(context.Background(), BoundaryScopeRun, "tick", runRefs([]Decision{plan.decision}), []string{l.lanePath("lane-1")}, []Violation{{Kind: "ref", Where: "refs/heads/rogue", Detail: "appeared"}}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	replacement := f.loop(t, &recordingSteps{}, &itemContentStager{})
	var result LoopResult
	stop, err := replacement.pass(context.Background(), &result)
	if err != nil || stop != StopQueueDrained || result.Candidates != 0 || planEntryFor(t, replacement, "item-a").decision.Reason != StopHostBoundaryViolation {
		t.Fatalf("recovery ignored boundary refusal: %+v / %s / %v", result, stop, err)
	}
}

func TestAReplacementLoopSettlesTheStoredOutcomeWithoutRedispatch(t *testing.T) {
	for _, commit := range []bool{true, false} {
		name := "with commit"
		if !commit {
			name = "no commit"
		}
		t.Run(name, func(t *testing.T) {
			f, original := passFixture(t, "item-a", "item-b")
			original.cfg.Lanes = []string{"lane-1"}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := run.EnsureLaneFree(tx, "lane-1"); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET allowed_paths = '["candidate.txt"]', body_ref = '', state = ? WHERE item_id = 'item-a'`, StateBlocked)
				return err
			})
			// Capture B's offer while the lane is free. A takes the checkout and
			// exits before B can apply; B's own inputs and lease view are unchanged.
			staleB := mustPlan(t, original)[1]
			if d := staleB.decision; d.ItemID != "item-b" || d.Action != ActionDispatch || d.LaneID != "lane-1" {
				t.Fatalf("B's original offer = %+v", d)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-a'`, StateInQueue)
				return err
			})
			plan := mustPlan(t, original)[0]
			if d := plan.decision; d.ItemID != "item-a" || d.Action != ActionDispatch || d.LaneID != "lane-1" {
				t.Fatalf("A's offer = %+v", d)
			}
			ctx := context.Background()
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			ok, _, err := original.applyPlan(ctx, plan, base, original.cfg.Now())
			if err != nil || !ok {
				t.Fatalf("dispatch A: %v / %v", ok, err)
			}
			lane := original.lanePath("lane-1")
			laneDir := original.laneDirPath("lane-1")
			runID := plan.decision.RunRequest.RunID
			writeForkFile(t, filepath.Join(laneDir, FenceFile), "candidate.txt\n")
			seedRunRecordFiles(t, f.root, laneDir, runID, "", base)
			if commit {
				writeForkFile(t, filepath.Join(lane, "candidate.txt"), runID+"\n")
				runGit(t, lane, "add", "candidate.txt")
				runGit(t, lane, "commit", "-qm", "A's candidate")
			}
			head := runGit(t, lane, "rev-parse", "HEAD")
			reportPath := filepath.Join(run.DurableDir(laneDir, runID), "report.md")
			if err := os.MkdirAll(filepath.Dir(reportPath), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, reportPath, "Done.\nRESULT: done\n")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				at := original.cfg.Now().Format(time.RFC3339)
				return applyTerminal(tx, run.Record{RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}})
			})

			steps := &recordingSteps{}
			replacement := f.loop(t, steps, &itemContentStager{})
			replacement.cfg.Lanes = original.cfg.Lanes
			replacement.cfg.Policy.Backends = original.cfg.Policy.Backends
			plans, leases, err := replacement.passPlans(ctx, replacement.cfg.Now())
			if err != nil || len(leases) != 0 {
				t.Fatalf("worker exit should free the lease: %+v / %v", leases, err)
			}
			if a, b := plans[0].decision, plans[1].decision; a.Action != ActionSettle || b.Action != ActionHold || b.Reason != ReasonNoLane {
				t.Errorf("replacement planned A=%s, B=%s/%s on %s; want settle A, hold B for no lane", a.Action, b.Action, b.Reason, b.LaneID)
			}
			if err := replacement.readStore(ctx, func(r *store.Reader) error {
				held, err := lanestate.HeldByLane(r)
				if err != nil {
					return err
				}
				if owner := held["lane-1"]; owner.ItemID != "item-a" || owner.RunID != runID {
					t.Errorf("checkout lost its pending owner: %+v", held)
				}
				why, err := Why(r, Pass{AvailableLanes: &replacement.cfg.Lanes, Now: replacement.cfg.Now().Format(time.RFC3339Nano)}, replacement.cfg.Policy, nil)
				if err != nil {
					return err
				}
				if why.Summary.LanesReserved != 1 || strings.Join(why.Summary.ReservedHolders, ",") != "item-a" {
					t.Errorf("why lost the settlement reservation: %s", why.Summary.String())
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before := eventCount(t, f.storePath)
			ok, _, err = replacement.applyPlan(ctx, staleB, base, replacement.cfg.Now())
			if err != nil || ok {
				t.Fatalf("stale offer for B applied: %v / %v", ok, err)
			}
			assertOnlyDispatchDecline(t, f.storePath, before, staleB.decision, "lane is held by item-a")

			var result LoopResult
			passAndDrain := func(step string) {
				t.Helper()
				stop, err := replacement.pass(ctx, &result)
				if err != nil || stop != "" {
					t.Fatalf("replacement %s pass: %s / %v", step, stop, err)
				}
				drainOwned(t, replacement, &result)
				if result.Dispatched != 0 {
					t.Fatalf("replacement dispatched before finishing A: %+v", result)
				}
			}
			// Leave the gate coordinator's claim unserviced until we have observed
			// the recorded candidate without a settlement or gate lease.
			replacement.mu.Lock()
			replacement.gateLand.Gate.Active = commit
			replacement.mu.Unlock()
			passAndDrain("settlement")
			replacement.mu.Lock()
			replacement.gateLand.Gate.Active = false
			replacement.mu.Unlock()
			if commit {
				if result.Landed != 0 {
					t.Fatalf("replacement landed before gate claim: %+v", result)
				}
				if err := replacement.readStore(ctx, func(r *store.Reader) error {
					var got string
					if err := r.QueryRow(`SELECT json_extract(payload, '$.head_sha') FROM events WHERE kind = ? AND object_id = ?`, candidateReadyKind, runID).Scan(&got); err != nil {
						return err
					}
					if got != head {
						t.Errorf("settled head %s, want A's head %s", got, head)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				plans, leases, err := replacement.passPlans(ctx, replacement.cfg.Now())
				if err != nil || len(leases) != 0 {
					t.Fatalf("pre-gate lease view: %+v / %v", leases, err)
				}
				if a, b := plans[0].decision, plans[1].decision; a.Action != ActionJudge || b.Action != ActionHold || b.Reason != ReasonNoLane {
					t.Fatalf("pre-gate plan A=%s, B=%s/%s on %s; want judge A, hold B for no lane", a.Action, b.Action, b.Reason, b.LaneID)
				}
				passAndDrain("judgment")
				if result.Candidates != 1 || result.Landed != 1 || result.Rejected != 0 {
					t.Fatalf("replacement did not judge A exactly once: %+v", result)
				}
				freshB := mustPlan(t, replacement)[1]
				if b := freshB.decision; b.Action != ActionDispatch || b.LaneID != "lane-1" {
					t.Fatalf("B did not get lane-1 after judgment: %+v", b)
				}
				ok, _, err := replacement.applyPlan(ctx, freshB, base, replacement.cfg.Now())
				if err != nil || !ok {
					t.Fatalf("B's fresh offer declined after release: %v / %v", ok, err)
				}
			} else {
				if result.Candidates != 0 || result.Landed != 0 || result.Rejected != 1 {
					t.Fatalf("no-commit outcome did not settle with one refusal: %+v", result)
				}
				// A is still first in the queue. Its retry can now take the checkout
				// that the preceding run reserved until its no-op was recorded.
				next := mustPlan(t, replacement)[0].decision
				if !isDispatch(next) || next.LaneID != "lane-1" || next.RunRequest.RunID == runID {
					t.Fatalf("no-commit exit did not release the lane for a new run: %+v", next)
				}
			}
		})
	}
}

// Called only at the existing timeout, before its assertion. This is diagnostic
// evidence of the actual blocked stage, not a longer completion deadline.
func seedRunRecordFiles(t *testing.T, root, laneDir, runID, sessionID, baseSHA string) {
	t.Helper()
	if sessionID == "" {
		sessionID = "11111111-1111-4111-8111-111111111111"
	}
	if laneDir != "" {
		if err := os.MkdirAll(laneDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), sessionID+"\n")
		if baseSHA != "" {
			writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), baseSHA+"\n")
			writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), baseSHA+"\n")
		}
	}
	if root != "" && runID != "" {
		runDir := RunDir(root, runID)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(runDir, SessionIDFile), sessionID+"\n")
		if baseSHA != "" {
			writeForkFile(t, filepath.Join(runDir, BaseSHAFile), baseSHA+"\n")
			writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), baseSHA+"\n")
		}
	}
}

func ownedTransitionTimeoutDiagnostic() string {
	return procguard.OwnedTransitionTimeoutDiagnostic()
}

func TestApplyPlanRecordedHonorsCanceledContext(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	d := pendingForTest(t, f, c.ItemID).Decision
	d.Action = ActionDispatch
	if d.RunRequest == nil {
		d.RunRequest = &run.Request{RunID: "run-canceled", ItemID: c.ItemID, LaneID: c.LaneID}
	}
	before := eventCount(t, f.storePath)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ok, _, err := l.applyPlanRecorded(ctx, plannedApplication{decision: d}, nil, l.cfg.Now(), new(string))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("applyPlanRecorded err = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), "recording dispatch decline") {
		t.Fatalf("canceled context still attempted recordDispatchDecline: %v", err)
	}
	if ok {
		t.Fatal("applyPlanRecorded returned ok=true on canceled context")
	}
	if after := eventCount(t, f.storePath); after != before {
		t.Fatalf("canceled context wrote %d events, want 0", after-before)
	}
}
