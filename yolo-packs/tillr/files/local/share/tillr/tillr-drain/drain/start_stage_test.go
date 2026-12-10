package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStageClaimedFailureReleasesLaneAndPreservesSiblingBoundary(t *testing.T) {
	for _, escape := range []bool{false, true} {
		name := "authorized stage only"
		if escape {
			name = "untouched sibling changed"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()
			f := newRefusalLoopFixtureWithLanes(t, 3, "item-a", "item-b")
			steps := &recordingSteps{}
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			var l *Loop
			l = f.loop(t, steps, stagerFunc(func(_ context.Context, spec StageSpec) error {
				if spec.BaseSHA != base || spec.LaneID != "lane-1" {
					t.Errorf("staging %s on %s at %s, want lane-1 at %s", spec.ItemID, spec.LaneID, spec.BaseSHA, base)
				}
				if _, idle := l.idleLaneEpochs()[spec.LaneID]; idle {
					t.Error("lane appears idle during staging")
				}
				if spec.ItemID == "item-a" {
					writeRepoFile(t, l.lanePath(spec.LaneID), "stage.txt", "authorized staging write")
					return syscall.ENAMETOOLONG
				}
				return nil
			}))
			l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3"}
			holdWALKeeper(t, f.storePath)
			var result LoopResult
			claim := func(want string) (*pendingWork, Decision) {
				t.Helper()
				p := decisionFor(t, l, want)
				ok, work, err := l.applyPlan(ctx, p, base, l.cfg.Now())
				if err != nil || !ok || work == nil || p.decision.ItemID != want || work.BaseSHA != base {
					t.Fatalf("claim %s: ok=%v work=%+v decision=%+v err=%v", want, ok, work, p.decision, err)
				}
				return work, work.Decision
			}
			watched := []string{"lane-1", "lane-3"}
			epochs := l.idleLaneEpochs()
			before, err := l.snapshotIdleSiblings(ctx, l.lanePath("lane-2"), watched, epochs)
			if err != nil {
				t.Fatal(err)
			}
			work, first := claim("item-a")
			runGit(t, f.root, "commit", "--allow-empty", "-qm", "later trunk")
			runGit(t, f.root, "update-ref", GreenRef, base)
			if err := l.stageAndLaunchClaimed(ctx, first, work.BaseSHA, l.cfg.Now(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Dispatched != 0 || steps.ran(first.ItemID) {
				t.Fatal("failed stage launched a run")
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				if fault := faults[first.ItemID]; fault.Reason != ReasonStageFailed || fault.RunID != first.RunRequest.RunID || !strings.Contains(fault.Detail, syscall.ENAMETOOLONG.Error()) {
					t.Errorf("failed stage fault = %+v", fault)
				}
				var dispatches int
				if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id=?`, first.ItemID).Scan(&dispatches); err != nil {
					return err
				}
				busy, err := readLanes(r, l.cfg.Now())
				if dispatches != 0 || busy[first.LaneID] {
					t.Errorf("failed claim still present: dispatches=%d busy=%v", dispatches, busy)
				}
				return err
			})
			if got := unmovedLanes(watched, epochs, l.idleLaneEpochs()); !reflect.DeepEqual(got, []string{"lane-3"}) {
				t.Fatalf("still watching %v, want only the untouched lane", got)
			}
			if escape {
				writeRepoFile(t, l.lanePath("lane-3"), "escape.txt", "outside target")
			}
			var boundary LoopResult
			sibling := Decision{LaneID: "lane-2", RunRequest: &run.Request{RunID: "run-sibling-bracket", ItemID: "item-sibling-bracket"}}
			if _, err := l.closeAsyncBracket(ctx, sibling, l.cfg.Now(), before, &boundary, watched, epochs); err != nil {
				t.Fatal(err)
			}
			if (boundary.StopStep == "boundary check") != escape || (escape && !strings.Contains(boundary.Detail, "escape.txt")) {
				t.Fatalf("unexpected sibling boundary: %q %q", boundary.StopStep, boundary.Detail)
			}
			work, second := claim("item-b")
			if err := l.stageAndLaunchClaimed(ctx, second, work.BaseSHA, l.cfg.Now(), &result); err != nil {
				t.Fatal(err)
			}
			completion, ok := l.waitCompletion(hangGuard)
			if !ok {
				t.Fatal("second staged run did not launch")
			}
			if completion.id != second.RunRequest.RunID || completion.outcome.err != nil || completion.outcome.stop != "" || !steps.ran(second.ItemID) {
				t.Fatalf("second staged run did not complete: %+v", completion)
			}
		})
	}
}

func TestPendingRestartAnsweredDuringSlowStagePreservesStagedRun(t *testing.T) {
	for _, tc := range []struct {
		name        string
		replacement []byte
		wantStop    string
		wantAnswer  string
	}{
		{name: "without-replacing", replacement: nil, wantStop: "", wantAnswer: restart.AnswerAlreadyCurrent},
		{name: "with-replacement", replacement: []byte("next build"), wantStop: StopRestarted, wantAnswer: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()
			h := newRestartHarness(t, tc.replacement, func(context.Context, string) error { return nil }, "item-a")
			h.l.cfg.Lanes = []string{"lane-1"}
			steps := &recordingSteps{}
			h.l.cfg.Steps = steps
			stageEntered := make(chan struct{})
			releaseStage := make(chan struct{})
			h.l.cfg.Stage = stagerFunc(func(_ context.Context, _ StageSpec) error {
				close(stageEntered)
				<-releaseStage
				return nil
			})
			holdWALKeeper(t, h.f.storePath)

			base := runGit(t, h.f.root, "rev-parse", TrunkRef)
			p := decisionFor(t, h.l, "item-a")
			ok, work, err := h.l.applyPlan(ctx, p, base, h.l.cfg.Now())
			if err != nil || !ok || work == nil {
				t.Fatalf("applyPlan: ok=%v work=%+v err=%v", ok, work, err)
			}
			d := work.Decision

			var result LoopResult
			stageDone := make(chan error, 1)
			go func() {
				stageDone <- h.l.stageAndLaunchClaimed(ctx, d, work.BaseSHA, h.l.cfg.Now(), &result)
			}()

			select {
			case <-stageEntered:
			case <-time.After(hangGuard):
				t.Fatal("slow stage did not start")
			}

			req := h.request(t, 1)[0]
			handled, stop, err := h.l.gateRestart(ctx, &LoopResult{})
			if err != nil || !handled || stop != tc.wantStop {
				close(releaseStage)
				<-stageDone
				t.Fatalf("gateRestart during slow stage = handled=%v stop=%q err=%v; want handled=true stop=%q", handled, stop, err, tc.wantStop)
			}
			if tc.wantAnswer != "" {
				if got := h.answer(t, req.ID).Answer; got != tc.wantAnswer {
					close(releaseStage)
					<-stageDone
					t.Fatalf("restart answer = %q, want %q", got, tc.wantAnswer)
				}
			} else if len(h.execed) == 0 {
				close(releaseStage)
				<-stageDone
				t.Fatalf("replacement did not exec: %v", h.execed)
			}

			close(releaseStage)
			var stageErr error
			select {
			case stageErr = <-stageDone:
			case <-time.After(hangGuard):
				t.Fatal("slow stage did not finish after release")
			}

			if tc.wantStop == "" {
				if stageErr != nil {
					t.Fatalf("stageAndLaunchClaimed err = %v, want nil", stageErr)
				}
				completion, ok := h.l.waitCompletion(hangGuard)
				if !ok {
					t.Fatal("staged run did not launch after non-replacing restart")
				}
				if completion.id != d.RunRequest.RunID || completion.outcome.err != nil || completion.outcome.stop != "" || !steps.ran(d.ItemID) {
					t.Fatalf("staged run did not complete: id=%s stop=%q err=%v ran=%v", completion.id, completion.outcome.stop, completion.outcome.err, steps.ran(d.ItemID))
				}
				return
			}

			if !errors.Is(stageErr, errRestartPending) {
				t.Fatalf("stageAndLaunchClaimed after replacement err = %v, want errRestartPending", stageErr)
			}
			fixtureRead(t, h.f, func(r *store.Reader) error {
				var dispatches int
				if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id=? AND run_id=?`, d.ItemID, d.RunRequest.RunID).Scan(&dispatches); err != nil {
					return err
				}
				if dispatches != 1 {
					t.Errorf("dispatches for %s/%s = %d, want 1 (claim must not be retracted on replacement)", d.ItemID, d.RunRequest.RunID, dispatches)
				}
				return nil
			})
		})
	}
}

func TestRenderStagedRequestAtomicUnderConcurrentReads(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a")
	l := f.loop(t, &recordingSteps{}, stagerFunc(func(context.Context, StageSpec) error { return nil }))
	d := Decision{
		ItemID: "item-a",
		LaneID: "lane-1",
		RunRequest: &run.Request{
			RunID:   "run-atomic-req",
			ItemID:  "item-a",
			LaneID:  "lane-1",
			Backend: "native",
			Command: []string{"/bin/true"},
		},
	}

	reqPath, err := l.renderStagedRequest(d, l.cfg.Now().UTC())
	if err != nil {
		t.Fatalf("initial renderStagedRequest: %v", err)
	}

	const writers = 4
	const readers = 4
	const iters = 100
	var wg sync.WaitGroup
	errs := make(chan error, writers*iters+readers*iters)

	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iters {
				if _, err := l.renderStagedRequest(d, l.cfg.Now().UTC()); err != nil {
					errs <- err
					return
				}
			}
		}()
	}

	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iters {
				raw, err := os.ReadFile(reqPath)
				if err != nil {
					errs <- err
					return
				}
				env, err := record.Decode(raw)
				if err != nil {
					errs <- err
					return
				}
				if env.Kind != run.RequestKind {
					errs <- errors.New("unexpected envelope kind: " + env.Kind)
					return
				}
			}
		}()
	}

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent request envelope read/write failed: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(reqPath))
	if err != nil {
		t.Fatalf("reading requests dir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("leftover temp file in requests dir: %s", entry.Name())
		}
	}
}

func TestRenderStagedRequestUsesAbsoluteBriefPathForSymlinkedPoolWorktree(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-pool")
	l := f.loop(t, &recordingSteps{}, stagerFunc(func(context.Context, StageSpec) error { return nil }))

	laneDir := filepath.Join(f.laneRoot, "item-pool")
	tier2 := t.TempDir()
	poolSlot := filepath.Join(tier2, ".pool-lanes", "slot-0")
	for _, d := range []string{laneDir, poolSlot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(poolSlot, filepath.Join(laneDir, WorktreeDir)); err != nil {
		t.Fatalf("symlink worktree: %v", err)
	}
	wantBrief := filepath.Join(laneDir, BriefFile)
	if err := os.WriteFile(wantBrief, []byte("# pooled brief\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		command []string
		wantEnd []string
	}{
		{
			name:    "implicit-brief-added",
			command: []string{"/bin/run-pi", "--backend", "pi-scout", "--model", "m", "--effort", "low"},
		},
		{
			name:    "relative-dotdot-replaced",
			command: []string{"/bin/run-pi", "--backend", "pi-scout", "--model", "m", "--brief", "../brief.md"},
		},
		{
			name:    "inserted-before-harness-args-separator",
			command: []string{"/bin/run-claude", "--backend", "claude", "--model", "m", "--", "--allowedTools", "Read"},
			wantEnd: []string{"--", "--allowedTools", "Read"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Decision{
				ItemID: "item-pool",
				LaneID: "item-pool",
				RunRequest: &run.Request{
					RunID:      "run-pool-" + tc.name,
					ItemID:     "item-pool",
					LaneID:     "item-pool",
					Backend:    "pi-scout",
					WorkingDir: WorktreeDir,
					Command:    tc.command,
				},
			}
			reqPath, err := l.renderStagedRequest(d, l.cfg.Now().UTC())
			if err != nil {
				t.Fatalf("renderStagedRequest: %v", err)
			}
			raw, err := os.ReadFile(reqPath)
			if err != nil {
				t.Fatalf("read request: %v", err)
			}
			env, err := record.Decode(raw)
			if err != nil {
				t.Fatalf("decode envelope: %v", err)
			}
			var got run.Request
			if err := json.Unmarshal(env.Payload, &got); err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			gotBrief := ""
			dashDash := len(got.Command)
			for i := 1; i < len(got.Command); i++ {
				if got.Command[i] == "--" {
					dashDash = i
					break
				}
				if got.Command[i] == "--brief" && i+1 < len(got.Command) {
					gotBrief = got.Command[i+1]
				}
			}
			if !filepath.IsAbs(gotBrief) || gotBrief != wantBrief {
				t.Fatalf("rendered --brief = %q, want absolute %q (cmd=%v)", gotBrief, wantBrief, got.Command)
			}
			if len(tc.wantEnd) > 0 {
				tail := got.Command[dashDash:]
				if len(tail) != len(tc.wantEnd) {
					t.Fatalf("harness tail = %v, want %v (cmd=%v)", tail, tc.wantEnd, got.Command)
				}
				for i := range tc.wantEnd {
					if tail[i] != tc.wantEnd[i] {
						t.Fatalf("harness tail[%d] = %q, want %q", i, tail[i], tc.wantEnd[i])
					}
				}
			}
			// Verify the brief is readable at the absolute path while .pool-lanes/brief.md does not exist.
			body, err := os.ReadFile(gotBrief)
			if err != nil || string(body) != "# pooled brief\n" {
				t.Fatalf("read brief at %q: body=%q err=%v", gotBrief, string(body), err)
			}
			if _, err := os.Stat(filepath.Join(tier2, ".pool-lanes", BriefFile)); !os.IsNotExist(err) {
				t.Fatalf("expected no .pool-lanes/brief.md, stat err=%v", err)
			}
		})
	}
}
