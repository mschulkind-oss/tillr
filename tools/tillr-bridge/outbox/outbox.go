// Package outbox implements durable, per-(bridge_name, external_id) serialized
// outbox draining with exponential backoff, permanent-4xx dead-lettering, and
// bridge-outbox-stalled watch alerting (D-ETB5).
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// BridgeOutboxStalledKind is emitted when an external_ticket_outbox row
	// is dead-lettered (either via permanent 4xx rejection or max_outbox_attempts).
	BridgeOutboxStalledKind = "bridge.outbox-stalled"

	defaultWorkers      = 4
	defaultPollInterval = 2 * time.Second
	minBackoffSeconds   = 5
	maxBackoffSeconds   = 300
)

func init() {
	if err := event.Register(BridgeOutboxStalledKind, "bridge"); err != nil {
		panic(err)
	}
}

// OutboxClient abstracts the adapter write operations required by the outbox drainer.
type OutboxClient interface {
	Update(ctx context.Context, req contract.UpdateRequest) (contract.UpdateResult, error)
	File(ctx context.Context, req contract.FileRequest) (contract.FileResult, error)
}

// SupervisorClient adapts *supervisor.Supervisor to OutboxClient.
type SupervisorClient struct {
	Sup *supervisor.Supervisor
}

func (c *SupervisorClient) Update(ctx context.Context, req contract.UpdateRequest) (contract.UpdateResult, error) {
	var res contract.UpdateResult
	err := c.Sup.RunUnary(ctx, contract.OpUpdate, contract.KindUpdateRequest, req, contract.KindUpdateResult, &res)
	return res, err
}

func (c *SupervisorClient) File(ctx context.Context, req contract.FileRequest) (contract.FileResult, error) {
	var res contract.FileResult
	err := c.Sup.RunUnary(ctx, contract.OpFile, contract.KindFileRequest, req, contract.KindFileResult, &res)
	return res, err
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

// Options configures an outbox Drainer for one [[tickets.bridge]].
type Options struct {
	Store        *store.Store
	Bridge       settings.TicketBridge
	Client       OutboxClient
	Workers      int
	PollInterval time.Duration
	MaxCycles    int
	Now          func() time.Time
	Backoff      func(attempt int) time.Duration
	Sleep        func(ctx context.Context, d time.Duration) error
	OnError      func(err error)
}

// DrainResult summarizes one DrainOnce pass.
type DrainResult struct {
	BridgeName string `json:"bridge_name"`
	Attempted  int    `json:"attempted"`
	Sent       int    `json:"sent"`
	Retried    int    `json:"retried"`
	Dead       int    `json:"dead"`
}

// Drainer drains external_ticket_outbox entries for one configured bridge.
type Drainer struct {
	store        *store.Store
	bridge       settings.TicketBridge
	client       OutboxClient
	workers      int
	pollInterval time.Duration
	maxCycles    int
	now          func() time.Time
	backoff      func(attempt int) time.Duration
	sleep        func(ctx context.Context, d time.Duration) error
	onError      func(err error)
}

// New constructs an outbox Drainer.
func New(opts Options) (*Drainer, error) {
	if opts.Store == nil {
		return nil, errors.New("outbox: store is required")
	}
	if opts.Client == nil {
		return nil, errors.New("outbox: adapter client is required")
	}
	if opts.Bridge.Name == "" {
		return nil, errors.New("outbox: bridge name is required")
	}
	if opts.Workers <= 0 {
		opts.Workers = defaultWorkers
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultPollInterval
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
	return &Drainer{
		store:        opts.Store,
		bridge:       opts.Bridge,
		client:       opts.Client,
		workers:      opts.Workers,
		pollInterval: opts.PollInterval,
		maxCycles:    opts.MaxCycles,
		now:          opts.Now,
		backoff:      opts.Backoff,
		sleep:        opts.Sleep,
		onError:      opts.OnError,
	}, nil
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

func (d *Drainer) supportsOutbound() bool {
	return d.bridge.Mode == "" || d.bridge.Mode == "outbound" || d.bridge.Mode == "bidirectional"
}

func (d *Drainer) maxAttempts() int {
	if d.bridge.MaxOutboxAttempts > 0 {
		return int(d.bridge.MaxOutboxAttempts)
	}
	return int(settings.DefaultTicketBridgeMaxOutboxAttempts)
}

type outboxRow struct {
	OutboxID       int64
	LinkID         string
	ItemID         string
	BridgeName     string
	ExternalID     string
	Operation      string
	PayloadJSON    string
	IdempotencyKey string
	Attempts       int
	NextAttemptAt  int64
	CreatedAt      int64
}

// Run continuously drains the outbox until ctx is canceled (or MaxCycles is reached).
func (d *Drainer) Run(ctx context.Context) error {
	if !d.supportsOutbound() {
		return nil
	}
	cycles := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.maxCycles > 0 && cycles >= d.maxCycles {
			return nil
		}
		cycles++

		if _, err := d.DrainOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.onError != nil {
				d.onError(err)
			}
		}
		if d.maxCycles > 0 && cycles >= d.maxCycles {
			return nil
		}
		if err := d.sleep(ctx, d.pollInterval); err != nil {
			return err
		}
	}
}

// DrainOnce drains all immediately eligible head-of-line outbox rows for this bridge,
// serialized per (bridge_name, external_id) in (created_at, outbox_id) order.
func (d *Drainer) DrainOnce(ctx context.Context) (DrainResult, error) {
	res := DrainResult{BridgeName: d.bridge.Name}
	if !d.supportsOutbound() {
		return res, nil
	}

	for {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		nowUnix := d.now().UTC().UnixMilli()
		rows, err := d.readyHeadOfLine(ctx, nowUnix)
		if err != nil {
			return res, err
		}
		if len(rows) == 0 {
			return res, nil
		}

		roundSent := 0
		results := d.processBatch(ctx, rows)
		var batchErrs []error
		for _, r := range results {
			res.Attempted++
			if r.err != nil {
				batchErrs = append(batchErrs, r.err)
				continue
			}
			switch r.outcome {
			case outcomeSent:
				res.Sent++
				roundSent++
			case outcomeRetried:
				res.Retried++
			case outcomeDead:
				res.Dead++
			}
		}
		if len(batchErrs) > 0 {
			return res, errors.Join(batchErrs...)
		}
		// If no row made forward progress (sent), remaining rows are either backed off
		// or dead-lettered, so stop this pass.
		if roundSent == 0 {
			return res, nil
		}
	}
}

type rowOutcome int

const (
	outcomeSent rowOutcome = iota
	outcomeRetried
	outcomeDead
	outcomeError
)

type rowResult struct {
	outcome rowOutcome
	err     error
}

func (d *Drainer) readyHeadOfLine(ctx context.Context, nowUnix int64) ([]outboxRow, error) {
	var rows []outboxRow
	err := d.store.ReadTx(ctx, func(r *store.Reader) error {
		q, err := r.Query(`
			SELECT o.outbox_id, o.link_id, o.item_id, o.bridge_name, o.external_id,
			       o.operation, o.payload_json, o.idempotency_key, o.attempts, o.next_attempt_at, o.created_at
			FROM external_ticket_outbox o
			WHERE o.bridge_name = ?
			  AND o.state = 'pending'
			  AND (
			    o.external_id = ''
			    OR NOT EXISTS (
			      SELECT 1 FROM external_ticket_outbox prev
			      WHERE prev.bridge_name = o.bridge_name
			        AND prev.external_id = o.external_id
			        AND prev.state = 'pending'
			        AND (prev.created_at < o.created_at OR (prev.created_at = o.created_at AND prev.outbox_id < o.outbox_id))
			    )
			  )
			  AND o.next_attempt_at <= ?
			ORDER BY o.created_at ASC, o.outbox_id ASC`,
			d.bridge.Name, nowUnix,
		)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var row outboxRow
			if err := q.Scan(
				&row.OutboxID, &row.LinkID, &row.ItemID, &row.BridgeName, &row.ExternalID,
				&row.Operation, &row.PayloadJSON, &row.IdempotencyKey, &row.Attempts, &row.NextAttemptAt, &row.CreatedAt,
			); err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return q.Err()
	})
	return rows, err
}

func (d *Drainer) processBatch(ctx context.Context, rows []outboxRow) []rowResult {
	results := make([]rowResult, len(rows))
	jobs := make(chan int, len(rows))
	for i := range rows {
		jobs <- i
	}
	close(jobs)

	workerCount := d.workers
	if len(rows) < workerCount {
		workerCount = len(rows)
	}

	var wg sync.WaitGroup
	for w := 0; w < workerCount; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				results[idx] = d.processOne(ctx, rows[idx])
			}
		}()
	}
	wg.Wait()
	return results
}

func (d *Drainer) processOne(ctx context.Context, row outboxRow) rowResult {
	switch row.Operation {
	case contract.OpUpdate:
		return d.processUpdate(ctx, row)
	case contract.OpFile:
		return d.processFile(ctx, row)
	default:
		if err := d.markDead(ctx, row, fmt.Sprintf("unsupported outbox operation %q", row.Operation)); err != nil {
			return rowResult{outcome: outcomeError, err: err}
		}
		return rowResult{outcome: outcomeDead}
	}
}

func (d *Drainer) processUpdate(ctx context.Context, row outboxRow) rowResult {
	var req contract.UpdateRequest
	if err := json.Unmarshal([]byte(row.PayloadJSON), &req); err != nil {
		if merr := d.markDead(ctx, row, fmt.Sprintf("decode update payload: %v", err)); merr != nil {
			return rowResult{outcome: outcomeError, err: merr}
		}
		return rowResult{outcome: outcomeDead}
	}
	// Installed stores may contain the pre-cutover name. It is normalized only here,
	// before the canonical adapter request is serialized again.
	if req.Status == "declined" {
		req.Status = contract.StatusWontfix
	}
	if req.Config == nil {
		req.Config = d.bridge.Config
	}
	if req.Actor == "" {
		req.Actor = d.bridge.Actor
	}
	if req.ExternalID == "" {
		req.ExternalID = row.ExternalID
	}
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = row.IdempotencyKey
	}
	if err := req.Validate(); err != nil {
		if merr := d.markDead(ctx, row, err.Error()); merr != nil {
			return rowResult{outcome: outcomeError, err: merr}
		}
		return rowResult{outcome: outcomeDead}
	}
	if err := d.validateTransitionOrder(ctx, row, req.Status); err != nil {
		if merr := d.markDead(ctx, row, err.Error()); merr != nil {
			return rowResult{outcome: outcomeError, err: merr}
		}
		return rowResult{outcome: outcomeDead}
	}

	res, err := d.client.Update(ctx, req)
	if err != nil {
		return d.handleFailure(ctx, row, err)
	}

	nowUnix := d.now().UTC().UnixMilli()
	if err := d.store.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			UPDATE external_ticket_outbox
			SET state = 'sent', sent_at = ?, attempts = attempts + 1, last_error = ''
			WHERE outbox_id = ?`,
			nowUnix, row.OutboxID,
		); err != nil {
			return err
		}
		if row.LinkID != "" {
			if _, err := tx.Exec(`
				UPDATE external_ticket_links
				SET reply_to_id = CASE WHEN ? != '' THEN ? ELSE reply_to_id END,
				    external_status = CASE WHEN ? != '' THEN ? ELSE external_status END,
				    external_url = CASE WHEN ? != '' THEN ? ELSE external_url END,
				    updated_at = ?
				WHERE link_id = ?`,
				res.CommentID, res.CommentID,
				req.Status, req.Status,
				res.URL, res.URL,
				nowUnix, row.LinkID,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return rowResult{outcome: outcomeError, err: fmt.Errorf("outbox %d: persist sent update: %w", row.OutboxID, err)}
	}
	return rowResult{outcome: outcomeSent}
}

func (d *Drainer) validateTransitionOrder(ctx context.Context, row outboxRow, current string) error {
	if current == "" {
		return nil
	}
	var previous []string
	if err := d.store.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`
			SELECT json_extract(payload_json, '$.status')
			FROM external_ticket_outbox
			WHERE bridge_name = ? AND external_id = ? AND operation = 'update'
			  AND (created_at < ? OR (created_at = ? AND outbox_id < ?))
			ORDER BY created_at ASC, outbox_id ASC`,
			row.BridgeName, row.ExternalID, row.CreatedAt, row.CreatedAt, row.OutboxID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var status string
			if err := rows.Scan(&status); err != nil {
				return err
			}
			if status == "declined" {
				status = contract.StatusWontfix
			}
			previous = append(previous, status)
		}
		return rows.Err()
	}); err != nil {
		return fmt.Errorf("validate outbox transition order: %w", err)
	}
	for _, prior := range previous {
		if prior == contract.StatusResolved || prior == contract.StatusWontfix {
			return fmt.Errorf("contract: order-inversion: %s follows terminal %s", current, prior)
		}
		if current == contract.StatusTriaged &&
			(prior == contract.StatusInProgress || prior == contract.StatusNeedsInfo) {
			return fmt.Errorf("contract: order-inversion: %s follows %s", current, prior)
		}
	}
	return nil
}

func (d *Drainer) processFile(ctx context.Context, row outboxRow) rowResult {
	var req contract.FileRequest
	if err := json.Unmarshal([]byte(row.PayloadJSON), &req); err != nil {
		if merr := d.markDead(ctx, row, fmt.Sprintf("decode file payload: %v", err)); merr != nil {
			return rowResult{outcome: outcomeError, err: merr}
		}
		return rowResult{outcome: outcomeDead}
	}
	if req.Config == nil {
		req.Config = d.bridge.Config
	}
	if req.Actor == "" {
		req.Actor = d.bridge.Actor
	}
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = row.IdempotencyKey
	}

	res, err := d.client.File(ctx, req)
	if err != nil {
		return d.handleFailure(ctx, row, err)
	}

	nowUnix := d.now().UTC().UnixMilli()
	if err := d.store.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE external_ticket_outbox
			SET state = 'sent', sent_at = ?, external_id = CASE WHEN ? != '' THEN ? ELSE external_id END, attempts = attempts + 1, last_error = ''
			WHERE outbox_id = ?`,
			nowUnix, res.ExternalID, res.ExternalID, row.OutboxID,
		)
		return err
	}); err != nil {
		return rowResult{outcome: outcomeError, err: fmt.Errorf("outbox %d: persist sent file: %w", row.OutboxID, err)}
	}
	return rowResult{outcome: outcomeSent}
}

func (d *Drainer) handleFailure(ctx context.Context, row outboxRow, err error) rowResult {
	if isPermanentRejection(err) {
		if merr := d.markDead(ctx, row, err.Error()); merr != nil {
			return rowResult{outcome: outcomeError, err: merr}
		}
		return rowResult{outcome: outcomeDead}
	}
	newAttempts := row.Attempts + 1
	if newAttempts >= d.maxAttempts() {
		if merr := d.markDead(ctx, row, err.Error()); merr != nil {
			return rowResult{outcome: outcomeError, err: merr}
		}
		return rowResult{outcome: outcomeDead}
	}
	delay := d.backoff(newAttempts)
	nowUnix := d.now().UTC().UnixMilli()
	nextAt := nowUnix + delay.Milliseconds()
	if werr := d.store.WriteTx(ctx, func(tx *store.Tx) error {
		_, werr := tx.Exec(`
			UPDATE external_ticket_outbox
			SET attempts = ?, next_attempt_at = ?, last_error = ?
			WHERE outbox_id = ?`,
			newAttempts, nextAt, err.Error(), row.OutboxID,
		)
		return werr
	}); werr != nil {
		return rowResult{outcome: outcomeError, err: fmt.Errorf("outbox %d: persist retry: %w", row.OutboxID, werr)}
	}
	return rowResult{outcome: outcomeRetried}
}

func (d *Drainer) markDead(ctx context.Context, row outboxRow, errMsg string) error {
	now := d.now().UTC()
	return d.store.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			UPDATE external_ticket_outbox
			SET state = 'dead', attempts = attempts + 1, last_error = ?
			WHERE outbox_id = ?`,
			errMsg, row.OutboxID,
		); err != nil {
			return err
		}
		payload, err := json.Marshal(map[string]any{
			"outbox_id":   fmt.Sprintf("%d", row.OutboxID),
			"item_id":     row.ItemID,
			"bridge_name": row.BridgeName,
			"external_id": row.ExternalID,
			"operation":   row.Operation,
			"attempts":    row.Attempts + 1,
			"last_error":  errMsg,
		})
		if err != nil {
			return err
		}
		var objID *string
		objType := "bridge"
		if row.ItemID != "" {
			objType = "item"
			id := row.ItemID
			objID = &id
		}
		_, err = tx.Append(event.Event{
			Kind:       BridgeOutboxStalledKind,
			ObjectType: objType,
			ObjectID:   objID,
			Payload:    payload,
			At:         now,
		})
		return err
	})
}

func isPermanentRejection(err error) bool {
	var exitErr *supervisor.AdapterExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	cls := contract.ClassifyExit(exitErr.ExitCode)
	return cls.DeadLetter
}
