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

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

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
			return nil, e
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
			return nil, fmt.Errorf("compact designer %s (completion may be ambiguous): %w: %s", d.DesignerSessionID, err, stderr.String())
		}
		j.Receipt = &designerCompaction{}
		if err = json.Unmarshal(raw, j.Receipt); err != nil {
			return nil, err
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
