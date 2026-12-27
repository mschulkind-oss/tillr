package amendment

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSplitCallBriefAddendaAndParse(t *testing.T) {
	t.Parallel()
	dir := "/tmp/durable/run-1"
	task := SplitCallBriefTaskAddendum(dir)
	if !strings.Contains(task, "amendment-statement.json") || !strings.Contains(task, "requires_candidate_change") || !strings.Contains(task, "deferred_cases") {
		t.Fatalf("unexpected task addendum: %s", task)
	}
	facts := SplitCallBriefFactsAddendum(item.RequestFlaws(), nil)
	if !strings.Contains(facts, "F4") || !strings.Contains(facts, "F5") {
		t.Fatalf("unexpected facts addendum: %s", facts)
	}
	settled := SplitCallBriefSettledAddendum(dir)
	if !strings.Contains(settled, "P1") || !strings.Contains(settled, "P3") || !strings.Contains(settled, "requires_candidate_change") {
		t.Fatalf("unexpected settled addendum: %s", settled)
	}

	// Ambiguous when both amendment and split/no-split are provided.
	isAm, _, errMsg := ParseSplitCallAmendment([]byte(`{"reasons":[]}`), []byte(`{"parts":[]}`), false, "")
	if !isAm || errMsg == "" {
		t.Fatalf("expected conflict error when both files exist, got isAm=%v err=%q", isAm, errMsg)
	}
	isAm, _, errMsg = ParseSplitCallAmendment([]byte(`{"reasons":[]}`), nil, true, "")
	if !isAm || errMsg == "" {
		t.Fatalf("expected conflict error when amendment and no-split exist, got isAm=%v err=%q", isAm, errMsg)
	}

	// Fenced amendment JSON in log is recognized when no split/no-split is present.
	isAm, raw, errMsg := ParseSplitCallAmendment(nil, nil, false, "```json\n{\"reasons\":[{\"flaw\":\"F4\",\"evidence\":\"defer\"}]}\n```")
	if !isAm || errMsg != "" || !strings.Contains(string(raw), `"F4"`) {
		t.Fatalf("expected fenced amendment JSON, got isAm=%v err=%q raw=%s", isAm, errMsg, raw)
	}

	// Fenced split JSON is not treated as an amendment.
	isAm, _, _ = ParseSplitCallAmendment(nil, nil, false, "```json\n{\"parts\":[],\"coverage\":{}}\n```")
	if isAm {
		t.Fatalf("expected fenced split JSON not to be treated as amendment")
	}
}

func TestReadAmendedSplitCallsForPlanner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var itemDirect, itemEdit string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env1, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Title: "Direct verify", Words: []byte("Do A and B."), Criteria: []string{"A and B."}, Ordinary: true, At: t0, Destination: item.Destination{To: "last"},
		})
		if err != nil {
			return err
		}
		itemDirect = env1.ID
		if _, err := item.RecordSplitCall(ctx, tx, item.SplitCall{
			Caller: item.SplitCallerVerifier, Timestamp: t0, ItemID: itemDirect, RunID: "run-v1", DonorSHA: "sha1", BaseSHA: "base1",
			Signals: []item.SplitSignal{{Signal: item.SplitSignalS1, Files: 25, AddedLines: 450}},
		}); err != nil {
			return err
		}
		am1, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID: itemDirect, DesignRunID: "design-1", At: t0.Add(time.Minute),
			Statement: []byte(`{"reasons":[{"flaw":"F4","evidence":"defer B"}],"scope":["A"],"criteria":{"c5":{"action":"keep"}},"deferred_cases":[{"label":"b","title":"B","case_text":"Do B"}],"remaining_followup":{"label":"rest","title":"Rest","case_text":"Rest"},"requires_candidate_change":false}`),
		})
		if err != nil {
			return err
		}
		if _, err := item.MarkSplitCallAmended(ctx, tx, itemDirect, "design-1", am1.AmendmentID, t0.Add(time.Minute)); err != nil {
			return err
		}

		env2, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Title: "Return to worker", Words: []byte("Do C and D."), Criteria: []string{"C and D."}, Ordinary: true, At: t0, Destination: item.Destination{To: "last"},
		})
		if err != nil {
			return err
		}
		itemEdit = env2.ID
		if _, err := item.RecordSplitCall(ctx, tx, item.SplitCall{
			Caller: item.SplitCallerVerifier, Timestamp: t0, ItemID: itemEdit, RunID: "run-v2", DonorSHA: "sha2", BaseSHA: "base2",
			Signals: []item.SplitSignal{{Signal: item.SplitSignalS1, Files: 25, AddedLines: 450}},
		}); err != nil {
			return err
		}
		am2, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID: itemEdit, DesignRunID: "design-2", At: t0.Add(time.Minute),
			Statement: []byte(`{"reasons":[{"flaw":"F4","evidence":"defer D, edit C"}],"scope":["C"],"criteria":{"c5":{"action":"keep"}},"deferred_cases":[{"label":"d","title":"D","case_text":"Do D"}],"remaining_followup":{"label":"rest","title":"Rest","case_text":"Rest"},"requires_candidate_change":true}`),
		})
		if err != nil {
			return err
		}
		_, err = item.MarkSplitCallAmended(ctx, tx, itemEdit, "design-2", am2.AmendmentID, t0.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := ReadAmendedSplitCallsForPlanner(r, []string{itemDirect, itemEdit})
		if err != nil {
			return err
		}
		if len(got) != 2 {
			t.Fatalf("got %d entries, want 2", len(got))
		}
		if got[itemDirect].RequiresCandidateChange {
			t.Fatalf("expected itemDirect RequiresCandidateChange=false")
		}
		if !got[itemEdit].RequiresCandidateChange {
			t.Fatalf("expected itemEdit RequiresCandidateChange=true")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMarkLeftUndoneOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var itemID string
	var entries []item.LeftUndoneEntry
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Title: "LU", Words: []byte("do it"), Criteria: []string{"c1"},
			Workflow: item.SingleWorkerWorkflow, Ordinary: true, Destination: item.Destination{To: "first"},
			By: "operator", Via: "cli", At: now,
		})
		if err != nil {
			return err
		}
		itemID = env.ID
		entries, err = item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
			ItemID:  itemID,
			RunID:   "run-w1",
			HeadSHA: "h1",
			Entries: []item.LeftUndoneEntryInput{{Quote: "do it", Reason: "other-seat", Evidence: "ev"}},
			At:      now,
		})
		if err != nil {
			return err
		}
		answers := []item.LeftUndoneEntryAnswer{{EntryID: entries[0].EntryID, Status: item.LeftUndoneStatusOwner}}
		return MarkLeftUndoneOwner(ctx, tx, itemID, "run-d1", entries, answers, "Which?", now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		cs, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		c := cs[itemID]
		if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" || !strings.Contains(c.Text, "Vantage OQ-*") {
			t.Fatalf("got Status=%q WaitingOn=%q Mover=%q Text=%q, want raised/design with OQ instruction", c.Status, c.WaitingOn, c.Mover, c.Text)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMarkCallOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var itemID string
	var call item.RewriteCall
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Title: "RC", Words: []byte("do it"), Criteria: []string{"c1"},
			Workflow: item.SingleWorkerWorkflow, Ordinary: true, Destination: item.Destination{To: "first"},
			By: "operator", Via: "cli", At: now,
		})
		if err != nil {
			return err
		}
		itemID = env.ID
		call, err = item.RecordRewriteCall(ctx, tx, item.RewriteCallInput{ItemID: itemID, Caller: "verifier", Flaws: []string{"F1"}, Evidence: "ev", At: now})
		if err != nil {
			return err
		}
		return MarkCallOwner(ctx, tx, call, "run-d2", "Which?", now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		cs, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		c := cs[itemID]
		if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" || !strings.Contains(c.Text, "Vantage OQ-*") {
			t.Fatalf("got Status=%q WaitingOn=%q Mover=%q Text=%q, want raised/design with OQ instruction", c.Status, c.WaitingOn, c.Mover, c.Text)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
