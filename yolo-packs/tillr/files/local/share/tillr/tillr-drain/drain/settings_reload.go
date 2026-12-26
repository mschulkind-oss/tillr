package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/internal/checkloop"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func (l *Loop) postLandingSettings() settings.Settings {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.cfg.PostLanding
}

func (l *Loop) ciSettings() settings.CI {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.cfg.PostLanding.CI
}

func (l *Loop) conditionSettings() map[string]settings.Condition {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.cfg.PostLanding.Conditions
}

func (l *Loop) commentsSettings() *settings.Comments {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.cfg.Comments
}

func (l *Loop) mechanicSettings() *settings.MechanicSettings {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	m := l.cfg.PostLanding.Mechanic
	return &m
}

// expressAgentLimit is the bonus express cap on concurrent express agents in item-worktree
// mode, where express work has no express-* directory. A saved express target (integer or
// ExpressBonusSpec) wins, followed by repository settings, the resolved per-user/environment
// default, and finally the built-in ratio.
func (l *Loop) expressAgentLimit() (limit int, set bool) {
	l.scale.mu.Lock()
	limit, set = l.expressAgentLimitLocked()
	l.scale.mu.Unlock()
	return limit, set
}

// expressAgentLimitLocked resolves the express target while scale.mu is already held.
func (l *Loop) expressAgentLimitLocked() (limit int, set bool) {
	if !l.cfg.ItemWorktrees {
		return 0, false
	}
	if saved := l.scale.express.Load(); saved != nil {
		return *saved, true
	}
	ov := l.scale.expressOverride
	hasOv := l.scale.hasExpressOverride
	if hasOv {
		return runtimeconfig.ResolveExpressLimit(ordinaryLaneCount(l.lanes()), 0, ov, true)
	}
	l.settingsMu.RLock()
	settingsExpress := l.cfg.PostLanding.Lanes.Express
	settingsExpressSet := l.cfg.PostLanding.Lanes.ExpressSet
	l.settingsMu.RUnlock()
	if settingsExpressSet {
		return int(settingsExpress), true
	}
	if l.cfg.ExpressDefault != nil {
		return *l.cfg.ExpressDefault, true
	}
	return runtimeconfig.ResolveExpressLimit(ordinaryLaneCount(l.lanes()), 0, ov, hasOv)
}

func (l *Loop) vantageSettings() (string, string) {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.cfg.VantageURL, l.cfg.VantageRepo
}

func (l *Loop) workflowDefaultsSettings() map[string]string {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.cfg.WorkflowDefaults
}

func (l *Loop) landSettings() settings.Land {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.cfg.PostLanding.Land
}

// trunkLandRevision identifies the [land] settings the lander reads at tip, or answers "" when
// they do not matter or cannot be read. It runs git only for a tip the cache has not read, and
// never when the running settings declare no regenerator.
func (l *Loop) trunkLandRevision(ctx context.Context, tip string) string {
	if l.cfg.Root == "" || tip == "" || len(l.landSettings().Regenerators) == 0 {
		return ""
	}
	if c := l.actors.CachedTrunk(); c.LandRevisionTip == tip {
		return c.LandRevision
	}
	trunk, err := land.OpenTrunk(l.cfg.Root)
	if err != nil {
		return ""
	}
	trunk.SetContext(ctx)
	trunk.Env = l.cfg.ChildEnv
	committed, err := trunk.LandSettings(tip)
	if err != nil {
		return "" // the lander refuses the same settings and says why
	}
	return committed.Revision()
}

// PassDerivedPathInputs answers the trusted planner input for one running [land]
// declaration and the revision the lander read from the same trunk tip. No revision means
// the planner conservatively keeps every generated path in the worker's claim.
func PassDerivedPathInputs(running settings.Land, landerRevision string) internalplanner.DerivedPathInputs {
	if landerRevision == "" || len(running.Regenerators) == 0 {
		return internalplanner.DerivedPathInputs{}
	}
	return internalplanner.DerivedPathInputs{
		PlannerRevision: running.Revision(),
		LanderRevision:  landerRevision,
		Patterns:        running.DerivedPaths(),
	}
}

// ReadPassDerivedPathInputs builds the same input for standalone plan, once and why
// faces. They read the repository's live settings as the planner and the committed trunk
// snapshot as the lander; an unreadable land contract excludes nothing.
func ReadPassDerivedPathInputs(ctx context.Context, root string, running settings.Land) internalplanner.DerivedPathInputs {
	if root == "" || len(running.Regenerators) == 0 {
		return internalplanner.DerivedPathInputs{}
	}
	cfg, err := settings.Read(root)
	if err != nil {
		return internalplanner.DerivedPathInputs{}
	}
	tip, err := actionCommand(ctx, root, "git", "rev-parse", cfg.TrunkBranch())
	if err != nil {
		return internalplanner.DerivedPathInputs{}
	}
	trunk, err := land.OpenTrunk(root)
	if err != nil {
		return internalplanner.DerivedPathInputs{}
	}
	trunk.SetContext(ctx)
	committed, err := trunk.LandSettings(strings.TrimSpace(tip))
	if err != nil {
		return internalplanner.DerivedPathInputs{}
	}
	return PassDerivedPathInputs(running, committed.Revision())
}

// derivedPathInputs uses the loop's already-pinned trunk observation so scheduling
// cannot read a newer contract than the rest of the pass.
func (l *Loop) derivedPathInputs(refs *startRefs) internalplanner.DerivedPathInputs {
	if refs == nil {
		return internalplanner.DerivedPathInputs{}
	}
	return PassDerivedPathInputs(l.landSettings(), refs.LandRevision)
}

func (l *Loop) candidateSizeLimitsSettings() *settings.CandidateSizeLimits {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.cfg.CandidateSizeLimits
}

func (l *Loop) proseRewriteSettings() bool {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.cfg.PostLanding.Prose.Rewrite
}

// scopeOwnsSettings answers the drain's effective [scope] owns; empty is unscoped.
func (l *Loop) scopeOwnsSettings() []string {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return append([]string(nil), l.cfg.PostLanding.Scope.Owns...)
}

func (l *Loop) syncRoadmapsSettings() []string {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	if len(l.cfg.PostLanding.Sync.Roadmaps) == 0 {
		return nil
	}
	out := make([]string, len(l.cfg.PostLanding.Sync.Roadmaps))
	copy(out, l.cfg.PostLanding.Sync.Roadmaps)
	return out
}

func (l *Loop) settingsUnreadable() bool {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	return l.settingsUnreadableTip != ""
}

func (l *Loop) recordUnreadableSettings(ctx context.Context, tip string, err error) {
	l.settingsMu.Lock()
	already := tip != "" && l.settingsUnreadableTip == tip
	if tip != "" {
		l.settingsUnreadableTip = tip
	} else {
		l.settingsUnreadableTip = "unreadable"
	}
	l.settingsMu.Unlock()
	if already {
		return
	}
	l.reportf("loop: landed .tillr.toml at %.12s could not be read; keeping running settings: %v\n", tip, err)
	l.recordSettingsEvent(ctx, alarms.SettingsDriftKind, tip, map[string]any{
		"detail":   err.Error(),
		"settings": []string{".tillr.toml"},
	})
}

func expressLaneCount(lanes []string) int64 {
	var n int64
	for _, lane := range lanes {
		if strings.HasPrefix(lane, "express-") {
			n++
		}
	}
	return n
}

func landingChangedSettingsFile(ctx context.Context, root, tip string) (bool, error) {
	out, err := actionCommand(ctx, root, "git", "diff-tree", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z", "--root", tip, "--", ".tillr.toml")
	if err != nil {
		return false, err
	}
	for _, entry := range strings.Split(out, "\x00") {
		if entry == ".tillr.toml" {
			return true, nil
		}
	}
	return false, nil
}

// landingChangedComplianceDir reports whether a trunk landing changed any file under the
// repository's compliance rulebook directory.
func landingChangedComplianceDir(ctx context.Context, root, tip, dir string) (bool, error) {
	if dir == "" {
		dir = settings.DefaultComplianceDir
	}
	out, err := actionCommand(ctx, root, "git", "diff-tree", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z", "--root", tip, "--", dir)
	if err != nil {
		return false, err
	}
	return strings.Trim(out, "\x00\n") != "", nil
}

// reloadReviewRules re-reads the layered compliance rulebooks from the trunk checkout. A
// rulebook set that does not load keeps the running one and raises a settings-drift alarm.
func (l *Loop) reloadReviewRules(ctx context.Context, tip string) {
	dir := l.postLandingSettings().ComplianceRulebookDir()
	books, err := reviewrules.LoadLayered(l.cfg.Root, dir)
	if err != nil {
		l.reportf("loop: compliance rulebooks at %.12s could not be read; keeping running rulebooks: %v\n", tip, err)
		l.recordSettingsEvent(ctx, alarms.SettingsDriftKind, tip, map[string]any{
			"detail":   err.Error(),
			"settings": []string{dir},
		})
		return
	}
	l.settingsMu.Lock()
	l.cfg.reviewBooks, l.cfg.reviewBooksLoaded = books, true
	l.settingsMu.Unlock()
	l.reportf("loop: reloaded %d compliance rulebooks at %.12s from %s\n", len(books), tip, dir)
}

// reloadSettingsOnLanding re-reads .tillr.toml when a trunk landing changed it.
// Settings consulted per pass, run or landing (roll, push, land.regenerators, comments, workflows.default,
// sync.roadmaps, candidate_size, prose, intake) take effect immediately. Startup-only
// settings (trunk.branch, lanes.express, context_dag) stay at their running values and raise a
// settings-drift alarm until the loop restarts or a later landing matches them.
func (l *Loop) reloadSettingsOnLanding(ctx context.Context, tip string) {
	if l.cfg.Root == "" || tip == "" {
		return
	}
	workflowsChanged, err := landingChangedComplianceDir(ctx, l.cfg.Root, tip, "config/tillr/workflows")
	if err != nil {
		return
	}
	if workflowsChanged {
		if err := checkloop.CompileRoot(l.cfg.Root); err != nil {
			l.recordUnreadableSettings(ctx, tip, fmt.Errorf("declared workflow: %w", err))
			return
		}
	}
	changed, err := landingChangedSettingsFile(ctx, l.cfg.Root, tip)
	if err != nil {
		return
	}
	if !changed {
		if rules, err := landingChangedComplianceDir(ctx, l.cfg.Root, tip, l.postLandingSettings().ComplianceRulebookDir()); err == nil && rules {
			l.reloadReviewRules(ctx, tip)
		}
		return
	}
	next, err := settings.Read(l.cfg.Root)
	if err != nil {
		l.recordUnreadableSettings(ctx, tip, err)
		return
	}
	next, err = next.ResolveTool(l.cfg.ToolName)
	if err != nil {
		l.recordUnreadableSettings(ctx, tip, err)
		return
	}
	if err := checkloop.CompileRoot(l.cfg.Root); err != nil {
		l.recordUnreadableSettings(ctx, tip, fmt.Errorf("declared workflow: %w", err))
		return
	}
	// A new owns must not overlap a live drain's lease. A refused owns keeps the running
	// settings whole, as an unreadable file does, so the drain never runs unleased.
	if l.cfg.ScopeLock != nil {
		if err := l.cfg.ScopeLock.UpdateOwns(next.Scope.Owns); err != nil {
			l.reportf("loop: .tillr.toml at %.12s changed [scope] owns to a conflicting lease; keeping running settings: %v\n", tip, err)
			l.recordSettingsEvent(ctx, alarms.SettingsDriftKind, tip, map[string]any{
				"detail":   err.Error(),
				"settings": []string{"scope.owns"},
			})
			return
		}
	}

	var diffNames, diffDetails []string
	if next.ContextDAG != l.cfg.ContextDAG {
		diffNames = append(diffNames, "context_dag")
		diffDetails = append(diffDetails, fmt.Sprintf("context_dag (running %t, file %t)", l.cfg.ContextDAG, next.ContextDAG))
	}
	runningTrunk := l.trunkRef()
	if next.TrunkBranch() != runningTrunk {
		diffNames = append(diffNames, "trunk.branch")
		diffDetails = append(diffDetails, fmt.Sprintf("trunk.branch (running %q, file %q)", runningTrunk, next.TrunkBranch()))
	}
	if !l.cfg.ItemWorktrees {
		runningExpress := expressLaneCount(l.cfg.Lanes)
		if next.Lanes.Express != runningExpress {
			diffNames = append(diffNames, "lanes.express")
			diffDetails = append(diffDetails, fmt.Sprintf("lanes.express (running %d, file %d)", runningExpress, next.Lanes.Express))
		}
	}

	var vantageURL, vantageRepo string
	if c := next.Comments; c != nil {
		vantageURL, vantageRepo = c.VantageURL, c.Repo
		if vantageRepo == "" {
			if absRoot, absErr := filepath.Abs(l.cfg.Root); absErr == nil {
				vantageRepo = filepath.Base(absRoot)
			}
		}
	}

	limits := next.CandidateSize
	l.settingsMu.Lock()
	l.settingsUnreadableTip = ""
	l.cfg.PostLanding.Brief = next.Brief
	l.cfg.PostLanding.Gate = next.Gate
	l.cfg.PostLanding.Roll = next.Roll
	l.cfg.PostLanding.Push = next.Push
	l.cfg.PostLanding.Land = next.Land
	l.cfg.PostLanding.Comments = next.Comments
	l.cfg.PostLanding.WorkflowDefaults = next.WorkflowDefaults
	l.cfg.PostLanding.Sync = next.Sync
	l.cfg.PostLanding.Scope = next.Scope
	l.cfg.PostLanding.CandidateSize = next.CandidateSize
	l.cfg.PostLanding.Preservation = next.Preservation
	l.cfg.PostLanding.Prose = next.Prose
	l.cfg.PostLanding.Intake = next.Intake
	l.cfg.PostLanding.Worktrees = next.Worktrees
	l.cfg.PostLanding.Review = next.Review
	l.cfg.PostLanding.Mechanic = next.Mechanic
	l.cfg.PostLanding.BreakerTillrBugRoute = next.BreakerTillrBugRoute
	l.cfg.PostLanding.CI = next.CI
	l.cfg.PostLanding.Conditions = next.Conditions
	l.cfg.PostLanding.Hooks = next.Hooks
	l.cfg.PostLanding.OutsideWork = next.OutsideWork
	l.cfg.PostLanding.WorkingMethods = next.WorkingMethods
	l.cfg.PostLanding.Lanes.ProtectedPaths = next.Lanes.ProtectedPaths
	l.cfg.PostLanding.Lanes.Env = next.Lanes.Env
	l.cfg.Comments = next.Comments
	l.cfg.VantageURL = vantageURL
	l.cfg.VantageRepo = vantageRepo
	l.cfg.WorkflowDefaults = next.WorkflowDefaults
	l.cfg.CandidateSizeLimits = &limits
	l.settingsMu.Unlock()
	resetPausedConditionProbes(ctx, l.cfg.Store, next.Conditions)
	l.signalCIWatchWake()

	if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
		ps.SetSyncRoadmaps(next.Sync.Roadmaps)
		ps.SetScopeOwns(next.Scope.Owns)
	}
	// [review] may name another compliance directory, so the rulebooks follow the file.
	l.reloadReviewRules(ctx, tip)
	if policy := l.currentPolicy(); policy != nil {
		for _, diagnostic := range WorkflowDefaultDiagnostics(l.cfg.Root, next.WorkflowDefaults, policy) {
			l.reportf("workflow-invalid: %s\n", diagnostic)
		}
	}
	l.reportf("loop: reloaded .tillr.toml at %.12s: %s\n", tip, next.StartupLine())

	if len(diffDetails) > 0 {
		detail := strings.Join(diffDetails, "; ")
		l.reportf("loop: .tillr.toml at %.12s changed restart-only settings (%s); restart required\n", tip, detail)
		l.recordSettingsEvent(ctx, alarms.SettingsDriftKind, tip, map[string]any{
			"detail":   detail,
			"settings": diffNames,
		})
		return
	}
	l.recordSettingsEvent(ctx, alarms.SettingsCurrentKind, tip, map[string]any{})
}

func (l *Loop) recordSettingsEvent(ctx context.Context, kind, tip string, payload map[string]any) {
	if l.cfg.Store == "" {
		return
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	if l.cfg.Now != nil {
		now = l.cfg.Now().UTC()
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return
	}
	defer s.Close()
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		var objID *string
		if tip != "" {
			objID = &tip
		}
		_, err := tx.Append(event.Event{Kind: kind, ObjectType: "commit", ObjectID: objID, Payload: body, At: now})
		return err
	})
}
