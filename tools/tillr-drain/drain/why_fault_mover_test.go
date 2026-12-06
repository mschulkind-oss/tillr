package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A fault hold names its recorded mover and carries its recorded detail. On 2026-11-18
// `tillr drain why` showed "diagnose the run; tillr drain retry --help" for a gate harness
// error, a frozen definition and a tooling defect alike: a reason with no case of its own in
// whyPresentation fell to that default, although holdrules has its row, and the fault's
// detail, which says what is wrong, was not shown at all.
func TestAFaultHoldShowsItsRecordedMoverAndDetail(t *testing.T) {
	for _, tc := range []struct{ reason, detail string }{
		{StopGateHarnessError, `the gate answered "error": a stale typebox lock in the pi-manage-todo-list fork`},
		{ReasonDefinitionSyncFailed, "briefs/item-a.md:3 item-a: definition-frozen: criterion c1 already carries the state done"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a"}, tc.reason, tc.detail); err != nil {
				t.Fatal(err)
			}
			s := openFixture(t, f.storePath)
			defer s.Close()
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				answer, err := Why(r, Pass{Now: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
				if err != nil {
					return err
				}
				rule := holdrules.For(tc.reason)
				for _, row := range answer.Rows {
					if row.ItemID != "item-a" {
						continue
					}
					// The row's mover is prefixed with its actor ("operator; ").
					if row.Reason != tc.reason || row.Class != rule.Class || row.Where != rule.Where || !strings.HasSuffix(row.Mover, "; "+rule.Mover) {
						t.Errorf("row %q %q/%q/%q, want the recorded rule %+v", row.Reason, row.Class, row.Where, row.Mover, rule)
					}
					if !strings.Contains(row.Why, tc.detail) {
						t.Errorf("why %q does not carry the fault's detail %q", row.Why, tc.detail)
					}
					return nil
				}
				t.Fatal("item-a has no row")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFaultMoverNamesTheActiveFaultSequence(t *testing.T) {
	for _, reason := range []string{ReasonStageFailed, ReasonAdapterRefused, ReasonSettleFailed, ReasonDecisionCollision, ReasonRunProcessesLive, ReasonPreserveFailed} {
		t.Run(reason, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			ctx := context.Background()
			for _, detail := range []string{"superseded evidence", "current evidence"} {
				if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a"}, reason, detail); err != nil {
					t.Fatal(err)
				}
			}
			s := openFixture(t, f.storePath)
			defer s.Close()
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				events, err := r.EventsOfKind(0, itemFaultKind)
				if err != nil {
					return err
				}
				if len(events) != 2 || events[1].Seq <= events[0].Seq {
					t.Fatalf("expected two ordered fault events, got %+v", events)
				}
				want := fmt.Sprintf("tillr drain clear-fault --store '%s' --item 'item-a' --fault %d", f.storePath, events[1].Seq)
				answer, err := Why(r, Pass{StorePath: f.storePath, Now: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
				if err != nil {
					return err
				}
				for _, row := range answer.Rows {
					if row.ItemID == "item-a" {
						if reason == ReasonStageFailed || reason == ReasonSettleFailed {
							rule := holdrules.For(reason)
							if row.Reason != reason || row.Mover != rule.Mover || !strings.Contains(row.Why, "current evidence") {
								t.Fatalf("held row = %+v, want current %s detail and mover %q", row, reason, rule.Mover)
							}
							return nil
						}
						if row.Reason != reason || !strings.HasSuffix(row.Mover, want) || strings.Count(row.Mover, "clear-fault") != 1 || !strings.Contains(row.Why, "current evidence") {
							t.Fatalf("held row = %+v, want current %s detail and mover ending in %q", row, reason, want)
						}
						return nil
					}
				}
				t.Fatal("item-a has no row")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A planner hold whose reason has a holdrules row and no case of its own shows that row,
// not a generic "diagnose the run".
func TestAPlannerHoldWithNoCaseShowsItsHoldRule(t *testing.T) {
	t.Parallel()
	class, where, mover := whyPresentation(Decision{Action: ActionHold, From: "held", Reason: ReasonToolingDefect})
	if rule := holdrules.For(ReasonToolingDefect); class != rule.Class || where != rule.Where || mover != rule.Mover {
		t.Fatalf("tooling-defect shown as %q/%q/%q, want %+v", class, where, mover, rule)
	}
}

func TestRunAwaitsRecoveryMoverNamesLoopAndNextPass(t *testing.T) {
	f, l := passFixture(t, "item-a")
	here, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state, retention_state,run_id,leased_until) VALUES ('lane-1','leased', 'leased','ended-run',NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO drain_sessions(session_id,started_at,refreshed_at,next_pass_at,ended_at) VALUES ('ended-session',1,2,3,4)`); err != nil {
			return err
		}
		d := Decision{
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Action:     ActionDispatch,
			Reason:     ReasonReady,
			Attempt:    1,
			From:       "queued",
			To:         "running",
			RunRequest: &run.Request{ItemID: "item-a", RunID: "ended-run", LaneID: "lane-1"},
		}
		identifyDecision(&d)
		raw, err := json.Marshal(pendingWork{Decision: d, LoopID: "ended-session", Owner: here})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (0,?,'run','ended-run',?)`, dispatchStartedKind, string(raw))
		return err
	})

	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		answer, err := Why(r, Pass{StorePath: f.storePath, Now: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		if len(answer.Rows) != 1 {
			t.Fatalf("rows = %+v, want 1", answer.Rows)
		}
		row := answer.Rows[0]
		if row.Reason != whyRunAwaitsRecovery || row.Class != "waits on work" || row.Where != "lane" {
			t.Fatalf("row = %q %q/%q/%q, want %s waits on work/lane", row.Reason, row.Class, row.Where, row.Mover, whyRunAwaitsRecovery)
		}
		lower := strings.ToLower(row.Mover)
		if !strings.Contains(lower, "the loop") || !strings.Contains(lower, "next pass") {
			t.Fatalf("mover %q must name the loop as actor and say the step runs again on the next pass", row.Mover)
		}
		if !strings.Contains(lower, "nothing is needed from the operator") {
			t.Fatalf("mover %q must state that nothing is needed from the operator", row.Mover)
		}
		if strings.HasPrefix(lower, "drain; reconcile ") || strings.HasPrefix(lower, "reconcile ") || strings.Contains(lower, "operator;") {
			t.Fatalf("mover %q must not address an instruction to the operator", row.Mover)
		}
		if answer.Summary.DrainNext != 1 {
			t.Fatalf("summary = %+v, want DrainNext=1", answer.Summary)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A boundary-scope-escape hold has no loop pass that reads a boundary report, so its
// mover must be the owner with commands that move the item, never "inspect" as drain.
func TestBoundaryScopeEscapeHoldNamesOwnerAndRealCommands(t *testing.T) {
	class, where, mover := whyPresentation(Decision{Action: ActionHold, Reason: ReasonBoundaryScopeEscape, ItemID: "item-x"})
	if class != "needs you" || where != "fence" {
		t.Fatalf("class, where = %q, %q, want needs you, fence", class, where)
	}
	for _, want := range []string{"owner; ", "tillr item apply", "tillr drain retry --item item-x"} {
		if !strings.Contains(mover, want) {
			t.Errorf("mover %q lacks %q", mover, want)
		}
	}
	if strings.Contains(mover, "inspect the boundary report") {
		t.Errorf("mover %q is the prose-only dead end", mover)
	}
}
