package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	recoveryEpisodeKind          = "drain.recovery-episode"
	ownerNotificationPendingKind = "drain.owner-notification-pending"
	ownerNotificationFailedKind  = "drain.owner-notification-failed"
	settlementSlot               = "settlement"
	breakerRecoverySlot          = "breaker-recovery"
)

func init() {
	for _, kind := range []string{recoveryEpisodeKind, ownerNotificationPendingKind, ownerNotificationFailedKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

func episodeIdentity(itemID string, generation int64, decision, slot string) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q/%d/%q/%q", itemID, generation, decision, slot)))
}

func settlementEpisode(reason string) bool {
	return reason == ReasonSettleFailed || reason == ReasonCandidateMismatch
}

func recoveryRoot(r *store.Reader, id string) (string, error) {
	var root string
	err := r.QueryRow(`SELECT root_id FROM recovery_episodes WHERE child_id=? AND child_id!='' AND cause<>'heavy-repair' ORDER BY admission_seq DESC LIMIT 1`, id).Scan(&root)
	if errors.Is(err, sql.ErrNoRows) {
		return id, nil
	}
	return root, err
}

func recoveryCycle(r *store.Reader, child, parent, root string) (bool, error) {
	var cycle bool
	err := r.QueryRow(`WITH RECURSIVE reach(id) AS (
  SELECT ? UNION SELECT e.blocked_by FROM item_edges e JOIN reach ON e.item_id=reach.id WHERE e.kind!='derived_from'
 ) SELECT EXISTS(SELECT 1 FROM reach WHERE id IN (?,?))`, child, parent, root).Scan(&cycle)
	return cycle, err
}

func recoveryItemLifetime(r *store.Reader, id string) (generation, reopen int64, err error) {
	err = r.QueryRow(`SELECT generation,(SELECT COALESCE(MAX(seq),0) FROM events WHERE object_type='item' AND object_id=i.item_id
 AND kind='item.update' AND json_extract(payload,'$.lifecycle_action')='reopen') FROM items i WHERE item_id=?`, id).Scan(&generation, &reopen)
	return
}

// admitBreakerRecoveryTx records exhaustion once per refused run. A diagnosed
// defect can run independently; neither attachment nor landing authorizes a retry.
func (l *Loop) admitBreakerRecoveryTx(tx *store.Tx, f ItemFault) (int64, error) {
	r := tx.Reader()
	at := l.cfg.Now().UTC()
	gen, _, err := recoveryItemLifetime(r, f.ItemID)
	if err != nil {
		return 0, err
	}
	id := episodeIdentity(f.ItemID, gen, f.RunID, breakerRecoverySlot)
	var seq int64
	err = r.QueryRow(`SELECT admission_seq FROM recovery_episodes WHERE episode_id=?`, id).Scan(&seq)
	if !errors.Is(err, sql.ErrNoRows) {
		return seq, err
	}
	var child cutoffadmission.Subject
	// Use a tooling refusal plus an existing attachment, or the repair named by
	// the mechanic writer in this transaction. A child ID prefix proves neither.
	proposed := ""
	if f.ClearKind == "" {
		proposed = f.ClearItem
	}
	err = r.QueryRow(`SELECT i.item_id,i.intake_source,i.repair_kind,i.express,i.rank
 FROM events e JOIN items i ON i.item_id=json_extract(e.payload,'$.defect_item')
 WHERE e.kind=? AND e.object_type='run' AND json_extract(e.payload,'$.item_id')=? AND json_extract(e.payload,'$.step')=?
 AND ((?!='' AND i.item_id=?) OR (?='' AND EXISTS(SELECT 1 FROM item_edges
 WHERE item_id=? AND blocked_by=i.item_id AND kind='blocked_by')))
 ORDER BY e.seq DESC LIMIT 1`, RefusalKind, f.ItemID, RefusalToolingDefect, proposed, proposed, proposed, f.ItemID).
		Scan(&child.ItemID, &child.IntakeSource, &child.RepairKind, &child.Express, &child.Rank)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	qualified := false
	if child.ItemID != "" {
		var cutoff heavy.CutoffState
		if err := heavy.ReadCutoffFromReader(r, &cutoff); err != nil {
			return 0, err
		}
		// The attachment itself must not manufacture a cutoff credential via
		// milestone dependency closure.
		verdict := cutoffadmission.Decide(cutoff.Cutoff, child, false)
		root, err := recoveryRoot(r, f.ItemID)
		if err != nil {
			return 0, err
		}
		cycle, err := recoveryCycle(r, child.ItemID, f.ItemID, root)
		if err != nil {
			return 0, err
		}
		qualified = !verdict.Held && child.IntakeSource == definition.IntakeSourceGenerated &&
			cutoffadmission.ValidRepairKind(child.RepairKind) && root == f.ItemID && !cycle
	}
	event, input := runrecovery.EventRefuseBreakerRetry, any(runrecovery.RefuseBreakerRetryInput{})
	if qualified {
		event, input = runrecovery.EventAdmitBreakerRepair, runrecovery.AdmitBreakerRepairInput{}
	}
	route, err := runrecovery.Step(context.Background(), runrecovery.StateEscalateWhale, event, input, runrecovery.DefaultHandlers{})
	if err != nil {
		return 0, err
	}
	const requirement = "retry-authorization"
	if f.ClearKind == "item" && f.ClearItem != child.ItemID {
		// A legacy generic investigation is not authority or a diagnosed attachment.
		if err := runhistory.RemoveFaultEdgeTx(tx, f); err != nil {
			return 0, err
		}
	}
	if route.To == runrecovery.StateBreakerRepairAwaiting {
		f.ClearKind, f.ClearItem = "item", child.ItemID
		seq, err = admitRecoveryEpisode(tx, f, at, func() (int64, error) { return l.writeItemFaultRowsTx(tx, f) })
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`UPDATE recovery_episodes SET failed_requirement=?,reentry_evidence=? WHERE episode_id=?`, requirement, f.Detail, id); err != nil {
			return 0, err
		}
	} else {
		f.ClearKind, f.ClearItem = "none", ""
		seq, err = l.writeItemFaultRowsTx(tx, f)
		if err != nil {
			return 0, err
		}
		outcome := "retry-exhausted"
		if child.ItemID != "" {
			outcome = "policy-refused"
			if _, err := tx.Exec(`DELETE FROM item_edges WHERE item_id=? AND blocked_by=? AND kind='blocked_by'`, f.ItemID, child.ItemID); err != nil {
				return 0, err
			}
		}
		if _, err := tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,refused_run_id,slot,cause,state,admission_seq,outcome,failed_requirement,reentry_evidence,consumed_at,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,'failed',?,?,?,?,?,?,?)`, id, f.ItemID, f.ItemID, gen, f.RunID, breakerRecoverySlot, f.Reason, seq, outcome, requirement, f.Detail, at.UnixMilli(), at.UnixMilli(), at.UnixMilli()); err != nil {
			return 0, err
		}
		if err := appendEpisodeEvent(tx, recoveryEpisodeKind, id, f.ItemID, outcome, at); err != nil {
			return 0, err
		}
	}
	return seq, episodeAlert(tx, "recovery-episode:"+id, f.ItemID, "mechanic-retry-exhausted", at)
}

func admitRecoveryEpisode(tx *store.Tx, f ItemFault, at time.Time, writeFault func() (int64, error)) (int64, error) {
	r := tx.Reader()
	root, err := recoveryRoot(r, f.ItemID)
	if err != nil {
		return 0, err
	}
	if root != f.ItemID {
		return 0, fmt.Errorf("recursive settlement repair under %s", root)
	}
	cycle, err := recoveryCycle(r, f.ClearItem, f.ItemID, root)
	if err != nil {
		return 0, err
	}
	if cycle {
		return 0, fmt.Errorf("invalid recovery attachment %s -> %s", f.ItemID, f.ClearItem)
	}
	gen, _, err := recoveryItemLifetime(r, f.ItemID)
	if err != nil {
		return 0, err
	}
	childGen, reopen, err := recoveryItemLifetime(r, f.ClearItem)
	if err != nil {
		return 0, err
	}
	decision := f.RunID
	if decision == "" {
		decision = f.Reason
	}
	slot := settlementSlot
	if f.Reason == ReasonCommandFault {
		slot = commandPreflightSlot
	} else if f.Reason == ReasonRetryCircuitBreaker {
		slot = breakerRecoverySlot
	}
	if slot == breakerRecoverySlot {
		decision = f.RunID
	}
	id := episodeIdentity(f.ItemID, gen, decision, slot)
	seq, err := writeFault()
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,refused_run_id,slot,cause,state,child_id,admission_seq,child_lifetime_gen,child_reopen_seq,deadline_at,action_count,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,'awaiting',?,?,?,?,?,1,?,?)`, id, root, f.ItemID, gen, f.RunID, slot, f.Reason, f.ClearItem, seq, childGen, reopen, at.Add(24*time.Hour).UnixMilli(), at.UnixMilli(), at.UnixMilli())
	if err != nil {
		return 0, err
	}
	if slot == commandPreflightSlot || slot == breakerRecoverySlot {
		return seq, appendEpisodeEvent(tx, recoveryEpisodeKind, id, f.ItemID, "awaiting", at)
	}
	if err := retractRefusedRunClaim(tx, f, at); err != nil {
		return 0, err
	}
	if err := releaseRecoveryExamination(tx, f, at, false); err != nil {
		return 0, err
	}
	return seq, appendEpisodeEvent(tx, recoveryEpisodeKind, id, f.ItemID, "awaiting", at)
}

type recoveryEpisode struct {
	id, parent, root, child, slot, runID string
	seq, generation, reopen, deadline    int64
}

type recoverySnapshot struct {
	missing, cycle, landed, terminal, faulted, blocked, refused bool
	deadline                                                    int64
}

func classifyRecoveryEpisode(s recoverySnapshot, now time.Time) string {
	switch {
	case s.missing:
		return "missing"
	case s.cycle:
		return "contract-fault"
	case s.landed:
		return "landed"
	case s.terminal:
		return "closed"
	case s.faulted:
		return "faulted"
	case s.blocked:
		return "blocked"
	case s.refused:
		return "policy-refused"
	case now.UnixMilli() >= s.deadline:
		return "timed-out"
	default:
		return ""
	}
}

func observeRecoveryEpisode(r *store.Reader, e recoveryEpisode, faults map[string]ItemFault, cutoff *heavy.MilestoneCutoff, members map[string]bool) (s recoverySnapshot, err error) {
	s.deadline = e.deadline
	generation, reopen, err := recoveryItemLifetime(r, e.child)
	if errors.Is(err, sql.ErrNoRows) {
		s.missing = true
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.missing = generation != e.generation
	if strings.HasPrefix(e.slot, heavyCheckSlotPrefix) {
		// State transitions advance generation. Only reopening starts a new child lifetime.
		s.missing = reopen != e.reopen
	}
	if s.missing {
		return s, nil
	}
	if s.cycle, err = recoveryCycle(r, e.child, e.parent, e.root); err != nil || s.cycle {
		return s, err
	}
	var state, kind string
	var subject cutoffadmission.Subject
	subject.ItemID = e.child
	err = r.QueryRow(`SELECT state,kind,intake_source,repair_kind,express,rank FROM items WHERE item_id=?`, e.child).Scan(&state, &kind, &subject.IntakeSource, &subject.RepairKind, &subject.Express, &subject.Rank)
	if err != nil {
		return s, err
	}
	err = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM landings l JOIN events ev ON ev.seq=l.event_seq
 WHERE l.item_id=? AND l.result='landed' AND l.event_seq>=? AND ev.ts<=?
 AND NOT EXISTS(SELECT 1 FROM events reopen WHERE reopen.object_type='item' AND reopen.object_id=l.item_id
  AND reopen.kind='item.update' AND json_extract(reopen.payload,'$.lifecycle_action')='reopen' AND reopen.seq>? AND reopen.seq<=l.event_seq))`, e.child, e.seq, e.deadline, e.reopen).Scan(&s.landed)
	if err != nil || s.landed {
		return s, err
	}
	def, err := definition.ForReader(r)
	if err != nil {
		return s, err
	}
	lc, ok := def.Parsed.LifecycleFor(kind)
	s.terminal = itemmeta.IsFinished(state) || (ok && (lc.IsFinished(state) || state == lc.Closed))
	if s.terminal {
		return s, nil
	}
	_, s.faulted = faults[e.child]
	if s.faulted {
		return s, nil
	}
	if s.blocked, err = blockedRecoveryChild(r, e.child, state, faults); err != nil || s.blocked {
		return s, err
	}
	s.refused = cutoffadmission.Decide(cutoff, subject, members[e.child]).Held
	return s, nil
}

func blockedRecoveryChild(r *store.Reader, id, state string, faults map[string]ItemFault) (bool, error) {
	if state == StateBlocked {
		return true, nil
	}
	conflicts, err := item.ReadConflictsForItems(r, []string{id})
	if err != nil {
		return false, err
	}
	if c, ok := conflicts[id]; ok && (c.Status == "question" || c.WaitingOn == "owner") {
		return true, nil
	}
	var blocked bool
	err = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM holds WHERE item_id=? AND state='active' AND cause!=?)`, id, item.HoldCauseItemFault).Scan(&blocked)
	if err != nil || blocked {
		return blocked, err
	}
	waits, err := item.ReadQuestionWaitsForItems(r, []string{id})
	if err != nil || len(waits[id].Refs) > 0 {
		return len(waits[id].Refs) > 0, err
	}
	rows, err := r.Query(`SELECT e.blocked_by, COALESCE(i.state,''), EXISTS(SELECT 1 FROM landings l WHERE l.item_id=e.blocked_by AND l.result='landed')
 FROM item_edges e LEFT JOIN items i ON i.item_id=e.blocked_by WHERE e.item_id=? AND e.kind='blocked_by'`, id)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var blocker, state string
		var proved bool
		if err := rows.Scan(&blocker, &state, &proved); err != nil {
			return false, err
		}
		if _, faulted := faults[blocker]; faulted || state != StateLanded || !proved {
			return true, nil
		}
	}
	return false, rows.Err()
}

func appendEpisodeEvent(tx *store.Tx, kind, id, itemID, outcome string, at time.Time) error {
	return appendEffectOn(tx, kind, "recovery-episode", id, map[string]string{"episode_id": id, "item_id": itemID, "outcome": outcome}, at)
}

func episodeAlert(tx *store.Tx, key, itemID, outcome string, at time.Time) error {
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='invariant' AND object_id=?)`, invariants.AlertKind, key).Scan(&exists); err != nil || exists {
		return err
	}
	payload, err := json.Marshal(invariants.AlertPayload{Kind: outcome, Subject: itemID, Observed: outcome, Remedy: "Inspect the committed recovery episode and the item's dispatch hold."})
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: invariants.AlertKind, ObjectType: "invariant", ObjectID: &key, Payload: payload, At: at})
	return err
}

func consumeRecoveryEpisode(tx *store.Tx, id, itemID, outcome, evidence string, at time.Time) error {
	state, requirement := "settled", ""
	if outcome != "landed" && outcome != "owner-answered" {
		state, requirement = "failed", outcome
	}
	var slot string
	if err := tx.QueryRow(`SELECT slot FROM recovery_episodes WHERE episode_id=?`, id).Scan(&slot); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if slot == breakerRecoverySlot {
		state, requirement = "failed", "retry-authorization"
		if outcome == "retry-authorized" {
			state, requirement = "settled", ""
		}
	} else if slot == commandPreflightSlot || strings.HasPrefix(slot, offeredCheckSlot) {
		route, err := holdlifecycle.Step(context.Background(), holdlifecycle.StateInvestigating, holdlifecycle.EventSettleTypedRecovery, holdlifecycle.SettleTypedRecoveryInput{Outcome: outcome}, holdlifecycle.DefaultHandlers{})
		if err != nil {
			return err
		}
		state, requirement = "failed", outcome
		if route.To == holdlifecycle.StateCleared {
			state, requirement = "settled", ""
		}
		if state == "failed" && strings.HasPrefix(slot, offeredCheckSlot) {
			requirement = strings.TrimPrefix(slot, offeredCheckSlot)
		}
	}
	res, err := tx.Exec(`UPDATE recovery_episodes SET state=?,outcome=?,failed_requirement=?,reentry_evidence=?,consumed_at=?,updated_at=?
 WHERE episode_id=? AND state='awaiting' AND consumed_at=0`, state, outcome, requirement, evidence, at.UnixMilli(), at.UnixMilli(), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return err
	}
	if err := appendEpisodeEvent(tx, recoveryEpisodeKind, id, itemID, outcome, at); err != nil {
		return err
	}
	if state == "failed" && slot != breakerRecoverySlot {
		return episodeAlert(tx, "recovery-episode:"+id, itemID, outcome, at)
	}
	return nil
}

func (l *Loop) reconcileRecoveryEpisodes(ctx context.Context, at time.Time) error {
	if l.cfg.Store == "" {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return l.writeTx(ctx, s, func(tx *store.Tx) error {
		if err := reconcileRecoveryOwnerNotifications(tx, at); err != nil {
			return err
		}
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		if !l.nonLanding {
			for _, f := range faults {
				if f.Reason == ReasonRetryCircuitBreaker {
					if _, err := l.admitBreakerRecoveryTx(tx, f); err != nil {
						return err
					}
				}
			}
		}
		if err := reconcileLegacyRecovery(tx, faults, at); err != nil {
			return err
		}
		episodes, err := awaitingRecoveryChildren(tx.Reader())
		if err != nil {
			return err
		}
		if len(episodes) == 0 {
			return nil
		}
		var cutoff heavy.CutoffState
		if err := heavy.ReadCutoffFromReader(tx.Reader(), &cutoff); err != nil {
			return err
		}
		members, err := readiness.MilestoneAdmittedSet(tx.Reader(), cutoff.Cutoff)
		if err != nil {
			return err
		}
		for _, e := range episodes {
			snap, err := observeRecoveryEpisode(tx.Reader(), e, faults, cutoff.Cutoff, members)
			if err != nil {
				return err
			}
			if outcome := classifyRecoveryEpisode(snap, at); outcome != "" {
				if e.slot == breakerRecoverySlot {
					if _, err := runrecovery.Step(ctx, runrecovery.StateBreakerRepairAwaiting, runrecovery.EventSettleBreakerRepair,
						runrecovery.SettleBreakerRepairInput{}, runrecovery.DefaultHandlers{}); err != nil {
						return err
					}
					if outcome == "landed" {
						outcome = "retry-exhausted"
					}
				}
				if outcome == "landed" && e.slot == commandPreflightSlot {
					outcome = "command-repair-unproved"
					_, d, _, ok, err := readStartedWorkForRun(tx.Reader(), e.runID)
					if err != nil {
						return err
					}
					if ok && commandPreflight(l.cfg.Root, l.cfg.Root, d, commandUsesPrecondition(d)) == "" {
						probe := l.probeCommandEnvironment(e.parent)
						if probe.diagnosed && probe.passed && !probe.denied {
							outcome = "command-preflight-passed"
						}
					}
				}
				if err := consumeRecoveryEpisode(tx, e.id, e.parent, outcome, "child:"+e.child, at); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

const heavyCheckSlotPrefix = "heavy-check:"

func admitHeavyCheck(tx *store.Tx, tip, check, child string, at time.Time) error {
	slot := heavyCheckSlotPrefix + check
	id := episodeIdentity(tip, 0, "heavy-repair", slot)
	if child == "" {
		_, err := tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,slot,cause,state,deadline_at,created_at,updated_at)
 VALUES(?,?,?,0,?,'heavy-repair','admitting',?,?,?) ON CONFLICT(episode_id) DO NOTHING`, id, tip, tip, slot, at.Add(24*time.Hour).UnixMilli(), at.UnixMilli(), at.UnixMilli())
		return err
	}
	generation, reopen, err := recoveryItemLifetime(tx.Reader(), child)
	if err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE recovery_episodes SET state='awaiting',child_id=?,admission_seq=(SELECT COALESCE(MAX(seq),0)+1 FROM events),
 child_lifetime_gen=?,child_reopen_seq=?,updated_at=? WHERE episode_id=? AND state='admitting' AND consumed_at=0`,
		child, generation, reopen, at.UnixMilli(), id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return appendEpisodeEvent(tx, recoveryEpisodeKind, id, tip, "awaiting", at)
}

// This runs on the trunk scheduler, outside both locks. No goroutine or claim
// waits for a child; the next scan resumes from the committed episode rows.
func (l *Loop) reconcileHeavyChecks(ctx context.Context, tip string) (managed, reprove bool, err error) {
	if l.cfg.Store == "" || tip == "" {
		return false, false, nil
	}
	// Take the episode snapshot before checking the ref. A newer proof may
	// admit its own episode after this read; this scan must not supersede it.
	type staleEpisode struct{ id, tip string }
	var stale []staleEpisode
	if err := l.readStore(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT episode_id,root_id FROM recovery_episodes WHERE cause='heavy-repair' AND (consumed_at=0 OR item_id=?)`, tip)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e staleEpisode
			if err := rows.Scan(&e.id, &e.tip); err != nil {
				return err
			}
			if e.tip == tip {
				managed = true
			} else {
				stale = append(stale, e)
			}
		}
		return rows.Err()
	}); err != nil || !managed && len(stale) == 0 {
		return false, false, err
	}
	current, err := l.revParse(ctx, l.cfg.Root, l.trunkRef()+"^{commit}")
	if err != nil || current != tip {
		return true, false, err
	}
	tree, err := l.revParse(ctx, l.cfg.Root, tip+"^{tree}")
	if err != nil {
		return false, false, err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, false, err
	}
	defer s.Close()
	at := l.nowTimeUTC()
	err = l.writeTx(ctx, s, func(tx *store.Tx) error {
		for _, e := range stale {
			res, err := tx.Exec(`UPDATE recovery_episodes SET state='settled', outcome='superseded',consumed_at=?,updated_at=?
 WHERE episode_id=? AND consumed_at=0`, at.UnixMilli(), at.UnixMilli(), e.id)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n != 0 {
				if err := appendEpisodeEvent(tx, recoveryEpisodeKind, e.id, e.tip, "superseded", at); err != nil {
					return err
				}
			}
		}
		rows, err := tx.Query(`SELECT episode_id,child_id,admission_seq,child_lifetime_gen,child_reopen_seq,deadline_at,slot,state,consumed_at,outcome
 FROM recovery_episodes WHERE cause='heavy-repair' AND root_id=? ORDER BY slot`, tip)
		if err != nil {
			return err
		}
		type observed struct {
			recoveryEpisode
			state, outcome string
			consumed       int64
		}
		var episodes []observed
		for rows.Next() {
			var e observed
			e.parent, e.root = tip, tip
			if err := rows.Scan(&e.id, &e.child, &e.seq, &e.generation, &e.reopen, &e.deadline, &e.slot, &e.state, &e.consumed, &e.outcome); err != nil {
				rows.Close()
				return err
			}
			episodes = append(episodes, e)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		managed = len(episodes) > 0
		reprove = managed
		if !managed {
			return nil
		}
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		var cutoff heavy.CutoffState
		if err := heavy.ReadCutoffFromReader(tx.Reader(), &cutoff); err != nil {
			return err
		}
		members, err := readiness.MilestoneAdmittedSet(tx.Reader(), cutoff.Cutoff)
		if err != nil {
			return err
		}
		for _, e := range episodes {
			if e.consumed != 0 || e.state == "failed" {
				reprove = false
				continue
			}
			if e.state == "settled" && e.outcome == "landed" {
				continue
			}
			outcome, evidence := "", ""
			if e.state == "admitting" {
				if at.UnixMilli() >= e.deadline {
					outcome = "timed-out"
				}
			} else {
				snap, err := observeRecoveryEpisode(tx.Reader(), e.recoveryEpisode, faults, cutoff.Cutoff, members)
				if err != nil {
					return err
				}
				outcome = classifyRecoveryEpisode(snap, at)
				if outcome == "landed" {
					evidence, err = heavyCheckLandingReceipt(tx.Reader(), tip, tree, e.recoveryEpisode)
					if err != nil {
						return err
					}
					if evidence == "" {
						outcome = "landed-unproved"
					}
				}
			}
			if outcome != "landed" {
				reprove = false
			}
			if outcome == "" {
				continue
			}
			state, requirement := "settled", ""
			if outcome != "landed" {
				state, requirement = "failed", strings.TrimPrefix(e.slot, heavyCheckSlotPrefix)
			}
			if _, err := tx.Exec(`UPDATE recovery_episodes SET state=?,outcome=?,failed_requirement=?,reentry_evidence=?,updated_at=?
 WHERE episode_id=? AND state=? AND consumed_at=0`, state, outcome, requirement, evidence, at.UnixMilli(), e.id, e.state); err != nil {
				return err
			}
			if err := appendEpisodeEvent(tx, recoveryEpisodeKind, e.id, tip, outcome, at); err != nil {
				return err
			}
		}
		return nil
	})
	return managed, reprove, err
}

// Match the committed landing to the gate verdict for its run and exact tree.
// A passing word on another check, run, lifetime, or tree is not this receipt.
func heavyCheckLandingReceipt(r *store.Reader, tip, tree string, e recoveryEpisode) (string, error) {
	var landing string
	var checksJSON []byte
	err := r.QueryRow(`SELECT l.landing_id,json_extract(v.payload,'$.checks')
 FROM landings l JOIN events ev ON ev.seq=l.event_seq AND ev.kind=? AND ev.object_type='item' AND ev.object_id=l.item_id
 JOIN events v ON v.kind=? AND v.object_type='run' AND v.object_id=l.run_id
  AND v.seq>=? AND v.seq<l.event_seq AND v.ts<=?
  AND json_extract(v.payload,'$.verdict_id')=l.verdict_id AND json_extract(v.payload,'$.item_id')=l.item_id
  AND json_extract(v.payload,'$.base_sha')=l.base_sha AND json_extract(v.payload,'$.tree_sha')=l.gated_tree
 WHERE l.item_id=? AND l.result='landed' AND l.trunk_after=? AND l.event_seq>=? AND ev.ts<=?
 AND l.gated_tree=? AND l.landed_tree=? AND l.gate_skipped_reason=''
 AND NOT EXISTS(SELECT 1 FROM events reopen WHERE reopen.object_type='item' AND reopen.object_id=l.item_id
  AND reopen.kind='item.update' AND json_extract(reopen.payload,'$.lifecycle_action')='reopen' AND reopen.seq>? AND reopen.seq<=l.event_seq)
 ORDER BY l.event_seq DESC,v.seq DESC LIMIT 1`, land.LandingKind, GateVerdictKind, e.seq, e.deadline, e.child, tip, e.seq, e.deadline, tree, tree, e.reopen).Scan(&landing, &checksJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var checks []HeavyCheck
	if json.Unmarshal(checksJSON, &checks) != nil {
		return "", nil
	}
	id := strings.TrimPrefix(e.slot, heavyCheckSlotPrefix)
	for _, check := range checks {
		if check.CheckID != id {
			continue
		}
		if check.GoTimedOut || check.GateFault || check.OutputReadError != "" || check.UnboundPath != "" || check.CarriedRedFrom != "" ||
			checkresult.Classify(checkresult.Observation{Check: id, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome != checkresult.Pass ||
			(fixer.IsNamedGoTestSelector(id) && !heavyrun.ValidNamedSelectorPass(check)) {
			return "", nil
		}
		return "landing:" + landing, nil
	}
	return "", nil
}

func (l *Loop) finishHeavyCheckReproof(ctx context.Context, run HeavyRun) error {
	if !run.RepairReproof || (run.Result != "green" && run.Result != "red") {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return l.writeTx(ctx, s, func(tx *store.Tx) error {
		at := l.nowTimeUTC()
		_, err := tx.Exec(`UPDATE recovery_episodes SET consumed_at=?,updated_at=? WHERE cause='heavy-repair' AND root_id=? AND state='settled' AND outcome='landed' AND consumed_at=0`, at.UnixMilli(), at.UnixMilli(), run.TipSHA)
		return err
	})
}

func (l *Loop) heavyCheckProofRestricted(ctx context.Context, tip, child string) (restricted bool, err error) {
	if l.cfg.Store == "" {
		return false, nil
	}
	err = l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM recovery_episodes e WHERE cause='heavy-repair' AND
 ((root_id=? AND consumed_at=0) OR (child_id=? AND child_id<>'' AND NOT EXISTS(SELECT 1 FROM events reopen
 WHERE reopen.object_type='item' AND reopen.object_id=e.child_id AND reopen.kind='item.update'
 AND json_extract(reopen.payload,'$.lifecycle_action')='reopen' AND reopen.seq>e.child_reopen_seq))))`, tip, child).Scan(&restricted)
	})
	return restricted, err
}

func awaitingRecoveryChildren(r *store.Reader) ([]recoveryEpisode, error) {
	rows, err := r.Query(`SELECT episode_id,item_id,root_id,child_id,admission_seq,child_lifetime_gen,child_reopen_seq,deadline_at,slot,refused_run_id
 FROM recovery_episodes WHERE state='awaiting' AND consumed_at=0 AND slot IN (?,?,?) AND owner_conflict_id='' ORDER BY admission_seq`, settlementSlot, commandPreflightSlot, breakerRecoverySlot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var episodes []recoveryEpisode
	for rows.Next() {
		var e recoveryEpisode
		if err := rows.Scan(&e.id, &e.parent, &e.root, &e.child, &e.seq, &e.generation, &e.reopen, &e.deadline, &e.slot, &e.runID); err != nil {
			return nil, err
		}
		episodes = append(episodes, e)
	}
	return episodes, rows.Err()
}

func reconcileLegacyRecovery(tx *store.Tx, faults map[string]ItemFault, at time.Time) error {
	for _, f := range faults {
		if f.Reason == ReasonRetryCircuitBreaker {
			continue
		}
		outcome := ""
		if _, known := holdrules.Rules[holdrules.BaseReason(f.Reason)]; !known {
			outcome = "contract-fault"
		}
		switch f.ClearKind {
		case "item":
			var exists bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE item_id=?)`, f.ClearItem).Scan(&exists); err != nil {
				return err
			}
			if outcome == "" && (!exists || f.ClearItem == "") {
				outcome = "admission-failed"
			}
		case "", "none", "check-and-commit":
		default:
			outcome = "contract-fault"
		}
		if outcome == "" {
			continue
		}
		var tracked bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM recovery_episodes WHERE item_id=? AND admission_seq=?)`, f.ItemID, f.Seq).Scan(&tracked); err != nil {
			return err
		}
		if tracked {
			continue
		}
		id := episodeIdentity(f.ItemID, f.Seq, f.Reason, "legacy")
		res, err := tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,refused_run_id,slot,cause,state,child_id,admission_seq,outcome,failed_requirement,reentry_evidence,consumed_at,created_at,updated_at)
 VALUES(?,?,?,?,'legacy',?,'failed',?,?,?,?,?,?,?,?) ON CONFLICT(episode_id) DO NOTHING`, id, f.ItemID, f.ItemID, f.RunID, f.Reason, f.ClearItem, f.Seq, outcome, outcome, "fault-event", at.UnixMilli(), at.UnixMilli(), at.UnixMilli())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if err := appendEpisodeEvent(tx, recoveryEpisodeKind, id, f.ItemID, outcome, at); err != nil {
			return err
		}
		if err := episodeAlert(tx, "recovery-episode:"+id, f.ItemID, outcome, at); err != nil {
			return err
		}
	}
	return nil
}

func applyRecoveryWhy(r *store.Reader, itemID string, row *WhyRow) error {
	var episodes, obligations bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='recovery_episodes'),
 EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='owner_notification_obligations')`).Scan(&episodes, &obligations); err != nil || !episodes {
		return err
	}
	query := `SELECT e.episode_id,e.outcome,NULL,'' FROM recovery_episodes e`
	if obligations {
		query = `SELECT e.episode_id,e.outcome,n.blocking,COALESCE(n.state,'') FROM recovery_episodes e LEFT JOIN owner_notification_obligations n USING(episode_id)`
	}
	err := r.QueryRow(query+` WHERE e.item_id=? ORDER BY (e.consumed_at=0) DESC,e.created_at DESC,e.rowid DESC LIMIT 1`, itemID).Scan(&row.EpisodeID, &row.EpisodeOutcome, &row.OwnerBlocking, &row.OwnerDeliveryState)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

const offeredCheckSlot = "offered-check:"

func exactOfferedCheck(id string) bool { return id == "format" || id == "pack-sync" }

// A gate repair gets one return for the same generation and failed gate. A
// different candidate/log is not in itself evidence that the check passed.
func offeredCheckEpisodes(r *store.Reader, c Candidate) (map[string]recoveryEpisode, error) {
	rows, err := r.Query(`SELECT episode_id,slot,refused_run_id FROM recovery_episodes
 WHERE item_id=? AND generation=(SELECT generation FROM items WHERE item_id=?) AND slot LIKE ?
 AND state IN ('awaiting','failed')`, c.ItemID, c.ItemID, offeredCheckSlot+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]recoveryEpisode{}
	for rows.Next() {
		var e recoveryEpisode
		if err := rows.Scan(&e.id, &e.slot, &e.runID); err != nil {
			return nil, err
		}
		out[strings.TrimPrefix(e.slot, offeredCheckSlot)] = e
	}
	return out, rows.Err()
}

func recordOfferedCheckRecovery(tx *store.Tx, c Candidate, checks []EndingCheck, exhausted bool, at time.Time) error {
	if !slices.ContainsFunc(checks, func(check EndingCheck) bool { return exactOfferedCheck(check.CheckID) }) {
		return nil
	}
	r := tx.Reader()
	var offered bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND json_extract(payload,'$.run_id')=?)`, callOffered, judgeWriterRun(c)).Scan(&offered); err != nil {
		return err
	}
	prior, err := offeredCheckEpisodes(r, c)
	if err != nil {
		return err
	}
	gen, _, err := recoveryItemLifetime(r, c.ItemID)
	if err != nil {
		return err
	}
	for _, check := range checks {
		if !exactOfferedCheck(check.CheckID) {
			continue
		}
		if e, found := prior[check.CheckID]; found {
			if e.runID != c.RunID {
				if err := consumeRecoveryEpisode(tx, e.id, c.ItemID, "check-repair-unproved", check.CheckID+": passing candidate gate result", at); err != nil {
					return err
				}
			}
			continue
		}
		if exhausted || !offered {
			continue
		}
		slot := offeredCheckSlot + check.CheckID
		// A new authorized generation owns the slot, not the old candidate.
		if _, err := tx.Exec(`UPDATE recovery_episodes SET state='failed',outcome='superseded',consumed_at=?,updated_at=?
 WHERE item_id=? AND slot=? AND generation<>? AND state='awaiting'`, at.UnixMilli(), at.UnixMilli(), c.ItemID, slot, gen); err != nil {
			return err
		}
		id := episodeIdentity(c.ItemID, gen, c.RunID, slot)
		if _, err := tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,refused_run_id,slot,cause,state,action_count,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,'awaiting',1,?,?) ON CONFLICT(episode_id) DO NOTHING`, id, c.ItemID, c.ItemID, gen, c.RunID, slot, RefusalGate, at.UnixMilli(), at.UnixMilli()); err != nil {
			return err
		}
		if err := appendEpisodeEvent(tx, recoveryEpisodeKind, id, c.ItemID, "awaiting", at); err != nil {
			return err
		}
	}
	if exhausted {
		// A C3 parent waiting on this repair must not keep waiting for a
		// landing that the exhausted check now prevents.
		rows, err := r.Query(`SELECT episode_id,item_id FROM recovery_episodes WHERE child_id=? AND slot=? AND state='awaiting' AND consumed_at=0`, c.ItemID, settlementSlot)
		if err != nil {
			return err
		}
		var parents []recoveryEpisode
		for rows.Next() {
			var parent recoveryEpisode
			if err := rows.Scan(&parent.id, &parent.parent); err != nil {
				rows.Close()
				return err
			}
			parents = append(parents, parent)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, parent := range parents {
			if err := consumeRecoveryEpisode(tx, parent.id, parent.parent, "check-repair-unproved", "repair refusal: "+c.RunID, at); err != nil {
				return err
			}
		}
	}
	return nil
}
