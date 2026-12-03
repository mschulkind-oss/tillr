package item_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const amendWords = "Do the thing for every gate run.\nUpdate the slice table to mark this slice built.\n"

func openAmendStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	root := requestRoot(t)
	if _, err := fileRequest(t, s, root, item.RequestFiling{
		Words: []byte(amendWords), Title: "Amend me", Workflow: item.SingleWorkerWorkflow,
		Criteria: []string{"Every gate run is handled, with the cause of each stop stated."},
	}); err != nil {
		t.Fatal(err)
	}
	return s, requestID(amendWords)
}

func write(t *testing.T, s *store.Store, fn func(ctx context.Context, tx *store.Tx) error) error {
	t.Helper()
	return s.WriteTx(context.Background(), func(tx *store.Tx) error { return fn(context.Background(), tx) })
}

func call(t *testing.T, s *store.Store, in item.RewriteCallInput) (item.RewriteCall, error) {
	t.Helper()
	var c item.RewriteCall
	err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		var err error
		c, err = item.RecordRewriteCall(ctx, tx, in)
		return err
	})
	return c, err
}

func amend(t *testing.T, s *store.Store, id string, st any) (item.Amendment, error) {
	t.Helper()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var a item.Amendment
	err = write(t, s, func(ctx context.Context, tx *store.Tx) error {
		var err error
		a, err = item.RecordAmendment(ctx, tx, item.AmendmentInput{ItemID: id, DesignRunID: "run-design-1", Statement: raw, At: triageAt})
		return err
	})
	return a, err
}

func wantRule(t *testing.T, err error, rule string) {
	t.Helper()
	var e *item.ExitError
	if !errors.As(err, &e) || e.Rule != rule {
		t.Fatalf("want a refusal of rule %q, got %v", rule, err)
	}
}

func validStatement() map[string]any {
	return map[string]any{
		"reasons":  []map[string]string{{"flaw": "F4", "evidence": "\"every gate run\" names no cases"}},
		"readings": []map[string]string{{"quote": "every gate run", "reading": "the gate runs this lane's checks"}},
		"scope":    []string{"The lane's own gate runs are handled."},
		"criteria": map[string]any{
			"c5": map[string]string{"action": "replace", "new_text": "Each gate run of this lane is handled, and the cause of a stop is stated where the code establishes it.", "reason": "F2: a cause the tree may not hold"},
		},
	}
}

func TestFlawCatalogIsTheTrackedConfigAndHasSevenFlaws(t *testing.T) {
	tracked, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "request-flaws.json"))
	if os.IsNotExist(err) {
		t.Skip("config/tillr/request-flaws.json is not beside this copy of the package")
	}
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := os.ReadFile("request-flaws.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(tracked, embedded) {
		t.Fatal("tools/tillr-item/item/request-flaws.json differs from config/tillr/request-flaws.json")
	}
	flaws := item.RequestFlaws()
	if len(flaws) != 7 {
		t.Fatalf("flaws = %d", len(flaws))
	}
	for i, f := range flaws {
		if want := "F" + string(rune('1'+i)); f.ID != want {
			t.Errorf("flaw %d id = %s", i, f.ID)
		}
		if f.Amendable != (f.ID != "F5") {
			t.Errorf("%s amendable = %v", f.ID, f.Amendable)
		}
	}
}

func TestRewriteCallRefusesUnknownFlawsSplitParentsAndNonRequests(t *testing.T) {
	s, id := openAmendStore(t)
	_, err := call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Flaws: []string{"F9"}, Evidence: "x", At: triageAt})
	wantRule(t, err, "flaw-unknown")
	_, err = call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Evidence: "x", At: triageAt})
	wantRule(t, err, "flaw-required")
	_, err = call(t, s, item.RewriteCallInput{ItemID: id, Caller: "nobody", Flaws: []string{"F1"}, Evidence: "x", At: triageAt})
	wantRule(t, err, "rewrite-caller")
	_, err = call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Flaws: []string{"F1"}, At: triageAt})
	wantRule(t, err, "evidence-required")
	_, err = call(t, s, item.RewriteCallInput{ItemID: "item-missing", Caller: "operator", Flaws: []string{"F1"}, Evidence: "x", At: triageAt})
	wantRule(t, err, "not-found")
	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-doc', 'Doc item', 'in-queue', 1000)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_splits(parent_id, statement) VALUES (?, x'7b7d')`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err = call(t, s, item.RewriteCallInput{ItemID: "item-doc", Caller: "operator", Flaws: []string{"F1"}, Evidence: "x", At: triageAt})
	wantRule(t, err, "not-a-request")
	_, err = call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Flaws: []string{"F1"}, Evidence: "x", At: triageAt})
	wantRule(t, err, "split-parent")
}

func TestRewriteCallsCoalesceOntoThePendingCall(t *testing.T) {
	s, id := openAmendStore(t)
	first, err := call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Flaws: []string{"F4"}, Evidence: "no cases named", At: triageAt})
	if err != nil {
		t.Fatal(err)
	}
	second, err := call(t, s, item.RewriteCallInput{ItemID: id, Caller: "worker", Flaws: []string{"F1", "F4"}, Evidence: "the table is the design seat's", At: triageAt})
	if err != nil {
		t.Fatal(err)
	}
	if second.CallID != first.CallID || !second.Coalesced || strings.Join(second.Flaws, ",") != "F1,F4" {
		t.Fatalf("second = %+v", second)
	}
	if !strings.Contains(second.Evidence, "no cases named") || !strings.Contains(second.Evidence, "(worker) the table is the design seat's") {
		t.Fatalf("evidence = %q", second.Evidence)
	}
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM request_rewrite_calls`).Scan(&n)
	}); err != nil || n != 1 {
		t.Fatalf("calls = %d err=%v", n, err)
	}
	// Once answered, the next call is a new call.
	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		_, err := item.AnswerRewriteNoChange(ctx, tx, first.CallID, "run-design-1", "the request is right as written", triageAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	third, err := call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Flaws: []string{"F3"}, Evidence: "new evidence", At: triageAt})
	if err != nil || third.CallID == first.CallID || third.Coalesced {
		t.Fatalf("third = %+v err=%v", third, err)
	}
}

func TestRecordAmendmentWritesAtomicallyAndKeepsTheWordsAndIsIdempotent(t *testing.T) {
	s, id := openAmendStore(t)
	c, err := call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Flaws: []string{"F4"}, Evidence: "no cases named", At: triageAt})
	if err != nil {
		t.Fatal(err)
	}
	first, err := amend(t, s, id, validStatement())
	if err != nil {
		t.Fatal(err)
	}
	if first.Seq != 1 || first.Replayed || len(first.CallIDs) != 1 || first.CallIDs[0] != c.CallID {
		t.Fatalf("first = %+v", first)
	}
	again, err := amend(t, s, id, validStatement())
	if err != nil || !again.Replayed || again.AmendmentID != first.AmendmentID {
		t.Fatalf("replay = %+v err=%v", again, err)
	}
	var amendments, replacements, evs int
	var words, text string
	var status, amendmentID string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM request_amendments`).Scan(&amendments); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM request_criterion_replacements`).Scan(&replacements); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind IN ('item.request-amended','item.rewrite-answer')`).Scan(&evs); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT words FROM request_words WHERE item_id=?`, id).Scan(&words); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='c5'`, id).Scan(&text); err != nil {
			return err
		}
		return r.QueryRow(`SELECT status, amendment_id FROM request_rewrite_calls WHERE call_id=?`, c.CallID).Scan(&status, &amendmentID)
	}); err != nil {
		t.Fatal(err)
	}
	if amendments != 1 || replacements != 1 || evs != 2 || words != amendWords {
		t.Fatalf("amendments=%d replacements=%d events=%d words=%q", amendments, replacements, evs, words)
	}
	if !strings.HasPrefix(text, "Each gate run of this lane") || status != "amended" || amendmentID != first.AmendmentID {
		t.Fatalf("text=%q status=%s amendment=%s", text, status, amendmentID)
	}
	latest := ""
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		latest, err = item.LatestAmendmentID(r, id)
		return err
	}); err != nil || latest != first.AmendmentID {
		t.Fatalf("latest=%q err=%v", latest, err)
	}
}

func TestRecordAmendmentRefusals(t *testing.T) {
	cases := []struct {
		name, rule string
		edit       func(m map[string]any)
	}{
		{"no reason", "reason-required", func(m map[string]any) { delete(m, "reasons") }},
		{"unknown flaw", "flaw-unknown", func(m map[string]any) { m["reasons"] = []map[string]string{{"flaw": "F8", "evidence": "x"}} }},
		{"F5 is a split", "flaw-not-amendable", func(m map[string]any) { m["reasons"] = []map[string]string{{"flaw": "F5", "evidence": "x"}} }},
		{"reason without evidence", "reason-evidence", func(m map[string]any) { m["reasons"] = []map[string]string{{"flaw": "F1", "evidence": " "}} }},
		{"quote not in words", "quote-mismatch", func(m map[string]any) {
			m["readings"] = []map[string]string{{"quote": "Every gate run", "reading": "x"}}
		}},
		{"defers without remaining_followup", "remaining-followup-required", func(m map[string]any) {
			m["deferred_cases"] = []map[string]string{{"label": "a", "case_text": "x"}}
		}},
		{"moves a criterion to unknown followup", "criterion-followup", func(m map[string]any) {
			m["criteria"] = map[string]any{"c5": map[string]string{"action": "move", "followup": "a"}}
		}},
		{"changes a standard criterion", "criterion-standard", func(m map[string]any) {
			m["criteria"].(map[string]any)["c1"] = map[string]string{"action": "replace", "new_text": "Anything.", "reason": "x"}
		}},
		{"drops a filer criterion", "criterion-unaccounted", func(m map[string]any) { m["criteria"] = map[string]any{} }},
		{"unknown action", "criterion-action", func(m map[string]any) { m["criteria"] = map[string]any{"c5": map[string]string{"action": "drop"}} }},
		{"unknown criterion", "criterion-unknown", func(m map[string]any) {
			m["criteria"].(map[string]any)["c9"] = map[string]string{"action": "keep"}
		}},
		{"replace without reason", "criterion-reason", func(m map[string]any) {
			m["criteria"] = map[string]any{"c5": map[string]string{"action": "replace", "new_text": "Different."}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, id := openAmendStore(t)
			st := validStatement()
			tc.edit(st)
			_, err := amend(t, s, id, st)
			wantRule(t, err, tc.rule)
			var n int
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				return r.QueryRow(`SELECT (SELECT count(*) FROM request_amendments)+(SELECT count(*) FROM request_criterion_replacements)`).Scan(&n)
			}); err != nil || n != 0 {
				t.Fatalf("a refused statement wrote %d rows (err=%v)", n, err)
			}
		})
	}
}

func TestRecordAmendmentRefusesAFrozenCriterionAndAKeepKeepsIt(t *testing.T) {
	s, id := openAmendStore(t)
	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE item_criteria SET state='not-done' WHERE item_id=? AND criterion_id='c5'`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err := amend(t, s, id, validStatement())
	wantRule(t, err, "criterion-frozen")
	st := validStatement()
	st["criteria"] = map[string]any{"c5": map[string]string{"action": "keep"}}
	a, err := amend(t, s, id, st)
	if err != nil || a.Seq != 1 {
		t.Fatalf("keep = %+v err=%v", a, err)
	}
}

func TestShowProjectsAmendmentsNewestFirstAndRewriteCalls(t *testing.T) {
	s, id := openAmendStore(t)
	root := t.TempDir()
	show := func() map[string]json.RawMessage {
		var env record.Envelope
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			var err error
			env, err = item.ReadStored(r, id, root)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var f map[string]json.RawMessage
		if err := json.Unmarshal(env.Payload, &f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := show()
	if _, ok := f["amendments"]; ok {
		t.Fatal("an item with no amendment shows an amendments field")
	}
	if _, ok := f["rewrite_calls"]; ok {
		t.Fatal("an item with no call shows a rewrite_calls field")
	}
	c, err := call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Flaws: []string{"F4"}, Evidence: "no cases named", At: triageAt})
	if err != nil {
		t.Fatal(err)
	}
	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		_, err := item.AnswerRewriteNoChange(ctx, tx, c.CallID, "run-design-1", "right as written", triageAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Flaws: []string{"F2"}, Evidence: "cause not in tree", At: triageAt}); err != nil {
		t.Fatal(err)
	}
	first, err := amend(t, s, id, validStatement())
	if err != nil {
		t.Fatal(err)
	}
	second := validStatement()
	second["scope"] = []string{"A narrower scope."}
	second["criteria"] = map[string]any{"c5": map[string]string{"action": "replace", "new_text": "Each gate run of this lane is handled.", "reason": "F6: clauses joined"}}
	if _, err := amend(t, s, id, second); err != nil {
		t.Fatal(err)
	}
	f = show()
	var ams []struct {
		AmendmentID      string `json:"amendment_id"`
		Seq              int    `json:"seq"`
		ReplacedCriteria []struct {
			CriterionID string `json:"criterion_id"`
			OldText     string `json:"old_text"`
			NewText     string `json:"new_text"`
			Reason      string `json:"reason"`
		} `json:"replaced_criteria"`
	}
	if err := json.Unmarshal(f["amendments"], &ams); err != nil {
		t.Fatal(err)
	}
	if len(ams) != 2 || ams[0].Seq != 2 || ams[1].AmendmentID != first.AmendmentID {
		t.Fatalf("amendments = %+v", ams)
	}
	rep := ams[1].ReplacedCriteria
	if len(rep) != 1 || rep[0].CriterionID != "c5" || !strings.HasPrefix(rep[0].OldText, "Every gate run is handled") ||
		!strings.HasPrefix(rep[0].NewText, "Each gate run of this lane") || !strings.HasPrefix(rep[0].Reason, "F2") {
		t.Fatalf("replaced = %+v", rep)
	}
	if got := ams[0].ReplacedCriteria[0].OldText; !strings.HasPrefix(got, "Each gate run of this lane is handled, and") {
		t.Fatalf("second amendment's old text = %q", got)
	}
	var calls []item.RewriteCall
	if err := json.Unmarshal(f["rewrite_calls"], &calls); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].Status != "no-change" || calls[0].NoChangeReason != "right as written" || calls[1].Status != "amended" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestVerdictBindsTheLatestAmendment(t *testing.T) {
	s, id := openAmendStore(t)
	verdict := func(amendmentID string) error {
		var crit string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			_, _, err := item.LookupCriterion(context.Background(), r, id, "c1")
			if err != nil {
				return err
			}
			var text string
			if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='c1'`, id).Scan(&text); err != nil {
				return err
			}
			crit = item.CriterionHash(text)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		payload := map[string]any{
			"item_id": id, "criterion_id": "c1", "criterion_hash": crit, "verdict": "done",
			"claim_class": item.ClaimVerification, "reason": "ok", "evidence": []string{"file:a.go"},
			"actor_kind": "human", "actor": "owner",
		}
		if amendmentID != "" {
			payload["amendment_id"] = amendmentID
		}
		raw, _ := json.Marshal(payload)
		return write(t, s, func(ctx context.Context, tx *store.Tx) error {
			_, err := item.RecordVerdict(ctx, tx, record.Envelope{Kind: item.VerdictRecordKind, ID: "v", Payload: raw, CreatedAt: triageAt})
			return err
		})
	}
	// No amendment yet: a verdict naming none is fine, one naming an unknown id is stale.
	wantRule(t, verdict("amend-nope-1"), "amendment-stale")
	if _, err := call(t, s, item.RewriteCallInput{ItemID: id, Caller: "operator", Flaws: []string{"F4"}, Evidence: "x", At: triageAt}); err != nil {
		t.Fatal(err)
	}
	a, err := amend(t, s, id, validStatement())
	if err != nil {
		t.Fatal(err)
	}
	wantRule(t, verdict("amend-"+id+"-0"), "amendment-stale")
	if err := verdict(a.AmendmentID); err != nil {
		t.Fatalf("a verdict under the latest amendment: %v", err)
	}
}

func TestRecordFilingReadAtMostOnceAndShow(t *testing.T) {
	s, id := openAmendStore(t)
	if err := write(t, s, func(ctx context.Context, tx *store.Tx) error {
		if err := item.RecordFilingRead(ctx, tx, item.FilingRead{
			ItemID: id, RunID: "run-read-1", Clean: true, ReadAt: triageAt,
		}); err != nil {
			return err
		}
		// Second write for the same item_id is a no-op (at-most-once).
		return item.RecordFilingRead(ctx, tx, item.FilingRead{
			ItemID: id, RunID: "run-read-2", Clean: false, CallID: "call-ignored", ReadAt: triageAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		fr, err := item.ReadFilingRead(r, id)
		if err != nil {
			return err
		}
		if fr == nil || !fr.Clean || fr.RunID != "run-read-1" {
			t.Fatalf("ReadFilingRead = %+v, want clean run-read-1", fr)
		}
		batch, err := item.ReadFilingReadsForItems(r, []string{id, "missing"})
		if err != nil {
			return err
		}
		if len(batch) != 1 || batch[id].RunID != "run-read-1" {
			t.Fatalf("ReadFilingReadsForItems = %+v", batch)
		}
		filed, err := item.ReadFiledRequestsForItems(r, []string{id, "missing"})
		if err != nil {
			return err
		}
		if !filed[id] || filed["missing"] {
			t.Fatalf("ReadFiledRequestsForItems = %+v", filed)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		env, err := item.ShowWithQuestions(r, id, "", nil)
		if err != nil {
			return err
		}
		payload = env.Payload
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), `"filing_read"`) || !strings.Contains(string(payload), `"run-read-1"`) {
		t.Fatalf("ShowWithQuestions missing filing_read:\n%s", payload)
	}
}
