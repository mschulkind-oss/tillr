package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/openquestions"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// gateCheckInventory reads every declared check in tools/gate/checks/*.json and any
// legacy registry, separating checks the trunk proof runs from other gate checks.
func (l *Loop) gateCheckInventory(ctx context.Context) (proof map[string]bool, other map[string]string, err error) {
	proof, _, other, err = l.gateCheckInventoryWithHeavy(ctx)
	return proof, other, err
}

func (l *Loop) gateCheckInventoryWithHeavy(ctx context.Context) (proof, heavy map[string]bool, other map[string]string, err error) {
	proof = map[string]bool{}
	heavy = map[string]bool{}
	other = map[string]string{}
	if l.cfg.Root == "" {
		return proof, heavy, other, nil
	}
	var checksDir string
	if l.settingsUnreadable() {
		checksDir = filepath.Join(l.cfg.Root, filepath.FromSlash(l.postLandingSettings().ChecksDir()))
	} else {
		configured, err := settings.ReadChecksDir(l.cfg.Root)
		if err != nil {
			return nil, nil, nil, err
		}
		checksDir = filepath.Join(l.cfg.Root, filepath.FromSlash(configured))
	}
	entries, err := os.ReadDir(checksDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, nil, err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, entry.Name()))
		if err != nil {
			return nil, nil, nil, err
		}
		var check struct {
			ID, Scope, Tier string
		}
		if err := json.Unmarshal(raw, &check); err != nil {
			return nil, nil, nil, err
		}
		if check.ID == "" {
			continue
		}
		if check.Scope == "tree" && check.Tier == "heavy" {
			proof[check.ID] = true
			heavy[check.ID] = true
		} else {
			kind := strings.Trim(strings.Join([]string{check.Scope, check.Tier}, "/"), "/")
			if kind == "" {
				kind = "non-proof"
			}
			other[check.ID] = kind
		}
	}
	return proof, heavy, other, nil
}

// allHeavyPostMergeChecks answers whether every check ID in checks is a declared
// heavy post-merge check (Scope == "tree" && Tier == "heavy").
func (l *Loop) allHeavyPostMergeChecks(ctx context.Context, checks []string) (bool, error) {
	if len(checks) == 0 || l.cfg.Root == "" {
		return false, nil
	}
	_, heavy, _, err := l.gateCheckInventoryWithHeavy(ctx)
	if err != nil {
		return false, err
	}
	for _, id := range checks {
		if !heavy[id] {
			return false, nil
		}
	}
	return true, nil
}

// trunkProofLists checks against the inventory the trunk proof can actually run:
// declared heavy tree checks and the legacy rolling tier, not landing-only checks.
func (l *Loop) trunkProofLists(ctx context.Context, checks []string) (bool, error) {
	if len(checks) == 0 || l.cfg.Root == "" {
		return false, nil
	}
	proof, _, err := l.gateCheckInventory(ctx)
	if err != nil {
		return false, err
	}
	for _, id := range checks {
		if !proof[id] {
			return false, nil
		}
	}
	return true, nil
}

// classifyTrunkObstacle classifies the entries in a trunk obstacle's CHECKS field:
//   - trunkObstacleProofChecks: every entry is a check the trunk proof runs;
//   - trunkObstaclePlainCommand: at least one entry is a plain command outside the
//     gate's checks, and no entry is an unknown check id, non-proof gate check, or prose;
//   - trunkObstacleInvalid: empty CHECKS or at least one rejected entry, each with its reason.
func (l *Loop) classifyTrunkObstacle(ctx context.Context, obs Obstacle) (trunkObstacleCheck, error) {
	proof, other, err := l.gateCheckInventory(ctx)
	if err != nil {
		return trunkObstacleCheck{}, err
	}
	return triage.ClassifyTrunkObstacle(obs, proof, other), nil
}

func (l *Loop) invalidAccessObstacle(ctx context.Context, laneID string, obs Obstacle) (string, error) {
	entries := accessMissingEntries(obs.Field("MISSING"))
	if len(entries) == 0 {
		return "", nil
	}
	proof, other, err := l.gateCheckInventory(ctx)
	if err != nil {
		return "", err
	}
	target := ""
	if laneID != "" {
		target = l.laneTarget(laneID)
	}
	var rejected []string
	for _, entry := range entries {
		if len(strings.Fields(entry)) != 1 {
			continue
		}
		switch {
		case proof[entry] || other[entry] != "":
			rejected = append(rejected, fmt.Sprintf("%q is a repository gate check, not access outside the repository", entry))
		case existingInDir(target, entry) || existingInDir(l.cfg.Root, entry):
			rejected = append(rejected, fmt.Sprintf("%q is a path inside the repository, not access outside it", entry))
		}
	}
	return strings.Join(rejected, "; "), nil
}

func (l *Loop) recordObstacleHold(ctx context.Context, d Decision, obs Obstacle) error {
	baseSHA := d.NodeBaseSHA
	if baseSHA == "" && d.LaneID != "" {
		baseSHA = l.laneBase(d.LaneID)
	}
	if baseSHA == "" {
		baseSHA = obstacles.OneLine(obs.Field("BASE"))
	}
	runID := ""
	if d.RunRequest != nil {
		runID = d.RunRequest.RunID
	}
	headSHA := ""
	if d.LaneID != "" {
		headSHA = l.headOf(ctx, d.LaneID)
	}
	if obs.Kind == ObstacleAccess {
		if obs.Problem != "" {
			l.reportf("loop: %s named an incomplete access obstacle (%s): returned to its worker\n", d.ItemID, obs.Problem)
			return l.recordRefusal(ctx, Candidate{
				ItemID: d.ItemID, RunID: runID, LaneID: d.LaneID,
				Worktree: l.laneTarget(d.LaneID), BaseSHA: baseSHA, HeadSHA: headSHA,
				RefusalDetail: missingOutputDetail(obs.Problem),
			}, RefusalNoOp)
		}
		invalid, err := l.invalidAccessObstacle(ctx, d.LaneID, obs)
		if err != nil {
			return err
		}
		if invalid != "" {
			l.reportf("loop: %s named an invalid access obstacle (%s): returned to its worker\n", d.ItemID, invalid)
			return l.recordRefusal(ctx, Candidate{
				ItemID: d.ItemID, RunID: runID, LaneID: d.LaneID,
				Worktree: l.laneTarget(d.LaneID), BaseSHA: baseSHA, HeadSHA: headSHA,
				RefusalDetail: invalidAccessObstacleDetail(obs, invalid),
			}, RefusalNoOp)
		}
		if condition := declaredObstacleProbe(obs, l.conditionSettings()); condition != "" {
			return l.holdObstacleOnCondition(ctx, d, obs, condition, runID)
		}
	}
	var checks []string
	if obs.Kind == ObstacleTrunk {
		classified, err := l.classifyTrunkObstacle(ctx, obs)
		if err != nil {
			return err
		}
		switch classified.Kind {
		case trunkObstacleProofChecks:
			checks = classified.ProofChecks
			obs = obs.WithEvidence(classified.Evidence)
		case trunkObstaclePlainCommand:
			// Plain command outside the gate's checks: record an operator-held
			// obstacle (checks == nil -> Mover == "operator") so it alerts the
			// operator and does not send the worker back to land without it.
			checks = nil
		default:
			l.reportf("loop: %s named an invalid trunk obstacle (%s): returned to its worker\n", d.ItemID, formatInvalidTrunkObstacle(classified.Entries, classified.Rejected))
			return l.recordRefusal(ctx, Candidate{
				ItemID: d.ItemID, RunID: runID, LaneID: d.LaneID,
				Worktree: l.laneTarget(d.LaneID), BaseSHA: baseSHA, HeadSHA: headSHA,
				RefusalDetail: invalidTrunkObstacleDetail(obs, classified.Rejected...),
			}, RefusalNoOp)
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	var hold obstacles.Hold
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), d.ItemID, "blocked-report"); err != nil {
			return err
		}
		hold = obstacles.NewHold(d.ItemID, runID, obs.Kind, obs.Fields, checks, baseSHA, nil)
		hold.HeadSHA = headSHA
		hasLanded, err := obstacles.HasLanded(tx.Reader(), d.ItemID)
		if err != nil {
			return err
		}
		if hasLanded {
			hold = hold.WithoutCloseRemedy()
		}
		if err := requireHold(tx.Reader(), hold.ReasonCode()); err != nil {
			return err
		}
		if obs.Kind == ObstacleOwner || obs.Kind == ObstacleAccess {
			waiter := "whale"
			if obs.Kind == ObstacleOwner {
				waiter = "design"
			}
			if _, err := item.SetState(ctx, tx, d.ItemID, StateBlocked, at, item.WaitingOn{
				Waiter: waiter,
				Reason: hold.Reason,
			}); err != nil {
				return err
			}
		}
		body, err := json.Marshal(hold)
		if err != nil {
			return err
		}
		id := d.ItemID
		_, err = tx.Append(event.Event{
			Kind:       obstacles.HeldKind,
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    body,
			At:         at,
		})
		if err != nil {
			return err
		}
		return nil
	})
	if err == nil {
		if obs.Kind == ObstacleOwner || obs.Kind == ObstacleAccess {
			l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookBlocked, d.ItemID, StateBlocked, "")
		}
		l.reportf("loop: %s held %s (%s): %s\n", d.ItemID, hold.ReasonCode(), hold.Mover, hold.Reason)
		if IsRemoteSyncItem(d.ItemID) {
			l.escalateRemoteSyncPushState(ctx, d.ItemID, hold.Mover, obs.Kind)
		}
	}
	return err
}

// declaredObstacleProbe resolves only exact, repository-declared condition names with
// probes. A worker may name CONDITION explicitly or use MISSING as an exact condition
// label, but it cannot supply a command or invent a probe at runtime.
func declaredObstacleProbe(obs Obstacle, configs map[string]settings.Condition) string {
	candidates := []string{obs.Field("CONDITION"), obs.Field("MISSING")}
	for _, candidate := range candidates {
		key, _, err := item.NormalizeConditionKey(candidate)
		if err != nil {
			continue
		}
		if cfg, ok := configs[key]; ok && len(cfg.Probe) > 0 {
			return key
		}
		if candidate == obs.Field("CONDITION") && candidate != "" {
			return ""
		}
	}
	return ""
}

func (l *Loop) holdObstacleOnCondition(ctx context.Context, d Decision, obs Obstacle, condition, runID string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	reason := obs.Field("MISSING")
	if evidence := obs.Field("EVIDENCE"); evidence != "" {
		reason += " (" + evidence + ")"
	}
	at := l.cfg.Now().UTC()
	label := l.conditionSettings()[condition].Label
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), d.ItemID, "blocked-report"); err != nil {
			return err
		}
		_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{
			ItemID: d.ItemID, Condition: condition, Label: label, Reason: reason,
			Source: item.ConditionSourceWorkerObstacle, HeldRunID: runID,
			By: "tillr-drain/worker-obstacle", At: at,
		})
		if err != nil {
			return err
		}
		return declareConditionProbe(tx, condition, label)
	})
	if err == nil {
		l.reportf("loop: %s holds on condition %s after access obstacle; declared probe will re-check it\n", d.ItemID, condition)
	}
	return err
}

// declareConditionProbe marks a recorded condition as probed and stores its declared label.
// A condition with no row is an error: the item would wait on a key no probe re-checks.
func declareConditionProbe(tx *store.Tx, key, label string) error {
	res, err := tx.Exec(`UPDATE outside_conditions SET probe_declared = 1, label = COALESCE(NULLIF(?, ''), label) WHERE condition_key = ?`, label, key)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return Internalf("declaring the probe for condition %q: no such recorded condition", key)
	}
	return nil
}

func (l *Loop) releaseTrunkObstacleHolds(ctx context.Context) error {
	return triage.ReleaseTrunkObstacleHolds(ctx, triage.ReleaseTrunkHoldDeps{
		Root:                l.cfg.Root,
		Store:               l.cfg.Store,
		LaneBaseMode:        l.gatePolicy.LaneBase,
		Now:                 l.cfg.Now,
		RegisterStore:       registerRewriteStore,
		ReadProofs:          readCheckProofs,
		ReadLostCommit:      func(r *store.Reader) (string, error) { th, err := readTrunkHistory(r); return th.Lost, err },
		ProvedLaneBase:      provedLaneBase,
		ResolveCommit:       resolveCommit,
		ProofPastRed:        proofPastRed,
		ContainsCommit:      containsCommit,
		ProvableChecks:      provableChecks,
		DecoupleHeavyChecks: l.decoupleHeavyFailures(ctx),
		AllHeavyChecks:      l.allHeavyPostMergeChecks,
	})
}

// holdOnCitedQuestion settles an `OBSTACLE: owner` whose QUESTION cites `<doc>#<question-id>`
// naming a question open right now in the item's own design document: it records a
// source = 'worker-obstacle' wait on that question and leaves the item ready, so the planner
// holds it on `question-open` for that one question. It reports false, writing nothing, for
// any other owner obstacle, which keeps the ordinary owner-obstacle path (design Section 4.2
// Layer 1).
func (l *Loop) holdOnCitedQuestion(ctx context.Context, d Decision, obs Obstacle) (bool, error) {
	if isDesignItemWithSource(d.Kind, d.IntakeSource, d.ItemID) {
		return false, nil
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	var designDoc string
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		return tx.QueryRow(`SELECT COALESCE(design_doc, '') FROM items WHERE item_id = ?`, d.ItemID).Scan(&designDoc)
	})
	r.Close()
	if err != nil {
		return false, nil //nolint:nilerr // an unreadable item leaves the ordinary path
	}
	question := obs.Field("QUESTION")
	ref, ok := openquestions.OpenCited(l.designerQuestions(ctx), designDoc, question)
	if !ok {
		return false, nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), d.ItemID, "blocked-report"); err != nil {
			return err
		}
		return item.WriteWorkerObstacleWait(ctx, tx, d.ItemID, ref, question, l.cfg.Now().UTC())
	})
	if err == nil {
		l.reportf("loop: %s holds on %s: its worker needs the ruling (%s)\n", d.ItemID, ref.Canonical(), question)
	}
	return err == nil, err
}

// questionsAtTrunk answers the questions index verified at the current synced trunk commit,
// or nil when no such index can be had. A saved or last-good index read at an older commit can
// lag an open question that is already committed on trunk, and a failed refresh leaves only
// such a stale index, so neither is trusted: the caller then writes no wait.
func (l *Loop) questionsAtTrunk(ctx context.Context) QuestionSource {
	tip := l.syncedTrunkSHA()
	if tip == "" {
		return nil
	}
	if q := l.lastGoodAtTip(tip)(); q != nil {
		return q
	}
	if l.readAndSaveIndex(ctx, tip) {
		if q := l.lastGoodAtTip(tip)(); q != nil {
			return q
		}
	}
	return nil
}

// parkOnTrunkOpenQuestion settles a design seat's `OBSTACLE: owner` that commits nothing
// when the item's design document already has one or more open Vantage OQs on trunk. The
// owner's ruling is those questions, so the item parks on them (worker-obstacle waits, as
// holdOnCitedQuestion records) instead of routing to the conflict-whale. When the report
// cites a specific open question, only that question is parked; otherwise every open
// question in the design document is parked. It reports false, writing nothing, when no
// such question exists.
func (l *Loop) parkOnTrunkOpenQuestion(ctx context.Context, d Decision, obs Obstacle) (bool, error) {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	var designDoc string
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		return tx.QueryRow(`SELECT COALESCE(design_doc, '') FROM items WHERE item_id = ?`, d.ItemID).Scan(&designDoc)
	})
	r.Close()
	if err != nil {
		return false, nil //nolint:nilerr // an unreadable item leaves the ordinary path
	}
	src := l.questionsAtTrunk(ctx)
	if src == nil {
		return false, nil
	}
	var refs []item.QuestionRef
	if ref, ok := openquestions.OpenCited(src, designDoc, obs.Field("QUESTION")); ok {
		refs = []item.QuestionRef{ref}
	} else {
		refs = openquestions.AllOpen(src, designDoc)
	}
	if len(refs) == 0 {
		return false, nil
	}
	reason := "design seat returned an owner request without a new commit; the open question is committed on trunk"
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), d.ItemID, "blocked-report"); err != nil {
			return err
		}
		for _, ref := range refs {
			if err := item.WriteWorkerObstacleWait(ctx, tx, d.ItemID, ref, reason, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		labels := make([]string, 0, len(refs))
		for _, ref := range refs {
			labels = append(labels, ref.Canonical())
		}
		l.reportf("loop: %s holds on %s: the design seat's owner request names an open question already on trunk\n", d.ItemID, strings.Join(labels, ", "))
	}
	return err == nil, err
}
