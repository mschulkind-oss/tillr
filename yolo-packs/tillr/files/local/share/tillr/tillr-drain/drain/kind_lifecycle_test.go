package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func twoKindCharterDefinition() definition.Definition {
	return definition.Definition{
		Name:        "two-kind",
		Version:     1,
		Completes:   "landing",
		Retention:   "keep",
		DefaultKind: "bug",
		Kinds: map[string]definition.Lifecycle{
			"finding": {
				States:   []string{"triage", "waiting", "confirmed", "closed"},
				Ready:    "triage",
				Blocked:  "waiting",
				Closed:   "closed",
				Finished: []string{"confirmed", "closed"},
				Transitions: []definition.Transition{
					{From: "triage", To: "waiting"},
					{From: "waiting", To: "triage"},
					{From: "triage", To: "confirmed"},
					{From: "triage", To: "closed"},
					{From: "waiting", To: "closed"},
				},
			},
			"bug": {
				States:   []string{"in-queue", "blocked", "awaiting-owner", "reported", "closed"},
				Ready:    "in-queue",
				Blocked:  "blocked",
				Closed:   "closed",
				Finished: []string{"awaiting-owner", "reported", "closed"},
				Transitions: []definition.Transition{
					{From: "in-queue", To: "blocked"},
					{From: "blocked", To: "in-queue"},
					{From: "in-queue", To: "awaiting-owner"},
					{From: "in-queue", To: "reported"},
					{From: "in-queue", To: "closed"},
					{From: "blocked", To: "closed"},
				},
			},
		},
	}
}

func TestTwoKindPlanAndCrossKindBlockedBy(t *testing.T) {
	f, l := passFixture(t, "finding-ready", "finding-confirmed", "finding-closed", "bug-ready", "bug-unblocked", "bug-held-closed")
	d := twoKindCharterDefinition()
	if err := d.Validate(); err != nil {
		t.Fatalf("twoKindCharterDefinition.Validate: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			DROP TRIGGER IF EXISTS items_sm_update;
			UPDATE items SET kind='finding', state='triage' WHERE item_id='finding-ready';
			UPDATE items SET kind='finding', state='confirmed' WHERE item_id='finding-confirmed';
			UPDATE items SET kind='finding', state='closed' WHERE item_id='finding-closed';
			UPDATE items SET kind='bug', state='in-queue' WHERE item_id IN ('bug-ready', 'bug-unblocked', 'bug-held-closed');
			INSERT INTO item_edges(item_id, blocked_by, kind) VALUES
				('bug-unblocked', 'finding-confirmed', 'blocked_by'),
				('bug-held-closed', 'finding-closed', 'blocked_by');
			INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle'), ('lane-2', 'idle');
		`)
		return err
	})
	rawDef, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), ws, rawDef); err != nil {
		ws.Close()
		t.Fatal(err)
	}
	ws.Close()

	s := openFixture(t, f.storePath)
	defer s.Close()

	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		open, err := readOpenItems(r, d)
		if err != nil {
			return err
		}
		openByID := map[string]itemRow{}
		for _, row := range open {
			openByID[row.ItemID] = row
		}
		if _, ok := openByID["finding-confirmed"]; ok {
			t.Fatal("readOpenItems included finished finding-confirmed")
		}
		if _, ok := openByID["finding-closed"]; ok {
			t.Fatal("readOpenItems included finished finding-closed")
		}
		for _, id := range []string{"finding-ready", "bug-ready", "bug-unblocked", "bug-held-closed"} {
			if _, ok := openByID[id]; !ok {
				t.Fatalf("readOpenItems missing open item %s", id)
			}
		}

		envs, err := Plan(r, Pass{}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		decisions := map[string]Decision{}
		for _, env := range envs {
			var dec Decision
			if err := json.Unmarshal(env.Payload, &dec); err != nil {
				return err
			}
			decisions[dec.ItemID] = dec
		}
		for _, readyID := range []string{"finding-ready", "bug-ready", "bug-unblocked"} {
			dec, ok := decisions[readyID]
			if !ok {
				t.Fatalf("missing decision for %s", readyID)
			}
			if dec.Reason == ReasonBlocked || dec.Reason == ReasonNotReady {
				t.Fatalf("%s planned with %q, want ready/dispatchable: %+v", readyID, dec.Reason, dec)
			}
		}
		if dec := decisions["bug-held-closed"]; dec.Action != ActionHold || dec.Reason != ReasonBlocked {
			t.Fatalf("bug-held-closed = %+v, want hold/blocked when finding is closed without finding", dec)
		}

		answer, err := Why(r, Pass{}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		whyByID := map[string]WhyRow{}
		for _, row := range answer.Rows {
			whyByID[row.ItemID] = row
		}
		if whyByID["finding-ready"].Kind != "finding" {
			t.Fatalf("WhyRow[finding-ready].Kind = %q, want finding", whyByID["finding-ready"].Kind)
		}
		if whyByID["bug-ready"].Kind != "bug" {
			t.Fatalf("WhyRow[bug-ready].Kind = %q, want bug", whyByID["bug-ready"].Kind)
		}
		if _, ok := whyByID["finding-confirmed"]; ok {
			t.Fatal("Why included finished finding-confirmed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if !pendingWorkStateEligible(d, &pendingWork{}, "triage", "finding") {
		t.Fatal("pendingWorkStateEligible(finding, triage) = false, want true")
	}
	if pendingWorkStateEligible(d, &pendingWork{}, "confirmed", "finding") {
		t.Fatal("pendingWorkStateEligible(finding, confirmed) = true, want false")
	}
	if !pendingWorkStateEligible(d, &pendingWork{}, "in-queue", "bug") {
		t.Fatal("pendingWorkStateEligible(bug, in-queue) = false, want true")
	}
	if pendingWorkStateEligible(d, &pendingWork{}, "reported", "bug") {
		t.Fatal("pendingWorkStateEligible(bug, reported) = true, want false")
	}
}
