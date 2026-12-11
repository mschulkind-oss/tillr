package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/prepausecompact"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// compactionUnavailableError reports that the previous desk session could not
// be opened or compacted before any paid compaction was dispatched, so the
// caller may safely fall back to starting a fresh desk session.
type compactionUnavailableError struct {
	err error
}

func (e *compactionUnavailableError) Error() string { return e.err.Error() }
func (e *compactionUnavailableError) Unwrap() error { return e.err }

func designerCompactionFile(l *Loop, session, checkpoint string) string {
	return desk.DesignerCompactionFile(l.cfg.LaneRoot, session, checkpoint)
}

func compactionDocument(r *store.Reader, d Decision) (string, error) {
	if item.IsCommentItem(d.ItemID) {
		batch, err := item.ReadCommentBatch(r, d.ItemID)
		if err != nil {
			return "", err
		}
		if batch == nil {
			return "", fmt.Errorf("comment item %s has no batch", d.ItemID)
		}
		return batch.Document, nil
	}
	if d.DeskDocument != "" {
		return d.DeskDocument, nil
	}
	var designDoc, seat, allowedRaw string
	err := r.QueryRow(`SELECT COALESCE(design_doc, ''), COALESCE(seat, ''), COALESCE(allowed_paths, '') FROM items WHERE item_id = ?`, d.ItemID).Scan(&designDoc, &seat, &allowedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("designer compaction item %s has no document", d.ItemID)
	}
	if err != nil {
		return "", err
	}
	var allowed []string
	if allowedRaw != "" {
		if err := json.Unmarshal([]byte(allowedRaw), &allowed); err != nil {
			return "", err
		}
	}
	row := itemRow{ItemID: d.ItemID, DesignDoc: designDoc, Seat: seat, Allowed: allowed}
	if doc := deskDocument(row, nil); doc != "" {
		return doc, nil
	}
	if doc, ok := cleanDeskMarkdownPath(designDoc); ok {
		return doc, nil
	}
	return "", fmt.Errorf("designer compaction item %s has no document", d.ItemID)
}

func (l *Loop) ensureDesignerCompaction(ctx context.Context, d Decision) (*compactionJournal, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	var previous *lastDesigner
	var held bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var he error
		if held, he = storelog.SessionHoldsCall(r, d.DesignerSessionID); he != nil {
			return he
		}
		doc, e := compactionDocument(r, d)
		if e != nil {
			return e
		}
		previous, e = readDesigner(r, doc)
		if e == nil && d.RunRequest != nil {
			if keyed, ke := readDesignerFor(r, doc, d.RunRequest.Backend, d.RunRequest.Route()); ke != nil || keyed != nil {
				previous, e = keyed, ke
			}
		}
		return e
	})
	s.Close()
	if err != nil {
		return nil, err
	}
	if held {
		// D-LC10: compaction would drop the call a promptless resume replays.
		l.reportf("loop: compact %s skipped: session holds an open or answered landing call\n", d.DesignerSessionID)
		return nil, nil
	}
	if previous == nil || previous.SessionID != d.DesignerSessionID {
		return nil, fmt.Errorf("designer checkpoint changed before compaction")
	}
	if err = checkRunID(previous.RunID); err != nil {
		return nil, err
	}
	if !run.IsSessionID(previous.SessionID) {
		return nil, fmt.Errorf("invalid designer session id")
	}
	path := designerCompactionFile(l, previous.SessionID, previous.RunID)
	raw, err := os.ReadFile(path)
	var j compactionJournal
	if err == nil {
		if err = json.Unmarshal(raw, &j); err != nil {
			return nil, fmt.Errorf("ambiguous compaction journal: %w", err)
		}
		if j.SessionID != previous.SessionID || j.Checkpoint != previous.RunID {
			return nil, fmt.Errorf("ambiguous compaction journal identity")
		}
		if j.Receipt == nil {
			// A receipt written before the journal was completed is recoverable too.
			receipt, readErr := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, j.RunID), "compaction.json"))
			if readErr == nil {
				j.Receipt = &designerCompaction{}
				if err = json.Unmarshal(receipt, j.Receipt); err != nil {
					return nil, err
				}
			} else if os.IsNotExist(readErr) {
				if err = recoverCompaction(&j); err != nil {
					return nil, err
				}
			} else {
				return nil, readErr
			}
			if err = writeCompactionJournal(path, j, false); err != nil {
				return nil, err
			}
		}
	} else if os.IsNotExist(err) {
		info, e := os.Stat(previous.Transcript)
		if e != nil {
			return nil, &compactionUnavailableError{err: e}
		}
		j = compactionJournal{SessionID: previous.SessionID, Checkpoint: previous.RunID, Transcript: previous.Transcript, Offset: info.Size(), RunID: d.RunRequest.RunID, ItemID: d.ItemID}
		if err = writeCompactionJournal(path, j, true); err != nil {
			return nil, err
		}
		var runBin string
		var baseEnv []string
		if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
			runBin = ps.RunBin
			baseEnv = ps.baseEnv()
		} else {
			baseEnv = os.Environ()
		}
		compactBin, compactPrefix := compactCommand(d.RunRequest, runBin, l.cfg.GetEnv)
		args := append([]string{}, compactPrefix...)
		args = append(args, d.RunRequest.Command[1:]...)
		if len(compactPrefix) > 0 && compactPrefix[0] == "pi-compact" && len(d.RunRequest.Command) > 0 && d.RunRequest.Command[0] != "" {
			args = append(args, "--pi-dir", filepath.Dir(d.RunRequest.Command[0]))
		}
		args = append(args, "--session-id", d.DesignerSessionID)
		if len(compactPrefix) > 0 && compactPrefix[0] == "pi-compact" && previous.Transcript != "" {
			args = append(args, "--session-file", previous.Transcript)
		}
		cmd := exec.CommandContext(ctx, compactBin, args...)
		cmd.Dir = l.laneTarget(d.LaneID)
		env := append(withoutProcessEnv(baseEnv, "BOARD_DRAIN_RUN", "BOARD_DRAIN_SESSION", "TILLR_COMPACTION_JOURNAL", "TILLR_NON_LANDING", "TILLR_REPO_ROOT", "TILLR_PI_BUILDS_DIR"),
			"BOARD_DRAIN_RUN="+d.RunRequest.RunID,
			"BOARD_DRAIN_SESSION="+d.DesignerSessionID,
			"TILLR_COMPACTION_JOURNAL="+path,
		)
		if l.cfg.Root != "" {
			if absRoot, err := filepath.Abs(l.cfg.Root); err == nil {
				env = append(env, "TILLR_REPO_ROOT="+absRoot)
			}
		}
		if l.nonLanding {
			env = append(env, "TILLR_NON_LANDING=1")
		}
		if buildsDir := l.piBuildsDir(); buildsDir != "" {
			env = append(env, "TILLR_PI_BUILDS_DIR="+buildsDir)
		}
		cmd.Env = withGitCeilingEnv(env, l.cfg.LaneRoot)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		raw, err = cmd.Output()
		if err != nil {
			if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
				return nil, &compactionUnavailableError{err: fmt.Errorf("compact designer %s unavailable before compaction: %w: %s", d.DesignerSessionID, err, stderr.String())}
			}
			return nil, fmt.Errorf("compact designer %s (completion may be ambiguous): %w: %s", d.DesignerSessionID, err, stderr.String())
		}
		j.Receipt = &designerCompaction{}
		if err = json.Unmarshal(raw, j.Receipt); err != nil {
			return nil, err
		}
		if j.Receipt.Skipped {
			_ = os.Remove(path)
			reason := strings.TrimSpace(j.Receipt.Reason)
			if reason == "" {
				reason = "nothing to compact"
			}
			l.reportf("loop: compact %s skipped: %s\n", d.DesignerSessionID, reason)
			return nil, nil
		}
		if j.Receipt.TokensBefore == nil || j.Receipt.TokensAfter == nil {
			return nil, fmt.Errorf("compact omitted token measurements")
		}
		if err = writeCompactionJournal(path, j, false); err != nil {
			return nil, err
		}
		l.reportf("loop: compact %s: %d -> %d estimated tokens, %s\n", d.DesignerSessionID, *j.Receipt.TokensBefore, *j.Receipt.TokensAfter, spendWords(&run.Usage{Tokens: j.Receipt.Tokens, CostUSD: j.Receipt.CostUSD}))
	} else {
		return nil, err
	}
	if j.Receipt == nil || j.Receipt.TokensBefore == nil || j.Receipt.TokensAfter == nil {
		return nil, fmt.Errorf("ambiguous compaction receipt")
	}
	raw, err = json.Marshal(j.Receipt)
	if err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(RunDir(l.cfg.Root, d.RunRequest.RunID), "compaction.json"), raw, 0644); err != nil {
		return nil, err
	}
	return &j, nil
}

// SetPrePauseCompactor overrides the loop's warm-cache pre-pause compactor
// (primarily for deterministic testing). Passing nil resets to the default.
func (l *Loop) SetPrePauseCompactor(c *PrePauseCompactor) {
	l.scale.mu.Lock()
	l.scale.prePauseCompactor = c
	l.scale.mu.Unlock()
}

func (l *Loop) prePauseCompactor() *PrePauseCompactor {
	l.scale.mu.Lock()
	defer l.scale.mu.Unlock()
	if l.scale.prePauseCompactor == nil {
		nowFn := l.cfg.Now
		if nowFn == nil {
			nowFn = func() time.Time { return time.Now().UTC() }
		}
		l.scale.prePauseCompactor = NewPrePauseCompactor(
			l.defaultPrePauseCompact,
			l.recordPrePauseCompactEvent,
			nowFn,
			l.reportf,
		)
	}
	return l.scale.prePauseCompactor
}

func (l *Loop) recordPrePauseCompactEvent(ctx context.Context, payload PrePauseCompactPayload, at time.Time) error {
	if l.cfg.Store == "" {
		return nil
	}
	objectID := payload.RunID
	if objectID == "" {
		objectID = payload.ItemID
	}
	if objectID == "" {
		objectID = payload.SessionID
	}
	return appendJudgment(ctx, l.cfg.Store, PrePauseCompactKind, "run", objectID, payload, at)
}

func (l *Loop) defaultPrePauseCompact(ctx context.Context, req PrePauseCompactRequest) (PrePauseCompactReceipt, error) {
	// Honor D-LC10: never compact a session holding an open or answered landing call.
	if l.cfg.Store != "" && req.SessionID != "" {
		var held bool
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var he error
			held, he = storelog.SessionHoldsCall(r, req.SessionID)
			return he
		}); err == nil && held {
			return PrePauseCompactReceipt{}, fmt.Errorf("session %s holds an open or answered landing call", req.SessionID)
		}
	}

	// Prefer pi-compact / adapter compact when a valid session and command are available.
	if req.SessionID != "" && run.IsSessionID(req.SessionID) && len(req.Command) > 0 {
		var runBin string
		var baseEnv []string
		if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
			runBin = ps.RunBin
			baseEnv = ps.baseEnv()
		} else {
			baseEnv = os.Environ()
		}
		compactBin, compactPrefix := compactCommand(&run.Request{Command: req.Command}, runBin, l.cfg.GetEnv)
		if compactBin != "" {
			args := append([]string{}, compactPrefix...)
			args = append(args, req.Command[1:]...)
			if len(compactPrefix) > 0 && compactPrefix[0] == "pi-compact" && req.Command[0] != "" {
				args = append(args, "--pi-dir", filepath.Dir(req.Command[0]))
			}
			args = append(args, "--session-id", req.SessionID)
			if len(compactPrefix) > 0 && compactPrefix[0] == "pi-compact" && req.Transcript != "" {
				args = append(args, "--session-file", req.Transcript)
			}
			cmd := exec.CommandContext(ctx, compactBin, args...)
			if req.WorkDir != "" {
				cmd.Dir = req.WorkDir
			} else if req.LaneID != "" {
				cmd.Dir = l.laneTarget(req.LaneID)
			}
			env := append(withoutProcessEnv(baseEnv, "BOARD_DRAIN_RUN", "BOARD_DRAIN_SESSION", "TILLR_NON_LANDING", "TILLR_REPO_ROOT", "TILLR_PI_BUILDS_DIR"),
				"BOARD_DRAIN_RUN="+req.RunID,
				"BOARD_DRAIN_SESSION="+req.SessionID,
			)
			if l.cfg.Root != "" {
				if absRoot, err := filepath.Abs(l.cfg.Root); err == nil {
					env = append(env, "TILLR_REPO_ROOT="+absRoot)
				}
			}
			if l.nonLanding {
				env = append(env, "TILLR_NON_LANDING=1")
			}
			if buildsDir := l.piBuildsDir(); buildsDir != "" {
				env = append(env, "TILLR_PI_BUILDS_DIR="+buildsDir)
			}
			cmd.Env = withGitCeilingEnv(env, l.cfg.LaneRoot)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			raw, err := cmd.Output()
			if err != nil {
				return PrePauseCompactReceipt{}, fmt.Errorf("pre-pause compact %s: %w: %s", req.SessionID, err, strings.TrimSpace(stderr.String()))
			}
			var parsed designerCompaction
			if err := json.Unmarshal(raw, &parsed); err != nil {
				return PrePauseCompactReceipt{}, err
			}
			if parsed.Skipped {
				return PrePauseCompactReceipt{}, nil
			}
			receipt := PrePauseCompactReceipt{
				TokensBefore: parsed.TokensBefore,
				TokensAfter:  parsed.TokensAfter,
				Tokens:       parsed.Tokens,
				CostUSD:      parsed.CostUSD,
			}
			if l.cfg.Root != "" && req.RunID != "" {
				dir := RunDir(l.cfg.Root, req.RunID)
				if err := os.MkdirAll(dir, 0o755); err == nil {
					p := filepath.Join(dir, "prepause-compaction.json")
					if err := os.WriteFile(p, raw, 0o644); err == nil {
						receipt.SummaryPath = p
					}
				}
			}
			return receipt, nil
		}
	}

	// Fallback: emit a compact structured resume brief into the run directory so
	// resume paths have warm-handoff metadata even for non-pi backends.
	if l.cfg.Root != "" && req.RunID != "" {
		dir := RunDir(l.cfg.Root, req.RunID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return PrePauseCompactReceipt{}, err
		}
		brief := struct {
			ItemID          string `json:"item_id,omitempty"`
			RunID           string `json:"run_id"`
			LaneID          string `json:"lane_id,omitempty"`
			SessionID       string `json:"session_id,omitempty"`
			Reason          string `json:"reason"`
			LastLLMTurnAt   string `json:"last_llm_turn_at"`
			ExpectedPauseMS int64  `json:"expected_pause_ms"`
			GeneratedAt     string `json:"generated_at"`
		}{
			ItemID:          req.ItemID,
			RunID:           req.RunID,
			LaneID:          req.LaneID,
			SessionID:       req.SessionID,
			Reason:          req.Reason,
			LastLLMTurnAt:   req.LastLLMTurnAt.UTC().Format(time.RFC3339),
			ExpectedPauseMS: req.ExpectedPause.Milliseconds(),
			GeneratedAt:     l.cfg.Now().UTC().Format(time.RFC3339),
		}
		raw, err := json.MarshalIndent(brief, "", "  ")
		if err != nil {
			return PrePauseCompactReceipt{}, err
		}
		p := filepath.Join(dir, "prepause-resume-brief.json")
		if err := os.WriteFile(p, append(raw, '\n'), 0o644); err != nil {
			return PrePauseCompactReceipt{}, err
		}
		return PrePauseCompactReceipt{SummaryPath: p}, nil
	}
	return PrePauseCompactReceipt{}, nil
}

// maybePrePauseCompact runs a bounded, best-effort warm-cache pre-pause
// compaction check. Any error is logged and swallowed so the lane proceeds
// normally.
func (l *Loop) maybePrePauseCompact(ctx context.Context, req PrePauseCompactRequest) bool {
	if l == nil {
		return false
	}
	compactCtx, cancel := context.WithTimeout(ctx, prepausecompact.DefaultTimeout)
	defer cancel()
	triggered, _ := l.prePauseCompactor().MaybeCompact(compactCtx, req)
	return triggered
}

func (l *Loop) resolveLastLLMTurnAt(ctx context.Context, runID string) time.Time {
	if runID == "" {
		return time.Time{}
	}
	var ts time.Time
	if l.cfg.Store != "" {
		_ = l.readStore(ctx, func(r *store.Reader) error {
			ts = lastLLMTurnAtFromStore(r, runID)
			return nil
		})
	}
	if ts.IsZero() && l.cfg.Root != "" {
		ts = lastLLMTurnAtFromRunDir(l.cfg.Root, runID)
	}
	return ts
}

func (l *Loop) maybePrePauseCompactForDecision(ctx context.Context, d Decision, reason string, expectedPause time.Duration) bool {
	if l == nil || d.RunRequest == nil || d.RunRequest.RunID == "" {
		return false
	}
	lastTurn := l.resolveLastLLMTurnAt(ctx, d.RunRequest.RunID)
	if lastTurn.IsZero() {
		return false
	}
	sessionID := d.DesignerSessionID
	if sessionID == "" && d.LaneID != "" && l.cfg.LaneRoot != "" {
		if id, err := run.ReadSessionID(l.lanePath(d.LaneID)); err == nil {
			sessionID = id
		}
	}
	return l.maybePrePauseCompact(ctx, PrePauseCompactRequest{
		RunID:         d.RunRequest.RunID,
		ItemID:        d.ItemID,
		LaneID:        d.LaneID,
		SessionID:     sessionID,
		Reason:        reason,
		LastLLMTurnAt: lastTurn,
		ExpectedPause: expectedPause,
		WorkDir:       l.laneTarget(d.LaneID),
		Command:       d.RunRequest.Command,
	})
}

func (l *Loop) estimatedGateQueueWait(c Candidate) time.Duration {
	if l == nil || l.gateLand.GateSem == nil {
		return 0
	}
	stats := l.gateLand.GateSem.Stats()
	if stats.Waiting == 0 && stats.Active == 0 {
		return 0
	}
	waitMS := stats.QueueWaitP90MS
	if stats.QueueWaitP50MS > waitMS {
		waitMS = stats.QueueWaitP50MS
	}
	if c.GateQueueWaitMS != nil && *c.GateQueueWaitMS > 0 {
		waitMS += *c.GateQueueWaitMS
	}
	return time.Duration(waitMS) * time.Millisecond
}
