package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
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
	err := r.QueryRow(`SELECT root_id FROM recovery_episodes WHERE child_id=? AND child_id!='' ORDER BY admission_seq DESC LIMIT 1`, id).Scan(&root)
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
	id := episodeIdentity(f.ItemID, gen, decision, settlementSlot)
	seq, err := writeFault()
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,refused_run_id,slot,cause,state,child_id,admission_seq,child_lifetime_gen,child_reopen_seq,deadline_at,action_count,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,'awaiting',?,?,?,?,?,1,?,?)`, id, root, f.ItemID, gen, f.RunID, settlementSlot, f.Reason, f.ClearItem, seq, childGen, reopen, at.Add(24*time.Hour).UnixMilli(), at.UnixMilli(), at.UnixMilli())
	if err != nil {
		return 0, err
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
	id, parent, root, child           string
	seq, generation, reopen, deadline int64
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
	generation, _, err := recoveryItemLifetime(r, e.child)
	if errors.Is(err, sql.ErrNoRows) {
		s.missing = true
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.missing = generation != e.generation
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
	if state == "failed" {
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
				if err := consumeRecoveryEpisode(tx, e.id, e.parent, outcome, "child:"+e.child, at); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func awaitingRecoveryChildren(r *store.Reader) ([]recoveryEpisode, error) {
	rows, err := r.Query(`SELECT episode_id,item_id,root_id,child_id,admission_seq,child_lifetime_gen,child_reopen_seq,deadline_at
 FROM recovery_episodes WHERE state='awaiting' AND consumed_at=0 AND slot=? AND owner_conflict_id='' ORDER BY admission_seq`, settlementSlot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var episodes []recoveryEpisode
	for rows.Next() {
		var e recoveryEpisode
		if err := rows.Scan(&e.id, &e.parent, &e.root, &e.child, &e.seq, &e.generation, &e.reopen, &e.deadline); err != nil {
			return nil, err
		}
		episodes = append(episodes, e)
	}
	return episodes, rows.Err()
}

func reconcileLegacyRecovery(tx *store.Tx, faults map[string]ItemFault, at time.Time) error {
	for _, f := range faults {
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
