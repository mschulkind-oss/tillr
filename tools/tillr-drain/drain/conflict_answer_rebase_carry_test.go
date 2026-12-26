package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const carryDoc = "docs/design/item-a.md"

// carryDesign is a live design document (open stage) so the design fact audit would run.
func carryDesign(body string) string {
	return "---\nstage: open\n---\n# Clarify item-a\n\n- **c1:** " + body + "\n"
}

// carryFixture is a conflict-answer answer commit on the lane whose check dispatched on it,
// with the check's verdict still unwritten.
type carryFixture struct {
	f          refusalLoopFixture
	l          *Loop
	lane       string
	checkDec   Decision
	base       string
	answerHead string
}

func newCarryFixture(t *testing.T) carryFixture {
	t.Helper()
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = &landingDesignSteps{root: f.root, storePath: f.storePath}
	d, base := seedAnswerNodeDispatch(t, f, l, carryDoc)

	lane := l.lanePath(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	if err := os.MkdirAll(filepath.Join(lane, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, carryDoc), carryDesign("the helper is `LiveHelper`."))
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer")
	answerHead := runGit(t, lane, "rev-parse", "HEAD")

	ansRec := makeTerminalRunRecord(t, d, "Answered.\nRESULT: done\n", l.cfg.Now().UTC())
	if handled, err := l.settleNode(context.Background(), d, ansRec, "Answered.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v)", handled, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})
	if stop, err := l.pass(context.Background(), &LoopResult{}); err != nil || stop != "" {
		t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &LoopResult{})

	s := openFixture(t, f.storePath)
	defer s.Close()
	var checkDec Decision
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		checkDec = works["item-a"].Decision
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if checkDec.RunRequest.RunID == "" || checkDec.NodeBaseSHA != answerHead {
		t.Fatalf("check dispatch run=%q node_base=%s, want audited head %s", checkDec.RunRequest.RunID, checkDec.NodeBaseSHA, answerHead)
	}
	return carryFixture{f: f, l: l, lane: lane, checkDec: checkDec, base: base, answerHead: answerHead}
}

// writeVerdict records the check's verdict and the base it audited from, as the check run does.
func (cf carryFixture) writeVerdict(t *testing.T, v conflictcheck.Verdict) {
	t.Helper()
	runID := cf.checkDec.RunRequest.RunID
	if err := os.MkdirAll(RunDir(cf.f.root, runID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(cf.f.root, runID), ItemBaseSHAFile), []byte(cf.base+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nodeOutputsDir(cf.f.root, runID), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeOutputsDir(cf.f.root, runID), "verdict"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// rebaseLane moves trunk one commit forward, then replays the lane's commits onto the new
// tip, as the drain's pre-land rebase does. It returns the new trunk tip and the new head.
func (cf carryFixture) rebaseLane(t *testing.T, commits ...string) (string, string) {
	t.Helper()
	writeForkFile(t, filepath.Join(cf.f.root, "trunk-only.txt"), "trunk moved\n")
	runGit(t, cf.f.root, "add", ".")
	runGit(t, cf.f.root, "commit", "-qm", "trunk moves")
	newTip := runGit(t, cf.f.root, "rev-parse", "HEAD")
	runGit(t, cf.lane, "checkout", "-q", "--detach", newTip)
	for _, c := range commits {
		runGit(t, cf.lane, "cherry-pick", c)
	}
	return newTip, runGit(t, cf.lane, "rev-parse", "HEAD")
}

// designAuditAfterPostGate builds the post-gate candidate for c and classifies it.
func (cf carryFixture) designAuditAfterPostGate(t *testing.T, c Candidate) (reviewrules.Candidate, reviewrules.Classification) {
	t.Helper()
	cand, err := cf.l.postGateCandidate(context.Background(), c, reviewrules.StageFinalMerge)
	if err != nil {
		t.Fatalf("postGateCandidate: %v", err)
	}
	return cand, reviewrules.ClassifyCandidate(nil, settings.Review{}, cand)
}

func (cf carryFixture) candidate(baseSHA, headSHA, rebasedFrom string) Candidate {
	return Candidate{
		ItemID:          cf.checkDec.ItemID,
		LaneID:          cf.checkDec.LaneID,
		RunID:           cf.checkDec.RunRequest.RunID,
		Worktree:        cf.lane,
		BaseSHA:         baseSHA,
		HeadSHA:         headSHA,
		RebasedFromHead: rebasedFrom,
	}
}

func TestConflictAnswerPassCarriesAcrossCleanRebaseSkipsDesignAudit(t *testing.T) {
	cf := newCarryFixture(t)
	cf.writeVerdict(t, conflictcheck.Verdict{Verdict: conflictcheck.OutcomePass, ReadPaths: []string{carryDoc}})
	newTip, head := cf.rebaseLane(t, cf.answerHead)

	c := cf.candidate(newTip, head, cf.answerHead)
	cand, cls := cf.designAuditAfterPostGate(t, c)
	if len(cand.Artifacts) != 1 || !cand.Artifacts[0].Passed || cand.Artifacts[0].HeadSHA != head {
		t.Fatalf("artifacts = %+v, want one passing artifact bound to rebased head %s", cand.Artifacts, head)
	}
	if cls.DesignAudit.Triggered {
		t.Fatalf("DesignAudit triggered after clean rebase of passing check: %+v", cls.DesignAudit)
	}
}

func TestConflictAnswerRunsDesignAuditWhenRebasedDiffChanges(t *testing.T) {
	cf := newCarryFixture(t)
	cf.writeVerdict(t, conflictcheck.Verdict{Verdict: conflictcheck.OutcomePass, ReadPaths: []string{carryDoc}})
	newTip, _ := cf.rebaseLane(t, cf.answerHead)

	// A post-rebase change the check never saw: the rebased tree no longer matches a clean replay.
	writeForkFile(t, filepath.Join(cf.lane, carryDoc), carryDesign("the helper is `OtherHelper`."))
	runGit(t, cf.lane, "commit", "-qam", "edit after rebase")
	changed := runGit(t, cf.lane, "rev-parse", "HEAD")

	c := cf.candidate(newTip, changed, cf.answerHead)
	cand, cls := cf.designAuditAfterPostGate(t, c)
	if len(cand.Artifacts) != 1 || cand.Artifacts[0].HeadSHA == changed {
		t.Fatalf("artifacts = %+v, want no artifact bound to changed head %s", cand.Artifacts, changed)
	}
	if !cls.DesignAudit.Triggered {
		t.Fatalf("DesignAudit skipped for a rebased diff that changed: %+v", cls.DesignAudit)
	}
}

func TestConflictAnswerRunsDesignAuditWhenCheckDidNotPass(t *testing.T) {
	cf := newCarryFixture(t)
	cf.writeVerdict(t, conflictcheck.Verdict{Verdict: conflictcheck.OutcomeContradiction, ReadPaths: []string{carryDoc}})
	newTip, head := cf.rebaseLane(t, cf.answerHead)

	c := cf.candidate(newTip, head, cf.answerHead)
	cand, cls := cf.designAuditAfterPostGate(t, c)
	if len(cand.Artifacts) != 1 || cand.Artifacts[0].Passed {
		t.Fatalf("artifacts = %+v, want one failing artifact", cand.Artifacts)
	}
	if !cls.DesignAudit.Triggered {
		t.Fatalf("DesignAudit skipped although the check did not pass: %+v", cls.DesignAudit)
	}
}

func TestConflictAnswerCorrectionsFixupCarriesAcrossCleanRebase(t *testing.T) {
	cf := newCarryFixture(t)
	writeForkFile(t, filepath.Join(cf.lane, carryDoc), carryDesign("the helper is `LiveHelper2`."))
	runGit(t, cf.lane, "commit", "-qam", "mechanical correction")
	fixup := runGit(t, cf.lane, "rev-parse", "HEAD")
	if parent := runGit(t, cf.lane, "rev-parse", fixup+"^"); parent != cf.answerHead {
		t.Fatalf("fixup parent = %s, want checked head %s", parent, cf.answerHead)
	}
	cf.writeVerdict(t, conflictcheck.Verdict{
		Verdict:     conflictcheck.OutcomeContradiction,
		ReadPaths:   []string{carryDoc},
		Corrections: []conflictcheck.Correction{{Path: carryDoc, Old: "LiveHelper", New: "LiveHelper2"}},
	})
	newTip, head := cf.rebaseLane(t, cf.answerHead, fixup)

	c := cf.candidate(newTip, head, fixup)
	cand, cls := cf.designAuditAfterPostGate(t, c)
	if len(cand.Artifacts) != 1 || !cand.Artifacts[0].Passed || cand.Artifacts[0].HeadSHA != head {
		t.Fatalf("artifacts = %+v, want one passing artifact bound to rebased fixup %s", cand.Artifacts, head)
	}
	if cls.DesignAudit.Triggered {
		t.Fatalf("DesignAudit triggered after clean rebase of corrections fixup: %+v", cls.DesignAudit)
	}
}
