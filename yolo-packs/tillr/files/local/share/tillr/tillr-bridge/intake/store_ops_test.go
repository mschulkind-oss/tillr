package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-item/item"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type stubClient struct {
	getFn func(ctx context.Context, req contract.GetRequest) (contract.GetResult, error)
}

func (s *stubClient) Capabilities(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
	return contract.CapabilitiesResult{}, nil
}

func (s *stubClient) List(context.Context, contract.ListRequest) (contract.ListResult, error) {
	return contract.ListResult{}, nil
}

func (s *stubClient) Watch(context.Context, contract.WatchRequest, func(contract.WatchEvent) error) error {
	return nil
}

func (s *stubClient) Get(ctx context.Context, req contract.GetRequest) (contract.GetResult, error) {
	if s.getFn != nil {
		return s.getFn(ctx, req)
	}
	return contract.GetResult{}, fmt.Errorf("unexpected Get for %s", req.ExternalID)
}

type stubTriage struct {
	dec TriageDecision
	err error
}

func (s *stubTriage) Triage(context.Context, string, contract.ExternalTicket, []contract.ExternalComment) (TriageDecision, error) {
	return s.dec, s.err
}

var (
	templateStoreOnce  sync.Once
	templateStoreFiles map[string][]byte
	templateStoreErr   error
)

func loadTemplateStoreFiles() (map[string][]byte, error) {
	templateStoreOnce.Do(func() {
		dir, err := os.MkdirTemp("", "intake-tmpl-*")
		if err != nil {
			templateStoreErr = err
			return
		}
		defer os.RemoveAll(dir)
		p := filepath.Join(dir, "store.db")
		st, err := store.Open(context.Background(), p, true)
		if err != nil {
			templateStoreErr = err
			return
		}
		if err := st.Close(); err != nil {
			templateStoreErr = err
			return
		}
		files := make(map[string][]byte, 3)
		for _, name := range []string{"store.db", "store.db-wal", "store.db-shm"} {
			b, rerr := os.ReadFile(filepath.Join(dir, name))
			if rerr == nil {
				files[name] = b
			} else if !os.IsNotExist(rerr) {
				templateStoreErr = rerr
				return
			}
		}
		templateStoreFiles = files
	})
	return templateStoreFiles, templateStoreErr
}

func openTemplateStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	files, err := loadTemplateStoreFiles()
	if err != nil {
		t.Fatalf("template store: %v", err)
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	st, err := store.Open(context.Background(), filepath.Join(dir, "store.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func setupUnitTestRepoAndStore(t *testing.T) (string, *store.Store) {
	t.Helper()
	repo := t.TempDir()
	toml := `
[intake]
dir = "docs/intake"
paths = ["docs/"]
`
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return repo, openTemplateStore(t, tillrDir)
}

func unitBridge(name string) settings.TicketBridge {
	return settings.TicketBridge{
		Name:        name,
		Adapter:     []string{"fake"},
		Mode:        "bidirectional",
		Actor:       "project:tillr/agent",
		DefaultDoor: DoorIdea,
	}
}

func TestResolveDoor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		ticket      contract.ExternalTicket
		defaultDoor string
		want        string
	}{
		{
			name:        "label tillr:request overrides kind",
			ticket:      contract.ExternalTicket{Kind: "idea", Labels: []string{"tillr:request"}},
			defaultDoor: DoorIdea,
			want:        DoorRequest,
		},
		{
			name:        "label tillr:idea overrides bug kind",
			ticket:      contract.ExternalTicket{Kind: "bug", Labels: []string{"TILLR:IDEA"}},
			defaultDoor: DoorRequest,
			want:        DoorIdea,
		},
		{
			name:        "bug kind routes to request",
			ticket:      contract.ExternalTicket{Kind: "bug"},
			defaultDoor: DoorIdea,
			want:        DoorRequest,
		},
		{
			name:        "rfc kind routes to idea",
			ticket:      contract.ExternalTicket{Kind: "rfc"},
			defaultDoor: DoorRequest,
			want:        DoorIdea,
		},
		{
			name:        "untyped falls back to default request",
			ticket:      contract.ExternalTicket{Kind: "question"},
			defaultDoor: DoorRequest,
			want:        DoorRequest,
		},
		{
			name:        "untyped falls back to default triage",
			ticket:      contract.ExternalTicket{},
			defaultDoor: DoorTriage,
			want:        DoorTriage,
		},
		{
			name:        "untyped defaults to idea",
			ticket:      contract.ExternalTicket{},
			defaultDoor: "",
			want:        DoorIdea,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveDoor(tc.ticket, tc.defaultDoor); got != tc.want {
				t.Fatalf("ResolveDoor() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSanitizeTitleAndComposeWords(t *testing.T) {
	t.Parallel()
	got := SanitizeTitle("gh", contract.ExternalTicket{
		ExternalID: "12",
		Title:      "Fix\n{{template}}\r\nissue",
	})
	if got != "Fix { {template}} issue" {
		t.Fatalf("SanitizeTitle() = %q", got)
	}
	if empty := SanitizeTitle("gh", contract.ExternalTicket{ExternalID: "12"}); empty != "gh 12" {
		t.Fatalf("SanitizeTitle(empty) = %q", empty)
	}

	var comments []contract.ExternalComment
	for i := 0; i < 60; i++ {
		comments = append(comments, contract.ExternalComment{
			CommentID: fmt.Sprintf("c-%d", i),
			Actor:     "alice",
			CreatedAt: time.Date(2026, 12, 7, 10, i%60, 0, 0, time.UTC),
			Body:      strings.Repeat("x", 6000),
		})
	}
	words := ComposeWords("gh", contract.ExternalTicket{
		ExternalID: "99",
		Title:      "Large ticket",
		Body:       "Initial description",
	}, comments, "item-prev", "deadbeef")
	if len(words) > item.MaxIdeaWords {
		t.Fatalf("ComposeWords len = %d > MaxIdeaWords %d", len(words), item.MaxIdeaWords)
	}
	s := string(words)
	if !strings.Contains(s, "Reopened follow-up for: item-prev (landed commit deadbeef)") {
		t.Fatalf("expected reopened follow-up header in %q", s[:min(len(s), 400)])
	}
	if !strings.Contains(s, "older comments truncated") {
		t.Fatalf("expected comment truncation notice")
	}
}

func TestIngestTicketConfiguredPolicySupersedesDirectLabels(t *testing.T) {
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)
	policy := `
[intake]
dir = "docs/intake"
paths = ["docs/"]

[[tickets.route]]
kind = "bug"
trust = "trusted"
origin = "local-agent"
drain_modes = ["all"]
execution = "immediate"
`
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	eng, err := New(Options{RepoRoot: repo, Store: st, Bridge: unitBridge("fb"), Client: &stubClient{}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := eng.ingestTicket(ctx, contract.ExternalTicket{
		ExternalID: "policy-1", Title: "Policy routes build", Body: "narrow bug", Kind: "bug",
		Trust: "trusted", Origin: "local-agent", Labels: []string{"tillr:idea"}, Status: "open", Reporter: "agent",
	}, nil, "", "", "1:1")
	if err != nil || !out.Created {
		t.Fatalf("ingest = %+v, %v", out, err)
	}
	var source string
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT intake_source FROM items WHERE item_id=?`, out.ItemID).Scan(&source)
	}); err != nil {
		t.Fatal(err)
	}
	if source != "request" {
		t.Fatalf("intake_source = %q, want policy-selected request", source)
	}
}

func TestIngestTicketUnmatchedPolicyIsConfigurationFault(t *testing.T) {
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)
	policy := `
[intake]
dir = "docs/intake"
paths = ["docs/"]
[[tickets.route]]
kind = "feature"
trust = "trusted"
origin = "local-agent"
drain_modes = ["all"]
execution = "hold"
`
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	eng, err := New(Options{RepoRoot: repo, Store: st, Bridge: unitBridge("fb"), Client: &stubClient{}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.ingestTicket(ctx, contract.ExternalTicket{ExternalID: "policy-2", Title: "Missing route", Kind: "bug", Status: "open", Reporter: "agent"}, nil, "", "", "1:2")
	if !errors.Is(err, ErrConfigurationFault) {
		t.Fatalf("error = %v, want configuration fault", err)
	}
}

func TestCursorPersistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, st := setupUnitTestRepoAndStore(t)

	cs, err := loadCursor(ctx, st, "gh")
	if err != nil {
		t.Fatalf("loadCursor empty: %v", err)
	}
	if cs.Cursor != "" || cs.ConsecutiveFailures != 0 {
		t.Fatalf("unexpected initial cursor: %+v", cs)
	}

	if err := saveCursor(ctx, st, "gh", "cur-1", 1000); err != nil {
		t.Fatalf("saveCursor: %v", err)
	}
	if err := recordCursorError(ctx, st, "gh", "boom", 2000); err != nil {
		t.Fatalf("recordCursorError: %v", err)
	}
	cs, err = loadCursor(ctx, st, "gh")
	if err != nil {
		t.Fatalf("loadCursor after error: %v", err)
	}
	if cs.Cursor != "cur-1" || cs.ConsecutiveFailures != 1 || cs.LastError != "boom" {
		t.Fatalf("unexpected cursor after error: %+v", cs)
	}

	// Saving empty cursor preserves existing cursor and clears error/failures.
	if err := saveCursor(ctx, st, "gh", "", 3000); err != nil {
		t.Fatalf("saveCursor empty: %v", err)
	}
	cs, err = loadCursor(ctx, st, "gh")
	if err != nil {
		t.Fatalf("loadCursor after clear: %v", err)
	}
	if cs.Cursor != "cur-1" || cs.ConsecutiveFailures != 0 || cs.LastError != "" || cs.UpdatedAt != 3000 {
		t.Fatalf("unexpected cursor after clear: %+v", cs)
	}
}

func TestIngestTicketEchoSuppressionAndAtomicPersistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   unitBridge("gh"),
		Client:   &stubClient{},
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Self-actor echo suppression.
	echoOut, err := eng.ingestTicket(ctx, contract.ExternalTicket{
		ExternalID: "1",
		Title:      "Echo",
		Reporter:   "project:tillr/agent",
		Status:     "open",
	}, nil, "", "", "c1")
	if err != nil {
		t.Fatalf("ingestTicket echo: %v", err)
	}
	if !echoOut.EchoSuppressed || echoOut.Created {
		t.Fatalf("expected EchoSuppressed=true, got %+v", echoOut)
	}

	// Inbound bug -> request door, atomic item + link + triaged outbox.
	out, err := eng.ingestTicket(ctx, contract.ExternalTicket{
		ExternalID: "42",
		Title:      "Fix login crash",
		Body:       "Crashes on empty token",
		Kind:       "bug",
		Status:     "open",
		Reporter:   "alice",
		URL:        "https://example.test/issues/42",
		Project:    "acme/app",
	}, nil, "thr-1", "rep-1", "c42")
	if err != nil {
		t.Fatalf("ingestTicket bug: %v", err)
	}
	if !out.Created || out.ItemID == "" {
		t.Fatalf("expected Created=true and ItemID, got %+v", out)
	}

	var linkDir, linkStatus, linkCursor string
	var linkActive int
	var ingestEvents int
	var outboxOp, outboxState, outboxPayload, outboxIdem string
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(
			`SELECT direction, external_status, last_seen_cursor, active FROM external_ticket_links WHERE bridge_name = 'gh' AND external_id = '42' AND item_id = ?`,
			out.ItemID,
		).Scan(&linkDir, &linkStatus, &linkCursor, &linkActive); err != nil {
			return err
		}
		if err := r.QueryRow(
			`SELECT operation, state, payload_json, idempotency_key FROM external_ticket_outbox WHERE item_id = ?`,
			out.ItemID,
		).Scan(&outboxOp, &outboxState, &outboxPayload, &outboxIdem); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind = 'ticket.ingested' AND object_id LIKE 'lnk-gh-42-%'`).Scan(&ingestEvents)
	}); err != nil {
		t.Fatalf("verify sqlite rows: %v", err)
	}
	if linkDir != "inbound" || linkStatus != "open" || linkCursor != "c42" || linkActive != 1 || ingestEvents != 1 {
		t.Fatalf("unexpected link row: dir=%q status=%q cursor=%q active=%d", linkDir, linkStatus, linkCursor, linkActive)
	}
	wantIdem := wantOutboundKey("triage", "gh", "42", "lnk-gh-42-"+out.ItemID)
	if outboxOp != "update" || outboxState != "pending" || outboxIdem != wantIdem {
		t.Fatalf("unexpected outbox row: op=%q state=%q idem=%q", outboxOp, outboxState, outboxIdem)
	}
	var upd contract.UpdateRequest
	if err := json.Unmarshal([]byte(outboxPayload), &upd); err != nil {
		t.Fatalf("unmarshal outbox payload: %v", err)
	}
	if upd.Status != contract.StatusTriaged || upd.TillrItemID != out.ItemID || upd.IdempotencyKey != outboxIdem {
		t.Fatalf("unexpected outbox UpdateRequest: %+v", upd)
	}
	// D-ETB14: the queued triage comment names the door, never the internal item ID.
	if want := "Triaged into tillr (request)."; upd.Comment != want {
		t.Fatalf("triage comment = %q, want %q", upd.Comment, want)
	}
	if strings.Contains(upd.Comment, out.ItemID) {
		t.Fatalf("triage comment names internal item %q: %q", out.ItemID, upd.Comment)
	}
}

func TestIngestTicketReactivatesInactiveLinkOnLayer2Dedup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)
	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   unitBridge("gh"),
		Client:   &stubClient{},
		Now:      func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ticket := contract.ExternalTicket{
		ExternalID: "101",
		Title:      "Keep the existing intake link",
		Body:       "The same request must remain linked after a replay.",
		Kind:       "bug",
		Status:     "open",
		Reporter:   "alice",
	}
	first, err := eng.ingestTicket(ctx, ticket, nil, "", "", "c1")
	if err != nil {
		t.Fatalf("first ingest: %v", err)
	}
	if !first.Created || first.ItemID == "" {
		t.Fatalf("first ingest = %+v, want one created item", first)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`UPDATE external_ticket_links SET active = 0 WHERE bridge_name = ? AND external_id = ? AND item_id = ?`,
			"gh", ticket.ExternalID, first.ItemID,
		)
		return err
	}); err != nil {
		t.Fatalf("deactivate link: %v", err)
	}

	second, err := eng.ingestTicket(ctx, ticket, nil, "", "", "c2")
	if err != nil {
		t.Fatalf("deduplicated ingest: %v", err)
	}
	if !second.Deduplicated || second.Created || second.ItemID != first.ItemID {
		t.Fatalf("deduplicated ingest = %+v, want item %s", second, first.ItemID)
	}

	var active, inactive int
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(
			`SELECT count(*) FROM external_ticket_links WHERE bridge_name = ? AND external_id = ? AND item_id = ? AND direction = 'inbound' AND active = 1`,
			"gh", ticket.ExternalID, first.ItemID,
		).Scan(&active); err != nil {
			return err
		}
		return r.QueryRow(
			`SELECT count(*) FROM external_ticket_links WHERE bridge_name = ? AND external_id = ? AND item_id = ? AND direction = 'inbound' AND active = 0`,
			"gh", ticket.ExternalID, first.ItemID,
		).Scan(&inactive)
	}); err != nil {
		t.Fatalf("read link states: %v", err)
	}
	if active != 1 || inactive != 0 {
		t.Fatalf("matching link states active=%d inactive=%d, want active=1 inactive=0", active, inactive)
	}
}

func TestIngestTicket3LayerDedupAndReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   unitBridge("gh"),
		Client:   &stubClient{},
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ticket := contract.ExternalTicket{
		ExternalID: "100",
		Title:      "Add dark mode",
		Body:       "Would be nice",
		Kind:       "feature",
		Status:     "open",
		Reporter:   "bob",
	}
	first, err := eng.ingestTicket(ctx, ticket, nil, "", "", "c1")
	if err != nil {
		t.Fatalf("first ingest: %v", err)
	}
	if !first.Created {
		t.Fatalf("expected first.Created=true, got %+v", first)
	}

	// Layer 1: active inbound link deduplicates.
	second, err := eng.ingestTicket(ctx, ticket, nil, "", "", "c2")
	if err != nil {
		t.Fatalf("second ingest: %v", err)
	}
	if !second.Deduplicated || second.Created || second.ItemID != first.ItemID {
		t.Fatalf("expected Layer 1 dedup to %s, got %+v", first.ItemID, second)
	}

	// Layer 3: mark item landed in store, then ingest reopened ticket.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS landings (event_seq INTEGER PRIMARY KEY, item_id TEXT NOT NULL, result TEXT NOT NULL, trunk_after TEXT NOT NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, first.ItemID); err != nil {
			return err
		}
		_, err := tx.Exec(
			`INSERT INTO landings (event_seq, item_id, result, trunk_after) VALUES (1, ?, 'landed', 'bbb123')`,
			first.ItemID,
		)
		return err
	}); err != nil {
		t.Fatalf("mark landed: %v", err)
	}

	ticket.Status = "reopened"
	reopened, err := eng.ingestTicket(ctx, ticket, nil, "", "", "c3")
	if err != nil {
		t.Fatalf("reopened ingest: %v", err)
	}
	if !reopened.Reopened || !reopened.Created || reopened.ItemID == first.ItemID {
		t.Fatalf("expected reopened follow-up item, got %+v", reopened)
	}

	var activeCount int
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM external_ticket_links WHERE bridge_name = 'gh' AND external_id = '100' AND active = 1`).Scan(&activeCount)
	}); err != nil {
		t.Fatalf("count active links: %v", err)
	}
	if activeCount != 1 {
		t.Fatalf("active link count = %d, want 1", activeCount)
	}
}

func TestIngestTicketLinksExistingBracketedRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	denyList, err := item.ReadDenyList(repo)
	if err != nil {
		t.Fatal(err)
	}

	var existingID string
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rec, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:        []byte("already filed before bridge cutover"),
			Title:        "[YOLO-JAIL-9] Preserve the existing request",
			Seat:         "build",
			IntakeSource: item.IntakeSourceRequest,
			Workflow:     item.SingleWorkerWorkflow,
			DenyList:     denyList,
			FiledBy:      "project:yolo-jail/agent",
			DedupKey:     "cutover:YOLO-JAIL-9",
			Destination:  item.Destination{To: "last"},
			At:           now,
			By:           "project:yolo-jail/agent",
			Via:          "cutover",
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(rec.Payload, &payload); err != nil {
			return err
		}
		existingID = payload.ItemID
		return nil
	}); err != nil {
		t.Fatalf("prefile bracketed request: %v", err)
	}

	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   unitBridge("flapboard"),
		Client:   &stubClient{},
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := eng.ingestTicket(ctx, contract.ExternalTicket{
		ExternalID: "YOLO-JAIL-9",
		Title:      "Preserve the existing request",
		Body:       "This ticket predates the bridge.",
		Kind:       "bug",
		Status:     "open",
		Reporter:   "reporter",
	}, nil, "", "", "cutover-cursor")
	if err != nil {
		t.Fatalf("ingestTicket: %v", err)
	}
	if out.Created || !out.Deduplicated || out.ItemID != existingID {
		t.Fatalf("cutover result = %+v, want existing item %s", out, existingID)
	}

	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var items, links, pending int
		if err := r.QueryRow(`SELECT count(*) FROM items`).Scan(&items); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM external_ticket_links WHERE item_id = ? AND bridge_name = 'flapboard' AND external_id = 'YOLO-JAIL-9' AND active = 1`, existingID).Scan(&links); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM external_ticket_outbox WHERE item_id = ? AND bridge_name = 'flapboard' AND external_id = 'YOLO-JAIL-9' AND state = 'pending'`, existingID).Scan(&pending); err != nil {
			return err
		}
		if items != 1 || links != 1 || pending != 1 {
			t.Fatalf("cutover rows: items=%d links=%d pending=%d, want 1/1/1", items, links, pending)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestIngestTicketTriageDoorDecline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)
	bridge := unitBridge("gh")
	bridge.DefaultDoor = DoorTriage

	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   bridge,
		Client:   &stubClient{},
		Triage: &stubTriage{dec: TriageDecision{
			Action:      "duplicate",
			DuplicateOf: "item-existing",
			Reason:      "Already tracked",
		}},
		Now: func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	out, err := eng.ingestTicket(ctx, contract.ExternalTicket{
		ExternalID: "77",
		Title:      "Duplicate issue",
		Status:     "open",
		Reporter:   "carol",
	}, nil, "", "", "c77")
	if err != nil {
		t.Fatalf("ingestTicket triage decline: %v", err)
	}
	if !out.Declined || out.Created {
		t.Fatalf("expected Declined=true, got %+v", out)
	}
}

func TestIngestTicketLayer2Dedup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   unitBridge("gh"),
		Client:   &stubClient{},
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cfg, err := settings.Read(repo)
	if err != nil {
		t.Fatalf("settings.Read: %v", err)
	}
	denyList, err := item.ReadDenyList(repo)
	if err != nil {
		t.Fatalf("item.ReadDenyList: %v", err)
	}
	intakeDir := filepath.Join(filepath.Dir(st.Path()), "intake")

	countItems := func() int {
		t.Helper()
		var n int
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM items`).Scan(&n)
		}); err != nil {
			t.Fatalf("count items: %v", err)
		}
		return n
	}

	// 1. Layer 2 dedup_key = "bridge:<bridge>:<external_id>" for request door.
	var preReqID string
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rec, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:        []byte("Pre-existing request words for dedup_key test"),
			Title:        "[gh #200] Fix crash",
			Seat:         "build",
			IntakeSource: item.IntakeSourceRequest,
			Workflow:     item.SingleWorkerWorkflow,
			DenyList:     denyList,
			FiledBy:      "project:tillr/agent",
			DedupKey:     "bridge:gh:200",
			Destination:  item.Destination{To: "last"},
			At:           now,
			By:           "project:tillr/agent",
			Via:          "tillr-bridge",
		})
		if err != nil {
			return err
		}
		var p struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(rec.Payload, &p); err != nil {
			return err
		}
		preReqID = p.ItemID
		return nil
	}); err != nil {
		t.Fatalf("prefile request with dedup_key: %v", err)
	}

	beforeCount := countItems()
	dedupReqOut, err := eng.ingestTicket(ctx, contract.ExternalTicket{
		ExternalID: "200",
		Title:      "Fix crash",
		Body:       "Different body from prefiled words",
		Kind:       "bug",
		Status:     "open",
		Reporter:   "alice",
	}, nil, "", "", "c200")
	if err != nil {
		t.Fatalf("ingestTicket request dedup_key: %v", err)
	}
	if !dedupReqOut.Deduplicated || dedupReqOut.Created || dedupReqOut.ItemID != preReqID {
		t.Fatalf("expected Layer 2 dedup_key match to %s (Created=false, Deduplicated=true), got %+v", preReqID, dedupReqOut)
	}
	if got := countItems(); got != beforeCount {
		t.Fatalf("item count changed on Layer 2 dedup_key: got %d, want %d", got, beforeCount)
	}

	// 2. Layer 2 words_hash for idea door (no preexisting inbound link).
	ideaTicket := contract.ExternalTicket{
		ExternalID: "201",
		Title:      "Add plugin API",
		Body:       "Support external plugins",
		Kind:       "feature",
		Status:     "open",
		Reporter:   "bob",
	}
	ideaWords := ComposeWords("gh", ideaTicket, nil, "", "")
	ideaHash, err := item.IdeaHash(ideaWords)
	if err != nil {
		t.Fatalf("IdeaHash: %v", err)
	}
	var preIdeaID string
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rec, err := item.IdeaWithDenyList(ctx, tx, ideaWords, ideaHash, intakeDir, cfg.Intake, denyList, item.Destination{To: "last"}, now, "project:tillr/agent", "tillr-bridge")
		if err != nil {
			return err
		}
		var p struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(rec.Payload, &p); err != nil {
			return err
		}
		preIdeaID = p.ItemID
		return nil
	}); err != nil {
		t.Fatalf("prefile idea: %v", err)
	}

	beforeCount = countItems()
	dedupIdeaOut, err := eng.ingestTicket(ctx, ideaTicket, nil, "", "", "c201")
	if err != nil {
		t.Fatalf("ingestTicket idea words_hash: %v", err)
	}
	if !dedupIdeaOut.Deduplicated || dedupIdeaOut.Created || dedupIdeaOut.ItemID != preIdeaID {
		t.Fatalf("expected Layer 2 idea words_hash match to %s (Created=false, Deduplicated=true), got %+v", preIdeaID, dedupIdeaOut)
	}
	if got := countItems(); got != beforeCount {
		t.Fatalf("item count changed on Layer 2 idea words_hash: got %d, want %d", got, beforeCount)
	}

	// 3. Layer 2 words_hash for request door under a different dedup_key (no preexisting inbound link).
	reqWordsTicket := contract.ExternalTicket{
		ExternalID: "202",
		Title:      "Fix memory leak",
		Body:       "Leaks on reload",
		Kind:       "bug",
		Status:     "open",
		Reporter:   "carol",
	}
	reqWords := ComposeWords("gh", reqWordsTicket, nil, "", "")
	reqTitle := SanitizeTitle("gh", reqWordsTicket)
	var preReqWordsID string
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rec, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:        reqWords,
			Title:        reqTitle,
			Seat:         "build",
			IntakeSource: item.IntakeSourceRequest,
			Workflow:     item.SingleWorkerWorkflow,
			DenyList:     denyList,
			FiledBy:      "project:tillr/agent",
			DedupKey:     "other:202",
			Destination:  item.Destination{To: "last"},
			At:           now,
			By:           "project:tillr/agent",
			Via:          "tillr-bridge",
		})
		if err != nil {
			return err
		}
		var p struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(rec.Payload, &p); err != nil {
			return err
		}
		preReqWordsID = p.ItemID
		return nil
	}); err != nil {
		t.Fatalf("prefile request with words_hash: %v", err)
	}

	beforeCount = countItems()
	dedupReqWordsOut, err := eng.ingestTicket(ctx, reqWordsTicket, nil, "", "", "c202")
	if err != nil {
		t.Fatalf("ingestTicket request words_hash: %v", err)
	}
	if !dedupReqWordsOut.Deduplicated || dedupReqWordsOut.Created || dedupReqWordsOut.ItemID != preReqWordsID {
		t.Fatalf("expected Layer 2 request words_hash match to %s (Created=false, Deduplicated=true), got %+v", preReqWordsID, dedupReqWordsOut)
	}
	if got := countItems(); got != beforeCount {
		t.Fatalf("item count changed on Layer 2 request words_hash: got %d, want %d", got, beforeCount)
	}
}

func TestDefaultBackoffAndNewValidation(t *testing.T) {
	t.Parallel()
	if _, err := New(Options{}); err == nil {
		t.Fatal("expected error for missing store")
	}
	want := []time.Duration{
		5 * time.Second,
		5 * time.Second,
		15 * time.Second,
		45 * time.Second,
		135 * time.Second,
		300 * time.Second,
		300 * time.Second,
	}
	for i, w := range want {
		if got := DefaultBackoff(i); got != w {
			t.Fatalf("DefaultBackoff(%d) = %v, want %v", i, got, w)
		}
	}
}
