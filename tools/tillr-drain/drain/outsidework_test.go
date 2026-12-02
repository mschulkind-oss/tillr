package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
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
func (s *outsideWorkTestSteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	s.landed = append(s.landed, c)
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
	rawBase, err := os.ReadFile(filepath.Join(laneDir, BaseSHAFile))
	if err != nil {
		return run.Record{}, "", err
	}
	base := strings.TrimSpace(string(rawBase))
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
	if len(seenAnswers) != 1 || seenAnswers[0].Kind != "surfaced" || seenAnswers[0].Disposition != item.OutsideWorkDispositionFiled || seenAnswers[0].TargetItemID == "" {
		t.Fatalf("seenAnswers = %+v, want kind=surfaced disposition=filed target_item_id!=empty", seenAnswers)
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
	if all[0].TargetItemID == "" || all[0].TargetItemID != all[1].TargetItemID {
		t.Fatalf("expected both workers to converge on one target item, got %+v", all)
	}
	if all[0].Disposition == all[1].Disposition {
		t.Fatalf("expected one filed and one deduplicated, got %q and %q", all[0].Disposition, all[1].Disposition)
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
