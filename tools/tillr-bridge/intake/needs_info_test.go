package intake

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestNeedsInfoRoundTripUnblocking(t *testing.T) {
	t.Parallel()
	repoRoot, st := setupTestRepoAndStore(t)
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)

	ticketStatus := "open"
	comments := []contract.ExternalComment{
		{
			CommentID: "c1",
			Actor:     "project:tillr/agent", // self-actor: must be ignored
			Body:      "Needs info: which port should we bind?",
			CreatedAt: now,
		},
	}

	client := &loopStubClient{
		capsFn: func(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
			return contract.CapabilitiesResult{List: true, Get: true}, nil
		},
		listFn: func(context.Context, contract.ListRequest) (contract.ListResult, error) {
			return contract.ListResult{
				Tickets: []contract.ExternalTicket{
					{
						ExternalID: "T-NI-1",
						Title:      "Bind port config",
						Body:       "Make port configurable.",
						Kind:       "bug",
						Status:     "open",
						Reporter:   "user:alice",
						Cursor:     "1:10",
					},
				},
				NextCursor: "1:10",
			}, nil
		},
		getFn: func(_ context.Context, req contract.GetRequest) (contract.GetResult, error) {
			return contract.GetResult{
				Ticket: contract.ExternalTicket{
					ExternalID: req.ExternalID,
					Title:      "Bind port config",
					Body:       "Make port configurable.",
					Kind:       "bug",
					Status:     ticketStatus,
					Reporter:   "user:alice",
					Cursor:     "1:10",
				},
				Comments: comments,
			}, nil
		},
	}

	eng, err := New(Options{
		RepoRoot: repoRoot,
		Store:    st,
		Bridge: settings.TicketBridge{
			Name:           "fb",
			Mode:           "bidirectional",
			Actor:          "project:tillr/agent",
			DefaultDoor:    "request",
			SyncInProgress: true,
		},
		Client: client,
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Initial sync creates the item.
	res, err := eng.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.ItemsCreated != 1 {
		t.Fatalf("initial ItemsCreated = %d, want 1", res.ItemsCreated)
	}

	var itemID string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM external_ticket_links WHERE external_id = 'T-NI-1'`).Scan(&itemID)
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Simulate item entering StateBlocked (needs_info) with an active owner hold
	// and an unanswered finished run in the runs table (matching real tillr-drain state).
	ticketStatus = "needs_info"
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, backend TEXT, state TEXT, exit_code INTEGER, started_at INTEGER, event_seq INTEGER)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, backend, state, exit_code, started_at, event_seq) VALUES ('run-ni-1', ?, 'pi-build', 'exited', 0, ?, 1)`, itemID, now.UnixMilli()); err != nil {
			return err
		}
		if _, err := item.SetState(context.Background(), tx, itemID, "blocked", now, item.WaitingOn{
			Waiter: "owner",
			Reason: "which port should we bind?",
		}); err != nil {
			return err
		}
		if _, err := item.RecordHold(tx, item.HoldRecord{
			HoldID:          "hold-ni-1",
			ItemID:          itemID,
			Cause:           item.HoldCauseConflictOwner,
			AuthorizedMover: "operator",
			InputDigest:     "d1",
		}, now); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE external_ticket_links SET external_status = 'needs_info' WHERE item_id = ?`, itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Sync while only self-actor comment exists: must NOT unblock.
	if _, err := eng.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "blocked" {
		t.Fatalf("state after self-comment = %q, want blocked", state)
	}

	// 4. Requester replies on the ticket -> must append context, unblock, clear hold, and enqueue in_progress.
	comments = append(comments, contract.ExternalComment{
		CommentID:       "c2",
		ParentCommentID: "c1",
		ThreadRootID:    "c1",
		Actor:           "user:alice",
		Body:            "Use port 8443 by default.",
		CreatedAt:       now.Add(2 * time.Minute),
	})
	now = now.Add(3 * time.Minute)

	if _, err := eng.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	var words, replyToID, extStatus string
	var activeHolds, inProgressOutbox int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT words FROM request_words WHERE item_id = ?`, itemID).Scan(&words); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT reply_to_id, external_status FROM external_ticket_links WHERE item_id = ?`, itemID).Scan(&replyToID, &extStatus); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM holds WHERE item_id = ? AND state = 'active'`, itemID).Scan(&activeHolds); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM external_ticket_outbox WHERE item_id = ? AND json_extract(payload_json, '$.status') = 'in_progress'`, itemID).Scan(&inProgressOutbox)
	}); err != nil {
		t.Fatal(err)
	}

	if state != "in-queue" {
		t.Fatalf("state after requester reply = %q, want in-queue", state)
	}
	if !strings.Contains(words, "Use port 8443 by default.") || !strings.Contains(words, "[comment:c2]") {
		t.Fatalf("request_words missing requester reply: %q", words)
	}
	if replyToID != "c2" {
		t.Fatalf("reply_to_id = %q, want c2", replyToID)
	}
	if extStatus != contract.StatusInProgress {
		t.Fatalf("external_status = %q, want %q", extStatus, contract.StatusInProgress)
	}
	if activeHolds != 0 {
		t.Fatalf("activeHolds = %d, want 0", activeHolds)
	}
	if inProgressOutbox != 1 {
		t.Fatalf("inProgressOutbox = %d, want 1", inProgressOutbox)
	}
	// The in-progress row is keyed by the requester's reply comment, on the link's ID.
	var inProgressKey string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT idempotency_key FROM external_ticket_outbox WHERE item_id = ? AND json_extract(payload_json, '$.status') = 'in_progress'`, itemID).Scan(&inProgressKey)
	}); err != nil {
		t.Fatal(err)
	}
	if want := wantOutboundKey("in-progress", "fb", "T-NI-1", "lnk-fb-T-NI-1-"+itemID, "c2"); inProgressKey != want {
		t.Fatalf("in-progress key = %q, want %q", inProgressKey, want)
	}

	// 5. Re-syncing the same comment is idempotent (no duplicate addendum).
	if _, err := eng.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	var wordsAfter string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT words FROM request_words WHERE item_id = ?`, itemID).Scan(&wordsAfter)
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(wordsAfter, "[comment:c2]") != 1 {
		t.Fatalf("comment c2 duplicated on re-sync: %q", wordsAfter)
	}
}

func TestNeedsInfoNonBlockedPreservesExternalStatus(t *testing.T) {
	t.Parallel()
	repoRoot, st := setupTestRepoAndStore(t)
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)

	ticketStatus := "open"
	var comments []contract.ExternalComment
	client := &loopStubClient{
		capsFn: func(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
			return contract.CapabilitiesResult{List: true, Get: true}, nil
		},
		listFn: func(context.Context, contract.ListRequest) (contract.ListResult, error) {
			return contract.ListResult{
				Tickets: []contract.ExternalTicket{
					{
						ExternalID: "T-NI-2",
						Title:      "Non-blocked status preservation",
						Body:       "Body",
						Kind:       "bug",
						Status:     ticketStatus,
						Reporter:   "user:alice",
						Cursor:     "1:10",
					},
				},
				NextCursor: "1:10",
			}, nil
		},
		getFn: func(_ context.Context, req contract.GetRequest) (contract.GetResult, error) {
			return contract.GetResult{
				Ticket: contract.ExternalTicket{
					ExternalID: req.ExternalID,
					Title:      "Non-blocked status preservation",
					Body:       "Body",
					Kind:       "bug",
					Status:     ticketStatus,
					Reporter:   "user:alice",
					Cursor:     "1:10",
				},
				Comments: comments,
			}, nil
		},
	}

	eng, err := New(Options{
		RepoRoot: repoRoot,
		Store:    st,
		Bridge: settings.TicketBridge{
			Name:           "fb",
			Mode:           "bidirectional",
			Actor:          "project:tillr/agent",
			DefaultDoor:    "request",
			SyncInProgress: true,
		},
		Client: client,
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := eng.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Simulate preLink.ItemState != "blocked" while preLink.ExternalStatus == "needs_info"
	// and a new comment arrives upstream with t.Status == "open".
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE external_ticket_links SET external_status = 'needs_info' WHERE external_id = 'T-NI-2'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	comments = append(comments, contract.ExternalComment{
		CommentID: "c10",
		Actor:     "user:alice",
		Body:      "Additional note",
		CreatedAt: now.Add(time.Minute),
	})
	now = now.Add(2 * time.Minute)

	if _, err := eng.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	var extStatus string
	var inProgressOutbox int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT external_status FROM external_ticket_links WHERE external_id = 'T-NI-2'`).Scan(&extStatus); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM external_ticket_outbox WHERE external_id = 'T-NI-2' AND json_extract(payload_json, '$.status') = 'in_progress'`).Scan(&inProgressOutbox)
	}); err != nil {
		t.Fatal(err)
	}
	if extStatus != "open" {
		t.Fatalf("external_status = %q, want %q", extStatus, "open")
	}
	if inProgressOutbox != 0 {
		t.Fatalf("inProgressOutbox = %d, want 0", inProgressOutbox)
	}
}

func TestNeedsInfoHoldClearFailureRollsBack(t *testing.T) {
	t.Parallel()
	repoRoot, st := setupTestRepoAndStore(t)
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)

	ticketStatus := "open"
	var comments []contract.ExternalComment
	client := &loopStubClient{
		capsFn: func(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
			return contract.CapabilitiesResult{List: true, Get: true}, nil
		},
		listFn: func(context.Context, contract.ListRequest) (contract.ListResult, error) {
			return contract.ListResult{
				Tickets: []contract.ExternalTicket{
					{
						ExternalID: "T-NI-3",
						Title:      "Hold failure rollback",
						Body:       "Body",
						Kind:       "bug",
						Status:     "open",
						Reporter:   "user:alice",
						Cursor:     "1:10",
					},
				},
				NextCursor: "1:10",
			}, nil
		},
		getFn: func(_ context.Context, req contract.GetRequest) (contract.GetResult, error) {
			return contract.GetResult{
				Ticket: contract.ExternalTicket{
					ExternalID: req.ExternalID,
					Title:      "Hold failure rollback",
					Body:       "Body",
					Kind:       "bug",
					Status:     ticketStatus,
					Reporter:   "user:alice",
					Cursor:     "1:10",
				},
				Comments: comments,
			}, nil
		},
	}

	eng, err := New(Options{
		RepoRoot: repoRoot,
		Store:    st,
		Bridge: settings.TicketBridge{
			Name:        "fb",
			Mode:        "bidirectional",
			Actor:       "project:tillr/agent",
			DefaultDoor: "request",
		},
		Client: client,
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := eng.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	ticketStatus = "needs_info"

	var itemID string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM external_ticket_links WHERE external_id = 'T-NI-3'`).Scan(&itemID)
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := item.SetState(context.Background(), tx, itemID, "blocked", now, item.WaitingOn{
			Waiter: "owner",
			Reason: "need info",
		}); err != nil {
			return err
		}
		if _, err := item.RecordHold(tx, item.HoldRecord{
			HoldID:          "hold-ni-3",
			ItemID:          itemID,
			Cause:           item.HoldCauseConflictOwner,
			AuthorizedMover: "other-mover", // refuses "operator"
			InputDigest:     "d1",
		}, now); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE external_ticket_links SET external_status = 'needs_info' WHERE item_id = ?`, itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	comments = append(comments, contract.ExternalComment{
		CommentID: "c20",
		Actor:     "user:alice",
		Body:      "Here is the info",
		CreatedAt: now.Add(time.Minute),
	})
	now = now.Add(2 * time.Minute)

	if _, err := eng.Sync(context.Background()); err == nil {
		t.Fatal("expected Sync to fail when ClearActiveHoldsByCause refuses mover, got nil")
	}

	var state string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "blocked" {
		t.Fatalf("state after rollback = %q, want blocked", state)
	}
}
