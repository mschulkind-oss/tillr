package drain

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const splitExample = `{
  "parts": [
    {"label":"second", "title":"Second part", "share":"Deliver B", "leaves":{"first":"Deliver A"}, "criteria":["B works"], "follows":["first"], "required":true},
    {"label":"first", "title":"First part", "share":"Deliver A", "leaves":{"second":"Deliver B"}, "criteria":["A works"], "required":true},
    {"label":"extra", "title":"Optional part", "share":"Give an example", "required":false}
  ],
  "coverage": {"c5":[{"clause":"A works；", "part":"first"},{"clause":"B works.", "part":"second"}], "c6":[{"closing_check":true}]}
}`

const splitParentWords = "  Owner's words\n\nKeep this whitespace.\n"

func splitFixture(t *testing.T) (refusalLoopFixture, *Loop, string) {
	t.Helper()
	return splitFixtureWithCriterion(t, "A works； B works.")
}

func splitFixtureWithCriterion(t *testing.T, criterion string) (refusalLoopFixture, *Loop, string) {
	t.Helper()
	f, l := passFixture(t, "queue-before", "queue-after")
	var parent string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := item.Place(context.Background(), tx, "queue-before", item.Destination{To: "first"}, l.cfg.Now(), "operator", "test"); err != nil {
			return err
		}
		env, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
			Title: "Parent request", Words: []byte(splitParentWords), Criteria: []string{criterion, "Together they work"},
			Ordinary: true, At: l.cfg.Now(), Destination: item.Destination{Before: "queue-after"},
		})
		if err != nil {
			return err
		}
		parent = env.ID
		_, err = item.SetDeps(context.Background(), tx, "queue-after", []string{parent}, nil, l.cfg.Now())
		return err
	})
	return f, l, parent
}

func TestFileSplitFilesPartsAndKeepsParentHeld(t *testing.T) {
	f, l, parent := splitFixture(t)
	ctx := context.Background()
	file := func() (map[string]string, error) {
		return FileSplit(ctx, f.root, f.storePath, parent, strings.NewReader(splitExample), l.cfg.Now())
	}
	parts, err := file()
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 3 {
		t.Fatalf("filed parts: %v", parts)
	}
	head := eventCount(t, f.storePath)
	if replay, err := file(); err != nil || !reflect.DeepEqual(parts, replay) || eventCount(t, f.storePath) != head {
		t.Fatalf("replay: %v, %v (want %v without writes)", replay, err, parts)
	}
	if _, err := FileSplit(ctx, f.root, f.storePath, parent, strings.NewReader(strings.Replace(splitExample, "Deliver B", "Different work", 1)), l.cfg.Now()); err == nil {
		t.Fatal("replaced a filed statement")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		r := tx.Reader()
		edges, err := readEdges(r)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(edges[parts["second"]], []itemEdge{{Target: parts["first"], Kind: item.EdgeKindBlockedBy}}) || len(edges[parts["first"]]) != 0 || len(edges[parts["extra"]]) != 0 || len(edges[parent]) != 2 || !reflect.DeepEqual(edges["queue-after"], []itemEdge{{Target: parent, Kind: item.EdgeKindBlockedBy}}) {
			t.Fatalf("edges: %v", edges)
		}
		rows, err := readItems(r)
		if err != nil {
			return err
		}
		var order []string
		for _, row := range rows {
			switch row.ItemID {
			case parts["first"], parts["second"], parts["extra"]:
				if row.Express || row.Seat != "build" || row.State != "in-queue" {
					t.Errorf("part: %+v", row)
				}
			case parent:
				if row.State != "blocked" {
					t.Errorf("parent state: %s", row.State)
				}
			}
			order = append(order, row.ItemID)
		}
		want := []string{"queue-before", parts["first"], parts["second"], parts["extra"], parent, "queue-after"}
		if !reflect.DeepEqual(order, want) {
			t.Errorf("queue: %v, want %v", order, want)
		}
		words, err := item.RequestWords(r, parts["second"])
		if err != nil || !strings.HasPrefix(string(words), splitParentWords) || !strings.Contains(string(words), "Deliver B") || !strings.Contains(string(words), "first: Deliver A") {
			t.Errorf("words: %q (%v)", words, err)
		}
		var criteria, unchanged int
		if err := r.QueryRow(`SELECT count(*) FROM item_criteria WHERE item_id=?`, parts["second"]).Scan(&criteria); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM item_criteria WHERE item_id=? AND (criterion_id, text) IN (('c5','A works； B works.'),('c6','Together they work'))`, parent).Scan(&unchanged); err != nil {
			return err
		}
		if criteria != 5 || unchanged != 2 {
			t.Errorf("part has %d criteria; %d parent criteria unchanged", criteria, unchanged)
		}
		return nil
	})
	checkWhy := func(closingCheck bool) {
		t.Helper()
		s, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			a, err := WhyForItem(r, Pass{Now: l.cfg.Now().Format(time.RFC3339)}, nil, nil, parent)
			if err != nil {
				return err
			}
			for _, row := range a.Rows {
				if row.ItemID != parent {
					continue
				}
				if row.State != StateBlocked || row.Decision.Action != ActionHold || row.Class != "waits on work" || (row.Mover == "review") != closingCheck {
					t.Fatalf("parent why (closingCheck=%v): %+v", closingCheck, row)
				}
				return nil
			}
			return errors.New("missing parent why row")
		}); err != nil {
			t.Fatal(err)
		}
	}
	checkWhy(false)
	for _, label := range []string{"first", "second"} {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			// Simulate the state written by the ordinary lander after settlement.
			_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, parts[label])
			return err
		})
		checkWhy(label == "second")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, move := range []struct {
			state  string
			waiter []item.WaitingOn
		}{
			{state: "in-queue"},
			{state: "blocked", waiter: []item.WaitingOn{{Waiter: "item:" + parts["first"], Reason: "replace the wait"}}},
		} {
			_, err := item.SetState(ctx, tx, parent, move.state, l.cfg.Now(), move.waiter...)
			if e, ok := item.RejectionOf(err); !ok || e.Rule != "split-parent-held" {
				t.Fatalf("split parent could change its hold: %v", err)
			}
		}
		env, err := item.ReadStored(tx.Reader(), parent, f.root)
		if err != nil {
			return err
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		payload["state"] = json.RawMessage(`"in-queue"`)
		env.Payload, err = json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = item.Apply(ctx, tx, env)
		if e, ok := item.RejectionOf(err); !ok || e.Rule != "split-parent-held" {
			t.Fatalf("record could put split parent back into the build queue: %v", err)
		}
		return nil
	})
}

func TestFileSplitAcceptsUnspacedSentencesAndPreservesUnicode(t *testing.T) {
	f, l, parent := splitFixtureWithCriterion(t, "保存する。表示する。")
	body := strings.NewReplacer("A works；", "保存する。", "B works.", "表示する。",
		"Give an example", `Example \uD83D\uDE00 � \\uD800`).Replace(splitExample)
	parts, err := FileSplit(context.Background(), f.root, f.storePath, parent, strings.NewReader(body), l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		words, err := item.RequestWords(tx.Reader(), parts["extra"])
		if err == nil && !strings.Contains(string(words), `Example 😀 � \uD800`) {
			t.Errorf("share did not preserve Unicode and the literal escape: %q", words)
		}
		return err
	})
}

func TestFileSplitUnspacedSemicolon(t *testing.T) {
	for _, sep := range []string{";", "；"} {
		t.Run(sep, func(t *testing.T) {
			f, l, parent := splitFixtureWithCriterion(t, "A works"+sep+"B works.")
			body := strings.Replace(splitExample, "A works；", "A works"+sep, 1)
			parts, err := FileSplit(context.Background(), f.root, f.storePath, parent, strings.NewReader(body), l.cfg.Now())
			if err != nil || len(parts) != 3 {
				t.Fatalf("split at an exact clause boundary: %v, %v", parts, err)
			}
		})
	}
}

func TestFileSplitRefusesDecimalFragments(t *testing.T) {
	f, l, parent := splitFixtureWithCriterion(t, "The value is 3.14.")
	body := strings.NewReplacer("A works；", "The value is 3.", "B works.", "14.").Replace(splitExample)
	before := eventCount(t, f.storePath)
	parts, err := FileSplit(context.Background(), f.root, f.storePath, parent, strings.NewReader(body), l.cfg.Now())
	if parts != nil || err == nil || !strings.Contains(err.Error(), "coverage for c5") || eventCount(t, f.storePath) != before {
		t.Fatalf("split inside a decimal: %v, %v", parts, err)
	}
}

func TestFileSplitKeepsOwnerApprovalHold(t *testing.T) {
	f, l, parent := splitFixture(t)
	ctx := context.Background()
	wait := item.WaitingOn{Waiter: "owner", Reason: "Do not start any implementation until the owner authorizes it", Source: "state"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, parent, StateBlocked, l.cfg.Now(), wait)
		return err
	})
	before := eventCount(t, f.storePath)
	file := func() (map[string]string, error) {
		return FileSplit(ctx, f.root, f.storePath, parent, strings.NewReader(splitExample), l.cfg.Now())
	}
	if ids, err := file(); ids != nil || err == nil || !strings.Contains(err.Error(), wait.Reason) || !strings.Contains(err.Error(), "authorize the work or keep it held") {
		t.Fatalf("expected an owner decision with the original reason, got %v, %v", ids, err)
	}
	if eventCount(t, f.storePath) != before {
		t.Fatal("refused split appended events")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		got, underlying, err := item.ReadWaitingOn(tx.Reader(), parent)
		if err != nil || got == nil || *got != wait || underlying != StateInQueue {
			t.Fatalf("refused split changed the wait: %v, %s, %v", got, underlying, err)
		}
		var items, splits int
		if err := tx.QueryRow(`SELECT (SELECT count(*) FROM items), (SELECT count(*) FROM item_splits)`).Scan(&items, &splits); err != nil {
			return err
		}
		if items != 3 || splits != 0 {
			t.Fatalf("refused split filed work: %d items, %d split receipts", items, splits)
		}
		// Simulate the owner clearing the approval hold, then retry the same statement.
		_, err = item.SetState(ctx, tx, parent, StateInQueue, l.cfg.Now())
		return err
	})
	if ids, err := file(); err != nil || len(ids) != 3 {
		t.Fatalf("split after approval: %v, %v", ids, err)
	}
}

func TestFileSplitRefusesOutstandingParentHolds(t *testing.T) {
	for _, name := range []string{"named item wait", "plan wait", "owner-only criterion", "published owner question"} {
		t.Run(name, func(t *testing.T) {
			f, l, parent := splitFixture(t)
			ctx := context.Background()
			var reasons []string
			fixtureWrite(t, f, func(tx *store.Tx) error {
				switch name {
				case "owner-only criterion":
					question := "May implementation proceed without a migration?"
					reasons = []string{"c5", question, "record the ruling or keep the work held"}
					_, err := tx.Exec(`UPDATE item_criteria SET text=?, claim_class='owner-only' WHERE item_id=? AND criterion_id='c5'`, question, parent)
					return err
				case "published owner question":
					reasons = []string{"docs/decision.md#question", "record the ruling or keep the work held"}
					return item.RecordConflict(tx, item.Conflict{ConflictID: "split-question", ItemID: parent, RunID: "prior-run",
						Text: "May implementation proceed?", WaitingOn: "owner", Status: "question",
						QuestionRef: reasons[0], QuestionHead: "published-head", QuestionRunID: "question-run"}, l.cfg.Now())
				default:
					waiter, reason := "item:queue-before", "Wait for the prerequisite to land before starting any work"
					if name == "plan wait" {
						waiter, reason = "plan", "Wait for the plan to settle before starting work"
					}
					reasons = []string{waiter, reason}
					_, err := item.SetState(ctx, tx, parent, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: waiter, Reason: reason})
					return err
				}
			})
			body := splitExample
			if name == "owner-only criterion" {
				// Valid whole-criterion coverage isolates the existing hold.
				body = strings.Replace(body, `{"clause":"A works；", "part":"first"},{"clause":"B works.", "part":"second"}`, `{"part":"first"}`, 1)
			}
			before := eventCount(t, f.storePath)
			ids, err := FileSplit(ctx, f.root, f.storePath, parent, strings.NewReader(body), l.cfg.Now())
			after := eventCount(t, f.storePath)
			if ids != nil || err == nil || before != after {
				t.Fatalf("filing must not bypass the hold: %v, %v (events %d -> %d)", ids, err, before, after)
			}
			for _, reason := range reasons {
				if !strings.Contains(err.Error(), reason) {
					t.Errorf("refusal should include %q: %v", reason, err)
				}
			}
		})
	}
}

func TestSplitParentRequiresLandingForManualCheck(t *testing.T) {
	f, l, parent := splitFixture(t)
	ctx := context.Background()
	parts, err := FileSplit(ctx, f.root, f.storePath, parent, strings.NewReader(splitExample), l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, parts["first"]); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(ctx, tx, parts["second"], StateResolvedElsewhere, l.cfg.Now(), item.MoveReceipt{
			By: "operator", Reason: "covered by the first part", ResolvesVia: "item:" + parts["first"],
		})
		return err
	})
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		a, err := WhyForItem(r, Pass{Now: l.cfg.Now().Format(time.RFC3339)}, nil, nil, parent)
		if err != nil {
			return err
		}
		for _, row := range a.Rows {
			if row.ItemID == parent {
				if row.State != StateBlocked || row.Decision.Action != ActionHold ||
					!reflect.DeepEqual(row.WaitingOn, []string{parts["second"]}) ||
					strings.Contains(row.Why+row.Mover, "check the parent's criteria by hand") {
					t.Fatalf("resolved elsewhere is not a required part's landing: %+v", row)
				}
				return nil
			}
		}
		return errors.New("missing parent why row")
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFileSplitRefusesWholeStatement(t *testing.T) {
	for _, tc := range []struct{ name, from, to, reason string }{
		{"unknown field", `"required":false`, `"required":false,"donor":"whole"`, "unknown field"},
		{"duplicate label", `"label":"extra"`, `"label":"first"`, "duplicate"},
		{"missing required choice", `, "required":false`, ``, "required"},
		{"one part", splitExample, `{"parts":[{"label":"alone","title":"One","share":"Everything","required":true}]}`, "at least two"},
		{"duplicate field", `"required":false`, `"required":false,"required":true`, "duplicate key"},
		{"case alias field", `"required":false`, `"required":false,"Required":true`, "unknown field"},
		{"wrong field case", `"part":"first"`, `"Part":"first"`, "unknown field"},
		{"unknown sibling", `"second":"Deliver B"`, `"missing":"Deliver B"`, "sibling"},
		{"unknown predecessor", `"follows":["first"]`, `"follows":["missing"]`, "follows"},
		{"cycle", `"required":false`, `"required":false,"follows":["second"]`, "cycle"},
		{"unknown coverage part", `"part":"first"`, `"part":"missing"`, "coverage"},
		{"unowned clause", `,{"clause":"B works.", "part":"second"}`, ``, "coverage"},
		{"midword fragments", `"A works；", "part":"first"},{"clause":"B works."`, `"A wor", "part":"first"},{"clause":"ks； B works."`, "coverage"},
		{"midclause fragments", `"A works；", "part":"first"},{"clause":"B works."`, `"A", "part":"first"},{"clause":"works； B works."`, "coverage"},
		{"invalid UTF-8", "Give an example", "malformed \xff", "UTF-8"},
		{"unpaired high surrogate", "Give an example", `Malformed \uD800 without low surrogate`, "unpaired surrogate"},
		{"unpaired low surrogate", "Give an example", `Malformed \udc00 without high surrogate`, "unpaired surrogate"},
		{"high surrogate followed by BMP", "Give an example", `Malformed \udbff\uFFFD`, "unpaired surrogate"},
		{"missing criterion", `, "c6":[{"closing_check":true}]`, ``, "c6"},
		{"all optional parts", splitExample, strings.NewReplacer(`"required":true`, `"required":false`, `{"clause":"A works；", "part":"first"},{"clause":"B works.", "part":"second"}`, `{"closing_check":true}`).Replace(splitExample), "at least one required part"},
		{"optional part owns clause", `"part":"second"`, `"part":"extra"`, "optional part"},
		{"optional part owns criterion", `{"clause":"A works；", "part":"first"},{"clause":"B works.", "part":"second"}`, `{"part":"extra"}`, "optional part"},
		{"late write failure", ``, ``, "injected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, parent := splitFixture(t)
			body := strings.Replace(splitExample, tc.from, tc.to, 1)
			if tc.name == "cycle" {
				body = strings.Replace(body, `"criteria":["A works"]`, `"criteria":["A works"],"follows":["extra"]`, 1)
			}
			if tc.name == "invalid UTF-8" {
				// Isolate decoding from clause-boundary validation.
				body = strings.Replace(body, `{"clause":"A works；", "part":"first"},{"clause":"B works.", "part":"second"}`, `{"part":"first"}`, 1)
			}
			if tc.name == "late write failure" {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`CREATE TRIGGER reject_split_block BEFORE UPDATE OF state ON items WHEN NEW.state='blocked' BEGIN SELECT RAISE(ABORT,'injected'); END`)
					return err
				})
			}
			before := eventCount(t, f.storePath)
			if ids, err := FileSplit(context.Background(), f.root, f.storePath, parent, strings.NewReader(body), l.cfg.Now()); ids != nil || err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("wanted %q refusal with no IDs, got %v, %v", tc.reason, ids, err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var items, words, edges, splits int
				for table, out := range map[string]*int{"items": &items, "request_words": &words, "item_edges": &edges, "item_splits": &splits} {
					if err := tx.QueryRow(`SELECT count(*) FROM ` + table).Scan(out); err != nil {
						return err
					}
				}
				if items != 3 || words != 1 || edges != 1 || splits != 0 {
					return errors.New("refusal changed items, words, edges or statements")
				}
				var state string
				if err := tx.QueryRow(`SELECT state FROM items WHERE item_id=?`, parent).Scan(&state); err != nil {
					return err
				}
				if state != StateInQueue {
					t.Errorf("refused split moved parent to %s", state)
				}
				return nil
			})
			if eventCount(t, f.storePath) != before {
				t.Fatal("refused split appended events")
			}
		})
	}
}

func TestWhyReportsSplitParentAndParts(t *testing.T) {
	f, l, parent := splitFixture(t)
	ctx := context.Background()
	parts, err := FileSplit(ctx, f.root, f.storePath, parent, strings.NewReader(splitExample), l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Mark "first" landed, "extra" held on owner, and leave "second" queued.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, parts["first"]); err != nil {
			return err
		}
		_, err := item.SetState(ctx, tx, parts["extra"], StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "owner", Reason: "needs clarification", Source: "state"})
		return err
	})

	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	pol := &Policy{
		Backends: map[string]Backend{"pi": {Adapter: "fixture"}},
		Seats: map[string]string{
			"build": "pi", "plan": "pi", "review": "pi", "scout": "pi",
			"test-run": "pi", "verify": "pi", "design": "pi", "edit": "pi",
			"tricky": "pi", "test-write": "pi", "docs": "pi", "classify": "pi",
		},
		ReadOnlySeats: []string{"scout", "test-run", "verify", "review", "classify"},
	}
	noLanes := []string{}
	readWhy := func() map[string]WhyRow {
		t.Helper()
		byID := map[string]WhyRow{}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			a, err := Why(r, Pass{Now: l.cfg.Now().Format(time.RFC3339), Root: f.root, AvailableLanes: &noLanes}, pol, nil)
			if err != nil {
				return err
			}
			for _, row := range a.Rows {
				byID[row.ItemID] = row
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return byID
	}

	byID := readWhy()
	// Non-split item has no SplitParent / SplitPart.
	if qb := byID["queue-before"]; qb.SplitParent != nil || qb.SplitPart != nil {
		t.Fatalf("non-split item got split fields: %+v", qb)
	}

	// Part row carries SplitPart with parent title and part label.
	sec := byID[parts["second"]]
	if sec.SplitPart == nil || sec.SplitPart.ParentID != parent || sec.SplitPart.ParentTitle != "Parent request" || sec.SplitPart.PartLabel != "second" || !sec.SplitPart.Required {
		t.Fatalf("second part SplitPart = %+v", sec.SplitPart)
	}
	ext := byID[parts["extra"]]
	if ext.SplitPart == nil || ext.SplitPart.Required {
		t.Fatalf("extra part SplitPart = %+v", ext.SplitPart)
	}

	// Parent row summarizes counts and surfaces held part reason & mover.
	prow := byID[parent]
	if prow.SplitParent == nil {
		t.Fatalf("parent missing SplitParent: %+v", prow)
	}
	if prow.SplitParent.TotalParts != 3 || prow.SplitParent.RequiredParts != 2 || prow.SplitParent.RequiredLanded != 1 || prow.SplitParent.Landed != 1 || prow.SplitParent.Held != 1 || prow.SplitParent.Queued != 1 {
		t.Fatalf("unexpected SplitParent counts: %+v", prow.SplitParent)
	}
	if prow.SplitParent.ProgressSummary != "1 of 2 required parts landed" {
		t.Fatalf("ProgressSummary = %q", prow.SplitParent.ProgressSummary)
	}
	if !strings.HasPrefix(prow.Why, "split into 3 parts: 1 landed, 1 held, 1 queued") {
		t.Fatalf("parent Why = %q", prow.Why)
	}
	if !strings.Contains(prow.Why, "held: extra (") || !strings.Contains(prow.Why, "mover:") {
		t.Fatalf("parent Why missing held part detail: %q", prow.Why)
	}
	if len(prow.SplitParent.HeldParts) != 1 || prow.SplitParent.HeldParts[0].Label != "extra" {
		t.Fatalf("HeldParts = %+v", prow.SplitParent.HeldParts)
	}

	// Closing a required part settles that requirement so the parent advances instead
	// of becoming an owner hold solely because the part did not land.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed', close_reason='resolved elsewhere' WHERE item_id=?`, parts["second"])
		return err
	})
	byID = readWhy()
	prow = byID[parent]
	if prow.Class != "waits on work" || prow.Mover != "review" {
		t.Fatalf("closed required part parent: class=%q mover=%q why=%q", prow.Class, prow.Mover, prow.Why)
	}
	if prow.SplitParent.Closed != 1 || prow.SplitParent.RequiredLanded != 2 {
		t.Fatalf("expected closed required part to satisfy parent, got %+v", prow.SplitParent)
	}

	// Replacing the close with a landing preserves the closing-check wait.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DROP TRIGGER IF EXISTS items_sm_update`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, parts["second"])
		return err
	})
	byID = readWhy()
	prow = byID[parent]
	if prow.Class != "waits on work" || prow.Mover != "review" {
		t.Fatalf("all-required-landed parent: class=%q mover=%q", prow.Class, prow.Mover)
	}
	if !strings.Contains(prow.Why, "split into 3 parts: 2 landed, 1 held; required parts have landed; waiting on the closing check") {
		t.Fatalf("all-required-landed Why = %q", prow.Why)
	}
	if prow.SplitParent.ProgressSummary != "2 of 2 required parts landed" {
		t.Fatalf("ProgressSummary = %q", prow.SplitParent.ProgressSummary)
	}
}

func TestSplitNoSplitDecisionReusedForUnchangedRevisionOnly(t *testing.T) {
	_, l, parent := splitFixture(t)
	ctx := context.Background()
	at := l.cfg.Now()
	size := candidateSize{Files: 8, AddedLines: 300, FileLimit: 5, AddedLineLimit: 200}
	original := Candidate{ItemID: parent, RunID: "run-a1", BaseSHA: "base-1", HeadSHA: "head-1"}
	sig, ok := splitSignalFor(size, 1)
	if !ok {
		t.Fatal("test candidate did not raise S1")
	}

	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.RecordSplitCall(ctx, tx, item.SplitCall{
			Caller: item.SplitCallerVerifier, Timestamp: at, ItemID: parent,
			RunID: original.RunID, DonorRef: pinRef(original.RunID),
			DonorSHA: original.HeadSHA, BaseSHA: original.BaseSHA,
			Signals: []item.SplitSignal{sig}, Status: item.SplitCallStatusPending,
		})
		if err != nil {
			return err
		}
		_, err = item.AnswerSplitNoSplit(ctx, tx, parent, "run-design", "the files share one invariant", at.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	for attempt := 2; attempt <= 5; attempt++ {
		candidate := original
		candidate.RunID = "run-a" + string(rune('0'+attempt))
		call, err := l.verifierSplitCall(ctx, candidate, &size, nil, at)
		if err != nil {
			t.Fatal(err)
		}
		if call != nil {
			t.Fatalf("attempt %d filed duplicate split call for unchanged revision: %+v", attempt, call)
		}
	}

	for _, tc := range []struct {
		name             string
		baseSHA, headSHA string
	}{
		{name: "advanced candidate", baseSHA: original.BaseSHA, headSHA: "head-2"},
		{name: "advanced base revision", baseSHA: "base-2", headSHA: original.HeadSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := original
			candidate.RunID = "run-carry-" + tc.name
			candidate.BaseSHA, candidate.HeadSHA = tc.baseSHA, tc.headSHA
			call, err := l.verifierSplitCall(ctx, candidate, &size, nil, at)
			if err != nil {
				t.Fatal(err)
			}
			if call != nil {
				t.Fatalf("advancing revision re-filed an unchanged-scope split call: %+v", call)
			}
		})
	}
}

func TestSplitCallBriefIncludesAmendmentContractForFiledRequest(t *testing.T) {
	f, l, parent := splitFixture(t)
	tmpl := filepath.Join(t.TempDir(), "brief-template.md")
	writeForkFile(t, tmpl, "# {{ITEM_ID}} {{TITLE}}\n## Task\n{{TASK}}\n## Criteria\n{{CRITERION_1}}\n## Facts\n{{FACTS}}\n## Settled\n{{SETTLED}}\n")
	stager := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store, Template: tmpl, Now: l.cfg.Now}
	spec := StageSpec{
		LaneID:     "lane-1",
		ItemID:     parent,
		RunID:      "run-split-brief",
		Backend:    "designer",
		BaseSHA:    runGit(t, f.root, "rev-parse", "HEAD"),
		WorkingDir: WorktreeDir,
		SplitCall: &item.SplitCall{
			CallID:  1,
			Caller:  item.SplitCallerVerifier,
			ItemID:  parent,
			RunID:   "run-verify-1",
			Signals: []item.SplitSignal{{Signal: item.SplitSignalS1, Files: 25, AddedLines: 450}},
		},
	}
	if err := stager.Stage(context.Background(), spec); err != nil {
		t.Fatalf("Stage split-call brief: %v", err)
	}
	briefBytes, err := os.ReadFile(filepath.Join(l.cfg.LaneRoot, "lane-1", BriefFile))
	if err != nil {
		t.Fatalf("read brief.md: %v", err)
	}
	brief := string(briefBytes)
	for _, want := range []string{
		"amendment-statement.json",
		"requires_candidate_change",
		"Flaw catalog (config/tillr/request-flaws.json)",
		"F4",
		"Amendment contract",
	} {
		if !strings.Contains(brief, want) {
			t.Errorf("split-call brief missing %q:\n%s", want, brief)
		}
	}
}

func TestSettleSplitCallRunWithAmendment(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		requiresCandidateChange bool
		singleWorker            bool
	}{
		{name: "direct-to-verify", requiresCandidateChange: false},
		{name: "return-to-worker-session", requiresCandidateChange: true},
		{name: "single-worker-return-keeps-amendment", requiresCandidateChange: true, singleWorker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, parent := splitFixture(t)
			ctx := context.Background()
			l.cfg.Policy = splitTestDesignPolicy(t, "designer")

			refusedRunID := "run-amend-split-verify"
			wfJSON := `{"name":"planned-build","version":1,"stages":[{"id":"plan","kind":"agent","seat":"plan","access":"read_only"},{"id":"work","kind":"agent","seat":"build","access":"write"},{"id":"verify","kind":"agent","seat":"verify","access":"read_only","judge_classes":["verification-only"]}],"edges":[{"from_node":"plan","to_node":"work"},{"from_node":"work","to_node":"verify"}],"exit":{"requires_nodes":["plan","work","verify"],"requires_candidate":"commit_required","evaluator_slot":"verify"}}`
			if tc.singleWorker {
				wfJSON = `{"name":"single-worker","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[]}`
			}
			var wf Workflow
			if err := json.Unmarshal([]byte(wfJSON), &wf); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows", wf.Name+"@v1.json"), wfJSON)
			s, err := store.Open(ctx, l.cfg.Store, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				pw := pendingWork{
					BaseSHA: runGit(t, f.root, "rev-parse", "HEAD"),
					Decision: Decision{
						ItemID:   parent,
						LaneID:   "lane-1",
						Workflow: &wf,
						RunRequest: &run.Request{
							RunID:   refusedRunID,
							ItemID:  parent,
							LaneID:  "lane-1",
							Backend: "builder",
						},
					},
				}
				if err := appendEffect(tx, dispatchStartedKind, refusedRunID, pw, l.cfg.Now()); err != nil {
					return err
				}
				return appendEffect(tx, examinationDoneKind, refusedRunID, Candidate{ItemID: parent, RunID: refusedRunID, LaneID: "lane-1"}, l.cfg.Now())
			}); err != nil {
				t.Fatal(err)
			}
			s.Close()

			feedback := &verifyFeedback{
				Findings: []verifyFindingRecord{
					{Criterion: "c5", Reason: "second case missing"},
				},
			}
			base, head, _ := recordTestSplitCallFromRefusal(t, f, l, parent, refusedRunID, 3, 2, false, feedback)

			s, err = store.Open(ctx, l.cfg.Store, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes(lane_id, state) VALUES (?,'free')`, "lane-1"); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq) VALUES (?,?,?,?,?,?,?,?,?,(SELECT MAX(seq) FROM events))`,
					refusedRunID, parent, "lane-1", "builder", run.StateExited, 0, 1000, 2000, "[]")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			s.Close()

			// 1. Malformed amendment-statement.json is refused back to design without losing the candidate.
			d := decisionFor(t, l, parent).decision
			if d.Action != ActionDispatch || d.Seat != "design" || d.SplitCall == nil {
				t.Fatalf("expected split-call design dispatch, got %+v", d)
			}
			badRunID := d.RunRequest.RunID
			badDir := run.DurableDir(filepath.Join(f.laneRoot, d.LaneID), badRunID)
			if err := os.MkdirAll(badDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(badDir, amendmentStatementFile), []byte(`{"reasons":[{"flaw":"F5","evidence":"not amendable"}]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			badRec := run.Record{RunID: badRunID, ItemID: parent, LaneID: d.LaneID, Backend: "designer", State: run.StateExited, ExitCode: intPtr(0)}
			if out := l.settleSplitCallRun(ctx, d, *d.RunRequest, badRec, d.LaneID, "RESULT: done\n", l.cfg.Now()); out.err != nil {
				t.Fatalf("settleSplitCallRun malformed amendment error = %v", out.err)
			}
			if err := l.readStore(ctx, func(r *store.Reader) error {
				p, err := item.PendingSplitCall(r, parent)
				if err != nil {
					return err
				}
				if p == nil || p.Status != item.SplitCallStatusPending || p.LastRejectionReason == "" || p.DonorSHA != head {
					t.Fatalf("expected pending split call with rejection reason and intact donor %s, got %+v", head, p)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			// 2. Valid amendment-statement.json settles the split call in the same tx as RecordAmendment.
			d2 := decisionFor(t, l, parent).decision
			if d2.Action != ActionDispatch || d2.Seat != "design" || d2.SplitCall == nil || d2.SplitCall.LastRejectionReason == "" {
				t.Fatalf("expected re-dispatch to design with rejection reason, got %+v", d2)
			}
			designRunID := d2.RunRequest.RunID
			designDir := run.DurableDir(filepath.Join(f.laneRoot, d2.LaneID), designRunID)
			if err := os.MkdirAll(filepath.Join(l.laneTarget(d2.LaneID), "docs", "design"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(l.laneTarget(d2.LaneID), "docs", "design", "amended.md"), "# Amended decision\n")
			runGit(t, l.laneTarget(d2.LaneID), "add", "docs/design/amended.md")
			runGit(t, l.laneTarget(d2.LaneID), "commit", "-qm", "docs: preserve amended design")
			amendmentHead := runGit(t, l.laneTarget(d2.LaneID), "rev-parse", "HEAD")
			if err := os.MkdirAll(designDir, 0o755); err != nil {
				t.Fatal(err)
			}
			stmt := map[string]any{
				"reasons": []map[string]any{{"flaw": "F4", "evidence": "defer second case to follow-up"}},
				"scope":   []string{"Deliver first case"},
				"criteria": map[string]any{
					"c5": map[string]any{"action": "keep"},
					"c6": map[string]any{"action": "keep"},
				},
				"deferred_cases": []map[string]any{
					{"label": "second", "title": "Second case", "case_text": "Handle second case."},
				},
				"remaining_followup": map[string]any{
					"label": "rest", "title": "Remaining cases", "case_text": "Handle remaining cases.",
				},
				"requires_candidate_change": tc.requiresCandidateChange,
			}
			rawStmt, err := json.Marshal(stmt)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(designDir, amendmentStatementFile), rawStmt, 0o644); err != nil {
				t.Fatal(err)
			}
			s, err = store.Open(ctx, l.cfg.Store, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes(lane_id, state) VALUES (?,'free')`, d2.LaneID); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq) VALUES (?,?,?,?,?,?,?,?,?,(SELECT MAX(seq) FROM events))`,
					designRunID, parent, d2.LaneID, "designer", run.StateExited, 0, 3000, 4000, "[]")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			s.Close()

			rec := run.Record{RunID: designRunID, ItemID: parent, LaneID: d2.LaneID, Backend: "designer", State: run.StateExited, ExitCode: intPtr(0)}
			if out := l.settleSplitCallRun(ctx, d2, *d2.RunRequest, rec, d2.LaneID, "RESULT: done\n", l.cfg.Now()); out.err != nil {
				t.Fatalf("settleSplitCallRun valid amendment error = %v", out.err)
			}

			if err := l.readStore(ctx, func(r *store.Reader) error {
				p, err := item.PendingSplitCall(r, parent)
				if err != nil || p != nil {
					t.Fatalf("expected no pending split call, got %+v, %v", p, err)
				}
				calls, err := item.ReadSplitCalls(r, parent)
				if err != nil || len(calls) != 1 {
					t.Fatalf("calls = %+v, %v", calls, err)
				}
				if calls[0].Status != item.SplitCallStatusAmended || calls[0].AmendmentID == "" || calls[0].LastRejectionReason != "" {
					t.Fatalf("unexpected amended split call: %+v", calls[0])
				}
				if calls[0].DonorSHA != amendmentHead || calls[0].DonorRef != pinRef(designRunID) {
					t.Fatalf("amended split donor = %s (%s), want design head %s (%s)", calls[0].DonorSHA, calls[0].DonorRef, amendmentHead, pinRef(designRunID))
				}
				ams, err := item.Amendments(r, parent)
				if err != nil || len(ams) != 1 || ams[0].AmendmentID != calls[0].AmendmentID {
					t.Fatalf("expected matching amendment, got %+v, %v", ams, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			// 3. Next planner decision routes to verify (when requires_candidate_change=false)
			// or back to the worker's own session (when requires_candidate_change=true),
			// preserving the pinned donor candidate in both cases.
			next := decisionFor(t, l, parent).decision
			if next.Action != ActionDispatch || next.SplitCall != nil {
				t.Fatalf("expected non-split-call dispatch after amendment, got %+v", next)
			}
			if next.NodeBaseSHA != amendmentHead || next.SplitDonor == nil || next.SplitDonor.SHA != amendmentHead || next.SplitDonor.BaseSHA != base {
				t.Fatalf("expected amendment donor (%s..%s), got node=%s donor=%+v", base, amendmentHead, next.NodeBaseSHA, next.SplitDonor)
			}
			if tc.requiresCandidateChange {
				if next.Seat != "build" || next.Returned == nil {
					t.Fatalf("expected Seat=build with kept amendment head %s, got seat=%q returned=%+v", amendmentHead, next.Seat, next.Returned)
				}
				if !tc.singleWorker && (next.Returned.WorkerSession == nil || next.Returned.WorkerSession.HeadSHA != amendmentHead) {
					t.Fatalf("expected resumed worker at amendment head %s, got %+v", amendmentHead, next.Returned.WorkerSession)
				}
			} else if next.Seat != "verify" {
				t.Fatalf("expected Seat=verify, got %q", next.Seat)
			}
		})
	}
}

// carryForwardFixture records a verifier split call for run-a1 with the given donor paths
// and failure causes, then settles it with the given answer ("no-split" or "amended").
func carryForwardFixture(t *testing.T, answer string, sig item.SplitSignal, donor, failure []string) (*Loop, string, time.Time) {
	t.Helper()
	_, l, parent := splitFixture(t)
	ctx := context.Background()
	at := l.cfg.Now()
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.RecordSplitCall(ctx, tx, item.SplitCall{
			Caller: item.SplitCallerVerifier, Timestamp: at, ItemID: parent,
			RunID: "run-a1", DonorRef: pinRef("run-a1"), DonorSHA: "head-1", BaseSHA: "base-1",
			Signals: []item.SplitSignal{sig}, Status: item.SplitCallStatusPending,
			DonorPaths: donor, FailureEvidence: failure,
		}); err != nil {
			return err
		}
		if answer == item.SplitCallStatusAmended {
			if _, err := tx.Exec(`INSERT INTO request_amendments (amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at)
				VALUES ('amend-1', ?, 1, 'run-design', '[]', '{}', 'hash-1', ?)`, parent, at.Format(time.RFC3339Nano)); err != nil {
				return err
			}
			_, err := item.MarkSplitCallAmended(ctx, tx, parent, "run-design", "amend-1", at.Add(time.Minute))
			return err
		}
		_, err := item.AnswerSplitNoSplit(ctx, tx, parent, "run-design", "one invariant", at.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return l, parent, at
}

func TestVerifierSplitAnswerCarriesForwardAcrossAdvancingRevisions(t *testing.T) {
	ctx := context.Background()
	s12 := item.SplitSignal{Signal: item.SplitSignalS12, Files: 2, AddedLines: 40, FileLimit: 5, AddedLineLimit: 200, Attempt: 2}
	s1 := item.SplitSignal{Signal: item.SplitSignalS1, Files: 8, AddedLines: 300, FileLimit: 5, AddedLineLimit: 200}
	for _, answer := range []string{item.SplitCallStatusNoSplit, item.SplitCallStatusAmended} {
		for _, tc := range []struct {
			name    string
			sig     item.SplitSignal
			donor   []string
			failure []string
			cand    Candidate
			covered bool
		}{
			{name: "S12 advanced revision same paths", sig: s12, donor: []string{"a.go"}, failure: []string{"gate:x"},
				cand: Candidate{BaseSHA: "base-2", HeadSHA: "head-2"}, covered: true},
			{name: "S12 in-place edit within same paths", sig: s12, donor: []string{"a.go"}, failure: []string{"gate:x"},
				cand: Candidate{BaseSHA: "base-1", HeadSHA: "head-3"}, covered: true},
			{name: "S12 new donor path", sig: s12, donor: []string{"a.go"}, failure: []string{"gate:x"},
				cand: Candidate{BaseSHA: "base-2", HeadSHA: "head-2"}, covered: false},
			{name: "S12 new failure cause", sig: s12, donor: []string{"a.go"}, failure: []string{"gate:x"},
				cand: Candidate{BaseSHA: "base-2", HeadSHA: "head-2"}, covered: false},
			{name: "S1 non-growing advance", sig: s1, donor: []string{"a.go"}, failure: []string{"gate:x"},
				cand: Candidate{BaseSHA: "base-2", HeadSHA: "head-2"}, covered: true},
			{name: "S1 review growth below material boundary", sig: s1, donor: []string{"a.go"}, failure: []string{"gate:x"},
				cand: Candidate{BaseSHA: "base-2", HeadSHA: "head-2"}, covered: true},
			{name: "S1 fifty percent growth", sig: s1, donor: []string{"a.go"}, failure: []string{"gate:x"},
				cand: Candidate{BaseSHA: "base-2", HeadSHA: "head-2"}, covered: false},
			{name: "S1 thousand line growth", sig: s1, donor: []string{"a.go"}, failure: []string{"gate:x"},
				cand: Candidate{BaseSHA: "base-2", HeadSHA: "head-2"}, covered: false},
			{name: "S1 donor growth", sig: s1, donor: []string{"a.go"}, failure: []string{"gate:x"},
				cand: Candidate{BaseSHA: "base-2", HeadSHA: "head-2"}, covered: false},
		} {
			t.Run(answer+"/"+tc.name, func(t *testing.T) {
				l, parent, at := carryForwardFixture(t, answer, tc.sig, tc.donor, tc.failure)
				candidate := tc.cand
				candidate.ItemID, candidate.RunID = parent, "run-next"
				size := candidateSize{Files: 2, AddedLines: 40, FileLimit: 5, AddedLineLimit: 200}
				if tc.sig.Signal == item.SplitSignalS1 {
					size = candidateSize{Files: 8, AddedLines: 300, FileLimit: 5, AddedLineLimit: 200}
					switch tc.name {
					case "S1 review growth below material boundary":
						size.AddedLines = 400
					case "S1 fifty percent growth":
						size.AddedLines = 450
					case "S1 thousand line growth":
						size.AddedLines = 1300
					case "S1 donor growth":
						size.Files = 9
					}
				}
				donor := tc.donor
				if tc.name == "S12 new donor path" || tc.name == "S1 donor growth" {
					donor = []string{"a.go", "b.go"}
				}
				failure := tc.failure
				if tc.name == "S12 new failure cause" {
					failure = []string{"gate:x", "gate:z"}
				}
				sig, ok := splitSignalFor(size, item.AttemptSplitLimit)
				if !ok {
					t.Fatal("candidate did not raise a split signal")
				}
				s, err := store.Open(ctx, l.cfg.Store, true)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				var covered bool
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					var err error
					covered, err = verifierSplitAnswerCovers(r, candidate, sig, donor, failure)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if covered != tc.covered {
					t.Fatalf("covered = %v, want %v (answer %s, at %v)", covered, tc.covered, answer, at)
				}
			})
		}
	}
}

func TestVerifierSplitAnswerLegacyEmptyDigestUsesExactSHA(t *testing.T) {
	ctx := context.Background()
	_, l, parent := splitFixture(t)
	at := l.cfg.Now()
	sig := item.SplitSignal{Signal: item.SplitSignalS12, Files: 2, AddedLines: 40, FileLimit: 5, AddedLineLimit: 200, Attempt: 2}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO split_calls (item_id, caller, run_id, donor_ref, donor_sha, base_sha, signals, status, design_run_id, amendment_id, no_split_reason, last_rejection_reason, created_at, answered_at)
			VALUES (?, ?, 'run-legacy', '', 'head-1', 'base-1', ?, ?, 'run-design', '', 'legacy', '', ?, ?)`,
			parent, item.SplitCallerVerifier, `[{"signal":"S12","files":2,"added_lines":40,"file_limit":5,"added_line_limit":200,"attempt":2}]`,
			item.SplitCallStatusNoSplit, at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		cand    Candidate
		covered bool
	}{
		{name: "exact base and head", cand: Candidate{BaseSHA: "base-1", HeadSHA: "head-1"}, covered: true},
		{name: "advanced head", cand: Candidate{BaseSHA: "base-1", HeadSHA: "head-2"}, covered: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := tc.cand
			candidate.ItemID = parent
			var covered bool
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				var err error
				covered, err = verifierSplitAnswerCovers(r, candidate, sig, nil, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if covered != tc.covered {
				t.Fatalf("covered = %v, want %v", covered, tc.covered)
			}
		})
	}
}

// TestVerifierSplitAnswerHonorsDigestWithoutGeneration covers answers stamped before the
// scope digest included the item generation: they carry forward across revisions until the
// scope they did record (edit revision, amendment, landing count) changes.
func TestVerifierSplitAnswerHonorsDigestWithoutGeneration(t *testing.T) {
	ctx := context.Background()
	sig := item.SplitSignal{Signal: item.SplitSignalS12, Files: 2, AddedLines: 40, FileLimit: 5, AddedLineLimit: 200, Attempt: 2}
	for _, answer := range []string{item.SplitCallStatusNoSplit, item.SplitCallStatusAmended} {
		t.Run(answer, func(t *testing.T) {
			l, parent, _ := carryForwardFixture(t, answer, sig, []string{"a.go"}, []string{"gate:x"})
			s, err := store.Open(ctx, l.cfg.Store, true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			exec := func(q string, args ...any) {
				t.Helper()
				if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(q, args...); return err }); err != nil {
					t.Fatal(err)
				}
			}
			covered := func() bool {
				t.Helper()
				var got bool
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					var err error
					got, err = verifierSplitAnswerCovers(r, Candidate{ItemID: parent, BaseSHA: "base-2", HeadSHA: "head-2"}, sig, []string{"a.go"}, []string{"gate:x"})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return got
			}

			var revision int
			var amendment string
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				var err error
				if revision, err = item.CurrentEditRevision(r, parent); err != nil {
					return err
				}
				amendment, err = item.LatestAmendmentID(r, parent)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			// The stored format is spelled out here so a change to the production digest cannot
			// silently change what this test treats as an existing row.
			old := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "edit_revision=%d\namendment=%s\nlandings=0\n", revision, amendment)))
			exec(`UPDATE split_calls SET scope_digest=? WHERE item_id=?`, old, parent)
			if !covered() {
				t.Fatal("an answer stored without a generation no longer covers its unchanged item")
			}
			exec(`UPDATE items SET edit_revision=edit_revision+1 WHERE item_id=?`, parent)
			if covered() {
				t.Fatal("an answer stored without a generation covered an edited item")
			}
		})
	}
}

// overCapSplit is a split whose "typed-admission" part carries five criteria of its own, one more
// than MaxRequestFilerCriteria allows. It is the statement the design seat wrote in the refused
// request (D-WBE7, docs/design/worktree-budget-largest-eviction.md Section 2.7).
const overCapSplit = `{
  "parts": [
    {"label":"typed-admission", "title":"Typed admission", "share":"Admit typed requests", "leaves":{"rest":"Keep the rest"}, "criteria":["T1","T2","T3","T4","T5"], "required":true},
    {"label":"rest", "title":"The rest", "share":"Keep the rest", "leaves":{"typed-admission":"Admit typed requests"}, "criteria":["R1"], "required":true}
  ],
  "coverage": {"c5":[{"clause":"A works；", "part":"typed-admission"},{"clause":"B works.", "part":"rest"}], "c6":[{"closing_check":true}]}
}`

// writeNodeOutputStatement writes a statement into the durable node outputs of runID, where the
// conflict-answer statements survive lane scratch collection (D-WBE7).
func writeNodeOutputStatement(t *testing.T, l *Loop, runID, name, body string) {
	t.Helper()
	dir := nodeOutputsDir(l.cfg.Root, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A split the store refuses is a statement rejection, and the dry run writes no part.
func TestValidateObstacleSplitRefusesOverCapPartAndWritesNothing(t *testing.T) {
	f, l, parent := splitFixture(t)
	ctx := context.Background()
	before := countRows(t, f, `SELECT COUNT(*) FROM items`)
	err := validateObstacleSplit(ctx, f.storePath, parent, []byte(overCapSplit), l.cfg.Now())
	if err == nil || !isStatementRejection(err) || !strings.Contains(err.Error(), `part "typed-admission": a request carries 4 fixed criteria and at most 4 of its own`) {
		t.Fatalf("over-cap split: err = %v, statement rejection = %v; want the typed-admission cap refusal", err, isStatementRejection(err))
	}
	if got := countRows(t, f, `SELECT COUNT(*) FROM items`); got != before {
		t.Fatalf("dry run wrote parts: items %d -> %d", before, got)
	}
	if err := validateObstacleSplit(ctx, f.storePath, parent, []byte(splitExample), l.cfg.Now()); err != nil {
		t.Fatalf("valid split refused: %v", err)
	}
	if got := countRows(t, f, `SELECT COUNT(*) FROM items`); got != before {
		t.Fatalf("valid dry run wrote parts: items %d -> %d", before, got)
	}
}

// A conflict-answer n2 whose n1 split statement the store refuses is refused as an obstacle
// statement, with no settle-failed hold and no part filed (the post-land path in answerBlock).
func TestAnswerBlockRefusesOverCapSplitWithoutSettleFailedHold(t *testing.T) {
	f, l, parent := splitFixture(t)
	ctx := context.Background()
	n1, n2 := "run-"+parent+"-a1-n1", "run-"+parent+"-a2-n2"
	writeNodeOutputStatement(t, l, n1, "split-statement.json", overCapSplit)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-" + n2, ItemID: parent, RunID: n1, Text: "a conflict", Status: "awaiting", WaitingOn: "design", DesignRunID: n2, BlockedCriteria: []string{}}, l.cfg.Now())
	})
	before := countRows(t, f, `SELECT COUNT(*) FROM items`)
	c, _ := conflictOf(t, f, parent)
	head := runGit(t, f.root, "rev-parse", "HEAD")
	candidate := Candidate{ItemID: parent, RunID: n2, AnswerRunID: n1, LaneID: "lane-1", HeadSHA: head, BaseSHA: head, BlockConflict: &c, ConflictAnswerOnTrunk: true}
	if err := l.answerBlock(ctx, candidate); err != nil {
		t.Fatalf("answerBlock: %v; want the statement refused, not an error", err)
	}
	if fault, held := faultOf(t, f, parent); held {
		t.Fatalf("refused split left a hold: %+v", fault)
	}
	if got, _ := conflictOf(t, f, parent); got.Status != "raised" || got.WaitingOn != "design" {
		t.Fatalf("conflict = %+v, want raised to design", got)
	}
	if got := countRows(t, f, `SELECT COUNT(*) FROM items`); got != before {
		t.Fatalf("refused split filed parts: items %d -> %d", before, got)
	}
}

// releaseSplitStatementSettleFaults clears a pre-fix settle-failed hold whose saved split statement
// the store still refuses, re-raising the conflict to design, and leaves holds it cannot prove.
func TestReleaseSplitStatementSettleFaultsClearsOnlyRejectedSplitHold(t *testing.T) {
	f, l, parent := splitFixture(t)
	ctx := context.Background()
	const unrelated, orphan = "queue-before", "queue-after"
	n1, n2 := "run-"+parent+"-a1-n1", "run-"+parent+"-a2-n2"
	writeNodeOutputStatement(t, l, n1, "split-statement.json", overCapSplit)
	rejection := validateObstacleSplit(ctx, f.storePath, parent, []byte(overCapSplit), l.cfg.Now())
	if rejection == nil {
		t.Fatal("over-cap split was not refused")
	}
	detail := ActionJudge + ": " + rejection.Error()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// The check run n2 was dispatched as the conflict-answer check of n1, so its statement is n1's.
		if err := appendEffect(tx, dispatchStartedKind, n2, pendingWork{Decision: Decision{ItemID: parent, LaneID: "lane-1", AnswerRunID: n1}}, l.cfg.Now()); err != nil {
			return err
		}
		conflict := func(id string, runID string) item.Conflict {
			return item.Conflict{ConflictID: "conflict-" + runID, ItemID: id, RunID: n1, Text: "a conflict", Status: "awaiting", WaitingOn: "design", DesignRunID: runID, BlockedCriteria: []string{}}
		}
		if err := item.RecordConflict(tx, conflict(parent, n2), l.cfg.Now()); err != nil {
			return err
		}
		// No saved split statement for this one: its detail alone does not prove a refusal.
		if err := item.RecordConflict(tx, conflict(orphan, "run-"+orphan+"-a2-n2"), l.cfg.Now()); err != nil {
			return err
		}
		if err := l.holdItemFaultTx(tx, Candidate{ItemID: parent, RunID: n2, LaneID: "lane-1"}, ReasonSettleFailed, detail); err != nil {
			return err
		}
		if err := l.holdItemFaultTx(tx, Candidate{ItemID: orphan, RunID: "run-" + orphan + "-a2-n2", LaneID: "lane-1"}, ReasonSettleFailed, detail); err != nil {
			return err
		}
		return l.holdItemFaultTx(tx, Candidate{ItemID: unrelated, RunID: "run-" + unrelated + "-a1-n1", LaneID: "lane-1"}, ReasonSettleFailed, "judge: some other failure")
	})
	before := countRows(t, f, `SELECT COUNT(*) FROM items`)
	if err := l.releaseSplitStatementSettleFaults(ctx); err != nil {
		t.Fatalf("releaseSplitStatementSettleFaults: %v", err)
	}
	if fault, held := faultOf(t, f, parent); held {
		t.Fatalf("rejected split hold still held: %+v", fault)
	}
	if got, _ := conflictOf(t, f, parent); got.Status != "raised" || got.WaitingOn != "design" || !strings.Contains(got.Text, rejection.Error()) {
		t.Fatalf("conflict = %+v, want raised to design with the rejection reason", got)
	}
	if _, held := faultOf(t, f, orphan); !held {
		t.Fatal("hold with no saved split statement was released")
	}
	if _, held := faultOf(t, f, unrelated); !held {
		t.Fatal("unrelated settle-failed hold was released")
	}
	if got := countRows(t, f, `SELECT COUNT(*) FROM items`); got != before {
		t.Fatalf("release filed parts: items %d -> %d", before, got)
	}
}
