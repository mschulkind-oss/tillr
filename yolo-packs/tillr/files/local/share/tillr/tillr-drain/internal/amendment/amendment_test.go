package amendment

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), t.TempDir()+"/store.sqlite", true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestBriefBuildersIncludeSavedWordsFlawsCriteriaEarlierAndDiff(t *testing.T) {
	t.Parallel()
	ctx := BriefContext{
		Call: item.RewriteCall{
			CallID:   "call-item-1-1",
			ItemID:   "item-1",
			Caller:   item.RewriteCallerOperator,
			Flaws:    []string{"F2", "F3"},
			Evidence: "c5 asks for unrecorded cause",
		},
		RequestWords: "Fix the cache.\nState what interrupted the first run.",
		Criteria: []Criterion{
			{CriterionID: "c1", Text: "Standard 1"},
			{CriterionID: "c5", Text: "State what interrupted the first run", State: ""},
			{CriterionID: "c6", Text: "Frozen criterion", State: "fail"},
		},
		EarlierAmendments: []item.Amendment{
			{
				AmendmentID: "amend-item-1-1",
				Seq:         1,
				DesignRunID: "run-design-0",
				Statement: item.AmendmentStatement{
					Reasons: []item.AmendmentReason{{Flaw: "F3", Evidence: "tree has 1 file"}},
					Scope:   []string{"Only touch cache.go"},
				},
			},
		},
		Flaws:               item.RequestFlaws(),
		CandidateDiff:       "diff --git a/cache.go b/cache.go\n+ok",
		LastRejectionReason: "quote mismatch",
		DurableDir:          "/tmp/durable",
	}
	task := BriefTask(ctx)
	for _, want := range []string{"call-item-1-1", "operator", "F2, F3", "amendment-statement.json", "split-statement.json", "NO-AMENDMENT:", "question-open"} {
		if !strings.Contains(task, want) {
			t.Errorf("BriefTask missing %q:\n%s", want, task)
		}
	}
	crit := BriefCriteria(ctx.Criteria)
	if !strings.Contains(crit, "c5: State what interrupted") || !strings.Contains(crit, "c6 [frozen: fail]") {
		t.Errorf("BriefCriteria unexpected:\n%s", crit)
	}
	facts := BriefFacts(ctx)
	for _, want := range []string{"c5 asks for unrecorded cause", "quote mismatch", "F1", "F7", "amend-item-1-1", "diff --git a/cache.go", "Fix the cache."} {
		if !strings.Contains(facts, want) {
			t.Errorf("BriefFacts missing %q:\n%s", want, facts)
		}
	}
	settled := BriefSettled("/tmp/durable")
	if !strings.Contains(settled, "P1:") || !strings.Contains(settled, "P3:") {
		t.Errorf("BriefSettled unexpected:\n%s", settled)
	}
}

func TestFormatWorkerAndVerifierAmendmentSections(t *testing.T) {
	t.Parallel()
	ams := []item.Amendment{
		{
			AmendmentID: "amend-item-1-2",
			Seq:         2,
			DesignRunID: "run-design-2",
			CallIDs:     []string{"call-item-1-2"},
			Statement: item.AmendmentStatement{
				Reasons:  []item.AmendmentReason{{Flaw: "F2", Evidence: "cannot know cause"}},
				Readings: []item.AmendmentReading{{Quote: "Fix it.", Reading: "Fix cache.go"}},
				Scope:    []string{"Update cache.go"},
			},
		},
	}
	reps := map[string][]item.CriterionReplacement{
		"amend-item-1-2": {
			{
				CriterionID: "c5",
				Action:      "replace",
				OldText:     "State why it failed",
				NewText:     "State what the code establishes",
				Reason:      "F2: tree does not hold cause",
			},
		},
	}
	worker := FormatWorkerAmendmentSection(ams, reps)
	if !strings.Contains(worker, "## Current amendment (amend-item-1-2, seq 2)") || !strings.Contains(worker, "State what the code establishes") {
		t.Fatalf("FormatWorkerAmendmentSection unexpected:\n%s", worker)
	}
	verifier := FormatVerifierAmendmentSection(ams, reps)
	for _, want := range []string{"*replaced*", "Old text: State why it failed", "New text: State what the code establishes", "Reason: F2: tree does not hold cause"} {
		if !strings.Contains(verifier, want) {
			t.Errorf("FormatVerifierAmendmentSection missing %q:\n%s", want, verifier)
		}
	}
}

func TestParseDesignAnswerPreservesBoundedNoAmendmentGuidance(t *testing.T) {
	for _, tc := range []struct {
		name string
		log  string
		want []string
	}{
		{
			name: "guidance before answer",
			log:  "The standard acceptance criteria remain mandatory.\nDo not put standard criteria in LEFT-UNDONE.\n\nNO-AMENDMENT: request stands as written\nRESULT: done\n",
			want: []string{"The standard acceptance criteria remain mandatory.", "Do not put standard criteria in LEFT-UNDONE.", "request stands as written"},
		},
		{
			name: "guidance block after answer",
			log:  "## Resolution\n\nNO-AMENDMENT:\n- Omit LEFT-UNDONE for standard criteria.\n- Use left_undone only for a genuinely failing live run.\n\n## Evidence\nNot answer guidance.\n",
			want: []string{"Omit LEFT-UNDONE for standard criteria.", "Use left_undone only for a genuinely failing live run."},
		},
		{
			name: "multi-paragraph body before answer",
			log: "The design report: the rejected action repeats the same flaw.\n\n" +
				"DO NOT emit LEFT-UNDONE / omit left_undone for standard c1-c4; they stay mandatory.\n\n" +
				"Build the reported behavior from the stated criteria instead.\n\n" +
				"NO-AMENDMENT: request stands as written\nRESULT: done\n",
			want: []string{"The design report: the rejected action repeats the same flaw.", "DO NOT emit LEFT-UNDONE / omit left_undone for standard c1-c4", "Build the reported behavior", "request stands as written"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := ParseDesignAnswer(nil, nil, tc.log)
			if answer.Kind != SettleNoChange {
				t.Fatalf("answer = %+v, want no-change", answer)
			}
			for _, want := range tc.want {
				if !strings.Contains(answer.NoChangeReason, want) {
					t.Fatalf("NO-AMENDMENT guidance missing %q:\n%s", want, answer.NoChangeReason)
				}
			}
			if strings.Contains(answer.NoChangeReason, "Not answer guidance.") {
				t.Fatalf("guidance crossed a report section boundary:\n%s", answer.NoChangeReason)
			}
		})
	}

	if answer := ParseDesignAnswer(nil, nil, "NO-AMENDMENT: request is clear as written\nRESULT: done\n"); answer.Kind != SettleNoChange || answer.NoChangeReason != "request is clear as written" {
		t.Fatalf("single-line compatibility changed: %+v", answer)
	}

	report := "# run report\ntokens: 0\n---\nNO-AMENDMENT: request stands as written\nRESULT: done\n"
	if answer := ParseDesignAnswer(nil, nil, report); answer.Kind != SettleNoChange || answer.NoChangeReason != "request stands as written" {
		t.Fatalf("answer = %+v, want the inline reason without report metadata", answer)
	}

	bounded := ParseDesignAnswer(nil, nil, "NO-AMENDMENT:\n"+strings.Repeat("x", noAmendmentGuidanceBytes+500)+"\nRESULT: done\n")
	if bounded.Kind != SettleNoChange || len(bounded.NoChangeReason) > noAmendmentGuidanceBytes {
		t.Fatalf("NO-AMENDMENT guidance was not byte-bounded: kind=%s bytes=%d", bounded.Kind, len(bounded.NoChangeReason))
	}

	// An oversized body before the answer loses its oldest lines, never the answer line itself.
	long := ParseDesignAnswer(nil, nil, "Oldest paragraph.\n\n"+strings.Repeat("y", noAmendmentGuidanceBytes)+"\n\nNewest instruction.\n\nNO-AMENDMENT: keep the reason\nRESULT: done\n")
	if long.Kind != SettleNoChange || len(long.NoChangeReason) > noAmendmentGuidanceBytes ||
		!strings.Contains(long.NoChangeReason, "Newest instruction.") || !strings.HasSuffix(long.NoChangeReason, "keep the reason") ||
		strings.Contains(long.NoChangeReason, "Oldest paragraph.") {
		t.Fatalf("oversized NO-AMENDMENT body lost the answer or kept stale lines: kind=%s bytes=%d", long.Kind, len(long.NoChangeReason))
	}
}

func TestParseDesignAnswerCoversAllFourAnswers(t *testing.T) {
	t.Parallel()
	if a := ParseDesignAnswer([]byte(`{"reasons":[{"flaw":"F2","evidence":"ev"}]}`), nil, ""); a.Kind != SettleAmended {
		t.Fatalf("expected SettleAmended, got %+v", a)
	}
	if a := ParseDesignAnswer(nil, []byte(`{"parts":[]}`), ""); a.Kind != SettleSplit {
		t.Fatalf("expected SettleSplit, got %+v", a)
	}
	if a := ParseDesignAnswer(nil, nil, "Done.\nNO-AMENDMENT: request is clear as written\nRESULT: done\n"); a.Kind != SettleNoChange || a.NoChangeReason != "request is clear as written" {
		t.Fatalf("expected SettleNoChange, got %+v", a)
	}
	if a := ParseDesignAnswer(nil, nil, "NO-AMENDMENT:\n"); a.Kind != SettleMalformed {
		t.Fatalf("expected SettleMalformed for empty NO-AMENDMENT, got %+v", a)
	}
	if a := ParseDesignAnswer(nil, nil, "RESULT: blocked\nOBSTACLE: owner\nQUESTION: Which option?\n"); a.Kind != SettleOwner || a.OwnerObstacle != "Which option?" {
		t.Fatalf("expected SettleOwner, got %+v", a)
	}
	if a := ParseDesignAnswer(nil, nil, "NEXT-ACTOR: owner\n"); a.Kind != SettleOwner {
		t.Fatalf("expected SettleOwner on NEXT-ACTOR: owner, got %+v", a)
	}
	if a := ParseDesignAnswer(nil, nil, "nothing useful"); a.Kind != SettleUnanswered {
		t.Fatalf("expected SettleUnanswered, got %+v", a)
	}
}

func TestShouldSuppressRepeatCallAfterNoChange(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	var itemID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		res, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Update cache.go cleanly."),
			Title:       "Update cache",
			Criteria:    []string{"cache.go is updated"},
			Paths:       []string{"cache.go"},
			Workflow:    "build@v1",
			Seat:        "build",
			FiledBy:     "operator",
			Destination: item.Destination{To: "last"},
			At:          now,
		})
		if err != nil {
			return err
		}
		itemID = res.ID
		call, err := item.RecordRewriteCall(ctx, tx, item.RewriteCallInput{
			ItemID: itemID, Caller: item.RewriteCallerOperator, Flaws: []string{"F2"}, Evidence: "same evidence", At: now,
		})
		if err != nil {
			return err
		}
		_, err = item.AnswerRewriteNoChange(ctx, tx, call.CallID, "run-design-1", "request is clear", now.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("setup WriteTx: %v", err)
	}

	// Same flaw + same evidence is suppressed.
	var suppressed bool
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		_, suppressed, err = RecordRewriteCallIfNew(ctx, tx, item.RewriteCallInput{
			ItemID: itemID, Caller: item.RewriteCallerOperator, Flaws: []string{"F2"}, Evidence: "same evidence", At: now.Add(2 * time.Minute),
		})
		return err
	}); err != nil {
		t.Fatalf("repeat WriteTx: %v", err)
	}
	if !suppressed {
		t.Fatal("expected identical repeat call after no-change to be suppressed")
	}

	// New evidence is NOT suppressed.
	var call2 item.RewriteCall
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		call2, suppressed, err = RecordRewriteCallIfNew(ctx, tx, item.RewriteCallInput{
			ItemID: itemID, Caller: item.RewriteCallerOperator, Flaws: []string{"F2"}, Evidence: "brand new evidence", At: now.Add(3 * time.Minute),
		})
		return err
	}); err != nil {
		t.Fatalf("new evidence WriteTx: %v", err)
	}
	if suppressed || call2.CallID == "" {
		t.Fatalf("expected call with new evidence not to be suppressed; suppressed=%v call=%+v", suppressed, call2)
	}
	_ = json.RawMessage{}
}

func TestRewriteCallWhyText(t *testing.T) {
	t.Parallel()
	got := RewriteCallWhyText(&item.RewriteCall{Caller: "worker", Flaws: []string{"F2", "F3"}})
	want := "waiting on the design seat: amendment called by worker for F2, F3"
	if got != want {
		t.Fatalf("RewriteCallWhyText = %q, want %q", got, want)
	}
}

func TestReadCriteriaUsesRealItemCriteriaSchema(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	var itemID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		res, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Update push mode cleanly."),
			Title:       "Update push mode",
			Criteria:    []string{"first criterion", "second criterion"},
			Workflow:    "single-worker@v1",
			Seat:        "build",
			FiledBy:     "whale",
			Destination: item.Destination{To: "last"},
			At:          now,
		})
		if err != nil {
			return err
		}
		itemID = res.ID
		return nil
	}); err != nil {
		t.Fatalf("FileRequest: %v", err)
	}
	var got []Criterion
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCriteria(r, itemID)
		return err
	}); err != nil {
		t.Fatalf("ReadCriteria failed: %v", err)
	}
	if len(got) < 2 {
		t.Fatalf("ReadCriteria returned %d criteria, want >= 2", len(got))
	}
}

func TestDesignCollisionBriefGuidancePrefersDraftDocWithVantageOQ(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		text string
	}{
		{
			name: "BriefTask",
			text: BriefTask(BriefContext{
				Call:       item.RewriteCall{CallID: "call-1", Caller: item.RewriteCallerFiling, Flaws: []string{"F1", "F7"}},
				DurableDir: "/tmp/durable",
			}),
		},
		{
			name: "BriefSettled",
			text: BriefSettled("/tmp/durable"),
		},
		{
			name: "ObstacleBriefTask",
			text: ObstacleBriefTask(item.Conflict{ConflictID: "c-1", RunID: "run-1"}, "/tmp/conflict.json", "/tmp/durable"),
		},
		{
			name: "ObstacleBriefSettled",
			text: ObstacleBriefSettled("/tmp/durable"),
		},
		{
			name: "LeftUndoneBriefTask",
			text: LeftUndoneBriefTask(LeftUndoneBriefContext{
				Entries:    []item.LeftUndoneEntry{{EntryID: "e-1"}},
				DurableDir: "/tmp/durable",
			}),
		},
	}
	for _, tc := range cases {
		for _, want := range []string{"status: draft", "docs/design/", "OQ-*", "question-open"} {
			if !strings.Contains(tc.text, want) {
				t.Errorf("%s missing %q:\n%s", tc.name, want, tc.text)
			}
		}
	}
}
