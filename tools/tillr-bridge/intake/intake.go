package intake

import (
	"context"
	"errors"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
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

// TriageDecision is the structured output of a triage seat run for default_door = "triage" (D-ETB4).
type TriageDecision struct {
	Action      string   `json:"action"` // "request" | "idea" | "duplicate" | "decline"
	DuplicateOf string   `json:"duplicate_of,omitempty"`
	Reason      string   `json:"reason"`
	Title       string   `json:"title,omitempty"`
	Criteria    []string `json:"criteria,omitempty"`
}

// TriageRunner dispatches a read-only triage seat run for untyped tickets when default_door == "triage".
type TriageRunner interface {
	Triage(ctx context.Context, bridge string, ticket contract.ExternalTicket, comments []contract.ExternalComment) (TriageDecision, error)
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
