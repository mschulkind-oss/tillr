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
		refs, err := sweepRefs(ctx, RefSweepRequest{Root: repo, Store: l.cfg.Store, At: l.cfg.Now(), GitEnv: l.cfg.ChildEnv}, mode|sweepPreservedOnly)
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
	var latest string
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
			if n.RunID == "" || n.RunID == current || n.Outcome == "" || n.Outcome == "running" || n.Outcome == "skipped" {
				continue
			}
			latest = n.RunID
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if latest == "" {
		return "", nil
	}
	runDir := RunDir(l.cfg.Root, latest)
	if _, statErr := os.Stat(runDir); statErr != nil {
		return "", &lanepool.PreserveHoldError{
			Reason: ReasonPredecessorUnstaged,
			Err:    fmt.Errorf("latest predecessor run %s has no staged files at %s: %w", latest, runDir, statErr),
		}
	}
	return latest, nil
}

func (l *Loop) preservedWorkForDecision(ctx context.Context, _ Decision, runID string) (*PreservedWork, error) {
	if l.cfg.Store == "" || runID == "" {
		return nil, nil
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
		for i := range saved {
			p := saved[i]
			if !p.Pruned && p.RunID == runID {
				copy := p
				found = &copy
			}
		}
		return nil
	})
	return found, err
}
