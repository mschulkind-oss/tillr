package drain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func loadShippedWatchRule(t *testing.T, id string) watch.Rule {
	t.Helper()
	rules, err := watch.LoadRules(filepath.Join("..", "..", "tillr-watch", "rules"))
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == id })
	if idx < 0 {
		t.Fatalf("missing shipped watch rule %q", id)
	}
	return rules[idx]
}

func readItemWaiter(t *testing.T, f refusalLoopFixture, id string) string {
	t.Helper()
	var raw string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(waiting_on, '') FROM items WHERE item_id = ?`, id).Scan(&raw)
	})
	if raw == "" {
		return ""
	}
	var w item.WaitingOn
	if err := json.Unmarshal([]byte(raw), &w); err != nil {
		return raw
	}
	return w.Waiter
}

func evalWhaleConflictNotices(t *testing.T, storePath string, rule watch.Rule, now time.Time) []watch.Notice {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store for watch eval: %v", err)
	}
	defer s.Close()

	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	results, err := e.EvaluateRules(ctx)
	if err != nil {
		t.Fatalf("EvaluateRules: %v", err)
	}
	if len(results) != 1 || results[0].ID != rule.ID || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
		t.Fatalf("unexpected watch rule result: %+v", results)
	}
	notices, err := e.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatalf("Pending(operator-session): %v", err)
	}
	return notices
}

func TestUnifiedEscalationLadderActiveWhaleEscalation(t *testing.T) {
	ctx := context.Background()
	whaleRule := loadShippedWatchRule(t, "drain-conflict-whale")

	f, l, id := provenanceFixture(t, false, "")
	attachForegroundWatch(t, f, true)

	// Configure a policy with both build and design seats so the worker -> designer
	// rung is active.
	l.cfg.Policy = &Policy{
		Seats:    map[string]string{"build": "fixture", "design": "designer"},
		Backends: map[string]Backend{"fixture": {Adapter: "fixture"}, "designer": {Adapter: "fixture"}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = 'docs/design/x.md#a' WHERE item_id = ?`, id)
		return err
	})

	// Step 1 (worker -> designer): worker run reports a non-owner definition obstacle.
	const obstacleText = "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: request conflicts with design\nRESULT: blocked"
	if err := l.reportedBlock(ctx, Decision{ItemID: id, RunRequest: &run.Request{RunID: "run-w1"}}, obstacleText); err != nil {
		t.Fatalf("worker reportedBlock: %v", err)
	}
	c1, ok := conflictOf(t, f, id)
	if !ok {
		t.Fatal("missing conflict after worker block")
	}
	if c1.Status != "raised" || c1.WaitingOn != "design" {
		t.Fatalf("worker -> designer: got status=%q waiting_on=%q, want raised/design", c1.Status, c1.WaitingOn)
	}
	lanes := []string{"lane-1"}
	p := &planner{
		Tick:       Pass{AvailableLanes: &lanes},
		Policy:     l.cfg.Policy,
		ItemStates: map[string]string{id: StateBlocked},
		Conflicts:  map[string]item.Conflict{id: c1},
		Held:       map[string]bool{},
		Assigned:   map[string]bool{},
	}
	dDesign := p.ConflictDecision(itemRow{ItemID: id, State: StateBlocked, BodyRef: "docs/design/x.md#a"}, c1)
	if dDesign.Action != ActionDispatch || dDesign.RunRequest == nil || dDesign.RunRequest.Seat != "design" {
		t.Fatalf("designer dispatch decision = %+v, want ActionDispatch on design seat", dDesign)
	}

	// Step 2 (designer answers, returning item to worker).
	fixtureWrite(t, f, func(tx *store.Tx) error {
		c1.Status = "closed"
		c1.WaitingOn = "build"
		c1.DesignRunID = "run-d1"
		c1.AnswerHead = "abc123"
		return item.RecordConflict(tx, c1, l.cfg.Now())
	})
	if notices := evalWhaleConflictNotices(t, l.cfg.Store, whaleRule, l.cfg.Now()); len(notices) != 0 {
		t.Fatalf("expected 0 whale notices before whale escalation, got %+v", notices)
	}

	// Step 3 (worker -> designer -> whale): next worker reports the same unanswered
	// obstacle; with foreground_delivery showing an active whale, it escalates to
	// waiting_on="whale" and conflict-whale, never conflict-owner.
	if err := l.reportedBlock(ctx, Decision{ItemID: id, RunRequest: &run.Request{RunID: "run-w2"}}, obstacleText); err != nil {
		t.Fatalf("repeated worker reportedBlock: %v", err)
	}
	c2, ok := conflictOf(t, f, id)
	if !ok {
		t.Fatal("missing conflict after repeated block")
	}
	if c2.Status != "whale" || c2.WaitingOn != "whale" || c2.Mover != "whale" {
		t.Fatalf("repeated conflict with active whale: got status=%q waiting_on=%q mover=%q, want whale/whale/whale", c2.Status, c2.WaitingOn, c2.Mover)
	}
	if dbWaitingOn := readItemWaiter(t, f, id); dbWaitingOn != "whale" {
		t.Fatalf("items.waiting_on waiter = %q, want %q", dbWaitingOn, "whale")
	}

	dWhale := p.ConflictDecision(itemRow{ItemID: id, State: StateBlocked}, c2)
	if dWhale.Action != ActionHold || dWhale.Reason != ReasonConflictWhale || dWhale.Seat != "whale" {
		t.Fatalf("whale conflict decision = %+v, want hold/%s/whale", dWhale, ReasonConflictWhale)
	}
	if dWhale.Reason == ReasonConflictOwner {
		t.Fatalf("active whale escalation must never land on %s", ReasonConflictOwner)
	}

	// Shipped watch rule drain-conflict-whale wakes operator-session.
	if whaleRule.Delivery.Receiver != "operator-session" {
		t.Fatalf("drain-conflict-whale receiver = %q, want operator-session", whaleRule.Delivery.Receiver)
	}
	notices := evalWhaleConflictNotices(t, l.cfg.Store, whaleRule, l.cfg.Now().Add(time.Second))
	if len(notices) != 1 || notices[0].Bundle.RuleID != "drain-conflict-whale" || notices[0].Bundle.Subject != id {
		t.Fatalf("operator-session notices = %+v, want 1 drain-conflict-whale notice for %s", notices, id)
	}
}

func TestUnifiedEscalationLadderNoWhaleFallthroughAndBoundPromotion(t *testing.T) {
	ctx := context.Background()
	whaleRule := loadShippedWatchRule(t, "drain-conflict-whale")
	const obstacleText = "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: same obstacle\nRESULT: blocked"

	t.Run("absent whale falls through directly to waiting_on=owner", func(t *testing.T) {
		f, l, id := provenanceFixture(t, false, "")
		attachForegroundWatch(t, f, false)
		l.cfg.Policy = &Policy{
			Seats:    map[string]string{"build": "fixture", "design": "designer"},
			Backends: map[string]Backend{"fixture": {Adapter: "fixture"}, "designer": {Adapter: "fixture"}},
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET body_ref = 'docs/design/x.md#a' WHERE item_id = ?`, id); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:  "conflict-prev",
				ItemID:      id,
				RunID:       "run-w1",
				Status:      "closed",
				WaitingOn:   "build",
				AnswerHead:  "abc123",
				DesignRunID: "run-d1",
				Text:        obstacleText,
			}, l.cfg.Now())
		})

		if err := l.reportedBlock(ctx, Decision{ItemID: id, RunRequest: &run.Request{RunID: "run-w2"}}, obstacleText); err != nil {
			t.Fatalf("reportedBlock: %v", err)
		}
		c, ok := conflictOf(t, f, id)
		if !ok {
			t.Fatal("missing conflict")
		}
		if c.Status != "owner" || c.WaitingOn != "owner" || c.Mover != "owner" {
			t.Fatalf("no-whale fallthrough: got status=%q waiting_on=%q mover=%q, want owner/owner/owner", c.Status, c.WaitingOn, c.Mover)
		}
		if dbWaitingOn := readItemWaiter(t, f, id); dbWaitingOn != "owner" {
			t.Fatalf("items.waiting_on waiter = %q, want %q", dbWaitingOn, "owner")
		}
		d := (&planner{}).ConflictDecision(itemRow{ItemID: id, State: StateBlocked}, c)
		if d.Action != ActionHold || d.Reason != ReasonConflictOwner || d.Seat != "owner" {
			t.Fatalf("no-whale decision = %+v, want hold/%s/owner", d, ReasonConflictOwner)
		}
	})

	t.Run("30m zero-progress bound promotes whale to owner", func(t *testing.T) {
		f, l, id := provenanceFixture(t, false, "")
		attachForegroundWatch(t, f, true)
		start := l.cfg.Now().UTC()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET body_ref = 'docs/design/x.md#a' WHERE item_id = ?`, id); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:  "conflict-prev",
				ItemID:      id,
				RunID:       "run-w1",
				Status:      "closed",
				WaitingOn:   "build",
				AnswerHead:  "abc123",
				DesignRunID: "run-d1",
				Text:        obstacleText,
			}, start)
		})

		if notices := evalWhaleConflictNotices(t, l.cfg.Store, whaleRule, start); len(notices) != 0 {
			t.Fatalf("expected 0 whale notices before whale escalation, got %+v", notices)
		}

		if err := l.reportedBlock(ctx, Decision{ItemID: id, RunRequest: &run.Request{RunID: "run-w2"}}, obstacleText); err != nil {
			t.Fatalf("reportedBlock: %v", err)
		}
		afterBlock := l.cfg.Now().UTC().Add(time.Second)
		if notices := evalWhaleConflictNotices(t, l.cfg.Store, whaleRule, afterBlock); len(notices) != 1 {
			t.Fatalf("expected 1 whale notice before bound, got %+v", notices)
		}

		// Before 30m: no promotion.
		promoted, err := escalation.PromoteWhaleBound(ctx, l.cfg.Store, afterBlock.Add(escalation.WhaleEscalationBound-time.Minute), 0)
		if err != nil || len(promoted) != 0 {
			t.Fatalf("before 30m bound: promoted=%v err=%v, want none", promoted, err)
		}

		// At 30m zero-progress bound: drain:whaleBoundPromote promotes whale -> owner.
		promoted, err = escalation.PromoteWhaleBound(ctx, l.cfg.Store, afterBlock.Add(escalation.WhaleEscalationBound), 0)
		if err != nil || len(promoted) != 1 || promoted[0] != id {
			t.Fatalf("at 30m bound: promoted=%v err=%v, want [%s]", promoted, err, id)
		}
		c, ok := conflictOf(t, f, id)
		if !ok {
			t.Fatal("missing conflict after promotion")
		}
		if c.Status != "owner" || c.WaitingOn != "owner" || c.Mover != "owner" {
			t.Fatalf("after 30m promotion: got status=%q waiting_on=%q mover=%q, want owner/owner/owner", c.Status, c.WaitingOn, c.Mover)
		}
		if dbWaitingOn := readItemWaiter(t, f, id); dbWaitingOn != "owner" {
			t.Fatalf("items.waiting_on waiter after promotion = %q, want %q", dbWaitingOn, "owner")
		}
		d := (&planner{}).ConflictDecision(itemRow{ItemID: id, State: StateBlocked}, c)
		if d.Action != ActionHold || d.Reason != ReasonConflictOwner || d.Seat != "owner" {
			t.Fatalf("promoted decision = %+v, want hold/%s/owner", d, ReasonConflictOwner)
		}
		// Whale watch notice clears once status leaves "whale".
		if notices := evalWhaleConflictNotices(t, l.cfg.Store, whaleRule, afterBlock.Add(escalation.WhaleEscalationBound+time.Second)); len(notices) != 0 {
			t.Fatalf("expected whale notice to clear after promotion, got %+v", notices)
		}
	})
}

func TestUnifiedEscalationLadderNarrowOwnerExceptions(t *testing.T) {
	ctx := context.Background()

	t.Run("OBSTACLE access routes directly to owner even with active whale", func(t *testing.T) {
		f, l, id := provenanceFixture(t, false, "")
		attachForegroundWatch(t, f, true)
		if err := l.reportedBlock(ctx, Decision{ItemID: id, RunRequest: &run.Request{RunID: "run-w1"}}, "OBSTACLE: access\nMISSING: registry token\nEVIDENCE: 403\nRESULT: blocked"); err != nil {
			t.Fatalf("reportedBlock(access): %v", err)
		}
		if dbWaitingOn := readItemWaiter(t, f, id); dbWaitingOn != "owner" {
			t.Fatalf("OBSTACLE: access items.waiting_on waiter = %q, want %q", dbWaitingOn, "owner")
		}
		var holds map[string]obstacles.Hold
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			holds, _, err = obstacles.Read(r)
			return err
		})
		h, ok := holds[id]
		if !ok || h.Kind != ObstacleAccess || h.Mover != "owner" || h.ReasonCode() != ReasonObstacleAccess {
			t.Fatalf("OBSTACLE: access hold = %+v (ok=%v), want access/owner/%s", h, ok, ReasonObstacleAccess)
		}
	})

	t.Run("design-published Vantage question routes directly to owner even with active whale", func(t *testing.T) {
		f, l, d, base := designAnswerFixture(t)
		attachForegroundWatch(t, f, true)
		steps := &ownerQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		c := settleDesignReport(t, f, l, d, base, ownerChoiceReport)
		if c.Status != "question" || c.WaitingOn != "owner" || c.QuestionRef == "" {
			t.Fatalf("published Vantage question with active whale: got status=%q waiting_on=%q question_ref=%q, want question/owner/non-empty", c.Status, c.WaitingOn, c.QuestionRef)
		}
		dec := (&planner{}).ConflictDecision(itemRow{ItemID: d.ItemID, State: StateBlocked}, c)
		if dec.Action != ActionHold || dec.Reason != ReasonQuestionOpen || dec.Seat != "owner" {
			t.Fatalf("published Vantage question decision = %+v, want hold/%s/owner", dec, ReasonQuestionOpen)
		}
	})

	t.Run("design-emitted NEXT-ACTOR owner routes directly to owner even with active whale", func(t *testing.T) {
		f, l, id := provenanceFixture(t, false, "")
		attachForegroundWatch(t, f, true)
		d := Decision{
			ItemID:     id,
			RunRequest: &run.Request{RunID: "run-design-1"},
			BlockConflict: &item.Conflict{
				ConflictID: "conflict-" + id,
				ItemID:     id,
				RunID:      "run-w1",
				Text:       "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: needs owner ruling",
				Status:     "raised",
				WaitingOn:  "design",
			},
		}
		if err := l.reportedBlock(ctx, d, "NEXT-ACTOR: owner\nRESULT: blocked"); err != nil {
			t.Fatalf("reportedBlock(NEXT-ACTOR: owner): %v", err)
		}
		c, ok := conflictOf(t, f, id)
		if !ok {
			t.Fatal("missing conflict")
		}
		if c.Status != "owner" || c.WaitingOn != "owner" || c.Mover != "owner" {
			t.Fatalf("NEXT-ACTOR: owner with active whale: got status=%q waiting_on=%q mover=%q, want owner/owner/owner", c.Status, c.WaitingOn, c.Mover)
		}
		dec := (&planner{}).ConflictDecision(itemRow{ItemID: id, State: StateBlocked}, c)
		if dec.Action != ActionHold || dec.Reason != ReasonConflictOwner || dec.Seat != "owner" {
			t.Fatalf("NEXT-ACTOR: owner decision = %+v, want hold/%s/owner", dec, ReasonConflictOwner)
		}
	})
}
