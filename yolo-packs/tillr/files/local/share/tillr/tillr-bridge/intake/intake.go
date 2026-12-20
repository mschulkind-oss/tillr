package intake

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	defaultListLimit  = 100
	minBackoffSeconds = 5
	maxBackoffSeconds = 300
)

// AdapterClient abstracts the subset of adapter operations required by the inbound intake engine.
type AdapterClient interface {
	Capabilities(ctx context.Context, cfg map[string]any, actor string) (contract.CapabilitiesResult, error)
	List(ctx context.Context, req contract.ListRequest) (contract.ListResult, error)
	Watch(ctx context.Context, req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error
	Get(ctx context.Context, req contract.GetRequest) (contract.GetResult, error)
}

// SupervisorClient adapts *supervisor.Supervisor to AdapterClient.
type SupervisorClient struct {
	Sup *supervisor.Supervisor
}

func (c *SupervisorClient) Capabilities(ctx context.Context, cfg map[string]any, actor string) (contract.CapabilitiesResult, error) {
	var res contract.CapabilitiesResult
	err := c.Sup.RunUnary(ctx, contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{
		Config: cfg,
		Actor:  actor,
	}, contract.KindCapabilitiesResult, &res)
	return res, err
}

func (c *SupervisorClient) List(ctx context.Context, req contract.ListRequest) (contract.ListResult, error) {
	var res contract.ListResult
	err := c.Sup.RunUnary(ctx, contract.OpList, contract.KindListRequest, req, contract.KindListResult, &res)
	return res, err
}

func (c *SupervisorClient) Watch(ctx context.Context, req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error {
	return c.Sup.RunWatch(ctx, req, onEvent)
}

func (c *SupervisorClient) Get(ctx context.Context, req contract.GetRequest) (contract.GetResult, error) {
	var res contract.GetResult
	err := c.Sup.RunUnary(ctx, contract.OpGet, contract.KindGetRequest, req, contract.KindGetResult, &res)
	return res, err
}

// TriageDecision is the versioned output of one read-only triage seat run.
type TriageDecision struct {
	Route         string   `json:"route"`
	Kind          string   `json:"kind,omitempty"`
	Reason        string   `json:"reason"`
	CanonicalRef  string   `json:"canonical_ref,omitempty"`
	DuplicateRefs []string `json:"duplicate_refs,omitempty"`
	NextActor     string   `json:"next_actor"`
	Question      string   `json:"question,omitempty"`
	Title         string   `json:"title,omitempty"`
	Criteria      []string `json:"criteria,omitempty"`
	Execution     string   `json:"execution,omitempty"`
	RouteVersion  int64    `json:"route_version"`
	ClaimToken    string   `json:"claim_token,omitempty"`

	// Action and DuplicateOf are accepted only for compatibility with persisted
	// Slice 1 runners. New decisions must use Route and CanonicalRef.
	Action      string `json:"action,omitempty"`
	DuplicateOf string `json:"duplicate_of,omitempty"`
}

// TriageRunner dispatches a read-only triage seat run for untyped tickets when default_door == "triage".
type TriageRunner interface {
	Triage(ctx context.Context, bridge string, ticket contract.ExternalTicket, comments []contract.ExternalComment) (TriageDecision, error)
}

// TriageRunnerWithCandidates is implemented by seats that compare a report with
// current open work. The base interface remains compatible with older seats.
type TriageRunnerWithCandidates interface {
	TriageWithCandidates(ctx context.Context, bridge string, ticket contract.ExternalTicket, comments []contract.ExternalComment, candidates []TriageCandidate) (TriageDecision, error)
}

// Options configures an inbound intake Engine for one [[tickets.bridge]].
type Options struct {
	RepoRoot       string
	Store          *store.Store
	Bridge         settings.TicketBridge
	Client         AdapterClient
	Triage         TriageRunner
	Now            func() time.Time
	Backoff        func(attempt int) time.Duration
	Sleep          func(ctx context.Context, d time.Duration) error
	MaxWatchCycles int
	OnError        func(err error)
}

// SyncResult summarizes one inbound sync or list reconciliation pass.
type SyncResult struct {
	BridgeName     string `json:"bridge_name"`
	Mode           string `json:"mode"`
	TicketsSeen    int    `json:"tickets_seen"`
	ItemsCreated   int    `json:"items_created"`
	Deduplicated   int    `json:"deduplicated"`
	EchoSuppressed int    `json:"echo_suppressed"`
	Reopened       int    `json:"reopened"`
	Declined       int    `json:"declined"`
	Cursor         string `json:"cursor,omitempty"`
	CursorExpired  bool   `json:"cursor_expired,omitempty"`
}

// Engine drives inbound ticket ingestion for one configured bridge.
type Engine struct {
	repoRoot       string
	store          *store.Store
	bridge         settings.TicketBridge
	client         AdapterClient
	triage         TriageRunner
	now            func() time.Time
	backoff        func(attempt int) time.Duration
	sleep          func(ctx context.Context, d time.Duration) error
	maxWatchCycles int
	onError        func(err error)
}

// DefaultBackoff returns bounded exponential backoff: 5s, 15s, 45s, 135s, capped at 300s.
func DefaultBackoff(attempt int) time.Duration {
	if attempt <= 1 {
		return minBackoffSeconds * time.Second
	}
	secs := minBackoffSeconds
	for i := 1; i < attempt; i++ {
		secs *= 3
		if secs >= maxBackoffSeconds {
			return maxBackoffSeconds * time.Second
		}
	}
	return time.Duration(secs) * time.Second
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// New constructs an inbound intake Engine.
func New(opts Options) (*Engine, error) {
	if opts.Store == nil {
		return nil, errors.New("intake: store is required")
	}
	if opts.Client == nil {
		return nil, errors.New("intake: adapter client is required")
	}
	if opts.Bridge.Name == "" {
		return nil, errors.New("intake: bridge name is required")
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	if opts.Backoff == nil {
		opts.Backoff = DefaultBackoff
	}
	if opts.Sleep == nil {
		opts.Sleep = defaultSleep
	}
	return &Engine{
		repoRoot:       opts.RepoRoot,
		store:          opts.Store,
		bridge:         opts.Bridge,
		client:         opts.Client,
		triage:         opts.Triage,
		now:            opts.Now,
		backoff:        opts.Backoff,
		sleep:          opts.Sleep,
		maxWatchCycles: opts.MaxWatchCycles,
		onError:        opts.OnError,
	}, nil
}

func (e *Engine) supportsInbound() bool {
	return e.bridge.Mode == "" || e.bridge.Mode == "inbound" || e.bridge.Mode == "bidirectional"
}

// Sync performs one explicit inbound list pass (recovering from cursor_expired if needed)
// and persists the resulting cursor in external_ticket_cursors.
func (e *Engine) Sync(ctx context.Context) (SyncResult, error) {
	if !e.supportsInbound() {
		return SyncResult{BridgeName: e.bridge.Name, Mode: "inert"}, nil
	}
	caps, err := e.client.Capabilities(ctx, e.bridge.Config, e.bridge.Actor)
	if err != nil {
		_ = recordCursorError(ctx, e.store, e.bridge.Name, err.Error(), e.now().UTC().UnixMilli())
		return SyncResult{}, err
	}
	if !caps.List {
		return SyncResult{}, fmt.Errorf("intake: bridge %q adapter %q does not support list", e.bridge.Name, caps.AdapterName)
	}
	return e.syncList(ctx, "list", caps.Get)
}

func (e *Engine) syncList(ctx context.Context, mode string, useGet bool) (SyncResult, error) {
	cs, err := loadCursor(ctx, e.store, e.bridge.Name)
	if err != nil {
		return SyncResult{}, err
	}

	res := SyncResult{
		BridgeName: e.bridge.Name,
		Mode:       mode,
		Cursor:     cs.Cursor,
	}

	listRes, err := e.client.List(ctx, contract.ListRequest{
		Config:      e.bridge.Config,
		SinceCursor: cs.Cursor,
		Limit:       defaultListLimit,
	})
	if err != nil {
		if isCursorExpired(err) {
			res.CursorExpired = true
			var updatedSince *time.Time
			if cs.UpdatedAt > 0 {
				t := time.UnixMilli(cs.UpdatedAt).UTC()
				updatedSince = &t
			}
			listRes, err = e.client.List(ctx, contract.ListRequest{
				Config:       e.bridge.Config,
				UpdatedSince: updatedSince,
				Limit:        defaultListLimit,
			})
		}
		if err != nil {
			_ = recordCursorError(ctx, e.store, e.bridge.Name, err.Error(), e.now().UTC().UnixMilli())
			return res, err
		}
	}

	for _, t := range listRes.Tickets {
		res.TicketsSeen++
		var out ticketOutcome
		if useGet {
			out, err = e.processTicketID(ctx, t.ExternalID, "", "", t.Cursor)
		} else {
			out, err = e.ingestTicket(ctx, t, nil, "", "", t.Cursor)
		}
		if err != nil {
			_ = recordCursorError(ctx, e.store, e.bridge.Name, err.Error(), e.now().UTC().UnixMilli())
			return res, err
		}
		if out.Created {
			res.ItemsCreated++
		}
		if out.Deduplicated {
			res.Deduplicated++
		}
		if out.EchoSuppressed {
			res.EchoSuppressed++
		}
		if out.Reopened {
			res.Reopened++
		}
		if out.Declined {
			res.Declined++
		}
	}

	nextCursor := listRes.NextCursor
	if nextCursor == "" {
		nextCursor = cs.Cursor
	}
	if err := saveCursor(ctx, e.store, e.bridge.Name, nextCursor, e.now().UTC().UnixMilli()); err != nil {
		return res, err
	}
	res.Cursor = nextCursor
	return res, nil
}

// Watch runs the continuous inbound engine for this bridge until ctx is canceled
// (or MaxWatchCycles is reached). It drives `watch` when capabilities.watch == true
// and falls back to `list` polling at poll_interval_seconds otherwise (D-ETB3).
func (e *Engine) Watch(ctx context.Context) error {
	if !e.supportsInbound() {
		return nil
	}
	caps, err := e.client.Capabilities(ctx, e.bridge.Config, e.bridge.Actor)
	if err != nil {
		_ = recordCursorError(ctx, e.store, e.bridge.Name, err.Error(), e.now().UTC().UnixMilli())
		return err
	}
	if caps.Watch {
		return e.runWatchLoop(ctx, caps.Get)
	}
	if !caps.List {
		return fmt.Errorf("intake: bridge %q adapter %q supports neither watch nor list", e.bridge.Name, caps.AdapterName)
	}
	return e.runPollLoop(ctx, caps.Get)
}

func (e *Engine) runWatchLoop(ctx context.Context, useGet bool) error {
	attempt := 0
	cycles := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.maxWatchCycles > 0 && cycles >= e.maxWatchCycles {
			return nil
		}
		cycles++

		cs, err := loadCursor(ctx, e.store, e.bridge.Name)
		if err != nil {
			return err
		}

		watchErr := e.client.Watch(ctx, contract.WatchRequest{
			Config:      e.bridge.Config,
			SinceCursor: cs.Cursor,
		}, func(evt contract.WatchEvent) error {
			attempt = 0
			if evt.EventType == contract.EventHeartbeat {
				if evt.Cursor != "" {
					return saveCursor(ctx, e.store, e.bridge.Name, evt.Cursor, e.now().UTC().UnixMilli())
				}
				return nil
			}
			// Echo suppression on watch events (D-ETB3).
			if e.bridge.Actor != "" && evt.Actor != "" && evt.Actor == e.bridge.Actor {
				if evt.Cursor != "" {
					return saveCursor(ctx, e.store, e.bridge.Name, evt.Cursor, e.now().UTC().UnixMilli())
				}
				return nil
			}
			if evt.ExternalID != "" {
				if _, perr := e.processTicketID(ctx, evt.ExternalID, evt.ThreadRootID, evt.CommentID, evt.Cursor); perr != nil {
					return perr
				}
			}
			if evt.Cursor != "" {
				return saveCursor(ctx, e.store, e.bridge.Name, evt.Cursor, e.now().UTC().UnixMilli())
			}
			return nil
		})

		if ctx.Err() != nil {
			return ctx.Err()
		}
		if watchErr == nil {
			if e.maxWatchCycles > 0 && cycles >= e.maxWatchCycles {
				return nil
			}
			attempt++
			if serr := e.sleep(ctx, e.backoff(attempt)); serr != nil {
				return serr
			}
			continue
		}

		if isCursorExpired(watchErr) {
			if _, rerr := e.syncList(ctx, "watch-catchup", useGet); rerr != nil {
				if e.onError != nil {
					e.onError(rerr)
				}
				attempt++
				if serr := e.sleep(ctx, e.backoff(attempt)); serr != nil {
					return serr
				}
				continue
			}
			attempt = 0
			continue
		}

		_ = recordCursorError(ctx, e.store, e.bridge.Name, watchErr.Error(), e.now().UTC().UnixMilli())
		if e.onError != nil {
			e.onError(watchErr)
		}
		if isFatalConfigOrIncompat(watchErr) {
			return watchErr
		}

		attempt++
		if e.maxWatchCycles > 0 && cycles >= e.maxWatchCycles {
			return watchErr
		}
		if serr := e.sleep(ctx, e.backoff(attempt)); serr != nil {
			return serr
		}
	}
}

func (e *Engine) runPollLoop(ctx context.Context, useGet bool) error {
	pollInterval := time.Duration(e.bridge.PollIntervalSeconds) * time.Second
	if pollInterval <= 0 {
		pollInterval = time.Duration(settings.DefaultTicketBridgePollIntervalSeconds) * time.Second
	}
	attempt := 0
	cycles := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.maxWatchCycles > 0 && cycles >= e.maxWatchCycles {
			return nil
		}
		cycles++

		_, err := e.syncList(ctx, "list", useGet)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if e.onError != nil {
				e.onError(err)
			}
			if isFatalConfigOrIncompat(err) {
				return err
			}
			attempt++
			if e.maxWatchCycles > 0 && cycles >= e.maxWatchCycles {
				return err
			}
			if serr := e.sleep(ctx, e.backoff(attempt)); serr != nil {
				return serr
			}
			continue
		}
		attempt = 0
		if e.maxWatchCycles > 0 && cycles >= e.maxWatchCycles {
			return nil
		}
		if serr := e.sleep(ctx, pollInterval); serr != nil {
			return serr
		}
	}
}

func isCursorExpired(err error) bool {
	var exitErr *supervisor.AdapterExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode == contract.ExitNegative && exitErr.HasErr && exitErr.Err.Code == contract.ErrorCodeCursorExpired
}

func isFatalConfigOrIncompat(err error) bool {
	var exitErr *supervisor.AdapterExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	return exitErr.ExitCode == contract.ExitUsage || exitErr.ExitCode == contract.ExitIncompatible
}
