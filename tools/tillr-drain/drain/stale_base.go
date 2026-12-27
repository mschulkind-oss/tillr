package drain

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func routeStaleBaseSettlement(ctx context.Context, in holdlifecycle.SettleStaleBaseInput) (holdlifecycle.SettleStaleBaseOutput, error) {
	res, err := holdlifecycle.Step(ctx, holdlifecycle.StateUnheld, holdlifecycle.EventSettleStaleBase, in, holdlifecycle.DefaultHandlers{})
	if err != nil {
		return holdlifecycle.SettleStaleBaseOutput{}, fmt.Errorf("settle stale base %s/%s through hold lifecycle: %w", in.ItemID, in.RunID, err)
	}
	out, ok := res.Output.(holdlifecycle.SettleStaleBaseOutput)
	if !ok {
		return holdlifecycle.SettleStaleBaseOutput{}, fmt.Errorf("settle stale base %s/%s: unexpected router output %T", in.ItemID, in.RunID, res.Output)
	}
	switch res.To {
	case holdlifecycle.StateStaleBaseRestage:
		if !out.Restage || out.Hold {
			return holdlifecycle.SettleStaleBaseOutput{}, fmt.Errorf("settle stale base %s/%s: restage state has output %+v", in.ItemID, in.RunID, out)
		}
	case holdlifecycle.StateStaleBaseFaultHeld:
		if out.Restage || !out.Hold {
			return holdlifecycle.SettleStaleBaseOutput{}, fmt.Errorf("settle stale base %s/%s: held state has output %+v", in.ItemID, in.RunID, out)
		}
	default:
		return holdlifecycle.SettleStaleBaseOutput{}, fmt.Errorf("settle stale base %s/%s: unexpected state %s", in.ItemID, in.RunID, res.To)
	}
	return out, nil
}

func appendStaleBaseFindingTx(ctx context.Context, tx *store.Tx, finding staleBase, at time.Time, in holdlifecycle.SettleStaleBaseInput) error {
	out, err := routeStaleBaseSettlement(ctx, in)
	if err != nil {
		return err
	}
	if !out.Restage {
		return fmt.Errorf("stale finding %s/%s routed to hold instead of restage", finding.ItemID, finding.RunID)
	}
	return rawRecordStaleBase(tx, finding, at)
}

func recordStaleBase(tx *store.Tx, finding staleBase, at time.Time) error {
	return appendStaleBaseFindingTx(context.Background(), tx, finding, at, holdlifecycle.SettleStaleBaseInput{
		ItemID:      finding.ItemID,
		RunID:       finding.RunID,
		RestartSafe: true,
	})
}

// releaseStaleBaseConflicts answers an owner conflict whose raising run was staged on a
// base lacking what made its item ready. Such a report is about the staging, which no
// owner act can change, so the loop answers it itself: the conflict moves to answered,
// the item returns to the queue, and the next dispatch restages it on a base the
// dispatch rules accept. Each conflict is read once per loop process; its run's base
// and dispatch record do not change.
func (l *Loop) releaseStaleBaseConflicts(ctx context.Context) error {
	if l.staleBaseChecked == nil {
		l.staleBaseChecked = map[string]bool{}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	trunk, err := heavyGitOutput(ctx, l.cfg.Root, "rev-parse", l.trunkRef())
	if err != nil {
		return err
	}
	type finding struct {
		conflict item.Conflict
		stale    staleBase
	}
	found := []finding{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		conflicts, err := l.readConflictsCached(r)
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
			if c.Status != "owner" || c.RunID == "" || c.BodyRef == "" || c.TriageVersion != "" || IsTrunkFixer(c.ItemID) || IsRemoteSyncItem(c.ItemID) || l.staleBaseChecked[c.ConflictID] {
				continue
			}
			stale, err := runBaseLacks(ctx, r, l.cfg.Root, c.RunID, trunk)
			if err != nil {
				return err
			}
			if stale.Lacks == "" {
				l.staleBaseChecked[c.ConflictID] = true
				continue
			}
			found = append(found, finding{c, stale})
		}
		return nil
	})
	if err != nil || len(found) == 0 {
		return err
	}
	at := l.cfg.Now().UTC()
	released := false
	var landingAnswers []*landingAnswerPublication
	var reports reportBuffer
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		current, err := l.readConflictsCached(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range found {
			// An owner's newer disposition wins over this earlier read.
			if c := current[f.conflict.ItemID]; c.ConflictID != f.conflict.ConflictID || c.Status != "owner" {
				continue
			}
			if err := refuseTerminalItem(tx.Reader(), f.conflict.ItemID, ReasonStaleBase); err != nil {
				continue
			}
			c := f.conflict
			c.Status, c.WaitingOn = "answered", "build"
			c.Text += "\n\nStale base: run " + f.stale.RunID + " was staged on " + shortSHA(f.stale.BaseSHA) + ", which lacks " + f.stale.Lacks + ". The loop restages the item; no owner act was needed."
			if err := item.RecordConflict(tx, c, at); err != nil {
				return err
			}
			obstacleCall, err := isObstacleCallRun(tx.Reader(), c.RunID)
			if err != nil {
				return err
			}
			if obstacleCall {
				publication, err := l.answerLandingRefusal(tx, Candidate{RunID: c.RunID}, refusalPayload{Step: IdenticalRepeatPrefix, Detail: c.Text}, refusalEvidence{}, at)
				if err != nil {
					return err
				}
				landingAnswers = append(landingAnswers, publication)
			}
			f.stale.ConflictID = c.ConflictID
			if err := recordStaleBase(tx, f.stale, at); err != nil {
				return err
			}
			reports.addf("loop: %s conflict %s answered as a stale base: run %s on %s lacks %s\n", c.ItemID, c.ConflictID, f.stale.RunID, shortSHA(f.stale.BaseSHA), f.stale.Lacks)
			l.staleBaseChecked[c.ConflictID] = true
			released = true
		}
		return nil
	})
	if err == nil {
		l.flushReports(reports)
		for _, publication := range landingAnswers {
			if publishErr := publishLandingAnswer(publication); publishErr != nil {
				return publishErr
			}
		}
	}
	if err == nil && released {
		if _, rErr := l.refreshTrunkCache(ctx, trunk); rErr != nil {
			l.reportf("loop: refreshing trunk cache after stale-base conflict release: %v\n", rErr)
		}
	}
	return err
}

// staleGraduationConflict records a landing conflict from a graduation run staged before the
// current trunk. Graduation deletes and republishes the same documentation set, so a moved
// base is a replay problem rather than a semantic conflict for the owner. The next dispatch
// starts from the current trunk; no conflict-fix or owner wait is created.
func (l *Loop) staleGraduationConflict(ctx context.Context, c Candidate, trunkSHA string, paths []string) (bool, error) {
	if !strings.HasPrefix(c.ItemID, "item-graduate-") || c.BaseSHA == "" || trunkSHA == "" || c.BaseSHA == trunkSHA {
		return false, nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	finding := staleBase{
		RunID:           c.RunID,
		ItemID:          c.ItemID,
		BaseSHA:         c.BaseSHA,
		TrunkSHA:        trunkSHA,
		RequiredBaseSHA: trunkSHA,
		Lacks:           "current trunk at " + shortSHA(trunkSHA) + " before graduation landing",
	}
	if len(paths) > 0 {
		finding.Lacks += " (" + strings.Join(conflictPaths(paths), ", ") + ")"
	}
	written := false
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, ReasonStaleBase); err != nil {
			return err
		}
		if err := recordStaleBase(tx, finding, l.cfg.Now().UTC()); err != nil {
			return err
		}
		written = true
		return nil
	}); err != nil {
		return false, err
	}
	if written {
		l.reportf("loop: %s graduation on %s conflicted with moved trunk %s; restaging as stale-base\n", c.ItemID, shortSHA(c.BaseSHA), shortSHA(trunkSHA))
		if _, err := l.refreshTrunkCache(ctx, trunkSHA); err != nil {
			l.reportf("loop: refreshing trunk cache after graduation stale-base on %s: %v\n", c.ItemID, err)
		}
	}
	return written, nil
}

// staleBlockedReport decides a run's `blocked` report before it becomes a conflict.
// A build run whose base lacked what made the item ready is recorded as a stale base
// and returns true: nothing is raised, and the next dispatch restages the item. A
// design run answering a conflict raised by such a build run answers that conflict
// the same way.
func (l *Loop) staleBlockedReport(ctx context.Context, d Decision) (bool, error) {
	if d.RunRequest == nil || IsTrunkFixer(d.ItemID) || IsRemoteSyncItem(d.ItemID) || (d.BlockConflict != nil && d.BlockConflict.TriageVersion != "") {
		return false, nil
	}
	trunk, err := heavyGitOutput(ctx, l.cfg.Root, "rev-parse", l.trunkRef())
	if err != nil {
		return false, err
	}
	runID := d.RunRequest.RunID
	if d.BlockConflict != nil {
		runID = d.BlockConflict.RunID
	}
	// runBaseLacks runs git, which the store's I/O guard refuses inside a write lock:
	// read the finding first, then write it.
	var finding staleBase
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var readErr error
		finding, readErr = runBaseLacks(ctx, r, l.cfg.Root, runID, trunk)
		return readErr
	}); err != nil {
		return false, err
	}
	if finding.Lacks == "" {
		return false, nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	stale := false
	var landingAnswer *landingAnswerPublication
	var reports reportBuffer
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), d.ItemID, ReasonStaleBase); err != nil {
			return nil
		}
		stale = true
		at := l.cfg.Now().UTC()
		if d.BlockConflict != nil {
			// The design run's own report is not an attempt at the item; the build run
			// that raised the conflict is the one restaged.
			c := *d.BlockConflict
			c.Status, c.WaitingOn = "answered", "build"
			c.Text += "\n\nStale base: run " + finding.RunID + " was staged on " + shortSHA(finding.BaseSHA) + ", which lacks " + finding.Lacks + ". The loop restages the item; design run " + d.RunRequest.RunID + " reported on that run's report."
			if err := item.RecordConflict(tx, c, at); err != nil {
				return err
			}
			obstacleCall, err := isObstacleCallRun(tx.Reader(), c.RunID)
			if err != nil {
				return err
			}
			if obstacleCall {
				landingAnswer, err = l.answerLandingRefusal(tx, Candidate{RunID: c.RunID}, refusalPayload{Step: IdenticalRepeatPrefix, Detail: c.Text}, refusalEvidence{}, at)
				if err != nil {
					return err
				}
			}
			finding.ConflictID = c.ConflictID
		}
		if err := recordStaleBase(tx, finding, at); err != nil {
			return err
		}
		reports.addf("loop: %s reported blocked on a stale base: run %s on %s lacks %s; restaging\n", d.ItemID, finding.RunID, shortSHA(finding.BaseSHA), finding.Lacks)
		return nil
	})
	if err == nil {
		l.flushReports(reports)
		if publishErr := publishLandingAnswer(landingAnswer); publishErr != nil {
			return false, publishErr
		}
	}
	if err == nil && stale {
		if _, rErr := l.refreshTrunkCache(ctx, trunk); rErr != nil {
			l.reportf("loop: refreshing trunk cache after stale-base on %s: %v\n", d.ItemID, rErr)
		}
	}
	return stale, err
}

// staleBaseRestageBy names the loop's own restage on the retry and the cleared fault.
const staleBaseRestageBy = "drain:restage-stale-base"

var restageHeldStaleBasesScan func()

// restageHeldStaleBases clears the stale-base holds the loop can clear without losing work
// (operating ruling 3.11). For a clean, inactive lane whose unlanded head the hold saved, it runs
// RestageLane in its two forms: read the evidence, then act on exactly that evidence. The retry
// replays the saved work onto trunk, and the ordinary gate and landing judge the result. Every
// other lane keeps its hold and its investigation, and so does an item the loop has already
// restaged, until an operator authorizes a retry.
func (l *Loop) restageHeldStaleBases(ctx context.Context) error {
	if l.nonLanding || l.cfg.Store == "" {
		return nil
	}
	if restageHeldStaleBasesScan != nil {
		restageHeldStaleBasesScan()
	}
	var held []ItemFault
	if err := l.readStore(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		for _, f := range faults {
			if f.Reason != ReasonStaleBase || f.RunID == "" || !strings.Contains(f.Detail, staleBaseNoCandidateClassKey) {
				continue
			}
			var repeated bool
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM retries a WHERE a.item_id=? AND a.requested_by=?
				AND NOT EXISTS(SELECT 1 FROM retries b WHERE b.item_id=a.item_id AND b.rowid>a.rowid AND b.requested_by NOT LIKE 'drain%'))`,
				f.ItemID, staleBaseRestageBy).Scan(&repeated); err != nil {
				return err
			}
			if !repeated {
				held = append(held, f)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	sort.Slice(held, func(i, j int) bool { return held[i].Seq < held[j].Seq })
	if l.staleBaseChecked == nil {
		l.staleBaseChecked = map[string]bool{}
	}
	for _, f := range held {
		req := RestageRequest{ItemID: f.ItemID, RunID: f.RunID, By: staleBaseRestageBy, automatic: true}
		res, err := l.RestageLane(ctx, req)
		if err == nil {
			req.Head, req.ItemBase, req.Trunk = res.Head, res.ItemBase, res.Trunk
			req.Why = "stale-base hold on a clean lane whose unlanded work is saved"
			res, err = l.RestageLane(ctx, req)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if isStoreBusyError(err) || isStoreSchemaNewerError(err) {
				return err
			}
			// Each reason is reported once for a hold.
			if key := fmt.Sprintf("restage:%d:%v", f.Seq, err); !l.staleBaseChecked[key] {
				l.staleBaseChecked[key] = true
				l.reportf("loop: %s stays held by %s: %v\n", f.ItemID, f.Reason, err)
			}
			continue
		}
		l.reportf("loop: restaged %s on trunk %s and authorized one retry of run %s; its unlanded work is saved at %s\n",
			f.ItemID, shortSHA(res.Trunk), f.RunID, res.PreservedRef)
		l.signalPassWake()
	}
	return nil
}
