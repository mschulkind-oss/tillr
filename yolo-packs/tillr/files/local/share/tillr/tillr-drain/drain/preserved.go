package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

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
	return l.prunePreservedRepositories(ctx, "", 0, nil)
}

// Discovery only selects repositories. The sweep rechecks each ref under the
// repository lock and store writer, just as it does for the main repository.
func (l *Loop) prunePreservedRepositories(ctx context.Context, skip string, mode refSweepMode, busy *bool) error {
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
		refs, err := sweepRefsTrackingBusy(ctx, RefSweepRequest{Root: repo, Store: l.cfg.Store, At: l.cfg.Now(), GitEnv: l.cfg.ChildEnv}, mode|sweepPreservedOnly, busy)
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

func (l *Loop) preservedWorkForDecision(ctx context.Context, decision Decision, runID string) (*PreservedWork, error) {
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
		namedReadOnly, err := preservedRunIsReadOnly(r, decision.ItemID, runID)
		if err != nil {
			return err
		}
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
		if found != nil && !namedReadOnly {
			return nil
		}
		if !namedReadOnly {
			return nil
		}

		// A read-only review or judge can finish an attempt without producing a
		// preserved ref. Do not turn its missing review snapshot into a required
		// donor; carry the newest earlier code-producing run instead.
		wantRepo := ""
		if decision.LaneID != "" {
			wantRepo = filepath.Clean(l.lanePinRepository(decision.LaneID))
		}
		found = nil
		for _, i := range preservedNewestRunOrder(saved) {
			p := saved[i]
			if p.ItemID != decision.ItemID || p.Ref == "" || (wantRepo != "" && filepath.Clean(p.Repository) != wantRepo) {
				continue
			}
			readOnly, err := preservedRunIsReadOnly(r, decision.ItemID, p.RunID)
			if err != nil {
				return err
			}
			if readOnly {
				continue
			}
			copy := p
			found = &copy
			return nil
		}
		return nil
	})
	return found, err
}

// preservedNewestRunOrder reduces saved to the last unpruned record per RunID and returns
// each survivor's final append index, newest first by that latest save (D-ORPD1). For saves
// [A1, B1, A2] it returns the index of A2 before the index of B1, so A wins over B.
func preservedNewestRunOrder(saved []PreservedWork) []int {
	latest := map[string]int{}
	for i, p := range saved {
		if p.Pruned {
			continue
		}
		latest[p.RunID] = i
	}
	idx := make([]int, 0, len(latest))
	for _, i := range latest {
		idx = append(idx, i)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(idx)))
	return idx
}

// latestPreservedDonorForRetry selects the one newest eligible preserved donor for an
// operator retry of decision.ItemID on the repository targetRepo (D-ORPD1). Records are
// reduced to the last unpruned record per RunID before filtering, read-only runs are
// never donors, and no older record is ever substituted for the newest one.
func (l *Loop) latestPreservedDonorForRetry(ctx context.Context, decision Decision, targetRepo string) (*PreservedWork, error) {
	if l.cfg.Store == "" || decision.ItemID == "" {
		return nil, nil
	}
	wantRepo := filepath.Clean(targetRepo)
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
		for _, i := range preservedNewestRunOrder(saved) {
			p := saved[i]
			if p.ItemID != decision.ItemID || p.Ref == "" || filepath.Clean(p.Repository) != wantRepo {
				continue
			}
			readOnly, err := preservedRunIsReadOnly(r, decision.ItemID, p.RunID)
			if err != nil {
				return err
			}
			if readOnly {
				continue
			}
			copy := p
			found = &copy
			return nil
		}
		return nil
	})
	return found, err
}

// preservedWantRepo is the repository a lane's preserved donor must come from first.
func preservedWantRepo(root string) string {
	if root == "" {
		return ""
	}
	return filepath.Clean(root)
}

// prependBlock puts block ahead of body as the brief joins them, and moves the tracked
// protected span [start, end) with the text it sits in. A start of -1 stays untracked.
func prependBlock(block, body string, start, end int) (string, int, int) {
	lead := len(body) - len(strings.TrimLeftFunc(body, unicode.IsSpace))
	joined := block + "\n\n" + strings.TrimSpace(body)
	if start < 0 {
		return joined, -1, -1
	}
	shift := len(block) + len("\n\n") - lead
	return joined, start + shift, end + shift
}

// shiftSpan moves a tracked span by delta bytes; an untracked span stays -1, -1.
func shiftSpan(start, end, delta int) (int, int) {
	if start < 0 {
		return -1, -1
	}
	return start + delta, end + delta
}

// preservedFactsWithProtected renders the item's preserved listing and picks the
// protected donor index from one read snapshot (D-ORPD3). It returns (nil, -1, nil)
// when there is nothing to list.
func preservedFactsWithProtected(ctx context.Context, storePath string, spec StageSpec, wantRepo string) ([]lanepool.PreservedFactEntry, int, error) {
	itemID := spec.ItemID
	if spec.BlockConflict != nil {
		itemID = spec.BlockConflict.ItemID
	}
	if storePath == "" || itemID == "" {
		return nil, -1, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, -1, err
	}
	defer s.Close()
	var entries []lanepool.PreservedFactEntry
	protectedIdx := -1
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		entries, rerr = lanepool.PreservedFactsListFromReader(r, itemID)
		if rerr != nil || len(entries) == 0 {
			return rerr
		}
		protectedIdx, rerr = selectProtectedPreservedIndex(r, itemID, wantRepo, entries)
		return rerr
	})
	if err != nil {
		return nil, -1, err
	}
	return entries, protectedIdx, nil
}

// selectProtectedPreservedIndex chooses the listing entry that the brief must keep: the
// newest eligible live donor for wantRepo, else for any repository, else the first live
// entry, else the newest entry. It reads the same snapshot that produced entries.
func selectProtectedPreservedIndex(r *store.Reader, itemID, wantRepo string, entries []lanepool.PreservedFactEntry) (int, error) {
	saved, err := ReadPreservedWork(r)
	if err != nil {
		return -1, err
	}
	order := preservedNewestRunOrder(saved)
	find := func(filterRepo bool) (int, bool, error) {
		for _, i := range order {
			p := saved[i]
			if p.ItemID != itemID || p.Ref == "" || (filterRepo && filepath.Clean(p.Repository) != wantRepo) {
				continue
			}
			readOnly, err := preservedRunIsReadOnly(r, itemID, p.RunID)
			if err != nil {
				return -1, false, err
			}
			if readOnly {
				continue
			}
			repo := filepath.Clean(p.Repository)
			for i, e := range entries {
				if e.Live && e.Ref == p.Ref && e.Repository == repo {
					return i, true, nil
				}
			}
			return -1, false, fmt.Errorf("preserved donor %s from run %s is missing from the listing", p.Ref, p.RunID)
		}
		return -1, false, nil
	}
	if wantRepo != "" {
		idx, ok, err := find(true)
		if err != nil || ok {
			return idx, err
		}
	}
	idx, ok, err := find(false)
	if err != nil || ok {
		return idx, err
	}
	for i, e := range entries {
		if e.Live {
			return i, nil
		}
	}
	return 0, nil
}

// preservedRunIsReadOnly reports whether work from runID came from a non-code-producing
// stage (D-JL41): a read-only run table entry, a read-only escape refusal, or a recorded
// review/judge or read-only workflow stage.
func preservedRunIsReadOnly(r *store.Reader, itemID, runID string) (bool, error) {
	inReadOnly, err := runInReadOnlyRuns(r, runID)
	if err != nil || inReadOnly {
		return inReadOnly, err
	}
	var escaped sql.NullBool
	err = r.QueryRow(`SELECT json_extract(payload,'$.read_only_escape') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&escaped)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	if escaped.Valid && escaped.Bool {
		return true, nil
	}
	var raw []byte
	err = r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? AND json_extract(payload,'$.run_request.run_id') = ? ORDER BY seq DESC LIMIT 1`, DecisionKind, itemID, runID).Scan(&raw)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var d Decision
	if err := json.Unmarshal(raw, &d); err != nil {
		return false, err
	}
	if d.Seat == "review" || d.Seat == "judge" {
		return true, nil
	}
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		stage := d.Workflow.Stages[d.NodeIndex]
		if stage.Seat == "review" || stage.Seat == "judge" {
			return true, nil
		}
		access := stage.Access
		return access == "read" || access == "read_only" || access == "read-only", nil
	}
	return false, nil
}

// operatorRetryDonor decides whether an operator retry carries the latest preserved donor
// forward (D-ORPD2). It returns nil when the retry does not qualify or no donor exists. On
// a non-fork lane a selected donor moves the stage's base to the actual trunk tip, so the
// replay applies onto current trunk and not onto a stale or clean base.
func (l *Loop) operatorRetryDonor(ctx context.Context, decision *Decision, spec *StageSpec, freshCandidateRetry, freshCandidateReturn, revertedSession bool) (*PreservedWork, error) {
	if l.nonLanding || decision == nil || spec == nil || decision.Action != ActionRetry || decision.Reason != ReasonRetry {
		return nil, nil
	}
	if decision.Workflow == nil || decision.RunRequest == nil || decision.ConflictID != "" || evaluatorNode(*decision) {
		return nil, nil
	}
	// Section 2.1: only a primary-worktree build stage qualifies, never a filing, split,
	// rewrite, design continuation, left-undone, or desk-document dispatch.
	if decision.BlockConflict != nil || decision.SplitCall != nil || decision.RewriteCall != nil || decision.FilingRead ||
		decision.DesignContinuationFrom != "" || len(decision.LeftUndone) > 0 || decision.LeftUndoneCandidate != nil || decision.DeskDocument != "" {
		return nil, nil
	}
	if freshCandidateRetry || freshCandidateReturn || revertedSession {
		return nil, nil
	}
	// An explicit D-JL38 replay-conflict restart keeps its recorded ReplayConflict and stays clean.
	if decision.RetryCandidate != nil && len(decision.RetryCandidate.ReplayConflict) > 0 {
		return nil, nil
	}
	if spec.Node == nil || spec.Node.Access == "read_only" || spec.Node.Access == "read-only" || spec.Node.Kind == "command" {
		return nil, nil
	}
	if strings.HasPrefix(decision.RunRequest.WorkingDir, "nodes/") || (spec.KeptHeadSHA != "" && spec.KeptHeadSHA != spec.BaseSHA) {
		return nil, nil
	}
	donor, err := l.latestPreservedDonorForRetry(ctx, *decision, l.lanePinRepository(decision.LaneID))
	if err != nil || donor == nil {
		return nil, err
	}
	// Drop kept commits so LaneStager.Stage cannot revert the base files to an older base.
	spec.KeptHeadSHA, spec.KeptItemBaseSHA = "", ""
	if l.laneForkTarget(decision.LaneID) == "" {
		tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return nil, err
		}
		spec.BaseSHA, spec.ItemBaseSHA = tip, tip
		spec.BaseAdvanceNote = ""
	} else {
		spec.ItemBaseSHA = spec.BaseSHA
	}
	return donor, nil
}
