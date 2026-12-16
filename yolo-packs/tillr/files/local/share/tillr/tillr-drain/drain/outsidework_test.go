package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

type outsideWorkTestSteps struct {
	t         *testing.T
	storePath string
	laneRoot  string
	onRun     func(ctx context.Context, req run.Request, laneDir, target, base string) (run.Record, error)
	landed    []Candidate
}

func (s *outsideWorkTestSteps) Sync(context.Context) (SyncOutcome, error) { return SyncOutcome{}, nil }
func (s *outsideWorkTestSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	st, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return GateOutcome{}, err
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE item_criteria SET state='done' WHERE item_id=?`, c.ItemID)
		return err
	}); err != nil {
		return GateOutcome{}, err
	}
	return GateOutcome{Outcome: GatePassed}, nil
}
func (s *outsideWorkTestSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	s.landed = append(s.landed, c)
	st, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return LandOutcome{}, err
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, c.ItemID, c.RunID, c.HeadSHA, 1)
	}); err != nil {
		return LandOutcome{}, err
	}
	return LandOutcome{Result: "landed", TrunkAfter: c.HeadSHA}, nil
}
func (s *outsideWorkTestSteps) Verdict(context.Context, Candidate, string) error { return nil }
func (s *outsideWorkTestSteps) ItemState(ctx context.Context, id, _, state string, waiting ...item.WaitingOn) error {
	st, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, id, state, time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), waiting...)
		return err
	})
}
func (s *outsideWorkTestSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	laneDir := filepath.Join(s.laneRoot, req.LaneID)
	target := filepath.Join(laneDir, WorktreeDir)
	var base string
	if rawBase, err := os.ReadFile(filepath.Join(laneDir, BaseSHAFile)); err == nil {
		base = strings.TrimSpace(string(rawBase))
	} else if req.Seat != item.SeatTriage {
		return run.Record{}, "", err
	}
	rec, err := s.onRun(ctx, req, laneDir, target, base)
	if err != nil {
		return rec, "", err
	}
	st, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return run.Record{}, "", err
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) }); err != nil {
		return run.Record{}, "", err
	}
	var report string
	for _, ref := range rec.ArtifactRefs {
		if ref.Kind == "report" {
			if raw, rerr := os.ReadFile(ref.Ref); rerr == nil {
				report = string(raw)
			}
			break
		}
	}
	return rec, report, nil
}

func setupOutsideWorkLoopFixture(t *testing.T, lanes []string, steps *outsideWorkTestSteps, itemIDs ...string) (refusalLoopFixture, *Loop) {
	t.Helper()
	f := newRefusalLoopFixture(t, itemIDs...)
	steps.t = t
	steps.storePath = f.storePath
	steps.laneRoot = f.laneRoot

	// Enable [outside_work] limits so filing works without hitting the ow1 0 fallback.
	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[outside_work]\nmax_per_run = 5\nmax_open = 10\nmax_block_chain_depth = 3\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-m", "configure outside_work")

	backends := filepath.Join("..", "..", "tillr-run", "backends")
	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join(backends, "brief-template.md")}
	l := f.loop(t, steps, stager)
	l.cfg.Lanes = lanes
	l.cfg.ItemWorktrees = true
	l.cfg.Report = os.Stderr
	declareWorkerResumeFixture(t, l)
	l.cfg.PostLanding.OutsideWork = settings.OutsideWorkSettings{
		MaxPerRun:             5,
		MaxPerRunSet:          true,
		MaxOpen:               10,
		MaxOpenSet:            true,
		MaxBlockChainDepth:    3,
		MaxBlockChainDepthSet: true,
	}
	l.endingCapabilities = map[string]string{"fixture": run.EndingCallSuspends}
	return f, l
}

func TestOutsideWorkTriageDispatchScope(t *testing.T) {
	ctx := context.Background()
	var runs int
	steps := &outsideWorkTestSteps{}
	steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
		runs++
		code := 0
		return run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, Seat: req.Seat, State: run.StateExited, ExitCode: &code}, nil
	}

	f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-alpha")
	pol := *l.currentPolicy()
	pol.Seats = map[string]string{item.SeatBuild: "fixture", item.SeatTriage: "fixture"}
	pol.ReadOnlySeats = []string{item.SeatTriage}
	pol.Escalate = map[string][]string{item.SeatTriage: {}}
	l.cfg.Policy = &pol
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-alpha'`, StateLanded); err != nil {
			return err
		}
		_, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: "item-alpha",
			SourceRunID:  "run-alpha-1",
			At:           time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
			Entries:      []item.OutsideWorkEntry{{Title: "Scope defect", Words: "Outside-work defect details."}},
		})
		return err
	})

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	l.dispatchOutsideWorkTriage(ctx)
	l.triageWG.Wait()
	if runs != 0 {
		t.Fatalf("outside-work triage ran under request-only scope: %d runs", runs)
	}

	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest, definition.IntakeSourceAlertTriage}, "whale", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	l.dispatchOutsideWorkTriage(ctx)
	l.triageWG.Wait()
	if runs != 1 {
		t.Fatalf("outside-work triage runs after alert-triage is admitted = %d, want 1", runs)
	}
}

func TestOutsideWorkTriageRoadmapFocusDispatchScope(t *testing.T) {
	ctx := context.Background()
	var runs int
	steps := &outsideWorkTestSteps{}
	steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
		runs++
		code := 0
		return run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, Seat: req.Seat, State: run.StateExited, ExitCode: &code}, nil
	}

	f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-alpha")
	pol := *l.currentPolicy()
	pol.Seats = map[string]string{item.SeatBuild: "fixture", item.SeatTriage: "fixture"}
	pol.ReadOnlySeats = []string{item.SeatTriage}
	pol.Escalate = map[string][]string{item.SeatTriage: {}}
	l.cfg.Policy = &pol
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-alpha'`, StateLanded); err != nil {
			return err
		}
		_, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: "item-alpha",
			SourceRunID:  "run-alpha-1",
			At:           time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
			Entries:      []item.OutsideWorkEntry{{Title: "Scope defect", Words: "Outside-work defect details."}},
		})
		return err
	})

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchRoadmapFocus, []string{"docs/a/roadmap.md", "docs/b/roadmap.md"}, "whale", now, false); err != nil {
		t.Fatal(err)
	}
	l.dispatchOutsideWorkTriage(ctx)
	l.triageWG.Wait()
	if runs != 0 {
		t.Fatalf("outside-work triage ran under roadmap focus without alert-triage admitted: %d runs", runs)
	}

	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest, definition.IntakeSourceAlertTriage}, "whale", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	l.dispatchOutsideWorkTriage(ctx)
	l.triageWG.Wait()
	if runs != 1 {
		t.Fatalf("outside-work triage runs after alert-triage is admitted = %d, want 1", runs)
	}
}

func TestMidRunSurfaceContinueAnswersInTurnWithoutEndingSession(t *testing.T) {
	ctx := context.Background()
	var seenAnswers []landingAnswer
	segment := 0
	steps := &outsideWorkTestSteps{}
	steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
		t.Logf("onRun segment=%d runID=%s laneID=%s cmd=%v backend=%s", segment+1, req.RunID, req.LaneID, req.Command, req.Backend)
		segment++
		durable := run.DurableDir(laneDir, req.RunID)
		_ = os.MkdirAll(durable, 0o755)
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
		code := 0
		if segment == 1 {
			offer := landingOffer{
				CallID: "call-sw-1",
				Tool:   "surface_work",
				Base:   base,
				SurfaceWork: &item.OutsideWorkEntry{
					Title:    "Unrelated parser bug",
					Words:    "Parser drops trailing comments in config.go.",
					CauseKey: "config:trailing-comments",
					Mode:     item.OutsideWorkModeContinue,
				},
			}
			if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
				return run.Record{}, err
			}
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
				State:     run.StateExited,
				ExitCode:  &code,
				StartedAt: "2026-12-02T12:00:00Z", FinishedAt: "2026-12-02T12:00:01Z",
			}, nil
		}
		// Second segment: read landing-answer.json, verify kind=="surfaced", then commit and offer land.
		rawAns, err := os.ReadFile(filepath.Join(durable, landingAnswerFile))
		if err != nil {
			return run.Record{}, err
		}
		var ans landingAnswer
		if err := json.Unmarshal(rawAns, &ans); err != nil {
			return run.Record{}, err
		}
		seenAnswers = append(seenAnswers, ans)
		_ = os.Remove(filepath.Join(durable, landingAnswerFile))
		_ = os.MkdirAll(filepath.Join(target, "tools", "item-a"), 0o755)
		writeForkFile(t, filepath.Join(target, "tools", "item-a", "work.txt"), "done\n")
		runGit(t, target, "add", "tools/item-a/work.txt")
		runGit(t, target, "commit", "-m", "implement item-a")
		head := runGit(t, target, "rev-parse", "HEAD")
		offer := landingOffer{
			CallID: "call-land-1",
			Tool:   "land",
			Base:   base,
			Commit: head,
		}
		if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
			return run.Record{}, err
		}
		return run.Record{
			RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
			State: run.StateExited, ExitCode: &code,
			StartedAt: "2026-12-02T12:00:02Z", FinishedAt: "2026-12-02T12:00:03Z",
		}, nil
	}

	f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-a")
	if _, err := l.pass(ctx, &LoopResult{}); err != nil {
		t.Fatalf("pass: %v", err)
	}
	drainActiveRuns(t, l, &LoopResult{})
	if segment != 2 {
		fixtureRead(t, f, func(r *store.Reader) error {
			rows, _ := r.Query(`SELECT kind, object_type, object_id, payload FROM events ORDER BY seq`)
			for rows.Next() {
				var k, ot, oid, p string
				_ = rows.Scan(&k, &ot, &oid, &p)
				t.Logf("event: %s %s %s %s", k, ot, oid, p)
			}
			rows.Close()
			return nil
		})
		t.Fatalf("segments = %d, want 2 (resumed in-turn)", segment)
	}
	if len(seenAnswers) != 1 || seenAnswers[0].Kind != "surfaced" || seenAnswers[0].Disposition != item.OutsideWorkDispositionPendingTriage || seenAnswers[0].TargetItemID != "" {
		t.Fatalf("seenAnswers = %+v, want kind=surfaced disposition=pending-triage target_item_id=empty", seenAnswers)
	}
	var landOffers int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ? AND object_type = 'call' AND json_extract(payload, '$.tool') = 'land' AND json_extract(payload, '$.item_id') = 'item-a'`, callOffered).Scan(&landOffers)
	})
	if landOffers != 1 && len(steps.landed) != 1 {
		t.Fatalf("expected item-a to submit land call after mid-run surface_work, landOffers=%d landed=%+v", landOffers, steps.landed)
	}
	var faults int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, itemFaultKind).Scan(&faults)
	})
	if faults != 0 {
		t.Fatalf("faults = %d, want 0", faults)
	}
}

func TestTwoWorkersSelfBlockingOnSamePrerequisiteShareOneBlockerAndAutoResume(t *testing.T) {
	ctx := context.Background()
	var runAlphaID string
	steps := &outsideWorkTestSteps{}
	steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
		if req.ItemID == "item-alpha" {
			runAlphaID = req.RunID
		}
		durable := run.DurableDir(laneDir, req.RunID)
		_ = os.MkdirAll(durable, 0o755)
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "22222222-2222-4222-8222-222222222222\n")
		if req.ItemID == "item-alpha" {
			// Leave uncommitted partial progress in item-alpha's lane.
			writeForkFile(t, filepath.Join(target, "partial.txt"), "wip from alpha\n")
		}
		offer := landingOffer{
			CallID: "call-sw-" + req.ItemID,
			Tool:   "surface_work",
			Base:   base,
			SurfaceWork: &item.OutsideWorkEntry{
				Title:       "Broken shared test helper",
				Words:       "Helper crashes on empty input across both lanes.",
				CauseKey:    "helper:empty-input-crash",
				Mode:        item.OutsideWorkModeBlock,
				BlockReason: "Shared helper crashes before tests can run",
			},
		}
		if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
			return run.Record{}, err
		}
		code := 0
		return run.Record{
			RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
			State:     run.StateExited,
			ExitCode:  &code,
			EndCause:  run.EndNormalExit,
			StartedAt: "2026-12-02T12:00:00Z", FinishedAt: "2026-12-02T12:00:01Z",
		}, nil
	}

	f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1", "lane-2"}, steps, "item-alpha", "item-bravo")
	if _, err := l.pass(ctx, &LoopResult{}); err != nil {
		t.Fatalf("pass: %v", err)
	}
	drainActiveRuns(t, l, &LoopResult{})

	var prereqID string
	var alphaFollowups, bravoFollowups []item.OutsideWorkRecord
	var faults int
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		alphaFollowups, err = item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-alpha"})
		if err != nil {
			return err
		}
		bravoFollowups, err = item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-bravo"})
		if err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, itemFaultKind).Scan(&faults)
	})
	if faults != 0 {
		t.Fatalf("faults = %d, want 0", faults)
	}
	if len(alphaFollowups) != 1 || len(bravoFollowups) != 1 {
		t.Fatalf("followups alpha=%d bravo=%d, want 1 and 1", len(alphaFollowups), len(bravoFollowups))
	}
	prereqID = alphaFollowups[0].TargetItemID
	if prereqID == "" || bravoFollowups[0].TargetItemID != prereqID {
		t.Fatalf("targets alpha=%q bravo=%q, want same non-empty prereqID", prereqID, bravoFollowups[0].TargetItemID)
	}
	if alphaFollowups[0].SavedRef != "refs/tillr/ended/"+runAlphaID {
		t.Fatalf("alpha saved_ref = %q, want refs/tillr/ended/%s", alphaFollowups[0].SavedRef, runAlphaID)
	}

	// Verify Why projects both self-blocked items.
	var whyAns WhyAnswer
	fixtureRead(t, f, func(r *store.Reader) error {
		var werr error
		whyAns, werr = Why(r, Pass{}, nil, nil)
		return werr
	})
	foundAlpha, foundBravo := false, false
	for _, row := range whyAns.Rows {
		if row.ItemID == "item-alpha" {
			foundAlpha = true
			if row.State != StateBlocked || row.Mover != prereqID || !strings.Contains(row.Why, "waiting on "+prereqID) {
				t.Fatalf("why alpha = %+v", row)
			}
		}
		if row.ItemID == "item-bravo" {
			foundBravo = true
			if row.State != StateBlocked || row.Mover != prereqID {
				t.Fatalf("why bravo = %+v", row)
			}
		}
	}
	if !foundAlpha || !foundBravo {
		t.Fatalf("why rows missing alpha/bravo: %+v", whyAns.Rows)
	}

	// Simulate prereqID landing, then releaseTrunkAcquittals should auto-resume both item-alpha and item-bravo.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, prereqID)
		return err
	})
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatalf("releaseTrunkAcquittals: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		for _, id := range []string{"item-alpha", "item-bravo"} {
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state); err != nil {
				return err
			}
			if state != StateInQueue {
				t.Fatalf("%s state after prereq landed = %q, want %q", id, state, StateInQueue)
			}
			var edgeCount int
			if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id = ? AND blocked_by = ?`, id, prereqID).Scan(&edgeCount); err != nil {
				return err
			}
			if edgeCount != 0 {
				t.Fatalf("%s still has blocked_by edge to %s", id, prereqID)
			}
		}
		return nil
	})

	// OQ-OW4: staging the resumed run on a clean checkout of updated main appends saved_ref + read-only
	// inspection commands to {{FACTS}} when the snapshot ref exists, and omits the note when absent.
	resumedRunID := "run-item-alpha-a2"
	resumedSpec := StageSpec{
		ItemID:     "item-alpha",
		LaneID:     "lane-1",
		RunID:      resumedRunID,
		BaseSHA:    runGit(t, f.root, "rev-parse", "HEAD"),
		WorkingDir: WorktreeDir,
	}
	if err := l.cfg.Stage.Stage(ctx, resumedSpec); err != nil {
		t.Fatalf("Stage(resumed with saved_ref): %v", err)
	}
	briefWithRef, err := os.ReadFile(filepath.Join(l.cfg.LaneRoot, "lane-1", "brief.md"))
	if err != nil {
		t.Fatalf("read brief.md: %v", err)
	}
	wantRef := "refs/tillr/ended/" + runAlphaID
	wantMarker := "Earlier partial work from before self-blocking on " + prereqID
	if !strings.Contains(string(briefWithRef), wantMarker) ||
		!strings.Contains(string(briefWithRef), wantRef) ||
		!strings.Contains(string(briefWithRef), "git show --stat "+wantRef) ||
		!strings.Contains(string(briefWithRef), "git diff ") {
		t.Fatalf("resumed brief missing saved_ref %s or inspection commands:\n%s", wantRef, briefWithRef)
	}

	// When the snapshot ref is absent, staging omits the note cleanly.
	runGit(t, f.root, "update-ref", "-d", wantRef)
	resumedSpec.RunID = "run-item-alpha-a3"
	if err := l.cfg.Stage.Stage(ctx, resumedSpec); err != nil {
		t.Fatalf("Stage(resumed without saved_ref): %v", err)
	}
	briefWithoutRef, err := os.ReadFile(filepath.Join(l.cfg.LaneRoot, "lane-1", "brief.md"))
	if err != nil {
		t.Fatalf("read brief.md after ref delete: %v", err)
	}
	if strings.Contains(string(briefWithoutRef), wantMarker) {
		t.Fatalf("resumed brief unexpectedly included saved_ref note after ref delete:\n%s", briefWithoutRef)
	}
}

func TestSurfaceBlockRejectsTransitiveCycleAndChainDepthWithoutParking(t *testing.T) {
	ctx := context.Background()
	var seenAnswers []landingAnswer
	segment := 0
	steps := &outsideWorkTestSteps{}
	steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
		segment++
		durable := run.DurableDir(laneDir, req.RunID)
		_ = os.MkdirAll(durable, 0o755)
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "33333333-3333-4333-8333-333333333333\n")
		code := 0
		if segment == 1 {
			offer := landingOffer{
				CallID: "call-sw-cycle",
				Tool:   "surface_work",
				Base:   base,
				SurfaceWork: &item.OutsideWorkEntry{
					Title: "the item item-b",
					Words: "Try to block on item-b which transitively depends on item-a.",
					Mode:  item.OutsideWorkModeBlock,
				},
			}
			if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
				return run.Record{}, err
			}
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
				State:     run.StateExited,
				ExitCode:  &code,
				StartedAt: "2026-12-02T12:00:00Z", FinishedAt: "2026-12-02T12:00:01Z",
			}, nil
		}
		rawAns, err := os.ReadFile(filepath.Join(durable, landingAnswerFile))
		if err != nil {
			return run.Record{}, err
		}
		var ans landingAnswer
		if err := json.Unmarshal(rawAns, &ans); err != nil {
			return run.Record{}, err
		}
		seenAnswers = append(seenAnswers, ans)
		_ = os.Remove(filepath.Join(durable, landingAnswerFile))
		writeForkFile(t, filepath.Join(target, "work.txt"), "resolved\n")
		runGit(t, target, "add", "work.txt")
		runGit(t, target, "commit", "-m", "finish item-a")
		head := runGit(t, target, "rev-parse", "HEAD")
		offer := landingOffer{CallID: "call-land-cycle", Tool: "land", Base: base, Commit: head}
		if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
			return run.Record{}, err
		}
		return run.Record{
			RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
			State: run.StateExited, ExitCode: &code,
			StartedAt: "2026-12-02T12:00:02Z", FinishedAt: "2026-12-02T12:00:03Z",
		}, nil
	}

	f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-a", "item-b")
	// Wire item-b -> blocked_by item-a.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES('item-b', 'item-a', 'blocked_by')`)
		return err
	})
	if _, err := l.pass(ctx, &LoopResult{}); err != nil {
		t.Fatalf("pass: %v", err)
	}
	drainActiveRuns(t, l, &LoopResult{})
	if len(seenAnswers) != 1 || seenAnswers[0].Kind != "refused" || !strings.Contains(seenAnswers[0].Text, "cycle") {
		t.Fatalf("seenAnswers = %+v, want kind=refused naming cycle", seenAnswers)
	}
	var refusedEvents int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, item.OutsideWorkBlockRefusedKind).Scan(&refusedEvents)
	})
	if refusedEvents != 1 {
		t.Fatalf("block-refused events = %d, want 1", refusedEvents)
	}
}

func TestDrainSettlesConcurrentWorkerOutsideWorkIntoOneItem(t *testing.T) {
	ctx := context.Background()
	steps := &outsideWorkTestSteps{}
	steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
		durable := run.DurableDir(laneDir, req.RunID)
		_ = os.MkdirAll(durable, 0o755)
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "44444444-4444-4444-8444-444444444444\n")
		writeForkFile(t, filepath.Join(target, req.ItemID+".txt"), "done\n")
		runGit(t, target, "add", req.ItemID+".txt")
		runGit(t, target, "commit", "-m", "finish "+req.ItemID)
		head := runGit(t, target, "rev-parse", "HEAD")
		code := 0
		if req.ItemID == "item-alpha" {
			offer := landingOffer{
				CallID: "call-land-alpha",
				Tool:   "land",
				Base:   base,
				Commit: head,
				OutsideWork: []item.OutsideWorkEntry{{
					Title:    "Concurrent defect in shared module",
					Words:    "Observed in alpha run.",
					CauseKey: "shared:concurrent-defect",
				}},
			}
			if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
				return run.Record{}, err
			}
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
				State: run.StateExited, ExitCode: &code,
				StartedAt: "2026-12-02T12:00:00Z", FinishedAt: "2026-12-02T12:00:01Z",
			}, nil
		}
		// item-bravo uses footer OUTSIDE-WORK: above RESULT: done.
		reportPath := filepath.Join(durable, "report.md")
		writeForkFile(t, reportPath, "OUTSIDE-WORK:\n"+`[{"title":"Concurrent defect in shared module","words":"Observed in bravo run.","cause_key":"shared:concurrent-defect"}]`+"\nRESULT: done\n")
		return run.Record{
			RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
			State: run.StateExited, ExitCode: &code,
			StartedAt: "2026-12-02T12:00:00Z", FinishedAt: "2026-12-02T12:00:01Z",
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
		}, nil
	}

	f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1", "lane-2"}, steps, "item-alpha", "item-bravo")
	if _, err := l.pass(ctx, &LoopResult{}); err != nil {
		t.Fatalf("pass: %v", err)
	}
	drainActiveRuns(t, l, &LoopResult{})

	var all []item.OutsideWorkRecord
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		all, err = item.ListOutsideWork(r, item.OutsideWorkFilter{})
		return err
	})
	if len(all) != 2 {
		t.Fatalf("len(ListOutsideWork) = %d, want 2", len(all))
	}
	for _, rec := range all {
		if rec.Disposition != item.OutsideWorkDispositionPendingTriage || rec.TargetItemID != "" {
			t.Fatalf("expected pending-triage before post-completion triage, got %+v", rec)
		}
	}
}

func TestOutsideWorkSettingsReloadAndRuntimeConfig(t *testing.T) {
	ctx := context.Background()
	steps := &outsideWorkTestSteps{}
	f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-a")

	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[outside_work]\nmax_per_run = 4\nmax_open = 9\nmax_block_chain_depth = 6\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-m", "update outside_work settings")
	tip := runGit(t, f.root, "rev-parse", "HEAD")

	l.reloadSettingsOnLanding(ctx, tip)
	got := l.outsideWorkSettings()
	if got.MaxPerRun != 4 || got.MaxOpen != 9 || got.MaxBlockChainDepth != 6 {
		t.Fatalf("after reload: %+v, want (4, 9, 6)", got)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at INTEGER NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_runtime_config(key, value_json, source, updated_at, updated_by) VALUES('outside_work', '{"max_per_run":11,"max_block_chain_depth":2}', 'operator', 1000, 'owner')`)
		return err
	})
	overridden, err := outsideWorkSettingsForStore(ctx, f.storePath, got)
	if err != nil {
		t.Fatalf("outsideWorkSettingsForStore: %v", err)
	}
	if overridden.MaxPerRun != 11 || overridden.MaxOpen != 9 || overridden.MaxBlockChainDepth != 2 {
		t.Fatalf("after runtime override: %+v, want (11, 9, 2)", overridden)
	}
}

func TestPostCompletionOutsideWorkBatchesToTriageAgent(t *testing.T) {
	ctx := context.Background()

	t.Run("batches_after_completion_and_settles_into_triage_queue", func(t *testing.T) {
		var triageRuns []run.Request
		steps := &outsideWorkTestSteps{}
		steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
			durable := run.DurableDir(laneDir, req.RunID)
			_ = os.MkdirAll(durable, 0o755)
			code := 0
			if req.Seat == item.SeatTriage {
				triageRuns = append(triageRuns, req)
				// Read all pending-triage link IDs from the brief or DB via item.ListOutsideWork.
				// The brief includes the followup_link_ids; we also test JSON output in durableDir.
				briefRaw, err := os.ReadFile(filepath.Join(laneDir, "brief.md"))
				if err != nil {
					return run.Record{}, err
				}
				var linkIDs []string
				for _, line := range strings.Split(string(briefRaw), "\n") {
					if strings.HasPrefix(line, "### fup-") {
						linkIDs = append(linkIDs, strings.TrimPrefix(line, "### "))
					}
				}
				if len(linkIDs) != 4 {
					return run.Record{}, fmt.Errorf("expected 4 pending-triage rows in brief, got %v", linkIDs)
				}
				out := map[string]any{
					"decisions": []map[string]any{
						{
							"action":            "file",
							"followup_link_ids": []string{linkIDs[0], linkIDs[1]},
							"title":             "Deduplicated parser bug",
							"queue":             "not-started",
							"reason":            "Two workers reported the same parser bug",
						},
						{
							"action":            "attach",
							"followup_link_ids": []string{linkIDs[2]},
							"target_item_id":    "item-open",
							"reason":            "Already tracked by item-open",
						},
						{
							"action":            "dismiss",
							"followup_link_ids": []string{linkIDs[3]},
							"reason":            "Transient noise",
						},
					},
				}
				rawOut, _ := json.Marshal(out)
				writeForkFile(t, filepath.Join(durable, "outside-work-triage.json"), string(rawOut))
				return run.Record{
					RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, Seat: req.Seat,
					State: run.StateExited, ExitCode: &code,
					StartedAt: "2026-12-02T12:00:05Z", FinishedAt: "2026-12-02T12:00:06Z",
				}, nil
			}

			// Worker run for item-alpha emits 4 mode=continue entries (>3, uncapped) and lands.
			writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "55555555-5555-4555-8555-555555555555\n")
			writeForkFile(t, filepath.Join(target, "alpha.txt"), "alpha\n")
			runGit(t, target, "add", "alpha.txt")
			runGit(t, target, "commit", "-m", "finish alpha")
			head := runGit(t, target, "rev-parse", "HEAD")
			offer := landingOffer{
				CallID: "call-land-alpha",
				Tool:   "land",
				Base:   base,
				Commit: head,
				OutsideWork: []item.OutsideWorkEntry{
					{Title: "Parser bug A", Words: "Parser bug details A.", CauseKey: "parser:bug-a"},
					{Title: "Parser bug B", Words: "Parser bug details B.", CauseKey: "parser:bug-b"},
					{Title: "Matches open item", Words: "Open item details.", CauseKey: "open:match"},
					{Title: "Noisy warning", Words: "Harmless log noise.", CauseKey: "noise:warn"},
				},
			}
			if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
				return run.Record{}, err
			}
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
				State: run.StateExited, ExitCode: &code,
				StartedAt: "2026-12-02T12:00:00Z", FinishedAt: "2026-12-02T12:00:01Z",
			}, nil
		}

		f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-alpha", "item-open")
		pol := *l.currentPolicy()
		pol.Seats = map[string]string{
			item.SeatBuild:  "fixture",
			item.SeatTriage: "fixture",
		}
		pol.ReadOnlySeats = []string{item.SeatTriage}
		pol.Escalate = map[string][]string{item.SeatTriage: {}}
		l.cfg.Policy = &pol

		// Record 4 mode=continue entries (>3, uncapped) while item-alpha is still open.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'not-started' WHERE item_id = 'item-open'`); err != nil {
				return err
			}
			res, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-alpha",
				SourceRunID:  "run-alpha-1",
				At:           time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
				Entries: []item.OutsideWorkEntry{
					{Title: "Parser bug A", Words: "Parser bug details A.", CauseKey: "parser:bug-a"},
					{Title: "Parser bug B", Words: "Parser bug details B.", CauseKey: "parser:bug-b"},
					{Title: "Matches open item", Words: "Open item details.", CauseKey: "open:match"},
					{Title: "Noisy warning", Words: "Harmless log noise.", CauseKey: "noise:warn"},
				},
			})
			if err != nil {
				return err
			}
			if res.PendingTriage != 4 {
				return fmt.Errorf("PendingTriage = %d, want 4", res.PendingTriage)
			}
			return nil
		})

		// While item-alpha is still open, dispatchOutsideWorkTriage must NOT dispatch.
		l.dispatchOutsideWorkTriage(ctx)
		l.triageWG.Wait()
		if len(triageRuns) != 0 {
			t.Fatalf("triageRuns while item-alpha open = %d, want 0", len(triageRuns))
		}

		// Verify all 4 rows are pending-triage before item-alpha finishes.
		var before []item.OutsideWorkRecord
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			before, err = item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-alpha"})
			return err
		})
		if len(before) != 4 {
			t.Fatalf("before triage len = %d, want 4", len(before))
		}
		for _, rec := range before {
			if rec.Disposition != item.OutsideWorkDispositionPendingTriage {
				t.Fatalf("before triage disposition = %q, want pending-triage", rec.Disposition)
			}
		}

		// Finish item-alpha (landed), then dispatch post-completion outside-work triage.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-alpha'`, StateLanded)
			return err
		})
		l.dispatchOutsideWorkTriage(ctx)
		l.triageWG.Wait()

		if len(triageRuns) != 1 {
			t.Fatalf("triageRuns = %d, want 1 batch run", len(triageRuns))
		}
		if triageRuns[0].Seat != item.SeatTriage || !strings.HasPrefix(triageRuns[0].LaneID, "triage-") {
			t.Fatalf("triage run = %+v, want seat=triage and triage- slot", triageRuns[0])
		}

		var after []item.OutsideWorkRecord
		var faults int
		var filedState string
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			after, err = item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-alpha"})
			if err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, itemFaultKind).Scan(&faults); err != nil {
				return err
			}
			for _, rec := range after {
				if rec.Disposition == item.OutsideWorkDispositionFiled && rec.TargetItemID != "" {
					return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, rec.TargetItemID).Scan(&filedState)
				}
			}
			return nil
		})
		if faults != 0 {
			t.Fatalf("faults = %d, want 0", faults)
		}
		if filedState != "not-started" {
			fixtureRead(t, f, func(r *store.Reader) error {
				rows, _ := r.Query(`SELECT kind, payload FROM events WHERE kind = ?`, item.OutsideWorkTriageFailedKind)
				for rows.Next() {
					var k, p string
					_ = rows.Scan(&k, &p)
					t.Logf("triage-failed event: %s %s", k, p)
				}
				rows.Close()
				return nil
			})
			t.Fatalf("filedState = %q, want not-started (triage queue); after=%+v", filedState, after)
		}
		if after[0].Disposition != item.OutsideWorkDispositionFiled ||
			after[1].Disposition != item.OutsideWorkDispositionDeduplicated ||
			after[1].TargetItemID != after[0].TargetItemID ||
			after[2].Disposition != item.OutsideWorkDispositionDeduplicated ||
			after[2].TargetItemID != "item-open" ||
			after[3].Disposition != item.OutsideWorkDispositionDismissed {
			t.Fatalf("unexpected settled dispositions: %+v", after)
		}
		for _, rec := range after {
			if rec.TriageRunID != "" {
				t.Fatalf("expected triage_run_id cleared after settlement, got %+v", rec)
			}
		}
	})

	t.Run("triage_failure_and_missing_backend_clear_claim_without_dropping_rows", func(t *testing.T) {
		steps := &outsideWorkTestSteps{}
		steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
			code := 1
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, Seat: req.Seat,
				State: run.StateExited, ExitCode: &code,
				StartedAt: "2026-12-02T12:00:05Z", FinishedAt: "2026-12-02T12:00:06Z",
			}, nil
		}

		f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-alpha")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-alpha'`, StateLanded); err != nil {
				return err
			}
			_, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-alpha",
				SourceRunID:  "run-alpha-1",
				At:           time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
				Entries: []item.OutsideWorkEntry{{
					Title: "Pending defect",
					Words: "Details of pending defect.",
				}},
			})
			return err
		})

		// Case 1: missing SeatTriage backend -> emits item.outside-work-triage-failed without dropping row.
		l.dispatchOutsideWorkTriage(ctx)
		var failedEvents int
		var recs []item.OutsideWorkRecord
		fixtureRead(t, f, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, item.OutsideWorkTriageFailedKind).Scan(&failedEvents); err != nil {
				return err
			}
			var err error
			recs, err = item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-alpha"})
			return err
		})
		if failedEvents != 1 || len(recs) != 1 || recs[0].Disposition != item.OutsideWorkDispositionPendingTriage || recs[0].TriageRunID != "" {
			t.Fatalf("missing backend: failedEvents=%d recs=%+v", failedEvents, recs)
		}

		// Case 2: SeatTriage run fails -> clears triage_run_id, preserves row, increments triage-failed, 0 faults.
		pol := *l.currentPolicy()
		pol.Seats = map[string]string{
			item.SeatBuild:  "fixture",
			item.SeatTriage: "fixture",
		}
		pol.ReadOnlySeats = []string{item.SeatTriage}
		pol.Escalate = map[string][]string{item.SeatTriage: {}}
		l.cfg.Policy = &pol

		l.dispatchOutsideWorkTriage(ctx)
		l.triageWG.Wait()

		var faults int
		fixtureRead(t, f, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, item.OutsideWorkTriageFailedKind).Scan(&failedEvents); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, itemFaultKind).Scan(&faults); err != nil {
				return err
			}
			var err error
			recs, err = item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-alpha"})
			return err
		})
		if failedEvents != 2 || faults != 0 || len(recs) != 1 || recs[0].Disposition != item.OutsideWorkDispositionPendingTriage || recs[0].TriageRunID != "" {
			t.Fatalf("failed triage run: failedEvents=%d faults=%d recs=%+v", failedEvents, faults, recs)
		}
	})
}

func TestOutsideWorkPolicySeatsAndInvalidSeatsInDrain(t *testing.T) {
	ctx := context.Background()

	t.Run("accepts configured edit seat in outside_work on land", func(t *testing.T) {
		steps := &outsideWorkTestSteps{}
		steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
			durable := run.DurableDir(laneDir, req.RunID)
			_ = os.MkdirAll(durable, 0o755)
			writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
			_ = os.MkdirAll(filepath.Join(target, "tools", "item-a"), 0o755)
			writeForkFile(t, filepath.Join(target, "tools", "item-a", "work.txt"), "done\n")
			runGit(t, target, "add", "tools/item-a/work.txt")
			runGit(t, target, "commit", "-m", "implement item-a")
			head := runGit(t, target, "rev-parse", "HEAD")
			offer := landingOffer{
				CallID: "call-land-edit",
				Tool:   "land",
				Base:   base,
				Commit: head,
				OutsideWork: []item.OutsideWorkEntry{{
					Title: "Apply settled edit",
					Words: "Apply the settled edit in follow-up.",
					Seat:  "edit",
				}},
			}
			if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
				return run.Record{}, err
			}
			code := 0
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
				State: run.StateExited, ExitCode: &code,
				StartedAt: "2026-12-03T12:00:00Z", FinishedAt: "2026-12-03T12:00:01Z",
			}, nil
		}

		f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-a")
		pol := *l.currentPolicy()
		pol.Seats = map[string]string{
			item.SeatBuild:  "fixture",
			item.SeatDesign: "fixture",
			"edit":          "fixture",
		}
		l.cfg.Policy = &pol

		if _, err := l.pass(ctx, &LoopResult{}); err != nil {
			t.Fatalf("pass: %v", err)
		}
		drainActiveRuns(t, l, &LoopResult{})

		var faults int
		var recs []item.OutsideWorkRecord
		fixtureRead(t, f, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, itemFaultKind).Scan(&faults); err != nil {
				return err
			}
			var err error
			recs, err = item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-a"})
			return err
		})
		if faults != 0 {
			t.Fatalf("faults = %d, want 0", faults)
		}
		if len(recs) != 1 || recs[0].Seat != "edit" || recs[0].Disposition != item.OutsideWorkDispositionPendingTriage {
			t.Fatalf("followups = %+v, want 1 edit-seat pending-triage", recs)
		}
	})

	t.Run("refuses invalid seat in mid-run surface_work without settle-failed hold", func(t *testing.T) {
		var seenAnswers []landingAnswer
		segment := 0
		steps := &outsideWorkTestSteps{}
		steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
			segment++
			durable := run.DurableDir(laneDir, req.RunID)
			_ = os.MkdirAll(durable, 0o755)
			writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
			code := 0
			if segment == 1 {
				offer := landingOffer{
					CallID: "call-sw-bad-seat",
					Tool:   "surface_work",
					Base:   base,
					SurfaceWork: &item.OutsideWorkEntry{
						Title: "Bad seat handoff",
						Words: "Should be refused in-turn.",
						Seat:  "bogus",
						Mode:  item.OutsideWorkModeContinue,
					},
				}
				if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
					return run.Record{}, err
				}
				return run.Record{
					RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
					State: run.StateExited, ExitCode: &code,
					StartedAt: "2026-12-03T12:00:00Z", FinishedAt: "2026-12-03T12:00:01Z",
				}, nil
			}
			rawAns, err := os.ReadFile(filepath.Join(durable, landingAnswerFile))
			if err != nil {
				return run.Record{}, err
			}
			var ans landingAnswer
			if err := json.Unmarshal(rawAns, &ans); err != nil {
				return run.Record{}, err
			}
			seenAnswers = append(seenAnswers, ans)
			_ = os.Remove(filepath.Join(durable, landingAnswerFile))

			_ = os.MkdirAll(filepath.Join(target, "tools", "item-a"), 0o755)
			writeForkFile(t, filepath.Join(target, "tools", "item-a", "work.txt"), "done\n")
			runGit(t, target, "add", "tools/item-a/work.txt")
			runGit(t, target, "commit", "-m", "implement item-a")
			head := runGit(t, target, "rev-parse", "HEAD")
			offer := landingOffer{
				CallID: "call-land-after-refusal",
				Tool:   "land",
				Base:   base,
				Commit: head,
			}
			if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
				return run.Record{}, err
			}
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
				State: run.StateExited, ExitCode: &code,
				StartedAt: "2026-12-03T12:00:02Z", FinishedAt: "2026-12-03T12:00:03Z",
			}, nil
		}

		f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-a")
		pol := *l.currentPolicy()
		pol.Seats = map[string]string{
			item.SeatBuild:  "fixture",
			item.SeatDesign: "fixture",
		}
		l.cfg.Policy = &pol
		if _, err := l.pass(ctx, &LoopResult{}); err != nil {
			t.Fatalf("pass: %v", err)
		}
		drainActiveRuns(t, l, &LoopResult{})
		if segment != 2 {
			t.Fatalf("segments = %d, want 2 (refused in-turn and continued)", segment)
		}
		if len(seenAnswers) != 1 || seenAnswers[0].Kind != "refused" {
			t.Fatalf("seenAnswers = %+v, want 1 refused answer", seenAnswers)
		}
		var faults int
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, itemFaultKind).Scan(&faults)
		})
		if faults != 0 {
			t.Fatalf("faults = %d, want 0", faults)
		}
	})

	t.Run("records malformed for invalid seat in outside_work on land without settle-failed hold", func(t *testing.T) {
		steps := &outsideWorkTestSteps{}
		steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
			durable := run.DurableDir(laneDir, req.RunID)
			_ = os.MkdirAll(durable, 0o755)
			writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
			_ = os.MkdirAll(filepath.Join(target, "tools", "item-a"), 0o755)
			writeForkFile(t, filepath.Join(target, "tools", "item-a", "work.txt"), "done\n")
			runGit(t, target, "add", "tools/item-a/work.txt")
			runGit(t, target, "commit", "-m", "implement item-a")
			head := runGit(t, target, "rev-parse", "HEAD")
			offer := landingOffer{
				CallID: "call-land-bad-seat",
				Tool:   "land",
				Base:   base,
				Commit: head,
				OutsideWork: []item.OutsideWorkEntry{{
					Title: "Bad seat on land",
					Words: "Should be recorded malformed without hold.",
					Seat:  "bogus",
				}},
			}
			if err := writeLandingArtifact(durable, landingOfferFile, offer); err != nil {
				return run.Record{}, err
			}
			code := 0
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
				State: run.StateExited, ExitCode: &code,
				StartedAt: "2026-12-03T12:00:00Z", FinishedAt: "2026-12-03T12:00:01Z",
			}, nil
		}

		f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-a")
		pol := *l.currentPolicy()
		pol.Seats = map[string]string{
			item.SeatBuild:  "fixture",
			item.SeatDesign: "fixture",
		}
		l.cfg.Policy = &pol
		if _, err := l.pass(ctx, &LoopResult{}); err != nil {
			t.Fatalf("pass: %v", err)
		}
		drainActiveRuns(t, l, &LoopResult{})

		var faults, malformed int
		fixtureRead(t, f, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, itemFaultKind).Scan(&faults); err != nil {
				return err
			}
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, item.OutsideWorkMalformedKind).Scan(&malformed)
		})
		if faults != 0 || malformed != 1 {
			t.Fatalf("faults=%d malformed=%d, want 0 and 1", faults, malformed)
		}
	})
}

func TestOutsideWorkTriageReapsStaleLeaselessRunBeforeLaneReuse(t *testing.T) {
	ctx := context.Background()

	t.Run("reaps_stale_leaseless_run_on_triage_1_and_admits_ordinary_items", func(t *testing.T) {
		triageStarted := make(chan run.Request, 1)
		releaseTriage := make(chan struct{})
		ordinaryRan := make(chan string, 1)
		steps := &outsideWorkTestSteps{}
		steps.onRun = func(runCtx context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
			if strings.HasPrefix(req.RunID, "ow-triage-") {
				s, err := store.Open(runCtx, steps.storePath, true)
				if err != nil {
					return run.Record{}, err
				}
				err = s.WriteTx(runCtx, func(tx *store.Tx) error {
					_, e := tx.Exec(
						`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
						 VALUES (?, ?, ?, ?, ?, 'running', 2, 0)`,
						req.RunID, req.ItemID, req.LaneID, req.Backend, req.Seat,
					)
					return e
				})
				s.Close()
				if err != nil {
					return run.Record{}, err
				}
				triageStarted <- req
				<-releaseTriage
				durable := run.DurableDir(laneDir, req.RunID)
				_ = os.MkdirAll(durable, 0o755)
				_ = os.WriteFile(filepath.Join(durable, "outside-work-triage.json"), []byte(`{"decisions":[]}`), 0o644)
				code := 0
				return run.Record{
					RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, Seat: req.Seat,
					State: run.StateExited, ExitCode: &code,
					StartedAt: "2026-12-05T07:50:00Z", FinishedAt: "2026-12-05T07:50:01Z",
				}, nil
			}
			ordinaryRan <- req.ItemID
			code := 0
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
				State: run.StateExited, ExitCode: &code,
				StartedAt: "2026-12-05T07:50:00Z", FinishedAt: "2026-12-05T07:50:01Z",
			}, nil
		}

		f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-alpha", "item-ordinary")
		pol := *l.currentPolicy()
		pol.Seats = map[string]string{
			item.SeatBuild:  "fixture",
			item.SeatDesign: "fixture",
			item.SeatTriage: "fixture",
		}
		pol.ReadOnlySeats = []string{item.SeatTriage}
		l.cfg.Policy = &pol

		const staleRunID = "ow-triage-item-alpha-1796454355042-5"
		l.staleRunsRepaired = true
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-alpha'`); err != nil {
				return err
			}
			if _, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-alpha",
				SourceRunID:  "run-alpha-1",
				At:           time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC),
				Entries: []item.OutsideWorkEntry{{
					Title: "Stale triage report",
					Words: "Report waiting on dead triage run.",
				}},
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE item_followups SET triage_run_id = ? WHERE source_item_id = 'item-alpha'`, staleRunID); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
				 VALUES (?, 'item-alpha', 'triage-1', 'fixture', 'triage', 'running', 1, 0)`,
				staleRunID,
			)
			return err
		})

		l.recoverStaleTriageClaims(ctx)
		l.dispatchOutsideWorkTriage(ctx)

		var newTriageReq run.Request
		select {
		case newTriageReq = <-triageStarted:
		case <-time.After(hangGuard):
			t.Fatal("timed out waiting for new outside-work triage run to start")
		}
		if newTriageReq.LaneID != "triage-1" {
			close(releaseTriage)
			l.triageWG.Wait()
			t.Fatalf("new triage lane = %q, want triage-1", newTriageReq.LaneID)
		}

		// While the new triage run is running on triage-1, pass() must not hit
		// cross-item-lease-collision and must admit item-ordinary.
		if _, err := l.pass(ctx, &LoopResult{}); err != nil {
			close(releaseTriage)
			l.triageWG.Wait()
			t.Fatalf("pass: %v", err)
		}
		select {
		case gotItem := <-ordinaryRan:
			if gotItem != "item-ordinary" {
				t.Errorf("ordinary item = %q, want item-ordinary", gotItem)
			}
		case <-time.After(hangGuard):
			close(releaseTriage)
			l.triageWG.Wait()
			t.Fatal("timed out waiting for item-ordinary to be admitted")
		}

		close(releaseTriage)
		l.triageWG.Wait()
		drainActiveRuns(t, l, &LoopResult{})

		var staleState, staleEndCause string
		var faultCount int
		fixtureRead(t, f, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT state, COALESCE(end_cause, '') FROM runs WHERE run_id = ?`, staleRunID).Scan(&staleState, &staleEndCause); err != nil {
				return err
			}
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, statepartition.ReconciliationFaultKind).Scan(&faultCount)
		})
		if staleState != run.StateTimedOut || staleEndCause != run.EndLeaseReclaimed {
			t.Fatalf("stale triage run = (%q, %q), want (%q, %q)", staleState, staleEndCause, run.StateTimedOut, run.EndLeaseReclaimed)
		}
		if faultCount != 0 {
			t.Fatalf("reconciliation faults = %d, want 0", faultCount)
		}
	})

	t.Run("reaped_even_when_followup_claim_already_cleared", func(t *testing.T) {
		steps := &outsideWorkTestSteps{}
		var sawTriageRun run.Request
		var faultsDuringRun []statepartition.Fault
		steps.onRun = func(runCtx context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
			sawTriageRun = req
			s, err := store.Open(runCtx, steps.storePath, true)
			if err != nil {
				return run.Record{}, err
			}
			err = s.WriteTx(runCtx, func(tx *store.Tx) error {
				_, e := tx.Exec(
					`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
					 VALUES (?, ?, ?, ?, ?, 'running', 2, 0)`,
					req.RunID, req.ItemID, req.LaneID, req.Backend, req.Seat,
				)
				return e
			})
			if err == nil {
				_ = s.ReadTx(runCtx, func(r *store.Reader) error {
					faultsDuringRun, _ = statepartition.ReconcileSnapshot(r)
					return nil
				})
			}
			s.Close()
			if err != nil {
				return run.Record{}, err
			}
			durable := run.DurableDir(laneDir, req.RunID)
			_ = os.MkdirAll(durable, 0o755)
			_ = os.WriteFile(filepath.Join(durable, "outside-work-triage.json"), []byte(`{"decisions":[]}`), 0o644)
			code := 0
			return run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, Seat: req.Seat,
				State: run.StateExited, ExitCode: &code,
				StartedAt: "2026-12-05T07:55:00Z", FinishedAt: "2026-12-05T07:55:01Z",
			}, nil
		}

		f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-alpha")
		pol := *l.currentPolicy()
		pol.Seats = map[string]string{
			item.SeatBuild:  "fixture",
			item.SeatDesign: "fixture",
			item.SeatTriage: "fixture",
		}
		pol.ReadOnlySeats = []string{item.SeatTriage}
		l.cfg.Policy = &pol

		const staleRunID = "ow-triage-item-alpha-1796454355042-6"
		l.staleRunsRepaired = true
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-alpha'`); err != nil {
				return err
			}
			if _, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
				SourceItemID: "item-alpha",
				SourceRunID:  "run-alpha-1",
				At:           time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC),
				Entries: []item.OutsideWorkEntry{{
					Title: "Unclaimed report after cleared claim",
					Words: "Details.",
				}},
			}); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
				 VALUES (?, 'item-alpha', 'triage-1', 'fixture', 'triage', 'running', 1, 0)`,
				staleRunID,
			)
			return err
		})

		l.dispatchOutsideWorkTriage(ctx)
		l.triageWG.Wait()

		if sawTriageRun.LaneID != "triage-1" {
			t.Fatalf("new triage lane = %q, want triage-1", sawTriageRun.LaneID)
		}
		if len(faultsDuringRun) != 0 {
			t.Fatalf("reconciliation faults during triage run = %+v, want none", faultsDuringRun)
		}
		var staleState string
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, staleRunID).Scan(&staleState)
		})
		if staleState != run.StateTimedOut {
			t.Fatalf("stale run state = %q, want %q", staleState, run.StateTimedOut)
		}
	})

	t.Run("live_triage_process_is_not_reaped", func(t *testing.T) {
		f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, &outsideWorkTestSteps{}, "item-alpha")
		storeID, err := run.ProcessStoreIdentity(f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		const liveRunID = "ow-triage-live-1796454355042-7"
		cmd := exec.Command("sleep", "30")
		cmd.Env = append(os.Environ(),
			"TILLR_RUN_ID="+liveRunID,
			"TILLR_LOOP_STORE="+storeID,
		)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
				_, _ = cmd.Process.Wait()
			}
		})

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
				 VALUES (?, 'item-alpha', 'triage-1', 'fixture', 'triage', 'running', 1, 0)`,
				liveRunID,
			)
			return err
		})

		if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
			t.Fatalf("reapDeadAndExpired: %v", err)
		}
		var state string
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, liveRunID).Scan(&state)
		})
		if state != run.StateRunning {
			t.Fatalf("live triage run state = %q, want %q", state, run.StateRunning)
		}
	})
}

func TestOutsideWorkTriageDispatchHonorsBackendCap(t *testing.T) {
	ctx := context.Background()
	var triageRuns []run.Request
	steps := &outsideWorkTestSteps{}
	steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
		if req.Seat == item.SeatTriage {
			triageRuns = append(triageRuns, req)
		}
		code := 1
		return run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, Seat: req.Seat, State: run.StateExited, ExitCode: &code}, nil
	}
	f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-alpha", "item-open")
	pol := *l.currentPolicy()
	pol.Seats = map[string]string{item.SeatBuild: "fixture", item.SeatTriage: "fixture"}
	pol.ReadOnlySeats = []string{item.SeatTriage}
	pol.Escalate = map[string][]string{item.SeatTriage: {}}
	l.cfg.Policy = &pol
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'not-started' WHERE item_id = 'item-open'`); err != nil {
			return err
		}
		_, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: "item-alpha",
			SourceRunID:  "run-alpha-1",
			At:           at,
			Entries:      []item.OutsideWorkEntry{{Title: "Parser bug A", Words: "Parser bug details A.", CauseKey: "parser:bug-a"}},
		})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-alpha'`, StateLanded)
		return err
	})
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.BackendCaps, map[string]any{"fixture": 1}, "owner", at, false); err != nil {
		t.Fatal(err)
	}

	// A run already holding the only fixture slot must refuse the triage claim.
	okHold, _, err := l.tryAcquireAdHocCapSlot(ctx, "hold-fixture", "lane-hold", "item-alpha", "fixture", "other", "other", "")
	if err != nil || !okHold {
		t.Fatalf("hold slot = (%v, %v), want (true, nil)", okHold, err)
	}
	l.dispatchOutsideWorkTriage(ctx)
	l.triageWG.Wait()
	if len(triageRuns) != 0 {
		t.Fatalf("triage runs under full backend cap = %d, want 0", len(triageRuns))
	}
	var pending []item.OutsideWorkRecord
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		pending, err = item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-alpha"})
		return err
	})
	if len(pending) != 1 || pending[0].Disposition != item.OutsideWorkDispositionPendingTriage {
		t.Fatalf("outside work under full cap = %+v, want one pending-triage row", pending)
	}

	// Releasing the held slot lets the same triage dispatch claim and run.
	l.releaseAdHocCapSlot("hold-fixture")
	l.dispatchOutsideWorkTriage(ctx)
	l.triageWG.Wait()
	if len(triageRuns) != 1 {
		t.Fatalf("triage runs after cap released = %d, want 1", len(triageRuns))
	}
}

// An outside-work triage dispatch must not reuse triage-1 while a live lease
// holds it; with a second triage lane free it takes triage-2.
func TestOutsideWorkTriageSkipsStoreRunningTriageLane(t *testing.T) {
	ctx := context.Background()
	var lanes []string
	steps := &outsideWorkTestSteps{}
	steps.onRun = func(_ context.Context, req run.Request, laneDir, target, base string) (run.Record, error) {
		lanes = append(lanes, req.LaneID)
		code := 0
		return run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, Seat: req.Seat, State: run.StateExited, ExitCode: &code}, nil
	}

	f, l := setupOutsideWorkLoopFixture(t, []string{"lane-1"}, steps, "item-alpha")
	pol := *l.currentPolicy()
	pol.Seats = map[string]string{item.SeatBuild: "fixture", item.SeatTriage: "fixture"}
	pol.ReadOnlySeats = []string{item.SeatTriage}
	pol.Escalate = map[string][]string{item.SeatTriage: {}}
	l.cfg.Policy = &pol
	l.cfg.MaxConcurrentTriage = 2
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-alpha'`, StateLanded); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, retention_state, run_id, leased_until) VALUES('triage-1', 'leased', 'leased', NULL, 4102444800000)`); err != nil {
			return err
		}
		_, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: "item-alpha",
			SourceRunID:  "run-alpha-1",
			At:           time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
			Entries:      []item.OutsideWorkEntry{{Title: "Scope defect", Words: "Outside-work defect details."}},
		})
		return err
	})

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest, definition.IntakeSourceAlertTriage}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	l.dispatchOutsideWorkTriage(ctx)
	l.triageWG.Wait()
	if len(lanes) != 1 || lanes[0] != "triage-2" {
		t.Fatalf("outside-work triage lanes = %v, want [triage-2] (triage-1 is leased)", lanes)
	}
}
