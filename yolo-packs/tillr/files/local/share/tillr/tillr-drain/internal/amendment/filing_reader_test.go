package amendment

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestParseFilingReadResult(t *testing.T) {
	if res, err := ParseFilingReadResult([]byte(`{"clean": true}`)); err != nil || !res.Clean || len(res.Flaws) != 0 {
		t.Fatalf("clean parse = %+v, %v", res, err)
	}
	if res, err := ParseFilingReadResult([]byte(`{"clean": false, "flaws": [{"flaw": "F1", "quote": "Mark slice built", "evidence": "build seat cannot edit design docs"}]}`)); err != nil || res.Clean || len(res.Flaws) != 1 || res.Flaws[0].Flaw != "F1" {
		t.Fatalf("flawed parse = %+v, %v", res, err)
	}
	for _, bad := range []string{
		"",
		"not json",
		`{"clean": false}`,
		`{"clean": true, "flaws": [{"flaw": "F1", "evidence": "x"}]}`,
		`{"clean": false, "flaws": [{"flaw": "F9", "evidence": "x"}]}`,
		`{"clean": false, "flaws": [{"flaw": "F1", "evidence": ""}]}`,
	} {
		if _, err := ParseFilingReadResult([]byte(bad)); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func fileTestRequest(t *testing.T, s *store.Store, words string) string {
	t.Helper()
	var id string
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		res, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
			Words:       []byte(words),
			Title:       "Test request",
			Workflow:    "single-worker@v1",
			Seat:        "build",
			FiledBy:     "operator",
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		})
		if err != nil {
			return err
		}
		id = res.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRecordFilingReadOutcome(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

	t.Run("clean", func(t *testing.T) {
		s := openTestStore(t)
		itemID := fileTestRequest(t, s, "Implement feature cleanly.\n")
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, _, err := RecordFilingReadOutcome(ctx, tx, itemID, "run-fr-1", FilingReadResult{Clean: true}, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			fr, err := item.ReadFilingRead(r, itemID)
			if err != nil {
				return err
			}
			if fr == nil || !fr.Clean || fr.RunID != "run-fr-1" || fr.CallID != "" {
				t.Fatalf("ReadFilingRead = %+v", fr)
			}
			pending, err := item.PendingRewriteCall(r, itemID)
			if err != nil {
				return err
			}
			if pending != nil {
				t.Fatalf("expected no pending rewrite call, got %+v", pending)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("flawed", func(t *testing.T) {
		s := openTestStore(t)
		itemID := fileTestRequest(t, s, "Update slice table to mark Slice 9 built.\n")
		var call item.RewriteCall
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			call, _, err = RecordFilingReadOutcome(ctx, tx, itemID, "run-fr-2", FilingReadResult{
				Clean: false,
				Flaws: []PlannerFlawEntry{{Flaw: "F1", Quote: "mark Slice 9 built", Evidence: "design seat only"}},
			}, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if call.Caller != item.RewriteCallerFiling || len(call.Flaws) != 1 || call.Flaws[0] != "F1" {
			t.Fatalf("unexpected call: %+v", call)
		}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			fr, err := item.ReadFilingRead(r, itemID)
			if err != nil {
				return err
			}
			if fr == nil || fr.Clean || fr.CallID != call.CallID {
				t.Fatalf("ReadFilingRead = %+v, want call_id %s", fr, call.CallID)
			}
			pending, err := item.PendingRewriteCall(r, itemID)
			if err != nil {
				return err
			}
			if pending == nil || pending.CallID != call.CallID {
				t.Fatalf("PendingRewriteCall = %+v, want %s", pending, call.CallID)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("brief helpers", func(t *testing.T) {
		task := FilingReadBriefTask("/tmp/out")
		if !strings.Contains(task, "/tmp/out/filing-read.json") || !strings.Contains(task, "config/tillr/request-flaws.json") {
			t.Fatalf("unexpected task brief:\n%s", task)
		}
		facts := FilingReadBriefFacts(item.RequestFlaws(), []string{"tools/tillr-drain/"})
		if !strings.Contains(facts, "F1") || !strings.Contains(facts, "tools/tillr-drain/") {
			t.Fatalf("unexpected facts brief:\n%s", facts)
		}
	})
}
