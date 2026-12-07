package intake

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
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
