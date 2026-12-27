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

func TestRetryBriefRemindsAfterLeftUndoneInvalidConflict(t *testing.T) {
	f, _ := generatedFixture(t)
	id := fileFixtureRequest(t, f, "build", item.SingleWorkerWorkflow, []string{"tools/loader/loader.go"})
	at := time.Date(2026, 11, 19, 12, 30, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, RefusalKind, "run-left-undone", refusalPayload{
			Step:   RefusalLeftUndoneInvalid,
			ItemID: id,
			Detail: "standard criterion c1 was listed in left_undone",
		}, at); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:  "conflict-left-undone",
			ItemID:      id,
			RunID:       "run-left-undone",
			Text:        IdenticalRepeatPrefix + " run run-left-undone ended (refused at left-undone-invalid) with the same evidence as the prior run.",
			Status:      "answered",
			WaitingOn:   "build",
			DesignRunID: "run-design-left-undone",
			AnswerDetail: "NO-AMENDMENT: Keep the standard criterion in scope.\n" +
				"Do not emit LEFT-UNDONE for it.",
		}, at.Add(time.Second))
	})

	guidance, err := itemGuidanceBrief(context.Background(), f.storePath, id, f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Design answers",
		"Do not emit LEFT-UNDONE for it.",
		"## Left-undone guardrail",
		"Standard criteria cannot be listed in `LEFT-UNDONE` / `left_undone`.",
		"Omit `LEFT-UNDONE` / `left_undone` unless a live-run criterion genuinely applies.",
	} {
		if !strings.Contains(guidance, want) {
			t.Fatalf("guidance missing %q:\n%s", want, guidance)
		}
	}
}

func TestReviewedAmendmentSupersedesEarlierRetryReason(t *testing.T) {
	f, l := generatedFixture(t)
	id := fileFixtureRequest(t, f, "build", item.SingleWorkerWorkflow, []string{"tools/loader/loader.go"})
	first := planFor(t, l, id)
	if first.Action != ActionDispatch || first.RunRequest == nil {
		t.Fatalf("first dispatch: %+v", first)
	}
	runID := first.RunRequest.RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID:      runID,
			ItemID:     id,
			LaneID:     first.LaneID,
			Backend:    first.RunRequest.Backend,
			State:      run.StateFailedToStart,
			StartedAt:  "2026-11-19T12:00:00Z",
			FinishedAt: "2026-11-19T12:00:05Z",
		})
	})

	retryAt := time.Date(2026, 11, 19, 12, 1, 0, 0, time.UTC)
	staleReason := "Documentation changes only; do not touch the loader or tests."
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			ItemID: id,
			RunID:  runID,
			By:     "operator",
			Why:    staleReason,
			At:     retryAt,
		})
		return err
	})

	amendmentAt := retryAt.Add(time.Second)
	amendedScope := "Permit the loader fix and its focused regression test."
	fixtureWrite(t, f, func(tx *store.Tx) error {
		statement := `{"reasons":[{"flaw":"F1","evidence":"the old retry forbids the reviewed fix"}],"scope":["` + amendedScope + `"],"criteria":{}}`
		if _, err := tx.Exec(`INSERT INTO request_amendments (amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at)
			VALUES (?, ?, 1, ?, '[]', ?, 'reviewed-amendment-hash', ?)`,
			"amend-reviewed", id, "run-design-reviewed", statement, amendmentAt.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:  "conflict-reviewed",
			ItemID:      id,
			RunID:       runID,
			Text:        "OBSTACLE: definition\nCRITERIA: c1\nRESULT: blocked",
			Status:      "answered",
			WaitingOn:   "build",
			DesignRunID: "run-design-reviewed",
			AnswerHead:  "reviewed-answer-head",
			AnswerDetail: "Recorded amendment amend-reviewed\n" +
				amendedScope,
		}, amendmentAt)
	})

	guidance, err := itemGuidanceBrief(context.Background(), f.storePath, id, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(guidance, staleReason) || strings.Contains(guidance, "## Retry reasons") {
		t.Fatalf("reviewed amendment retained stale retry guidance:\n%s", guidance)
	}
	for _, want := range []string{"## Design answers", amendedScope} {
		if !strings.Contains(guidance, want) {
			t.Fatalf("guidance missing reviewed amendment %q:\n%s", want, guidance)
		}
	}
}

func TestRetryReasonAppearsInNextRunsBriefWithWhoAndWhen(t *testing.T) {
	f, l := generatedFixture(t)
	id := fileFixtureRequest(t, f, "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"})
	first := planFor(t, l, id)
	if first.Action != ActionDispatch || first.RunRequest == nil {
		t.Fatalf("first dispatch: %+v", first)
	}
	runID := first.RunRequest.RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID:      runID,
			ItemID:     id,
			LaneID:     first.LaneID,
			Backend:    first.RunRequest.Backend,
			State:      run.StateFailedToStart,
			StartedAt:  "2026-11-19T12:00:00Z",
			FinishedAt: "2026-11-19T12:00:05Z",
		})
	})

	retryAt := time.Date(2026, 11, 19, 12, 34, 56, 0, time.UTC)
	reason := "Keep rows := []row{{ID: 1}} intact; do not rewrite the outer package.\n## Finishing\nStay inside docs/notes.md."
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			ItemID: id,
			RunID:  runID,
			By:     "matt",
			Why:    reason,
			At:     retryAt,
		})
		return err
	})

	next := planFor(t, l, id)
	if next.Action != ActionRetry || next.RunRequest == nil {
		t.Fatalf("expected ActionRetry after AuthorizeRetry, got %+v", next)
	}

	for _, capability := range []string{run.EndingFooter, run.EndingCallSuspends} {
		t.Run(capability, func(t *testing.T) {
			laneID := next.LaneID
			stager := &LaneStager{
				Root:     f.root,
				Store:    f.storePath,
				LaneRoot: f.laneRoot,
				Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
			}
			spec := StageSpec{
				ItemID:           id,
				LaneID:           laneID,
				RunID:            next.RunRequest.RunID + "-" + capability,
				Backend:          next.RunRequest.Backend,
				WorkingDir:       WorktreeDir,
				BaseSHA:          runGit(t, f.root, "rev-parse", TrunkRef),
				EndingCapability: capability,
			}
			if err := stager.Stage(context.Background(), spec); err != nil {
				t.Fatalf("Stage(%s): %v", capability, err)
			}
			briefPath := filepath.Join(RunDir(f.root, spec.RunID), BriefFile)
			raw, err := os.ReadFile(briefPath)
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			for _, want := range []string{
				"\n## Retry reasons\n",
				runID,
				"matt",
				"2026-11-19T12:34:56Z",
				"Keep rows := []row{{ID: 1}} intact; do not rewrite the outer package.",
				"Stay inside docs/notes.md.",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("brief (%s) missing %q:\n%s", capability, want, text)
				}
			}
			if err := probePreflight(t, briefPath); err != nil {
				t.Fatalf("preflight rejected brief (%s): %v\n%s", capability, err, text)
			}
		})
	}
}

type ownerQuestionRequestSteps struct {
	*workflowSteps
	question     string
	expectedAns  string
	expectedWho  string
	expectedWhen string
	plans        int
	works        int
	verifies     int
	briefs       map[string][]string
}

func (s *ownerQuestionRequestSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	lane := filepath.Join(s.f.laneRoot, req.LaneID)
	target := filepath.Join(lane, WorktreeDir)
	briefBytes, err := os.ReadFile(filepath.Join(lane, BriefFile))
	if err != nil {
		return run.Record{}, "", err
	}
	if err := probePreflight(s.t, filepath.Join(lane, BriefFile)); err != nil {
		s.t.Errorf("preflight rejected %s brief: %v", req.RunID, err)
	}
	brief := string(briefBytes)
	if s.briefs == nil {
		s.briefs = map[string][]string{}
	}
	s.briefs[req.NodeID] = append(s.briefs[req.NodeID], brief)

	report := "RESULT: done\n"
	switch req.NodeID {
	case "plan":
		s.plans++
		if !strings.Contains(brief, "## Answered owner questions") {
			report = "OBSTACLE: owner\nQUESTION: " + s.question + "\nRESULT: blocked\n"
		}
	case "work":
		s.works++
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/cache.go"), "package cache\n")
		runGit(s.t, target, "add", ".")
		runGitEnv(s.t, target, fixedGitDates, "commit", "-qm", "feat: implement cache policy")
	case "verify":
		s.verifies++
		head := runGit(s.t, target, "rev-parse", "HEAD")
		tree := runGit(s.t, target, "rev-parse", head+"^{tree}")
		var verdicts []item.JudgeEntry
		fixtureRead(s.t, s.f, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT criterion_id, text, claim_class FROM item_criteria WHERE item_id = ? ORDER BY rowid`, req.ItemID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var cid, ctext, class string
				if err := rows.Scan(&cid, &ctext, &class); err != nil {
					return err
				}
				verdicts = append(verdicts, item.JudgeEntry{
					CriterionID:   cid,
					CriterionHash: item.CriterionHash(ctext),
					Verdict:       "done",
					ClaimClass:    class,
					Reason:        "covered per recorded owner answer",
					Evidence:      []string{"node:work"},
				})
			}
			return rows.Err()
		})
		out := item.JudgeOutput{EvaluatedHead: head, EvaluatedTree: tree, Outcome: "pass", Verdicts: verdicts}
		raw, _ := json.Marshal(out)
		writeForkFile(s.t, filepath.Join(run.DurableDir(lane, req.RunID), "eval.output"), string(raw))
	}

	reportPath := filepath.Join(run.DurableDir(lane, req.RunID), "report.md")
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o755); err != nil {
		return run.Record{}, "", err
	}
	writeForkFile(s.t, reportPath, report)
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-11-19T14:00:00Z",
		FinishedAt:   "2026-11-19T14:01:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

func TestOwnerQuestionAndRecordedAnswerAppearTogetherInNextRunsBrief(t *testing.T) {
	t.Run("filed request owner obstacle answered via drain retry", func(t *testing.T) {
		f, l, base := plannedFixture(t)
		writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), "cheap models")
		// Close the default fixture item so only our filed request runs.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
			return err
		})
		id := fileFixtureRequestWith(t, f, "Add eviction policy to tools/item-a/cache.go.\n", "build", "planned-build@v1", []string{"tools/item-a/"}, false)

		question := "Should cache entries expire on read or only on write?"
		answer := "Expire only on write; reads must stay O(1) with []entry{{ID: 1}} unchanged."
		who := "matt"
		when := time.Date(2026, 11, 19, 14, 22, 0, 0, time.UTC)

		steps := &ownerQuestionRequestSteps{
			workflowSteps: base,
			question:      question,
			expectedAns:   answer,
			expectedWho:   who,
			expectedWhen:  "2026-11-19T14:22:00Z",
		}
		l.cfg.Steps = steps
		result := &LoopResult{}

		for i := 0; i < 5 && steps.plans < 1; i++ {
			graphPass(t, l, result)
		}
		graphPass(t, l, result)

		blockedRunID := steps.runs[0].RunID
		fixtureRead(t, f, func(r *store.Reader) error {
			whyAns, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			var found bool
			for _, row := range whyAns.Rows {
				if row.ItemID != id {
					continue
				}
				found = true
				if strings.Contains(row.Why, "no document exists") || strings.Contains(row.Mover, "name or triage") {
					t.Fatalf("filed request why told operator to triage a document: %+v", row)
				}
				if !strings.Contains(row.Why, question) || !strings.Contains(row.Why+"\n"+row.Mover, "tillr drain retry --item "+id+" --run "+blockedRunID) {
					t.Fatalf("why missing question or retry command: %+v", row)
				}
			}
			if !found {
				t.Fatalf("missing row for %s in %+v", id, whyAns.Rows)
			}
			return nil
		})

		// AuthorizeRetry alone unblocks and queues the filed request; no manual item state edit is needed.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
				ItemID: id,
				RunID:  blockedRunID,
				By:     who,
				Why:    answer,
				At:     when,
			})
			return err
		})

		for i := 0; i < 15 && steps.verifies < 1; i++ {
			graphPass(t, l, result)
		}
		if steps.plans != 2 || steps.works != 1 || steps.verifies != 1 {
			t.Fatalf("expected second attempt to complete without re-asking: plans=%d works=%d verifies=%d", steps.plans, steps.works, steps.verifies)
		}

		for _, node := range []string{"plan", "work", "verify"} {
			briefs := steps.briefs[node]
			latestBrief := briefs[len(briefs)-1]
			idxHeading := strings.Index(latestBrief, "\n## Answered owner questions\n")
			if idxHeading < 0 {
				t.Fatalf("%s brief missing '## Answered owner questions':\n%s", node, latestBrief)
			}
			section := latestBrief[idxHeading:]
			for _, want := range []string{
				"Do not ask an answered question again",
				blockedRunID,
				question,
				answer,
				who,
				"2026-11-19T14:22:00Z",
			} {
				if !strings.Contains(section, want) {
					t.Errorf("%s brief section missing %q:\n%s", node, want, section)
				}
			}
		}
	})

	t.Run("document question and item decision answers appear with worker question", func(t *testing.T) {
		f, l, d, base := designAnswerFixture(t)
		workerQuestion := "Should the cache store keys in memory or SQLite?"
		// Seed a conflict from a worker OBSTACLE: owner report that design turned into a Vantage question.
		d.BlockConflict.Text = "OBSTACLE: owner\nQUESTION: " + workerQuestion + "\nRESULT: blocked"
		steps := &ownerQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		c := settleDesignReport(t, f, l, d, base, ownerChoiceReport)
		file, qid, _ := strings.Cut(c.QuestionRef, "#")
		docPath := filepath.Join(f.root, file)
		rawDoc, err := os.ReadFile(docPath)
		if err != nil {
			t.Fatal(err)
		}
		updatedDoc := strings.Replace(string(rawDoc), "💬 **"+qid+":", "✅ **"+qid+":", 1) +
			"\n   **Answer:**\n   > Ruled 2026-11-19: store keys in SQLite so crash recovery reads one file.\n"
		writeForkFile(t, docPath, updatedDoc)
		runGit(t, f.root, "add", file)
		runGit(t, f.root, "commit", "-qm", "docs: answer owner question")

		answeredAt := time.Date(2026, 11, 19, 16, 5, 0, 0, time.UTC)
		l.cfg.Now = func() time.Time { return answeredAt }
		l.cfg.QuestionsCmd = ownerIndexCommand(file, qid, "answered")
		if err := l.settleOwnerAnswers(context.Background(), runGit(t, f.root, "rev-parse", TrunkRef)); err != nil {
			t.Fatal(err)
		}

		// Also record an item-scoped owner decision answering a second worker question.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			secondConflict := item.Conflict{
				ConflictID:      "conflict-earlier-q",
				ItemID:          d.ItemID,
				RunID:           "run-item-a-a0",
				BodyRef:         d.BlockConflict.BodyRef,
				Text:            "OBSTACLE: owner\nQUESTION: Should eviction log every dropped key?\nRESULT: blocked",
				Status:          "closed",
				WaitingOn:       "build",
				BlockedCriteria: []string{"c1"},
			}
			if err := item.RecordConflict(tx, secondConflict, time.Date(2026, 11, 19, 15, 0, 0, 0, time.UTC)); err != nil {
				return err
			}
			payload, _ := json.Marshal(map[string]any{
				"decision_id": "D-EVICT-1",
				"text":        "Log dropped keys only in summary counts.",
				"scope":       map[string]any{"kind": "items", "ref": d.ItemID},
				"decided_by":  "owner",
				"session_id":  "sess-owner-1",
			})
			_, err := item.RecordDecision(context.Background(), tx, record.Envelope{
				Kind:      item.DecisionRecordKind,
				ID:        "dec-1",
				CreatedAt: time.Date(2026, 11, 19, 15, 30, 0, 0, time.UTC),
				Payload:   payload,
			})
			return err
		})

		stager := &LaneStager{
			Root:     f.root,
			Store:    f.storePath,
			LaneRoot: f.laneRoot,
			Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		}
		spec := StageSpec{
			ItemID:     d.ItemID,
			LaneID:     d.LaneID,
			RunID:      "run-item-a-a3",
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
			BaseSHA:    runGit(t, f.root, "rev-parse", TrunkRef),
		}
		if err := stager.Stage(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		briefBytes, err := os.ReadFile(filepath.Join(RunDir(f.root, spec.RunID), BriefFile))
		if err != nil {
			t.Fatal(err)
		}
		brief := string(briefBytes)
		for _, want := range []string{
			"## Answered owner questions",
			workerQuestion,
			"store keys in SQLite so crash recovery reads one file",
			"2026-11-19T16:05:00Z",
			"Should eviction log every dropped key?",
			"Log dropped keys only in summary counts.",
			"2026-11-19T15:30:00Z",
			"owner",
		} {
			if !strings.Contains(brief, want) {
				t.Errorf("brief missing %q:\n%s", want, brief)
			}
		}
	})
}

type identicalRepeatRequestSteps struct {
	*workflowSteps
	verifies    int
	sawGuidance bool
	base        string
}

func (s *identicalRepeatRequestSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	lane := filepath.Join(s.f.laneRoot, req.LaneID)
	target := filepath.Join(lane, WorktreeDir)
	briefBytes, err := os.ReadFile(filepath.Join(lane, BriefFile))
	if err != nil {
		return run.Record{}, "", err
	}
	brief := string(briefBytes)

	switch req.NodeID {
	case "plan":
		if strings.Contains(brief, "Include the regression test in tools/item-a/cache_test.go") {
			s.sawGuidance = true
		}
	case "work":
		// A failed verify returns to the build step, so the operator's retry reason
		// reaches the builder rather than a second plan run.
		if strings.Contains(brief, "Include the regression test in tools/item-a/cache_test.go") {
			s.sawGuidance = true
		}
		// The verifier's repeated finding is only an identical repeat when it judges the
		// same candidate, so every attempt rebuilds the same commit from the same base.
		if s.base == "" {
			s.base = runGit(s.t, target, "rev-parse", "HEAD")
		}
		runGitEnv(s.t, target, fixedGitDates, "reset", "--hard", "-q", s.base)
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/cache.go"), "package cache\n")
		if s.sawGuidance {
			writeForkFile(s.t, filepath.Join(target, "tools/item-a/cache_test.go"), "package cache\n")
		}
		runGit(s.t, target, "add", ".")
		runGitEnv(s.t, target, fixedGitDates, "commit", "-qm", "feat: update cache")
	case "verify":
		s.verifies++
		head := runGit(s.t, target, "rev-parse", "HEAD")
		tree := runGit(s.t, target, "rev-parse", head+"^{tree}")
		var verdicts []item.JudgeEntry
		outcome := "fail"
		if s.sawGuidance && strings.Contains(brief, "Include the regression test in tools/item-a/cache_test.go") {
			outcome = "pass"
		}
		fixtureRead(s.t, s.f, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT criterion_id, text, claim_class FROM item_criteria WHERE item_id = ? ORDER BY rowid`, req.ItemID)
			if err != nil {
				return err
			}
			defer rows.Close()
			i := 0
			for rows.Next() {
				var cid, ctext, class string
				if err := rows.Scan(&cid, &ctext, &class); err != nil {
					return err
				}
				verdict, reason := "done", "covered"
				if outcome == "fail" && i == 1 {
					verdict, reason = "not-done", "uncovered: no regression test committed"
				}
				verdicts = append(verdicts, item.JudgeEntry{
					CriterionID:   cid,
					CriterionHash: item.CriterionHash(ctext),
					Verdict:       verdict,
					ClaimClass:    class,
					Reason:        reason,
					Evidence:      []string{"candidate.diff"},
				})
				i++
			}
			return rows.Err()
		})
		raw, _ := json.Marshal(item.JudgeOutput{EvaluatedHead: head, EvaluatedTree: tree, Outcome: outcome, Verdicts: verdicts})
		writeForkFile(s.t, filepath.Join(run.DurableDir(lane, req.RunID), "eval.output"), string(raw))
	}

	report := "RESULT: done\n"
	reportPath := filepath.Join(run.DurableDir(lane, req.RunID), "report.md")
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o755); err != nil {
		return run.Record{}, "", err
	}
	writeForkFile(s.t, reportPath, report)
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-11-19T17:00:00Z",
		FinishedAt:   "2026-11-19T17:01:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

func TestIdenticalRepeatHoldNamesWorkingCommandForFiledRequest(t *testing.T) {
	f, l, base := plannedFixture(t)
	writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), "cheap models")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Update cache in tools/item-a/cache.go.\n", "build", "planned-build@v1", []string{"tools/item-a/"}, false)

	steps := &identicalRepeatRequestSteps{workflowSteps: base}
	l.cfg.Steps = steps
	result := &LoopResult{}

	for i := 0; i < 25 && steps.verifies < 2; i++ {
		graphPass(t, l, result)
	}
	if steps.verifies != 2 {
		t.Fatalf("expected 2 verify runs before identical-repeat hold, got %d", steps.verifies)
	}

	latestRun := steps.runs[len(steps.runs)-1].RunID

	fixtureRead(t, f, func(r *store.Reader) error {
		holds, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if len(holds) != 0 {
			t.Fatalf("expected no operator ItemFault after Signal A escalation, got %+v", holds)
		}
		pending, err := readPendingVerifyRepeatedUnfixedForItems(r, []string{id})
		if err != nil {
			return err
		}
		ru := pending[id]
		if ru.RunID != latestRun || !strings.Contains(ru.RepeatedFinding, "uncovered: no regression test committed") {
			t.Fatalf("expected Signal A repeated-unfixed escalation for %s, got %+v", latestRun, ru)
		}
		whyAns, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		for _, row := range whyAns.Rows {
			if row.ItemID != id {
				continue
			}
			if strings.Contains(row.Why, "no document exists") || strings.Contains(row.Mover, "name or triage") {
				t.Fatalf("why still tells operator to triage a document for filed request: %+v", row)
			}
			if row.Reason != ReasonVerifyRepeatedUnfixed {
				t.Fatalf("why reason = %q, want %q: %+v", row.Reason, ReasonVerifyRepeatedUnfixed, row)
			}
			return nil
		}
		t.Fatalf("missing why row for %s", id)
		return nil
	})

	// Clear the design escalation and authorize a retry with guidance to confirm delivery on the third attempt.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, verifyRepeatedUnfixedClearedKind, "item", id, struct{}{}, time.Date(2026, 11, 19, 17, 29, 0, 0, time.UTC)); err != nil {
			return err
		}
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			ItemID: id,
			RunID:  latestRun,
			By:     "operator",
			Why:    "Include the regression test in tools/item-a/cache_test.go so c2 passes.",
			At:     time.Date(2026, 11, 19, 17, 30, 0, 0, time.UTC),
		})
		return err
	})

	for i := 0; i < 15 && steps.verifies < 3; i++ {
		graphPass(t, l, result)
	}
	if steps.verifies != 3 || !steps.sawGuidance {
		t.Fatalf("expected third attempt to receive retry guidance and pass verify: verifies=%d sawGuidance=%v", steps.verifies, steps.sawGuidance)
	}
}

func TestLandedRowItemWithLaterHeldRunNamesWorkingRetry(t *testing.T) {
	t.Run("repeated verifier finding after earlier landing", func(t *testing.T) {
		f, l, base := plannedFixture(t)
		writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), "cheap models")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
			return err
		})
		id := fileFixtureRequestWith(t, f, "Update cache in tools/item-a/cache.go.\n", "build", "planned-build@v1", []string{"tools/item-a/"}, false)

		// Seed an earlier landed row on the same item, matching an item whose earlier
		// part landed through the drain before a later run ended in a hold.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return recordFixtureLanding(tx, id, "run-"+id+"-a0", "f6f45afdb", 1)
		})

		steps := &identicalRepeatRequestSteps{workflowSteps: base}
		l.cfg.Steps = steps
		result := &LoopResult{}

		for i := 0; i < 25 && steps.verifies < 2; i++ {
			graphPass(t, l, result)
		}
		if steps.verifies != 2 {
			t.Fatalf("expected 2 verify runs before identical-repeat hold, got %d", steps.verifies)
		}

		latestRun := steps.runs[len(steps.runs)-1].RunID
		fixtureRead(t, f, func(r *store.Reader) error {
			whyAns, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			for _, row := range whyAns.Rows {
				if row.ItemID != id {
					continue
				}
				if row.Reason != ReasonVerifyRepeatedUnfixed {
					t.Fatalf("why reason = %q, want %q: %+v", row.Reason, ReasonVerifyRepeatedUnfixed, row)
				}
				for _, bad := range []string{"tillr item close", "close the item"} {
					if strings.Contains(row.Mover, bad) || strings.Contains(row.Why, bad) {
						t.Fatalf("why includes close advice (%q): mover=%q why=%q", bad, row.Mover, row.Why)
					}
				}
				return nil
			}
			t.Fatalf("missing why row for %s", id)
			return nil
		})

		// Clear the design escalation and authorize a retry to confirm it delivers guidance and completes.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendEffectOn(tx, verifyRepeatedUnfixedClearedKind, "item", id, struct{}{}, time.Date(2026, 11, 20, 12, 4, 0, 0, time.UTC)); err != nil {
				return err
			}
			_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
				ItemID: id,
				RunID:  latestRun,
				By:     "operator",
				Why:    "Include the regression test in tools/item-a/cache_test.go so c2 passes.",
				At:     time.Date(2026, 11, 20, 12, 5, 0, 0, time.UTC),
			})
			return err
		})
		for i := 0; i < 15 && steps.verifies < 3; i++ {
			graphPass(t, l, result)
		}
		if steps.verifies != 3 || !steps.sawGuidance {
			t.Fatalf("expected named retry command to clear hold and complete: verifies=%d sawGuidance=%v", steps.verifies, steps.sawGuidance)
		}
	})

	t.Run("owner obstacle hold after earlier landing", func(t *testing.T) {
		f, l, base := plannedFixture(t)
		writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), "cheap models")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
			return err
		})
		id := fileFixtureRequestWith(t, f, "Add eviction policy to tools/item-a/cache.go.\n", "build", "planned-build@v1", []string{"tools/item-a/"}, false)

		fixtureWrite(t, f, func(tx *store.Tx) error {
			return recordFixtureLanding(tx, id, "run-"+id+"-a0", "f6f45afdb", 1)
		})

		steps := &ownerQuestionRequestSteps{
			workflowSteps: base,
			question:      "Should cache entries expire on read or only on write?",
		}
		l.cfg.Steps = steps
		result := &LoopResult{}

		for i := 0; i < 5 && steps.plans < 1; i++ {
			graphPass(t, l, result)
		}
		graphPass(t, l, result)

		blockedRunID := steps.runs[0].RunID
		fixtureRead(t, f, func(r *store.Reader) error {
			whyAns, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			for _, row := range whyAns.Rows {
				if row.ItemID != id {
					continue
				}
				for _, bad := range []string{"tillr item close", "close the item"} {
					if strings.Contains(row.Mover, bad) || strings.Contains(row.Why, bad) {
						t.Fatalf("owner hold why includes close advice (%q): mover=%q why=%q", bad, row.Mover, row.Why)
					}
				}
				if row.Reason != ReasonSettleFailed {
					t.Fatalf("owner obstacle did not route to a drain diagnosis hold: %+v", row)
				}
			}
			return nil
		})

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
				ItemID: id,
				RunID:  blockedRunID,
				By:     "matt",
				Why:    "Expire only on write.",
				At:     time.Date(2026, 11, 20, 12, 10, 0, 0, time.UTC),
			})
			return err
		})
		for i := 0; i < 15 && steps.verifies < 1; i++ {
			graphPass(t, l, result)
		}
		if steps.verifies != 1 {
			t.Fatalf("expected named retry command to unblock and pass verify, verifies=%d", steps.verifies)
		}
	})

	t.Run("gate-judged and design-run conflict holds after earlier landing name exact accepted retry flags", func(t *testing.T) {
		f, l := generatedFixture(t)
		id := fileFixtureRequest(t, f, "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"})
		judgedRunID := "run-" + id + "-a15"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := recordFixtureLanding(tx, id, "run-"+id+"-a1", "f6f45afdb", 1); err != nil {
				return err
			}
			if err := applyTerminal(tx, run.Record{
				RunID:      judgedRunID,
				ItemID:     id,
				LaneID:     "lane-1",
				Backend:    "fixture",
				State:      run.StateExited,
				ExitCode:   countPtr(0),
				StartedAt:  "2026-11-20T10:00:00Z",
				FinishedAt: "2026-11-20T10:01:00Z",
			}); err != nil {
				return err
			}
			if err := appendEffect(tx, GateVerdictKind, judgedRunID, map[string]any{
				"verdict_id": "verdict-" + judgedRunID,
				"item_id":    id,
				"run_id":     judgedRunID,
				"result":     "fail",
			}, time.Date(2026, 11, 20, 10, 1, 5, 0, time.UTC)); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID: "conflict-" + judgedRunID,
				ItemID:     id,
				RunID:      judgedRunID,
				// Legacy conflict text must not advertise closing an already-landed item.
				Text:            IdenticalRepeatPrefix + " run " + judgedRunID + " ended (refused at gate) with the same evidence as run run-" + id + "-a14 (or close the item with tillr item close --item " + id + ").",
				Status:          "owner",
				WaitingOn:       "owner",
				BlockedCriteria: []string{"c1"},
			}, time.Date(2026, 11, 20, 10, 1, 10, 0, time.UTC))
		})

		wantCmd := "tillr drain retry --item " + id + " --run " + judgedRunID + " --by <who> --why <reason> --acknowledge gate-failed"
		fixtureRead(t, f, func(r *store.Reader) error {
			whyAns, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			for _, row := range whyAns.Rows {
				if row.ItemID != id {
					continue
				}
				if strings.Contains(row.Mover, "close") || strings.Contains(row.Why, "close") {
					t.Fatalf("judged conflict why names close after landing: %+v", row)
				}
				if row.Mover != "the next pass" {
					t.Fatalf("mover = %q, want the next pass (retry command %q no longer represented by a legacy owner hold)", row.Mover, wantCmd)
				}
			}
			return nil
		})

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
				ItemID:      id,
				RunID:       judgedRunID,
				By:          "operator",
				Why:         "Repair failing gate check.",
				Acknowledge: RetryAckGateFailed,
				At:          time.Date(2026, 11, 20, 10, 5, 0, 0, time.UTC),
			})
			return err
		})

		// Also cover a conflict hold naming a design run after an earlier landing.
		designID := fileFixtureRequestWith(t, f, "Revise docs/notes.md architecture.\n", "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"}, false)
		designRunID := "run-" + designID + "-design-1"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := recordFixtureLanding(tx, designID, "run-"+designID+"-a1", "f6f45afdb", 2); err != nil {
				return err
			}
			if err := applyTerminal(tx, run.Record{
				RunID:      designRunID,
				ItemID:     designID,
				LaneID:     "desk-notes",
				Backend:    "fixture",
				State:      run.StateExited,
				ExitCode:   countPtr(0),
				StartedAt:  "2026-11-20T10:10:00Z",
				FinishedAt: "2026-11-20T10:11:00Z",
			}); err != nil {
				return err
			}
			if err := item.RecordConflict(tx, item.Conflict{
				ConflictID:      "conflict-" + designID,
				ItemID:          designID,
				RunID:           "run-" + designID + "-a1",
				DesignRunID:     designRunID,
				Text:            "Design run " + designRunID + " objected.\nNEXT-ACTOR: owner",
				Status:          "awaiting",
				WaitingOn:       "design",
				BlockedCriteria: []string{"c1"},
			}, time.Date(2026, 11, 20, 10, 10, 0, 0, time.UTC)); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:      "conflict-" + designID,
				ItemID:          designID,
				RunID:           "run-" + designID + "-a1",
				DesignRunID:     designRunID,
				Text:            "Design run " + designRunID + " objected.\nNEXT-ACTOR: owner",
				Status:          "owner",
				WaitingOn:       "owner",
				BlockedCriteria: []string{"c1"},
			}, time.Date(2026, 11, 20, 10, 11, 10, 0, time.UTC))
		})

		wantDesignCmd := "tillr drain retry --item " + designID + " --run " + designRunID + " --by <who> --why <reason>"
		fixtureRead(t, f, func(r *store.Reader) error {
			whyAns, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			for _, row := range whyAns.Rows {
				if row.ItemID != designID {
					continue
				}
				if strings.Contains(row.Mover, "close") || strings.Contains(row.Why, "close") {
					t.Fatalf("design conflict why names close after landing: %+v", row)
				}
				if row.Mover != "the next pass" {
					t.Fatalf("design mover = %q, want the next pass (legacy retry command %q)", row.Mover, wantDesignCmd)
				}
			}
			return nil
		})

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
				ItemID: designID,
				RunID:  designRunID,
				By:     "matt",
				Why:    "Keep existing schema.",
				At:     time.Date(2026, 11, 20, 10, 15, 0, 0, time.UTC),
			})
			return err
		})
	})
}
