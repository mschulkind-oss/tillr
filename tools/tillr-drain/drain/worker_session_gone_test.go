package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReturnedWorkerGoneHarnessSession(t *testing.T) {
	f, l, _, base := returnedSessionFixture(t, RefusalGate)
	p := mustPlan(t, l)[0]
	p.decision.RunRequest.Command = []string{continuationShell(t), "-c", `if [ "$TILLR_SESSION_MODE" = resume ]; then echo 'session not found' >&2; exit 1; fi
case "$(cat ../brief.md)" in *"fixture refusal"*"documents.log"*) ;; *) exit 72 ;; esac
printf 'second\n' > candidate.txt
git add candidate.txt
git commit -qm replacement
`}
	d := applyReturnedTurn(t, l, p, base)
	d.Reason = ReasonResumeFailed
	steps := &returnedLandingSteps{continuationSteps: &continuationSteps{t: t, store: f.storePath, laneRoot: f.laneRoot, at: l.cfg.Now()}, root: f.root}
	l.cfg.Steps = steps
	rec, log, err := steps.Run(context.Background(), *d.RunRequest)
	if err != nil {
		t.Fatal(err)
	}
	outcome := l.settle(context.Background(), d, rec, log, base, "tick", l.cfg.Now(), &LoopResult{}, nil, nil, false)
	if outcome.err != nil || outcome.stop != "" {
		t.Fatalf("hold resume-failed: %+v", outcome)
	}
	if steps.gates != 0 || steps.lands != 0 {
		t.Fatalf("failed resume replaced instead of held: gates=%d lands=%d", steps.gates, steps.lands)
	}
	session, err := ReadSessionID(l.laneDirPath("lane-1"))
	if err != nil || session != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("session was not preserved: %q %v", session, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fault, ok := faults["item-a"]
		if !ok || fault.Reason != ReasonResumeFailed || !strings.Contains(fault.Detail, "11111111-1111-4111-8111-111111111111") || !strings.Contains(fault.Detail, "session not found") {
			t.Fatalf("expected resume-failed fault with session and error words, got (%v, %+v)", ok, fault)
		}
		return nil
	})
}

func TestReturnedTurnWithoutNewCommitIsRefused(t *testing.T) {
	f, l, _, base := returnedSessionFixture(t, RefusalGate)
	p := mustPlan(t, l)[0]
	p.decision.RunRequest.Command = []string{continuationShell(t), "-c", "printf 'RESULT: done\\n'"}
	d := applyReturnedTurn(t, l, p, base)
	steps := &continuationSteps{t: t, store: f.storePath, laneRoot: f.laneRoot, at: l.cfg.Now()}
	l.cfg.Steps = steps
	rec, log, err := steps.Run(context.Background(), *d.RunRequest)
	if err != nil {
		t.Fatal(err)
	}
	outcome := l.settle(context.Background(), d, rec, log, base, "tick", l.cfg.Now(), &LoopResult{}, nil, nil, false)
	if outcome.err != nil || outcome.stop != "" {
		t.Fatalf("settle: %+v", outcome)
	}
	if steps.gates != 0 || steps.lands != 0 {
		t.Fatal("prior refused commit was judged as a new candidate")
	}
	s, err := l.retainedWorkerSession(context.Background(), d.RunRequest.RunID)
	if err != nil || s == nil {
		t.Fatalf("no-op lost continuation: %+v %v", s, err)
	}
}

func TestReturnedLaneIsReservedBeforeEarlierItem(t *testing.T) {
	f, l, _, _ := returnedSessionFixture(t, RefusalGate)
	db, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, db, "item-earlier")
	db.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET rank='0' WHERE item_id='item-earlier'`)
		return err
	})
	for _, p := range mustPlan(t, l) {
		d := p.decision
		if d.ItemID == "item-earlier" && d.Action != ActionHold {
			t.Fatalf("another item stole retained lane: %+v", d)
		}
		if d.ItemID == "item-a" && (d.Action != ActionDispatch || d.LaneID != "lane-1") {
			t.Fatalf("returned worker lost lane: %+v", d)
		}
	}
}

func TestReturnedRetirementRestoresWorkerHead(t *testing.T) {
	f, l, _, _ := returnedSessionFixture(t, RefusalGate)
	target := l.laneTarget("lane-1")
	head := runGit(t, target, "rev-parse", "HEAD")
	// Model the extra commit the loop makes when it retires an item block.
	writeForkFile(t, filepath.Join(target, "loop-owned.txt"), "retired\n")
	runGit(t, target, "add", "loop-owned.txt")
	runGit(t, target, "commit", "-qm", "retirement")
	prepared := runGit(t, target, "rev-parse", "HEAD")
	plans := mustPlan(t, l)
	previous := plans[0].decision.Returned.RunID
	if stop := l.abandon(context.Background(), "lane-1", previous, prepared); stop != "" {
		t.Fatal(stop)
	}
	if got := runGit(t, target, "rev-parse", "HEAD"); got != head {
		t.Fatalf("loop-owned change retained: %s", got)
	}
	if _, err := os.Stat(filepath.Join(target, "loop-owned.txt")); !os.IsNotExist(err) {
		t.Fatalf("loop-owned file remains: %v", err)
	}
	if got := runGit(t, f.root, "show", "refs/tillr/runs/"+previous+":loop-owned.txt"); !strings.Contains(got, "retired") {
		t.Fatal(got)
	}
}

func TestLegacyRecordReadersRemoved(t *testing.T) {
	t.Run("S9 landedWorkerSession and retainedWorkerSession refuse missing worker_session", func(t *testing.T) {
		f, l, _, _ := returnedSessionFixture(t, RefusalGate)
		ctx := context.Background()
		if _, err := l.landedWorkerSession(ctx, "missing-run"); err == nil {
			t.Fatal("landedWorkerSession succeeded for missing candidate.gated, want error")
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES(?, 'run', 'legacy-gated', '{"run_id":"legacy-gated"}', 1)`, candidateGatedKind)
			if err != nil {
				return err
			}
			_, err = tx.Exec(`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES(?, 'run', 'legacy-refused', '{"run_id":"legacy-refused","step":"gate"}', 2)`, RefusalKind)
			return err
		})
		if _, err := l.landedWorkerSession(ctx, "legacy-gated"); err == nil {
			t.Fatal("landedWorkerSession succeeded without worker_session, want error")
		}
		if _, err := l.retainedWorkerSession(ctx, "legacy-refused"); err == nil {
			t.Fatal("retainedWorkerSession succeeded on refusal without worker_session, want error")
		}
	})

	t.Run("S11 nodeSourceAttempt drops absent-table fallback but keeps absent-row as this attempt", func(t *testing.T) {
		f, _ := passFixture(t, "item-a")
		fixtureRead(t, f, func(r *store.Reader) error {
			got, err := nodeSourceAttempt(r, "item-a", 3, "build")
			if err != nil || got != 3 {
				t.Fatalf("absent row = (%d, %v), want (3, nil)", got, err)
			}
			return nil
		})
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`DROP TABLE node_reused`)
			return err
		})
		fixtureRead(t, f, func(r *store.Reader) error {
			if _, err := nodeSourceAttempt(r, "item-a", 3, "build"); err == nil {
				t.Fatal("nodeSourceAttempt succeeded with missing node_reused table, want error")
			}
			return nil
		})
	})

	t.Run("D23 itemFencePath does not fall back to lane fence", func(t *testing.T) {
		_, l := passFixture(t, "item-a")
		laneDir := l.laneDirPath("lane-1")
		if err := os.MkdirAll(laneDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(laneDir, FenceFile), []byte("old/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := l.itemFencePath("lane-1")
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(laneDir, ItemFenceFile)
		if got != want {
			t.Fatalf("itemFencePath = %q, want %q", got, want)
		}
	})
}

// A handle that changes between planning and staging falls back to the fresh path the
// planner uses for a lost session; it must not return an error, which holds the item as
// stage-failed.
func TestStageWorkerSessionHandleGoneFallsBackToFresh(t *testing.T) {
	_, l := designSeatFixture(t)
	const planned = "11111111-1111-4111-8111-111111111111"
	for name, current := range map[string]string{"removed": "", "replaced": "22222222-2222-4222-8222-222222222222"} {
		t.Run(name, func(t *testing.T) {
			dir := l.laneDirPath("lane-1")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, SessionIDFile)
			os.Remove(file)
			if current != "" {
				writeForkFile(t, file, current+"\n")
			}
			d := &Decision{
				LaneID:              "lane-1",
				WorkerSessionReason: "resumed-worker",
				Returned:            &ReturnedEnding{Cause: RefusalGate, WorkerSession: &WorkerSession{SessionID: planned}},
				RunRequest:          &run.Request{SessionTurn: true, ResumePrompt: "brief"},
			}
			spec := StageSpec{}
			if err := l.stageWorkerSession(d, &spec); err != nil {
				t.Fatalf("stage held the item: %v", err)
			}
			if d.RunRequest.SessionTurn || d.RunRequest.ResumePrompt != "" || d.WorkerSessionReason != ReasonSessionLost {
				t.Fatalf("not degraded to a fresh start: %+v %+v", d, d.RunRequest)
			}
			if spec.SessionID != "" || spec.Continue {
				t.Fatalf("spec still continues the gone session: %+v", spec)
			}
		})
	}
}

// A gate refusal recorded because the trunk replay could not judge carries no worker_session;
// it is an infrastructure refusal, not a legacy record, so retaining must not fault the item.
func TestRetainedWorkerSessionAcceptsReplayUnjudgedGateRefusal(t *testing.T) {
	f, l, _, _ := returnedSessionFixture(t, RefusalGate)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES(?, 'run', 'replay-unjudged', ?, 3)`,
			RefusalKind, `{"run_id":"replay-unjudged","step":"gate","detail":"trunk replay could not judge: go-affected is not a whole-tree declaration"}`)
		return err
	})
	s, err := l.retainedWorkerSession(context.Background(), "replay-unjudged")
	if err != nil || s != nil {
		t.Fatalf("retainedWorkerSession = (%+v, %v), want (nil, nil)", s, err)
	}
}

// A gate refusal that triggered a split call clears its worker_session on purpose so abandon
// releases the lane; retaining must accept it rather than fault the item with preserve-failed.
func TestRetainedWorkerSessionAcceptsSplitCallGateRefusal(t *testing.T) {
	f, l, _, _ := returnedSessionFixture(t, RefusalGate)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES(?, 'run', 'split-gate', ?, 3)`,
			RefusalKind, `{"run_id":"split-gate","item_id":"item-a","step":"gate","detail":"gate refused"}`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES(?, 'item', 'item-a', ?, 4)`,
			item.SplitCallKind, `{"item_id":"item-a","run_id":"split-gate","caller":"verifier","status":"pending"}`)
		return err
	})
	s, err := l.retainedWorkerSession(context.Background(), "split-gate")
	if err != nil || s != nil {
		t.Fatalf("retainedWorkerSession = (%+v, %v), want (nil, nil)", s, err)
	}
	// Without the split call the same refusal is still a legacy record.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES(?, 'run', 'no-split-gate', ?, 5)`,
			RefusalKind, `{"run_id":"no-split-gate","item_id":"item-a","step":"gate","detail":"gate refused"}`)
		return err
	})
	if _, err := l.retainedWorkerSession(context.Background(), "no-split-gate"); err == nil {
		t.Fatal("refusal with no worker_session and no split call was accepted")
	}
}
