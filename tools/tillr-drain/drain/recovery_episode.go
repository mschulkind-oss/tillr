package drain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	pilotfaults "github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	internalpolicy "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
	workflowir "github.com/mschulkind-oss/tillr/workflow"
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

const investigationAdmissionFailed = "investigation-admission-failed"

// The key survives a loop restart and repeated raises in the same item lifetime.
func investigationAdmissionFailures(r *store.Reader, f ItemFault) (string, int, error) {
	generation, reopen, err := recoveryItemLifetime(r, f.ItemID)
	if err != nil {
		return "", 0, err
	}
	id := episodeIdentity(f.ItemID, generation, fmt.Sprintf("%d/%q/%q", reopen, f.RunID, f.Reason), "investigation-admission")
	var count int
	err = r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_type='recovery-episode' AND object_id=?
 AND json_extract(payload,'$.outcome')=?`, recoveryEpisodeKind, id, investigationAdmissionFailed).Scan(&count)
	return id, count, err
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

func settleRecoveryEpisode(tx *store.Tx, id, itemID, outcome, evidence string, at time.Time) (bool, error) {
	state, requirement := "settled", ""
	if outcome != "landed" && outcome != "owner-answered" {
		state, requirement = "failed", outcome
	}
	var slot string
	if err := tx.QueryRow(`SELECT slot FROM recovery_episodes WHERE episode_id=?`, id).Scan(&slot); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if slot == breakerRecoverySlot {
		state, requirement = "failed", "retry-authorization"
		if outcome == "retry-authorized" {
			state, requirement = "settled", ""
		}
	} else if slot == commandPreflightSlot || strings.HasPrefix(slot, offeredCheckSlot) {
		route, err := holdlifecycle.Step(context.Background(), holdlifecycle.StateInvestigating, holdlifecycle.EventSettleTypedRecovery, holdlifecycle.SettleTypedRecoveryInput{Outcome: outcome}, holdlifecycle.DefaultHandlers{})
		if err != nil {
			return false, err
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
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	if err := appendEpisodeEvent(tx, recoveryEpisodeKind, id, itemID, outcome, at); err != nil {
		return false, err
	}
	return state == "failed" && slot != breakerRecoverySlot, nil
}

func (l *Loop) consumeRecoveryEpisode(tx *store.Tx, id, itemID, outcome, evidence string, at time.Time) error {
	failed, err := settleRecoveryEpisode(tx, id, itemID, outcome, evidence, at)
	if err != nil {
		return err
	}
	if failed {
		var seq int64
		if err := tx.QueryRow(`SELECT admission_seq FROM recovery_episodes WHERE episode_id=?`, id).Scan(&seq); err != nil {
			return err
		}
		if _, err := l.recordPilotBroken(tx, id, itemID, "self-healing-"+outcome, true, seq, at); err != nil {
			return err
		}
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
			var awaiting bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM recovery_episodes WHERE slot=? AND consumed_at=0)`, spikeSlot).Scan(&awaiting); err != nil || !awaiting {
				return err
			}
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
				if err := l.consumeRecoveryEpisode(tx, e.id, e.parent, outcome, "child:"+e.child, at); err != nil {
					return err
				}
			}
		}
		return reconcileSpikes(ctx, tx, faults, cutoff.Cutoff, members, at)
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

func (l *Loop) recordOfferedCheckRecovery(tx *store.Tx, c Candidate, checks []EndingCheck, exhausted bool, at time.Time) error {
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
				if err := l.consumeRecoveryEpisode(tx, e.id, c.ItemID, "check-repair-unproved", check.CheckID+": passing candidate gate result", at); err != nil {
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
			if err := l.consumeRecoveryEpisode(tx, parent.id, parent.parent, "check-repair-unproved", "repair refusal: "+c.RunID, at); err != nil {
				return err
			}
		}
	}
	return nil
}

const (
	spikeSlot     = "spike"
	spikeWorkflow = "pilot-spike@v1"
	spikeRestart  = "spike-answer"
	spikeOutput   = "result.json"
	spikeTimeout  = 10 * time.Minute
)

type spikeRequest struct {
	Version  int      `json:"version"`
	Question string   `json:"question"`
	Mode     string   `json:"mode"`
	Method   string   `json:"method"`
	Stop     string   `json:"stop"`
	Paths    []string `json:"paths,omitempty"`
}

type spikeAdmission struct {
	Request   spikeRequest `json:"request"`
	ResumeRun string       `json:"resume_run"`
}

func decodeSpikeJSON(raw []byte, out any) error {
	if len(raw) > 8192 {
		return fmt.Errorf("spike JSON exceeds 8192 bytes")
	}
	if err := uniqueJSON(raw); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}

func (req spikeRequest) stage() (WorkflowStage, error) {
	if strings.TrimSpace(req.Question) == "" || strings.TrimSpace(req.Method) == "" || strings.TrimSpace(req.Stop) == "" || strings.ContainsAny(req.Question, "\r\n") {
		return WorkflowStage{}, fmt.Errorf("spike needs one question, a method, and a stop condition")
	}
	stage := WorkflowStage{ID: "spike", Kind: "agent", Seat: "spike", Access: "read_only", Ending: "report", TimeoutMS: int(spikeTimeout.Milliseconds()),
		Outputs: map[string]string{spikeOutput: "json"}, SeatFit: &workflowir.SeatFit{Version: req.Version, Tools: []string{"read"}, Output: "spike-result", Proof: []string{"sources", "limits"}}}
	switch req.Mode {
	case "research":
	case "measurement":
		stage.Access = "write"
		stage.SeatFit.Tools = append(stage.SeatFit.Tools, "edit", "run")
	default:
		return WorkflowStage{}, fmt.Errorf("spike mode must be research or measurement")
	}
	stage.WriteScope.Paths = req.Paths
	stage.Prompt = fmt.Sprintf("Answer exactly this question: %s\nMethod: %s\nStop at: %s\nWrite result.json with question (verbatim), summary (compressed findings), sources (nonempty list), and limits (including uncertainty). Finish with RESULT: done; use RESULT: blocked if the method is refused. Do not offer a landing. Any prototype belongs only to this spike.", req.Question, req.Method, req.Stop)
	return stage, nil
}

func pilotSpikeWorkflow(stage WorkflowStage) *Workflow {
	w := &Workflow{Name: "pilot-spike", Version: 1, Stages: []WorkflowStage{stage}}
	w.Exit = &workflow.WorkflowExit{RequiresNodes: []string{stage.ID}}
	w.Exit.RequiresCandidate = "no_commit"
	return w
}

func isSpikeChild(d Decision) bool { return d.Workflow != nil && d.Workflow.Name == "pilot-spike" }

func admitSpike(ctx context.Context, tx *store.Tx, d Decision, req spikeRequest, stage WorkflowStage, at time.Time) error {
	r := tx.Reader()
	gen, _, err := recoveryItemLifetime(r, d.ItemID)
	if err != nil {
		return err
	}
	root, err := recoveryRoot(r, d.ItemID)
	if err != nil {
		return err
	}
	id := episodeIdentity(d.ItemID, gen, d.RunRequest.RunID, spikeSlot)
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM recovery_episodes WHERE episode_id=?)`, id).Scan(&exists); err != nil || exists {
		return err
	}
	request, err := json.Marshal(spikeAdmission{Request: req, ResumeRun: markRunID(d.RunRequest.RunID, spikeRestart)})
	if err != nil {
		return err
	}
	if pilotDesignDecision(d) {
		move, err := readPilotForcedMove(r, d)
		if err != nil {
			return err
		}
		if move.outcome != "" || move.resumed {
			return fmt.Errorf("spike does not belong to an active forced move")
		}
		if _, err := tx.Exec(`UPDATE pilot_rung_episodes SET forced_outcome='spike-awaiting',spike_episode=?,spike_resume_run=? WHERE episode_id=?`, id, markRunID(d.RunRequest.RunID, spikeRestart), move.id); err != nil {
			return err
		}
	}

	destination := item.Destination{To: "first"}
	milestone := ""
	if pilot, err := runtimeconfig.ReadDispatchPilotFromReader(r); err != nil {
		return err
	} else if pilot != nil && pilot.State == runtimeconfig.PilotActive {
		admitted, err := internalplanner.ReadPilotAdmission(r)
		if err != nil {
			return err
		}
		if !admitted[d.ItemID] {
			return fmt.Errorf("spike parent %s is outside the active pilot", d.ItemID)
		}
		milestone = pilot.MilestoneID
		destination = item.Destination{Before: d.ItemID}
	}

	filed, err := item.FileRequest(ctx, tx, item.RequestFiling{Words: []byte("Answer one bounded spike question. See the workflow instruction."), Title: "Spike for " + d.ItemID,
		Seat: "spike", SeatExplicit: true, Workflow: spikeWorkflow, FiledBy: "tillr-drain", DedupKey: "pilot-spike:" + id, Ordinary: true, RoadmapMilestone: milestone, Destination: destination, At: at, By: "tillr-drain", Via: "tillr-drain"})
	if err != nil {
		return err
	}
	var payload struct {
		ItemID string `json:"item_id"`
	}
	if err := json.Unmarshal(filed.Payload, &payload); err != nil {
		return err
	}
	child := payload.ItemID
	if child == "" {
		return fmt.Errorf("spike filing returned no child ID")
	}
	if err := item.AddDerivedFromEdge(ctx, tx, child, d.ItemID); err != nil {
		return err
	}
	graph, err := json.Marshal(pilotSpikeWorkflow(stage))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO workflow_selections(item_id,workflow,source,graph) VALUES(?,?,'spike',?) ON CONFLICT(item_id) DO UPDATE SET workflow=excluded.workflow,source=excluded.source,graph=excluded.graph`, child, spikeWorkflow, string(graph)); err != nil {
		return err
	}
	childGen, reopen, err := recoveryItemLifetime(r, child)
	if err != nil {
		return err
	}
	var seq int64
	if err := r.QueryRow(`SELECT MAX(seq) FROM events`).Scan(&seq); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,generation,refused_run_id,slot,cause,state,child_id,admission_seq,child_lifetime_gen,child_reopen_seq,deadline_at,action_count,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,'awaiting',?,?,?,?,?,1,?,?)`, id, root, d.ItemID, gen, d.RunRequest.RunID, spikeSlot, string(request), child, seq, childGen, reopen, at.Add(time.Hour).UnixMilli(), at.UnixMilli(), at.UnixMilli())
	if err != nil {
		return err
	}
	return appendEpisodeEvent(tx, recoveryEpisodeKind, id, d.ItemID, "awaiting", at)
}

func spikeDispatchHold(r *store.Reader, d Decision) (string, error) {
	if d.RunRequest == nil {
		return "", nil
	}
	if strings.HasSuffix(d.RunRequest.RunID, "-"+spikeRestart) {
		var pending bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM recovery_episodes WHERE slot=? AND item_id=? AND json_extract(cause,'$.resume_run')=? AND consumed_at=0)`, spikeSlot, d.ItemID, d.RunRequest.RunID).Scan(&pending); err != nil {
			return "", err
		}
		if pending {
			return "spike-awaiting-result", nil
		}
	}
	var cause string
	var consumed int64
	err := r.QueryRow(`SELECT cause, consumed_at FROM recovery_episodes WHERE slot=? AND child_id=? ORDER BY admission_seq DESC LIMIT 1`, spikeSlot, d.ItemID).Scan(&cause, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		if isSpikeChild(d) || d.Seat == "spike" {
			return "spike-child-not-admitted", nil
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !isSpikeChild(d) || consumed != 0 || d.RunRequest.TimeoutMS <= 0 || d.RunRequest.TimeoutMS > int(spikeTimeout.Milliseconds()) || len(d.Workflow.Stages) != 1 || d.NodeIndex != 0 {
		return "spike-child-not-admitted", nil
	}
	var admission spikeAdmission
	if err := json.Unmarshal([]byte(cause), &admission); err != nil {
		return "", err
	}
	expected, err := admission.Request.stage()
	if err != nil {
		return "", err
	}
	stage := d.Workflow.Stages[0]
	if stage.Seat != expected.Seat || stage.Kind != expected.Kind || stage.Ending != expected.Ending || stage.Access != expected.Access || stage.Prompt != expected.Prompt || !slices.Equal(stage.WriteScope.Paths, expected.WriteScope.Paths) {
		return "spike-child-does-not-match-admission", nil
	}
	return "", nil
}

// finishSpike consumes the slot and wakes the retained designer once. The
// child may never enter the workflow's ordinary candidate/landing pipeline.
func finishSpike(tx *store.Tx, id, parent, outcome string, ref contextdag.SpikeReference, at time.Time) error {
	evidence, err := json.Marshal(ref)
	if err != nil {
		return err
	}
	state, failed := "settled", ""
	if outcome != "answered" {
		state, failed = "failed", outcome
	}
	res, err := tx.Exec(`UPDATE recovery_episodes SET state=?,outcome=?,failed_requirement=?,reentry_evidence=?,consumed_at=?,updated_at=? WHERE episode_id=? AND slot=? AND state='awaiting' AND consumed_at=0`, state, outcome, failed, string(evidence), at.UnixMilli(), at.UnixMilli(), id, spikeSlot)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if _, err := tx.Exec(`UPDATE pilot_rung_episodes SET forced_outcome='spike-returned' WHERE item_id=? AND forced_outcome='spike-awaiting' AND spike_episode=?`, parent, id); err != nil {
		return err
	}
	return appendEpisodeEvent(tx, recoveryEpisodeKind, id, parent, outcome, at)
}

func (l *Loop) settleSpike(ctx context.Context, d Decision, rec run.Record, log string, at time.Time) error {
	var id, parent, cause string
	var deadline, generation, reopen int64
	err := l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT episode_id,item_id,cause,deadline_at,child_lifetime_gen,child_reopen_seq FROM recovery_episodes WHERE slot=? AND child_id=? AND consumed_at=0`, spikeSlot, d.ItemID).Scan(&id, &parent, &cause, &deadline, &generation, &reopen)
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	outcome := "failed"
	base := l.laneBase(d.LaneID)
	var head string
	if id != "" {
		var admission spikeAdmission
		if err := json.Unmarshal([]byte(cause), &admission); err != nil {
			return err
		}
		req := admission.Request
		ref := contextdag.SpikeReference{Episode: id, Question: req.Question}
		switch {
		case at.UnixMilli() >= deadline || rec.State == run.StateTimedOut:
			outcome = "timed-out"
		case reportFooter(log) == "blocked":
			outcome = "refused"
		case rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0 && reportFooter(log) == "done":
			outcome = "missing"
			target := l.laneTarget(d.LaneID)
			if head, err = l.revParse(ctx, target, "HEAD"); err != nil {
				return err
			}
			paths, err := l.uncommittedPaths(ctx, target)
			if err != nil {
				return err
			}
			if head != base {
				committed, err := l.git(ctx, target, "diff", "--no-renames", "--name-only", "-z", base, head, "--")
				if err != nil {
					return err
				}
				paths = append(paths, strings.FieldsFunc(committed, func(r rune) bool { return r == 0 })...)
			}
			if !spikeChangesFit(req, base, head, paths) {
				outcome = "refused"
			} else if result, ok := spikeResultArtifact(l.cfg.Root, rec.RunID, req); ok {
				ref, err = contextdag.NewStore(l.cfg.Root).PutSpikeResult(id, d.ItemID, rec.RunID, req.Version, base, result)
				if err != nil {
					return err
				}
				outcome = "answered"
			}
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return err
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			gen, reopened, err := recoveryItemLifetime(tx.Reader(), d.ItemID)
			if err != nil || gen != generation || reopened != reopen {
				return err
			}
			if err := finishSpike(tx, id, parent, outcome, ref, at); err != nil {
				return err
			}
			nodeOutcome := "failed"
			if outcome == "answered" {
				nodeOutcome = "passed"
			} else if outcome == "refused" {
				nodeOutcome = "refused"
			}
			if _, err := tx.Exec(`UPDATE node_runs SET outcome=? WHERE run_id=?`, nodeOutcome, rec.RunID); err != nil {
				return err
			}
			_, err = item.Close(ctx, tx, d.ItemID, "spike: "+outcome, "tillr-drain", at)
			return err
		}); err != nil {
			return err
		}
	}
	if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, "spike work is not an implementation candidate"); stop != "" {
		return retainedAfter(d.LaneID, stop)
	}
	return l.markExamined(ctx, d)
}

func spikeChangesFit(req spikeRequest, base, head string, paths []string) bool {
	if req.Mode == "research" {
		return head == base && len(paths) == 0
	}
	for _, p := range paths {
		if !slices.Contains(req.Paths, p) {
			return false
		}
	}
	return true
}

func spikeResultArtifact(root, runID string, req spikeRequest) (contextdag.SpikeResult, bool) {
	var result contextdag.SpikeResult
	dir := nodeOutputsDir(root, runID)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return result, false
	}
	file := filepath.Join(dir, spikeOutput)
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return result, false
	}
	raw, err := os.ReadFile(file)
	if err != nil || decodeSpikeJSON(raw, &result) != nil || result.Question != req.Question || strings.TrimSpace(result.Summary) == "" || strings.TrimSpace(result.Limits) == "" || len(result.Sources) == 0 {
		return result, false
	}
	for _, source := range result.Sources {
		if strings.TrimSpace(source) == "" {
			return result, false
		}
	}
	return result, true
}

func parseSpikeRequest(report string) (req spikeRequest, found bool, err error) {
	for _, line := range strings.Split(report, "\n") {
		if raw, ok := strings.CutPrefix(strings.TrimSpace(line), "SPIKE_REQUEST:"); ok {
			if found {
				return req, true, fmt.Errorf("designer report contains more than one SPIKE_REQUEST")
			}
			found = true
			if err := decodeSpikeJSON([]byte(raw), &req); err != nil {
				return req, true, fmt.Errorf("invalid SPIKE_REQUEST: %w", err)
			}
		}
	}
	return req, found, nil
}

func reconcileSpikes(ctx context.Context, tx *store.Tx, faults map[string]ItemFault, cutoff *heavy.MilestoneCutoff, members map[string]bool, at time.Time) error {
	r := tx.Reader()
	rows, err := r.Query(`SELECT episode_id,item_id,root_id,child_id,admission_seq,child_lifetime_gen,child_reopen_seq,deadline_at,cause FROM recovery_episodes WHERE slot=? AND state='awaiting' AND consumed_at=0`, spikeSlot)
	if err != nil {
		return err
	}
	type pendingSpike struct {
		recoveryEpisode
		cause string
	}
	var episodes []pendingSpike
	for rows.Next() {
		var e pendingSpike
		if err := rows.Scan(&e.id, &e.parent, &e.root, &e.child, &e.seq, &e.generation, &e.reopen, &e.deadline, &e.cause); err != nil {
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
	for _, e := range episodes {
		snap, err := observeRecoveryEpisode(r, e.recoveryEpisode, faults, cutoff, members)
		if err != nil {
			return err
		}
		if !snap.missing {
			_, reopen, err := recoveryItemLifetime(r, e.child)
			if err != nil {
				return err
			}
			snap.missing = reopen != e.reopen
		}

		outcome := ""
		switch {
		case snap.missing:
			outcome = "missing"
		case snap.terminal || snap.cycle || snap.landed || snap.faulted:
			outcome = "failed"
		case snap.refused || snap.blocked:
			outcome = "refused"
		case at.UnixMilli() >= e.deadline:
			outcome = "timed-out"
		}
		if outcome == "" {
			continue
		}
		var admission spikeAdmission
		if err := json.Unmarshal([]byte(e.cause), &admission); err != nil {
			return err
		}
		if err := finishSpike(tx, e.id, e.parent, outcome, contextdag.SpikeReference{Episode: e.id, Question: admission.Request.Question}, at); err != nil {
			return err
		}
		if !snap.missing && !snap.terminal && !snap.landed {
			if _, err := item.Close(ctx, tx, e.child, "spike: "+outcome, "tillr-drain", at); err != nil {
				return err
			}
		}
	}
	return nil
}

func spikeBriefForStage(ctx context.Context, storePath, root, itemID, runID, seat string) (string, error) {
	if storePath == "" || root == "" {
		return "", nil
	}
	db, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer db.Close()
	var raw, outcome, cause, id string
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		exists, err := tableExists(r, "recovery_episodes")
		if err != nil || !exists {
			return err
		}
		if seat == "design" {
			if !strings.HasSuffix(runID, "-"+spikeRestart) {
				return nil
			}
			return r.QueryRow(`SELECT episode_id,cause,reentry_evidence,outcome FROM recovery_episodes WHERE slot=? AND item_id=? AND consumed_at!=0 AND generation=(SELECT generation FROM items WHERE item_id=?) AND json_extract(cause,'$.resume_run')=?`, spikeSlot, itemID, itemID, runID).Scan(&id, &cause, &raw, &outcome)
		}
		return r.QueryRow(`SELECT episode_id,cause,reentry_evidence,outcome FROM recovery_episodes e
 JOIN items i ON i.item_id=e.item_id AND i.generation=e.generation
 WHERE e.slot=? AND (e.item_id=? OR e.item_id IN (SELECT blocked_by FROM item_edges WHERE kind='derived_from' AND item_id=?))
 ORDER BY e.admission_seq DESC LIMIT 1`, spikeSlot, itemID, itemID).Scan(&id, &cause, &raw, &outcome)
	})
	if errors.Is(err, sql.ErrNoRows) || (err == nil && raw == "") {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var ref contextdag.SpikeReference
	if err := json.Unmarshal([]byte(raw), &ref); err != nil {
		return "", err
	}
	var admission spikeAdmission
	if err := json.Unmarshal([]byte(cause), &admission); err != nil {
		return "", err
	}
	if ref.Episode != id || ref.Question != admission.Request.Question {
		ref, outcome = contextdag.SpikeReference{Episode: id, Question: admission.Request.Question}, "missing"
	}
	return contextdag.SpikeBrief(contextdag.NewStore(root), ref, outcome), nil
}

func pilotDesignDecision(d Decision) bool {
	return d.Workflow != nil && d.Workflow.Name == internalplanner.PilotDesignWorkflow
}

func claimPilotRung(tx *store.Tx, row itemRow, d Decision, inFlight bool) (string, error) {
	if inFlight {
		return "", nil
	}
	r := tx.Reader()
	admitted, err := internalplanner.ReadPilotAdmission(r)
	if err != nil || !admitted[row.ItemID] {
		return "", err
	}
	rung, err := internalplanner.ReadPilotRung(r, row)
	if err != nil {
		return "", err
	}
	if !pilotDesignDecision(d) {
		if rung.EpisodeID != "" && (rung.Next == "" || rung.Next == "design" || (rung.Next == "tricky" && d.Seat == "build")) {
			return "pilot-rung-changed", nil
		}
		return "", nil
	}
	if d.RunRequest == nil || rung.Next != "design" || rung.ForcedRun != "" {
		return internalplanner.PilotRungSpent, nil
	}
	res, err := tx.Exec(`UPDATE pilot_rung_episodes SET next_seat='',forced_run=? WHERE episode_id=? AND next_seat='design' AND forced_run=''`, d.RunRequest.RunID, rung.EpisodeID)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return internalplanner.PilotRungSpent, nil
	}
	return "", err
}

type pilotForcedMove struct {
	id, outcome string
	resumed     bool
}

// On a backend failover the node's run gets a new suffix, not a new design move.
func readPilotForcedMove(r *store.Reader, d Decision) (pilotForcedMove, error) {
	rows, err := r.Query(`SELECT episode_id,forced_run,spike_resume_run,forced_outcome FROM pilot_rung_episodes WHERE item_id=? AND forced_run!=''`, d.ItemID)
	if err != nil {
		return pilotForcedMove{}, err
	}
	defer rows.Close()
	base, turn, _ := drainmodel.SplitRunID(d.RunRequest.RunID)
	for rows.Next() {
		var move pilotForcedMove
		var original, resume string
		if err := rows.Scan(&move.id, &original, &resume, &move.outcome); err != nil {
			return move, err
		}
		originalBase, originalTurn, _ := drainmodel.SplitRunID(original)
		if drainmodel.BoundRunIDBase(base) != drainmodel.BoundRunIDBase(originalBase) || turn < originalTurn {
			continue
		}
		if resume != "" {
			_, resumeTurn, _ := drainmodel.SplitRunID(resume)
			move.resumed = turn >= resumeTurn
		}
		return move, nil
	}
	if err := rows.Err(); err != nil {
		return pilotForcedMove{}, err
	}
	return pilotForcedMove{}, fmt.Errorf("run %s is not bound to a forced design move", d.RunRequest.RunID)
}

func (l *Loop) finishPilotDesign(ctx context.Context, tx *store.Tx, d Decision, report, head string, clean bool, at time.Time) error {
	move, err := readPilotForcedMove(tx.Reader(), d)
	if err != nil {
		return err
	}
	id, runID := move.id, d.RunRequest.RunID
	if (!move.resumed && move.outcome != "") || (move.resumed && move.outcome != "spike-returned") {
		return nil
	}

	disposition := "exhausted"
	question := ""
	if clean {
		var split, owner string
		statements := 0
		for _, line := range strings.Split(report, "\n") {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), "SPLIT:"); ok {
				split = strings.TrimSpace(value)
				statements++
			}
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), "OWNER_QUESTION:"); ok {
				owner = strings.TrimSpace(value)
				statements++
			}
		}
		if statements == 1 && split != "" {
			statement, parseErr := parseSplitStatement([]byte(split))
			if parseErr == nil {
				if _, err := tx.Exec(`SAVEPOINT pilot_split`); err != nil {
					return err
				}
				_, splitErr := item.FileSplit(ctx, tx, d.ItemID, statement, at)
				if splitErr != nil {
					if _, err := tx.Exec(`ROLLBACK TO pilot_split`); err != nil {
						return err
					}
				} else {
					disposition = "split"
				}
				if _, err := tx.Exec(`RELEASE pilot_split`); err != nil {
					return err
				}
			}
		} else if statements == 1 && owner != "" {
			var requested struct {
				Question string   `json:"question"`
				Choices  []string `json:"choices"`
				Evidence string   `json:"evidence"`
			}
			if err := decodeSpikeJSON([]byte(owner), &requested); err == nil && strings.TrimSpace(requested.Question) != "" && strings.TrimSpace(requested.Evidence) != "" && len(requested.Choices) >= 2 && !slices.ContainsFunc(requested.Choices, func(choice string) bool { return strings.TrimSpace(choice) == "" }) {
				disposition = "owner-question"
				question = fmt.Sprintf("%s Choices: %s. Evidence: %s", requested.Question, strings.Join(requested.Choices, "; "), requested.Evidence)
			}
		}
	}
	if disposition == "exhausted" {
		question = "Authorize a narrower split with explicit proof, or close this work. The forced designer returned no admissible split, named spike, or owner disposition."
	}
	if _, err := tx.Exec(`UPDATE pilot_rung_episodes SET forced_outcome=? WHERE episode_id=?`, disposition, id); err != nil {
		return err
	}
	if disposition == "split" {
		_, err := tx.Exec(`UPDATE pilot_broken_facts SET released=1 WHERE item_id=? AND released=0`, d.ItemID)
		return err
	}
	if disposition == "exhausted" {
		if _, err := l.recordPilotBroken(tx, id, d.ItemID, "ladder-exhausted", true, 0, at); err != nil {
			return err
		}
	}
	if err := l.recordPilotConsultation(tx, id, d.ItemID, disposition, question, at); err != nil {
		return err
	}
	return publishPilotRecoveryOwnerQuestion(tx, d.ItemID, id, runID, head, question, at)
}

// A cord publishes a ranked waiting observation, not a second item conflict.
// Acknowledging its notification therefore cannot release the underlying fact.
func (l *Loop) publishPilotPressure(tx *store.Tx, factID, itemID string, p pilotfaults.PilotPressure, at time.Time) error {
	id := "pressure:" + factID
	action := "Authorize an admissible split, restore qualifying repair capacity, or explicitly close the affected work. " + p.String()
	if _, err := tx.Exec(`INSERT INTO recovery_episodes(episode_id,root_id,item_id,slot,cause,state,outcome,reentry_evidence,created_at,updated_at,consumed_at)
 VALUES(?,?,?,'pilot-pressure','pilot-line-stop','settled','owner-publication',?,?,?,?)`, id, itemID, itemID, action, at.UnixMilli(), at.UnixMilli(), at.UnixMilli()); err != nil {
		return err
	}
	if err := l.recordPilotConsultation(tx, id, itemID, "owner-publication", action, at); err != nil {
		return err
	}
	return recordOwnerObligation(tx, id, item.Conflict{ItemID: itemID, ConflictID: id, QuestionRef: "tillr-view waiting (pilot rank pressure)"}, true, at)
}

func (l *Loop) recordPilotConsultation(tx *store.Tx, id, itemID, outcome, evidence string, at time.Time) error {
	decision := Policy{}.DecideConsultation(false)
	if p := l.currentPolicy(); p != nil {
		decision = p.DecideConsultation(false)
	}
	return appendEffectOn(tx, recoveryEpisodeKind, "recovery-episode", id, struct {
		Episode      string                              `json:"episode_id"`
		ItemID       string                              `json:"item_id"`
		Outcome      string                              `json:"outcome"`
		Evidence     string                              `json:"evidence"`
		Consultation internalpolicy.ConsultationDecision `json:"consultation"`
	}{id, itemID, outcome, evidence, decision}, at)
}

func (l *Loop) settleDesignSpikeRequest(ctx context.Context, d Decision, rec run.Record, log, base, head, nodeBase, dirty string, offered bool) (bool, error) {
	if req, found, err := parseSpikeRequest(log); found {
		if pilotDesignDecision(d) {
			answers := 0
			for _, line := range strings.Split(log, "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "SPLIT:") || strings.HasPrefix(line, "OWNER_QUESTION:") || strings.HasPrefix(line, "SPIKE_REQUEST:") {
					answers++
				}
			}
			if answers != 1 {
				return false, fmt.Errorf("the forced designer must return exactly one disposition")
			}
		}

		var childStage WorkflowStage
		if err == nil {
			childStage, err = req.stage()
		}
		if err == nil {
			err = l.currentPolicy().CheckSeatFit("spike", childStage.Access, 1, req.Paths, childStage.SeatFit)
		}
		if err == nil && (l.nonLanding || head != nodeBase || head != l.laneBase(d.LaneID) || strings.TrimSpace(dirty) != "" || offered || strings.HasSuffix(rec.RunID, "-"+spikeRestart)) {
			err = fmt.Errorf("spike request requires a clean designer report and cannot repeat the same wait")
		}
		if err == nil {
			if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, "designer is waiting on a spike"); stop != "" {
				return true, retainedAfter(d.LaneID, stop)
			}
			d.FreshNodeStage = true
			return true, l.recordWorkflowRestartWith(ctx, d, base, rec, spikeRestart, "designer is waiting on a spike", true, func(tx *store.Tx) error {
				return admitSpike(ctx, tx, d, req, childStage, l.cfg.Now().UTC())
			})
		}
		return false, err
	}
	return false, nil
}
