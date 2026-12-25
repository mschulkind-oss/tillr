package intake

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/fakeadapter"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type loopStubClient struct {
	capsFn  func(ctx context.Context, cfg map[string]any, actor string) (contract.CapabilitiesResult, error)
	listFn  func(ctx context.Context, req contract.ListRequest) (contract.ListResult, error)
	watchFn func(ctx context.Context, req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error
	getFn   func(ctx context.Context, req contract.GetRequest) (contract.GetResult, error)
}

func (c *loopStubClient) Capabilities(ctx context.Context, cfg map[string]any, actor string) (contract.CapabilitiesResult, error) {
	if c.capsFn != nil {
		return c.capsFn(ctx, cfg, actor)
	}
	return contract.CapabilitiesResult{}, nil
}

func (c *loopStubClient) List(ctx context.Context, req contract.ListRequest) (contract.ListResult, error) {
	if c.listFn != nil {
		return c.listFn(ctx, req)
	}
	return contract.ListResult{}, nil
}

func (c *loopStubClient) Watch(ctx context.Context, req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error {
	if c.watchFn != nil {
		return c.watchFn(ctx, req, onEvent)
	}
	return nil
}

func (c *loopStubClient) Get(ctx context.Context, req contract.GetRequest) (contract.GetResult, error) {
	if c.getFn != nil {
		return c.getFn(ctx, req)
	}
	return contract.GetResult{}, errors.New("unexpected Get")
}

func TestDefaultBackoff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{0, 5 * time.Second},
		{1, 5 * time.Second},
		{2, 15 * time.Second},
		{3, 45 * time.Second},
		{4, 135 * time.Second},
		{5, 300 * time.Second},
		{10, 300 * time.Second},
	}
	for _, tc := range cases {
		if got := DefaultBackoff(tc.attempt); got != tc.want {
			t.Errorf("DefaultBackoff(%d) = %v, want %v", tc.attempt, got, tc.want)
		}
	}
}

func TestEngineSyncOutboundInertAndCursorExpiredRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)

	// Outbound bridge is inert for Sync.
	outbound := unitBridge("out")
	outbound.Mode = "outbound"
	engOut, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   outbound,
		Client: &loopStubClient{
			capsFn: func(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
				t.Fatal("Capabilities should not be called for outbound bridge")
				return contract.CapabilitiesResult{}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := engOut.Sync(ctx)
	if err != nil {
		t.Fatalf("outbound Sync error: %v", err)
	}
	if res.Mode != "inert" {
		t.Fatalf("outbound Sync mode = %q, want inert", res.Mode)
	}

	// Seed an expired cursor with a known timestamp.
	if err := saveCursor(ctx, st, "gh", "expired-cur", 1700000000000); err != nil {
		t.Fatal(err)
	}

	var listCalls []contract.ListRequest
	client := &loopStubClient{
		capsFn: func(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
			return contract.CapabilitiesResult{AdapterName: "gh", List: true, Get: true}, nil
		},
		listFn: func(_ context.Context, req contract.ListRequest) (contract.ListResult, error) {
			listCalls = append(listCalls, req)
			if req.SinceCursor == "expired-cur" {
				return contract.ListResult{}, &supervisor.AdapterExitError{
					ExitCode: contract.ExitNegative,
					HasErr:   true,
					Err:      contract.AdapterError{Code: contract.ErrorCodeCursorExpired, Message: "expired"},
				}
			}
			return contract.ListResult{
				Tickets:    []contract.ExternalTicket{{ExternalID: "GH-10"}},
				NextCursor: "cur-fresh",
			}, nil
		},
		getFn: func(_ context.Context, req contract.GetRequest) (contract.GetResult, error) {
			return contract.GetResult{
				Ticket: contract.ExternalTicket{
					ExternalID: req.ExternalID,
					Title:      "Recovered ticket",
					Body:       "From cursor_expired recovery",
					Kind:       "bug",
					Status:     "open",
					Reporter:   "alice",
				},
			}, nil
		},
	}

	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   unitBridge("gh"),
		Client:   client,
		Now:      func() time.Time { return time.UnixMilli(1700000005000).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err = eng.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync error: %v", err)
	}
	if !res.CursorExpired || res.ItemsCreated != 1 || res.Cursor != "cur-fresh" {
		t.Fatalf("unexpected Sync result: %+v", res)
	}
	if len(listCalls) != 2 {
		t.Fatalf("expected 2 List calls, got %d", len(listCalls))
	}
	if listCalls[1].SinceCursor != "" || listCalls[1].UpdatedSince == nil || listCalls[1].UpdatedSince.UnixMilli() != 1700000000000 {
		t.Fatalf("expected UpdatedSince recovery request, got %+v", listCalls[1])
	}
	cs, err := loadCursor(ctx, st, "gh")
	if err != nil {
		t.Fatal(err)
	}
	if cs.Cursor != "cur-fresh" {
		t.Fatalf("persisted cursor = %q, want cur-fresh", cs.Cursor)
	}
}

func TestRunWatchLoopCursorNotAdvancedOnProcessFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)

	if err := saveCursor(ctx, st, "gh", "cur-1", 1000); err != nil {
		t.Fatal(err)
	}

	var watchCursors []string
	var sleeps []time.Duration
	getAttempt := 0

	client := &loopStubClient{
		capsFn: func(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
			return contract.CapabilitiesResult{AdapterName: "gh", Watch: true, List: true, Get: true}, nil
		},
		watchFn: func(_ context.Context, req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error {
			watchCursors = append(watchCursors, req.SinceCursor)
			// Cycle 1: heartbeat advances cursor to cur-1b, then GH-20 fails in Get.
			if len(watchCursors) == 1 {
				if err := onEvent(contract.WatchEvent{EventType: contract.EventHeartbeat, Cursor: "cur-1b"}); err != nil {
					return err
				}
				// Echo-suppressed event should advance cursor without calling Get.
				if err := onEvent(contract.WatchEvent{
					EventType:  contract.EventTicketUpdated,
					ExternalID: "GH-SELF",
					Actor:      "project:tillr/agent",
					Cursor:     "cur-1c",
				}); err != nil {
					return err
				}
				return onEvent(contract.WatchEvent{
					EventType:  contract.EventTicketOpened,
					ExternalID: "GH-20",
					Actor:      "alice",
					Cursor:     "cur-2",
				})
			}
			// Cycle 2: must resume from cur-1c (not cur-2!), and now Get succeeds.
			return onEvent(contract.WatchEvent{
				EventType:  contract.EventTicketOpened,
				ExternalID: "GH-20",
				Actor:      "alice",
				Cursor:     "cur-2",
			})
		},
		getFn: func(_ context.Context, req contract.GetRequest) (contract.GetResult, error) {
			if req.ExternalID == "GH-SELF" {
				t.Fatal("Get should not be called for echo-suppressed event")
			}
			getAttempt++
			if getAttempt == 1 {
				return contract.GetResult{}, errors.New("transient get error")
			}
			return contract.GetResult{
				Ticket: contract.ExternalTicket{
					ExternalID: req.ExternalID,
					Title:      "Retried ticket",
					Body:       "Should succeed on retry",
					Kind:       "bug",
					Status:     "open",
					Reporter:   "alice",
				},
			}, nil
		},
	}

	eng, err := New(Options{
		RepoRoot:       repo,
		Store:          st,
		Bridge:         unitBridge("gh"),
		Client:         client,
		MaxWatchCycles: 2,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Watch(ctx); err != nil {
		t.Fatalf("Watch error: %v", err)
	}

	if len(watchCursors) != 2 || watchCursors[0] != "cur-1" || watchCursors[1] != "cur-1c" {
		t.Fatalf("watch SinceCursor sequence = %v, want [cur-1 cur-1c]", watchCursors)
	}
	cs, err := loadCursor(ctx, st, "gh")
	if err != nil {
		t.Fatal(err)
	}
	if cs.Cursor != "cur-2" || cs.ConsecutiveFailures != 0 {
		t.Fatalf("final cursor state = %+v, want cursor=cur-2 failures=0", cs)
	}
	if len(sleeps) != 1 || sleeps[0] != 5*time.Second {
		t.Fatalf("sleeps = %v, want [5s]", sleeps)
	}
}

func TestRunWatchLoopCursorExpiredAndExponentialBackoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)

	if err := saveCursor(ctx, st, "gh", "cur-old", 1000); err != nil {
		t.Fatal(err)
	}

	var watchCursors []string
	var sleeps []time.Duration
	watchCall := 0

	client := &loopStubClient{
		capsFn: func(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
			return contract.CapabilitiesResult{AdapterName: "gh", Watch: true, List: true, Get: false}, nil
		},
		watchFn: func(_ context.Context, req contract.WatchRequest, _ func(contract.WatchEvent) error) error {
			watchCall++
			watchCursors = append(watchCursors, req.SinceCursor)
			switch watchCall {
			case 1:
				return &supervisor.AdapterExitError{
					ExitCode: contract.ExitNegative,
					HasErr:   true,
					Err:      contract.AdapterError{Code: contract.ErrorCodeCursorExpired, Message: "expired"},
				}
			default:
				return &supervisor.AdapterExitError{
					ExitCode: contract.ExitExternal,
					HasErr:   true,
					Err:      contract.AdapterError{Code: "upstream_error", Message: "upstream 503"},
				}
			}
		},
		listFn: func(_ context.Context, req contract.ListRequest) (contract.ListResult, error) {
			return contract.ListResult{
				Tickets: []contract.ExternalTicket{{
					ExternalID: "GH-30",
					Title:      "Missed during watch",
					Body:       "Reconciled via list",
					Kind:       "task",
					Status:     "open",
					Reporter:   "bob",
				}},
				NextCursor: "cur-reconciled",
			}, nil
		},
	}

	eng, err := New(Options{
		RepoRoot:       repo,
		Store:          st,
		Bridge:         unitBridge("gh"),
		Client:         client,
		MaxWatchCycles: 4,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = eng.Watch(ctx)
	if err == nil {
		t.Fatal("expected ExitExternal error after MaxWatchCycles")
	}

	if len(watchCursors) != 4 || watchCursors[0] != "cur-old" || watchCursors[1] != "cur-reconciled" {
		t.Fatalf("watch cursors = %v, want cur-old then cur-reconciled", watchCursors)
	}
	// Cycles 2, 3, 4 hit ExitExternal -> backoff 5s, 15s (cycle 4 hits MaxWatchCycles before sleeping).
	if len(sleeps) != 2 || sleeps[0] != 5*time.Second || sleeps[1] != 15*time.Second {
		t.Fatalf("backoff sleeps = %v, want [5s 15s]", sleeps)
	}
	cs, err := loadCursor(ctx, st, "gh")
	if err != nil {
		t.Fatal(err)
	}
	if cs.Cursor != "cur-reconciled" || cs.ConsecutiveFailures != 3 {
		t.Fatalf("cursor state = %+v, want cursor=cur-reconciled consecutive_failures=3", cs)
	}
}

func TestRunPollLoopAndFatalExit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupUnitTestRepoAndStore(t)

	bridge := unitBridge("poll")
	bridge.PollIntervalSeconds = 12

	var sleeps []time.Duration
	listCall := 0
	client := &loopStubClient{
		capsFn: func(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
			return contract.CapabilitiesResult{AdapterName: "poll", Watch: false, List: true, Get: false}, nil
		},
		listFn: func(_ context.Context, req contract.ListRequest) (contract.ListResult, error) {
			listCall++
			switch listCall {
			case 1:
				return contract.ListResult{NextCursor: "p-1"}, nil
			case 2:
				return contract.ListResult{}, &supervisor.AdapterExitError{ExitCode: contract.ExitExternal}
			default:
				return contract.ListResult{}, &supervisor.AdapterExitError{ExitCode: contract.ExitIncompatible}
			}
		},
	}

	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   bridge,
		Client:   client,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = eng.Watch(ctx)
	var exitErr *supervisor.AdapterExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode != contract.ExitIncompatible {
		t.Fatalf("expected ExitIncompatible, got %v", err)
	}
	if len(sleeps) != 2 || sleeps[0] != 12*time.Second || sleeps[1] != 5*time.Second {
		t.Fatalf("poll sleeps = %v, want [12s 5s]", sleeps)
	}

	// Unsupported watch+list returns error.
	engUnsupported, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   unitBridge("none"),
		Client: &loopStubClient{
			capsFn: func(context.Context, map[string]any, string) (contract.CapabilitiesResult, error) {
				return contract.CapabilitiesResult{AdapterName: "none", Watch: false, List: false}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engUnsupported.Watch(ctx); err == nil {
		t.Fatal("expected error when adapter supports neither watch nor list")
	}
}

// fakeClient bridges intake.AdapterClient directly to fakeadapter.Adapter
// (plus scripted watch streams/errors) for fast deterministic unit tests.
type fakeClient struct {
	mu           sync.Mutex
	adapter      *fakeadapter.Adapter
	watchScript  []func(req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error
	watchCalls   int
	listCalls    int
	getCalls     int
	lastListReq  contract.ListRequest
	lastWatchReq contract.WatchRequest
}

func newFakeClient() *fakeClient {
	return &fakeClient{adapter: fakeadapter.New()}
}

func (c *fakeClient) runFake(op, reqKind string, reqPayload any, respKind string, respDst any) error {
	rawReq, err := contract.EncodeEnvelope(reqKind, reqPayload, contract.EnvelopeOptions{})
	if err != nil {
		return err
	}
	var out, errBuf bytes.Buffer
	code := c.adapter.RunCLI([]string{op}, bytes.NewReader(rawReq), &out, &errBuf)
	if code != contract.ExitOK {
		aeErr := &supervisor.AdapterExitError{ExitCode: code, Stderr: errBuf.String()}
		if code == contract.ExitNegative {
			if ae, derr := contract.DecodeError(bytes.TrimSpace(out.Bytes())); derr == nil {
				aeErr.Err = ae
				aeErr.HasErr = true
			}
		}
		return aeErr
	}
	_, err = contract.DecodeEnvelope(bytes.TrimSpace(out.Bytes()), respKind, respDst)
	return err
}

func (c *fakeClient) Capabilities(ctx context.Context, cfg map[string]any, actor string) (contract.CapabilitiesResult, error) {
	var res contract.CapabilitiesResult
	err := c.runFake(contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{
		Config: cfg,
		Actor:  actor,
	}, contract.KindCapabilitiesResult, &res)
	return res, err
}

func (c *fakeClient) List(ctx context.Context, req contract.ListRequest) (contract.ListResult, error) {
	c.mu.Lock()
	c.listCalls++
	c.lastListReq = req
	c.mu.Unlock()
	var res contract.ListResult
	err := c.runFake(contract.OpList, contract.KindListRequest, req, contract.KindListResult, &res)
	return res, err
}

func (c *fakeClient) Watch(ctx context.Context, req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error {
	c.mu.Lock()
	idx := c.watchCalls
	c.watchCalls++
	c.lastWatchReq = req
	var fn func(contract.WatchRequest, func(contract.WatchEvent) error) error
	if idx < len(c.watchScript) {
		fn = c.watchScript[idx]
	}
	c.mu.Unlock()
	if fn != nil {
		return fn(req, onEvent)
	}
	rawReq, err := contract.EncodeEnvelope(contract.KindWatchRequest, req, contract.EnvelopeOptions{})
	if err != nil {
		return err
	}
	var out, errBuf bytes.Buffer
	code := c.adapter.RunCLI([]string{contract.OpWatch}, bytes.NewReader(rawReq), &out, &errBuf)
	scanner := bufio.NewScanner(&out)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if code == contract.ExitNegative {
			if ae, derr := contract.DecodeError(line); derr == nil {
				return &supervisor.AdapterExitError{ExitCode: code, Stderr: errBuf.String(), Err: ae, HasErr: true}
			}
		}
		var evt contract.WatchEvent
		if _, err := contract.DecodeEnvelope(line, contract.KindEvent, &evt); err != nil {
			return err
		}
		if err := onEvent(evt); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if code != contract.ExitOK {
		return &supervisor.AdapterExitError{ExitCode: code, Stderr: errBuf.String()}
	}
	return nil
}

func (c *fakeClient) Get(ctx context.Context, req contract.GetRequest) (contract.GetResult, error) {
	c.mu.Lock()
	c.getCalls++
	c.mu.Unlock()
	var res contract.GetResult
	err := c.runFake(contract.OpGet, contract.KindGetRequest, req, contract.KindGetResult, &res)
	return res, err
}

func setupTestRepoAndStore(t *testing.T) (string, *store.Store) {
	t.Helper()
	return setupUnitTestRepoAndStore(t)
}

func defaultBridge(name string) settings.TicketBridge {
	return settings.TicketBridge{
		Name:                       name,
		Adapter:                    []string{"fake"},
		Mode:                       "bidirectional",
		Actor:                      "project:tillr/agent",
		PollIntervalSeconds:        60,
		TimeoutSeconds:             30,
		WatchHeartbeatSeconds:      60,
		WatchSilenceTimeoutSeconds: 180,
		MaxOutboxAttempts:          10,
		DefaultDoor:                DoorIdea,
	}
}

func seedFakeTicket(t *testing.T, fc *fakeClient, ticket contract.ExternalTicket, comments ...contract.ExternalComment) {
	t.Helper()
	// Use File or direct RunCLI? We can seed via File or Update, or add via RunCLI File + adjust.
	// Wait: fakeClient is in package intake, and fakeadapter.Adapter has unexported state;
	// let's use RunCLI(OpFile) to create tickets, or let's add a helper or use OpFile!
	// OpFile sets Kind, Title, Body, Labels, Priority, TargetProject, Actor (as Reporter).
	req := contract.FileRequest{
		TargetProject: ticket.Project,
		Title:         ticket.Title,
		Body:          ticket.Body,
		Kind:          ticket.Kind,
		Priority:      ticket.Priority,
		Labels:        ticket.Labels,
		Actor:         ticket.Reporter,
	}
	var res contract.FileResult
	if err := fc.runFake(contract.OpFile, contract.KindFileRequest, req, contract.KindFileResult, &res); err != nil {
		t.Fatalf("seed ticket %q: %v", ticket.Title, err)
	}
	for _, cm := range comments {
		uReq := contract.UpdateRequest{
			ExternalID:       res.ExternalID,
			Actor:            cm.Actor,
			Comment:          cm.Body,
			ReplyToCommentID: cm.ParentCommentID,
		}
		var uRes contract.UpdateResult
		if err := fc.runFake(contract.OpUpdate, contract.KindUpdateRequest, uReq, contract.KindUpdateResult, &uRes); err != nil {
			t.Fatalf("seed comment on %s: %v", res.ExternalID, err)
		}
	}
}

func TestRoutingRequestIdeaAndTriage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupTestRepoAndStore(t)
	fc := newFakeClient()

	// FAKE-1 is seeded by fakeadapter with kind="bug", labels=["tillr:request"].
	// Seed an idea ticket (kind="feature"), an untyped ticket, and a tillr:idea labeled bug.
	seedFakeTicket(t, fc, contract.ExternalTicket{
		Project:  "tillr",
		Title:    "Add dark mode to observatory",
		Body:     "Proposal for dark mode.",
		Kind:     "feature",
		Reporter: "user/bob",
	})
	seedFakeTicket(t, fc, contract.ExternalTicket{
		Project:  "tillr",
		Title:    "Untyped ticket",
		Body:     "Needs routing via default_door.",
		Kind:     "",
		Reporter: "user/carol",
	})

	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   defaultBridge("flapboard"),
		Client:   fc,
		Now:      func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := eng.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if res.TicketsSeen != 3 || res.ItemsCreated != 3 {
		t.Fatalf("SyncResult = %+v, want seen=3 created=3", res)
	}

	// Verify atomic items + external_ticket_links + external_ticket_outbox + cursor.
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var linkCount int
		if err := r.QueryRow(`SELECT count(*) FROM external_ticket_links WHERE bridge_name='flapboard' AND direction='inbound' AND active=1`).Scan(&linkCount); err != nil {
			return err
		}
		if linkCount != 3 {
			t.Fatalf("active inbound links = %d, want 3", linkCount)
		}

		// FAKE-1 -> request
		var itemID1, src1, dedup1 string
		if err := r.QueryRow(`
			SELECT i.item_id, i.intake_source, rw.dedup_key
			FROM external_ticket_links l
			JOIN items i USING(item_id)
			JOIN request_words rw USING(item_id)
			WHERE l.external_id = 'FAKE-1'`).Scan(&itemID1, &src1, &dedup1); err != nil {
			return fmt.Errorf("query FAKE-1: %w", err)
		}
		if src1 != "request" || dedup1 != "bridge:flapboard:FAKE-1" {
			t.Fatalf("FAKE-1 src=%q dedup=%q", src1, dedup1)
		}

		// FAKE-2 (feature) and FAKE-3 (untyped with default_door=idea) -> idea
		for _, extID := range []string{"FAKE-2", "FAKE-3"} {
			var src string
			if err := r.QueryRow(`SELECT i.intake_source FROM external_ticket_links l JOIN items i USING(item_id) WHERE l.external_id=?`, extID).Scan(&src); err != nil {
				return fmt.Errorf("query %s: %w", extID, err)
			}
			if src != "idea" {
				t.Fatalf("%s intake_source=%q, want idea", extID, src)
			}
		}

		// Outbox has 3 triaged entries with deterministic idempotency keys.
		var outboxCount int
		if err := r.QueryRow(`SELECT count(*) FROM external_ticket_outbox WHERE bridge_name='flapboard' AND operation='update' AND state='pending'`).Scan(&outboxCount); err != nil {
			return err
		}
		if outboxCount != 3 {
			t.Fatalf("outboxCount = %d, want 3", outboxCount)
		}

		var payloadJSON, idemKey, outItemID string
		if err := r.QueryRow(`SELECT item_id, payload_json, idempotency_key FROM external_ticket_outbox WHERE external_id='FAKE-1'`).Scan(&outItemID, &payloadJSON, &idemKey); err != nil {
			return err
		}
		wantIdem := wantOutboundKey("triage", "flapboard", "FAKE-1", "lnk-flapboard-FAKE-1-"+itemID1)
		if idemKey != wantIdem {
			t.Fatalf("idemKey=%q, want %q", idemKey, wantIdem)
		}
		var upReq contract.UpdateRequest
		if err := json.Unmarshal([]byte(payloadJSON), &upReq); err != nil {
			return err
		}
		if upReq.Status != contract.StatusTriaged || upReq.TillrItemID != itemID1 {
			t.Fatalf("outbox payload = %+v", upReq)
		}

		// D-ETB14: each queued triage comment names its door, never an internal item ID.
		for extID, wantComment := range map[string]string{
			"FAKE-1": "Triaged into tillr (request).",
			"FAKE-2": "Triaged into tillr (idea).",
			"FAKE-3": "Triaged into tillr (idea).",
		} {
			var raw string
			if err := r.QueryRow(`SELECT payload_json FROM external_ticket_outbox WHERE external_id=? AND operation='update'`, extID).Scan(&raw); err != nil {
				return err
			}
			var req contract.UpdateRequest
			if err := json.Unmarshal([]byte(raw), &req); err != nil {
				return err
			}
			if req.Comment != wantComment {
				t.Fatalf("%s triage comment = %q, want %q", extID, req.Comment, wantComment)
			}
		}

		var cursor string
		if err := r.QueryRow(`SELECT cursor FROM external_ticket_cursors WHERE bridge_name='flapboard'`).Scan(&cursor); err != nil {
			return err
		}
		if cursor == "" {
			t.Fatal("expected persisted cursor")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type stubTriageRunner struct {
	dec TriageDecision
	err error
}

func (s stubTriageRunner) Triage(ctx context.Context, bridge string, ticket contract.ExternalTicket, comments []contract.ExternalComment) (TriageDecision, error) {
	return s.dec, s.err
}

func TestDefaultDoorTriage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupTestRepoAndStore(t)
	fc := newFakeClient()
	// Remove FAKE-1 by testing with a fresh ticket, or let FAKE-1 route via tillr:request and FAKE-2 via triage.
	seedFakeTicket(t, fc, contract.ExternalTicket{
		Project:  "tillr",
		Title:    "Ambiguous report",
		Body:     "Could be duplicate.",
		Kind:     "",
		Reporter: "user/dave",
	})

	b := defaultBridge("flapboard")
	b.DefaultDoor = DoorTriage
	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   b,
		Client:   fc,
		Triage:   stubTriageRunner{dec: TriageDecision{Action: "decline", DuplicateOf: "item-99", Reason: "already fixed"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.ItemsCreated != 1 || res.Declined != 1 {
		t.Fatalf("SyncResult = %+v, want created=1 (FAKE-1) declined=1 (FAKE-2)", res)
	}
}

func TestDefaultDoorRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupTestRepoAndStore(t)
	fc := newFakeClient()

	seedFakeTicket(t, fc, contract.ExternalTicket{
		Project:  "tillr",
		Title:    "Untyped ticket routed via default_door=request",
		Body:     "Should route to request.",
		Kind:     "",
		Reporter: "user/eve",
	})

	b := defaultBridge("flapboard")
	b.DefaultDoor = DoorRequest
	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   b,
		Client:   fc,
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := eng.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if res.TicketsSeen != 2 || res.ItemsCreated != 2 {
		t.Fatalf("SyncResult = %+v, want seen=2 created=2", res)
	}

	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var src string
		if err := r.QueryRow(`
			SELECT i.intake_source
			FROM external_ticket_links l
			JOIN items i USING(item_id)
			WHERE l.external_id = 'FAKE-2'`).Scan(&src); err != nil {
			return err
		}
		if src != DoorRequest {
			t.Fatalf("FAKE-2 intake_source = %q, want %q", src, DoorRequest)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEchoSuppressionAndThreeLayerDedup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupTestRepoAndStore(t)
	fc := newFakeClient()

	// Seed a self-authored ticket (echo suppression).
	seedFakeTicket(t, fc, contract.ExternalTicket{
		Project:  "tillr",
		Title:    "Self-filed outbound ticket",
		Body:     "Should be echo-suppressed.",
		Kind:     "bug",
		Reporter: "project:tillr/agent",
	})

	b := defaultBridge("flapboard")
	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   b,
		Client:   fc,
	})
	if err != nil {
		t.Fatal(err)
	}

	// First sync: FAKE-1 created, FAKE-2 echo-suppressed.
	res1, err := eng.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res1.ItemsCreated != 1 || res1.EchoSuppressed != 1 {
		t.Fatalf("res1 = %+v, want created=1 echo=1", res1)
	}

	// Second sync: FAKE-1 deduplicated (Layer 1), FAKE-2 echo-suppressed.
	res2, err := eng.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res2.ItemsCreated != 0 || res2.Deduplicated != 1 || res2.EchoSuppressed != 1 {
		t.Fatalf("res2 = %+v, want created=0 dedup=1 echo=1", res2)
	}

	// Layer 2: Delete external_ticket_links row for FAKE-1 (leaving items + request_words.dedup_key intact),
	// and seed an idea ticket (FAKE-3) whose link we also delete (leaving ideas.words_hash intact).
	var fake1ItemID string
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM external_ticket_links WHERE external_id='FAKE-1' AND active=1`).Scan(&fake1ItemID)
	}); err != nil {
		t.Fatal(err)
	}
	seedFakeTicket(t, fc, contract.ExternalTicket{
		Project:  "tillr",
		Title:    "Layer 2 idea dedup",
		Body:     "Words hash deduplication check.",
		Kind:     "feature",
		Reporter: "user/bob",
	})
	if resIdea, err := eng.Sync(ctx); err != nil {
		t.Fatalf("Sync FAKE-3: %v", err)
	} else if resIdea.ItemsCreated != 1 {
		t.Fatalf("resIdea = %+v, want ItemsCreated=1", resIdea)
	}
	var fake3ItemID string
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM external_ticket_links WHERE external_id='FAKE-3' AND active=1`).Scan(&fake3ItemID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM external_ticket_links WHERE external_id IN ('FAKE-1', 'FAKE-3')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resLayer2, err := eng.Sync(ctx)
	if err != nil {
		t.Fatalf("Layer 2 Sync: %v", err)
	}
	if resLayer2.ItemsCreated != 0 || resLayer2.Deduplicated != 2 || resLayer2.EchoSuppressed != 1 {
		t.Fatalf("resLayer2 = %+v, want created=0 dedup=2 echo=1", resLayer2)
	}
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var got1, got3 string
		if err := r.QueryRow(`SELECT item_id FROM external_ticket_links WHERE external_id='FAKE-1' AND active=1`).Scan(&got1); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT item_id FROM external_ticket_links WHERE external_id='FAKE-3' AND active=1`).Scan(&got3); err != nil {
			return err
		}
		if got1 != fake1ItemID || got3 != fake3ItemID {
			t.Fatalf("Layer 2 relinked to (%s, %s), want (%s, %s)", got1, got3, fake1ItemID, fake3ItemID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Layer 3: Mark FAKE-1's linked item as 'landed' and seed landings table.
	var firstItemID string
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if err := tx.Reader().QueryRow(`SELECT item_id FROM external_ticket_links WHERE external_id='FAKE-1' AND active=1`).Scan(&firstItemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, firstItemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS landings (landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, result TEXT NOT NULL, trunk_after TEXT NOT NULL, event_seq INTEGER NOT NULL DEFAULT 0)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings (landing_id, item_id, result, trunk_after, event_seq) VALUES ('land-1', ?, 'landed', 'abc1234deadbeef', 1)`, firstItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Mark FAKE-1 resolved upstream first: new comment on resolved+landed ticket must NOT re-file.
	if err := fc.runFake(contract.OpUpdate, contract.KindUpdateRequest, contract.UpdateRequest{
		ExternalID: "FAKE-1",
		Actor:      "user/alice",
		Status:     contract.StatusResolved,
		Comment:    "Thanks!",
		CommitSHA:  "abc1234deadbeef",
	}, contract.KindUpdateResult, &contract.UpdateResult{}); err != nil {
		t.Fatal(err)
	}
	res3, err := eng.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res3.ItemsCreated != 0 || res3.Reopened != 0 {
		t.Fatalf("resolved+landed should not refile: %+v", res3)
	}

	// Now reopen FAKE-1 upstream (status = "open"): must deactivate old link and file follow-up item referencing prior item_id + SHA.
	// Note: fakeadapter's OpUpdate validates ValidStatus, so let's add a comment and update status via OpList/Get?
	// Wait: fakeadapter ValidStatus only allows canonical statuses (triaged, in_progress, needs_info, resolved, declined),
	// whereas inbound open tickets have status "open". Let's add a test ticket via File (status="open") or
	// test reopened-after-landed directly via ingestTicket with status="open"!
	var getRes contract.GetResult
	if err := fc.runFake(contract.OpGet, contract.KindGetRequest, contract.GetRequest{
		ExternalID:      "FAKE-1",
		IncludeComments: true,
	}, contract.KindGetResult, &getRes); err != nil {
		t.Fatal(err)
	}
	getRes.Ticket.Status = "open"
	getRes.Comments = append(getRes.Comments, contract.ExternalComment{
		CommentID: "c-reopen",
		Actor:     "user/alice",
		Body:      "Still failing on edge case.",
	})
	out, err := eng.ingestTicket(ctx, getRes.Ticket, getRes.Comments, "", "", "1:99")
	if err != nil {
		t.Fatalf("ingest reopened: %v", err)
	}
	if !out.Created || !out.Reopened || out.ItemID == "" || out.ItemID == firstItemID {
		t.Fatalf("reopened outcome = %+v, want new item != %s", out, firstItemID)
	}

	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var oldActive int
		if err := r.QueryRow(`SELECT active FROM external_ticket_links WHERE item_id = ?`, firstItemID).Scan(&oldActive); err != nil {
			return err
		}
		if oldActive != 0 {
			t.Fatalf("old link active = %d, want 0", oldActive)
		}
		var words string
		if err := r.QueryRow(`SELECT CAST(words AS TEXT) FROM request_words WHERE item_id = ?`, out.ItemID).Scan(&words); err != nil {
			return err
		}
		if !strings.Contains(words, firstItemID) || !strings.Contains(words, "abc1234deadbeef") {
			t.Fatalf("follow-up words missing prior item_id or landed SHA: %s", words)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWatchCursorExpiredReconciliationAndBackoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupTestRepoAndStore(t)
	fc := newFakeClient()

	// Pre-seed an expired cursor in external_ticket_cursors.
	if err := saveCursor(ctx, st, "flapboard", "expired", 1000); err != nil {
		t.Fatal(err)
	}

	var sleeps []time.Duration
	fc.watchScript = []func(contract.WatchRequest, func(contract.WatchEvent) error) error{
		// Cycle 1: watch returns ExitExternal -> triggers backoff 5s.
		func(req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error {
			return &supervisor.AdapterExitError{ExitCode: contract.ExitExternal, Stderr: "network blip"}
		},
		// Cycle 2: watch returns ExitExternal -> triggers backoff 15s.
		func(req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error {
			return &supervisor.AdapterExitError{ExitCode: contract.ExitExternal, Stderr: "network blip 2"}
		},
		// Cycle 3: watch returns cursor_expired -> triggers explicit list reconciliation.
		func(req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error {
			return &supervisor.AdapterExitError{
				ExitCode: contract.ExitNegative,
				HasErr:   true,
				Err:      contract.AdapterError{Code: contract.ErrorCodeCursorExpired, Message: "expired"},
			}
		},
		// Cycle 4: watch receives echo-suppressed event + real ticket event, then exits cleanly.
		func(req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error {
			if req.SinceCursor != "1:1" {
				return fmt.Errorf("expected reconciled cursor 1:1, got %q", req.SinceCursor)
			}
			if err := onEvent(contract.WatchEvent{
				EventType:  contract.EventCommentAdded,
				Cursor:     "1:2",
				ExternalID: "FAKE-1",
				Actor:      "project:tillr/agent", // self-actor: must be echo-suppressed
				Timestamp:  time.Now().UTC(),
			}); err != nil {
				return err
			}
			return onEvent(contract.WatchEvent{
				EventType: contract.EventHeartbeat,
				Cursor:    "1:3",
				Timestamp: time.Now().UTC(),
			})
		},
	}

	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   defaultBridge("flapboard"),
		Client:   fc,
		Sleep: func(ctx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		MaxWatchCycles: 4,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.Watch(ctx); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if len(sleeps) < 2 || sleeps[0] != 5*time.Second || sleeps[1] != 15*time.Second {
		t.Fatalf("sleeps = %v, want [5s 15s ...]", sleeps)
	}
	if fc.listCalls != 2 {
		t.Fatalf("listCalls = %d, want 2 (1 expired-cursor attempt + 1 explicit list reconciliation)", fc.listCalls)
	}
	cs, err := loadCursor(ctx, st, "flapboard")
	if err != nil {
		t.Fatal(err)
	}
	if cs.Cursor != "1:3" || cs.ConsecutiveFailures != 0 {
		t.Fatalf("final cursor state = %+v, want cursor=1:3 failures=0", cs)
	}
}

func TestListPollingWhenWatchDisabled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, st := setupTestRepoAndStore(t)
	fc := newFakeClient()
	fc.adapter.Capabilities.Watch = false

	b := defaultBridge("gh-issues")
	b.PollIntervalSeconds = 42

	var sleeps []time.Duration
	eng, err := New(Options{
		RepoRoot: repo,
		Store:    st,
		Bridge:   b,
		Client:   fc,
		Sleep: func(ctx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		MaxWatchCycles: 2,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.Watch(ctx); err != nil {
		t.Fatalf("Watch (poll mode): %v", err)
	}
	if fc.listCalls != 2 {
		t.Fatalf("listCalls = %d, want 2", fc.listCalls)
	}
	if len(sleeps) == 0 || sleeps[0] != 42*time.Second {
		t.Fatalf("sleeps = %v, want 42s poll interval", sleeps)
	}
}

func TestDefaultBackoffBounds(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		5 * time.Second,
		15 * time.Second,
		45 * time.Second,
		135 * time.Second,
		300 * time.Second,
		300 * time.Second,
	}
	for i, w := range want {
		if got := DefaultBackoff(i + 1); got != w {
			t.Fatalf("DefaultBackoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func TestComposeWordsTruncatesOldestNonRootComments(t *testing.T) {
	t.Parallel()
	t.Helper()
	tkt := contract.ExternalTicket{
		ExternalID: "T-99",
		Title:      "Huge thread",
		Body:       "Short body.",
		Reporter:   "user/alice",
	}
	big := strings.Repeat("x", 100*1024)
	comments := []contract.ExternalComment{
		{CommentID: "c1-root", Actor: "user/alice", Body: "root comment"},
		{CommentID: "c2-old", Actor: "user/bob", Body: big},
		{CommentID: "c3-old2", Actor: "user/bob", Body: big},
		{CommentID: "c4-new", Actor: "user/carol", Body: big},
	}
	words := ComposeWords("flapboard", tkt, comments, "", "")
	if len(words) > 256*1024 {
		t.Fatalf("len(words) = %d, exceeds 256 KiB", len(words))
	}
	s := string(words)
	if !strings.Contains(s, "c1-root") || !strings.Contains(s, "c4-new") || !strings.Contains(s, "truncated") {
		t.Fatalf("expected root comment, newest comment, and truncation notice")
	}
	if strings.Contains(s, "c2-old") {
		t.Fatalf("expected oldest non-root comment c2-old to be truncated")
	}
	if _, err := json.Marshal(string(words)); err != nil {
		t.Fatal(err)
	}
}
