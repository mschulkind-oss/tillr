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
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

type s3RedHeavySteps struct {
	*oqgp7ReplaySteps
	judgeRequiredFn func(ctx context.Context, dir, id, selector string) (HeavyCheck, error)
	requiredCalls   []string
}

func (s *s3RedHeavySteps) JudgeRequired(ctx context.Context, dir, id, selector string) (HeavyCheck, error) {
	s.requiredCalls = append(s.requiredCalls, id)
	if s.judgeRequiredFn != nil {
		return s.judgeRequiredFn(ctx, dir, id, selector)
	}
	return HeavyCheck{CheckID: id, Result: "pass"}, nil
}

func writeS3VerdictFile(t *testing.T, root, runID, result string) string {
	t.Helper()
	runDir := RunDir(root, runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"run_id": runID,
		"result": result,
		"checks": []map[string]any{{"check_id": "fast-unit", "result": "pass"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	env := record.Envelope{
		RecordVersion: 1,
		Kind:          "gate.verdict",
		ID:            "verdict-" + runID,
		Producer:      record.Producer{System: "tillr", Utility: "tillr-gate", Version: "1"},
		CreatedAt:     time.Now().UTC(),
		Payload:       payload,
	}
	raw, err := record.Encode(env)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(runDir, GateVerdictRecord)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGatePassedRunsRedHeavyCheckOnTouchedReadsAndLandsDisjoint(t *testing.T) {
	ctx := context.Background()
	f, l := oqgp7Fixture(t, "item-disjoint")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/gate/checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools/gate/checks/heavy-docs.json"), `{"id":"heavy-docs","scope":"tree","tier":"heavy","reads":["docs/"]}`)
	runGit(t, f.root, "add", "tools/gate/checks/heavy-docs.json")
	runGit(t, f.root, "commit", "-qm", "add heavy-docs check")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	// Record heavy.json with heavy-docs red at base.
	commonDir := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--git-common-dir"))
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(f.root, commonDir)
	}
	if err := os.MkdirAll(filepath.Join(commonDir, "tillr-gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(commonDir, "tillr-gate", "heavy.json"), `{"tip_sha":"`+base+`","result":"red","checks":[{"check_id":"heavy-docs","result":"fail","reads":["docs/"]}]}`)

	steps := &s3RedHeavySteps{
		oqgp7ReplaySteps: &oqgp7ReplaySteps{recordingSteps: &recordingSteps{}, storePath: f.storePath},
		judgeRequiredFn: func(_ context.Context, _ string, id, _ string) (HeavyCheck, error) {
			return HeavyCheck{CheckID: id, Result: "fail", Detail: "still red"}, nil
		},
	}
	l.cfg.Steps = steps

	// 1. Disjoint candidate (touches pkg/, not docs/) -> lands as pass-inherited without running heavy-docs.
	lane1 := l.lanePath("lane-1")
	runGit(t, lane1, "reset", "--hard", base)
	if err := os.MkdirAll(filepath.Join(lane1, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane1, "pkg/code.go"), "package pkg\n")
	runGit(t, lane1, "add", "pkg/code.go")
	runGit(t, lane1, "commit", "-qm", "disjoint change")
	head1 := runGit(t, lane1, "rev-parse", "HEAD")

	verdictPath := writeS3VerdictFile(t, f.root, "run-disjoint-1", GatePassed)
	cand1 := Candidate{
		ItemID: "item-disjoint", RunID: "run-disjoint-1", LaneID: "lane-1",
		Worktree: lane1, BaseSHA: base, HeadSHA: head1,
	}
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), cand1.RunID, "", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET state='done' WHERE item_id=?`, cand1.ItemID); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, cand1.RunID, pendingWork{
			Decision: Decision{ItemID: cand1.ItemID, LaneID: cand1.LaneID, RunRequest: &run.Request{RunID: cand1.RunID, ItemID: cand1.ItemID, LaneID: cand1.LaneID, Backend: "fixture"}},
			BaseSHA:  base,
		}, l.cfg.Now())
	})
	var res1 LoopResult
	if _, landed, err := l.verify(ctx, &cand1, &res1, nil); err != nil || !landed {
		t.Fatalf("disjoint verify = (landed=%v, err=%v), want (true, nil)", landed, err)
	}
	if len(steps.requiredCalls) != 0 {
		t.Fatalf("disjoint candidate ran JudgeRequired(%v), want none", steps.requiredCalls)
	}
	rawV, err := os.ReadFile(verdictPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawV), GatePassedInherited) {
		t.Fatalf("verdict file was not promoted to pass-inherited:\n%s", string(rawV))
	}

	// 2. Overlapping candidate (touches docs/) -> runs heavy-docs, fails, holds blocked behind fixer-main-<sha>.
	runGit(t, lane1, "reset", "--hard", base)
	if err := os.MkdirAll(filepath.Join(lane1, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane1, "docs/guide.md"), "# Guide\n")
	runGit(t, lane1, "add", "docs/guide.md")
	runGit(t, lane1, "commit", "-qm", "touch docs")
	head2 := runGit(t, lane1, "rev-parse", "HEAD")

	cand2 := Candidate{
		ItemID: "item-overlap", RunID: "run-overlap-1", LaneID: "lane-1",
		Worktree: lane1, BaseSHA: base, HeadSHA: head2,
	}
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), cand2.RunID, "", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES('item-overlap','Overlap','in-queue',?,'build')`, time.Now().UTC().UnixMilli()); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, cand2.RunID, pendingWork{
			Decision: Decision{ItemID: cand2.ItemID, LaneID: cand2.LaneID, RunRequest: &run.Request{RunID: cand2.RunID, ItemID: cand2.ItemID, LaneID: cand2.LaneID, Backend: "fixture"}},
			BaseSHA:  base,
		}, l.cfg.Now())
	})
	var res2 LoopResult
	if _, landed, err := l.verify(ctx, &cand2, &res2, nil); err != nil || landed {
		t.Fatalf("overlap verify = (landed=%v, err=%v), want (false, nil)", landed, err)
	}
	if len(steps.requiredCalls) != 1 || steps.requiredCalls[0] != "heavy-docs" {
		t.Fatalf("overlap requiredCalls = %v, want [heavy-docs]", steps.requiredCalls)
	}
	if res2.TrunkAcquitted != 1 {
		t.Fatalf("TrunkAcquitted = %d, want 1", res2.TrunkAcquitted)
	}
	st, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var state string
	var waiting *item.WaitingOn
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-overlap'`).Scan(&state); err != nil {
			return err
		}
		waiting, _, err = item.ReadWaitingOn(r, "item-overlap")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if state != StateBlocked || waiting == nil || !strings.HasPrefix(waiting.Waiter, "item:fixer-main-") || !strings.HasPrefix(waiting.Reason, "trunk-already-red:") {
		t.Fatalf("item-overlap state=%q waiting=%+v, want blocked on item:fixer-main-* (trunk-already-red)", state, waiting)
	}
}

func TestGatePassedLandsAsFixWhenRedHeavyCheckPasses(t *testing.T) {
	ctx := context.Background()
	f, l := oqgp7Fixture(t, "item-fix")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/gate/checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools/gate/checks/heavy-docs.json"), `{"id":"heavy-docs","scope":"tree","tier":"heavy","reads":["docs/"]}`)
	runGit(t, f.root, "add", "tools/gate/checks/heavy-docs.json")
	runGit(t, f.root, "commit", "-qm", "add heavy-docs check")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	fixerID := TrunkFixerID(base)
	st, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES(?,'Fix trunk','in-queue',?,'build')`, fixerID, time.Now().UTC().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES(?,'trunk-green','the full gate is green (red: heavy-docs)','not-done','verification-only')`, fixerID)
		return err
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()

	steps := &s3RedHeavySteps{
		oqgp7ReplaySteps: &oqgp7ReplaySteps{recordingSteps: &recordingSteps{}, storePath: f.storePath},
		judgeRequiredFn: func(_ context.Context, _ string, id, _ string) (HeavyCheck, error) {
			return HeavyCheck{CheckID: id, Result: "pass"}, nil
		},
	}
	l.cfg.Steps = steps

	lane1 := l.lanePath("lane-1")
	runGit(t, lane1, "reset", "--hard", base)
	if err := os.MkdirAll(filepath.Join(lane1, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane1, "docs/guide.md"), "# Fixed\n")
	runGit(t, lane1, "add", "docs/guide.md")
	runGit(t, lane1, "commit", "-qm", "fix docs")
	head1 := runGit(t, lane1, "rev-parse", "HEAD")

	cand := Candidate{
		ItemID: "item-fix", RunID: "run-fix-1", LaneID: "lane-1",
		Worktree: lane1, BaseSHA: base, HeadSHA: head1,
	}
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), cand.RunID, "", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET state='done' WHERE item_id=?`, cand.ItemID); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, cand.RunID, pendingWork{
			Decision: Decision{ItemID: cand.ItemID, LaneID: cand.LaneID, RunRequest: &run.Request{RunID: cand.RunID, ItemID: cand.ItemID, LaneID: cand.LaneID, Backend: "fixture"}},
			BaseSHA:  base,
		}, l.cfg.Now())
	})
	var res LoopResult
	if _, landed, err := l.verify(ctx, &cand, &res, nil); err != nil || !landed {
		t.Fatalf("verify = (landed=%v, err=%v), want (true, nil)", landed, err)
	}
	if len(steps.requiredCalls) != 1 || steps.requiredCalls[0] != "heavy-docs" {
		t.Fatalf("requiredCalls = %v, want [heavy-docs]", steps.requiredCalls)
	}
	st2, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	var fixerState string
	if err := st2.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixerID).Scan(&fixerState)
	}); err != nil {
		t.Fatal(err)
	}
	if fixerState != StateResolvedElsewhere {
		t.Fatalf("fixer %s state = %q, want %q", fixerID, fixerState, StateResolvedElsewhere)
	}
}

func TestGatePassedTwoPhaseLandsAsFixAndResolvesFixer(t *testing.T) {
	ctx := context.Background()
	f, l := oqgp7Fixture(t, "item-fix-2p")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/gate/checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools/gate/checks/heavy-docs.json"), `{"id":"heavy-docs","scope":"tree","tier":"heavy","reads":["docs/"]}`)
	runGit(t, f.root, "add", "tools/gate/checks/heavy-docs.json")
	runGit(t, f.root, "commit", "-qm", "add heavy-docs check")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	fixerID := TrunkFixerID(base)
	st, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES(?,'Fix trunk','in-queue',?,'build')`, fixerID, time.Now().UTC().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES(?,'trunk-green','the full gate is green (red: heavy-docs)','not-done','verification-only')`, fixerID)
		return err
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()

	steps := &s3RedHeavySteps{
		oqgp7ReplaySteps: &oqgp7ReplaySteps{recordingSteps: &recordingSteps{}, storePath: f.storePath},
		judgeRequiredFn: func(_ context.Context, _ string, id, _ string) (HeavyCheck, error) {
			return HeavyCheck{CheckID: id, Result: "pass"}, nil
		},
	}
	l.cfg.Steps = steps

	lane1 := l.lanePath("lane-1")
	runGit(t, lane1, "reset", "--hard", base)
	if err := os.MkdirAll(filepath.Join(lane1, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane1, "docs/guide.md"), "# Fixed\n")
	runGit(t, lane1, "add", "docs/guide.md")
	runGit(t, lane1, "commit", "-qm", "fix docs")
	head1 := runGit(t, lane1, "rev-parse", "HEAD")

	cand := Candidate{
		ItemID: "item-fix-2p", RunID: "run-fix-2p-1", LaneID: "lane-1",
		Worktree: lane1, BaseSHA: base, HeadSHA: head1,
	}
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), cand.RunID, "", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET state='done' WHERE item_id=?`, cand.ItemID); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, cand.RunID, pendingWork{
			Decision: Decision{ItemID: cand.ItemID, LaneID: cand.LaneID, RunRequest: &run.Request{RunID: cand.RunID, ItemID: cand.ItemID, LaneID: cand.LaneID, Backend: "fixture"}},
			BaseSHA:  base,
		}, l.cfg.Now())
	})

	var res LoopResult
	if stop, gated, alreadyLanded, err := l.verifyOnly(ctx, &cand, &res, nil); err != nil || stop != "" || !gated || alreadyLanded {
		t.Fatalf("verifyOnly = (stop=%q gated=%v alreadyLanded=%v err=%v), want (\"\", true, false, nil)", stop, gated, alreadyLanded, err)
	}

	// Reload the persisted candidate from candidateGatedKind to verify two-phase landing
	// preserves RedHeavyPassed/RedHeavyFixers and resolves the fixer on landCandidate.
	st2, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	var persisted Candidate
	if err := st2.ReadTx(ctx, func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, candidateGatedKind, cand.RunID).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal([]byte(raw), &persisted)
	}); err != nil {
		st2.Close()
		t.Fatal(err)
	}
	st2.Close()

	if stop, landed, err := l.landCandidate(ctx, persisted, &res, nil); err != nil || stop != "" || !landed {
		t.Fatalf("landCandidate = (stop=%q landed=%v err=%v), want (\"\", true, nil)", stop, landed, err)
	}

	st3, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st3.Close()
	var fixerState string
	if err := st3.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixerID).Scan(&fixerState)
	}); err != nil {
		t.Fatal(err)
	}
	if fixerState != StateResolvedElsewhere {
		t.Fatalf("fixer %s state = %q, want %q", fixerID, fixerState, StateResolvedElsewhere)
	}
}

func TestSettleGatePassedRedHeavySkipsDisjointLeafGoCheck(t *testing.T) {
	ctx := context.Background()
	f, l := oqgp7Fixture(t, "item-disjoint")
	red := ownerCommit(t, f.root, "red.txt")
	const check = "go-test:tools/tillr-drain:./drain:TestRed"
	if _, err := l.fileTrunkFixer(ctx, red, []string{check}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/red_test.go"}}); err != nil {
		t.Fatal(err)
	}
	steps := &s3RedHeavySteps{
		oqgp7ReplaySteps: &oqgp7ReplaySteps{recordingSteps: &recordingSteps{}, storePath: f.storePath},
		judgeRequiredFn: func(context.Context, string, string, string) (HeavyCheck, error) {
			t.Fatal("disjoint candidate reached the focused rerun")
			return HeavyCheck{}, nil
		},
	}
	l.cfg.Steps = steps
	candidate := Candidate{ItemID: "item-disjoint"}
	gate := GateOutcome{Outcome: GatePassed, CandidateChangedPaths: []string{"docs/guide.md", "tools/tillr-item/item/item.go"}}
	held, refused, err := l.settleGatePassedRedHeavy(ctx, &candidate, &gate, &LoopResult{})
	if err != nil || held || refused || candidate.TrunkFixer != nil || gate.Outcome != GatePassedInherited {
		t.Fatalf("settlement: held=%v refused=%v err=%v fixer=%+v outcome=%s", held, refused, err, candidate.TrunkFixer, gate.Outcome)
	}
}
