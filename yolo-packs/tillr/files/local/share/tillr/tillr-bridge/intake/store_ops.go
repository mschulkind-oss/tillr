package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-item/item"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/drainstate"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const EventTicketIngested = "ticket.ingested"

func init() {
	if err := event.Register(EventTicketIngested, "bridge"); err != nil {
		panic(err)
	}
}

type cursorState struct {
	Cursor              string
	UpdatedAt           int64
	LastError           string
	ConsecutiveFailures int
}

func loadCursor(ctx context.Context, s *store.Store, bridgeName string) (cursorState, error) {
	var cs cursorState
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		row := r.QueryRow(
			`SELECT cursor, updated_at, last_error, consecutive_failures FROM external_ticket_cursors WHERE bridge_name = ?`,
			bridgeName,
		)
		if scanErr := row.Scan(&cs.Cursor, &cs.UpdatedAt, &cs.LastError, &cs.ConsecutiveFailures); scanErr != nil {
			if errors.Is(scanErr, sql.ErrNoRows) {
				return nil
			}
			return scanErr
		}
		return nil
	})
	return cs, err
}

func saveCursor(ctx context.Context, s *store.Store, bridgeName, cursor string, now int64) error {
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO external_ticket_cursors (bridge_name, cursor, updated_at, last_error, consecutive_failures)
			VALUES (?, ?, ?, '', 0)
			ON CONFLICT(bridge_name) DO UPDATE SET
				cursor = CASE WHEN excluded.cursor != '' THEN excluded.cursor ELSE external_ticket_cursors.cursor END,
				updated_at = excluded.updated_at,
				last_error = '',
				consecutive_failures = 0`,
			bridgeName, cursor, now,
		)
		return err
	})
}

func recordCursorError(ctx context.Context, s *store.Store, bridgeName, errMsg string, now int64) error {
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO external_ticket_cursors (bridge_name, cursor, updated_at, last_error, consecutive_failures)
			VALUES (?, '', ?, ?, 1)
			ON CONFLICT(bridge_name) DO UPDATE SET
				updated_at = excluded.updated_at,
				last_error = excluded.last_error,
				consecutive_failures = external_ticket_cursors.consecutive_failures + 1`,
			bridgeName, now, errMsg,
		)
		return err
	})
}

type activeInboundLink struct {
	LinkID         string
	ItemID         string
	ItemState      string
	ExternalStatus string
}

func findActiveInboundLink(r *store.Reader, bridgeName, externalID string) (activeInboundLink, bool, error) {
	var link activeInboundLink
	err := r.QueryRow(`
		SELECT l.link_id, l.item_id, i.state, l.external_status
		FROM external_ticket_links l
		JOIN items i ON i.item_id = l.item_id
		WHERE l.bridge_name = ? AND l.direction = 'inbound' AND l.external_id = ? AND l.active = 1
		LIMIT 1`,
		bridgeName, externalID,
	).Scan(&link.LinkID, &link.ItemID, &link.ItemState, &link.ExternalStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return activeInboundLink{}, false, nil
	}
	if err != nil {
		return activeInboundLink{}, false, err
	}
	return link, true, nil
}

func findBracketedOpenRequest(r *store.Reader, externalID string) (string, bool, error) {
	prefix := "[" + externalID + "]"
	rows, err := r.Query(`
		SELECT item_id FROM items
		WHERE (title = ? OR substr(title, 1, length(?)) = ?)
		  AND state NOT IN ('landed', 'resolved-elsewhere', 'closed', 'abandoned', 'deleted')
		ORDER BY item_id
		LIMIT 2`, prefix, prefix+" ", prefix+" ")
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	var itemIDs []string
	for rows.Next() {
		var itemID string
		if err := rows.Scan(&itemID); err != nil {
			return "", false, err
		}
		itemIDs = append(itemIDs, itemID)
	}
	if err := rows.Err(); err != nil {
		return "", false, err
	}
	switch len(itemIDs) {
	case 0:
		return "", false, nil
	case 1:
		return itemIDs[0], true, nil
	default:
		return "", false, fmt.Errorf("multiple open items have bracketed title prefix %q: %s", prefix, strings.Join(itemIDs, ", "))
	}
}

func lookupLandedSHA(r *store.Reader, itemID string) string {
	var sha string
	err := r.QueryRow(
		`SELECT trunk_after FROM landings WHERE item_id = ? AND result = 'landed' ORDER BY event_seq DESC LIMIT 1`,
		itemID,
	).Scan(&sha)
	if err != nil {
		return ""
	}
	return sha
}

func isUpstreamOpen(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "open", "reopened":
		return true
	default:
		return false
	}
}

type ticketOutcome struct {
	Created        bool
	Deduplicated   bool
	EchoSuppressed bool
	Reopened       bool
	Declined       bool
	ItemID         string
}

func (e *Engine) processTicketID(ctx context.Context, externalID, threadID, replyToID, eventCursor string) (ticketOutcome, error) {
	if externalID == "" {
		return ticketOutcome{}, nil
	}

	// Quick pre-check in ReadTx to avoid unnecessary `get` calls when an active
	// non-landed inbound link already exists, or to pass context.
	var preLink activeInboundLink
	var hasPreLink bool
	if err := e.store.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		preLink, hasPreLink, err = findActiveInboundLink(r, e.bridge.Name, externalID)
		return err
	}); err != nil {
		return ticketOutcome{}, err
	}
	if hasPreLink && preLink.ItemState != "landed" && preLink.ItemState != "blocked" && preLink.ExternalStatus != contract.StatusNeedsInfo {
		// Already linked to an active non-landed, non-blocked item; update cursor/timestamp only.
		nowUnix := e.now().UTC().UnixMilli()
		if err := e.store.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`UPDATE external_ticket_links SET last_seen_cursor = CASE WHEN ? != '' THEN ? ELSE last_seen_cursor END, updated_at = ? WHERE link_id = ?`,
				eventCursor, eventCursor, nowUnix, preLink.LinkID,
			)
			return err
		}); err != nil {
			return ticketOutcome{}, err
		}
		return ticketOutcome{Deduplicated: true, ItemID: preLink.ItemID}, nil
	}

	getRes, err := e.client.Get(ctx, contract.GetRequest{
		Config:          e.bridge.Config,
		ExternalID:      externalID,
		IncludeComments: true,
		ThreadID:        threadID,
	})
	if err != nil {
		return ticketOutcome{}, err
	}
	return e.ingestTicket(ctx, getRes.Ticket, getRes.Comments, threadID, replyToID, eventCursor)
}

func (e *Engine) ingestTicket(ctx context.Context, t contract.ExternalTicket, comments []contract.ExternalComment, threadID, replyToID, eventCursor string) (ticketOutcome, error) {
	// Self-actor echo suppression for brand-new tickets reported by our own actor.
	if e.bridge.Actor != "" && t.Reporter == e.bridge.Actor {
		return ticketOutcome{EchoSuppressed: true}, nil
	}

	if eventCursor == "" {
		eventCursor = t.Cursor
	}

	// Pre-read repository config and deny-list before opening the SQLite write transaction.
	cfg, err := settings.Read(e.repoRoot)
	if err != nil {
		return ticketOutcome{}, fmt.Errorf("intake: read settings: %w", err)
	}
	denyList, err := item.ReadDenyList(e.repoRoot)
	if err != nil {
		return ticketOutcome{}, fmt.Errorf("intake: read deny list: %w", err)
	}
	if err := item.RequestWorkflowCheck(e.repoRoot, item.SingleWorkerWorkflow); err != nil {
		return ticketOutcome{}, fmt.Errorf("intake: workflow check: %w", err)
	}

	// Check current link state before running any optional triage seat.
	var preLink activeInboundLink
	var hasPreLink bool
	var priorLandedSHA string
	if err := e.store.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		preLink, hasPreLink, err = findActiveInboundLink(r, e.bridge.Name, t.ExternalID)
		if err != nil {
			return err
		}
		if hasPreLink && preLink.ItemState == "landed" {
			priorLandedSHA = lookupLandedSHA(r, preLink.ItemID)
		}
		return nil
	}); err != nil {
		return ticketOutcome{}, err
	}

	if hasPreLink {
		if preLink.ItemState == "blocked" || preLink.ExternalStatus == contract.StatusNeedsInfo {
			return e.ingestNeedsInfoReply(ctx, preLink, t, comments, eventCursor, denyList)
		}
		if preLink.ItemState != "landed" || !isUpstreamOpen(t.Status) {
			nowUnix := e.now().UTC().UnixMilli()
			if err := e.store.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(
					`UPDATE external_ticket_links SET external_status = ?, last_seen_cursor = CASE WHEN ? != '' THEN ? ELSE last_seen_cursor END, updated_at = ? WHERE link_id = ?`,
					t.Status, eventCursor, eventCursor, nowUnix, preLink.LinkID,
				)
				return err
			}); err != nil {
				return ticketOutcome{}, err
			}
			return ticketOutcome{Deduplicated: true, ItemID: preLink.ItemID}, nil
		}
	} else if !isUpstreamOpen(t.Status) {
		// Unlinked ticket that is already closed/resolved upstream: do not file.
		return ticketOutcome{Deduplicated: true}, nil
	}

	door := ""
	execution := ""
	if len(cfg.Tickets.Routes) == 0 {
		// Compatibility migration path for repositories that have not declared the
		// strict policy yet. Configured repositories never authorize from labels/kinds.
		door = ResolveDoor(t, e.bridge.DefaultDoor)
	} else {
		mode, err := drainstate.ActiveMode(ctx, e.store.Path())
		if err != nil {
			return ticketOutcome{}, fmt.Errorf("intake: active drain mode: %w", err)
		}
		execution, err = ResolveExecution(cfg.Tickets.Routes, t, string(mode))
		if err != nil {
			return ticketOutcome{}, fmt.Errorf("intake: %w", err)
		}
		switch execution {
		case "immediate":
			door = DoorRequest
		case "roadmap":
			door = DoorIdea
		case "hold":
			door = DoorTriage
		case "disabled":
			return ticketOutcome{Declined: true}, nil
		}
	}
	title := SanitizeTitle(e.bridge.Name, t)
	var extraCriteria []string
	var triageDecision *TriageDecision

	if door == DoorTriage {
		if e.triage == nil {
			return ticketOutcome{}, fmt.Errorf("intake: bridge %q configured default_door=%q but no triage runner is available", e.bridge.Name, DoorTriage)
		}
		var dec TriageDecision
		if withCandidates, ok := e.triage.(TriageRunnerWithCandidates); ok {
			candidates, err := ReadTriageCandidates(ctx, e.store)
			if err != nil {
				return ticketOutcome{}, fmt.Errorf("intake: read triage candidates: %w", err)
			}
			dec, err = withCandidates.TriageWithCandidates(ctx, e.bridge.Name, t, comments, candidates)
		} else {
			dec, err = e.triage.Triage(ctx, e.bridge.Name, t, comments)
		}
		if err != nil {
			return ticketOutcome{}, fmt.Errorf("intake: triage %s:%s: %w", e.bridge.Name, t.ExternalID, err)
		}
		dec = normalizeTriageDecision(dec, execution)
		plan, err := PlanTriage(dec)
		if err != nil {
			return ticketOutcome{}, fmt.Errorf("intake: triage decision: %w", err)
		}
		triageDecision = &dec
		door = plan.Door
		if dec.Title != "" {
			title = SanitizeTitle(e.bridge.Name, contract.ExternalTicket{ExternalID: t.ExternalID, Title: dec.Title})
		}
		extraCriteria = dec.Criteria
		if !plan.CreatesItem {
			return settleNoItemTriage(ctx, e.store, e.bridge.Name, t, dec, e.now().UTC())
		}
	}

	var reopenedFromID string
	if hasPreLink && preLink.ItemState == "landed" && isUpstreamOpen(t.Status) {
		reopenedFromID = preLink.ItemID
	}

	words := ComposeWords(e.bridge.Name, t, comments, reopenedFromID, priorLandedSHA)
	hash, err := item.IdeaHash(words)
	if err != nil {
		return ticketOutcome{}, fmt.Errorf("intake: invalid words for %s:%s: %w", e.bridge.Name, t.ExternalID, err)
	}

	now := e.now().UTC()
	nowUnix := now.UnixMilli()
	actor := e.bridge.Actor
	if actor == "" {
		actor = "tillr-bridge"
	}
	intakeDir := filepath.Join(filepath.Dir(e.store.Path()), "intake")

	var out ticketOutcome
	err = e.store.WriteTx(ctx, func(tx *store.Tx) error {
		if triageDecision != nil {
			if err := insertTriageRoute(tx, e.bridge.Name, t.ExternalID, *triageDecision, now); err != nil {
				return err
			}
		}
		// Re-check Layer 1 inside the write transaction to prevent concurrent races.
		curLink, hasCurLink, err := findActiveInboundLink(tx.Reader(), e.bridge.Name, t.ExternalID)
		if err != nil {
			return err
		}
		if hasCurLink {
			if curLink.ItemState != "landed" || !isUpstreamOpen(t.Status) {
				if _, err := tx.Exec(
					`UPDATE external_ticket_links SET external_status = ?, last_seen_cursor = CASE WHEN ? != '' THEN ? ELSE last_seen_cursor END, updated_at = ? WHERE link_id = ?`,
					t.Status, eventCursor, eventCursor, nowUnix, curLink.LinkID,
				); err != nil {
					return err
				}
				out = ticketOutcome{Deduplicated: true, ItemID: curLink.ItemID}
				return nil
			}
			// Layer 3: deactivate prior landed link before creating follow-up item.
			if _, err := tx.Exec(
				`UPDATE external_ticket_links SET active = 0, updated_at = ? WHERE link_id = ?`,
				nowUnix, curLink.LinkID,
			); err != nil {
				return err
			}
			out.Reopened = true
		}

		var beforeItems int
		if err := tx.Reader().QueryRow(`SELECT count(*) FROM items`).Scan(&beforeItems); err != nil {
			return err
		}

		// Layer 2 & Item creation via the chosen door. A request title bracketed with
		// the external ID is an explicit cutover marker: attach it instead of filing a duplicate.
		itemID := ""
		deduplicated := false
		if door == DoorRequest {
			var found bool
			var err error
			itemID, found, err = findBracketedOpenRequest(tx.Reader(), t.ExternalID)
			if err != nil {
				return err
			}
			deduplicated = found
		}
		if itemID == "" {
			var env recordEnvelopeID
			switch door {
			case DoorRequest:
				filing := item.RequestFiling{
					Words:        words,
					Title:        title,
					Seat:         "build",
					IntakeSource: item.IntakeSourceRequest,
					Workflow:     item.SingleWorkerWorkflow,
					DenyList:     denyList,
					Criteria:     extraCriteria,
					FiledBy:      actor,
					DedupKey:     fmt.Sprintf("bridge:%s:%s", e.bridge.Name, t.ExternalID),
					Destination:  item.Destination{To: "last"},
					At:           now,
					By:           actor,
					Via:          "tillr-bridge",
				}
				rec, ferr := item.FileRequest(ctx, tx, filing)
				if ferr != nil {
					return ferr
				}
				env.ID = rec.ID
				env.Payload = rec.Payload
			case DoorIdea:
				rec, ierr := item.IdeaWithDenyList(ctx, tx, words, hash, intakeDir, cfg.Intake, denyList, item.Destination{To: "last"}, now, actor, "tillr-bridge")
				if ierr != nil {
					return ierr
				}
				env.ID = rec.ID
				env.Payload = rec.Payload
			default:
				return fmt.Errorf("intake: unsupported resolved door %q", door)
			}

			var afterItems int
			if err := tx.Reader().QueryRow(`SELECT count(*) FROM items`).Scan(&afterItems); err != nil {
				return err
			}

			var payload struct {
				ItemID       string `json:"item_id"`
				Deduplicated bool   `json:"deduplicated"`
			}
			if err := json.Unmarshal(env.Payload, &payload); err != nil {
				return fmt.Errorf("intake: decode %q result payload: %w", door, err)
			}
			itemID = payload.ItemID
			if itemID == "" {
				return fmt.Errorf("intake: door %q returned empty item_id", door)
			}
			deduplicated = payload.Deduplicated || afterItems <= beforeItems
		}

		// Check if this item was deduplicated by Layer 2 (dedup_key / words_hash) and already has a link.
		// A prior landed cycle deactivates its link; matching the same item again reuses and
		// reactivates that row so the external ticket keeps one active inbound lifecycle link.
		var existingLinkID string
		linkErr := tx.Reader().QueryRow(
			`SELECT link_id FROM external_ticket_links
			 WHERE bridge_name = ? AND external_id = ? AND direction = 'inbound' AND item_id = ?
			 ORDER BY active DESC, updated_at DESC, link_id
			 LIMIT 1`,
			e.bridge.Name, t.ExternalID, itemID,
		).Scan(&existingLinkID)
		if linkErr == nil {
			if _, err := tx.Exec(`
				UPDATE external_ticket_links
				SET active = 1,
					external_url = ?, external_project = ?, external_status = ?,
					thread_id = ?, reply_to_id = ?,
					last_seen_cursor = CASE WHEN ? != '' THEN ? ELSE last_seen_cursor END,
					updated_at = ?
				WHERE link_id = ?`,
				t.URL, t.Project, t.Status, threadID, replyToID,
				eventCursor, eventCursor, nowUnix, existingLinkID,
			); err != nil {
				return err
			}
			out = ticketOutcome{Deduplicated: true, ItemID: itemID}
			return nil
		}
		if !errors.Is(linkErr, sql.ErrNoRows) {
			return linkErr
		}

		linkID := fmt.Sprintf("lnk-%s-%s-%s", e.bridge.Name, t.ExternalID, itemID)
		if _, err := tx.Exec(`
			INSERT INTO external_ticket_links (
				link_id, item_id, bridge_name, direction, external_id,
				external_url, external_project, external_status,
				thread_id, reply_to_id, active, last_seen_cursor,
				created_at, updated_at
			) VALUES (?, ?, ?, 'inbound', ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
			linkID, itemID, e.bridge.Name, t.ExternalID,
			t.URL, t.Project, t.Status,
			threadID, replyToID, eventCursor,
			nowUnix, nowUnix,
		); err != nil {
			return fmt.Errorf("insert external_ticket_links: %w", err)
		}

		idemKey := outboundKey("triage", e.bridge.Name, t.ExternalID, linkID)
		triageRoute := TriageRouteInvestigation
		if door == DoorRequest {
			triageRoute = TriageRouteCanonicalBug
		}
		if triageDecision != nil {
			triageRoute = triageDecision.Route
		}
		outboxPayload, err := json.Marshal(contract.UpdateRequest{
			ExternalID:     t.ExternalID,
			Status:         contract.StatusTriaged,
			Comment:        fmt.Sprintf("Triaged into tillr (%s).", door),
			TillrItemID:    itemID,
			Route:          triageRoute,
			IdempotencyKey: idemKey,
		})
		if err != nil {
			return err
		}
		ingestedPayload, err := json.Marshal(map[string]string{"bridge": e.bridge.Name, "external_id": t.ExternalID, "link_id": linkID})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{Kind: EventTicketIngested, ObjectType: "external-ticket", ObjectID: &linkID, Payload: ingestedPayload, At: now}); err != nil {
			return fmt.Errorf("record ticket.ingested: %w", err)
		}
		if triageDecision != nil {
			if err := attachTriageRoute(tx, e.bridge.Name, t.ExternalID, linkID, itemID, now); err != nil {
				return fmt.Errorf("attach external_ticket_triage: %w", err)
			}
		}
		if _, err := tx.Exec(`
			INSERT INTO external_ticket_outbox (
				link_id, item_id, bridge_name, external_id, operation,
				payload_json, idempotency_key, state, attempts, next_attempt_at, last_error, created_at
			) VALUES (?, ?, ?, ?, 'update', ?, ?, 'pending', 0, 0, '', ?)
			ON CONFLICT(idempotency_key) DO NOTHING`,
			linkID, itemID, e.bridge.Name, t.ExternalID, string(outboxPayload), idemKey, nowUnix,
		); err != nil {
			return fmt.Errorf("enqueue triaged outbox: %w", err)
		}

		out.Created = !deduplicated
		out.Deduplicated = deduplicated
		out.ItemID = itemID
		return nil
	})
	if err != nil {
		return ticketOutcome{}, err
	}
	return out, nil
}

type recordEnvelopeID struct {
	ID      string
	Payload json.RawMessage
}

func (e *Engine) ingestNeedsInfoReply(ctx context.Context, preLink activeInboundLink, t contract.ExternalTicket, comments []contract.ExternalComment, eventCursor string, denyList item.DenyList) (ticketOutcome, error) {
	now := e.now().UTC()
	nowUnix := now.UnixMilli()

	// Filter out self-actor comments (echo suppression) and empty bodies.
	var candidateComments []contract.ExternalComment
	for _, c := range comments {
		if e.bridge.Actor != "" && c.Actor == e.bridge.Actor {
			continue
		}
		if strings.TrimSpace(c.Body) == "" {
			continue
		}
		candidateComments = append(candidateComments, c)
	}

	out := ticketOutcome{Deduplicated: true, ItemID: preLink.ItemID}
	err := e.store.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		var itemKind, itemState, itemTask string
		if err := r.QueryRow(`SELECT kind, state, COALESCE(task, '') FROM items WHERE item_id = ?`, preLink.ItemID).Scan(&itemKind, &itemState, &itemTask); err != nil {
			return err
		}

		rwWords, err := item.RequestWords(r, preLink.ItemID)
		if err != nil {
			return err
		}
		hasRequestWords := rwWords != nil

		existingText := itemTask
		if hasRequestWords {
			existingText = string(rwWords)
		}

		var newComments []contract.ExternalComment
		for _, c := range candidateComments {
			if c.CommentID != "" {
				if strings.Contains(existingText, "[comment:"+c.CommentID+"]") {
					continue
				}
			} else if strings.Contains(existingText, strings.TrimSpace(c.Body)) {
				continue
			}
			newComments = append(newComments, c)
		}

		var latestCommentID string
		var unblocked bool
		if len(newComments) > 0 && itemState == "blocked" {
			var b strings.Builder
			b.WriteString(strings.TrimRight(existingText, "\n"))
			for _, c := range newComments {
				ts := ""
				if !c.CreatedAt.IsZero() {
					ts = " " + c.CreatedAt.UTC().Format(time.RFC3339)
				}
				marker := ""
				if c.CommentID != "" {
					marker = fmt.Sprintf(" [comment:%s]", c.CommentID)
				}
				b.WriteString(fmt.Sprintf("\n\n---\nRequester reply (%s%s%s):\n%s\n",
					c.Actor, marker, ts, strings.TrimSpace(c.Body)))
				if c.CommentID != "" {
					latestCommentID = c.CommentID
				}
			}
			updatedText := b.String()
			latestActor := newComments[len(newComments)-1].Actor
			editIn := item.EditItemInput{
				ItemID:   preLink.ItemID,
				By:       "tillr-bridge",
				Reason:   "needs_info reply from " + latestActor,
				At:       now,
				DenyList: denyList,
			}
			if hasRequestWords {
				editIn.RequestWords = &updatedText
			} else {
				editIn.Task = &updatedText
			}
			if _, err := item.EditItem(ctx, tx, editIn); err != nil {
				return fmt.Errorf("ingest needs_info reply edit %s: %w", preLink.ItemID, err)
			}

			if _, err := item.UnblockToReady(ctx, tx, preLink.ItemID, now); err != nil {
				return fmt.Errorf("unblock %s after needs_info reply: %w", preLink.ItemID, err)
			}
			if err := item.ClearActiveHoldsByCause(tx, preLink.ItemID, item.HoldCauseConflictOwner, "operator", "reply:"+latestCommentID, now); err != nil {
				return fmt.Errorf("clear owner holds for %s after needs_info reply: %w", preLink.ItemID, err)
			}
			unblocked = true

			if e.bridge.SyncInProgress {
				suffix := latestCommentID
				if suffix == "" {
					suffix = fmt.Sprintf("%d", nowUnix)
				}
				idemKey := outboundKey("in-progress", e.bridge.Name, t.ExternalID, preLink.LinkID, suffix)
				payload, err := json.Marshal(contract.UpdateRequest{
					ExternalID:       t.ExternalID,
					Status:           contract.StatusInProgress,
					ReplyToCommentID: latestCommentID,
					TillrItemID:      preLink.ItemID,
					IdempotencyKey:   idemKey,
				})
				if err != nil {
					return err
				}
				if _, err := tx.Exec(`
					INSERT INTO external_ticket_outbox (
						link_id, item_id, bridge_name, external_id, operation,
						payload_json, idempotency_key, state, attempts, next_attempt_at, last_error, created_at
					) VALUES (?, ?, ?, ?, 'update', ?, ?, 'pending', 0, 0, '', ?)
					ON CONFLICT(idempotency_key) DO NOTHING`,
					preLink.LinkID, preLink.ItemID, e.bridge.Name, t.ExternalID, string(payload), idemKey, nowUnix,
				); err != nil {
					return err
				}
			}
		}

		nextStatus := t.Status
		if unblocked && e.bridge.SyncInProgress {
			nextStatus = contract.StatusInProgress
		}
		if _, err := tx.Exec(`
			UPDATE external_ticket_links
			SET reply_to_id = CASE WHEN ? != '' THEN ? ELSE reply_to_id END,
			    external_status = ?,
			    last_seen_cursor = CASE WHEN ? != '' THEN ? ELSE last_seen_cursor END,
			    updated_at = ?
			WHERE link_id = ?`,
			latestCommentID, latestCommentID, nextStatus, eventCursor, eventCursor, nowUnix, preLink.LinkID,
		); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return ticketOutcome{}, err
	}
	return out, nil
}
