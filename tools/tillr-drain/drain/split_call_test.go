package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func commitTestFiles(t *testing.T, root string, files int, linesPerFile int, prefix string) (base, head string) {
	t.Helper()
	base = runGit(t, root, "rev-parse", "HEAD")
	var lineBuf strings.Builder
	for i := 0; i < linesPerFile; i++ {
		lineBuf.WriteString("line\n")
	}
	content := lineBuf.String()
	var paths []string
	for i := 0; i < files; i++ {
		name := fmt.Sprintf("%s-%02d.txt", prefix, i)
		p := filepath.Join(root, name)
		writeForkFile(t, p, content)
		paths = append(paths, name)
	}
	runGit(t, root, append([]string{"add", "--"}, paths...)...)
	runGit(t, root, "commit", "-qm", "candidate "+prefix)
	head = runGit(t, root, "rev-parse", "HEAD")
	return base, head
}

func TestVerifierSplitCallOnS1ExceedingLimits(t *testing.T) {
	for _, tc := range []struct {
		name         string
		files        int
		linesPerFile int
		replan       bool
	}{
		{name: "exceeds-file-limit", files: 3, linesPerFile: 1, replan: false},
		{name: "exceeds-file-limit-replan", files: 3, linesPerFile: 1, replan: true},
		{name: "exceeds-added-line-limit", files: 1, linesPerFile: 10, replan: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, parent := splitFixture(t)
			l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 2, AddedLineLimit: 5}
			base, head := commitTestFiles(t, f.root, tc.files, tc.linesPerFile, tc.name)

			ctx := context.Background()
			runID := "run-" + tc.name
			c := Candidate{
				ItemID:       parent,
				LaneID:       "lane-1",
				RunID:        runID,
				Worktree:     f.root,
				BaseSHA:      base,
				HeadSHA:      head,
				VerifyReplan: tc.replan,
			}
			if err := l.recordRefusal(ctx, c, RefusalVerifyNotDone); err != nil {
				t.Fatal(err)
			}

			// Donor ref must be pinned even when VerifyReplan is true.
			gotSHA := runGit(t, f.root, "rev-parse", pinRef(runID))
			if gotSHA != head {
				t.Fatalf("donor pin = %s, want %s", gotSHA, head)
			}

			// Pending split call must be recorded with S1 reading and donor metadata.
			var call *item.SplitCall
			if err := l.readStore(ctx, func(r *store.Reader) error {
				var err error
				call, err = item.PendingSplitCall(r, parent)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if call == nil {
				t.Fatal("expected pending split call, got nil")
			}
			if call.Caller != item.SplitCallerVerifier || call.RunID != runID || call.DonorRef != pinRef(runID) || call.DonorSHA != head || call.BaseSHA != base {
				t.Fatalf("unexpected split call: %+v", call)
			}
			if len(call.Signals) != 1 || call.Signals[0].Signal != item.SplitSignalS1 ||
				call.Signals[0].Files != int64(tc.files) || call.Signals[0].AddedLines != int64(tc.files*tc.linesPerFile) ||
				call.Signals[0].FileLimit != 2 || call.Signals[0].AddedLineLimit != 5 {
				t.Fatalf("unexpected S1 signal: %+v", call.Signals)
			}

			// WorkerSession must be nil on drain.refusal so abandon releases the lane.
			p := candidateSizeEvent(t, l, runID)
			if p["worker_session"] != nil {
				t.Fatalf("expected worker_session to be nil on split call refusal, got %s", p["worker_session"])
			}
		})
	}
}

func TestVerifierSplitCallHighAttemptSubLimitItemSplits(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 27, AddedLineLimit: 1200}
	base, head := commitTestFiles(t, f.root, 2, 10, "high-attempt") // 20 added lines, far under the S1 limits
	refuse := func(attempt int) {
		t.Helper()
		if err := l.recordRefusal(ctx, Candidate{
			ItemID: parent, LaneID: "lane-1", RunID: attemptRunID(parent, attempt) + "-n1",
			Worktree: f.root, BaseSHA: base, HeadSHA: head, VerifyFeedback: &verifyFeedback{},
		}, RefusalVerifyNotDone); err != nil {
			t.Fatal(err)
		}
	}
	callsFor := func() []item.SplitCall {
		t.Helper()
		var calls []item.SplitCall
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var err error
			calls, err = item.ReadSplitCalls(r, parent)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return calls
	}

	for _, attempt := range []int{1, 2, 3} {
		refuse(attempt)
	}
	if calls := callsFor(); len(calls) != 0 {
		t.Fatalf("attempts 1-3 on a sub-limit item recorded split calls: %+v", calls)
	}

	refuse(item.AttemptSplitLimit)
	calls := callsFor()
	if len(calls) != 1 {
		t.Fatalf("attempt %d on a sub-limit item: split calls = %d, want 1: %+v", item.AttemptSplitLimit, len(calls), calls)
	}
	if sig := calls[0].Signals; len(sig) != 1 || sig[0].Signal != item.SplitSignalS12 || sig[0].Attempt != item.AttemptSplitLimit || sig[0].AddedLines != 20 {
		t.Fatalf("unexpected S12 signal: %+v", sig)
	}
}

func TestVerifierSplitCallS12IgnoresHighRawAttemptAfterNonJudgeEndings(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 27, AddedLineLimit: 1200}
	base, head := commitTestFiles(t, f.root, 2, 10, "judge-after-obstacles")
	for attempt := 1; attempt < 8; attempt++ {
		if err := l.recordRefusal(ctx, Candidate{
			ItemID: parent, LaneID: "lane-1", RunID: attemptRunID(parent, attempt) + "-n1",
			Worktree: f.root, BaseSHA: base, HeadSHA: head,
		}, RefusalToolingDefect); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.recordRefusal(ctx, Candidate{
		ItemID: parent, LaneID: "lane-1", RunID: attemptRunID(parent, 8) + "-n2",
		Worktree: f.root, BaseSHA: base, HeadSHA: head, VerifyFeedback: &verifyFeedback{},
	}, RefusalVerifyNotDone); err != nil {
		t.Fatal(err)
	}
	if err := l.readStore(ctx, func(r *store.Reader) error {
		calls, err := item.ReadSplitCalls(r, parent)
		if err != nil {
			return err
		}
		if len(calls) != 0 {
			t.Fatalf("first substantive verifier refusal after tooling obstacles recorded S12: %+v", calls)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestVerifierSplitCallS12SkipsIndivisibleSyncDesign(t *testing.T) {
	for _, tc := range []struct {
		name         string
		intakeSource string
		criteria     int
		files        int
		linesPerFile int
		wantSignal   string
	}{
		{name: "single-file single-criterion sync-design", intakeSource: item.IntakeSourceSyncDesign, criteria: 1, files: 1, linesPerFile: 1},
		{name: "single-file no-criterion sync-design", intakeSource: item.IntakeSourceSyncDesign, criteria: 0, files: 1, linesPerFile: 1},
		{name: "multi-criterion sync-design", intakeSource: item.IntakeSourceSyncDesign, criteria: 2, files: 1, linesPerFile: 1, wantSignal: item.SplitSignalS12},
		{name: "multi-file sync-design", intakeSource: item.IntakeSourceSyncDesign, criteria: 1, files: 2, linesPerFile: 1, wantSignal: item.SplitSignalS12},
		{name: "single-file request", intakeSource: item.IntakeSourceRequest, criteria: 1, files: 1, linesPerFile: 1, wantSignal: item.SplitSignalS12},
		{name: "oversized single-file sync-design", intakeSource: item.IntakeSourceSyncDesign, criteria: 1, files: 1, linesPerFile: 6, wantSignal: item.SplitSignalS1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l, parent := splitFixture(t)
			l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 27, AddedLineLimit: 5}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET intake_source = ? WHERE item_id = ?`, tc.intakeSource, parent); err != nil {
					return err
				}
				if _, err := tx.Exec(`DELETE FROM item_criteria WHERE item_id = ?`, parent); err != nil {
					return err
				}
				for i := 0; i < tc.criteria; i++ {
					if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, ?, ?, 'open')`, parent, fmt.Sprintf("c%d", i+1), fmt.Sprintf("criterion %d", i+1)); err != nil {
						return err
					}
				}
				return nil
			})

			base, head := commitTestFiles(t, f.root, tc.files, tc.linesPerFile, "indivisible")
			refuse := func(attempt int) error {
				return l.recordRefusal(ctx, Candidate{
					ItemID: parent, LaneID: "lane-1", RunID: attemptRunID(parent, attempt) + "-n1",
					Worktree: f.root, BaseSHA: base, HeadSHA: head, VerifyFeedback: &verifyFeedback{},
				}, RefusalVerifyNotDone)
			}
			if tc.wantSignal != item.SplitSignalS1 {
				for attempt := 1; attempt < item.AttemptSplitLimit; attempt++ {
					if err := refuse(attempt); err != nil {
						t.Fatal(err)
					}
				}
			}
			err := refuse(item.AttemptSplitLimit)
			if err != nil {
				t.Fatal(err)
			}

			var calls []item.SplitCall
			if err := l.readStore(ctx, func(r *store.Reader) error {
				var err error
				calls, err = item.ReadSplitCalls(r, parent)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tc.wantSignal == "" {
				if len(calls) != 0 {
					t.Fatalf("indivisible sync-design recorded %d split calls: %+v", len(calls), calls)
				}
				return
			}
			if len(calls) != 1 || len(calls[0].Signals) != 1 || calls[0].Signals[0].Signal != tc.wantSignal {
				t.Fatalf("split calls = %+v, want one %s signal", calls, tc.wantSignal)
			}
		})
	}
}

func TestVerifierSplitCallAtOrBelowLimitRecordsNoCallAndNonRequestItemsSplit(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 2, AddedLineLimit: 5}
	base, head := commitTestFiles(t, f.root, 2, 2, "at-limit") // 2 files <= 2, 4 lines <= 5

	// At-or-below limit on a request item records no split call.
	if err := l.recordRefusal(ctx, Candidate{
		ItemID: parent, LaneID: "lane-1", RunID: "run-at-limit",
		Worktree: f.root, BaseSHA: base, HeadSHA: head,
	}, RefusalVerifyNotDone); err != nil {
		t.Fatal(err)
	}
	// Missing base (CandidateSize unavailable) records no split call.
	if err := l.recordRefusal(ctx, Candidate{
		ItemID: parent, LaneID: "lane-1", RunID: "run-unavailable",
		Worktree: f.root, BaseSHA: "missing-base", HeadSHA: head,
	}, RefusalVerifyNotDone); err != nil {
		t.Fatal(err)
	}
	// Non-request items (no saved request words) split on S1 like request items.
	_, bigHead := commitTestFiles(t, f.root, 4, 3, "non-request-big")
	if err := l.recordRefusal(ctx, Candidate{
		ItemID: "queue-before", LaneID: "lane-1", RunID: "run-non-request",
		Worktree: f.root, BaseSHA: base, HeadSHA: bigHead,
	}, RefusalVerifyNotDone); err != nil {
		t.Fatal(err)
	}

	if err := l.readStore(ctx, func(r *store.Reader) error {
		for id, want := range map[string]int{parent: 0, "queue-before": 1} {
			calls, err := item.ReadSplitCalls(r, id)
			if err != nil {
				return err
			}
			if len(calls) != want {
				t.Fatalf("item %s split calls = %d, want %d: %+v", id, len(calls), want, calls)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestVerifierSplitCallDoneVerdictNeverCallsSplit(t *testing.T) {
	l, s, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w, acceptFirst: true, splitAnswer: "one shared invariant"}
	})
	l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 0, AddedLineLimit: 0}
	var call *item.SplitCall
	runVerifyReturn(t, f, l, s, func() bool {
		call = readPendingSplitCall(t, f, "item-a")
		return call != nil
	})
	wantSignal := item.SplitSignal{Signal: item.SplitSignalS1, Files: 1, AddedLines: 1}
	if s.verifies != 0 || call.BaseSHA != s.firstHead || call.DonorRef != pinRef(call.RunID) ||
		call.DonorSHA != runGit(t, f.root, "rev-parse", call.DonorRef) ||
		len(call.Signals) != 1 || call.Signals[0] != wantSignal {
		t.Fatalf("pre-verify call = %+v, verifies=%d, want S1 on the pinned one-line candidate", call, s.verifies)
	}

	runVerifyReturn(t, f, l, s, func() bool { return s.lands >= 1 })
	if s.verifies != 1 || s.gates != 1 || s.lands != 1 || len(s.repairs) != 0 {
		t.Fatalf("verifies=%d gates=%d lands=%d repairs=%d, want one verify, gate and landing without repair", s.verifies, s.gates, s.lands, len(s.repairs))
	}
	if n := storeCount(t, f, `SELECT COUNT(DISTINCT json_extract(payload,'$.criterion_id')) FROM events
		WHERE kind=? AND object_type='item' AND object_id='item-a' AND json_extract(payload,'$.evaluated_head')=?
		AND json_extract(payload,'$.verdict')=? AND json_extract(payload,'$.actor_kind')=?`,
		item.VerdictRecordKind, call.DonorSHA, item.VerdictDone, item.ActorAgent); n != 2 {
		t.Fatalf("donor %s has %d verifier done criteria, want 2", call.DonorSHA, n)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		calls, err := item.ReadSplitCalls(r, "item-a")
		if err != nil {
			return err
		}
		if len(calls) != 1 || calls[0].CallID != call.CallID || calls[0].Status != item.SplitCallStatusNoSplit {
			t.Fatalf("split calls = %+v, want only the pre-verify call answered no-split", calls)
		}
		return nil
	})
}

func TestVerifierSplitCallAlreadyAnsweredNoSplitDoesNotReRaise(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 2, AddedLineLimit: 5}
	base, head := commitTestFiles(t, f.root, 3, 1, "first-oversized")

	if err := l.recordRefusal(ctx, Candidate{
		ItemID: parent, LaneID: "lane-1", RunID: "run-1",
		Worktree: f.root, BaseSHA: base, HeadSHA: head,
	}, RefusalVerifyNotDone); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.AnswerSplitNoSplit(ctx, tx, parent, "design-1", "shared invariant", l.cfg.Now())
		return err
	})

	// A new run on identical evidence reuses the answer.
	if err := l.recordRefusal(ctx, Candidate{
		ItemID: parent, LaneID: "lane-1", RunID: "run-2",
		Worktree: f.root, BaseSHA: base, HeadSHA: head,
	}, RefusalVerifyNotDone); err != nil {
		t.Fatal(err)
	}
	if n := storeCount(t, f, `SELECT COUNT(*) FROM split_calls WHERE item_id=?`, parent); n != 1 {
		t.Fatalf("identical evidence produced %d calls, want only the answered call", n)
	}

	// Even minor growth changes the donor and requires a new answer. Answer it before
	// the next change so a still-pending call cannot stand in for a fresh one.
	for _, tc := range []struct {
		runID                  string
		files, linesPerFile    int
		totalFiles, totalLines int64
	}{
		{runID: "minor-growth", files: 1, linesPerFile: 9, totalFiles: 4, totalLines: 12},
		{runID: "larger-growth", files: 4, linesPerFile: 1, totalFiles: 8, totalLines: 16},
	} {
		_, changedHead := commitTestFiles(t, f.root, tc.files, tc.linesPerFile, tc.runID)
		if err := l.recordRefusal(ctx, Candidate{
			ItemID: parent, LaneID: "lane-1", RunID: tc.runID,
			Worktree: f.root, BaseSHA: base, HeadSHA: changedHead,
		}, RefusalVerifyNotDone); err != nil {
			t.Fatal(err)
		}
		call := readPendingSplitCall(t, f, parent)
		wantSignal := item.SplitSignal{Signal: item.SplitSignalS1, Files: tc.totalFiles, AddedLines: tc.totalLines, FileLimit: 2, AddedLineLimit: 5}
		if call == nil || call.RunID != tc.runID || call.DonorSHA != changedHead || call.BaseSHA != base ||
			len(call.Signals) != 1 || call.Signals[0] != wantSignal {
			t.Fatalf("%s: split call = %+v, want new %s..%s call with %+v", tc.runID, call, base, changedHead, wantSignal)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := item.AnswerSplitNoSplit(ctx, tx, parent, "design-"+tc.runID, "shared invariant", l.cfg.Now())
			return err
		})
	}
}

func TestSweepRefsProtectsSplitDonorPins(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 2, AddedLineLimit: 5}
	base, head := commitTestFiles(t, f.root, 3, 1, "donor")

	donorRun := "run-donor"
	if err := l.recordRefusal(ctx, Candidate{
		ItemID: parent, LaneID: "lane-1", RunID: donorRun,
		Worktree: f.root, BaseSHA: base, HeadSHA: head,
	}, RefusalVerifyNotDone); err != nil {
		t.Fatal(err)
	}
	// Mark donorRun as a known, examined run so only split-donor protection keeps it.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, "run.allocate", donorRun, map[string]string{"run_id": donorRun, "item_id": parent}, time.Now().UTC()); err != nil {
			return err
		}
		return appendEffect(tx, examinationDoneKind, donorRun, struct{}{}, time.Now().UTC())
	})

	checkPinExists := func(want bool, phase string) {
		t.Helper()
		_, err := os.Stat(filepath.Join(f.root, ".git"))
		_ = err
		out := runGit(t, f.root, "for-each-ref", "--format=%(refname)", pinRef(donorRun))
		got := strings.TrimSpace(out) == pinRef(donorRun)
		if got != want {
			t.Fatalf("%s: donor pin exists=%v, want %v", phase, got, want)
		}
	}

	// 1. Pending split call protects donor pin.
	if _, err := SweepRefs(ctx, RefSweepRequest{Root: f.root, Store: f.storePath, At: l.cfg.Now()}); err != nil {
		t.Fatal(err)
	}
	checkPinExists(true, "pending split call")

	// 2. Open split parent (blocked) still protects donor pin.
	if _, err := FileSplit(ctx, f.root, f.storePath, parent, strings.NewReader(splitExample), l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := SweepRefs(ctx, RefSweepRequest{Root: f.root, Store: f.storePath, At: l.cfg.Now()}); err != nil {
		t.Fatal(err)
	}
	checkPinExists(true, "open split parent")

	// 3. Once parent finishes (landed), SweepRefs prunes the donor pin.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateLanded, parent)
		return err
	})
	if _, err := SweepRefs(ctx, RefSweepRequest{Root: f.root, Store: f.storePath, At: l.cfg.Now()}); err != nil {
		t.Fatal(err)
	}
	checkPinExists(false, "finished split parent")
}

func TestVerifierSplitCallAtGateRefusalSplitsOnlyUnacceptedHeads(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 2, AddedLineLimit: 5}
	base, head := commitTestFiles(t, f.root, 4, 3, "gate-big")
	_, acceptedHead := commitTestFiles(t, f.root, 5, 3, "gate-accepted")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		body, err := json.Marshal(map[string]any{"item_id": parent, "criterion_id": "c1", "verdict": item.VerdictDone, "evaluated_head": acceptedHead, "actor_kind": item.ActorAgent})
		if err != nil {
			return err
		}
		id := parent
		_, err = tx.Append(event.Event{Kind: item.VerdictRecordKind, ObjectType: "item", ObjectID: &id, Payload: body, At: l.cfg.Now()})
		return err
	})

	if err := l.recordRefusal(ctx, Candidate{ItemID: parent, LaneID: "lane-1", RunID: "run-gate-accepted", Worktree: f.root, BaseSHA: base, HeadSHA: acceptedHead}, RefusalGate); err != nil {
		t.Fatal(err)
	}
	if err := l.readStore(ctx, func(r *store.Reader) error {
		calls, err := item.ReadSplitCalls(r, parent)
		if err != nil {
			return err
		}
		if len(calls) != 0 {
			t.Fatalf("verifier-accepted head split at the gate: %+v", calls)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := l.recordRefusal(ctx, Candidate{ItemID: parent, LaneID: "lane-1", RunID: "run-gate-big", Worktree: f.root, BaseSHA: base, HeadSHA: head}, RefusalGate); err != nil {
		t.Fatal(err)
	}
	if err := l.readStore(ctx, func(r *store.Reader) error {
		calls, err := item.ReadSplitCalls(r, parent)
		if err != nil {
			return err
		}
		if len(calls) != 1 || calls[0].DonorSHA != head {
			t.Fatalf("gate refusal over the limit: split calls = %+v, want one on %s", calls, head)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
