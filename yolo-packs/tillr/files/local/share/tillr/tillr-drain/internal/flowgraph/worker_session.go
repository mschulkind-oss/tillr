package flowgraph

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// WorkerSession records the lane and harness handle a refused worker left. Each
// returned turn has a new run id, so its ending remains a separate chain record.
type WorkerSession struct {
	RunID       string    `json:"run_id,omitempty"`
	SessionID   string    `json:"session_id"`
	LaneDir     string    `json:"lane_dir"`
	LaneID      string    `json:"lane_id"`
	BaseSHA     string    `json:"base_sha"`
	HeadSHA     string    `json:"head_sha,omitempty"`
	Backend     string    `json:"backend"`
	Route       string    `json:"route,omitempty"`
	Workflow    *Workflow `json:"workflow,omitempty"`
	NodeIndex   int       `json:"node_index,omitempty"`
	NodeBaseSHA string    `json:"node_base_sha,omitempty"`
	Attempt     int       `json:"attempt,omitempty"`
}

// AppendConflictContinuationPayload carries the current conflict into a resumed
// design turn. The original brief is intentionally not replayed on continuation.
func AppendConflictContinuationPayload(prompt, root, runID string, c *item.Conflict) string {
	if c == nil {
		return prompt
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return prompt
	}
	delta := "New conflict payload for " + c.ConflictID + ":\n" + string(payload)
	if root != "" && runID != "" {
		delta += "\nCurrent conflict.json: " + filepath.Join(drainmodel.LoopDir(root), runID, "conflict.json")
	}
	delta += "\nRead this conflict record before acting; it is the new input for this design turn."
	if strings.Contains(prompt, delta) {
		return prompt
	}
	prompt = strings.TrimRight(prompt, "\n")
	if prompt != "" {
		prompt += "\n\n"
	}
	return prompt + delta
}

func ObjectorSessionReason(c item.Conflict, req *run.Request) string {
	if c.ObjectorSessionID == "" {
		return "no-worker-session"
	}
	if req == nil || c.ObjectorBackend != req.Backend || c.ObjectorRoute != req.Route() {
		return "seat-changed"
	}
	if len(req.Command) > 0 {
		body, err := os.ReadFile(filepath.Join(filepath.Dir(req.Command[0]), "pause-kind"))
		if err == nil {
			switch strings.TrimSpace(string(body)) {
			case run.PauseAtGap, run.PauseWhereItStands:
				return "resumed-worker"
			}
		}
		return "cannot-resume"
	}
	return "cannot-resume"
}

func NodeSourceAttempt(r *store.Reader, itemID string, attempt int, node string) (int, error) {
	cur := attempt
	seen := map[int]bool{cur: true}
	for {
		var next int
		err := r.QueryRow(`SELECT source_attempt FROM node_reused WHERE item_id=? AND attempt=? AND node_id=?`, itemID, cur, node).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			return cur, nil
		}
		if err != nil {
			return 0, err
		}
		if next <= 0 || seen[next] {
			return cur, nil
		}
		seen[next] = true
		cur = next
	}
}

type WorkflowNodeRow struct{ NodeID, RunID, Outcome string }

func EffectiveNodeRuns(r *store.Reader, itemID string, attempt int) ([]WorkflowNodeRow, error) {
	query := `SELECT node_id,run_id,outcome,rowid AS position FROM node_runs WHERE item_id=? AND attempt=?` +
		` UNION ALL SELECT n.node_id,n.run_id,n.outcome,n.rowid AS position FROM node_runs n JOIN node_reused x ON x.item_id=n.item_id AND x.source_attempt=n.attempt AND x.node_id=n.node_id WHERE x.item_id=? AND x.attempt=?`
	rows, err := r.Query(query+` ORDER BY position`, itemID, attempt, itemID, attempt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkflowNodeRow{}
	for rows.Next() {
		var n WorkflowNodeRow
		var position int64
		if err := rows.Scan(&n.NodeID, &n.RunID, &n.Outcome, &position); err != nil {
			return nil, err
		}
		result = append(result, n)
	}
	return result, rows.Err()
}

// ReturnedNodeSource answers the attempt whose run of node a returned resume reuses: the
// returned session's attempt, or the attempt that one reused the node from, provided a run
// of the node is recorded there. A session recorded without an attempt, or a reuse that
// names an attempt where the node never ran, falls back to the latest earlier attempt in
// which the node passed or was skipped. Reusing an attempt with no run of the node would leave the node
// without an outcome, so the workflow would dispatch it again after the resumed writer,
// and a first node's staging resets the lane to the base, away from the offered commit.
// ok is false when no earlier attempt ran the node.
func ReturnedNodeSource(r *store.Reader, itemID string, from, before int, node string) (int, bool, error) {
	if from > 0 {
		source, err := NodeSourceAttempt(r, itemID, from, node)
		if err != nil {
			return 0, false, err
		}
		var ran bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_runs WHERE item_id=? AND attempt=? AND node_id=? AND outcome IN ('passed', 'skipped'))`, itemID, source, node).Scan(&ran); err != nil {
			return 0, false, err
		}
		if ran {
			return source, true, nil
		}
	}
	var source int
	err := r.QueryRow(`SELECT attempt FROM node_runs WHERE item_id=? AND node_id=? AND outcome IN ('passed', 'skipped') AND attempt<? ORDER BY attempt DESC LIMIT 1`, itemID, node, before).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return source, true, nil
}

// CopyPreservedPlanOutputs carries regular non-invalid files (such as do-it-now or
// proposal) into a resumed planner turn's output directory so finished work is kept.
func CopyPreservedPlanOutputs(srcDir, dstDir, skipFile string) error {
	entries, err := os.ReadDir(srcDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == skipFile {
			continue
		}
		src := filepath.Join(srcDir, name)
		info, err := os.Lstat(src)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		dst := filepath.Join(dstDir, name)
		if _, err := os.Lstat(dst); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dstDir, 0755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, raw, 0644); err != nil {
			return err
		}
	}
	return nil
}

const GoPackageVerdictsPriorFile = "gate.go-packages.prior-run"
