package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// wantRequestCriteria are the four fixed request criteria texts, copied verbatim from
// requestCriteria in tools/tillr-item/item/request.go (unexported, so not importable here).
var wantRequestCriteria = []string{
	"The change does what the request's words ask, and nothing the words do not ask for is changed.",
	"The change is verified the way this repository's rules require for its kind: new or changed behavior has a test in the same commit, and each changed Markdown document passes `uvx vantage-check` on that file.",
	"No `<!-- tillr: item … -->` comment is added, edited or relied on: the item finishes with no document block.",
	"Nothing only the owner can decide is guessed: such a decision is left to the owner, with a question and its options, not settled in the change.",
}

// deliverableProcedure is the tracked 3-step checklist: two reproduction runs and one scenario run.
const deliverableProcedure = `{
  "checklist": "deliverable-procedure",
  "version": 1,
  "summary": "Two reproduction runs and one scenario run before the deliverable lands.",
  "steps": [
    {"id": "repro-base", "text": "Reproduction run one: run the failing case on the unmodified base and record its output.", "claim_class": "verification-only"},
    {"id": "repro-change", "text": "Reproduction run two: run the same case with the change applied and record its output.", "claim_class": "verification-only"},
    {"id": "scenario-run", "text": "Scenario run: run the end-to-end scenario against the change and record scenario: executed in tools/item-a/result.txt.", "claim_class": "verification-only"}
  ]
}
`

// scenarioMarker is what the resumed builder writes once it has executed the scenario run.
const scenarioMarker = "scenario: executed"

// briefCriterionLine matches one criterion line judge.go writes into the judge brief.
var briefCriterionLine = regexp.MustCompile(`(?m)^- (c[0-9]+): .* \(claim_class=([^,]+), criterion_hash=([^)]+)\)$`)

// checklistVerifySteps builds the candidate and judges it from the judge brief alone. The
// scenario step c7 is done only when the candidate's result file carries the scenario marker.
type checklistVerifySteps struct {
	*workflowSteps
	works    int
	verifies int
	workRuns []run.Request
}

func (s *checklistVerifySteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	lane := filepath.Join(s.f.laneRoot, req.LaneID)
	target := filepath.Join(lane, WorktreeDir)
	report := "RESULT: done\n"
	switch req.NodeID {
	case "plan":
	case "work":
		s.works++
		s.workRuns = append(s.workRuns, req)
		if s.works == 2 && !strings.Contains(req.ResumePrompt, "c7: scenario run was not executed") {
			s.t.Errorf("resumed work prompt lacks the c7 finding:\n%s", req.ResumePrompt)
		}
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		body, msg := "work 1\n", "work 1"
		if s.works == 2 {
			body, msg = "work 1\n"+scenarioMarker+"\n", "work 2: execute scenario"
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), body)
		runGit(s.t, target, "add", ".")
		runGitEnv(s.t, target, fixedGitDates, "commit", "-qm", msg)
	case "verify":
		s.verifies++
		head := runGit(s.t, target, "rev-parse", "HEAD")
		tree := runGit(s.t, target, "rev-parse", head+"^{tree}")
		brief, err := os.ReadFile(requestBriefPath(s.f.laneRoot, req))
		if err != nil {
			return run.Record{}, "", err
		}
		lines := briefCriterionLine.FindAllStringSubmatch(string(brief), -1)
		if len(lines) != 7 {
			s.t.Errorf("judge brief lists %d criteria, want 7 (c1..c7):\n%s", len(lines), brief)
		}
		result, _ := os.ReadFile(filepath.Join(target, "tools/item-a/result.txt"))
		executed := strings.Contains(string(result), scenarioMarker)
		var verdicts []item.JudgeEntry
		for _, m := range lines {
			cid, class, hash := m[1], m[2], m[3]
			entry := item.JudgeEntry{
				CriterionID: cid, CriterionHash: hash, Verdict: item.VerdictDone,
				ClaimClass: class, Reason: "verified", Evidence: []string{"candidate.diff"},
			}
			if cid == "c7" && !executed {
				entry.Verdict = item.VerdictNotDone
				entry.Reason = "scenario run was not executed"
				entry.Findings = item.VerdictFindings{{Kind: "gap", Case: "scenario run was not executed", Paths: []string{"file:tools/item-a/result.txt"}}}
			}
			verdicts = append(verdicts, entry)
		}
		outcome := "fail"
		if executed {
			outcome = "pass"
		}
		raw, _ := json.Marshal(item.JudgeOutput{EvaluatedHead: head, EvaluatedTree: tree, Outcome: outcome, Verdicts: verdicts})
		writeForkFile(s.t, filepath.Join(run.DurableDir(lane, req.RunID), "eval.output"), string(raw))
	default:
		return run.Record{}, "", fmt.Errorf("unexpected node %s", req.NodeID)
	}
	path := filepath.Join(run.DurableDir(lane, req.RunID), "report.md")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return run.Record{}, "", err
	}
	writeForkFile(s.t, path, report)
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

// fileChecklistRequest files the request through the filing writer with the loaded checklists.
func fileChecklistRequest(t *testing.T, f refusalLoopFixture, checklists []item.Checklist) string {
	t.Helper()
	var id string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		env, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
			Words: []byte(requestWords), Title: "Remove the index cache", Seat: "build", Workflow: "planned-build@v1", Paths: requestFence,
			Checklists: checklists, Destination: item.Destination{To: "first"}, At: time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), By: "owner", Via: "cli",
		})
		id = env.ID
		return err
	})
	return id
}

type checklistShowView struct {
	Criteria []struct {
		CriterionID string `json:"criterion_id"`
		Text        string `json:"text"`
		State       string `json:"state"`
		ClaimClass  string `json:"claim_class"`
	} `json:"criteria"`
	Checklists []item.AppliedChecklist `json:"checklists"`
}

func TestRequestChecklistShowsThreeStepsAndVerifyRefusesUnmetStep(t *testing.T) {
	f, l, base := plannedFixture(t)
	declareWorkerResumeFixture(t, l)
	l.cfg.Policy.Backends["reviewer"] = Backend{Adapter: l.cfg.Policy.Backends["fixture"].Adapter, Model: "review-model"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/checklists"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/checklists/deliverable-procedure.json"), deliverableProcedure)
	runGit(t, f.root, "add", "config/tillr/checklists")
	checklists, err := item.ReadChecklists(f.root, []string{"deliverable-procedure"})
	if err != nil {
		t.Fatal(err)
	}
	id := fileChecklistRequest(t, f, checklists)
	base.firstHead = runGit(t, f.root, "rev-parse", TrunkRef)
	trunkBefore := base.firstHead
	steps := &checklistVerifySteps{workflowSteps: base}
	l.cfg.Steps = steps
	result := &LoopResult{}

	// Assertion 1: item.Show materializes the fixed four and the three checklist steps.
	fixtureRead(t, f, func(r *store.Reader) error {
		env, err := item.Show(r, id, f.root)
		if err != nil {
			return err
		}
		var shown checklistShowView
		if err := json.Unmarshal(env.Payload, &shown); err != nil {
			return err
		}
		if len(shown.Criteria) != 7 {
			t.Fatalf("show lists %d criteria, want 7", len(shown.Criteria))
		}
		wantText := make([]string, 0, 7)
		wantText = append(wantText, wantRequestCriteria...)
		for _, st := range checklists[0].Steps {
			wantText = append(wantText, st.Text)
		}
		for i, c := range shown.Criteria {
			if c.CriterionID != fmt.Sprintf("c%d", i+1) {
				t.Errorf("criterion %d id = %q, want c%d", i, c.CriterionID, i+1)
			}
			if c.Text != wantText[i] {
				t.Errorf("%s text = %q, want %q", c.CriterionID, c.Text, wantText[i])
			}
			if i >= 4 && (c.State != "" || c.ClaimClass != item.ClaimVerification) {
				t.Errorf("%s state=%q claim_class=%q, want unset state and %s", c.CriterionID, c.State, c.ClaimClass, item.ClaimVerification)
			}
		}
		if len(shown.Checklists) != 1 || shown.Checklists[0].Name != "deliverable-procedure" {
			t.Fatalf("checklists provenance = %+v, want deliverable-procedure", shown.Checklists)
		}
		if shown.Checklists[0].SHA256 != checklists[0].SHA256 || shown.Checklists[0].SHA256 == "" {
			t.Errorf("checklist sha256 = %q, want %q", shown.Checklists[0].SHA256, checklists[0].SHA256)
		}
		if got := strings.Join(shown.Checklists[0].CriterionIDs, ","); got != "c5,c6,c7" {
			t.Errorf("checklist criterion_ids = %s, want c5,c6,c7", got)
		}
		return nil
	})

	// Assertion 2: the first verify refuses the candidate because c7 is unmet.
	for i := 0; i < 15 && steps.verifies < 1; i++ {
		graphPass(t, l, result)
	}
	if steps.verifies != 1 {
		t.Fatalf("first verify did not run")
	}
	if steps.gates != 0 {
		t.Errorf("candidate entered the landing gate %d times after an unmet step, want 0", steps.gates)
	}
	if got := runGit(t, f.root, "rev-parse", TrunkRef); got != trunkBefore {
		t.Errorf("TrunkRef advanced to %s on the refused candidate, want %s", got, trunkBefore)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var refusals int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.refusal' AND json_valid(payload) AND json_extract(payload,'$.item_id')=? AND json_extract(payload,'$.step')=?`, id, "verify-not-done").Scan(&refusals); err != nil {
			return err
		}
		if refusals < 1 {
			t.Errorf("no drain.refusal with step verify-not-done for %s", id)
		}
		var c7State string
		if err := r.QueryRow(`SELECT state FROM item_criteria WHERE item_id=? AND criterion_id='c7'`, id).Scan(&c7State); err != nil {
			return err
		}
		if c7State != "" {
			t.Errorf("c7 state = %q after refusal, want unretired (empty)", c7State)
		}
		return nil
	})

	// The unmet c7 finding returns to the builder: the resumed work run lands the marker, and
	// the next verify passes every criterion.
	for i := 0; i < 30 && result.Landed == 0; i++ {
		graphPass(t, l, result)
	}
	if result.Landed != 1 {
		t.Fatalf("candidate did not land after the resumed builder satisfied c7: result=%+v", result)
	}
	if steps.works != 2 || steps.verifies != 2 {
		t.Errorf("works=%d verifies=%d, want 2 each", steps.works, steps.verifies)
	}
	if steps.gates != 1 {
		t.Errorf("gate ran %d times, want 1", steps.gates)
	}
	if got := runGit(t, f.root, "rev-parse", TrunkRef); got == trunkBefore {
		t.Errorf("TrunkRef did not advance on landing")
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var done int
		if err := r.QueryRow(`SELECT COUNT(*) FROM item_criteria WHERE item_id=? AND criterion_id IN ('c1','c2','c3','c4','c5','c6','c7') AND state='done'`, id).Scan(&done); err != nil {
			return err
		}
		if done != 7 {
			t.Errorf("%d of 7 item_criteria rows are done, want 7", done)
		}
		return nil
	})
}
