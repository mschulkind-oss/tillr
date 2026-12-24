package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/patchmoves"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// A local pre-push rejection emits no status for the ref, just like a transport
// failure. Consult the store, not the hook's human-readable output, for the hold.
func (l *Loop) classifyPushFailure(ctx context.Context, failure error) (string, *pushStateError) {
	if failure == nil {
		return pushKindFailed, nil
	}
	if detail := gitBrokerLaunchDiagnostic(failure.Error(), l.cfg.ChildEnv); detail != failure.Error() {
		return pushKindFailed, &pushStateError{Kind: pushKindFailed, Detail: detail, Escalated: "operator"}
	}
	var state *pushStateError
	if errors.As(failure, &state) {
		if state.Kind == pushKindFailed && state.NoRefLine && l.patchMoveHeld(ctx) {
			return pushKindPatchMoveHeld, state
		}
		if state.Kind == pushKindFailed && isNFFPushOutput(failure.Error()) {
			return pushKindNFF, nffDetail(state.Detail)
		}
		return state.Kind, state
	}
	var refused *refusedPushError
	if errors.As(failure, &refused) || isNFFPushOutput(failure.Error()) {
		return pushKindNFF, nffDetail(failure.Error())
	}
	return pushKindFailed, nil
}

// gitBrokerLaunchDiagnostic makes a missing broker configuration visible when
// raw SSH reports a host-key failure. It reports only configuration presence,
// never credential or Git configuration values.
func gitBrokerLaunchDiagnostic(detail string, extraEnv []string) string {
	lower := strings.ToLower(detail)
	if !strings.Contains(lower, "host key verification failed") &&
		!strings.Contains(lower, "no matching host key type found") &&
		!strings.Contains(lower, "no ed25519 host key is known") {
		return detail
	}
	count := "unset"
	for _, entry := range subprocenv.Git(nil, "").WithMergeRaw(extraEnv...).Build() {
		if value, ok := strings.CutPrefix(entry, "GIT_CONFIG_COUNT="); ok && value != "" && value != "0" {
			count = value
			break
		}
	}
	status := "GIT_CONFIG_COUNT is unset"
	if count != "unset" {
		status = "GIT_CONFIG_COUNT=" + count
	}
	return detail + "\ngit-broker launch-env diagnostic: " + status + "; Git reached raw SSH. For a broker-routed remote this is a launch-environment mismatch. Restart the drain from the launch environment where broker-backed Git succeeds, and verify its inherited PATH plus GIT_CONFIG_COUNT/GIT_CONFIG_KEY_*/GIT_CONFIG_VALUE_* entries. Do not disable SSH host-key checking."
}

func (l *Loop) patchMoveHeld(ctx context.Context) bool {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false
	}
	defer s.Close()
	var held bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		holds, err := patchmoves.Pending(r)
		held = len(holds) > 0
		return err
	})
	return err == nil && held
}

// greenProofHold reads replay facts independently of later push outcomes. Only
// tips still on main and not contained in the selected green commit can hold it.
func (l *Loop) greenProofHold(ctx context.Context, remote, ref, green string) (string, error) {
	root := l.cfg.Root
	trunkRef := l.trunkRef()
	main := optionalCommit(ctx, root, "refs/heads/"+trunkRef)
	if main == "" {
		return "", fmt.Errorf("cannot resolve %s for the proof hold", trunkRef)
	}
	if main == green {
		return "", nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var tips []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT json_extract(payload,'$.rebased_tip') AS tip FROM events
 WHERE kind=? AND json_extract(payload,'$.action')='push' AND json_extract(payload,'$.what')=?
 AND json_extract(payload,'$.remote')=? AND json_extract(payload,'$.ref')=?
 AND json_extract(payload,'$.kind')=? AND json_extract(payload,'$.rebased_tip')<>''
 GROUP BY tip ORDER BY max(seq) DESC`, postLandingKind, settings.PushAfterPostGate, remote, ref, pushKindProving)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var tip string
			if err := rows.Scan(&tip); err != nil {
				return err
			}
			tips = append(tips, tip)
		}
		return rows.Err()
	})
	if err != nil || len(tips) == 0 {
		return "", err
	}
	// Intersect the recorded tips with the unproved range in one Git call.
	out, err := rawGit(ctx, root, nil, "rev-list", green+".."+main, "--")
	if err != nil {
		return "", err
	}
	unproved := make(map[string]bool)
	for _, sha := range strings.Fields(out) {
		unproved[sha] = true
	}
	for _, tip := range tips {
		if unproved[tip] {
			return tip, nil
		}
	}
	return "", nil
}

// rollAfterRemoteSync checks the imported range, not the replayed local commit.
func (l *Loop) rollAfterRemoteSync(ctx context.Context, res healResult) {
	changed, err := actionCommand(ctx, l.cfg.Root, "git", "diff", "--name-only", "--no-renames", "-z", res.Base, res.RemoteTip, "--")
	if err != nil {
		l.reportRollFailure(res.NewTip, "", err)
		l.recordAction(ctx, "roll", res.NewTip, err)
		return
	}
	l.rollChanged(ctx, l.postLandingSettings().Roll, changed, res.NewTip)
}

// Always persist the range: even if the replay carried green, PushOnce may
// exit before an asynchronous roll could run. The loop owns deployment.
func (l *Loop) maybeRollAfterRemoteSync(ctx context.Context, res healResult) {
	if l.postLandingSettings().Roll.Command == "" || res.Base == "" || res.RemoteTip == "" || res.Base == res.RemoteTip {
		return
	}
	err := l.writeRemoteSync(ctx, func(tx *store.Tx) error {
		return appendEffectOn(tx, remoteRollPending, "trunk", res.RemoteTip, remoteRollRange{Base: res.Base}, l.cfg.Now().UTC())
	})
	l.reportRollFailure(res.NewTip, "remote sync", err)
}

func (l *Loop) writeRemoteSync(ctx context.Context, write func(*store.Tx) error) error {
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, write)
}

func (l *Loop) flushPendingRemoteRoll(ctx context.Context, green string) {
	if green == "" || l.cfg.Store == "" || l.postLandingSettings().Roll.Command == "" {
		return
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		l.reportRollFailure(green, "remote sync", err)
		return
	}
	type pendingRange struct {
		seq       int64
		remoteTip string
		remoteRollRange
	}
	var pending []pendingRange
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT e.seq, e.object_id, e.payload FROM events e
 WHERE e.kind=? AND e.object_type='trunk' AND NOT EXISTS (SELECT 1 FROM events newer
 WHERE newer.kind IN (?, ?) AND newer.object_type=e.object_type AND newer.object_id=e.object_id AND newer.seq>e.seq)
 ORDER BY e.seq`, remoteRollPending, remoteRollPending, remoteRollClaimed)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p pendingRange
			var raw string
			if err := rows.Scan(&p.seq, &p.remoteTip, &raw); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(raw), &p.remoteRollRange); err != nil {
				return err
			}
			pending = append(pending, p)
		}
		return rows.Err()
	})
	s.Close()
	if err != nil {
		l.reportRollFailure(green, "remote sync", err)
		return
	}
	for _, p := range pending {
		if ok, err := trunkAncestor(ctx, l.cfg.Root, p.remoteTip, green); err != nil || !ok {
			continue
		}
		// A replacement loop must not claim a range already taken since the read.
		claimed := false
		err := l.writeRemoteSync(ctx, func(tx *store.Tx) error {
			var seq int64
			err := tx.QueryRow(`SELECT seq FROM events WHERE kind IN (?, ?) AND object_type='trunk' AND object_id=? ORDER BY seq DESC LIMIT 1`,
				remoteRollPending, remoteRollClaimed, p.remoteTip).Scan(&seq)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil || seq != p.seq {
				return err
			}
			claimed = true
			return appendEffectOn(tx, remoteRollClaimed, "trunk", p.remoteTip, p.remoteRollRange, l.cfg.Now().UTC())
		})
		if err != nil {
			l.reportRollFailure(green, "remote sync", err)
		} else if claimed {
			l.rollAfterRemoteSync(ctx, healResult{Base: p.Base, RemoteTip: p.remoteTip, NewTip: green})
		}
	}
}

func (l *Loop) recordPushState(ctx context.Context, what, tip, kind string, state *pushStateError, failure error) (PushOutcome, error) {
	out := PushOutcome{Action: "push", What: what, Kind: kind, Tip: tip, OK: kind == pushKindOK}
	if state != nil && state.Detail != "" {
		out.Detail = state.Detail
	} else if failure != nil {
		out.Detail = failure.Error()
	}
	payload := map[string]any{"action": out.Action, "what": out.What, "detail": out.Detail, "kind": out.Kind}
	root := l.cfg.Root
	if remote, ref, err := pushDestination(ctx, root, l.postLandingSettings().Push); err == nil {
		payload["remote"], payload["ref"] = remote, ref
		remoteTip := priorPublished(ctx, root, remote, ref)
		if state != nil && state.RemoteTip != "" {
			remoteTip = state.RemoteTip
			payload["previous_remote_tip"] = state.PreviousTip
		}
		if remoteTip != "" {
			payload["remote_tip"] = remoteTip
		}
		g, m := pushCounts(ctx, root, remoteTip)
		if g >= 0 {
			payload["unpublished_green_count"] = g
		}
		if m >= 0 {
			payload["unpublished_main_count"] = m
		}
	}
	if state != nil {
		out.Mover = state.Escalated
		if state.ResetTarget != "" {
			payload["reset_target"] = state.ResetTarget
		}
		if state.RebasedTip != "" {
			payload["rebased_tip"] = state.RebasedTip
			if kind == pushKindProving {
				out.Mover = strings.TrimPrefix(awaitingRebasedProof(state.RebasedTip), "mover: ")
			}
		}
	}
	if out.Mover != "" {
		payload["escalated_mover"] = out.Mover
	}
	if kind != pushKindOK {
		since := l.lastPushSince(ctx)
		if since == "" {
			now := l.cfg.Now
			if now == nil {
				now = time.Now
			}
			since = now().UTC().Format(time.RFC3339)
		}
		payload["since_ts"] = since
	}
	if err := l.appendPostLanding(ctx, "push", tip, payload, failure); err != nil {
		return PushOutcome{}, fmt.Errorf("recording push outcome: %w", err)
	}
	if !out.OK {
		return out, Externalf("%s", out.Detail)
	}
	return out, nil
}

func (l *Loop) lastPushRecord(ctx context.Context) pushRecord {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return pushRecord{}
	}
	defer s.Close()
	var raw []byte
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? AND json_extract(payload,'$.action')='push' ORDER BY seq DESC LIMIT 1`, postLandingKind).Scan(&raw)
	})
	var prev pushRecord
	if err != nil || json.Unmarshal(raw, &prev) != nil {
		return pushRecord{}
	}
	return prev
}

func (l *Loop) lastPushSince(ctx context.Context) string {
	prev := l.lastPushRecord(ctx)
	if prev.Kind == "" || prev.Kind == pushKindOK || prev.Kind == pushKindConflictCleared {
		return ""
	}
	return prev.Since
}

func (l *Loop) appendPostLanding(ctx context.Context, action, tip string, payload map[string]any, failure error) error {
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err == nil {
		defer s.Close()
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			body, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			_, err = tx.Append(event.Event{Kind: postLandingKind, ObjectType: "landing", ObjectID: &tip, Payload: body, At: time.Now().UTC()})
			return err
		})
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "post-landing %s at %s: recording outcome: %v (action failure: %v)\n", action, tip, err, failure)
	}
	return err
}
