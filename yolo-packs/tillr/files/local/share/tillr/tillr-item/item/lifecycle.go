package item

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr/handaction"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// Finding records the structured no_change investigation finding on an item.
type Finding struct {
	Cause         string `json:"cause"`
	Evidence      string `json:"evidence"`
	WhyNoChange   string `json:"why_no_change"`
	EvaluatedHead string `json:"evaluated_head"`
	WorkerRun     string `json:"worker_run"`
	JudgeRun      string `json:"judge_run,omitempty"`
}

// RecordFinding persists a validated no_change finding on an item before Close runs.
func RecordFinding(ctx context.Context, tx *store.Tx, id string, f Finding) error {
	f.Cause = strings.TrimSpace(f.Cause)
	f.Evidence = strings.TrimSpace(f.Evidence)
	f.WhyNoChange = strings.TrimSpace(f.WhyNoChange)
	f.EvaluatedHead = strings.TrimSpace(f.EvaluatedHead)
	f.WorkerRun = strings.TrimSpace(f.WorkerRun)
	f.JudgeRun = strings.TrimSpace(f.JudgeRun)
	if f.Cause == "" || f.Evidence == "" || f.WhyNoChange == "" || f.EvaluatedHead == "" || f.WorkerRun == "" {
		return Rejectionf("finding-invalid", id, "no_change finding requires non-empty cause, evidence, why_no_change, evaluated_head, and worker_run")
	}
	exists, err := itemExists(ctx, tx.Reader(), id)
	if err != nil {
		return err
	}
	if !exists {
		return Rejectionf("not-found", id, "no item %q in this store", id)
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return Internalf("encoding finding: %v", err)
	}
	if _, err := tx.Exec(`UPDATE items SET finding = ?, updated_at = ? WHERE item_id = ?`, string(raw), time.Now().UTC().UnixMilli(), id); err != nil {
		return Internalf("recording finding: %v", err)
	}
	return nil
}

// Close records why an item is no longer wanted and retains its prior disposition.
// The store write transaction serializes this decision with Land's final state check.
func Close(ctx context.Context, tx *store.Tx, id, reason, by string, at time.Time) (record.Envelope, error) {
	return CloseAs(ctx, tx, id, reason, by, at, 0)
}

// CloseAs is Close with the operator hand-action kind the caller states. Zero means the
// command stated none: an operator's close then records kind 2, and any other actor
// records no kind.
func CloseAs(ctx context.Context, tx *store.Tx, id, reason, by string, at time.Time, kind handaction.Kind) (record.Envelope, error) {
	if strings.TrimSpace(reason) == "" {
		return record.Envelope{}, Rejectionf("close-reason-missing", id, "tillr item close needs a non-empty --reason")
	}
	if strings.TrimSpace(by) == "" {
		return record.Envelope{}, Usagef("tillr item close needs --by <who>")
	}
	p, _, err := readStoredItem(tx.Reader(), id)
	if err != nil {
		return record.Envelope{}, err
	}
	if err := refuseClaimedLanding(tx.Reader(), id, "closed"); err != nil {
		return record.Envelope{}, err
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return record.Envelope{}, err
	}
	lc, ok := d.LifecycleFor(p.Kind)
	if !ok {
		return record.Envelope{}, Rejectionf("kind-unknown", id, "item %q has unknown kind %q for definition %q", id, p.Kind, d.Name)
	}
	if err := checkState(d, lc, id, lc.Closed); err != nil {
		return record.Envelope{}, err
	}
	if p.State == lc.Closed || frozenStates[p.State] || d.Name == definition.GitLeanName && !lc.Allows(p.State, lc.Closed) {
		return record.Envelope{}, Rejectionf("close-state-invalid", id, "item %q cannot be closed from %q", id, p.State)
	}
	if err := checkMove(d, lc, id, p.State, lc.Closed, MoveReceipt{Reason: reason, By: by}); err != nil {
		return record.Envelope{}, err
	}
	if p.Finding == nil && !IsDefectiveClose(lc.Closed, reason) && !IsResolvedElsewhereClose(lc.Closed, reason) {
		if err := refuseOpenDependents(tx.Reader(), d, id); err != nil {
			return record.Envelope{}, err
		}
	}
	p.ClosedFrom, p.State = p.State, lc.Closed
	p.CloseReason, p.ClosedBy, p.ClosedAt = reason, by, at.UTC().Format(time.RFC3339)
	if _, err := tx.Exec(`UPDATE items SET state = ?, close_reason = ?, closed_at = ?, closed_by = ?, closed_from = ?, updated_at = ? WHERE item_id = ?`, lc.Closed, reason, p.ClosedAt, by, p.ClosedFrom, at.UnixMilli(), id); err != nil {
		return record.Envelope{}, Internalf("closing item: %v", err)
	}
	if err := clearConditionWaitsOnTerminal(tx.Reader(), tx, id, at); err != nil {
		return record.Envelope{}, err
	}
	if err := clearActiveHoldsOnTerminal(tx.Reader(), tx, id, at); err != nil {
		return record.Envelope{}, err
	}
	if err := enqueueWontfixOnClose(tx, id, reason, at); err != nil {
		return record.Envelope{}, err
	}
	p.HandAction = int(handaction.For(by, kind, FinishHandAction(lc.Closed, MoveReceipt{})))
	env, err := recordLifecycle(tx, p, at, "close", reason, by)
	if err != nil {
		return record.Envelope{}, err
	}
	if err := releaseWaitersOnClose(ctx, tx, d, id, by, at); err != nil {
		return record.Envelope{}, err
	}
	return env, nil
}

// releaseWaitersOnClose clears any downstream blocked items whose waiting_on references
// item:<closedID> and returns them to their ready state (or not-started when that was
// their underlying state) when no other blockers remain.
func releaseWaitersOnClose(ctx context.Context, tx *store.Tx, d definition.Definition, closedID, by string, at time.Time) error {
	return releaseWaitersForBlocker(ctx, tx, d, closedID, by, fmt.Sprintf("blocker %s closed", closedID), at)
}

// releaseWaitersForBlocker clears any downstream blocked items whose waiting_on references
// item:<blockerID> and returns them to their ready state (or not-started when that was
// their underlying state) when no other blockers remain.
func releaseWaitersForBlocker(ctx context.Context, tx *store.Tx, d definition.Definition, blockerID, by, reason string, at time.Time) error {
	closedID := blockerID
	r := tx.Reader()
	hasWaiting, err := hasReaderColumn(r, "items", "waiting_on")
	if err != nil {
		return Internalf("checking items.waiting_on column: %v", err)
	}
	if !hasWaiting {
		return nil
	}
	hasKind, err := hasReaderColumn(r, "items", "kind")
	if err != nil {
		return Internalf("checking items.kind column: %v", err)
	}
	hasUnderlying, err := hasReaderColumn(r, "items", "underlying_state")
	if err != nil {
		return Internalf("checking items.underlying_state column: %v", err)
	}
	kindExpr := `''`
	if hasKind {
		kindExpr = `COALESCE(kind, '')`
	}
	underlyingExpr := `''`
	if hasUnderlying {
		underlyingExpr = `COALESCE(underlying_state, '')`
	}
	rows, err := r.Query(
		`SELECT item_id, state, `+kindExpr+`, waiting_on, `+underlyingExpr+`
		   FROM items
		  WHERE item_id != ? AND waiting_on != ''
		  ORDER BY item_id`,
		closedID,
	)
	if err != nil {
		return Internalf("reading items waiting on %q: %v", closedID, err)
	}
	type blockedWaiter struct {
		id         string
		state      string
		kind       string
		underlying string
	}
	waitTarget := "item:" + closedID
	aliases, err := fulfilledAliasesOf(r, closedID)
	if err != nil {
		return err
	}
	var waiters []blockedWaiter
	for rows.Next() {
		var bw blockedWaiter
		var waitingRaw string
		if err := rows.Scan(&bw.id, &bw.state, &bw.kind, &waitingRaw, &bw.underlying); err != nil {
			rows.Close()
			return Internalf("scanning item waiting on %q: %v", closedID, err)
		}
		depLC, ok := d.LifecycleFor(bw.kind)
		if !ok || bw.state != depLC.Blocked {
			continue
		}
		var w WaitingOn
		if json.Unmarshal([]byte(waitingRaw), &w) != nil {
			continue
		}
		if waitedOn, isItem := strings.CutPrefix(w.Waiter, "item:"); w.Waiter != waitTarget && !(isItem && aliases[waitedOn]) {
			continue
		}
		waiters = append(waiters, bw)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Internalf("iterating items waiting on %q: %v", closedID, err)
	}
	rows.Close()
	if len(waiters) == 0 {
		return nil
	}

	waiterIDs := make([]string, 0, len(waiters))
	for _, bw := range waiters {
		waiterIDs = append(waiterIDs, bw.id)
	}
	conflicts, err := ReadConflictsForItems(r, waiterIDs)
	if err != nil {
		return Internalf("reading conflicts while releasing waiters of %q: %v", closedID, err)
	}
	for _, bw := range waiters {
		depLC, ok := d.LifecycleFor(bw.kind)
		if !ok {
			continue
		}
		if c, hasConflict := conflicts[bw.id]; hasConflict && c.Status == "owner" && c.DesignRunID != "" && c.TriageVersion == "" {
			continue
		}
		otherBlocked, err := hasOtherOpenBlockers(tx.Reader(), d, bw.id, closedID)
		if err != nil {
			return err
		}
		if otherBlocked {
			continue
		}
		targetState := depLC.Ready
		if d.Name == definition.GitLeanName && bw.underlying == "not-started" {
			targetState = "not-started"
		}
		if !depLC.Allows(bw.state, targetState) {
			continue
		}
		if _, err := SetStateWithReceipt(ctx, tx, bw.id, targetState, at, MoveReceipt{
			Reason:              reason,
			By:                  by,
			WaitReleasedBlocker: closedID,
		}); err != nil {
			return err
		}
		if hasEdges, err := hasReaderTable(tx.Reader(), "item_edges"); err == nil && hasEdges {
			if hasEdgeKind, err := hasReaderColumn(tx.Reader(), "item_edges", "kind"); err == nil && hasEdgeKind {
				if _, err := tx.Exec(`DELETE FROM item_edges WHERE item_id = ? AND blocked_by = ? AND kind = ?`, bw.id, closedID, EdgeKindAfter); err != nil {
					return Internalf("deleting after edge for %q -> %q: %v", bw.id, closedID, err)
				}
			}
		}
	}
	return nil
}

// fulfilledAliasesOf returns the ids of resolved-elsewhere items whose `item:` resolution
// chain reaches blockerID through items that fulfil their waits. A dependent waiting on one
// of these aliases is released when blockerID fulfils its wait.
func fulfilledAliasesOf(r *store.Reader, blockerID string) (map[string]bool, error) {
	aliases := map[string]bool{}
	frontier := []string{blockerID}
	for len(frontier) > 0 {
		target := frontier[0]
		frontier = frontier[1:]
		rows, err := r.Query(`SELECT item_id, COALESCE(resolves_via, '') FROM items WHERE state = 'resolved-elsewhere'`)
		if err != nil {
			return nil, Internalf("reading aliases of %q: %v", target, err)
		}
		var ids []string
		for rows.Next() {
			var id, via string
			if err := rows.Scan(&id, &via); err != nil {
				rows.Close()
				return nil, Internalf("scanning aliases of %q: %v", target, err)
			}
			if itemPointerTarget(via) == target {
				ids = append(ids, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, Internalf("iterating aliases of %q: %v", target, err)
		}
		for _, id := range ids {
			if id == blockerID || aliases[id] {
				continue
			}
			ok, err := fulfilsWait(r, id)
			if err != nil {
				return nil, err
			}
			if ok {
				aliases[id] = true
				frontier = append(frontier, id)
			}
		}
	}
	return aliases, nil
}

// itemPointerTarget returns the item id a resolves-via pointer names with `item:<id>`, read the
// same way fulfilsWaitChain reads it (surrounding and inner whitespace trimmed), or "".
func itemPointerTarget(resolvesVia string) string {
	kind, value, ok := strings.Cut(strings.TrimSpace(resolvesVia), ":")
	if !ok || kind != "item" {
		return ""
	}
	return strings.TrimSpace(value)
}

func hasOtherOpenBlockers(r *store.Reader, d definition.Definition, itemID, closedID string) (bool, error) {
	hasEdges, err := hasReaderTable(r, "item_edges")
	if err != nil {
		return false, Internalf("checking item_edges table: %v", err)
	}
	if !hasEdges {
		return false, nil
	}
	hasEdgeKind, err := hasReaderColumn(r, "item_edges", "kind")
	if err != nil {
		return false, Internalf("checking item_edges.kind column: %v", err)
	}
	hasItemKind, err := hasReaderColumn(r, "items", "kind")
	if err != nil {
		return false, Internalf("checking items.kind column: %v", err)
	}
	kindExpr := `''`
	if hasItemKind {
		kindExpr = `COALESCE(i.kind, '')`
	}
	query := `SELECT i.state, ` + kindExpr + ` FROM item_edges e JOIN items i ON i.item_id = e.blocked_by WHERE e.item_id = ? AND e.blocked_by != ?`
	if hasEdgeKind {
		query += ` AND COALESCE(NULLIF(e.kind, ''), '` + EdgeKindBlockedBy + `') = '` + EdgeKindBlockedBy + `'`
	}
	rows, err := r.Query(query, itemID, closedID)
	if err != nil {
		return false, Internalf("reading blockers of %q: %v", itemID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var state, kind string
		if err := rows.Scan(&state, &kind); err != nil {
			return false, Internalf("scanning blocker of %q: %v", itemID, err)
		}
		lc, ok := d.LifecycleFor(kind)
		if !ok || !lc.IsFinished(state) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, Internalf("iterating blockers of %q: %v", itemID, err)
	}
	return false, nil
}

// UnblockToReady transitions a blocked item back to its definition's ready state,
// releasing any prior blocked-run or owner-conflict gate so external replies can
// return the item to the queue.
func UnblockToReady(ctx context.Context, tx *store.Tx, itemID string, at time.Time) (record.Envelope, error) {
	p, _, err := readStoredItem(tx.Reader(), itemID)
	if err != nil {
		return record.Envelope{}, err
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return record.Envelope{}, err
	}
	lc, ok := d.LifecycleFor(p.Kind)
	if !ok {
		return record.Envelope{}, Rejectionf("kind-unknown", itemID, "item %q has unknown kind %q for definition %q", itemID, p.Kind, d.Name)
	}
	return SetStateWithReceipt(ctx, tx, itemID, lc.Ready, at, MoveReceipt{
		Reason:          "unblocked by external reply",
		By:              "tillr-bridge",
		conflictRelease: true,
	})
}

// refuseClaimedLanding refuses to finish an item a landing is publishing. The lander's
// first short write claims the landing (landing_claims, tools/tillr-land/land/schema.go)
// and its receipt write removes the claim; between them the trunk moves with no store write
// open, so this row, not the write lock, is what keeps an item from being closed under a
// landing that is about to put it on the trunk. The refusal names the run: once that
// landing records its receipt the claim is gone, and a landing killed mid-way is finished
// by its run's retry or, when its move never happened, cleared by the next landing.
func refuseClaimedLanding(r *store.Reader, id, to string) error {
	var hasClaims bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'landing_claims')`).Scan(&hasClaims); err != nil {
		return Internalf("checking landing claim schema: %v", err)
	}
	if !hasClaims {
		return nil
	}
	var run string
	err := r.QueryRow(`SELECT run_id FROM landing_claims WHERE item_id = ? ORDER BY run_id LIMIT 1`, id).Scan(&run)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return Internalf("reading landing claims: %v", err)
	}
	return Rejectionf("landing-in-progress", id, "item %q is being landed by run %s; it cannot be %s until that landing records its receipt", id, run, to)
}

func refuseOpenDependents(r *store.Reader, d definition.Definition, id string) error {
	var hasEdges bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'item_edges')`).Scan(&hasEdges); err != nil {
		return Internalf("checking item_edges schema: %v", err)
	}
	if !hasEdges {
		return nil
	}
	var hasKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_edges') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return Internalf("checking edge kind metadata: %v", err)
	}
	var hasItemKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind')`).Scan(&hasItemKind); err != nil {
		return Internalf("checking item kind metadata: %v", err)
	}
	kindExpr := `''`
	if hasItemKind {
		kindExpr = `COALESCE(i.kind, '')`
	}
	query := `SELECT e.item_id, i.state, ` + kindExpr + ` FROM item_edges e JOIN items i ON i.item_id = e.item_id WHERE e.blocked_by = ? ORDER BY e.item_id`
	if hasKind {
		query = `SELECT e.item_id, i.state, ` + kindExpr + ` FROM item_edges e JOIN items i ON i.item_id = e.item_id WHERE e.blocked_by = ? AND COALESCE(NULLIF(e.kind, ''), '` + EdgeKindBlockedBy + `') = '` + EdgeKindBlockedBy + `' ORDER BY e.item_id`
	}
	rows, err := r.Query(query, id)
	if err != nil {
		return Internalf("reading dependents of %q: %v", id, err)
	}
	defer rows.Close()
	var openDeps []string
	for rows.Next() {
		var depID, state, depKind string
		if err := rows.Scan(&depID, &state, &depKind); err != nil {
			return Internalf("scanning dependent of %q: %v", id, err)
		}
		depLC, ok := d.LifecycleFor(depKind)
		if !ok || !depLC.IsFinished(state) {
			openDeps = append(openDeps, depID)
		}
	}
	if err := rows.Err(); err != nil {
		return Internalf("reading dependents of %q: %v", id, err)
	}
	if len(openDeps) > 0 {
		return Rejectionf("close-has-open-dependents", id, "item %q cannot be closed while open dependents still depend on it (%s); confront them immediately: close them, remove the dependency, or reparent them; if %q was resolved elsewhere, record it with `tillr item state --item %s --state resolved-elsewhere --resolves-via <commit:<sha>|doc:<path>|item:<id>>` instead", id, strings.Join(openDeps, ", "), id, id)
	}
	return nil
}

// Reopen restores the saved disposition, including blocked metadata left intact by Close.
func Reopen(ctx context.Context, tx *store.Tx, id, reason, by string, at time.Time) (record.Envelope, error) {
	if strings.TrimSpace(reason) == "" {
		return record.Envelope{}, Rejectionf("reopen-reason-missing", id, "tillr item reopen needs a non-empty --reason")
	}
	if strings.TrimSpace(by) == "" {
		return record.Envelope{}, Usagef("tillr item reopen needs --by <who>")
	}
	p, _, err := readStoredItem(tx.Reader(), id)
	if err != nil {
		return record.Envelope{}, err
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return record.Envelope{}, err
	}
	lc, ok := d.LifecycleFor(p.Kind)
	if !ok {
		return record.Envelope{}, Rejectionf("kind-unknown", id, "item %q has unknown kind %q for definition %q", id, p.Kind, d.Name)
	}
	if p.State != lc.Closed {
		return record.Envelope{}, Rejectionf("item-not-closed", id, "item %q is %q, not closed", id, p.State)
	}
	if !lc.HasState(p.ClosedFrom) || frozenStates[p.ClosedFrom] || d.Name == definition.GitLeanName && !lc.Allows(p.State, p.ClosedFrom) {
		return record.Envelope{}, Rejectionf("closed-from-missing", id, "item %q has no valid closed_from state to restore", id)
	}
	if err := checkMove(d, lc, id, p.State, p.ClosedFrom, MoveReceipt{Reason: reason, By: by}); err != nil {
		return record.Envelope{}, err
	}
	p.State = p.ClosedFrom
	p.Finding = nil
	if _, err := tx.Exec(`UPDATE items SET state = ?, finding = '', updated_at = ? WHERE item_id = ?`, p.State, at.UnixMilli(), id); err != nil {
		return record.Envelope{}, Internalf("reopening item: %v", err)
	}
	return recordLifecycle(tx, p, at, "reopen", reason, by)
}

// SetClass switches a non-terminal item between ordinary and express lanes in place,
// preserving its ID, rank, attempt history, criteria, and dependencies, and records an
// item.update event carrying the actor and reason.
func SetClass(ctx context.Context, tx *store.Tx, id string, express bool, why, by string, at time.Time) (record.Envelope, error) {
	if strings.TrimSpace(id) == "" {
		return record.Envelope{}, Usagef("tillr item class needs an item id")
	}
	if strings.TrimSpace(why) == "" {
		return record.Envelope{}, Usagef("tillr item class needs a non-empty --why <text>")
	}
	if strings.TrimSpace(by) == "" {
		return record.Envelope{}, Usagef("tillr item class needs --by <who>")
	}
	p, storedAt, err := readStoredItem(tx.Reader(), id)
	if err != nil {
		return record.Envelope{}, err
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return record.Envelope{}, err
	}
	lc, ok := d.LifecycleFor(p.Kind)
	if !ok {
		return record.Envelope{}, Rejectionf("kind-unknown", id, "item %q has unknown kind %q for definition %q", id, p.Kind, d.Name)
	}
	if lc.IsFinished(p.State) || p.State == lc.Closed || p.State == "abandoned" || p.State == "deleted" {
		return record.Envelope{}, Rejectionf("state-terminal", id, "item %q is %q; terminal items cannot change lane class", id, p.State)
	}
	if p.Express == express {
		return envelopeOf(RecordKind, "item-"+id, storedAt, p)
	}
	if _, err := tx.Exec(`UPDATE items SET express = ?, updated_at = ? WHERE item_id = ?`, express, at.UnixMilli(), id); err != nil {
		return record.Envelope{}, Internalf("updating item class: %v", err)
	}
	p.Express = express
	return recordLifecycle(tx, p, at, "class", why, by)
}

func terminalRejection(id, state string) error {
	return Rejectionf("state-terminal", id, "item %q is %q; raw writes cannot change a finished item", id, state)
}

func lifecycleEvent(p itemPayload, action, reason, by string) any {
	return struct {
		itemPayload
		Action string `json:"lifecycle_action"`
		Reason string `json:"lifecycle_reason"`
		By     string `json:"lifecycle_by"`
	}{p, action, reason, by}
}

func recordLifecycle(tx *store.Tx, p itemPayload, at time.Time, action, reason, by string) (record.Envelope, error) {
	p.UpdatedAt = at.UTC().Format(time.RFC3339)
	// The event preserves the reopen reason and actor without turning them into current
	// disposition fields. The ordinary item fields remain readable by existing consumers.
	body, err := marshalItemUpdatePayload(lifecycleEvent(p, action, reason, by))
	if err != nil {
		return record.Envelope{}, Internalf("encoding lifecycle event: %v", err)
	}
	seq, err := tx.Append(event.Event{Kind: UpdateKind, ObjectType: "item", ObjectID: &p.ItemID, Payload: body, At: at})
	if err != nil {
		return record.Envelope{}, Internalf("appending lifecycle event: %v", err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, p.ItemID); err != nil {
		return record.Envelope{}, Internalf("recording lifecycle sequence: %v", err)
	}
	p.EventSeq = seq
	return envelopeOf(RecordKind, "item-"+p.ItemID, at, p)
}

type ticketInboundLink struct {
	linkID     string
	bridgeName string
	externalID string
	replyToID  string
}

func activeTicketInboundLinks(r *store.Reader, itemID string) ([]ticketInboundLink, error) {
	okLinks, err := tableExists(r, "external_ticket_links")
	if err != nil || !okLinks {
		return nil, err
	}
	okOutbox, err := tableExists(r, "external_ticket_outbox")
	if err != nil || !okOutbox {
		return nil, err
	}
	rows, err := r.Query(`
		SELECT link_id, bridge_name, external_id, reply_to_id
		FROM external_ticket_links
		WHERE item_id = ? AND direction = 'inbound' AND active = 1
		ORDER BY created_at ASC, link_id ASC`,
		itemID,
	)
	if err != nil {
		return nil, Internalf("reading external ticket links for %s: %v", itemID, err)
	}
	var links []ticketInboundLink
	for rows.Next() {
		var l ticketInboundLink
		if err := rows.Scan(&l.linkID, &l.bridgeName, &l.externalID, &l.replyToID); err != nil {
			rows.Close()
			return nil, Internalf("scanning external ticket link for %s: %v", itemID, err)
		}
		links = append(links, l)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, Internalf("iterating external ticket links for %s: %v", itemID, err)
	}
	rows.Close()
	return links, nil
}

func insertTicketOutboxUpdate(tx *store.Tx, l ticketInboundLink, itemID string, payloadMap map[string]any, idemKey string, at time.Time) error {
	payloadJSON, err := json.Marshal(payloadMap)
	if err != nil {
		return Internalf("encoding outbox payload for %s: %v", itemID, err)
	}
	if _, err := tx.Exec(`
		INSERT INTO external_ticket_outbox (
			link_id, item_id, bridge_name, external_id, operation,
			payload_json, idempotency_key, state, attempts, next_attempt_at, last_error, created_at
		) VALUES (?, ?, ?, ?, 'update', ?, ?, 'pending', 0, 0, '', ?)
		ON CONFLICT(idempotency_key) DO NOTHING`,
		l.linkID, itemID, l.bridgeName, l.externalID, string(payloadJSON), idemKey, at.UTC().UnixMilli(),
	); err != nil {
		return Internalf("enqueuing outbox for %s: %v", itemID, err)
	}
	return nil
}

func enqueueWontfixOnClose(tx *store.Tx, itemID, reason string, at time.Time) error {
	links, err := activeTicketInboundLinks(tx.Reader(), itemID)
	if err != nil || len(links) == 0 {
		return err
	}
	comment := fmt.Sprintf("Closed in tillr without landing: %s", redactInternalIDs(strings.TrimSpace(reason)))
	for _, l := range links {
		idemKey := outboundKey("wontfix", l.bridgeName, l.externalID, l.linkID, strings.TrimSpace(reason))
		payloadMap := map[string]any{
			"external_id":     l.externalID,
			"status":          "wontfix",
			"comment":         comment,
			"tillr_item_id":   itemID,
			"idempotency_key": idemKey,
		}
		if l.replyToID != "" {
			payloadMap["reply_to_comment_id"] = l.replyToID
		}
		if err := insertTicketOutboxUpdate(tx, l, itemID, payloadMap, idemKey, at); err != nil {
			return err
		}
	}
	return nil
}

func enqueueResolvedOnLanded(tx *store.Tx, itemID string, at time.Time) error {
	r := tx.Reader()
	links, err := activeTicketInboundLinks(r, itemID)
	if err != nil || len(links) == 0 {
		return err
	}
	var trunkAfter string
	if okLandings, err := tableExists(r, "landings"); err != nil {
		return err
	} else if okLandings {
		err := r.QueryRow(
			`SELECT COALESCE(trunk_after, '') FROM landings WHERE item_id = ? AND result = 'landed' ORDER BY event_seq DESC LIMIT 1`,
			itemID,
		).Scan(&trunkAfter)
		if err != nil && err != sql.ErrNoRows {
			return Internalf("reading landing commit sha for %s: %v", itemID, err)
		}
	}
	if trunkAfter == "" {
		return Internalf("resolved transition for %s is missing-commit-sha", itemID)
	}
	idemSuffix := trunkAfter
	comment := "Landed on trunk."
	if trunkAfter != "" {
		comment = fmt.Sprintf("Landed on trunk in commit `%s`.", trunkAfter)
	}
	return enqueueResolvedRows(tx, itemID, links, trunkAfter, idemSuffix, comment, at)
}

// enqueueResolvedOnCommit enqueues the `resolved` outbox rows for an item that a
// `resolved-elsewhere` transition settled on external origin commit sha. The idempotency key
// is per (item, sha), so repeating the transition writes no second row.
func enqueueResolvedOnCommit(tx *store.Tx, itemID, sha string, at time.Time) error {
	links, err := activeTicketInboundLinks(tx.Reader(), itemID)
	if err != nil || len(links) == 0 {
		return err
	}
	comment := fmt.Sprintf("Landed on trunk in commit `%s` (external origin commit).", sha)
	return enqueueResolvedRows(tx, itemID, links, sha, sha, comment, at)
}

func enqueueResolvedRows(tx *store.Tx, itemID string, links []ticketInboundLink, sha, idemSuffix, comment string, at time.Time) error {
	for _, l := range links {
		idemKey := outboundKey("resolved", l.bridgeName, l.externalID, l.linkID, idemSuffix)
		payloadMap := map[string]any{
			"external_id":     l.externalID,
			"status":          "resolved",
			"comment":         comment,
			"tillr_item_id":   itemID,
			"idempotency_key": idemKey,
		}
		if sha != "" {
			payloadMap["commit_sha"] = sha
		}
		if l.replyToID != "" {
			payloadMap["reply_to_comment_id"] = l.replyToID
		}
		if err := insertTicketOutboxUpdate(tx, l, itemID, payloadMap, idemKey, at); err != nil {
			return err
		}
	}
	return nil
}
