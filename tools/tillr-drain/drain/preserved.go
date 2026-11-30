package drain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

type PreservedWork = preserved.PreservedWork
type PreservedFile = preserved.PreservedFile

var ReadPreservedWork = preserved.ReadPreservedWork

// preserveWork finishes all Git work before the short event write.
func (l *Loop) preserveWork(ctx context.Context, lane, runID, reason string) error {
	return l.preserveWorkFromBase(ctx, lane, runID, "", reason)
}

func (l *Loop) nodeBaseOnCandidate(ctx context.Context, target, itemBase, head, nodeBase string) string {
	return lanepool.NodeBaseOnCandidate(ctx, target, itemBase, head, nodeBase)
}

func (l *Loop) prunePreservedWork(ctx context.Context) error {
	return l.prunePreservedRepositories(ctx, "", 0)
}

// Discovery only selects repositories. The sweep rechecks each ref under the
// repository lock and store writer, just as it does for the main repository.
func (l *Loop) prunePreservedRepositories(ctx context.Context, skip string, mode refSweepMode) error {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	repos := map[string]bool{}
	var due []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		saved, err := ReadPreservedWork(r)
		if err != nil {
			return err
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		for _, p := range saved {
			repo := filepath.Clean(p.Repository)
			if p.Pruned || repo == skip || repos[repo] {
				continue
			}
			var state string
			err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, p.ItemID).Scan(&state)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			if err == sql.ErrNoRows || finishedState(declared.Parsed, state) {
				repos[repo] = true
				due = append(due, repo)
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		return err
	}
	var sweepErr error
	for _, repo := range due {
		refs, err := sweepRefs(ctx, RefSweepRequest{Root: repo, Store: l.cfg.Store, At: l.cfg.Now()}, mode|sweepPreservedOnly)
		if err != nil {
			sweepErr = errors.Join(sweepErr, fmt.Errorf("%s: %w", repo, err))
			continue
		}
		l.reportPrunedRefs(refs)
	}
	return sweepErr
}

func preservedFacts(ctx context.Context, storePath string, spec StageSpec) (string, error) {
	itemID := spec.ItemID
	if spec.BlockConflict != nil {
		itemID = spec.BlockConflict.ItemID
	}
	return lanepool.PreservedFacts(ctx, storePath, itemID)
}

func (l *Loop) workflowPredecessorRun(ctx context.Context, d Decision) (string, error) {
	if l.cfg.Store == "" || d.Workflow == nil || d.Attempt <= 0 {
		return "", nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer s.Close()
	current := ""
	if d.RunRequest != nil {
		current = d.RunRequest.RunID
	}
	var fallback, staged string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var hasNodes bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='node_runs')`).Scan(&hasNodes); err != nil || !hasNodes {
			return err
		}
		rows, err := effectiveNodeRuns(r, d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		for _, n := range rows {
			if n.RunID == "" || n.RunID == current {
				continue
			}
			fallback = n.RunID
			if _, statErr := os.Stat(RunDir(l.cfg.Root, n.RunID)); statErr == nil {
				staged = n.RunID
			}
		}
		return nil
	})
	if staged != "" {
		return staged, err
	}
	return fallback, err
}

func (l *Loop) preservedWorkForDecision(ctx context.Context, d Decision, runID string) (*PreservedWork, error) {
	if l.cfg.Store == "" {
		return nil, nil
	}
	itemID := d.ItemID
	if itemID == "" && d.RunRequest != nil {
		itemID = d.RunRequest.RunID
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var found *PreservedWork
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		saved, err := ReadPreservedWork(r)
		if err != nil {
			return err
		}
		findByRun := func(targetRun string) *PreservedWork {
			if targetRun == "" {
				return nil
			}
			var match *PreservedWork
			for i := range saved {
				p := saved[i]
				if !p.Pruned && p.RunID == targetRun {
					copy := p
					match = &copy
				}
			}
			return match
		}
		if found = findByRun(runID); found != nil {
			return nil
		}
		if found = findByRun(d.SupersedesRunID); found != nil {
			return nil
		}
		if d.Workflow != nil && d.Attempt > 0 {
			var hasNodes bool
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='node_runs')`).Scan(&hasNodes); err != nil {
				return err
			}
			if hasNodes {
				rows, err := effectiveNodeRuns(r, itemID, d.Attempt)
				if err != nil {
					return err
				}
				attemptRuns := make(map[string]bool, len(rows))
				for _, n := range rows {
					if n.RunID != "" {
						attemptRuns[n.RunID] = true
					}
				}
				for i := range saved {
					p := saved[i]
					if !p.Pruned && attemptRuns[p.RunID] {
						copy := p
						found = &copy
					}
				}
				return nil
			}
		}
		if runID == "" && d.Attempt == 0 {
			for i := range saved {
				p := saved[i]
				if !p.Pruned && p.ItemID == itemID {
					copy := p
					found = &copy
				}
			}
		}
		return nil
	})
	return found, err
}
