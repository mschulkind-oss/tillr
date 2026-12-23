package intake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr/store"
)

var ErrStaleTriageRoute = errors.New("stale-route-version")

func normalizeTriageDecision(dec TriageDecision, execution string) TriageDecision {
	legacy := dec.Route == "" && strings.TrimSpace(dec.Action) != ""
	if dec.Route == "" {
		switch strings.ToLower(strings.TrimSpace(dec.Action)) {
		case DoorRequest:
			dec.Route = TriageRouteCanonicalBug
			if dec.CanonicalRef == "" {
				dec.CanonicalRef = "ticket"
			}
		case DoorIdea:
			dec.Route = TriageRouteInvestigation
		case "duplicate":
			dec.Route = TriageRouteDuplicate
			dec.CanonicalRef = dec.DuplicateOf
			if dec.CanonicalRef != "" && len(dec.DuplicateRefs) == 0 {
				dec.DuplicateRefs = []string{dec.CanonicalRef}
			}
		case "decline", TriageRouteClosed:
			dec.Route = TriageRouteClosed
		}
	}
	if dec.RouteVersion == 0 {
		dec.RouteVersion = 1
	}
	if legacy && strings.TrimSpace(dec.Kind) == "" {
		dec.Kind = "unclassified"
	}
	if legacy && strings.TrimSpace(dec.NextActor) == "" {
		dec.NextActor = "tillr-bridge"
	}
	if strings.TrimSpace(dec.Execution) == "" {
		dec.Execution = execution
	}
	if strings.TrimSpace(dec.ClaimToken) == "" {
		dec.ClaimToken = fmt.Sprintf("triage:%d:%s:%s", dec.RouteVersion, dec.Route, dec.CanonicalRef)
	}
	return dec
}

func insertTriageRoute(tx *store.Tx, bridge, externalID string, dec TriageDecision, now time.Time) error {
	var existingVersion int64
	err := tx.Reader().QueryRow(
		`SELECT route_version FROM external_ticket_triage WHERE bridge_name = ? AND external_id = ?`,
		bridge, externalID,
	).Scan(&existingVersion)
	if err == nil {
		return fmt.Errorf("%w: %d already committed (result version %d)", ErrStaleTriageRoute, existingVersion, dec.RouteVersion)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	canonical, duplicates := encodeTriagePointers(dec)
	criteria, _ := json.Marshal(dec.Criteria)
	_, err = tx.Exec(`
		INSERT INTO external_ticket_triage (
			bridge_name, external_id, route, ticket_kind, reason, canonical_ref,
			duplicate_refs_json, next_actor, question, title, criteria_json, execution,
			route_version, claim_token, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		bridge, externalID, dec.Route, dec.Kind, dec.Reason, canonical,
		duplicates, dec.NextActor, dec.Question, dec.Title, string(criteria), dec.Execution,
		dec.RouteVersion, dec.ClaimToken, now.UnixMilli(), now.UnixMilli(),
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
			return fmt.Errorf("%w: concurrent claim committed", ErrStaleTriageRoute)
		}
		return fmt.Errorf("insert external_ticket_triage: %w", err)
	}
	return nil
}

func attachTriageRoute(tx *store.Tx, bridge, externalID, linkID, itemID string, at time.Time) error {
	_, err := tx.Exec(`
		UPDATE external_ticket_triage SET link_id = ?, item_id = ?, canonical_ref = CASE
			WHEN canonical_ref = '' OR canonical_ref = 'ticket' THEN ? ELSE canonical_ref END,
			updated_at = ?
		WHERE bridge_name = ? AND external_id = ?`,
		linkID, itemID, itemID, at.UnixMilli(), bridge, externalID,
	)
	return err
}

func enqueueTriageUpdate(tx *store.Tx, bridge, externalID, linkID, itemID string, dec TriageDecision, now time.Time) error {
	comment := dec.Reason
	if dec.Question != "" {
		comment = dec.Question
	}
	if (dec.Route == TriageRouteDuplicate || dec.Route == TriageRouteClosed) && dec.CanonicalRef != "" && !internalIDPattern.MatchString(dec.CanonicalRef) {
		comment = fmt.Sprintf("%s (canonical: %s)", comment, dec.CanonicalRef)
	}
	if err := RejectInternalIDs(comment); err != nil {
		return err
	}
	idemKey := outboundKey("triage-route", bridge, externalID, linkID, fmt.Sprintf("%d", dec.RouteVersion))
	update, err := ProjectTransition(LifecycleFact{Route: dec.Route, ItemID: itemID, Question: dec.Question})
	if err != nil {
		return err
	}
	update.ExternalID = externalID
	update.Comment = comment
	update.IdempotencyKey = idemKey
	payload, err := json.Marshal(update)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`
		INSERT INTO external_ticket_outbox (
			link_id, item_id, bridge_name, external_id, operation, payload_json,
			idempotency_key, state, attempts, next_attempt_at, last_error, created_at
		) VALUES (?, ?, ?, ?, 'update', ?, ?, 'pending', 0, 0, '', ?)
		ON CONFLICT(idempotency_key) DO NOTHING`,
		linkID, itemID, bridge, externalID, string(payload), idemKey, now.UnixMilli(),
	)
	if err != nil {
		return fmt.Errorf("enqueue triage outbox: %w", err)
	}
	return nil
}

func settleNoItemTriage(ctx context.Context, st *store.Store, bridge string, ticket contract.ExternalTicket, dec TriageDecision, now time.Time) (ticketOutcome, error) {
	plan, err := PlanTriage(dec)
	if err != nil {
		return ticketOutcome{}, err
	}
	if plan.CreatesItem {
		return ticketOutcome{}, fmt.Errorf("triage route %s requires an item", dec.Route)
	}
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		if err := insertTriageRoute(tx, bridge, ticket.ExternalID, dec, now); err != nil {
			return err
		}
		return enqueueTriageUpdate(tx, bridge, ticket.ExternalID, "", "", dec, now)
	})
	if err != nil {
		return ticketOutcome{}, err
	}
	return ticketOutcome{Declined: plan.ExternalStatus == contract.StatusWontfix}, nil
}
