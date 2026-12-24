package ticketbridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const (
	minBackoffSeconds = 5
	maxBackoffSeconds = 300
	defaultKillGrace  = 5 * time.Second
)

// Options configures the tillr-bridge child process supervisor.
type Options struct {
	Root      string
	Store     string
	BridgeBin string
	Bridges   []settings.TicketBridge
	Report    func(string, ...any)
	Backoff   func(attempt int) time.Duration
	KillGrace time.Duration
}

// Supervisor manages a supervised `tillr-bridge watch` child process while the
// drain loop is running. When no [[tickets.bridge]] is configured, Start is a no-op.
type Supervisor struct {
	opts      Options
	bridgeBin string
	cancel    context.CancelFunc
	done      chan struct{}
	mu        sync.Mutex
	closed    bool
	cmd       *exec.Cmd
}

// Start launches the supervised `tillr-bridge watch` process when bridges are configured.
// If len(opts.Bridges) == 0, it returns (nil, nil) and starts no process.
func Start(ctx context.Context, opts Options) (*Supervisor, error) {
	if len(opts.Bridges) == 0 {
		return nil, nil
	}
	bin := resolveBridgeBin(opts.BridgeBin)
	if bin == "" {
		return nil, errors.New("ticketbridge: tillr-bridge binary not found")
	}
	if opts.Backoff == nil {
		opts.Backoff = defaultBackoff
	}
	if opts.KillGrace <= 0 {
		opts.KillGrace = defaultKillGrace
	}
	runCtx, cancel := context.WithCancel(ctx)
	s := &Supervisor{
		opts:      opts,
		bridgeBin: bin,
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	go s.run(runCtx)
	return s, nil
}

// Close terminates the supervised `tillr-bridge watch` process group and waits for exit.
func (s *Supervisor) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.cancel()
	cmd := s.cmd
	s.mu.Unlock()
	s.terminateProcessGroup(cmd)
	<-s.done
}

func (s *Supervisor) run(ctx context.Context) {
	defer close(s.done)
	attempt := 0
	for {
		args := []string{"watch", "--repo", s.opts.Root}
		if s.opts.Store != "" {
			args = append(args, "--store", s.opts.Store)
		}
		cmd := exec.Command(s.bridgeBin, args...)
		subprocenv.Tool(nil).Apply(cmd)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

		s.mu.Lock()
		if s.closed || ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		if err := cmd.Start(); err != nil {
			s.mu.Unlock()
			if s.opts.Report != nil {
				s.opts.Report("ticketbridge: start tillr-bridge watch: %v\n", err)
			}
			attempt++
			if !sleepCtx(ctx, s.opts.Backoff(attempt)) {
				return
			}
			continue
		}
		s.cmd = cmd
		s.mu.Unlock()

		waitErr := cmd.Wait()

		s.mu.Lock()
		s.cmd = nil
		s.mu.Unlock()

		if ctx.Err() != nil {
			return
		}
		attempt++
		if s.opts.Report != nil {
			s.opts.Report("ticketbridge: tillr-bridge watch exited (%v); restarting\n", waitErr)
		}
		if !sleepCtx(ctx, s.opts.Backoff(attempt)) {
			return
		}
	}
}

func (s *Supervisor) terminateProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid <= 0 {
		return
	}
	_ = procgroup.Signal(pid, syscall.SIGTERM)
	timer := time.NewTimer(s.opts.KillGrace)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	done := s.done
	for {
		if errors.Is(procgroup.Signal(pid, 0), syscall.ESRCH) {
			return
		}
		select {
		case <-done:
			// The direct child has exited. Its process group may still contain an
			// adapter grandchild, so keep the grace deadline until the group is gone.
			done = nil
		case <-ticker.C:
		case <-timer.C:
			_ = procgroup.Kill(pid)
			return
		}
	}
}

func resolveBridgeBin(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "tillr-bridge")
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand
		}
	}
	if lp, err := exec.LookPath("tillr-bridge"); err == nil {
		return lp
	}
	return ""
}

func defaultBackoff(attempt int) time.Duration {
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

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

type inboundLink struct {
	LinkID     string
	BridgeName string
	ExternalID string
	ReplyToID  string
}

func tableExists(r *store.Reader, name string) (bool, error) {
	var exists int
	err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&exists)
	return exists > 0, err
}

func activeInboundLinks(r *store.Reader, itemID string) ([]inboundLink, error) {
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
		return nil, err
	}
	var links []inboundLink
	for rows.Next() {
		var l inboundLink
		if err := rows.Scan(&l.LinkID, &l.BridgeName, &l.ExternalID, &l.ReplyToID); err != nil {
			rows.Close()
			return nil, err
		}
		links = append(links, l)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	return links, nil
}

func enqueueOutbox(tx *store.Tx, l inboundLink, itemID string, payload map[string]any, idemKey string, at time.Time) error {
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`
		INSERT INTO external_ticket_outbox (
			link_id, item_id, bridge_name, external_id, operation,
			payload_json, idempotency_key, state, attempts, next_attempt_at, last_error, created_at
		) VALUES (?, ?, ?, ?, 'update', ?, ?, 'pending', 0, 0, '', ?)
		ON CONFLICT(idempotency_key) DO NOTHING`,
		l.LinkID, itemID, l.BridgeName, l.ExternalID, string(payloadJSON), idemKey, at.UTC().UnixMilli(),
	)
	return err
}

// EnqueueInProgress atomically enqueues an `in_progress` outbox update for each
// active inbound link on itemID whose bridge has sync_in_progress = true.
func EnqueueInProgress(tx *store.Tx, repoRoot, itemID string, at time.Time) error {
	if tx == nil || itemID == "" {
		return nil
	}
	links, err := activeInboundLinks(tx.Reader(), itemID)
	if err != nil || len(links) == 0 {
		return err
	}
	if repoRoot == "" {
		return nil
	}
	cfg, err := settings.ReadWithOverlay(repoRoot)
	if err != nil {
		return nil
	}
	syncEnabled := make(map[string]bool, len(cfg.Tickets.Bridges))
	for _, b := range cfg.Tickets.Bridges {
		if b.SyncInProgress {
			syncEnabled[b.Name] = true
		}
	}
	for _, l := range links {
		if !syncEnabled[l.BridgeName] {
			continue
		}
		idemKey := outboundKey("in-progress", l.BridgeName, l.ExternalID, l.LinkID, "dispatch")
		payload := map[string]any{
			"external_id":     l.ExternalID,
			"status":          "in_progress",
			"tillr_item_id":   itemID,
			"idempotency_key": idemKey,
		}
		if err := enqueueOutbox(tx, l, itemID, payload, idemKey, at); err != nil {
			return err
		}
	}
	return nil
}

// EnqueueNeedsInfo atomically enqueues a `needs_info` outbox update for each
// active inbound link on itemID, stripping internal worktree/scratch paths.
func EnqueueNeedsInfo(tx *store.Tx, itemID, question, holdKey string, at time.Time) error {
	if tx == nil || itemID == "" {
		return nil
	}
	links, err := activeInboundLinks(tx.Reader(), itemID)
	if err != nil || len(links) == 0 {
		return err
	}
	if holdKey == "" {
		holdKey = fmt.Sprintf("%d", at.UTC().UnixMilli())
	}
	cleaned := redactInternalIDs(StripInternalPaths(question))
	if cleaned == "" {
		cleaned = "Item is blocked waiting on requester clarification."
	}
	comment := fmt.Sprintf("Needs info:\n\n%s", cleaned)
	for _, l := range links {
		idemKey := outboundKey("needs-info", l.BridgeName, l.ExternalID, l.LinkID, holdKey)
		payload := map[string]any{
			"external_id":     l.ExternalID,
			"status":          "needs_info",
			"comment":         comment,
			"tillr_item_id":   itemID,
			"idempotency_key": idemKey,
		}
		if l.ReplyToID != "" {
			payload["reply_to_comment_id"] = l.ReplyToID
		}
		if err := enqueueOutbox(tx, l, itemID, payload, idemKey, at); err != nil {
			return err
		}
	}
	return nil
}

// EnqueueResolved atomically enqueues a `resolved` outbox update carrying
// landings.trunk_after for each active inbound link on itemID.
func EnqueueResolved(tx *store.Tx, itemID, trunkAfter string, at time.Time) error {
	if tx == nil || itemID == "" {
		return nil
	}
	links, err := activeInboundLinks(tx.Reader(), itemID)
	if err != nil || len(links) == 0 {
		return err
	}
	if trunkAfter == "" {
		var sha string
		err := tx.Reader().QueryRow(
			`SELECT COALESCE(trunk_after, '') FROM landings WHERE item_id = ? AND result = 'landed' ORDER BY event_seq DESC LIMIT 1`,
			itemID,
		).Scan(&sha)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		trunkAfter = sha
	}
	if trunkAfter == "" {
		return errors.New("ticketbridge: resolved transition missing-commit-sha")
	}
	idemSuffix := trunkAfter
	comment := "Landed on trunk."
	if trunkAfter != "" {
		comment = fmt.Sprintf("Landed on trunk in commit `%s`.", trunkAfter)
	}
	for _, l := range links {
		idemKey := outboundKey("resolved", l.BridgeName, l.ExternalID, l.LinkID, idemSuffix)
		payload := map[string]any{
			"external_id":     l.ExternalID,
			"status":          "resolved",
			"comment":         comment,
			"tillr_item_id":   itemID,
			"idempotency_key": idemKey,
		}
		if trunkAfter != "" {
			payload["commit_sha"] = trunkAfter
		}
		if l.ReplyToID != "" {
			payload["reply_to_comment_id"] = l.ReplyToID
		}
		if err := enqueueOutbox(tx, l, itemID, payload, idemKey, at); err != nil {
			return err
		}
	}
	return nil
}

// EnqueueWontfix atomically enqueues a `wontfix` outbox update for each
// active inbound link on itemID.
func EnqueueWontfix(tx *store.Tx, itemID, reason string, at time.Time) error {
	if tx == nil || itemID == "" {
		return nil
	}
	links, err := activeInboundLinks(tx.Reader(), itemID)
	if err != nil || len(links) == 0 {
		return err
	}
	comment := fmt.Sprintf("Closed in tillr without landing: %s", redactInternalIDs(strings.TrimSpace(reason)))
	for _, l := range links {
		idemKey := outboundKey("wontfix", l.BridgeName, l.ExternalID, l.LinkID, strings.TrimSpace(reason))
		payload := map[string]any{
			"external_id":     l.ExternalID,
			"status":          "wontfix",
			"comment":         comment,
			"tillr_item_id":   itemID,
			"idempotency_key": idemKey,
		}
		if l.ReplyToID != "" {
			payload["reply_to_comment_id"] = l.ReplyToID
		}
		if err := enqueueOutbox(tx, l, itemID, payload, idemKey, at); err != nil {
			return err
		}
	}
	return nil
}

var internalPathPattern = regexp.MustCompile(`(?:\$YOLO_DURABLE_DIR|[^\s"']*?\.tillr/(?:lanes|scratch|loop)|[^\s"']*?\.yolo/durable)[^\s"']*`)

// StripInternalPaths redacts internal lane worktree and durable scratch paths
// before posting questions to external trackers (D-ETB5).
func StripInternalPaths(s string) string {
	cleaned := internalPathPattern.ReplaceAllString(s, "<internal-path>")
	return strings.TrimSpace(cleaned)
}
