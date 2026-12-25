package amendment

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func openObstacleTestStore(t *testing.T) (*store.Store, string, string) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	words := "Implement feature X and update the slice table."
	var itemID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		out, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte(words),
			Title:       "Implement feature X",
			Seat:        "build",
			Destination: item.Destination{To: "last"},
			Criteria: []string{
				"Feature X works",
				"Slice table is updated",
			},
			At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		})
		if err != nil {
			return err
		}
		itemID = out.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return s, dbPath, itemID
}

func TestObstacleBriefBuilders(t *testing.T) {
	t.Parallel()
	c := item.Conflict{ConflictID: "c-1", ItemID: "item-1", RunID: "run-1"}
	task := ObstacleBriefTask(c, "/tmp/conflict.json", "/tmp/durable")
	for _, want := range []string{
		"c-1",
		"run-1",
		"config/tillr/request-flaws.json",
		"P6",
		"amendment-statement.json",
		"split-statement.json",
		"NO-AMENDMENT:",
		"Vantage `OQ-*`",
		"question-open",
		"design_sections",
	} {
		if !strings.Contains(task, want) {
			t.Fatalf("ObstacleBriefTask missing %q:\n%s", want, task)
		}
	}
	settled := ObstacleBriefSettled("/tmp/durable")
	for _, want := range []string{"P1", "P3", "P6", "design_sections"} {
		if !strings.Contains(settled, want) {
			t.Fatalf("ObstacleBriefSettled missing %q:\n%s", want, settled)
		}
	}
	facts := ObstacleBriefFacts(c, []Criterion{{CriterionID: "c5", Text: "Feature X works"}}, nil, item.RequestFlaws())
	if !strings.Contains(facts, "c5: Feature X works") || !strings.Contains(facts, "F1") {
		t.Fatalf("ObstacleBriefFacts missing expected content:\n%s", facts)
	}
}

func TestValidateAndRecordObstacleAmendment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, dbPath, itemID := openObstacleTestStore(t)
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)

	badRaw := []byte(`{"reasons":[{"flaw":"F1","evidence":"wrong quote"}],"readings":[{"quote":"NOT IN WORDS","reading":"design share"}],"criteria":{"c5":{"action":"keep"},"c6":{"action":"keep"}}}`)
	if err := ValidateAmendmentStatement(ctx, dbPath, item.AmendmentInput{
		ItemID:      itemID,
		DesignRunID: "run-d1",
		Statement:   badRaw,
		At:          now,
	}); err == nil {
		t.Fatal("expected malformed amendment statement to fail validation")
	}

	goodStmt := item.AmendmentStatement{
		Reasons:  []item.AmendmentReason{{Flaw: "F1", Evidence: "slice table is design seat's share"}},
		Readings: []item.AmendmentReading{{Quote: "update the slice table.", Reading: "design seat marks slice", ShareSeat: "design"}},
		Scope:    []string{"Implement feature X"},
		Criteria: map[string]item.AmendmentCriterion{
			"c5": {Action: item.AmendActionKeep},
			"c6": {Action: item.AmendActionReplace, NewText: "Design seat updates slice table", Reason: "F1"},
		},
		DesignSections: []string{"docs/design/example.md#s3"},
	}
	goodRaw, err := json.Marshal(goodStmt)
	if err != nil {
		t.Fatal(err)
	}

	if err := ValidateAmendmentStatement(ctx, dbPath, item.AmendmentInput{
		ItemID:      itemID,
		DesignRunID: "run-d1",
		Statement:   goodRaw,
		At:          now,
	}); err != nil {
		t.Fatalf("ValidateAmendmentStatement(good): %v", err)
	}

	// ValidateAmendmentStatement must not have committed any rows.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		ams, err := item.Amendments(r, itemID)
		if err != nil {
			return err
		}
		if len(ams) != 0 {
			t.Fatalf("expected 0 amendments after dry-run validation, got %d", len(ams))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	c := item.Conflict{ConflictID: "c-1", ItemID: itemID, RunID: "run-w1", Text: "worker obstacle", Status: "raised", WaitingOn: "design"}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		am, updated, err := RecordObstacleAmendment(ctx, tx, c, "run-d1", goodRaw, now)
		if err != nil {
			return err
		}
		if am.AmendmentID == "" || updated.Status != "answered" || updated.WaitingOn != "build" || updated.AnswerHead != "" {
			t.Fatalf("unexpected result: am=%+v updated=%+v", am, updated)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		ams, err := item.Amendments(r, itemID)
		if err != nil {
			return err
		}
		if len(ams) != 1 || len(ams[0].Statement.DesignSections) != 1 || ams[0].Statement.DesignSections[0] != "docs/design/example.md#s3" {
			t.Fatalf("unexpected stored amendments: %+v", ams)
		}
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		got := conflicts[itemID]
		if got.Status != "answered" || got.WaitingOn != "build" || got.AnswerHead != "" || got.DesignRunID != "run-d1" {
			t.Fatalf("unexpected stored conflict: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRecordObstacleNoAmendmentAndRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, itemID := openObstacleTestStore(t)
	now := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)

	c := item.Conflict{ConflictID: "c-2", ItemID: itemID, RunID: "run-w2", Status: "raised", WaitingOn: "design", Text: "worker obstacle"}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		refused, err := RefuseObstacleStatement(ctx, tx, c, "run-d1", "amendment statement", "quote not found", now)
		if err != nil {
			return err
		}
		if refused.Status != "raised" || refused.WaitingOn != "design" || refused.DesignRunID != "" || !strings.Contains(refused.Text, "quote not found") {
			t.Fatalf("unexpected refused conflict: %+v", refused)
		}
		// The correction is the design seat's resubmission, which the loop dispatches on its
		// next pass. The retry face accepts no command while it waits, so the reason must not
		// name one.
		if !strings.Contains(refused.Text, "dispatched again on the next pass") || strings.Contains(refused.Text, "resubmit") {
			t.Fatalf("refusal names no correction the loop accepts: %q", refused.Text)
		}
		parsed := ParseDesignAnswer(nil, nil, "Keep standard criteria in scope.\nDo not emit left_undone for them.\n\nNO-AMENDMENT: request stands as written\nRESULT: done\n")
		if parsed.Kind != SettleNoChange {
			t.Fatalf("parse no-amendment: %+v", parsed)
		}
		answered, err := RecordObstacleNoAmendment(ctx, tx, refused, "run-d2", parsed.NoChangeReason, now.Add(time.Minute))
		if err != nil {
			return err
		}
		if answered.Status != "answered" || answered.WaitingOn != "build" || answered.AnswerHead != "" ||
			!strings.Contains(answered.AnswerDetail, "NO-AMENDMENT: Keep standard criteria in scope.") ||
			!strings.Contains(answered.AnswerDetail, "Do not emit left_undone for them.") ||
			!strings.Contains(answered.AnswerDetail, "request stands as written") {
			t.Fatalf("unexpected no-amendment conflict: %+v", answered)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
