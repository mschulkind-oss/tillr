package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/competition"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// workflowProposalOnlyPredecessors reports whether stage index declares no explicit
// inputs and should inherit the findings report from a read-only control predecessor
// (such as classify, plan, or a plan replacement of stage.Parent).
func workflowProposalOnlyPredecessors(w *Workflow, index int) bool {
	_, ok := workflowProposalPredecessorIDs(w, index)
	return ok
}

func workflowProposalPredecessorIDs(w *Workflow, index int) ([]string, bool) {
	if w == nil || index < 0 || index >= len(w.Stages) {
		return nil, false
	}
	stage := w.Stages[index]
	if len(stage.Inputs) > 0 {
		return nil, false
	}
	byID := make(map[string]WorkflowStage, len(w.Stages))
	for _, s := range w.Stages {
		byID[s.ID] = s
	}
	if stage.CopiesOf != "" || stage.Parent != "" {
		if stage.Parent == "" {
			return nil, false
		}
		var preds []string
		seen := map[string]bool{}
		for _, s := range w.Stages {
			if s.Seat != "plan" || s.Access != "read_only" || !hasOnlyControlOutputs(s) {
				continue
			}
			if _, ok := s.MayReplace[stage.Parent]; !ok {
				continue
			}
			if !seen[s.ID] {
				seen[s.ID] = true
				preds = append(preds, s.ID)
			}
		}
		if len(preds) == 0 {
			return nil, false
		}
		return preds, true
	}
	var preds []string
	seen := map[string]bool{}
	for _, e := range w.Edges {
		if e.To != stage.ID {
			continue
		}
		if e.FromOutput != "" || e.ToInput != "" {
			return nil, false
		}
		pred, ok := byID[e.From]
		if !ok || pred.Access != "read_only" || pred.Parent != stage.Parent || !hasOnlyControlOutputs(pred) {
			return nil, false
		}
		if !seen[pred.ID] {
			seen[pred.ID] = true
			preds = append(preds, pred.ID)
		}
	}
	if len(preds) == 0 {
		return nil, false
	}
	return preds, true
}

func hasOnlyControlOutputs(stage WorkflowStage) bool {
	if len(stage.Outputs) == 0 {
		return false
	}
	for name, typ := range stage.Outputs {
		if typ == "graph.proposal" {
			continue
		}
		if name == deliveryOutput && typ == "json" && classificationNode(stage) {
			continue
		}
		return false
	}
	return true
}

func (l *Loop) proposalPredecessorReport(ctx context.Context, d Decision) (string, string, error) {
	preds, ok := workflowProposalPredecessorIDs(d.Workflow, d.NodeIndex)
	if !ok {
		return "", "", nil
	}
	var paths, texts []string
	if l.cfg.Store != "" {
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return "", "", err
		}
		defer s.Close()
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			hasNodes, err := tableExists(r, "node_runs")
			if err != nil || !hasNodes {
				return err
			}
			hasRuns, err := tableExists(r, "runs")
			if err != nil {
				return err
			}
			for _, predID := range preds {
				source, err := nodeSourceAttempt(r, d.ItemID, d.Attempt, predID)
				if err != nil {
					return err
				}
				var runID string
				err = r.QueryRow(
					`SELECT run_id FROM node_runs WHERE item_id=? AND attempt=? AND node_id=? AND outcome='passed'`,
					d.ItemID, source, predID,
				).Scan(&runID)
				if errors.Is(err, sql.ErrNoRows) && d.ReusedAttempt > 0 && slices.Contains(d.ReusedNodes, predID) {
					source, err = nodeSourceAttempt(r, d.ItemID, d.ReusedAttempt, predID)
					if err != nil {
						return err
					}
					err = r.QueryRow(
						`SELECT run_id FROM node_runs WHERE item_id=? AND attempt=? AND node_id=? AND outcome='passed'`,
						d.ItemID, source, predID,
					).Scan(&runID)
				}
				if errors.Is(err, sql.ErrNoRows) || runID == "" {
					continue
				}
				if err != nil {
					return err
				}
				path, text, err := l.readNodeReportForRun(r, hasRuns, runID)
				if err != nil {
					return err
				}
				if path != "" {
					paths = append(paths, path)
				}
				if strings.TrimSpace(text) != "" {
					texts = append(texts, text)
				}
			}
			return nil
		})
		if err != nil {
			return "", "", err
		}
	}
	if len(paths) == 0 && d.PreviousReport != "" && d.BlockConflict == nil {
		paths = append(paths, d.PreviousReport)
		if raw, err := os.ReadFile(d.PreviousReport); err == nil {
			if strings.TrimSpace(string(raw)) != "" {
				texts = append(texts, string(raw))
			}
		} else if !os.IsNotExist(err) {
			return "", "", err
		}
	}
	path := ""
	if len(paths) > 0 {
		path = paths[len(paths)-1]
	}
	return path, strings.Join(texts, "\n\n"), nil
}

func (l *Loop) readNodeReportForRun(r *store.Reader, hasRuns bool, runID string) (string, string, error) {
	nodeReport := filepath.Join(RunDir(l.cfg.Root, runID), "node-report.md")
	if raw, err := os.ReadFile(nodeReport); err == nil {
		return nodeReport, string(raw), nil
	} else if !os.IsNotExist(err) {
		return "", "", err
	}
	if !hasRuns {
		return "", "", nil
	}
	var refsJSON string
	if err := r.QueryRow(`SELECT artifact_refs FROM runs WHERE run_id=?`, runID).Scan(&refsJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", nil
		}
		return "", "", err
	}
	var refs []run.ArtifactRef
	if json.Unmarshal([]byte(refsJSON), &refs) != nil {
		return "", "", nil
	}
	for _, ref := range refs {
		if ref.Kind == "report" && ref.Ref != "" {
			if raw, err := os.ReadFile(ref.Ref); err == nil {
				return ref.Ref, string(raw), nil
			} else if !os.IsNotExist(err) {
				return "", "", err
			}
		}
	}
	if tail := logTail(refs); strings.TrimSpace(tail) != "" {
		return "", tail, nil
	}
	return "", "", nil
}

func nodeOutputsDir(root, runID string) string {
	return filepath.Join(RunDir(root, runID), "artifacts")
}

func (l *Loop) nodeInputPaths(ctx context.Context, d Decision) (map[string][]NodeInput, error) {
	paths := map[string][]NodeInput{}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	stage := d.Workflow.Stages[d.NodeIndex]
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		for _, e := range d.Workflow.Edges {
			if e.To != stage.ID || e.ToInput == "" {
				continue
			}
			source, err := nodeSourceAttempt(r, d.ItemID, d.Attempt, e.From)
			if err != nil {
				return err
			}
			var path string
			if err := r.QueryRow(`SELECT a.location FROM node_artifacts a JOIN node_runs n ON n.item_id=a.item_id AND n.attempt=a.attempt AND n.node_id=a.node_id AND n.run_id=a.run_id WHERE a.item_id=? AND a.attempt=? AND a.node_id=? AND a.name=? AND n.outcome='passed'`, d.ItemID, source, e.From, e.FromOutput).Scan(&path); err != nil {
				if errors.Is(err, sql.ErrNoRows) && stage.OptionalInputs[e.ToInput] {
					var outcome string
					if oErr := r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id=? AND attempt=? AND node_id=?`, d.ItemID, source, e.From).Scan(&outcome); oErr == nil && outcome == "skipped" {
						paths[e.ToInput] = append(paths[e.ToInput], NodeInput{Producer: e.From, Skipped: true})
						continue
					}
				}
				return fmt.Errorf("node-input-missing: %s.%s from %s.%s (attempt %d, source %d): %w", e.To, e.ToInput, e.From, e.FromOutput, d.Attempt, source, err)
			}
			paths[e.ToInput] = append(paths[e.ToInput], NodeInput{Producer: e.From, Path: path})
		}
		return nil
	})
	return paths, err
}

func checkNodeOutputs(root string, d Decision) ([]nodeArtifact, error) {
	stage := d.Workflow.Stages[d.NodeIndex]
	artifacts := []nodeArtifact{}
	dir := nodeOutputsDir(root, d.RunRequest.RunID)
	for _, name := range sortedNames(stage.Outputs) {
		path := filepath.Join(dir, name)
		if stage.Outputs[name] == "graph.proposal" {
			if _, err := os.Lstat(path); os.IsNotExist(err) {
				continue
			}
			if len(stage.MayReplace) == 0 {
				return nil, fmt.Errorf("proposal-not-allowed: %s", stage.ID)
			}
		}
		// No symlinks or special files: an output is the producer's regular file (or bounded bundle directory).
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("node-output-missing: %s.%s: output directory is missing or not a directory", stage.ID, name)
		}
		if stage.Outputs[name] == "bundle" {
			b, err := competition.CheckBundle(path)
			if err != nil {
				return nil, fmt.Errorf("node-output-missing: %s.%s: %w", stage.ID, name, err)
			}
			artifacts = append(artifacts, nodeArtifact{Name: name, Type: stage.Outputs[name], SHA256: b.SHA256, Location: path})
			continue
		}
		info, err = os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			if found := listOutputDirFiles(dir); len(found) > 0 {
				return nil, fmt.Errorf("node-output-missing: %s.%s: file missing or not a regular file (found in output dir: %s)", stage.ID, name, strings.Join(found, ", "))
			}
			return nil, fmt.Errorf("node-output-missing: %s.%s: file missing or not a regular file", stage.ID, name)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("node-output-missing: %s.%s: %w", stage.ID, name, err)
		}
		if stage.Outputs[name] == "json" {
			if err := uniqueJSON(raw); err != nil {
				err = fmt.Errorf("node-output-missing: %s.%s: invalid json: %w", stage.ID, name, err)
				if name == deliveryOutput && classificationNode(stage) {
					return nil, deliveryParseError{Err: err}
				}
				return nil, err
			}
		}
		artifacts = append(artifacts, nodeArtifact{Name: name, Type: stage.Outputs[name], SHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), Location: path})
	}
	return artifacts, nil
}

// listOutputDirFiles returns up to 10 sorted entry names present in dir so
// node-output-missing errors surface filename mismatches (such as <name>.json).
func listOutputDirFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return nil
	}
	const maxEntries = 10
	names := make([]string, 0, min(len(entries), maxEntries))
	for _, entry := range entries {
		if len(names) == maxEntries {
			names = append(names, "...")
			break
		}
		names = append(names, entry.Name())
	}
	return names
}

// Acceptance and the passed outcome share a transaction. A crash cannot leave
// a passed node whose declared artifacts were never recorded.
func (l *Loop) acceptNodeOutputs(ctx context.Context, d Decision, artifacts []nodeArtifact) error {
	return l.acceptNodeSettlement(ctx, &d, artifacts)
}

func (l *Loop) acceptNodeSettlement(ctx context.Context, decision *Decision, artifacts []nodeArtifact) error {
	return l.acceptNodeSettlementWithDelivery(ctx, decision, artifacts, nil)
}

func (l *Loop) acceptNodeSettlementWithDelivery(ctx context.Context, decision *Decision, artifacts []nodeArtifact, delivery *deliveryDecision) error {
	return l.acceptNodeSettlementWithExtras(ctx, decision, artifacts, delivery, nil)
}

func (l *Loop) acceptNodeSettlementWithExtras(ctx context.Context, decision *Decision, artifacts []nodeArtifact, delivery *deliveryDecision, plannerFlaw *plannerFlawCall) error {
	d := *decision
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		nodeID := d.Workflow.Stages[d.NodeIndex].ID
		for _, a := range artifacts {
			res, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(item_id,attempt,node_id,name) DO NOTHING`, d.ItemID, d.Attempt, nodeID, d.RunRequest.RunID, a.Name, a.Type, a.SHA256, a.Location)
			if err != nil {
				return err
			}
			var stored nodeArtifact
			var runID string
			if err := tx.QueryRow(`SELECT run_id,name,type,sha256,location FROM node_artifacts WHERE item_id=? AND attempt=? AND node_id=? AND name=?`, d.ItemID, d.Attempt, nodeID, a.Name).Scan(&runID, &stored.Name, &stored.Type, &stored.SHA256, &stored.Location); err != nil {
				return err
			}
			if stored != a || runID != d.RunRequest.RunID {
				if drainmodel.IsResumedRunID(d.RunRequest.RunID) && runID != d.RunRequest.RunID {
					if _, err := tx.Exec(`UPDATE node_artifacts SET run_id=?, type=?, sha256=?, location=? WHERE item_id=? AND attempt=? AND node_id=? AND name=?`,
						d.RunRequest.RunID, a.Type, a.SHA256, a.Location, d.ItemID, d.Attempt, nodeID, a.Name); err != nil {
						return err
					}
					ev := nodeOutputAccepted{
						ItemID:   d.ItemID,
						Attempt:  d.Attempt,
						NodeID:   nodeID,
						RunID:    d.RunRequest.RunID,
						Name:     a.Name,
						Type:     a.Type,
						SHA256:   a.SHA256,
						Location: a.Location,
					}
					if err := appendEffectOn(tx, nodeOutputAcceptedKind, "item", d.ItemID, ev, l.cfg.Now().UTC()); err != nil {
						return err
					}
					continue
				}
				return fmt.Errorf("node artifact %s.%s already recorded with different contents", nodeID, a.Name)
			}
			rows, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if rows > 0 {
				ev := nodeOutputAccepted{
					ItemID:   d.ItemID,
					Attempt:  d.Attempt,
					NodeID:   nodeID,
					RunID:    d.RunRequest.RunID,
					Name:     a.Name,
					Type:     a.Type,
					SHA256:   a.SHA256,
					Location: a.Location,
				}
				if err := appendEffectOn(tx, nodeOutputAcceptedKind, "item", d.ItemID, ev, l.cfg.Now().UTC()); err != nil {
					return err
				}
			}
		}
		if err := l.settleProposal(tx, &d, artifacts); err != nil {
			return err
		}
		for _, a := range artifacts {
			if a.Name == "selection" && a.Type == "json" {
				ev, settled, err := competition.ProjectSelection(tx, d.ItemID, d.Attempt, a.Location, l.cfg.Now().UTC())
				if err != nil {
					return err
				}
				if settled {
					if err := appendEffectOn(tx, competition.RoundSettledKind, "item", d.ItemID, ev, l.cfg.Now().UTC()); err != nil {
						return err
					}
				}
			}
		}
		if delivery != nil {
			if len(delivery.Topics) > 0 {
				if err := item.RecordItemTopics(ctx, tx, d.ItemID, item.TopicSourceClassify, delivery.Topics); err != nil {
					return err
				}
			}
			old, err := readDelivery(tx.Reader(), d.ItemID)
			if err != nil {
				return err
			}
			// An identical record is idempotent. A different one is a re-run
			// classification (a later attempt) and supersedes: readers take the
			// latest record, as every other delivery writer relies on.
			if old.Kind == "" || !reflect.DeepEqual(old, *delivery) {
				if err := appendEffectOn(tx, deliveryDecisionKind, "item", d.ItemID, *delivery, l.cfg.Now().UTC()); err != nil {
					return err
				}
			}
		}
		if plannerFlaw != nil {
			if _, _, err := recordPlannerFlawCall(ctx, tx, d.ItemID, *plannerFlaw, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE node_runs SET outcome='passed' WHERE run_id=?`, d.RunRequest.RunID)
		if err == nil {
			*decision = d
		}
		return err
	})
}
