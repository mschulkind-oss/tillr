package drain

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
)

// laneCondition is one lane's refusal as this loop session knows it. Out is whether the lane
// is out of rotation now; a condition stays known after a re-check puts the lane back, so a
// re-check that refuses the same way records nothing new.
type laneCondition struct {
	reason, detail, remedy, leftBy string
	// endedRunID is the ended run a lane-run-children-live refusal names; empty otherwise.
	endedRunID  string
	fingerprint string
	at          time.Time
	out         bool
	// staleBaseAfterAdvance records that stageDispatches itself refused this lane for
	// stale-base after advanceStaleWorkflowSpecForLandedBlockers ran, with the blocker
	// key observed then, so recheckLanes does not spin every pass until a new blocker lands.
	staleBaseAfterAdvance bool
	staleBaseBlockerKey   string
	// recorded is whether this exact condition is already a drain.lane-refused event, and
	// printed whether this session has printed its line.
	recorded, printed bool
}

// rotationLanes answers the configured lanes not out of rotation.
func (l *Loop) rotationLanes() []string {
	l.laneMu.Lock()
	defer l.laneMu.Unlock()
	offered := l.lanes()
	lanes := make([]string, 0, len(offered))
	for _, lane := range offered {
		if c := l.laneConditions[lane]; c != nil && c.out {
			continue
		}
		lanes = append(lanes, lane)
	}
	return lanes
}

// hasLaneCondition matches even a condition provisionally put back in rotation.
func (l *Loop) hasLaneCondition(lane, reason string) bool {
	l.laneMu.Lock()
	defer l.laneMu.Unlock()
	c := l.laneConditions[lane]
	return c != nil && (reason == "" || c.reason == reason)
}

// takeLaneOutOfRotation records a lane-owned refusal: one event and one line per condition,
// and nothing while the same condition persists.
func (l *Loop) takeLaneOutOfRotation(ctx context.Context, refusal *LaneRefusalError) error {
	if l.cfg.Store != "" {
		_ = l.loadLaneConditions(ctx)
	}
	l.laneMu.Lock()
	_, err := l.recordLaneRefusal(ctx, refusal)
	l.laneMu.Unlock()
	if err == nil {
		l.signalPassWake()
	}
	return err
}

// extractUntrackedFile extracts the first untracked filename from a dirty-lane
// detail string (e.g. "lane lane-1 holds uncommitted work (?? .nobackup)").
func extractUntrackedFile(detail string) string {
	idx := strings.Index(detail, "(?? ")
	if idx < 0 {
		return ""
	}
	rest := detail[idx+len("(?? "):]
	if end := strings.IndexByte(rest, ')'); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

func (l *Loop) recordLaneRefusal(ctx context.Context, refusal *LaneRefusalError) (time.Time, error) {
	lane := refusal.LaneID
	if l.laneConditions == nil {
		l.laneConditions = map[string]*laneCondition{}
	}
	c := l.laneConditions[lane]
	endedRunID := ""
	if refusal.Reason == ReasonLaneChildren {
		endedRunID = refusal.EndedRunID
	}
	same := c != nil && c.reason == refusal.Reason && c.detail == refusal.Msg && c.endedRunID == endedRunID
	if !same {
		leftBy := refusal.LeftBy
		if leftBy == "" {
			leftBy = l.resolveLaneLeftBy(ctx, lane, refusal.ExcludedRunID)
		}
		c = &laneCondition{reason: refusal.Reason, detail: refusal.Msg, remedy: refusal.Remedy, leftBy: leftBy, endedRunID: endedRunID}
		l.laneConditions[lane] = c
	}
	c.out, c.at = true, l.cfg.Now().UTC()
	if c.reason != ReasonLaneChildren {
		c.fingerprint = l.laneFingerprint(ctx, lane)
	}
	c.staleBaseAfterAdvance = false
	c.staleBaseBlockerKey = ""
	if !c.recorded {
		untrackedFile := ""
		if c.reason == ReasonLaneUncommittedWork {
			untrackedFile = extractUntrackedFile(c.detail)
		}
		if err := appendLaneEvent(ctx, l.cfg.Store, laneRefusedKind, lane, laneRefusal{LaneID: lane, Reason: c.reason, Detail: c.detail, Remedy: c.remedy, LeftBy: c.leftBy, EndedRunID: c.endedRunID, UntrackedFile: untrackedFile}, c.at); err != nil {
			return c.at, err
		}
		c.recorded = true
	}
	if !c.printed {
		recheck := fmt.Sprintf("when its HEAD or status changes, or every %s", laneRecheckInterval)
		if c.reason == ReasonLaneChildren {
			recheck = "on every pass, until no marked process remains inside it"
		}
		l.reportf("loop: lane %s is out of rotation (%s): %s. Remedy: %s. It is re-checked %s\n",
			lane, c.reason, c.detail, c.remedy, recheck)
		c.printed = true
	}
	return c.at, nil
}

// restoreLane records a lane that staged after a refusal back in rotation.
func (l *Loop) restoreLane(ctx context.Context, lane string) error {
	l.laneMu.Lock()
	if l.laneConditions[lane] == nil {
		l.laneMu.Unlock()
		return nil
	}
	delete(l.laneConditions, lane)
	at := l.cfg.Now().UTC()
	err := appendLaneEvent(ctx, l.cfg.Store, laneRestoredKind, lane, struct {
		LaneID string `json:"lane_id"`
	}{lane}, at)
	l.laneMu.Unlock()
	if err != nil {
		return err
	}
	l.signalPassWake()
	l.reportf("loop: lane %s is back in rotation: it is available to stage again\n", lane)
	return nil
}

func (l *Loop) recheckLaneChildren(ctx context.Context) error {
	l.actors.LaneChildrenMu.Lock()
	defer l.actors.LaneChildrenMu.Unlock()
	if err := l.loadLaneConditions(ctx); err != nil {
		return err
	}
	at := l.cfg.Now().UTC()
	seq, headErr := l.actorEventHead(ctx, gcSweepRelevantEvent)
	lanes, runs := l.inFlightLanesAndRuns()
	idle := len(lanes) == 0 && len(runs) == 0 && len(l.heldChildrenLanes()) == 0
	mark := &l.actors.LaneChildren
	// A bounded rescan also catches late processes entering an idle checkout
	// without a new run or release event.
	const idleRediscovery = 5 * time.Minute
	if idle && headErr == nil && mark.Seq == seq && !mark.CheckedAt.IsZero() && at.Sub(mark.CheckedAt) < idleRediscovery {
		return nil
	}
	mark.CheckedAt = time.Time{}
	err := l.scanLaneChildren(ctx)
	if err == nil && idle && headErr == nil {
		mark.Seq, mark.CheckedAt = seq, at
	}
	return err
}

// recheckLanes returns to rotation each lane whose fingerprint changed or whose slow
// interval passed. The next staging on it is the re-check: a lane refused the same way goes
// back out silently.
func (l *Loop) recheckLanes(ctx context.Context) error {
	if err := l.recheckLaneChildren(ctx); err != nil {
		return err
	}
	if l.replanning {
		return nil
	}
	now := l.cfg.Now().UTC()
	l.laneMu.Lock()
	var staleBaseCandidates []string
	for lane, c := range l.laneConditions {
		if c.out && c.reason == ReasonStaleBase {
			staleBaseCandidates = append(staleBaseCandidates, lane)
		}
	}
	l.laneMu.Unlock()

	admitStaleBase := map[string]bool{}
	staleBlockerKeys := map[string]string{}
	for _, lane := range staleBaseCandidates {
		if key, ok := l.staleBaseBlockerKey(ctx, lane); ok {
			staleBlockerKeys[lane] = key
			admitStaleBase[lane] = true
		}
	}

	l.laneMu.Lock()
	restored := false
	var cleanLanes []string
	for lane, c := range l.laneConditions {
		if c.reason == ReasonLaneChildren {
			continue
		}
		if c.reason == ReasonLaneUncommittedWork && !strings.HasPrefix(c.detail, "fork checkout ") {
			if l.laneWorktreeClean(ctx, lane) {
				cleanLanes = append(cleanLanes, lane)
			}
			continue
		}
		if c.reason == ReasonUntrackedSaveBoundExceeded {
			if over, err := l.lanepoolHost().UntrackedOverBound(ctx, lane); err == nil && over == "" {
				cleanLanes = append(cleanLanes, lane)
			}
			continue
		}
		if !c.out {
			continue
		}
		if c.reason == ReasonStaleBase && admitStaleBase[lane] {
			if !c.staleBaseAfterAdvance || staleBlockerKeys[lane] != c.staleBaseBlockerKey {
				c.out = false
				c.staleBaseAfterAdvance = false
				c.staleBaseBlockerKey = ""
				restored = true
				continue
			}
		}
		retained := l.laneHeadRetained(ctx, lane, c)
		if retained || now.Sub(c.at) >= laneRecheckInterval || l.laneFingerprint(ctx, lane) != c.fingerprint {
			if !retained && l.laneStillRefuses(ctx, lane, c) {
				// The lane refuses the same way: it stays out, and no item is
				// allocated to it to find that out.
				c.at, c.fingerprint = now, l.laneFingerprint(ctx, lane)
				continue
			}
			c.out = false
			c.staleBaseAfterAdvance = false
			c.staleBaseBlockerKey = ""
			restored = true
		}
	}
	l.laneMu.Unlock()
	slices.Sort(cleanLanes)
	for _, lane := range cleanLanes {
		if err := l.restoreLane(ctx, lane); err != nil {
			return err
		}
	}
	if restored {
		l.signalPassWake()
	}
	return nil
}

// laneWorktreeClean answers whether lane's worktree exists and has empty git status.
// It reads with optional locks off, so it never writes the index.
func (l *Loop) laneWorktreeClean(ctx context.Context, lane string) bool {
	if l.cfg.LaneRoot == "" {
		return false
	}
	return lanepool.LaneWorktreeClean(ctx, l.lanePath(lane), l.laneTarget(lane))
}

// laneStillRefuses re-checks a lane out of rotation for an unlanded change before it is
// offered again.
func (l *Loop) laneStillRefuses(ctx context.Context, lane string, c *laneCondition) bool {
	if c.reason != ReasonLaneUnlandedChange {
		return false
	}
	prober, ok := l.cfg.Stage.(LaneProber)
	if !ok {
		return false
	}
	base, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return false
	}
	refusal := asLaneRefusal(prober.ProbeLane(ctx, lane, strings.TrimSpace(base)))
	return refusal != nil && refusal.Reason == c.reason && refusal.Msg == c.detail
}

// laneHeadRetained answers whether a lane refused for holding an unlanded change now holds
// a commit that is retained elsewhere: a run pin contains its HEAD, or trunk does.
func (l *Loop) laneHeadRetained(ctx context.Context, lane string, c *laneCondition) bool {
	if c.reason != ReasonLaneUnlandedChange {
		return false
	}
	head, err := l.revParse(ctx, l.lanePath(lane), "HEAD")
	if err != nil || head == "" {
		return false
	}
	if out, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--contains", head, "--format=%(refname)", "refs/tillr/runs/"); err == nil && strings.TrimSpace(out) != "" {
		return true
	}
	contained, err := containsCommit(ctx, l.cfg.Root, head, l.trunkRef())
	return err == nil && contained
}

// loadLaneConditions seeds the session with the conditions the store still records — a
// drain.lane-refused with no later drain.lane-restored — so a restarted loop does not
// record an unchanged condition again. Each starts in rotation: the first staging re-checks
// it.
func (l *Loop) loadLaneConditions(ctx context.Context) error {
	l.laneMu.Lock()
	defer l.laneMu.Unlock()
	if l.laneConditionsLoaded {
		return nil
	}
	if l.laneConditions == nil {
		l.laneConditions = map[string]*laneCondition{}
	}
	loaded, err := lanepool.LoadLaneConditionEvents(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	for lane, c := range loaded {
		l.laneConditions[lane] = &laneCondition{reason: c.Reason, detail: c.Detail, remedy: c.Remedy, leftBy: c.LeftBy, endedRunID: c.EndedRunID, recorded: c.Recorded}
	}
	l.laneConditionsLoaded = true
	return nil
}

// laneFingerprint is what a re-check compares: the lane worktree's HEAD and status,
// lane branch, and any other worktree holding that branch.
func (l *Loop) laneFingerprint(ctx context.Context, lane string) string {
	return lanepool.LaneFingerprint(ctx, l.cfg.Root, l.lanePath(lane), LaneBranch(l.cfg.LaneRoot, lane), branchHolder)
}

// outLanes answers the lanes a refusal has taken out of rotation.
func (l *Loop) outLanes() map[string]bool {
	l.laneMu.Lock()
	defer l.laneMu.Unlock()
	out := map[string]bool{}
	for lane, c := range l.laneConditions {
		if c != nil && c.out {
			out[lane] = true
		}
	}
	return out
}

func (l *Loop) resolveLaneLeftBy(ctx context.Context, lane, excludedRunID string) string {
	return lanepool.ResolveLaneLeftBy(ctx, l.cfg.Store, lane, excludedRunID)
}

func (l *Loop) resolveRunLeftBy(ctx context.Context, lane, runID string) string {
	return lanepool.ResolveRunLeftBy(ctx, l.cfg.Store, lane, runID)
}

func (l *Loop) staleBaseBlockerKey(ctx context.Context, lane string) (string, bool) {
	if l.nonLanding || l.cfg.Root == "" || l.cfg.LaneRoot == "" || l.cfg.Store == "" || !l.cfg.ItemWorktrees || lane == "" || isPoolLaneName(lane) {
		return "", false
	}
	if IsTrunkFixer(lane) || IsRemoteSyncItem(lane) || l.laneForkTarget(lane) != "" {
		return "", false
	}
	landings, err := readLandedBlockedBySHAs(ctx, l.cfg.Store, lane)
	if err != nil || len(landings) == 0 {
		return "", false
	}
	parts := make([]string, 0, len(landings))
	for _, landing := range landings {
		if lanepool.IsFullHexSHA(landing.sha) {
			parts = append(parts, landing.blocker+":"+landing.sha)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	slices.Sort(parts)
	return strings.Join(parts, ","), true
}

func (l *Loop) markStaleBaseAfterAdvance(ctx context.Context, refusal *LaneRefusalError) {
	if refusal == nil || refusal.Reason != ReasonStaleBase {
		return
	}
	key, _ := l.staleBaseBlockerKey(ctx, refusal.LaneID)
	l.laneMu.Lock()
	if c := l.laneConditions[refusal.LaneID]; c != nil && c.reason == ReasonStaleBase {
		c.staleBaseAfterAdvance = true
		c.staleBaseBlockerKey = key
	}
	l.laneMu.Unlock()
}
