package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// retryDesignRun calls the retry face for item-a and runID, and answers the
// authorization or the refusal.
func retryDesignRun(t *testing.T, f refusalLoopFixture, l *Loop, runID string) (Retry, error) {
	t.Helper()
	s, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var retry Retry
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		retry, err = AuthorizeRetry(context.Background(), tx, RetryRequest{
			ItemID: "item-a", RunID: runID, By: "the owner", Why: "the trunk is fixed now",
			At: l.cfg.Now().Add(time.Minute),
		})
		return err
	})
	return retry, err
}

// designRetries answers every drain.retry.design payload, oldest first.
func designRetries(t *testing.T, f refusalLoopFixture) []Retry {
	t.Helper()
	out := []Retry{}
	fixtureRead(t, f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq`, DesignRetryKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var retry Retry
			if err := json.Unmarshal(raw, &retry); err != nil {
				return err
			}
			out = append(out, retry)
		}
		return rows.Err()
	})
	return out
}

// A settled left-undone answer on the latest design run resolves an earlier gate conflict;
// without the recorded answer evidence, retrying that run must leave the design hold intact.
func TestRetryLatestLeftUndoneDesignRunClearsEarlierGateConflict(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  bool
		invalid bool
	}{
		{name: "settled answer clears hold", answer: true},
		{name: "missing answer stays held"},
		{name: "invalid answer stays held", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := designConflictFixture(t)
			at := l.cfg.Now()
			fixtureWrite(t, f, func(tx *store.Tx) error {
				for _, runID := range []string{"run-item-a-a7-n1", "run-item-a-a9"} {
					rec := run.Record{RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
					if err := applyTerminal(tx, rec); err != nil {
						return err
					}
				}
				if err := appendEffect(tx, GateVerdictKind, "run-item-a-a7-n1", map[string]string{"result": "fail"}, at); err != nil {
					return err
				}
				conflicts, err := item.ReadConflicts(tx.Reader())
				if err != nil {
					return err
				}
				c := conflicts["item-a"]
				c.RunID, c.DesignRunID, c.Status, c.WaitingOn = "run-item-a-a7-n1", "", "awaiting", "design"
				if err := item.RecordConflict(tx, c, at); err != nil {
					return err
				}
				entryID := "left-undone-item-a-a7-n1"
				if _, err := tx.Exec(`INSERT INTO request_left_undone (entry_id, item_id, run_id, head_sha, seq, quote, criterion_id, reason, evidence, status, created_at) VALUES (?, 'item-a', 'run-item-a-a7-n1', 'candidate-a7', 1, '', 'c1', ?, 'candidate needs design review', 'pending', ?)`, entryID, item.LeftUndoneReasonTreeDoesNotEstablish, at.Format(time.RFC3339Nano)); err != nil {
					return err
				}
				if tc.answer {
					_, err := item.AnswerLeftUndone(context.Background(), tx, item.LeftUndoneAnswerInput{
						ItemID: "item-a", DesignRunID: "run-item-a-a9",
						Answers: []item.LeftUndoneEntryAnswer{{EntryID: entryID, Status: item.LeftUndoneStatusRejected, Note: "the entry is not accepted"}}, At: at.Add(time.Second),
					})
					return err
				}
				if tc.invalid {
					_, err := tx.Exec(`UPDATE request_left_undone SET status='invalid', design_run_id='run-item-a-a9' WHERE entry_id=?`, entryID)
					return err
				}
				return nil
			})

			if _, err := retryDesignRunAck(t, f, l, "run-item-a-a7-n1", RetryAckGateFailed); err == nil || !strings.Contains(err.Error(), "not item \"item-a\"'s latest finished run") {
				t.Fatalf("retrying the earlier gate-failed build run = %v, want latest-run refusal", err)
			}
			retry, err := retryDesignRun(t, f, l, "run-item-a-a9")
			if err != nil {
				t.Fatalf("retry latest design run: %v", err)
			}
			c, _ := conflictOf(t, f, "item-a")
			if tc.answer {
				if c.Status != "closed" || c.WaitingOn != "worker" {
					t.Fatalf("settled left-undone evidence did not close earlier gate conflict: %+v", c)
				}
				var state string
				fixtureRead(t, f, func(r *store.Reader) error {
					return r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state)
				})
				if state != "ready" && state != "in-queue" {
					t.Fatalf("item did not progress after retry %s: state=%q", retry.RetryID, state)
				}
			} else if c.Status != "awaiting" || c.WaitingOn != "design" {
				t.Fatalf("missing left-undone answer released design hold: %+v", c)
			}
		})
	}
}

// On 2026-11-17 eight items held as conflict-owner, each naming a design run that ended
// without answering, and no command could raise the conflict again: `drain retry` only
// supersedes a run with a new attempt of the same work. Naming the item and the design run
// whose objection the owner holds raises the conflict for one more design run, records who
// asked and why, and writes no retries row a plan would read as a build retry.
func TestARetryNamingTheUnansweredDesignRunRaisesItsConflictOnceMore(t *testing.T) {
	f, l := designConflictFixture(t)
	design := endDesignRun(t, f, l, RefusalNoOp)
	objectToOwner(t, f, l, design)
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "owner" || c.DesignRunID != design {
		t.Fatalf("fixture: the conflict is not with the owner: %+v", c)
	}
	retry, err := retryDesignRun(t, f, l, design)
	if err != nil {
		t.Fatalf("the design retry was refused: %v", err)
	}
	c, _ := conflictOf(t, f, "item-a")
	if retry.ReraisesConflict != c.ConflictID || retry.SupersedesRunID != design || retry.RequestedBy != "the owner" {
		t.Fatalf("the authorization does not name the conflict and design run: %+v", retry)
	}
	if c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" || !strings.Contains(c.Text, "the owner raised the conflict again after design run "+design) || !strings.Contains(c.Text, "the trunk is fixed now") {
		t.Fatalf("the conflict was not raised again naming who and why: %+v", c)
	}
	if got := designRetries(t, f); len(got) != 1 || got[0].SupersedesRunID != design || got[0].Reason != "the trunk is fixed now" {
		t.Fatalf("the re-raise is not recorded as one %s event: %+v", DesignRetryKind, got)
	}
	var rows int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM retries`).Scan(&rows)
	})
	if rows != 0 {
		t.Fatalf("the design retry wrote %d retries row(s); the plan would read them as a build retry", rows)
	}
	if p := decisionFor(t, l, "item-a"); p.decision.Action != ActionDispatch || p.decision.BlockConflict == nil {
		t.Fatalf("the design seat is not dispatched after the re-raise: %+v", p.decision)
	}
	// The conflict is now raised: naming the same run again is refused, and says the loop moves.
	if _, err := retryDesignRun(t, f, l, design); err == nil || !strings.Contains(err.Error(), "No retry command is accepted") || !strings.Contains(err.Error(), "the loop moves") {
		t.Fatalf("a second retry of a raised conflict was not refused naming the loop: %v", err)
	}
}

// A stale build-run refusal must not print an answered design run as a retry command
// unless that exact run can release a tripped circuit breaker.
func TestStaleRunHintDoesNotOfferAnsweredDesignRunWithoutCircuitBreaker(t *testing.T) {
	f, l := designConflictFixture(t)
	design := endDesignRun(t, f, l, "killed")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		cs, err := item.ReadConflicts(tx.Reader())
		if err != nil {
			return err
		}
		c := cs["item-a"]
		c.Status, c.WaitingOn = "answered", "build"
		return item.RecordConflict(tx, c, l.cfg.Now().Add(time.Second))
	})

	_, err := retryDesignRun(t, f, l, "run-item-a-a1")
	if err == nil || !strings.Contains(err.Error(), noRetryCommand("the loop moves, from the answered conflict's state (tillr drain why)")) {
		t.Fatalf("retry of prior run = %v, want no-retry state guidance", err)
	}
	if strings.Contains(err.Error(), retryCommand("item-a", design, "")) {
		t.Fatalf("refusal prints a command it would reject: %v", err)
	}
}

// TILLR-402: once an answered conflict-design run is the latest finished run, the
// ordinary retry must reset the breaker generation instead of re-raising the conflict.
func TestRetryCircuitBreakerAcceptsLatestAnsweredConflictDesignRun(t *testing.T) {
	f, l := designConflictFixture(t)
	design := endDesignRun(t, f, l, "killed")

	// Put enough earlier failures in the same generation to trip the breaker, while
	// keeping the answered design run as the item's latest finished run.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i := 1; i <= runhistory.DefaultCircuitBreakerMaxFailedAttempts; i++ {
			at := l.cfg.Now().Add(time.Duration(i-6) * time.Second)
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,state,exit_code,end_cause,artifact_refs,started_at,finished_at,event_seq)
				 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
				fmt.Sprintf("run-item-a-older-failure-%d", i), "item-a", "lane-1", "fixture", "build", run.StateExited,
				1, run.EndNormalExit, `[]`, at.UnixMilli(), at.Add(time.Second).UnixMilli(), i,
			); err != nil {
				return err
			}
		}
		cs, err := item.ReadConflicts(tx.Reader())
		if err != nil {
			return err
		}
		c := cs["item-a"]
		c.Status, c.WaitingOn = "answered", "build"
		return item.RecordConflict(tx, c, l.cfg.Now().Add(time.Second))
	})

	held := decisionFor(t, l, "item-a").decision
	if held.Action != ActionHold || !strings.HasPrefix(held.Reason, ReasonRetryCircuitBreaker+":") || held.SupersedesRunID != design {
		t.Fatalf("fixture decision = %+v, want retry-circuit-breaker on %q", held, design)
	}

	prior := "run-item-a-a1"
	_, err := retryDesignRun(t, f, l, prior)
	latestHint := retryCommand("item-a", design, "")
	if err == nil || !strings.Contains(err.Error(), "not item \"item-a\"'s latest finished run") || !strings.Contains(err.Error(), latestHint) {
		t.Fatalf("retry of prior run = %v, want refusal naming accepted command %q", err, latestHint)
	}

	retry, err := retryDesignRun(t, f, l, design)
	if err != nil {
		t.Fatalf("retry of latest answered design run was refused: %v", err)
	}
	if retry.SupersedesRunID != design || retry.ReraisesConflict != "" {
		t.Fatalf("breaker retry = %+v, want a build-generation retry of %q", retry, design)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		breakers, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{"item-a"})
		if err != nil {
			return err
		}
		got := breakers["item-a"]
		if got.Tripped || got.Reset.SupersededRunID != design {
			t.Fatalf("persisted breaker = %+v, want a generation reset at run %s", got, design)
		}
		return nil
	})
	if next := decisionFor(t, l, "item-a").decision; next.Action != ActionDispatch {
		t.Fatalf("post-retry decision = %+v, want dispatch after breaker generation reset", next)
	}
}

// A design run of an earlier round is stale: the refusal names the conflict's current
// design run and the exact command that would be accepted.
func TestADesignRetryNamingAStaleDesignRunNamesTheCurrentOne(t *testing.T) {
	f, l := designConflictFixture(t)
	first := endDesignRun(t, f, l, RefusalNoOp)
	objectToOwner(t, f, l, first)
	if _, err := retryDesignRun(t, f, l, first); err != nil {
		t.Fatalf("the first design retry was refused: %v", err)
	}
	second := endDesignRun(t, f, l, RefusalNoOp)
	objectToOwner(t, f, l, second)
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "owner" || c.DesignRunID != second {
		t.Fatalf("fixture: the second design run did not reach the owner: %+v", c)
	}
	_, err := retryDesignRun(t, f, l, first)
	want := "tillr drain retry --item item-a --run " + second + " --by <who> --why <reason>"
	if err == nil || !strings.Contains(err.Error(), second) || !strings.Contains(err.Error(), want) {
		t.Fatalf("the stale design run was not refused naming %q: %v", want, err)
	}
	if got := designRetries(t, f); len(got) != 1 {
		t.Fatalf("a refused retry recorded an event: %+v", got)
	}
}

// A design run whose end the loop has not yet settled is the loop's to move: the face
// refuses it and says so, rather than racing the settlement.
func TestADesignRetryOfAnUnsettledDesignRunIsTheLoops(t *testing.T) {
	f, l := designConflictFixture(t)
	design := endDesignRun(t, f, l, RefusalGate)
	_, err := retryDesignRun(t, f, l, design)
	if err == nil || !strings.Contains(err.Error(), "No retry command is accepted") || !strings.Contains(err.Error(), "the loop moves") {
		t.Fatalf("an unsettled design run was not refused naming the loop: %v", err)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "awaiting" {
		t.Fatalf("the refused retry moved the conflict: %+v", c)
	}
}

// An exited design run whose settlement already failed (a settle-failed fault names it)
// is not the loop's to move: waiting on the settlement is a catch-22, so a retry raises the
// conflict again for a fresh design run.
func TestADesignRetryOfASettleFailedDesignRunRaisesTheConflict(t *testing.T) {
	f, l := designConflictFixture(t)
	design := endDesignRun(t, f, l, RefusalGate)
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a", RunID: design}, ReasonSettleFailed, "landed conflict answer does not declare item"); err != nil {
		t.Fatal(err)
	}
	retry, err := retryDesignRun(t, f, l, design)
	if err != nil {
		t.Fatalf("a settle-failed design run was refused: %v", err)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "raised" || retry.SupersedesRunID != design {
		t.Fatalf("the conflict was not raised again: %+v / %+v", c, retry)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, ok := faults["item-a"]; ok {
			t.Fatalf("settle-failed fault was not cleared: %+v", faults["item-a"])
		}
		var cleared int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ? AND json_extract(payload, '$.reason') = ?`, itemFaultClearedKind, "item-a", ReasonSettleFailed).Scan(&cleared); err != nil {
			return err
		}
		if cleared != 1 {
			t.Fatalf("drain.item-fault-cleared count = %d, want 1", cleared)
		}
		return nil
	})
	if p := decisionFor(t, l, "item-a"); p.decision.Action != ActionDispatch || p.decision.BlockConflict == nil {
		t.Fatalf("the design seat is not dispatched after clearing settle-failed: %+v", p.decision)
	}
}

func TestADesignRetryOfARaisedOrAwaitingConflictWithTransientFaultClearsItAndDispatches(t *testing.T) {
	for _, tc := range []struct {
		name   string
		raised bool
		reason string
		detail string
	}{
		{name: "raised/resume-failed", raised: true, reason: ReasonResumeFailed, detail: "designer session lost"},
		{name: "raised/settle-failed", raised: true, reason: ReasonSettleFailed, detail: "clean up: settlement failed"},
		{name: "awaiting/resume-failed", raised: false, reason: ReasonResumeFailed, detail: "designer session lost"},
		{name: "raised/judge-unreadable", raised: true, reason: ReasonJudgeUnreadable, detail: "judge output unreadable against verdict schema"},
		{name: "awaiting/judge-unreadable", raised: false, reason: ReasonJudgeUnreadable, detail: "judge output unreadable against verdict schema"},
		{name: "raised/node-answer-unread", raised: true, reason: ReasonNodeAnswerUnread, detail: "scout2"},
		{name: "awaiting/node-answer-unread", raised: false, reason: ReasonNodeAnswerUnread, detail: "scout2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := designConflictFixture(t)
			var design string
			if tc.raised {
				design = endDesignRun(t, f, l, RefusalNoOp)
				objectToOwner(t, f, l, design)
				if _, err := retryDesignRun(t, f, l, design); err != nil {
					t.Fatalf("fixture: raising conflict failed: %v", err)
				}
				if c, _ := conflictOf(t, f, "item-a"); c.Status != "raised" {
					t.Fatalf("fixture: conflict status = %q, want raised", c.Status)
				}
			} else {
				design = endDesignRun(t, f, l, RefusalGate)
				if c, _ := conflictOf(t, f, "item-a"); c.Status != "awaiting" {
					t.Fatalf("fixture: conflict status = %q, want awaiting", c.Status)
				}
			}
			if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a", RunID: design}, tc.reason, tc.detail); err != nil {
				t.Fatal(err)
			}
			if held := decisionFor(t, l, "item-a"); held.decision.Action != ActionHold || held.decision.Reason != tc.reason {
				t.Fatalf("pre-retry decision = %+v, want ActionHold/%s", held.decision, tc.reason)
			}

			retry, err := retryDesignRun(t, f, l, design)
			if err != nil {
				t.Fatalf("design retry with active %s fault was refused: %v", tc.reason, err)
			}
			if retry.SupersedesRunID != design {
				t.Fatalf("retry.SupersedesRunID = %q, want %q", retry.SupersedesRunID, design)
			}
			if c, _ := conflictOf(t, f, "item-a"); c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" {
				t.Fatalf("conflict after retry = %+v, want raised/design", c)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				if _, ok := faults["item-a"]; ok {
					t.Fatalf("%s fault was not cleared: %+v", tc.reason, faults["item-a"])
				}
				var cleared int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ? AND json_extract(payload, '$.reason') = ?`, itemFaultClearedKind, "item-a", tc.reason).Scan(&cleared); err != nil {
					return err
				}
				if cleared != 1 {
					t.Fatalf("drain.item-fault-cleared count = %d, want 1", cleared)
				}
				return nil
			})
			if p := decisionFor(t, l, "item-a"); p.decision.Action != ActionDispatch || p.decision.BlockConflict == nil {
				t.Fatalf("the design seat is not dispatched after clearing %s: %+v", tc.reason, p.decision)
			}
			// Now that the fault is cleared and the conflict is raised, another retry is refused.
			if _, err := retryDesignRun(t, f, l, design); err == nil || !strings.Contains(err.Error(), "No retry command is accepted: the loop moves.") {
				t.Fatalf("unheld raised conflict retry was not refused with expected message: %v", err)
			}
		})
	}
}

func retryDesignRunAck(t *testing.T, f refusalLoopFixture, l *Loop, runID, ack string) (Retry, error) {
	t.Helper()
	s, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var retry Retry
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		retry, err = AuthorizeRetry(context.Background(), tx, RetryRequest{
			ItemID: "item-a", RunID: runID, By: "the owner", Why: "the stream stalled", Acknowledge: ack,
			At: l.cfg.Now().Add(time.Minute),
		})
		return err
	})
	return retry, err
}

// A design run a stream-silence stall timed out is left unjudged: the node it ran records
// `unjudged`, and the item holds as run-unjudged over a raised conflict. The why face says
// to retry it with `--acknowledge unjudged`, so that retry clears the hold and raises the
// conflict again; without the acknowledgment the retry is refused as before.
func TestADesignRetryAcknowledgedUnjudgedClearsARunUnjudgedHoldOnARaisedConflict(t *testing.T) {
	f, l := designConflictFixture(t)
	design := endDesignRun(t, f, l, "stream-silence")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'design',?,'unjudged')`, design)
		return err
	})
	settleDesign(t, l)
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "raised" || c.WaitingOn != "design" {
		t.Fatalf("fixture: conflict = %+v, want raised/design", c)
	}
	if held := decisionFor(t, l, "item-a"); held.decision.Action != ActionHold || held.decision.Reason != ReasonRunUnjudged {
		t.Fatalf("pre-retry decision = %+v, want ActionHold/%s", held.decision, ReasonRunUnjudged)
	}
	if _, err := retryDesignRun(t, f, l, design); err == nil || !strings.Contains(err.Error(), "the loop moves") {
		t.Fatalf("a retry without the unjudged acknowledgment was not refused: %v", err)
	}
	retry, err := retryDesignRunAck(t, f, l, design, RetryAckUnjudged)
	if err != nil {
		t.Fatalf("design retry acknowledging unjudged was refused: %v", err)
	}
	if retry.SupersedesRunID != design {
		t.Fatalf("retry.SupersedesRunID = %q, want %q", retry.SupersedesRunID, design)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" {
		t.Fatalf("conflict after retry = %+v, want raised/design", c)
	}
	if p := decisionFor(t, l, "item-a"); p.decision.Action != ActionDispatch || p.decision.BlockConflict == nil {
		t.Fatalf("the design seat is not dispatched after the unjudged retry: %+v", p.decision)
	}
}

// A conflict held for the whale names its design run, and a later check node run of the same
// conflict-answer attempt is the item's latest run. The refusal `tillr item state` prints
// must name that design run, and the command it prints must succeed against this retry face.
func TestAWhaleHeldDesignRunIsTheRetryTheStateRefusalPrints(t *testing.T) {
	f, l := designConflictFixture(t)
	design := endDesignRun(t, f, l, RefusalNoOp)
	objectToOwner(t, f, l, design)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		cs, err := item.ReadConflicts(tx.Reader())
		if err != nil {
			return err
		}
		c := cs["item-a"]
		c.Status, c.WaitingOn = "whale", "whale"
		return item.RecordConflict(tx, c, l.cfg.Now())
	})
	check := run.Record{RunID: "run-item-a-check", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Add(time.Minute).Format(time.RFC3339), FinishedAt: l.cfg.Now().Add(time.Minute).Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, check) })

	// The refusal `tillr item state --state in-queue` prints for the held item.
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var refusal error
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, refusal = item.SetState(context.Background(), tx, "item-a", "in-queue", l.cfg.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rej, ok := item.RejectionOf(refusal)
	if !ok || rej.Rule != "blocked-use-retry" {
		t.Fatalf("state move was not refused under blocked-use-retry: %v", refusal)
	}
	m := regexp.MustCompile(`--run (\S+) --by`).FindStringSubmatch(rej.Msg)
	if m == nil {
		t.Fatalf("refusal names no --run: %s", rej.Msg)
	}
	if m[1] == check.RunID || m[1] != design {
		t.Fatalf("refusal names --run %q, want the design run %q (not the check node %q): %s", m[1], design, check.RunID, rej.Msg)
	}
	// The suggested run is the one the retry face accepts.
	retry, err := retryDesignRun(t, f, l, m[1])
	if err != nil {
		t.Fatalf("the --run the state refusal prints was refused by tillr-drain retry: %v", err)
	}
	if retry.SupersedesRunID != design {
		t.Fatalf("retry.SupersedesRunID = %q, want %q", retry.SupersedesRunID, design)
	}
}

// A raised conflict held by the retry circuit breaker (design/review ping-pong) is the
// catch-22 an explicit retry must clear: the planner holds it for the operator, and the
// design retry answers the authorization, so the next pass dispatches the design seat.
// Without a tripped breaker, the same raised conflict still refuses a retry.
func TestDesignRetryClearsRetryCircuitBreakerOnRaisedConflict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pingPong bool
	}{
		{name: "breaker-held", pingPong: true},
		{name: "no-breaker", pingPong: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := designConflictFixture(t)
			design := endDesignRun(t, f, l, RefusalNoOp)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				cs, err := item.ReadConflicts(tx.Reader())
				if err != nil {
					return err
				}
				c := cs["item-a"]
				c.Status, c.WaitingOn, c.DesignRunID = "raised", "design", ""
				return item.RecordConflict(tx, c, l.cfg.Now())
			})
			if tc.pingPong {
				// Two design/review cycles after the design run, all without progress.
				fixtureWrite(t, f, func(tx *store.Tx) error {
					for i, seat := range []string{"review", "design", "review"} {
						rid := "run-item-a-pp" + string(rune('1'+i)) + "-" + seat
						ts := l.cfg.Now().Add(time.Duration(i+1) * time.Second).UnixMilli()
						if _, err := tx.Exec(
							`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
							 VALUES (?, 'item-a', 'lane-1', 'fixture', ?, 0, ?, ?, '[]', ?, 100)`,
							rid, run.StateExited, ts, ts+1000, 100+i,
						); err != nil {
							return err
						}
						if _, err := tx.Exec(`INSERT INTO seat_dispatches (run_id, seat, backend) VALUES (?, ?, 'fixture')`, rid, seat); err != nil {
							return err
						}
					}
					return nil
				})
				if held := decisionFor(t, l, "item-a"); held.decision.Action != ActionHold || !strings.HasPrefix(held.decision.Reason, "retry-circuit-breaker:") || !strings.Contains(held.decision.Reason, "ping-pong") {
					t.Fatalf("fixture: pre-retry decision = %+v, want hold with retry-circuit-breaker ping-pong reason", held.decision)
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					return appendEffectOn(tx, itemFaultKind, "item", "item-a", ItemFault{ItemID: "item-a", RunID: "run-item-a-pp3-review", Reason: ReasonRetryCircuitBreaker}, l.cfg.Now())
				})
			}

			_, err := retryDesignRun(t, f, l, design)
			if !tc.pingPong {
				if err == nil || !strings.Contains(err.Error(), "No retry command is accepted: the loop moves.") {
					t.Fatalf("raised conflict without a breaker: retry was not refused with expected message: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("explicit retry of a breaker-held raised conflict was refused: %v", err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err == nil && faults["item-a"].Reason != "" {
					t.Fatalf("design retry left the breaker fault active: %+v", faults["item-a"])
				}
				return err
			})
			if c, _ := conflictOf(t, f, "item-a"); c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" {
				t.Fatalf("conflict after retry = %+v, want raised/design", c)
			}
			if p := decisionFor(t, l, "item-a"); p.decision.Action != ActionDispatch || p.decision.BlockConflict == nil {
				t.Fatalf("the design seat is not dispatched after the retry cleared the breaker: %+v", p.decision)
			}
		})
	}
}

// An answered conflict held by the retry circuit breaker is the same catch-22 once the
// answer stands: the retry authorizes the item again and keeps the answer, so the build
// dispatches from it. Without a tripped breaker the answered conflict still refuses.
func TestDesignRetryClearsRetryCircuitBreakerOnAnsweredConflict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pingPong bool
	}{
		{name: "breaker-held", pingPong: true},
		{name: "no-breaker", pingPong: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := designConflictFixture(t)
			design := endDesignRun(t, f, l, RefusalNoOp)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				cs, err := item.ReadConflicts(tx.Reader())
				if err != nil {
					return err
				}
				c := cs["item-a"]
				c.Status, c.WaitingOn, c.DesignRunID = "answered", "build", design
				return item.RecordConflict(tx, c, l.cfg.Now())
			})
			if tc.pingPong {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					for i, seat := range []string{"review", "design", "review"} {
						rid := "run-item-a-pp" + string(rune('1'+i)) + "-" + seat
						ts := l.cfg.Now().Add(time.Duration(i+1) * time.Second).UnixMilli()
						if _, err := tx.Exec(
							`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
							 VALUES (?, 'item-a', 'lane-1', 'fixture', ?, 0, ?, ?, '[]', ?, 100)`,
							rid, run.StateExited, ts, ts+1000, 100+i,
						); err != nil {
							return err
						}
						if _, err := tx.Exec(`INSERT INTO seat_dispatches (run_id, seat, backend) VALUES (?, ?, 'fixture')`, rid, seat); err != nil {
							return err
						}
					}
					return nil
				})
				if held := decisionFor(t, l, "item-a"); held.decision.Action != ActionHold || !strings.HasPrefix(held.decision.Reason, "retry-circuit-breaker:") {
					t.Fatalf("fixture: pre-retry decision = %+v, want hold with retry-circuit-breaker reason", held.decision)
				}
			}

			_, err := retryDesignRun(t, f, l, design)
			if !tc.pingPong {
				if err == nil || !strings.Contains(err.Error(), "No retry command is accepted: the loop moves") {
					t.Fatalf("answered conflict without a breaker: retry was not refused with expected message: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("explicit retry of a breaker-held answered conflict was refused: %v", err)
			}
			if c, _ := conflictOf(t, f, "item-a"); c.Status != "answered" || c.DesignRunID != design {
				t.Fatalf("conflict after retry = %+v, want the answer kept", c)
			}
			if p := decisionFor(t, l, "item-a"); p.decision.Action == ActionHold && strings.HasPrefix(p.decision.Reason, "retry-circuit-breaker:") {
				t.Fatalf("the breaker still holds the item after the retry: %+v", p.decision)
			}
		})
	}
}

// TILLR-497: the token ceiling (OQ-QB5) holds a raised conflict for the whale even when no
// attempt failed. The hold says the token ceiling is what tripped, and one explicit retry
// dispatches the design seat without raising that ceiling.
func TestTokenBreakerOnRaisedConflictNamesTokenCeilingAndRetryDispatchesDesign(t *testing.T) {
	f, l := designConflictFixture(t)
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "raised" || c.WaitingOn != "design" {
		t.Fatalf("fixture: conflict = %+v, want raised/design", c)
	}
	const runID = "run-item-a-a8-n1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		c.RunID = runID
		if err := item.RecordConflict(tx, c, l.cfg.Now()); err != nil {
			return err
		}
		ts := l.cfg.Now().Add(time.Second).UnixMilli()
		_, err := tx.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
			 VALUES (?, 'item-a', 'lane-1', 'fixture', ?, 0, ?, ?, '[]', 100, 18402627)`,
			runID, run.StateExited, ts, ts+1000)
		return err
	})

	held := decisionFor(t, l, "item-a").decision
	want := "retry-circuit-breaker: token ceiling reached; 0 failed attempts, 18402627 tokens in generation (ceiling: 4 attempts / 15000000 tokens)"
	if held.Action != ActionHold || held.Reason != want {
		t.Fatalf("decision = %s %q, want hold %q", held.Action, held.Reason, want)
	}
	if rule := holdrules.For(held.Reason); rule.HandlerKind != holdrules.HandlerWhale {
		t.Fatalf("handler = %+v, want the whale", rule)
	}

	if _, err := retryDesignRun(t, f, l, runID); err != nil {
		t.Fatalf("retry of the token-held run was refused: %v", err)
	}
	if d := decisionFor(t, l, "item-a").decision; d.Action != ActionDispatch || d.BlockConflict == nil {
		t.Fatalf("decision after retry = %+v, want the conflict's design dispatch", d)
	}
}

func TestAuthorizeRetryRequiresCurrentRunForDesignCircuitBreaker(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	design := endDesignRun(t, f, l, RefusalNoOp)
	const mechanic = "run-item-a-a5"
	at := l.cfg.Now().Add(time.Minute)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE runs SET usage_tokens=? WHERE run_id=?`, runhistory.DefaultCircuitBreakerMaxTokens+1, design); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,node,state,exit_code,started_at,finished_at) VALUES(?,'item-a','lane-1','fixture','mechanic','breaker-triage',?,1,?,?)`, mechanic, run.StateExited, at.UnixMilli(), at.UnixMilli()); err != nil {
			return err
		}
		return appendEffectOn(tx, itemFaultKind, "item", "item-a", ItemFault{ItemID: "item-a", RunID: design, LaneID: "lane-1", Reason: ReasonRetryCircuitBreaker}, at)
	})
	if d := decisionFor(t, l, "item-a").decision; d.Action != ActionHold || !strings.HasPrefix(d.Reason, ReasonRetryCircuitBreaker) || d.SupersedesRunID != design {
		t.Fatalf("expected breaker hold on design run before retry, got %+v", d)
	}
	if err := l.reconcileRecoveryEpisodes(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		req := RetryRequest{ItemID: "item-a", RunID: mechanic, By: "whale", Why: "start a fresh attempt", At: at.Add(time.Second), ResetAttempts: true}
		if _, err := AuthorizeRetry(t.Context(), tx, req); err == nil || !strings.Contains(err.Error(), "does not match the current breaker fault") {
			t.Fatalf("retry on mechanic instead of refused run: %v", err)
		}
		req.RunID = design
		if _, err := tx.Exec(`UPDATE recovery_episodes SET refused_run_id=? WHERE item_id=?`, mechanic, req.ItemID); err != nil {
			return err
		}
		if _, err := AuthorizeRetry(t.Context(), tx, req); err == nil || !strings.Contains(err.Error(), "does not match the current breaker episode") {
			t.Fatalf("retry with stale episode evidence: %v", err)
		}
		if _, err := tx.Exec(`UPDATE recovery_episodes SET refused_run_id=? WHERE item_id=?`, design, req.ItemID); err != nil {
			return err
		}
		_, err := AuthorizeRetry(t.Context(), tx, req)
		return err
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err == nil && faults["item-a"].Reason != "" {
			t.Fatalf("retry left the breaker fault active: %+v", faults["item-a"])
		}
		return err
	})
	if d := decisionFor(t, l, "item-a").decision; d.Action != ActionDispatch || d.BlockConflict == nil || d.WorkflowRef() != "conflict-answer@v1" || d.BreakerTriage {
		t.Fatalf("expected the next conflict design attempt, got %+v", d)
	}
}
