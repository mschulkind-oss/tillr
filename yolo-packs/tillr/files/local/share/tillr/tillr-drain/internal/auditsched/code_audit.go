package auditsched

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// CodeAuditActor closes cycles and files items for the code-audit loop.
	CodeAuditActor = "tillr-code-audit"

	// CodeAuditSkipOpen is the skip reason while a reserved cycle is unfinished.
	CodeAuditSkipOpen = loops.CycleAlreadyOpenCode

	// codeAuditAnchorKey is the store meta row holding the trunk commit a new
	// store starts auditing from. Once a cycle closes, its target takes over.
	codeAuditAnchorKey = "code-audit.initial-anchor"

	// CodeAuditReanchoredKind records that a trunk rewrite dropped the last audited
	// commit, and where the audit resumed.
	CodeAuditReanchoredKind = "drain.code-audit-reanchored"

	codeAuditFailureKind = "session_failure"
	codeAuditFiledKind   = "filed_item"

	codeAuditRetryBase = time.Hour
	codeAuditRetryMax  = 24 * time.Hour

	// codeAuditSettleAttempts bounds retries of settling one finished report, which
	// cost no model time, before the session counts as failed.
	codeAuditSettleAttempts = 3
)

// DefaultCodeAuditConfigRelPath is the repository-relative path to the code-audit config.
var DefaultCodeAuditConfigRelPath = filepath.Join("config", "tillr", "loops", loops.CodeAuditLoopID+".json")

var codeAuditKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)

func init() {
	if err := event.Register(CodeAuditReanchoredKind, "tillr-drain"); err != nil {
		panic(err)
	}
}

// CodeAuditRewrittenError is Count's answer when base is no longer on the trunk because its
// history was rewritten. MergeBase is empty when the two histories share no commit.
type CodeAuditRewrittenError struct {
	Base, Head, MergeBase string
}

func (e *CodeAuditRewrittenError) Error() string {
	return fmt.Sprintf("last audited commit %s is not on the trunk at %s", e.Base, e.Head)
}

// CodeAuditReanchor is the payload of a CodeAuditReanchoredKind event. The gap runs from
// LostAnchor to TrunkHead: with a MergeBase, the next audits cover the trunk's side of it
// from there; without one, nothing on the trunk through TrunkHead is audited.
type CodeAuditReanchor struct {
	LostAnchor string `json:"lost_anchor"`
	Anchor     string `json:"anchor"`
	MergeBase  string `json:"merge_base,omitempty"`
	TrunkHead  string `json:"trunk_head"`
	// AfterCycle is the latest closed cycle at the time, empty if none had closed. The
	// new anchor holds until another cycle closes.
	AfterCycle string `json:"after_cycle"`
	// RetiredCycle is the failed cycle whose range the rewrite dropped, if one was open.
	RetiredCycle string `json:"retired_cycle,omitempty"`
}

// CodeAuditReservation is one durably reserved cycle and the range it froze.
type CodeAuditReservation struct {
	CycleID        string        `json:"-"`
	LastAuditedSHA string        `json:"last_audited_sha"`
	TargetSHA      string        `json:"target_sha"`
	CommitsAudited int           `json:"commits_audited"`
	TriggerReason  string        `json:"trigger_reason"`
	Playbook       string        `json:"-"`
	SelfFileCap    int           `json:"-"`
	WallBudget     time.Duration `json:"-"`
}

// CodeAuditFinding is one bug the auditor reports. DuplicateOf names the open item
// or trunk commit that already covers it, and is empty for a new bug.
type CodeAuditFinding struct {
	DedupeKey         string   `json:"dedupe_key"`
	Title             string   `json:"title"`
	FailureMode       string   `json:"failure_mode"`
	Evidence          string   `json:"evidence"`
	AffectedInvariant string   `json:"affected_invariant"`
	Acceptance        string   `json:"acceptance"`
	Paths             []string `json:"paths,omitempty"`
	DuplicateOf       string   `json:"duplicate_of,omitempty"`
}

// CodeAuditReport is the auditor's structured answer for one reserved range.
type CodeAuditReport struct {
	CycleID        string             `json:"cycle_id"`
	LastAuditedSHA string             `json:"last_audited_sha"`
	TargetSHA      string             `json:"target_sha"`
	Outcome        string             `json:"outcome"`
	NoChangeReason string             `json:"no_change_reason,omitempty"`
	Findings       []CodeAuditFinding `json:"findings"`
}

// CodeAuditFiling answers one tillr-item request. Deduplicated means an open item
// already held the finding's key, so nothing new was created.
type CodeAuditFiling struct {
	ItemID       string
	Deduplicated bool
}

// CodeAuditHost supplies the effects the scheduler needs from the drain.
type CodeAuditHost struct {
	// Head answers the current trunk commit.
	Head func(context.Context) (string, error)
	// Count answers how many first-parent commits head has past base. It returns a
	// *CodeAuditRewrittenError when base is not an ancestor of head.
	Count func(ctx context.Context, base, head string) (int, error)
	// Admit takes backend capacity for one session. A non-empty hold says why none is free.
	Admit func(context.Context) (release func(), hold string, err error)
	// Live reports whether an auditor process from this or an earlier loop still runs.
	Live func(context.Context) (bool, error)
	// Run launches one fresh session on an already reserved range and waits for its report.
	Run func(context.Context, CodeAuditReservation) (CodeAuditReport, error)
	// Recover reads the report of a session that outlived the loop that launched it.
	Recover func(context.Context, CodeAuditReservation) (CodeAuditReport, error)
	// File files one finding through tillr-item.
	File func(context.Context, CodeAuditReservation, CodeAuditFinding) (CodeAuditFiling, error)
}

// CodeAudit reserves and settles one detached audit for each batch of landed commits.
// It is not safe for concurrent Steps; the store admits one open cycle across processes.
type CodeAudit struct {
	root, storePath string
	now             func() time.Time
	host            CodeAuditHost
	settleFailures  map[string]int
}

// NewCodeAudit constructs the code-audit scheduler.
func NewCodeAudit(root, storePath string, now func() time.Time, host CodeAuditHost) *CodeAudit {
	if now == nil {
		now = time.Now
	}
	return &CodeAudit{root: root, storePath: storePath, now: now, host: host, settleFailures: map[string]int{}}
}

type codeAuditState struct {
	anchor   string
	closed   string // the latest closed cycle, empty if none has closed
	open     *CodeAuditReservation
	failedAt int64 // when the open cycle's session failed; 0 while it may still finish
	failures int   // sessions failed since the last verified close
}

// Step performs at most one audit: it reserves a due range before launching the paid
// session, waits for that session, and settles its report. A failed session leaves its
// cycle open, which keeps the alert raised, until a fresh session replaces it. The
// anchor is the target of the latest closed cycle, so only a verified close moves it, or a
// recorded re-anchor after a trunk rewrite drops that commit.
func (c *CodeAudit) Step(ctx context.Context) (StepResult, error) {
	retry := StepResult{NextDelay: DefaultRetryDelay}
	cfg, err := loops.LoadConfig(filepath.Join(c.root, DefaultCodeAuditConfigRelPath))
	if errors.Is(err, os.ErrNotExist) {
		return StepResult{SkipReason: "config-missing"}, nil
	}
	if err != nil {
		return retry, fmt.Errorf("auditsched: loading code-audit config: %w", err)
	}
	playbook, err := os.ReadFile(filepath.Join(c.root, cfg.Prose.PlaybookFile))
	if err != nil {
		return retry, fmt.Errorf("auditsched: reading code-audit playbook: %w", err)
	}
	wall, err := time.ParseDuration(cfg.CodeAudit.WallBudget)
	if err != nil {
		return retry, fmt.Errorf("auditsched: code-audit wall_budget: %w", err)
	}
	head, err := c.host.Head(ctx)
	if err != nil {
		return retry, fmt.Errorf("auditsched: reading trunk head: %w", err)
	}

	s, err := store.Open(ctx, c.storePath, true)
	if err != nil {
		return retry, fmt.Errorf("auditsched: opening store for code-audit: %w", err)
	}
	defer s.Close()
	state, err := loadCodeAuditState(ctx, s, head)
	if err != nil {
		return retry, err
	}
	fill := func(r *CodeAuditReservation) {
		r.Playbook, r.SelfFileCap, r.WallBudget = string(playbook), cfg.CodeAudit.SelfFileCap, wall
	}

	live, err := c.host.Live(ctx)
	if err != nil {
		return retry, fmt.Errorf("auditsched: checking for a live auditor: %w", err)
	}
	if live {
		res := StepResult{SkipReason: CodeAuditSkipOpen, NextDelay: DefaultRetryDelay}
		if state.open != nil {
			res.CycleID = state.open.CycleID
		}
		return res, nil
	}
	if state.open != nil && state.failedAt == 0 {
		// An earlier loop reserved this cycle and exited before settling it.
		fill(state.open)
		report, runErr := c.host.Recover(ctx, *state.open)
		return c.finish(ctx, s, *state.open, report, runErr)
	}
	if state.open != nil {
		due := time.UnixMilli(state.failedAt).Add(codeAuditBackoff(state.failures))
		if wait := due.Sub(c.now()); wait > 0 {
			return StepResult{SkipReason: CodeAuditSkipOpen, CycleID: state.open.CycleID, NextDelay: wait}, nil
		}
	}

	commits, err := c.host.Count(ctx, state.anchor, head)
	var rewritten *CodeAuditRewrittenError
	if errors.As(err, &rewritten) {
		if err := c.reanchor(ctx, s, &state, head, rewritten.MergeBase); err != nil {
			return retry, err
		}
		commits, err = c.host.Count(ctx, state.anchor, head)
	}
	if err != nil {
		return retry, fmt.Errorf("auditsched: counting commits since %s: %w", state.anchor, err)
	}
	reason, due := EvaluateTrigger(c.now(), 0, commits, 0, cfg.Trigger.EveryLandings)
	if !due {
		return StepResult{SkipReason: "threshold-not-elapsed", NextDelay: DefaultRetryDelay}, nil
	}

	release, hold, err := c.host.Admit(ctx)
	if err != nil {
		return retry, fmt.Errorf("auditsched: admitting code-audit: %w", err)
	}
	if hold != "" {
		return StepResult{SkipReason: hold, NextDelay: DefaultRetryDelay}, nil
	}
	defer release()

	if state.open != nil {
		if err := loops.EscalateCycle(ctx, s, state.open.CycleID, CodeAuditActor, "session failed; replaced by a fresh audit from the same anchor", c.now()); err != nil {
			return retry, fmt.Errorf("auditsched: retiring failed cycle %s: %w", state.open.CycleID, err)
		}
	}
	res := CodeAuditReservation{LastAuditedSHA: state.anchor, TargetSHA: head, CommitsAudited: commits, TriggerReason: reason}
	payload, err := json.Marshal(res)
	if err != nil {
		return retry, err
	}
	cycle, err := loops.StartCycle(ctx, s, cfg, payload, c.now())
	var already *loops.CycleAlreadyOpenError
	if errors.As(err, &already) {
		return StepResult{SkipReason: CodeAuditSkipOpen, CycleID: already.CycleID, NextDelay: DefaultRetryDelay}, nil
	}
	if err != nil {
		return retry, fmt.Errorf("auditsched: reserving code-audit: %w", err)
	}
	res.CycleID = cycle.CycleID
	fill(&res)
	report, runErr := c.host.Run(ctx, res)
	return c.finish(ctx, s, res, report, runErr)
}

// reanchor records the gap a trunk rewrite left and moves state to the merge base, or to
// head when the histories share nothing. A failed cycle on the dropped range is retired
// first: a crash in between leaves the old anchor, so the next Step does this again.
func (c *CodeAudit) reanchor(ctx context.Context, s *store.Store, state *codeAuditState, head, mergeBase string) error {
	move := CodeAuditReanchor{LostAnchor: state.anchor, Anchor: mergeBase, MergeBase: mergeBase, TrunkHead: head, AfterCycle: state.closed}
	if mergeBase == "" {
		move.Anchor = head
	}
	if state.open != nil {
		move.RetiredCycle = state.open.CycleID
		if err := loops.EscalateCycle(ctx, s, move.RetiredCycle, CodeAuditActor, "session failed; a trunk rewrite dropped its anchor", c.now()); err != nil {
			return fmt.Errorf("auditsched: retiring failed cycle %s: %w", move.RetiredCycle, err)
		}
		state.open = nil
	}
	payload, err := json.Marshal(move)
	if err != nil {
		return err
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: CodeAuditReanchoredKind, ObjectType: "loop", ObjectID: new(loops.CodeAuditLoopID), At: c.now(), Payload: payload})
		return err
	}); err != nil {
		return fmt.Errorf("auditsched: re-anchoring code-audit from %s to %s: %w", move.LostAnchor, move.Anchor, err)
	}
	state.anchor = move.Anchor
	return nil
}

// finish settles a report or records the session's failure. A canceled context leaves
// the cycle untouched: the session outlives this loop, and the next loop recovers it.
func (c *CodeAudit) finish(ctx context.Context, s *store.Store, res CodeAuditReservation, report CodeAuditReport, runErr error) (StepResult, error) {
	out := StepResult{Ran: true, TriggerReason: res.TriggerReason, CycleID: res.CycleID, NextDelay: DefaultRetryDelay}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if runErr == nil {
		runErr = report.validate(res)
	}
	if runErr == nil {
		err := c.settle(ctx, s, res, report)
		if err == nil {
			delete(c.settleFailures, res.CycleID)
			out.NextDelay = time.Second // the trunk may already hold another full batch
			return out, nil
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		c.settleFailures[res.CycleID]++
		if c.settleFailures[res.CycleID] < codeAuditSettleAttempts {
			return out, fmt.Errorf("auditsched: settling code-audit %s: %w", res.CycleID, err)
		}
		runErr = fmt.Errorf("settling the report failed %d times: %w", codeAuditSettleAttempts, err)
	}
	delete(c.settleFailures, res.CycleID)
	if err := c.recordEvidence(ctx, s, res.CycleID, codeAuditFailureKind, map[string]any{"reason": redactScratch(runErr.Error())}); err != nil {
		return out, errors.Join(runErr, err)
	}
	if _, err := loops.EmitCycleUnverified(ctx, s, res.CycleID, "session-failed", c.now()); err != nil {
		return out, errors.Join(runErr, err)
	}
	return out, fmt.Errorf("auditsched: code-audit %s failed; its range stays unaudited: %w", res.CycleID, runErr)
}

func (r CodeAuditReport) validate(res CodeAuditReservation) error {
	if r.CycleID != res.CycleID || r.LastAuditedSHA != res.LastAuditedSHA || r.TargetSHA != res.TargetSHA {
		return fmt.Errorf("malformed report: it names cycle %q range %s..%s, not the reserved cycle %q range %s..%s",
			r.CycleID, r.LastAuditedSHA, r.TargetSHA, res.CycleID, res.LastAuditedSHA, res.TargetSHA)
	}
	switch {
	case r.Outcome == "no-change" && len(r.Findings) == 0 && strings.TrimSpace(r.NoChangeReason) != "":
	case r.Outcome == "findings-routed" && len(r.Findings) > 0:
	default:
		return fmt.Errorf("malformed report: outcome %q with %d findings needs findings-routed with findings, or no-change with a reason and none", r.Outcome, len(r.Findings))
	}
	seen := map[string]bool{}
	for i, f := range r.Findings {
		if !codeAuditKeyPattern.MatchString(f.DedupeKey) || seen[f.DedupeKey] {
			return fmt.Errorf("malformed report: findings[%d] dedupe_key %q must be a unique lowercase slug", i, f.DedupeKey)
		}
		seen[f.DedupeKey] = true
		for _, field := range []struct{ name, value string }{
			{"title", f.Title}, {"failure_mode", f.FailureMode}, {"evidence", f.Evidence},
			{"affected_invariant", f.AffectedInvariant}, {"acceptance", f.Acceptance},
		} {
			if strings.TrimSpace(field.value) == "" {
				return fmt.Errorf("malformed report: findings[%d] has no %s", i, field.name)
			}
		}
	}
	return nil
}

// settle records the whole report first, so findings past the cap are never lost, then
// files, records receipts, and closes. Every step can repeat after a crash: a filing
// already recorded for this range is reused rather than sent again.
func (c *CodeAudit) settle(ctx context.Context, s *store.Store, res CodeAuditReservation, report CodeAuditReport) error {
	if err := c.recordEvidence(ctx, s, res.CycleID, "audit_range", res); err != nil {
		return err
	}
	if report.Findings == nil {
		report.Findings = []CodeAuditFinding{}
	}
	if err := c.recordEvidence(ctx, s, res.CycleID, "findings_packet", report); err != nil {
		return err
	}
	mine, earlier, err := readFiledItems(ctx, s, res)
	if err != nil {
		return err
	}
	used := len(mine) + len(earlier)
	receipts := make([]map[string]string, 0, len(report.Findings))
	receipt := func(key, action, field, value string) {
		rc := map[string]string{"dedupe_key": key, "action": action}
		if field != "" {
			rc[field] = value
		}
		receipts = append(receipts, rc)
	}
	reported := map[string]bool{}
	for _, f := range report.Findings {
		reported[f.DedupeKey] = true
		switch {
		case mine[f.DedupeKey] != "":
			receipt(f.DedupeKey, loops.CodeAuditFiled, "item_id", mine[f.DedupeKey])
		case earlier[f.DedupeKey] != "":
			receipt(f.DedupeKey, loops.CodeAuditDuplicate, "duplicate_of", earlier[f.DedupeKey])
		case strings.TrimSpace(f.DuplicateOf) != "":
			receipt(f.DedupeKey, loops.CodeAuditDuplicate, "duplicate_of", strings.TrimSpace(f.DuplicateOf))
		case used >= res.SelfFileCap:
			receipt(f.DedupeKey, loops.CodeAuditOverflow, "", "")
		default:
			filing, err := c.host.File(ctx, res, f)
			if err != nil {
				return fmt.Errorf("filing %s: %w", f.DedupeKey, err)
			}
			if filing.ItemID == "" {
				return fmt.Errorf("filing %s: tillr-item named no item", f.DedupeKey)
			}
			if filing.Deduplicated {
				receipt(f.DedupeKey, loops.CodeAuditDuplicate, "duplicate_of", filing.ItemID)
				continue
			}
			if err := c.recordEvidence(ctx, s, res.CycleID, codeAuditFiledKind, map[string]string{"dedupe_key": f.DedupeKey, "item_id": filing.ItemID}); err != nil {
				return err
			}
			used++
			receipt(f.DedupeKey, loops.CodeAuditFiled, "item_id", filing.ItemID)
		}
	}
	if err := c.recordEvidence(ctx, s, res.CycleID, "routing_receipts", map[string]any{"receipts": receipts, "prior_filed": len(earlier)}); err != nil {
		return err
	}
	_, err = loops.CloseCycle(ctx, s, res.CycleID, CodeAuditActor, c.now())
	return err
}

func (c *CodeAudit) recordEvidence(ctx context.Context, s *store.Store, cycleID, kind string, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = loops.RecordEvidence(ctx, s, cycleID, kind, payload, c.now())
	return err
}

// redactScratch drops scratch locations, which audit evidence refuses to cite.
func redactScratch(s string) string {
	return strings.NewReplacer("$YOLO_DURABLE_DIR", "<scratch>", ".yolo/durable/", "<scratch>/").Replace(s)
}

// codeAuditBackoff doubles the wait after each failed session, so a broken backend
// cannot spend on a fresh session every few minutes.
func codeAuditBackoff(failures int) time.Duration {
	d := codeAuditRetryBase
	for i := 1; i < failures && d < codeAuditRetryMax; i++ {
		d *= 2
	}
	return min(d, codeAuditRetryMax)
}

// loadCodeAuditState reads the anchor and any unfinished cycle. A store that has never
// audited takes head as its anchor, so enabling the audit never replays history.
func loadCodeAuditState(ctx context.Context, s *store.Store, head string) (codeAuditState, error) {
	var state codeAuditState
	read := func(r *store.Reader) error {
		state = codeAuditState{}
		var closedRow int64
		var payload string
		err := r.QueryRow(`SELECT rowid, cycle_id, trigger_payload FROM audit_cycles WHERE loop_id = ? AND state = ? ORDER BY rowid DESC LIMIT 1`,
			loops.CodeAuditLoopID, loops.CycleStateClosed).Scan(&closedRow, &state.closed, &payload)
		switch {
		case err == nil:
			var closed CodeAuditReservation
			if err := json.Unmarshal([]byte(payload), &closed); err != nil || closed.TargetSHA == "" {
				return fmt.Errorf("auditsched: latest closed code-audit cycle has no target_sha")
			}
			state.anchor = closed.TargetSHA
		case errors.Is(err, sql.ErrNoRows):
			err := r.QueryRow(`SELECT value FROM meta WHERE key = ?`, codeAuditAnchorKey).Scan(&state.anchor)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("auditsched: reading code-audit anchor: %w", err)
			}
		default:
			return fmt.Errorf("auditsched: reading latest closed code-audit: %w", err)
		}
		err = r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, CodeAuditReanchoredKind).Scan(&payload)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("auditsched: reading code-audit re-anchor: %w", err)
		}
		if err == nil {
			var move CodeAuditReanchor
			if err := json.Unmarshal([]byte(payload), &move); err != nil || move.Anchor == "" {
				return fmt.Errorf("auditsched: latest code-audit re-anchor names no anchor")
			}
			if move.AfterCycle == state.closed {
				state.anchor = move.Anchor
			}
		}

		if err := r.QueryRow(`SELECT count(DISTINCT e.cycle_id) FROM audit_evidence e JOIN audit_cycles c ON c.cycle_id = e.cycle_id
			WHERE c.loop_id = ? AND e.kind = ? AND c.rowid > ?`, loops.CodeAuditLoopID, codeAuditFailureKind, closedRow).Scan(&state.failures); err != nil {
			return fmt.Errorf("auditsched: counting failed code-audits: %w", err)
		}
		var open CodeAuditReservation
		err = r.QueryRow(`SELECT cycle_id, trigger_payload FROM audit_cycles WHERE loop_id = ? AND state IN (?, ?) ORDER BY rowid DESC LIMIT 1`,
			loops.CodeAuditLoopID, loops.CycleStateOpen, loops.CycleStateVerified).Scan(&open.CycleID, &payload)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("auditsched: reading open code-audit: %w", err)
		}
		if err := json.Unmarshal([]byte(payload), &open); err != nil {
			return fmt.Errorf("auditsched: decoding open code-audit %s: %w", open.CycleID, err)
		}
		state.open = &open
		if err := r.QueryRow(`SELECT COALESCE(MAX(recorded_at), 0) FROM audit_evidence WHERE cycle_id = ? AND kind = ?`,
			open.CycleID, codeAuditFailureKind).Scan(&state.failedAt); err != nil {
			return fmt.Errorf("auditsched: reading code-audit failure: %w", err)
		}
		return nil
	}
	if err := s.ReadTx(ctx, read); err != nil {
		return state, err
	}
	if state.anchor != "" {
		return state, nil
	}
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`, codeAuditAnchorKey, head); err != nil {
			return fmt.Errorf("auditsched: recording code-audit anchor: %w", err)
		}
		return read(tx.Reader())
	})
	return state, err
}

// readFiledItems answers the items already filed for res's unaudited range, split into
// this cycle's and earlier failed cycles', keyed by dedupe key. Both use up the cap.
func readFiledItems(ctx context.Context, s *store.Store, res CodeAuditReservation) (mine, earlier map[string]string, err error) {
	mine, earlier = map[string]string{}, map[string]string{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT e.cycle_id, e.payload_json FROM audit_evidence e JOIN audit_cycles c ON c.cycle_id = e.cycle_id
			WHERE c.loop_id = ? AND e.kind = ? AND json_extract(c.trigger_payload, '$.last_audited_sha') = ?`,
			loops.CodeAuditLoopID, codeAuditFiledKind, res.LastAuditedSHA)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cycleID, payload string
			if err := rows.Scan(&cycleID, &payload); err != nil {
				return err
			}
			var filed struct {
				DedupeKey string `json:"dedupe_key"`
				ItemID    string `json:"item_id"`
			}
			if err := json.Unmarshal([]byte(payload), &filed); err != nil {
				return err
			}
			if cycleID == res.CycleID {
				mine[filed.DedupeKey] = filed.ItemID
			} else {
				earlier[filed.DedupeKey] = filed.ItemID
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, nil, fmt.Errorf("reading filed code-audit items: %w", err)
	}
	return mine, earlier, nil
}

// ParseCodeAuditReport decodes the auditor's report file. Range and field checks happen
// against the reservation when the report is settled.
func ParseCodeAuditReport(raw []byte) (CodeAuditReport, error) {
	var report CodeAuditReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return CodeAuditReport{}, fmt.Errorf("malformed report: %w", err)
	}
	return report, nil
}

// CodeAuditBrief renders the session's brief. The diff and the full commit messages are
// files, so a large batch cannot crowd the instructions out of the context window.
func CodeAuditBrief(res CodeAuditReservation, subjects, diffPath, commitsPath, reportPath, storePath string) string {
	return fmt.Sprintf(`# Code audit of %[2]s..%[3]s

You are one fresh, detached, read-only session. The cycle below is already reserved for you. Do not call `+"`tillr-audit start`"+`, start another session, or continue an earlier one.

## Header

- **Cycle:** %[1]s
- **Last audited commit:** %[2]s
- **Target commit:** %[3]s
- **Commits in range:** %[4]d
- **Store:** %[5]s
- **Wall budget:** %[6]s
- **New-item cap:** %[7]s

## Inputs

- Diff, the output of `+"`git diff --binary %[2]s..%[3]s`"+`: `+"`%[8]s`"+`
- Commit subjects and bodies, oldest first: `+"`%[9]s`"+`

Subjects:

%[10]s

## Report

Write JSON to `+"`%[11]s`"+`, with these exact `+"`cycle_id`, `last_audited_sha`, and `target_sha`"+` values:

`+"```json"+`
{
  "cycle_id": "%[1]s",
  "last_audited_sha": "%[2]s",
  "target_sha": "%[3]s",
  "outcome": "findings-routed",
  "findings": [
    {
      "dedupe_key": "lowercase-cause-slug",
      "title": "one line naming the bug",
      "failure_mode": "what goes wrong, and when",
      "evidence": "reproduction, or the path through the code that proves it",
      "affected_invariant": "the rule the code breaks",
      "acceptance": "one checkable sentence that is true once it is fixed",
      "paths": ["path/in/repo"],
      "duplicate_of": "open item ID or trunk commit that already covers it; omit when new"
    }
  ]
}
`+"```"+`

With no findings, use `+"`\"outcome\": \"no-change\", \"no_change_reason\": \"...\", \"findings\": []`"+`.

End with `+"`RESULT: done`"+`.

## Playbook

%[12]s`,
		res.CycleID, res.LastAuditedSHA, res.TargetSHA, res.CommitsAudited, storePath, res.WallBudget,
		strconv.Itoa(res.SelfFileCap), diffPath, commitsPath, subjects, reportPath, res.Playbook)
}

// CodeAuditItemBody renders the request body for one finding.
func CodeAuditItemBody(res CodeAuditReservation, f CodeAuditFinding) string {
	body := fmt.Sprintf("Failure mode: %s\n\nEvidence: %s\n\nAffected invariant: %s\n\nAcceptance: %s\n",
		f.FailureMode, f.Evidence, f.AffectedInvariant, f.Acceptance)
	if len(f.Paths) > 0 {
		body += "\nPaths: " + strings.Join(f.Paths, ", ") + "\n"
	}
	return body + fmt.Sprintf("\nFound by the code audit of %s..%s (cycle %s).\n", res.LastAuditedSHA, res.TargetSHA, res.CycleID)
}
