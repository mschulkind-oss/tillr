package drain

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func designInterrupted(w *pendingWork, class AttemptClass, endCause string) bool {
	return w.Orphaned || class == AttemptInterrupted || endCause == run.EndSignal || endCause == run.EndLeaseReclaimed || endCause == run.EndRestart
}

// settleUnansweredDesignRuns applies the rule above to every active item whose conflict
// is awaiting an ended design run, or is with the owner by the removed count. An operator
// may release an item from blocked to in-queue while the settlement is still pending.
func (l *Loop) settleUnansweredDesignRuns(ctx context.Context) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	found := []designFinding{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		conflicts, err := readConflictsCached(r)
		if err != nil {
			return err
		}
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		// Only conflicts can produce findings below. Read their item states with a
		// narrow projection instead of decoding every item's allowed-path fence.
		items := make(map[string]itemRow, len(conflicts))
		for id := range conflicts {
			var state string
			err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state)
			if err == nil {
				items[id] = itemRow{ItemID: id, State: state}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		marks, err := readDesignUnanswered(r)
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(conflicts))
		for id := range conflicts {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			c := conflicts[id]
			row, ok := items[id]
			if _, faulted := faults[id]; !ok || faulted || (row.State != StateBlocked && row.State != StateInQueue) || IsTrunkFixer(id) || c.DesignRunID == "" {
				continue
			}
			switch {
			case c.Status == "awaiting":
				w := byRun[c.DesignRunID]
				if w == nil || !w.Done {
					// A workflow node can advance the current per-item pending-work row,
					// while byRun retains the earlier node that the conflict named. Once
					// the current work is done, that completed node is safe to settle too.
					current := works[id]
					if w == nil || current == nil || !current.Done {
						continue
					}
					w = current
				}
				if w.Decision.BlockConflict == nil || w.Decision.BlockConflict.ConflictID != c.ConflictID {
					continue
				}
				rec, err := terminalRecord(r, c.DesignRunID)
				if err != nil {
					return err
				}
				if rec == nil {
					// Claimed but never started: releaseUnlaunchedClaims' record.
					continue
				}
				f := designFinding{Conflict: c, RunID: c.DesignRunID, Base: w.BaseSHA}
				log := logTail(rec.ArtifactRefs)
				if c.DesignBranchHeadSHA != "" {
					// A pinned design head is kept for the early cut, unless the run's own
					// terminal outcome is a pre-gate rebase conflict that returned the item.
					if outcome, _, err := designOutcome(r, c.DesignRunID, rec.State, rec.EndCause); err != nil {
						return err
					} else if outcome != "refused at "+RefusalConflict {
						continue
					}
				}
				if designInterrupted(w, ClassifyAttempt(*rec, log), rec.EndCause) {
					f.Interrupted = true
					found = append(found, f)
					continue
				}
				if hasPiTransportError(*rec) {
					// A design run that ended on a model or transport error after pi's
					// retries failed is recorded as a backend failure, not an
					// unanswered-design refusal, and raises no item.conflict;
					// conflictDecision dispatches the design seat again directly.
					continue
				}
				if isBackendFailure(*rec, log) {
					f.Infrastructure = true
					f.Outcome = "infrastructure failure"
					found = append(found, f)
					continue
				}
				if c.TriageVersion != "" {
					continue
				}
				var refusal designRefusal
				if f.Outcome, refusal, err = designOutcome(r, c.DesignRunID, rec.State, rec.EndCause); err != nil {
					return err
				}
				f.Checks = l.designFailingChecks(c.DesignRunID, f.Outcome)
				facts := designEndingFacts{Step: refusal.Step, Evidence: refusal.Evidence, ConflictID: c.ConflictID, RunID: c.DesignRunID}
				if refusal.Step == RefusalGate && refusal.Evidence == "" {
					facts.Checks = gateFailingChecks(RunDir(l.cfg.Root, c.DesignRunID), c.DesignRunID)
				}
				if refusal.Step == RefusalNoOp {
					facts.Block = l.designBlockRevision(ctx, c)
				}
				f.Cause, f.Key = designEndingKey(facts)
				digest, derr := conflictAnswerDigestOf(r, c, l.designBlockRevision(ctx, c), f.Base, f.Key)
				if derr != nil {
					return derr
				}
				f.InputDigest = digest
				if refusal.Step == RefusalGate {
					f.Feedback = designGateFeedback(RunDir(l.cfg.Root, f.RunID), f.RunID, refusal)
				} else {
					if refusal.Detail != "" {
						f.Feedback = "\n\n" + refusal.Detail
					}
				}
				f.RepeatOf, _ = designRepeatOf(itemDesignMarks(marks, id), designUnanswered{RunID: f.RunID, Cause: f.Cause, Key: f.Key})
				if f.RepeatOf == "" {
					// The same inputs as an earlier unanswered run of this conflict: park once on the whale.
					candidate := designUnanswered{ConflictID: c.ConflictID, ItemID: c.ItemID, RunID: f.RunID, Cause: f.Cause, Key: f.Key, InputDigest: digest}
					f.RepeatOf, _ = designDigestRepeatOf(append(conflictDesignMarks(marks[c.ConflictID], c.ConflictID), candidate), c.ItemID)
				}
				if f.RepeatOf == "" {
					// Every design launch of this conflict spends the allowance, whatever the
					// ending: once it is spent, the loop holds on the whale instead of launching.
					spending := designUnanswered{ConflictID: c.ConflictID, ItemID: c.ItemID, RunID: f.RunID, Reraised: true, Cause: f.Cause, Key: f.Key, InputDigest: digest}
					if spent := reraiseAllowanceSpent(conflictDesignMarks(marks[c.ConflictID], c.ConflictID), spending); spent >= contradictionCycleCeiling {
						f.CycleSpent = spent
						f.CycleSpend = itemSpendTextOf(r, c.ItemID)
					}
				}
				if pin, err := l.git(ctx, l.cfg.Root, "rev-parse", "--verify", "--quiet", "refs/tillr/runs/"+c.DesignRunID+"^{commit}"); err == nil {
					if pin = strings.TrimSpace(pin); pin != "" && pin != f.Base {
						f.Head = pin
					}
				}
				found = append(found, f)
			case c.Status == "owner" && c.TriageVersion == "":
				m := marks[c.ConflictID]
				if len(m) == 0 {
					continue
				}
				last := m[len(m)-1]
				if last.RunID != c.DesignRunID || last.Misread || last.Uncounted || last.Repeat || last.CycleCeiling {
					continue
				}
				found = append(found, designFinding{Conflict: c, RunID: c.DesignRunID, Uncounted: true, Outcome: last.Outcome})
			}
		}
		return nil
	})
	if err != nil || len(found) == 0 {
		return err
	}
	at := l.cfg.Now().UTC()
	var reports reportBuffer
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		current, err := item.ReadConflicts(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range found {
			// A newer disposition, by the owner or by the loop, wins over this read.
			c := current[f.Conflict.ItemID]
			if c.ConflictID != f.Conflict.ConflictID || c.Status != f.Conflict.Status || c.DesignRunID != f.RunID {
				continue
			}
			if err := refuseTerminalItem(tx.Reader(), c.ItemID, "design-unanswered"); err != nil {
				continue
			}
			mark := designUnanswered{ConflictID: c.ConflictID, ItemID: c.ItemID, RunID: f.RunID, Outcome: f.Outcome, Changes: []string{}, Reraised: true, BaseSHA: f.Base, FailingChecks: f.Checks, Uncounted: f.Uncounted, Cause: f.Cause, Key: f.Key, InputDigest: f.InputDigest}
			if f.RepeatOf != "" {
				if f.Head != "" {
					c.Text += "\n\nDesign run " + f.RunID + "'s commit " + shortSHA(f.Head) + " is pinned at refs/tillr/runs/" + f.RunID + "."
				}
				l.routeDesignRepeatTo(ctx, &c, &mark, f.RepeatOf, &reports)
			} else if f.CycleSpent > 0 {
				l.routeDesignCycleCeilingTo(ctx, &c, &mark, f.CycleSpent, f.CycleSpend, &reports)
			} else {
				c.Text += "\n\n" + designReraiseText(f)
				c.Status, c.WaitingOn, c.DesignRunID, c.DesignBranchHeadSHA, c.Mover = "raised", "design", "", "", ""
				if f.Infrastructure || (c.TriageVersion == "" && !f.Uncounted && (f.Interrupted || f.Outcome == "refused at "+RefusalGate)) {
					// Keep the originating run until the next claim. Its immutable
					// staging files identify the session even after lane reuse.
					c.DesignRunID = f.RunID
				}
				reports.addf("loop: %s conflict %s returns to the design seat: design run %s %s\n", c.ItemID, c.ConflictID, f.RunID, designEnding(f))
			}
			if err := item.RecordConflict(tx, c, at); err != nil {
				return err
			}
			if !f.Interrupted {
				if err := appendEffect(tx, designUnansweredKind, f.RunID, mark, at); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	l.flushReports(reports)
	return nil
}

// designFailingChecks names the fast-gate checks that refused a design run's candidate,
// read from the run's fast verdict, or nil when the gate did not refuse it.
func (l *Loop) designFailingChecks(runID, outcome string) []string {
	if outcome != "refused at "+RefusalGate {
		return nil
	}
	spans, state := readFastGateSpans(filepath.Join(RunDir(l.cfg.Root, runID), GateFastVerdictFile))
	if state != GateSpansRead {
		return nil
	}
	checks := []string{}
	for _, span := range spans {
		if span.Status == "fail" {
			checks = append(checks, span.CheckID)
		}
	}
	sort.Strings(checks)
	return checks
}
