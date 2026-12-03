// Architecture and invariants: docs/reference/tillr-designer-sessions.md
package drain

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// chooseDesigner applies the dispatch table in docs/reference/tillr-designer-sessions.md, in order.
// Unknown cache retention is expired, never an invented five-minute lifetime.
func chooseDesigner(d *lastDesigner, req *run.Request, at time.Time, previousAdapter string) (string, string) {
	session, reason, _ := chooseDesignerChecked(d, req, at, previousAdapter)
	return session, reason
}

func chooseDesignerChecked(d *lastDesigner, req *run.Request, at time.Time, previousAdapter string) (string, string, string) {
	if d == nil {
		return "", "no-designer", ""
	}
	if previousAdapter != "" {
		pausePath := filepath.Join(filepath.Dir(previousAdapter), "pause-kind")
		kind, err := os.ReadFile(pausePath)
		if err != nil {
			return "", "pause-kind-unreadable", fmt.Sprintf("%s: reading adapter pause-kind %s: %v", ReasonAdapterRefused, pausePath, err)
		}
		if strings.TrimSpace(string(kind)) == run.PauseCannotResume {
			return "", "cannot-resume", ""
		}
	}
	if d.Backend != req.Backend || d.Model != req.Route() {
		return "", "seat-changed", ""
	}
	if d.Transcript == "" {
		return "", ReasonSessionLost, fmt.Sprintf("%s: recorded designer transcript path is empty", ReasonSessionLost)
	}
	info, err := os.Stat(d.Transcript)
	if err != nil {
		return "", ReasonSessionLost, fmt.Sprintf("%s: %s: %v", ReasonSessionLost, d.Transcript, err)
	}
	if !info.Mode().IsRegular() {
		return "", ReasonSessionLost, fmt.Sprintf("%s: %s is not a regular file", ReasonSessionLost, d.Transcript)
	}
	if info.Mode().Perm()&0444 == 0 {
		return "", ReasonSessionLost, fmt.Sprintf("%s: %s: permission denied", ReasonSessionLost, d.Transcript)
	}
	f, err := os.Open(d.Transcript)
	if err != nil {
		return "", ReasonSessionLost, fmt.Sprintf("%s: %s: %v", ReasonSessionLost, d.Transcript, err)
	}
	f.Close()
	last, err := time.Parse(time.RFC3339Nano, d.LastRequest)
	if err == nil && d.CacheLifetimeSeconds != nil && *d.CacheLifetimeSeconds > 0 && at.Before(last.Add(time.Duration(*d.CacheLifetimeSeconds)*time.Second)) {
		return d.SessionID, "resumed-warm", ""
	}
	if d.ContextTokens != nil && *d.ContextTokens > 40000 && compactStep(req) != "" {
		return d.SessionID, "resumed-compacted", ""
	}
	return d.SessionID, "resumed-expired", ""
}

func compactStep(req *run.Request) string {
	bin, _ := compactCommand(req, "")
	return bin
}

func compactCommand(req *run.Request, runBin string) (string, []string) {
	if req == nil || len(req.Command) == 0 {
		return "", nil
	}
	path := filepath.Join(filepath.Dir(req.Command[0]), "compact")
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
		return path, nil
	}
	if filepath.Base(req.Command[0]) == "run-pi" {
		if envBin := strings.TrimSpace(os.Getenv("TILLR_RUN_BIN")); envBin != "" {
			return envBin, []string{"pi-compact"}
		}
		if runBin != "" {
			return runBin, []string{"pi-compact"}
		}
		return "tillr-run", []string{"pi-compact"}
	}
	return "", nil
}

type designerCompaction struct {
	TokensBefore *int     `json:"tokens_before"`
	TokensAfter  *int     `json:"tokens_after"`
	Tokens       *int64   `json:"tokens"`
	CostUSD      *float64 `json:"cost_usd"`
}

// Compaction is dispatch work, not a timer. Its session/checkpoint journal
// reconciles interrupted completion before another dispatch can pay again.
func (l *Loop) compactDesigner(ctx context.Context, d Decision) error {
	if d.DesignerReason != "resumed-compacted" {
		return nil
	}
	journal, err := l.ensureDesignerCompaction(ctx, d)
	if err != nil || journal == nil {
		return err
	}
	receipt := *journal.Receipt
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var recorded bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_id=?)", designerCompactedKind, journal.RunID).Scan(&recorded); err != nil {
			return err
		}
		if recorded {
			return nil
		}
		return appendEffect(tx, designerCompactedKind, journal.RunID, struct {
			ItemID    string `json:"item_id"`
			SessionID string `json:"session_id"`
			designerCompaction
		}{journal.ItemID, d.DesignerSessionID, receipt}, l.cfg.Now().UTC())
	})
}

// A partial model answer (including tool calls) is already a response. Never
// replay it as though no work happened. Error-only assistant messages are not answers.
func failedDesignerResume(d Decision, rec run.Record) (bool, error) {
	workerTurn := d.RunRequest != nil && d.RunRequest.SessionTurn && d.WorkerSessionReason == "resumed-worker"
	infraTurn := workerTurn && d.InfrastructureFrom != ""
	designTurn := d.DesignContinuationFrom != "" && d.RunRequest != nil && d.RunRequest.SessionTurn
	// A quota continuation resumes the session staged for the attempt. A run paused
	// before its harness took a first turn has that id but no conversation behind it,
	// so only the harness's explicit missing-conversation diagnostic counts here.
	quotaTurn := rec.Resumed && quotaSingleRun(d) && !strings.HasPrefix(d.DesignerReason, "resumed-") && !workerTurn && !designTurn
	if (!strings.HasPrefix(d.DesignerReason, "resumed-") && !workerTurn && !designTurn && !quotaTurn) || rec.ExitCode == nil || *rec.ExitCode == 0 || rec.State != run.StateExited {
		return false, nil
	}
	if (workerTurn || designTurn || quotaTurn) && rec.EndCause != run.EndNormalExit {
		return false, nil
	}
	sessionID := d.DesignerSessionID
	if quotaTurn || infraTurn {
		sessionID = ""
		for _, ref := range rec.ArtifactRefs {
			if ref.Kind == "lane-root" {
				dir := ref.Ref
				if infraTurn && d.RunRequest != nil && d.RunRequest.ReadOnlyGroup != "" {
					dir = run.NodeDir(ref.Ref, rec.RunID)
				}
				id, err := run.ReadSessionID(dir)
				if err != nil {
					return false, err
				}
				sessionID = id
			}
		}
		if sessionID == "" {
			return false, nil
		}
	}
	explicit := designTurn || quotaTurn || infraTurn
	sawLog, missingSession := false, explicit && missingDesignSessionDiagnostic(rec.StderrTail, sessionID)
	for _, ref := range rec.ArtifactRefs {
		if ref.Kind != "log" {
			continue
		}
		sawLog = true
		f, err := os.Open(ref.Ref)
		if err != nil {
			return false, err
		}
		scan := bufio.NewScanner(f)
		scan.Buffer(make([]byte, 64<<10), 16<<20)
		response := false
		for scan.Scan() {
			if explicit && missingDesignSessionDiagnostic(scan.Text(), sessionID) {
				missingSession = true
			}
			var e struct {
				Type    string `json:"type"`
				Message struct {
					Role       string            `json:"role"`
					StopReason string            `json:"stopReason"`
					Content    []json.RawMessage `json:"content"`
				} `json:"message"`
				AssistantMessageEvent struct {
					Type string `json:"type"`
				} `json:"assistantMessageEvent"`
			}
			if json.Unmarshal(scan.Bytes(), &e) != nil {
				continue
			}
			if e.Type == "message_update" {
				switch e.AssistantMessageEvent.Type {
				case "text_delta", "thinking_delta", "toolcall_delta", "text_end", "thinking_end", "toolcall_end":
					response = true
				}
			}
			if (e.Type == "turn_end" || e.Type == "message_end" || e.Type == "assistant") && e.Message.Role == "assistant" {
				for _, raw := range e.Message.Content {
					var content struct {
						Type     string `json:"type"`
						Text     string `json:"text"`
						Thinking string `json:"thinking"`
						Data     string `json:"data"`
					}
					if json.Unmarshal(raw, &content) != nil {
						continue
					}
					if content.Text != "" || content.Thinking != "" || content.Data != "" || content.Type == "toolCall" || content.Type == "tool_use" {
						response = true
					}
				}
			}
		}
		err = scan.Err()
		f.Close()
		if err != nil {
			return false, err
		}
		if response {
			return false, nil
		}
	}
	if explicit {
		return missingSession, nil
	}
	return sawLog, nil
}

// Match explicit harness diagnostics, not the absence of a model response.
func missingDesignSessionDiagnostic(line, id string) bool {
	return id != "" && (strings.Contains(line, "No session found matching '"+id+"'") || strings.Contains(line, "No conversation found with session ID: "+id))
}

// retireDesigners deletes only the loop's rows. Harness retention owns transcripts.
func (l *Loop) retireDesigners(ctx context.Context) error {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	docs := []string{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='last_designers')").Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		rows, err := r.Query("SELECT document FROM last_designers WHERE instr(document, char(31))=0 ORDER BY document")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc string
			if err := rows.Scan(&doc); err != nil {
				return err
			}
			docs = append(docs, doc)
		}
		return rows.Err()
	})
	s.Close()
	if err != nil || len(docs) == 0 {
		return err
	}
	questions := l.designerQuestions(ctx)
	retired := []string{}
	// refreshDocuments pins the trunk commit this pass read. Never consult the moving
	// ref here: a concurrent landing may have advanced it after that observation.
	trunkSHA := l.syncedTrunkSHA()
	for _, doc := range docs {
		if _, err := os.Stat(filepath.Join(l.cfg.Root, doc)); os.IsNotExist(err) {
			// A landing rewrites the document in place, and git unlinks a file before it
			// writes the new one, so absence from the working tree is not a deletion. The
			// trunk's tree is what says the document is gone.
			if trunkSHA == "" {
				// Standalone retirement (outside a refreshed pass) still takes one snapshot.
				trunkSHA, err = l.revParse(ctx, l.cfg.Root, l.trunkRef())
				if err != nil {
					return err
				}
			}
			listed, err := l.git(ctx, l.cfg.Root, "ls-tree", "--name-only", trunkSHA, "--", doc)
			if err != nil {
				return err
			}
			if strings.TrimSpace(listed) == "" {
				retired = append(retired, doc)
			}
			continue
		} else if err != nil {
			return err
		}
		var done bool
		if ds, ok := questions.(interface{ Done(string) (bool, error) }); ok {
			done, err = ds.Done(doc)
		}
		if err != nil {
			return err
		}
		if done {
			retired = append(retired, doc)
		}
	}
	if len(retired) == 0 {
		return nil
	}
	writable, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer writable.Close()
	return writable.WriteTx(ctx, func(tx *store.Tx) error {
		for _, doc := range retired {
			if _, err := tx.Exec("DELETE FROM last_designers WHERE document=? OR substr(document,1,?)=?", doc, len(doc+designerSep), doc+designerSep); err != nil {
				return err
			}
		}
		return nil
	})
}

const designerCompactedKind = "drain.designer-compacted"

func (l *Loop) replaceFailedDesigner(ctx context.Context, old Decision, rec run.Record, mainSHA, tick string, at time.Time, result *LoopResult, timing *PassTiming, watched []string, deferJudge bool) laneOutcome {
	var held bool
	checkWait := func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, old.ItemID).Scan(&state); err != nil || state != StateBlocked {
			return err
		}
		wait, _, err := item.ReadWaitingOn(r, old.ItemID)
		if err != nil || wait == nil || wait.Waiter == "" {
			return err
		}
		conflicts, err := item.ReadConflicts(r)
		if err == nil {
			held = conflicts[old.ItemID].HasIndependentWait(wait)
		}
		return err
	}
	if err := l.readStore(ctx, checkWait); err != nil || held {
		return laneOutcome{err: err}
	}
	if ((rec.Resumed && old.DesignerSessionID == "" && (old.RunRequest == nil || !old.RunRequest.SessionTurn)) || (old.Reason != ReasonResumeFailed && old.DesignerReason != ReasonResumeFailed)) && old.RunRequest != nil {
		return l.replaceQuotaMissingConversation(ctx, old, rec, mainSHA, tick, at, result, timing, watched, deferJudge, checkWait, &held)
	}
	sessionID := old.DesignerSessionID
	if sessionID == "" && old.Returned != nil && old.Returned.WorkerSession != nil {
		sessionID = old.Returned.WorkerSession.SessionID
	}
	if sessionID == "" {
		for _, ref := range rec.ArtifactRefs {
			if ref.Kind == "lane-root" {
				dir := ref.Ref
				if old.RunRequest != nil && old.RunRequest.ReadOnlyGroup != "" {
					dir = run.NodeDir(ref.Ref, rec.RunID)
				}
				if id, err := run.ReadSessionID(dir); err == nil && id != "" {
					sessionID = id
					break
				}
			}
		}
	}
	words := strings.TrimSpace(rec.StderrTail)
	if words == "" {
		words = strings.TrimSpace(rawLogTail(rec.ArtifactRefs))
	}
	if words == "" {
		words = strings.TrimSpace(rec.EndingException)
	}
	detail := words
	if sessionID != "" {
		if detail != "" {
			detail = fmt.Sprintf("session %s: %s", sessionID, detail)
		} else {
			detail = fmt.Sprintf("session %s: resume failed", sessionID)
		}
	} else if detail == "" {
		detail = "resume failed"
	}
	itemID := old.ItemID
	if itemID == "" && old.RunRequest != nil {
		itemID = old.RunRequest.ItemID
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: itemID, RunID: rec.RunID, LaneID: old.LaneID}, ReasonResumeFailed, detail); err != nil {
		return laneOutcome{err: err}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE comment_runs SET outcome='resume-failed' WHERE run_id=?", rec.RunID)
		return err
	})
	s.Close()
	if err != nil {
		return laneOutcome{err: err}
	}
	l.reportf("loop: resume-failed %s (%s) on %s\n", rec.RunID, sessionID, old.LaneID)
	return laneOutcome{stop: l.abandon(ctx, old.LaneID, rec.RunID, l.headOf(ctx, old.LaneID), "resume failed")}
}

func (l *Loop) replaceQuotaMissingConversation(ctx context.Context, old Decision, rec run.Record, mainSHA, tick string, at time.Time, result *LoopResult, timing *PassTiming, watched []string, deferJudge bool, checkWait func(*store.Reader) error, held *bool) laneOutcome {
	next := old
	next.Action = ActionDispatch
	next.Attempt++
	next.Reason = "resume-failed"
	next.DesignerReason = "resume-failed"
	next.DesignerSessionID = ""
	next.InfrastructureFrom = ""
	req := *old.RunRequest
	req.RunID = attemptRunID(old.ItemID, next.Attempt)
	req.Resume = false
	req.SessionTurn = false
	req.ResumePrompt = ""
	stampDecisionRequest(next, &req)
	next.RunRequest = &req
	identifyDecision(&next)
	spec := StageSpec{Policy: l.currentPolicy(), Continue: true, LaneID: next.LaneID, ItemID: next.ItemID, RunID: req.RunID, Backend: req.Backend, BaseSHA: l.laneBase(next.LaneID), WorkingDir: req.WorkingDir, TimeoutMS: req.TimeoutMS, Returned: old.Returned}
	if err := l.stageLane(ctx, spec); err != nil {
		return laneOutcome{err: err}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := checkWait(tx.Reader()); err != nil || *held {
			return err
		}
		if err := appendEffect(tx, examinationDoneKind, rec.RunID, struct{}{}, l.cfg.Now().UTC()); err != nil {
			return err
		}
		owner, err := currentLoopOwner()
		if err != nil {
			return err
		}
		if _, err = run.ReleaseLaneByRun(tx, next.LaneID, rec.RunID, false, l.cfg.Now().UTC()); err != nil {
			return err
		}
		if _, err = run.ClaimLease(ctx, tx, req, next.LaneID, l.cfg.Now().UTC()); err != nil {
			return err
		}
		if err := carryReturnedNodeInputs(tx, next); err != nil {
			return err
		}
		if err := startNode(tx, next); err != nil {
			return err
		}
		if err = recordPassDecision(tx, next, l.cfg.Now().UTC()); err != nil {
			return err
		}
		l.mu.Lock()
		l.stageLaunch.MarkLaunched(req.RunID)
		l.mu.Unlock()
		return appendEffect(tx, dispatchStartedKind, req.RunID, &pendingWork{Decision: next, BaseSHA: spec.BaseSHA, Owner: owner, ParentRunID: rec.RunID, LoopID: l.sessionID, Staged: true}, l.cfg.Now().UTC())
	})
	s.Close()
	if err != nil || *held {
		return laneOutcome{err: err}
	}
	before, err := l.snapshot(ctx, []string{l.lanePath(next.LaneID)}, watched)
	if err != nil {
		return laneOutcome{err: err}
	}
	l.addDispatched(result)
	l.reportf("loop: resume-failed %s -> new session on %s\n", rec.RunID, next.LaneID)
	replacement, log, err := l.runRestartable(ctx, req)
	if err != nil {
		return laneOutcome{err: err}
	}
	l.countSpend(result, replacement)
	stop, err := l.closeRunBracket(ctx, l.lanePath(next.LaneID), req, tick, at, before, result, watched)
	if err != nil || stop != "" {
		return laneOutcome{stop: stop, err: err}
	}
	return l.settle(ctx, next, replacement, log, mainSHA, tick, at, result, timing, watched, deferJudge)
}
