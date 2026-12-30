package item

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

const (
	designItemPrefix      = "item-design-"
	graduateItemPrefix    = "item-graduate-"
	DesignLandingFiler    = "sync-design"
	DesignAuditWaitSource = "design-audit"
)

type designMirrorEntry struct {
	id         string
	target     string
	parkedOnly bool
	blocked    bool
	spinePos   int // order across interleaved roadmaps; -1 when parked-only
}

type designMirrorTransition struct {
	id           string
	toState      string
	receipt      MoveReceipt
	waitingOn    *WaitingOn
	isPark       bool
	isUnpark     bool
	isReopen     bool
	isCreate     bool
	intakeSource string
	payload      itemPayload
	applyUpdate  bool
}

type designDocHashState struct {
	itemID    string
	docSHA256 string
	docStage  string
}

type designMirrorPlan struct {
	entries          []designMirrorEntry
	spineOrder       []string // item IDs in interleaved roadmap order
	iceboxNoDoc      int
	creates          []designMirrorTransition
	updates          []designMirrorTransition
	closes           []designMirrorTransition
	resolves         []designMirrorTransition
	unchanged        []string
	parkedIDs        []string
	unparkedIDs      []string
	mirroredRoadmaps []string
	docStates        []designDocHashState
	index            *vantage.VantageIndex
	companion        companionResult
}

func designSlug(docPath string) string {
	slug := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(docPath)), "docs/")
	slug = strings.TrimSuffix(slug, ".md")
	return strings.Trim(reconcileSlugRun.ReplaceAllString(strings.ToLower(slug), "-"), "-")
}

func designItemID(docPath string) string {
	return designItemPrefix + designSlug(docPath)
}

func isDesignItemID(id string) bool {
	return strings.HasPrefix(id, designItemPrefix)
}

func declaredDesignKind(d definition.Definition) string {
	if len(d.Kinds) == 0 {
		return ""
	}
	if _, ok := d.Kinds["design"]; ok {
		return "design"
	}
	return d.DefaultKind
}

func graduateItemID(docPath string) string {
	return graduateItemPrefix + designSlug(docPath)
}

func isGraduateItemID(id string) bool {
	return strings.HasPrefix(id, graduateItemPrefix)
}

func cleanDocRef(ref string) string {
	if ref == "" {
		return ""
	}
	target, _, _ := strings.Cut(ref, "#")
	if target == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(target))
}

// graduationCandidates returns the sorted list of design documents eligible to be
// checked for BUILT-to-graduation mirroring. Scoped syncs inspect only routed designs;
// unscoped syncs also inspect unrouted non-reference, non-roadmap, non-paired-plan docs.
// Documents already under docs/reference/ or at stage CURRENT are always excluded.
func graduationCandidates(rd routedDesigns, in SyncInput) []string {
	seen := make(map[string]bool, len(rd.routedList))
	var out []string
	for _, target := range rd.routedList {
		if strings.HasPrefix(target, "docs/reference/") {
			continue
		}
		if doc, ok := rd.byPath[target]; ok && (strings.EqualFold(designStage(doc.Content), "CURRENT") || isPlanningActionsNone(doc.Content)) {
			continue
		}
		seen[target] = true
		out = append(out, target)
	}
	scoped := len(in.Roadmaps) > 0 || in.Partial
	if !scoped {
		designDirs := effectiveDesignDirs(in)
		for _, doc := range in.Documents {
			p := doc.Path
			if seen[p] || (!strings.HasPrefix(p, "docs/") && !inDesignDir(p, designDirs)) {
				continue
			}
			if isRoadmap(p) || isRoadmap(p, in.Roadmaps) {
				continue
			}
			if isPairedCompanionPlan(p, rd.byPath) {
				continue
			}
			if strings.HasPrefix(p, "docs/reference/") {
				continue
			}
			if strings.EqualFold(designStage(doc.Content), "CURRENT") || isPlanningActionsNone(doc.Content) {
				continue
			}
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func hasGraduationWork(rd routedDesigns, in SyncInput, held map[string]storedState, finished func(string) bool) bool {
	for id, st := range held {
		if isGraduateItemID(id) && !finished(st.state) {
			return true
		}
	}
	for _, target := range graduationCandidates(rd, in) {
		doc, ok := rd.byPath[target]
		if !ok {
			continue
		}
		if strings.EqualFold(designStage(doc.Content), "BUILT") {
			return true
		}
		if designStage(doc.Content) == "" {
			if plan, ok := rd.byPath[companionPlanPath(target)]; ok && strings.EqualFold(designStage(plan.Content), "BUILT") {
				return true
			}
		}
	}
	return false
}

func designTitle(docPath string, content []byte) string {
	lines := splitLines(content)
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				break
			}
			if strings.HasPrefix(lines[i], "title:") {
				val := strings.TrimSpace(strings.TrimPrefix(lines[i], "title:"))
				if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
					val = val[1 : len(val)-1]
				}
				if val != "" {
					return val
				}
			}
		}
	}
	fence := fenceState{}
	for _, line := range lines {
		if fence.step(line) {
			continue
		}
		if h := headingLine.FindStringSubmatch(line); h != nil && len(h[1]) == 1 {
			if title := strings.TrimSpace(strings.TrimRight(h[2], "#")); title != "" {
				return title
			}
		}
	}
	base := strings.TrimSuffix(path.Base(docPath), ".md")
	return strings.ReplaceAll(base, "-", " ")
}

func isIceboxHeading(title string) bool {
	return strings.HasPrefix(strings.TrimSpace(title), "Icebox")
}

func isPairedCompanionPlan(target string, byPath map[string]SyncDocument) bool {
	if !strings.HasSuffix(target, "-plan.md") {
		return false
	}
	parent := strings.TrimSuffix(target, "-plan.md") + ".md"
	_, exists := byPath[parent]
	return exists
}

type routedDesigns struct {
	byPath              map[string]SyncDocument
	mirroredRoadmaps    []string
	routed              map[string]bool
	routedList          []string
	spineLinked         map[string]bool
	parkedLinked        map[string]bool
	milestoneByTarget   map[string]string
	orderedSpineTargets []string
	iceboxNoDoc         int
}

func effectiveDesignDirs(in SyncInput) []string {
	if in.DesignDirs != nil {
		return in.DesignDirs
	}
	if in.Root != "" {
		if syncCfg, err := ReadSyncSettings(in.Root); err == nil {
			return syncCfg.EffectiveDesignDirs()
		}
	}
	return settings.DefaultDesignDirs
}

func configuredRoadmaps(in SyncInput) []string {
	roadmaps := in.Roadmaps
	if len(roadmaps) == 0 && in.Root != "" {
		if cfg, err := settings.Read(in.Root); err == nil {
			roadmaps = cfg.Sync.Roadmaps
		}
	}

	seen := make(map[string]bool, len(roadmaps))
	cleaned := make([]string, 0, len(roadmaps))
	for _, raw := range roadmaps {
		roadmap := strings.TrimSpace(raw)
		if roadmap == "" {
			continue
		}
		roadmap = filepath.ToSlash(filepath.Clean(roadmap))
		for strings.HasPrefix(roadmap, "./") {
			roadmap = strings.TrimPrefix(roadmap, "./")
		}
		if roadmap == "" || roadmap == "." || seen[roadmap] {
			continue
		}
		seen[roadmap] = true
		cleaned = append(cleaned, roadmap)
	}
	return cleaned
}

func graduationRoadmapTarget(in SyncInput) string {
	roadmaps := configuredRoadmaps(in)
	if len(roadmaps) == 1 {
		return roadmaps[0]
	}
	return "the repository roadmap"
}

func inDesignDir(target string, dirs []string) bool {
	return docshare.InDesignDir(target, dirs)
}

// inRoadmapDesignDir reports whether target lives inside dirs either at repo
// root or relative to rmPath's directory (e.g. wharf/docs/design/foo.md when
// rmPath is wharf/roadmap.md and dirs is ["docs/design/"]).
func inRoadmapDesignDir(rmPath, target string, dirs []string) bool {
	if inDesignDir(target, dirs) {
		return true
	}
	rmDir := path.Dir(filepath.ToSlash(rmPath))
	if rmDir == "" || rmDir == "." || rmDir == "/" {
		return false
	}
	prefix := rmDir + "/"
	if !strings.HasPrefix(target, prefix) {
		return false
	}
	return inDesignDir(strings.TrimPrefix(target, prefix), dirs)
}

func isPlanningActionsNone(content []byte) bool {
	actions, ok := frontmatterValues(content, "planning-actions")
	return ok && len(actions) == 1 && strings.EqualFold(strings.TrimSpace(actions[0]), "none")
}

func isReferenceLinkTitle(m []string) bool {
	if len(m) < 4 {
		return false
	}
	title := m[2]
	if title == "" {
		title = m[3]
	}
	return strings.EqualFold(strings.TrimSpace(title), "reference")
}

func collectRoutedDesigns(in SyncInput) routedDesigns {
	designDirs := effectiveDesignDirs(in)
	rd := routedDesigns{
		byPath:            make(map[string]SyncDocument, len(in.Documents)),
		routed:            map[string]bool{},
		spineLinked:       map[string]bool{},
		parkedLinked:      map[string]bool{},
		milestoneByTarget: map[string]string{},
	}
	var roadmaps []SyncDocument
	for _, doc := range in.Documents {
		rd.byPath[doc.Path] = doc
		if isRoadmap(doc.Path, in.Roadmaps) {
			roadmaps = append(roadmaps, doc)
		}
	}
	sort.SliceStable(roadmaps, func(i, j int) bool {
		if len(in.Roadmaps) > 0 {
			pos := func(p string) int {
				for idx, sel := range in.Roadmaps {
					if sel == p {
						return idx
					}
				}
				return len(in.Roadmaps)
			}
			if a, b := pos(roadmaps[i].Path), pos(roadmaps[j].Path); a != b {
				return a < b
			}
		}
		return roadmaps[i].Path < roadmaps[j].Path
	})
	for _, rm := range roadmaps {
		rd.mirroredRoadmaps = append(rd.mirroredRoadmaps, rm.Path)
	}

	var perRoadmapSpine [][]string
	for _, rm := range roadmaps {
		var spine []string
		heading := ""
		sectionHeading := ""
		roadmapSections(rm, func(line int, text string, inParked, inExcluded bool) {
			if h := headingLine.FindStringSubmatch(text); h != nil {
				depth := len(h[1])
				heading = strings.TrimSpace(strings.TrimRight(h[2], "#"))
				if depth == 2 {
					sectionHeading = heading
				} else if depth < 2 {
					sectionHeading = ""
				}
			}
			if inExcluded {
				return
			}
			matches := linkWithTitle.FindAllStringSubmatch(text, -1)
			if inParked && isIceboxHeading(heading) && listMarker.MatchString(strings.TrimSpace(text)) {
				hasDoc := false
				for _, m := range matches {
					target := roadmapLink(rm.Path, m[1])
					if target != "" {
						if _, ok := rd.byPath[target]; ok {
							hasDoc = true
							break
						}
					}
				}
				if !hasDoc {
					rd.iceboxNoDoc++
				}
			}
			for _, m := range matches {
				if isReferenceLinkTitle(m) {
					continue
				}
				target := roadmapLink(rm.Path, m[1])
				if target == "" {
					continue
				}
				if len(in.Roadmaps) == 0 && !strings.HasPrefix(target, "docs/") && !inDesignDir(target, designDirs) {
					continue
				}
				if isRoadmap(target) || isRoadmap(target, in.Roadmaps) {
					continue
				}
				targetDoc, exists := rd.byPath[target]
				if !exists {
					continue
				}
				if isPairedCompanionPlan(target, rd.byPath) {
					continue
				}
				if isPlanningActionsNone(targetDoc.Content) {
					continue
				}
				// Route only if the document declares a stage: key or lives under a
				// configured design directory (docs/design/ by default, D-PSH3),
				// including a design directory relative to a configured roadmap.
				if designStage(targetDoc.Content) == "" && !inRoadmapDesignDir(rm.Path, target, designDirs) {
					continue
				}
				rd.routed[target] = true
				if !inParked {
					if !rd.spineLinked[target] {
						rd.spineLinked[target] = true
						spine = append(spine, target)
					}
					if sectionHeading != "" && rd.milestoneByTarget[target] == "" {
						rd.milestoneByTarget[target] = sectionHeading
					}
				} else {
					rd.parkedLinked[target] = true
				}
			}
		})
		perRoadmapSpine = append(perRoadmapSpine, spine)
	}

	// Interleave spine-linked designs across mirrored roadmaps.
	for i := 0; ; i++ {
		any := false
		for _, spine := range perRoadmapSpine {
			if i < len(spine) {
				any = true
				rd.orderedSpineTargets = append(rd.orderedSpineTargets, spine[i])
			}
		}
		if !any {
			break
		}
	}

	rd.routedList = make([]string, 0, len(rd.routed))
	for target := range rd.routed {
		rd.routedList = append(rd.routedList, target)
	}
	sort.Strings(rd.routedList)
	return rd
}

// isCompanionPiece answers whether a stored item was imported from the companion plan of
// the design at target.
func isCompanionPiece(st storedState, target string) bool {
	if st.intakeSource != "" && st.intakeSource != IntakeSourceSyncPlan {
		return false
	}
	ref, _, _ := strings.Cut(st.bodyRef, "#")
	return ref != "" && ref == companionPlanPath(target)
}

// companionCandidates lists the companion plans of the routed designs and any stored
// active item-design-* rows, in path order.
func companionCandidates(rd routedDesigns, held map[string]storedState, finished func(string) bool) []string {
	seen := map[string]bool{}
	var plans []string
	add := func(target string) {
		plan := companionPlanPath(target)
		if seen[plan] {
			return
		}
		if _, ok := rd.byPath[plan]; ok {
			seen[plan] = true
			plans = append(plans, plan)
		}
	}
	for _, target := range rd.routedList {
		add(target)
	}
	for id, st := range held {
		if !isDesignStoredItem(id, st) || st.designDoc == "" {
			continue
		}
		if finished(st.state) && !(st.filedBy == DesignLandingFiler && st.state == "landed") {
			continue
		}
		target, _, _ := strings.Cut(st.designDoc, "#")
		add(path.Clean(target))
	}
	sort.Strings(plans)
	return plans
}

func hasCompanionPlanDoc(docs []SyncDocument) bool {
	for _, doc := range docs {
		if companionParentPath(doc.Path) != "" {
			return true
		}
	}
	return false
}

func partialCompanionCandidates(docs []SyncDocument) []string {
	var plans []string
	seen := map[string]bool{}
	for _, doc := range docs {
		if companionParentPath(doc.Path) == "" || seen[doc.Path] {
			continue
		}
		seen[doc.Path] = true
		plans = append(plans, doc.Path)
	}
	sort.Strings(plans)
	return plans
}

func designIndexNeeded(rd routedDesigns, held map[string]storedState, finished func(string) bool) (map[string]bool, []string, bool, error) {
	// Check slug collisions across all routed eligible designs before any read/write.
	byID := make(map[string]string, len(rd.routedList))
	for _, target := range rd.routedList {
		id := designItemID(target)
		if prev, dup := byID[id]; dup && prev != target {
			return nil, nil, false, Rejectionf("slug-collision", id, "design documents %q and %q collide on item id %q", prev, target, id)
		}
		byID[id] = target
	}

	// Determine existing coverage by unfenced item blocks or other unfinished items.
	covered := make(map[string]bool, len(rd.routedList))
	for _, target := range rd.routedList {
		doc := rd.byPath[target]
		if blocks, _ := parseItemBlocks(doc.Path, doc.Content); len(blocks) > 0 {
			covered[target] = true
		}
	}
	for id, st := range held {
		if finished(st.state) || st.designDoc == "" {
			continue
		}
		target, _, _ := strings.Cut(st.designDoc, "#")
		target = path.Clean(target)
		// A piece of the design's companion plan does not cover it: the design item
		// stays, and rests on its questions while the pieces build (D-PSH8).
		if id != designItemID(target) && !isCompanionPiece(st, target) {
			covered[target] = true
		}
	}

	var uncovered []string
	for _, target := range rd.routedList {
		if !covered[target] {
			uncovered = append(uncovered, target)
		}
	}

	hasUnfinishedDesignItem := false
	for id, st := range held {
		if !isDesignStoredItem(id, st) {
			continue
		}
		if !finished(st.state) {
			hasUnfinishedDesignItem = true
			break
		}
		if st.filedBy == DesignLandingFiler && st.state == "landed" && st.designDoc != "" {
			target, _, _ := strings.Cut(st.designDoc, "#")
			if doc, ok := rd.byPath[path.Clean(target)]; ok {
				if stage := designStage(doc.Content); stage != "BUILT" && stage != "CURRENT" {
					hasUnfinishedDesignItem = true
					break
				}
			}
		}
	}

	return covered, uncovered, hasUnfinishedDesignItem, nil
}

// NeedsDesignIndex reports whether Sync will read the external Vantage index
// for in against the store state visible to r. Callers use this in a short
// ReadTx before opening WriteTx so vantage-check never runs while holding
// SQLite's write lock (or a long-lived read snapshot).
func NeedsDesignIndex(r *store.Reader, in SyncInput) (bool, error) {
	if in.Index != nil || in.Root == "" {
		return false, nil
	}
	if len(in.Roadmaps) > 0 {
		in.Partial = true
	}
	if in.Partial && len(in.Roadmaps) == 0 {
		return false, nil
	}
	if _, err := designStageRoles(in.Root); err != nil {
		return false, nil
	}
	s, err := ReadSyncStoreState(r)
	if err != nil {
		return false, err
	}
	return NeedsDesignIndexFromState(s, in)
}

// NeedsDesignIndexFromState reports whether Sync will read the external Vantage
// index for in against a pre-read SyncStoreState without holding a store
// transaction open across filesystem walks or document parsing.
func NeedsDesignIndexFromState(s SyncStoreState, in SyncInput) (bool, error) {
	if in.Index != nil || in.Root == "" {
		return false, nil
	}
	if len(in.Roadmaps) > 0 {
		in.Partial = true
	}
	if in.Partial && len(in.Roadmaps) == 0 {
		return false, nil
	}
	if _, err := designStageRoles(in.Root); err != nil {
		return false, nil
	}
	finished := func(state string) bool { return s.def.IsFinished(state) || frozenStates[state] }
	rd := collectRoutedDesigns(in)
	_, uncovered, hasUnfinishedDesignItem, err := designIndexNeeded(rd, s.held, finished)
	if err != nil {
		return false, nil
	}
	return len(uncovered) > 0 || hasUnfinishedDesignItem || len(companionCandidates(rd, s.held, finished)) > 0 || hasGraduationWork(rd, in, s.held, finished), nil
}

// readDesignIndex answers the planning index sync reads, failing closed.
func readDesignIndex(ctx context.Context, in SyncInput) (vantage.VantageIndex, error) {
	var index vantage.VantageIndex
	if in.Index != nil {
		index = *in.Index
	} else if in.Root != "" {
		if len(in.QuestionsCmd) > 0 {
			if ctx == nil {
				ctx = context.Background()
			}
			index = vantage.ReadVantageIndex(ctx, in.Root, in.QuestionsCmd)
		} else {
			index = docquestions.ReadTree(in.Root)
		}
	} else {
		return index, Externalf("index-unreadable: no repository root or planning index provided")
	}
	if _, err := index.StageRole(""); err != nil {
		return index, Externalf("index-unreadable: %v", err)
	}
	return index, nil
}

// designRole is the stage role sync treats a routed design as holding. A design with no
// frontmatter stage is finished when its companion plan is BUILT (no blob-SHA stamp required).
func designRole(index vantage.VantageIndex, byPath map[string]SyncDocument, target string) (string, error) {
	role, err := index.StageRole(target)
	if err != nil || role != "" {
		return role, err
	}
	doc := byPath[target]
	if designStage(doc.Content) != "" {
		return role, nil
	}
	plan, ok := byPath[companionPlanPath(target)]
	if !ok {
		return role, nil
	}
	planRole, err := index.StageRole(plan.Path)
	if err != nil {
		return "", err
	}
	if planRole == vantage.StageRoleBuilt {
		return vantage.StageRoleBuilt, nil
	}
	return role, nil
}

type companionPlanSummary struct {
	exists                  bool
	currentDecided          bool
	hasUnheldUnfinishedTask bool
	allTasksFiled           bool
	allTasksFinished        bool
	allTasksQueued          bool
}

func acceptedDecidedDesign(content []byte, role string) bool {
	statuses, ok := frontmatterValues(content, "status")
	return ok && len(statuses) == 1 && strings.EqualFold(statuses[0], "accepted") &&
		role == vantage.StageRoleReady && strings.EqualFold(designStage(content), "DECIDED")
}

func acceptedDecidedCompanionSynced(content []byte, role string, cp companionPlanSummary) bool {
	return acceptedDecidedDesign(content, role) && cp.currentDecided && cp.allTasksFiled
}

// companionPlanSettledDecided keeps a finished DECIDED design item settled after its plan is
// queued. Accepted designs settle as soon as every task is filed, even if a task waits on an
// open question; other DECIDED documents retain the older rule that every task is runnable.
func companionPlanSettledDecided(content []byte, role string, cp companionPlanSummary) bool {
	if role != vantage.StageRoleReady || !cp.currentDecided {
		return false
	}
	return cp.allTasksQueued || acceptedDecidedCompanionSynced(content, role, cp)
}

type designMirrorDesired struct {
	terminal  bool
	state     string
	seat      string
	waitingOn *WaitingOn
}

func isAutoManageableDesignHold(w *WaitingOn) bool {
	return w != nil && (w.Reason == "icebox" || w.Source == DesignAuditWaitSource)
}

func summarizeCompanionPlan(
	target string,
	docContent []byte,
	byPath map[string]SyncDocument,
	index vantage.VantageIndex,
	held map[string]storedState,
	finished func(string) bool,
	recordedWaits map[string]QuestionWaits,
) (companionPlanSummary, error) {
	planPath := companionPlanPath(target)
	planDoc, ok := byPath[planPath]
	if !ok {
		return companionPlanSummary{}, nil
	}
	summary := companionPlanSummary{exists: true}
	planRole, err := index.StageRole(planPath)
	if err != nil {
		return companionPlanSummary{}, Externalf("index-unreadable: %v", err)
	}
	if planRole == vantage.StageRoleBuilt || planRole == vantage.StageRoleDone {
		summary.allTasksFinished = true
		return summary, nil
	}
	if planRole != vantage.StageRoleReady {
		return summary, nil
	}
	plan := parseCompanionPlan(planDoc, target, byPath, &index)
	if len(plan.findings) > 0 {
		return summary, nil
	}
	summary.currentDecided = true
	if len(plan.tasks) > 0 {
		summary.allTasksFiled = true
		summary.allTasksFinished = true
		summary.allTasksQueued = true
	}
	for _, t := range plan.tasks {
		st, exists := held[t.payload.ItemID]
		if !exists {
			summary.allTasksFiled = false
		}
		if exists && finished(st.state) {
			continue
		}
		summary.allTasksFinished = false
		refs := t.waits
		if w, ok := recordedWaits[t.payload.ItemID]; ok {
			refs = w.Refs
		}
		heldOnOQ := false
		for _, ref := range refs {
			if ref.QuestionID == "" {
				heldOnOQ = true
				break
			}
			qs, qErr := index.Questions(ref.DocPath)
			if qErr != nil {
				return companionPlanSummary{}, Externalf("index-unreadable: %v", qErr)
			}
			found := false
			for _, q := range qs {
				if q.ID == ref.QuestionID {
					found = true
					if q.State != vantage.QuestionAnswered {
						heldOnOQ = true
					}
					break
				}
			}
			if !found {
				heldOnOQ = true
			}
			if heldOnOQ {
				break
			}
		}
		if heldOnOQ {
			summary.allTasksQueued = false
		} else {
			summary.hasUnheldUnfinishedTask = true
		}
		if !exists {
			summary.allTasksQueued = false
		}
	}
	return summary, nil
}

// desiredDesignMirrorState implements the 8-row precedence table in
// docs/design/design-audit-tracking-for-ephemeral-store.md Section 3.1.
func desiredDesignMirrorState(
	d definition.Definition,
	docPath string,
	docContent []byte,
	role string,
	parkedOnly bool,
	unanswered []vantage.Question,
	cp companionPlanSummary,
) designMirrorDesired {
	// 1. built or done -> terminal
	if role == vantage.StageRoleBuilt || role == vantage.StageRoleDone {
		return designMirrorDesired{terminal: true}
	}
	// 2. parkedOnly (linked only under ## Icebox)
	if parkedOnly {
		seat := "design"
		if role == vantage.StageRoleReady && len(unanswered) == 0 {
			seat = "plan"
		}
		return designMirrorDesired{
			state:     d.Blocked,
			seat:      seat,
			waitingOn: &WaitingOn{Waiter: "owner", Reason: "icebox"},
		}
	}
	// 3. zero unanswered and DECIDED (ready)
	if len(unanswered) == 0 && role == vantage.StageRoleReady {
		return designMirrorDesired{state: d.Ready, seat: "plan"}
	}
	// 4. zero unanswered and open or unstaged
	if len(unanswered) == 0 {
		return designMirrorDesired{state: d.Ready, seat: "design"}
	}
	// 5. >0 unanswered and current DECIDED companion plan has >= 1 unfinished unheld task
	if cp.currentDecided && cp.hasUnheldUnfinishedTask {
		return designMirrorDesired{state: d.Ready, seat: "plan"}
	}
	audit := vantage.EvaluateDesignAudit(docPath, docContent, unanswered)
	isProvisional := strings.EqualFold(designStage(docContent), "PROVISIONAL")
	// 6. >0 unanswered and (fresh waiting-on-owner audit [or fresh PROVISIONAL audit] or current DECIDED companion plan with 0 unheld unfinished tasks)
	if (audit.Fresh && (audit.Status == vantage.DesignAuditStatusWaitingOnOwner || isProvisional)) ||
		(cp.currentDecided && !cp.hasUnheldUnfinishedTask) {
		keys := vantage.CanonicalDesignAuditKeys(docPath, unanswered)
		return designMirrorDesired{
			state: d.Blocked,
			seat:  "design",
			waitingOn: &WaitingOn{
				Waiter: "owner",
				Reason: "open-questions: " + strings.Join(keys, ", "),
				Source: DesignAuditWaitSource,
			},
		}
	}
	// 7. >0 unanswered and fresh plan-ready audit (never for PROVISIONAL)
	if audit.Fresh && audit.Status == vantage.DesignAuditStatusPlanReady && !isProvisional {
		return designMirrorDesired{state: d.Ready, seat: "plan"}
	}
	// 8. >0 unanswered and no fresh audit
	return designMirrorDesired{state: d.Ready, seat: "design"}
}

func waitingOnEqual(a, b *WaitingOn) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Waiter == b.Waiter && a.Reason == b.Reason && a.Source == b.Source
}

func settleAcceptedDecidedCompanionDesigns(out *designMirrorPlan, byPath map[string]SyncDocument, held map[string]storedState, finished func(string) bool, companion companionResult) {
	for parent, taskIDs := range companion.tasksByParent {
		if len(taskIDs) == 0 {
			continue
		}
		doc, ok := byPath[parent]
		if !ok || !acceptedDecidedDesign(doc.Content, vantage.StageRoleReady) {
			continue
		}
		id := designItemID(parent)
		out.creates = removeDesignMirrorTransitions(out.creates, id)
		out.updates = removeDesignMirrorTransitions(out.updates, id)
		out.resolves = removeDesignMirrorTransitions(out.resolves, id)
		out.docStates = removeDesignDocHashStates(out.docStates, id)
		out.unchanged = removeIDs(out.unchanged, id)
		out.parkedIDs = removeIDs(out.parkedIDs, id)
		out.unparkedIDs = removeIDs(out.unparkedIDs, id)
		if st, exists := held[id]; exists && !finished(st.state) {
			out.resolves = append(out.resolves, designMirrorTransition{
				id:      id,
				toState: "resolved-elsewhere",
				receipt: MoveReceipt{
					ResolvesVia: "doc:" + companionPlanPath(parent),
					By:          "tillr-item/sync",
					Reason:      "companion plan tasks imported for accepted DECIDED design " + parent,
				},
			})
		}
	}
}

func (out *designMirrorPlan) settleDesignStage(r *store.Reader, d definition.Definition, id, target, role string) error {
	tr := designMirrorTransition{
		id:      id,
		toState: "resolved-elsewhere",
		receipt: MoveReceipt{
			ResolvesVia: "doc:" + target,
			By:          "tillr-item/sync",
			Reason:      "design stage reached " + role,
		},
	}
	if d.Name == definition.GitLeanName {
		landed, err := syncFinalLanding(r, id)
		if err != nil {
			return err
		}
		if landed {
			tr.toState = "landed"
			tr.receipt.ResolvesVia = ""
			tr.receipt.reconcileSyncLanding = true
		}
	}
	out.resolves = append(out.resolves, tr)
	return nil
}

func removeDesignMirrorTransitions(in []designMirrorTransition, id string) []designMirrorTransition {
	out := in[:0]
	for _, tr := range in {
		if tr.id != id {
			out = append(out, tr)
		}
	}
	return out
}

func removeIDs(in []string, id string) []string {
	out := in[:0]
	for _, candidate := range in {
		if candidate != id {
			out = append(out, candidate)
		}
	}
	return out
}

func removeDesignDocHashStates(in []designDocHashState, id string) []designDocHashState {
	out := in[:0]
	for _, state := range in {
		if state.itemID != id {
			out = append(out, state)
		}
	}
	return out
}

func planExistingDesignMirrorTransition(
	d definition.Definition,
	stored itemPayload,
	waiting *WaitingOn,
	desired designMirrorDesired,
	parkedOnly bool,
	milestone string,
	criterionText string,
	topics *[]string,
) (designMirrorTransition, bool) {
	judged := judgedCriterion(stored)
	seatChanged := judged == "" && stored.Seat != desired.seat
	milestoneChanged := stored.RoadmapMilestone != milestone
	topicsChanged := !sameTopicValues(stored.Topics, topics)
	criterionChanged := judged == "" &&
		!stored.CriterionEdited &&
		len(stored.Criteria) == 1 &&
		stored.Criteria[0].CriterionID == "c1" &&
		criterionText != "" &&
		stored.Criteria[0].Text != criterionText &&
		(seatChanged || isGeneratedDesignCriterion(stored.Criteria[0].Text))

	var park, unpark bool
	var wait *WaitingOn
	next := stored
	if topicsChanged {
		next.Topics = topics
	}
	if seatChanged {
		next.Seat = desired.seat
	}
	if milestoneChanged {
		next.RoadmapMilestone = milestone
	}
	if criterionChanged {
		next.Criteria = append([]criterion(nil), stored.Criteria...)
		next.Criteria[0].Text = criterionText
	}

	switch {
	case stored.State == d.Ready && desired.state == d.Blocked:
		park = true
		next.State = d.Blocked
		next.Rank = ""
		wait = desired.waitingOn
	case stored.State == d.Blocked && desired.state == d.Ready:
		if isAutoManageableDesignHold(waiting) {
			unpark = true
			next.State = d.Ready
			next.Rank = ""
		}
	case stored.State == d.Blocked && desired.state == d.Blocked:
		if parkedOnly && (waiting == nil || waiting.Reason != "icebox") {
			wait = desired.waitingOn
		} else if !parkedOnly && isAutoManageableDesignHold(waiting) && desired.waitingOn != nil && !waitingOnEqual(waiting, desired.waitingOn) {
			wait = desired.waitingOn
		}
	}

	if !topicsChanged && !seatChanged && !milestoneChanged && !criterionChanged && !park && !unpark && wait == nil {
		return designMirrorTransition{}, false
	}
	return designMirrorTransition{
		id:          stored.ItemID,
		toState:     next.State,
		waitingOn:   wait,
		isPark:      park,
		isUnpark:    unpark,
		applyUpdate: true,
		payload:     next,
	}, true
}

// RoutedOpenOQDesignDocs returns sorted repo-relative paths of routed open-stage
// frontmatter-bearing design documents that currently have at least one unanswered question.
func RoutedOpenOQDesignDocs(ctx context.Context, root string, questionsCmd []string) ([]string, vantage.VantageIndex, map[string]SyncDocument, error) {
	docs, selected, err := ReadRoadmapDocuments(root, nil)
	if err != nil {
		return nil, vantage.VantageIndex{}, nil, err
	}
	in := SyncInput{
		Root:         root,
		Documents:    docs,
		Partial:      len(selected) > 0,
		Roadmaps:     selected,
		QuestionsCmd: questionsCmd,
	}
	index, err := readDesignIndex(ctx, in)
	if err != nil {
		return nil, vantage.VantageIndex{}, nil, err
	}
	rd := collectRoutedDesigns(in)
	var out []string
	for _, target := range rd.routedList {
		doc, ok := rd.byPath[target]
		if !ok {
			continue
		}
		lines := splitLines(doc.Content)
		if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
			continue
		}
		role, err := designRole(index, rd.byPath, target)
		if err != nil {
			return nil, index, rd.byPath, Externalf("index-unreadable: %v", err)
		}
		if role != vantage.StageRoleOpen {
			continue
		}
		unanswered, err := index.DesignUnansweredQuestions(target)
		if err != nil {
			return nil, index, rd.byPath, Externalf("index-unreadable: %v", err)
		}
		if len(unanswered) == 0 {
			continue
		}
		out = append(out, target)
	}
	return out, index, rd.byPath, nil
}

func planDesignMirror(ctx context.Context, r *store.Reader, in SyncInput, held map[string]storedState, finished func(string) bool, blocks []syncBlock) (designMirrorPlan, error) {
	var out designMirrorPlan
	if in.Partial && len(in.Roadmaps) == 0 {
		return out, nil
	}

	rd := collectRoutedDesigns(in)
	byPath := rd.byPath
	routed := rd.routed
	spineLinked := rd.spineLinked
	parkedLinked := rd.parkedLinked
	orderedSpineTargets := rd.orderedSpineTargets
	out.mirroredRoadmaps = rd.mirroredRoadmaps
	out.iceboxNoDoc = rd.iceboxNoDoc

	covered, uncovered, hasUnfinishedDesignItem, err := designIndexNeeded(rd, held, finished)
	if err != nil {
		return out, err
	}

	gradCandidates := graduationCandidates(rd, in)
	needIndexForGrad := hasGraduationWork(rd, in, held, finished) || (in.Index != nil && len(gradCandidates) > 0)
	if len(uncovered) == 0 && !hasUnfinishedDesignItem && !needIndexForGrad {
		return out, nil
	}

	index, err := readDesignIndex(ctx, in)
	if err != nil {
		return out, err
	}
	out.index = &index

	d, err := itemDefinition(r)
	if err != nil {
		return out, err
	}
	var recordedWaits map[string]QuestionWaits
	if r != nil {
		recordedWaits, err = ReadQuestionWaits(r)
		if err != nil {
			return out, err
		}
	}

	mirrored := make(map[string]bool, len(rd.mirroredRoadmaps))
	for _, rm := range rd.mirroredRoadmaps {
		mirrored[rm] = true
	}

	// Close unfinished item-design-* rows whose design_doc is no longer routed,
	// unless they are standalone design-landing rows whose document still exists
	// or their governing roadmap was not mirrored in this sync.
	var unroutedIDs []string
	var standaloneTargets []string
	for id, st := range held {
		if !isDesignStoredItem(id, st) {
			continue
		}
		target, _, _ := strings.Cut(st.designDoc, "#")
		target = path.Clean(target)
		if !routed[target] {
			if _, onDisk := byPath[target]; onDisk && st.filedBy == DesignLandingFiler {
				if !finished(st.state) || st.state == "landed" {
					standaloneTargets = append(standaloneTargets, target)
				}
				continue
			}
			if st.roadmapFile != "" && !mirrored[st.roadmapFile] {
				continue
			}
			if in.Partial && len(in.Roadmaps) > 0 && st.roadmapFile == "" {
				continue
			}
			if !finished(st.state) {
				unroutedIDs = append(unroutedIDs, id)
			}
			continue
		}
	}
	sort.Strings(unroutedIDs)
	sort.Strings(standaloneTargets)
	for _, id := range unroutedIDs {
		out.closes = append(out.closes, designMirrorTransition{
			id:      id,
			toState: d.Closed,
			receipt: MoveReceipt{
				By:     "tillr-item/sync",
				Reason: "design no longer routed by mirrored roadmap",
			},
		})
	}
	for _, target := range standaloneTargets {
		id := designItemID(target)
		role, err := designRole(index, byPath, target)
		if err != nil {
			return out, Externalf("index-unreadable: %v", err)
		}
		stored, found, err := storedItem(r, id)
		if err != nil {
			return out, err
		}
		if !found {
			continue
		}
		unanswered, err := index.DesignUnansweredQuestions(target)
		if err != nil {
			return out, Externalf("index-unreadable: %v", err)
		}
		cp, err := summarizeCompanionPlan(target, byPath[target].Content, byPath, index, held, finished, recordedWaits)
		if err != nil {
			return out, err
		}
		desired := desiredDesignMirrorState(d, target, byPath[target].Content, role, false, unanswered, cp)
		if desired.terminal {
			if !finished(stored.State) {
				if err := out.settleDesignStage(r, d, id, target, role); err != nil {
					return out, err
				}
			}
			continue
		}
		if frozenStates[stored.State] {
			out.unchanged = append(out.unchanged, id)
			continue
		}
		if d.IsFinished(stored.State) {
			if noChangeSettled(r, in.Root, stored, byPath[target].Content) || companionPlanSettledDecided(byPath[target].Content, role, cp) {
				out.unchanged = append(out.unchanged, id)
				continue
			}
			if operatorClosedDesignUnchanged(r, d, stored, byPath[target].Content, role) {
				out.docStates = append(out.docStates, designDocHashState{
					itemID:    id,
					docSHA256: sha256Hex(byPath[target].Content),
					docStage:  designDocSyncStage(byPath[target].Content, role),
				})
				out.unchanged = append(out.unchanged, id)
				continue
			}
			next := stored
			next.Seat = desired.seat
			next.RoadmapMilestone = rd.milestoneByTarget[target]
			reopenTopics, topicErr := designTopics(byPath[target].Content, target, next.RoadmapMilestone)
			if topicErr != nil {
				return out, topicErr
			}
			next.Topics = reopenTopics
			next.State = desired.state
			next.Criteria = refreshDesignCriteria(stored, designCriterionText(target, desired.seat, cp))
			if desired.state == d.Blocked {
				next.Rank = ""
				out.parkedIDs = append(out.parkedIDs, id)
			}
			out.updates = append(out.updates, designMirrorTransition{
				id:          id,
				toState:     desired.state,
				waitingOn:   desired.waitingOn,
				isPark:      desired.state == d.Blocked,
				isReopen:    true,
				applyUpdate: true,
				payload:     next,
				receipt: MoveReceipt{
					By:             "tillr-item/sync",
					Reason:         fmt.Sprintf("design %s has outstanding stage %q", target, role),
					reopenFinished: true,
				},
			})
			out.docStates = append(out.docStates, designDocHashState{
				itemID:    id,
				docSHA256: sha256Hex(byPath[target].Content),
				docStage:  designDocSyncStage(byPath[target].Content, role),
			})
			continue
		}
		out.docStates = append(out.docStates, designDocHashState{
			itemID:    id,
			docSHA256: sha256Hex(byPath[target].Content),
			docStage:  designDocSyncStage(byPath[target].Content, role),
		})
		waiting, _, err := ReadWaitingOn(r, id)
		if err != nil {
			return out, err
		}
		milestone := rd.milestoneByTarget[target]
		topics, topicErr := designTopics(byPath[target].Content, target, milestone)
		if topicErr != nil {
			return out, topicErr
		}
		tr, changed := planExistingDesignMirrorTransition(d, stored, waiting, desired, false, milestone, designCriterionText(target, desired.seat, cp), topics)
		if !changed {
			out.unchanged = append(out.unchanged, id)
			continue
		}
		if tr.isPark {
			out.parkedIDs = append(out.parkedIDs, id)
		}
		if tr.isUnpark {
			out.unparkedIDs = append(out.unparkedIDs, id)
		}
		out.updates = append(out.updates, tr)
	}

	spinePosByTarget := make(map[string]int, len(orderedSpineTargets))
	for i, target := range orderedSpineTargets {
		spinePosByTarget[target] = i
	}

	for _, target := range orderedSpineTargets {
		if covered[target] {
			continue
		}
		out.spineOrder = append(out.spineOrder, designItemID(target))
	}

	for _, target := range uncovered {
		id := designItemID(target)
		role, err := designRole(index, byPath, target)
		if err != nil {
			return out, Externalf("index-unreadable: %v", err)
		}
		st, exists := held[id]
		if role == vantage.StageRoleBuilt || role == vantage.StageRoleDone {
			if exists && !finished(st.state) {
				if err := out.settleDesignStage(r, d, id, target, role); err != nil {
					return out, err
				}
			}
			continue
		}

		// Outstanding: role is "", "open", or "ready".
		if exists && frozenStates[st.state] {
			continue
		}
		reopenFinished := exists && d.IsFinished(st.state)

		unanswered, err := index.DesignUnansweredQuestions(target)
		if err != nil {
			return out, Externalf("index-unreadable: %v", err)
		}
		parkedOnly := parkedLinked[target] && !spineLinked[target]
		cp, err := summarizeCompanionPlan(target, byPath[target].Content, byPath, index, held, finished, recordedWaits)
		if err != nil {
			return out, err
		}
		desired := desiredDesignMirrorState(d, target, byPath[target].Content, role, parkedOnly, unanswered, cp)
		spinePos := -1
		if pos, ok := spinePosByTarget[target]; ok && !parkedOnly {
			spinePos = pos
		}
		out.entries = append(out.entries, designMirrorEntry{
			id:         id,
			target:     target,
			parkedOnly: parkedOnly,
			blocked:    desired.state == d.Blocked,
			spinePos:   spinePos,
		})

		if !exists {
			topics, topicErr := designTopics(byPath[target].Content, target, rd.milestoneByTarget[target])
			if topicErr != nil {
				return out, topicErr
			}
			payload := itemPayload{
				ItemID:           id,
				Kind:             declaredDesignKind(d),
				Title:            designTitle(target, byPath[target].Content),
				BodyRef:          target,
				DesignDoc:        target,
				RoadmapMilestone: rd.milestoneByTarget[target],
				Seat:             desired.seat,
				State:            desired.state,
				Topics:           topics,
				Criteria: []criterion{
					{
						CriterionID: "c1",
						Text:        designCriterionText(target, desired.seat, cp),
						ClaimClass:  ClaimVerification,
					},
				},
			}
			out.creates = append(out.creates, designMirrorTransition{
				id:           id,
				toState:      desired.state,
				waitingOn:    desired.waitingOn,
				isCreate:     true,
				intakeSource: IntakeSourceSyncDesign,
				applyUpdate:  true,
				payload:      payload,
			})
			out.docStates = append(out.docStates, designDocHashState{
				itemID:    id,
				docSHA256: sha256Hex(byPath[target].Content),
				docStage:  designDocSyncStage(byPath[target].Content, role),
			})
			continue
		}

		// Existing unfinished or reopened finished item-design-* row.
		stored, found, err := storedItem(r, id)
		if err != nil {
			return out, err
		}
		if !found {
			continue
		}
		if reopenFinished {
			if noChangeSettled(r, in.Root, stored, byPath[target].Content) || companionPlanSettledDecided(byPath[target].Content, role, cp) {
				out.unchanged = append(out.unchanged, id)
				continue
			}
			if operatorClosedDesignUnchanged(r, d, stored, byPath[target].Content, role) {
				out.docStates = append(out.docStates, designDocHashState{
					itemID:    id,
					docSHA256: sha256Hex(byPath[target].Content),
					docStage:  designDocSyncStage(byPath[target].Content, role),
				})
				out.unchanged = append(out.unchanged, id)
				continue
			}
			next := stored
			next.Seat = desired.seat
			next.RoadmapMilestone = rd.milestoneByTarget[target]
			reopenTopics, topicErr := designTopics(byPath[target].Content, target, next.RoadmapMilestone)
			if topicErr != nil {
				return out, topicErr
			}
			next.Topics = reopenTopics
			next.State = desired.state
			next.Criteria = refreshDesignCriteria(stored, designCriterionText(target, desired.seat, cp))
			if desired.state == d.Blocked {
				next.Rank = ""
				out.parkedIDs = append(out.parkedIDs, id)
			}
			out.updates = append(out.updates, designMirrorTransition{
				id:          id,
				toState:     desired.state,
				receipt:     MoveReceipt{By: "tillr-item/sync", Reason: fmt.Sprintf("design %s has outstanding stage %q", target, role), reopenFinished: true},
				waitingOn:   desired.waitingOn,
				isPark:      desired.state == d.Blocked,
				isReopen:    true,
				applyUpdate: true,
				payload:     next,
			})
			out.docStates = append(out.docStates, designDocHashState{
				itemID:    id,
				docSHA256: sha256Hex(byPath[target].Content),
				docStage:  designDocSyncStage(byPath[target].Content, role),
			})
			continue
		}
		out.docStates = append(out.docStates, designDocHashState{
			itemID:    id,
			docSHA256: sha256Hex(byPath[target].Content),
			docStage:  designDocSyncStage(byPath[target].Content, role),
		})
		waiting, _, err := ReadWaitingOn(r, id)
		if err != nil {
			return out, err
		}
		milestone := rd.milestoneByTarget[target]
		if parkedOnly {
			milestone = ""
		}
		topics, topicErr := designTopics(byPath[target].Content, target, milestone)
		if topicErr != nil {
			return out, topicErr
		}
		tr, changed := planExistingDesignMirrorTransition(d, stored, waiting, desired, parkedOnly, milestone, designCriterionText(target, desired.seat, cp), topics)
		if !changed {
			out.unchanged = append(out.unchanged, id)
			continue
		}
		if tr.isPark {
			out.parkedIDs = append(out.parkedIDs, id)
		}
		if tr.isUnpark {
			out.unparkedIDs = append(out.unparkedIDs, id)
		}
		out.updates = append(out.updates, tr)
	}

	roadmapTarget := graduationRoadmapTarget(in)
	if err := planDesignGraduations(r, rd, index, held, finished, blocks, d, gradCandidates, roadmapTarget, in.Partial, &out); err != nil {
		return out, err
	}

	return out, nil
}

func planDesignGraduations(r *store.Reader, rd routedDesigns, index vantage.VantageIndex, held map[string]storedState, finished func(string) bool, blocks []syncBlock, d definition.Definition, candidates []string, roadmapTarget string, partial bool, out *designMirrorPlan) error {
	declaredIDs := make(map[string]bool, len(blocks))
	unfinishedBlockDocs := make(map[string]bool)
	for _, b := range blocks {
		id := b.payload.ItemID
		if id == "" {
			continue
		}
		declaredIDs[id] = true
		if isGraduateItemID(id) {
			continue
		}
		if st, ok := held[id]; ok && finished(st.state) {
			continue
		}
		if docRef := cleanDocRef(b.file); docRef != "" {
			unfinishedBlockDocs[docRef] = true
		}
		if docRef := cleanDocRef(b.payload.DesignDoc); docRef != "" {
			unfinishedBlockDocs[docRef] = true
		}
	}

	// Close unfinished item-graduate-* items whose source design document is no longer on disk,
	// and resolve any open item-graduate-* items whose document was excluded from candidates
	// (e.g. reached stage CURRENT) if its role is StageRoleDone.
	candidateSet := make(map[string]bool, len(candidates))
	for _, target := range candidates {
		candidateSet[target] = true
	}
	alreadyClosing := make(map[string]bool, len(out.closes))
	for _, c := range out.closes {
		alreadyClosing[c.id] = true
	}
	var retiredGradIDs []string
	var retiredPlanIDs []string
	var resolvedNonCandidateIDs []string
	for id, st := range held {
		if finished(st.state) || alreadyClosing[id] {
			continue
		}
		if isGraduateItemID(id) {
			target := cleanDocRef(st.designDoc)
			if target == "" {
				continue
			}
			if _, onDisk := rd.byPath[target]; !onDisk {
				retiredGradIDs = append(retiredGradIDs, id)
				continue
			}
			if !candidateSet[target] {
				role, err := designRole(index, rd.byPath, target)
				if err != nil {
					return Externalf("index-unreadable: %v", err)
				}
				if role == vantage.StageRoleDone {
					resolvedNonCandidateIDs = append(resolvedNonCandidateIDs, id)
				}
			}
			continue
		}
		if partial {
			continue
		}
		switch st.intakeSource {
		case IntakeSourceSyncDesign:
			if target := cleanDocRef(st.designDoc); target != "" {
				if _, onDisk := rd.byPath[target]; !onDisk {
					retiredGradIDs = append(retiredGradIDs, id)
				}
			}
		case IntakeSourceSyncPlan:
			planDoc := cleanDocRef(st.bodyRef)
			if planDoc == "" {
				planDoc = cleanDocRef(st.designDoc)
			}
			if planDoc != "" {
				if _, onDisk := rd.byPath[planDoc]; !onDisk {
					retiredPlanIDs = append(retiredPlanIDs, id)
				}
			}
		}
	}
	sort.Strings(retiredGradIDs)
	for _, id := range retiredGradIDs {
		out.closes = append(out.closes, designMirrorTransition{
			id:      id,
			toState: d.Closed,
			receipt: MoveReceipt{
				By:     "tillr-item/sync",
				Reason: "design document retired or removed",
			},
		})
	}
	sort.Strings(retiredPlanIDs)
	retiredPlanIDs, err := sortDependentsFirst(r, retiredPlanIDs)
	if err != nil {
		return err
	}
	for _, id := range retiredPlanIDs {
		out.closes = append(out.closes, designMirrorTransition{
			id:      id,
			toState: d.Closed,
			receipt: MoveReceipt{
				By:     "tillr-item/sync",
				Reason: "plan document retired or removed",
			},
		})
	}
	sort.Strings(resolvedNonCandidateIDs)
	for _, id := range resolvedNonCandidateIDs {
		target := cleanDocRef(held[id].designDoc)
		out.resolves = append(out.resolves, designMirrorTransition{
			id:      id,
			toState: "resolved-elsewhere",
			receipt: MoveReceipt{
				ResolvesVia: "doc:" + target,
				By:          "tillr-item/sync",
				Reason:      "design stage reached " + vantage.StageRoleDone,
			},
		})
	}

	for _, target := range candidates {
		gradID := graduateItemID(target)
		role, err := designRole(index, rd.byPath, target)
		if err != nil {
			return Externalf("index-unreadable: %v", err)
		}
		if st, exists := held[gradID]; exists {
			if finished(st.state) {
				continue
			}
			if role == vantage.StageRoleDone {
				out.resolves = append(out.resolves, designMirrorTransition{
					id:      gradID,
					toState: "resolved-elsewhere",
					receipt: MoveReceipt{
						ResolvesVia: "doc:" + target,
						By:          "tillr-item/sync",
						Reason:      "design stage reached " + role,
					},
				})
			} else {
				out.unchanged = append(out.unchanged, gradID)
			}
			continue
		}
		if declaredIDs[gradID] {
			continue
		}
		if strings.HasPrefix(target, "docs/reference/") {
			continue
		}
		if doc, ok := rd.byPath[target]; ok && strings.EqualFold(designStage(doc.Content), "CURRENT") {
			continue
		}
		if role == vantage.StageRoleDone || role != vantage.StageRoleBuilt {
			continue
		}
		if rd.parkedLinked[target] && !rd.spineLinked[target] {
			continue
		}
		status, err := index.Status(target)
		if err != nil {
			return Externalf("index-unreadable: %v", err)
		}
		if strings.EqualFold(strings.TrimSpace(status), "blocked") {
			continue
		}
		unanswered, err := index.DesignUnansweredQuestions(target)
		if err != nil {
			return Externalf("index-unreadable: %v", err)
		}
		if len(unanswered) > 0 {
			continue
		}
		if unfinishedBlockDocs[target] {
			continue
		}
		planPath := companionPlanPath(target)
		if unfinishedBlockDocs[planPath] {
			continue
		}
		designID := designItemID(target)
		inFlight := false
		for id, st := range held {
			if id == gradID || id == designID || finished(st.state) {
				continue
			}
			docRef := cleanDocRef(st.designDoc)
			bodyRef := cleanDocRef(st.bodyRef)
			if docRef == target || bodyRef == target || (planPath != "" && (docRef == planPath || bodyRef == planPath)) {
				inFlight = true
				break
			}
		}
		if inFlight {
			continue
		}

		topics, topicErr := designTopics(rd.byPath[target].Content, target, rd.milestoneByTarget[target])
		if topicErr != nil {
			return topicErr
		}
		payload := itemPayload{
			ItemID:           gradID,
			Kind:             declaredDesignKind(d),
			Title:            fmt.Sprintf("Graduate %s", designTitle(target, rd.byPath[target].Content)),
			BodyRef:          target,
			DesignDoc:        target,
			RoadmapMilestone: rd.milestoneByTarget[target],
			Seat:             "design",
			State:            d.Ready,
			Topics:           topics,
			Criteria: []criterion{
				{
					CriterionID: "c1",
					Text:        fmt.Sprintf("Graduate %s into docs/reference/ (or its documented reference target) following system-doc and doc-constellation rules, rewrite inbound links, retire or remove the superseded design doc, and update %s.", target, roadmapTarget),
					ClaimClass:  ClaimVerification,
				},
			},
		}
		out.entries = append(out.entries, designMirrorEntry{
			id:     gradID,
			target: target,
		})
		out.spineOrder = append(out.spineOrder, gradID)
		out.creates = append(out.creates, designMirrorTransition{
			id:           gradID,
			toState:      d.Ready,
			isCreate:     true,
			intakeSource: IntakeSourceSyncDesign,
			applyUpdate:  true,
			payload:      payload,
		})
	}

	return nil
}

// SyncDesignLandingInput describes a non-plan design document touched by a standalone
// design-seat landing.
//
// A caller that opens the write transaction after reading the repository should use
// PreloadDesignLanding, which fills Preloaded, DocContent, CompanionPlan and Index. A
// preloaded input makes SyncDesignLanding perform no filesystem or index-command I/O
// inside its transaction.
type SyncDesignLandingInput struct {
	Root         string
	DocPath      string
	DocContent   []byte
	OriginItemID string
	At           time.Time
	Index        *vantage.VantageIndex
	QuestionsCmd []string
	// Preloaded reports that DocContent, CompanionPlan (when HasCompanionPlan) and Index were
	// read by the caller before the write transaction opened. It requires a non-nil Index.
	Preloaded        bool
	CompanionPlan    []byte
	HasCompanionPlan bool
}

// designLandingEligible reports whether target is a document a standalone design landing
// may register: a non-plan, non-roadmap Markdown file.
func designLandingEligible(target string) bool {
	return target != "" && target != "." && strings.HasSuffix(target, ".md") && !strings.HasSuffix(target, "-plan.md") && !isRoadmap(target)
}

// PreloadDesignLanding reads, before any write transaction opens, what SyncDesignLanding
// would otherwise read under the write lock: the design document, its companion plan when
// one exists, and the design index. It answers a Preloaded input. skip reports that the
// landing has nothing to do: an ineligible target, or a landed graduation whose source
// design document was deleted on purpose.
func PreloadDesignLanding(ctx context.Context, root, docPath, originItemID string, questionsCmd []string) (in SyncDesignLandingInput, skip bool, err error) {
	target := filepath.ToSlash(filepath.Clean(docPath))
	if !designLandingEligible(target) {
		return SyncDesignLandingInput{}, true, nil
	}
	if root == "" {
		return SyncDesignLandingInput{}, false, Internalf("PreloadDesignLanding requires a repository root")
	}
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(target)))
	if err != nil {
		if os.IsNotExist(err) && isGraduateItemID(originItemID) {
			// A landed graduation deletes its source design document on purpose:
			// there is nothing left to mirror, so the post-landing sync skips cleanly.
			return SyncDesignLandingInput{}, true, nil
		}
		return SyncDesignLandingInput{}, false, Usagef("reading design document %q: %v", target, err)
	}
	index, err := readDesignIndex(ctx, SyncInput{Root: root, QuestionsCmd: questionsCmd})
	if err != nil {
		return SyncDesignLandingInput{}, false, err
	}
	in = SyncDesignLandingInput{
		Root:         root,
		DocPath:      target,
		DocContent:   raw,
		OriginItemID: originItemID,
		Index:        &index,
		QuestionsCmd: questionsCmd,
		Preloaded:    true,
	}
	if plan, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(companionPlanPath(target)))); readErr == nil {
		in.CompanionPlan = plan
		in.HasCompanionPlan = true
	}
	return in, false, nil
}

// SyncDesignLanding registers or refreshes item-design-<slug> for an unrouted non-plan
// design whose stage role is open or ready, placing new rows at the originating request's
// queue rank with from = OriginItemID.
func SyncDesignLanding(ctx context.Context, tx *store.Tx, in SyncDesignLandingInput) (SyncReport, error) {
	if tx == nil {
		return SyncReport{}, Internalf("SyncDesignLanding requires an open write transaction")
	}
	target := filepath.ToSlash(filepath.Clean(in.DocPath))
	if !designLandingEligible(target) {
		return SyncReport{}, nil
	}
	if in.Preloaded && in.Index == nil {
		return SyncReport{}, Internalf("SyncDesignLanding preloaded input requires its design index")
	}
	content := in.DocContent
	if !in.Preloaded && len(content) == 0 && in.Root != "" {
		raw, err := os.ReadFile(filepath.Join(in.Root, filepath.FromSlash(target)))
		if err != nil {
			if os.IsNotExist(err) && isGraduateItemID(in.OriginItemID) {
				// A landed graduation deletes its source design document on purpose:
				// there is nothing left to mirror, so the post-landing sync skips cleanly.
				return SyncReport{}, nil
			}
			return SyncReport{}, Usagef("reading design document %q: %v", target, err)
		}
		content = raw
	}
	index, err := readDesignIndex(ctx, SyncInput{Root: in.Root, Index: in.Index, QuestionsCmd: in.QuestionsCmd})
	if err != nil {
		return SyncReport{}, err
	}
	role, err := index.StageRole(target)
	if err != nil {
		return SyncReport{}, Externalf("index-unreadable: %v", err)
	}
	if role != vantage.StageRoleOpen && role != vantage.StageRoleReady {
		return SyncReport{}, nil
	}
	unanswered, err := index.DesignUnansweredQuestions(target)
	if err != nil {
		return SyncReport{}, Externalf("index-unreadable: %v", err)
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return SyncReport{}, err
	}
	finished := func(state string) bool { return d.IsFinished(state) || frozenStates[state] }
	held, err := readStoredStates(tx.Reader())
	if err != nil {
		return SyncReport{}, err
	}
	recordedWaits, err := ReadQuestionWaits(tx.Reader())
	if err != nil {
		return SyncReport{}, err
	}
	byPath := map[string]SyncDocument{
		target: {Path: target, Content: content},
	}
	planPath := companionPlanPath(target)
	if in.Preloaded {
		if in.HasCompanionPlan {
			byPath[planPath] = SyncDocument{Path: planPath, Content: in.CompanionPlan}
		}
	} else if in.Root != "" {
		if planRaw, readErr := os.ReadFile(filepath.Join(in.Root, filepath.FromSlash(planPath))); readErr == nil {
			byPath[planPath] = SyncDocument{Path: planPath, Content: planRaw}
		}
	}
	cp, err := summarizeCompanionPlan(target, content, byPath, index, held, finished, recordedWaits)
	if err != nil {
		return SyncReport{}, err
	}
	desired := desiredDesignMirrorState(d, target, content, role, false, unanswered, cp)
	if desired.terminal {
		return SyncReport{}, nil
	}
	id := designItemID(target)
	report := SyncReport{Documents: 1}
	stored, found, err := storedItem(tx.Reader(), id)
	if err != nil {
		return SyncReport{}, err
	}
	if acceptedDecidedCompanionSynced(content, role, cp) {
		if !found || finished(stored.State) {
			if found {
				report.Unchanged = append(report.Unchanged, id)
			}
			return finishReport(report), nil
		}
		if _, err := SetStateWithReceipt(ctx, tx, id, "resolved-elsewhere", in.At, MoveReceipt{
			ResolvesVia: "doc:" + planPath,
			By:          "tillr-item/sync",
			Reason:      "companion plan tasks imported for accepted DECIDED design " + target,
		}); err != nil {
			return SyncReport{}, err
		}
		report.Updated = append(report.Updated, id)
		return finishReport(report), nil
	}
	if !found {
		topics, topicErr := designTopics(content, target, "")
		if topicErr != nil {
			return SyncReport{}, topicErr
		}
		var rank string
		if desired.state != d.Blocked && InOrder(desired.state) {
			var last string
			if err := tx.Reader().QueryRow(`SELECT COALESCE(MAX(rank),'') FROM items`).Scan(&last); err != nil {
				return SyncReport{}, err
			}
			rank = appendKeys(last, 1)[0]
		}
		payload := itemPayload{
			ItemID:    id,
			Kind:      declaredDesignKind(d),
			Title:     designTitle(target, content),
			BodyRef:   target,
			DesignDoc: target,
			Seat:      desired.seat,
			State:     desired.state,
			Rank:      rank,
			Topics:    topics,
			Criteria: []criterion{
				{
					CriterionID: "c1",
					Text:        designCriterionText(target, desired.seat, cp),
					ClaimClass:  ClaimVerification,
				},
			},
		}
		env, err := envelopeOf(RecordKind, "item-"+id, in.At, payload)
		if err != nil {
			return SyncReport{}, err
		}
		if _, err := ApplyFiledWithSource(ctx, tx, env, DesignLandingFiler, IntakeSourceSyncDesign); err != nil {
			return SyncReport{}, err
		}
		if in.OriginItemID != "" && in.OriginItemID != id {
			if err := writeDerivedFromIfTargetExists(ctx, tx, id, in.OriginItemID); err != nil {
				return SyncReport{}, err
			}
		}
		if desired.waitingOn != nil {
			if _, err := SetState(ctx, tx, id, d.Blocked, in.At, *desired.waitingOn); err != nil {
				return SyncReport{}, err
			}
		}
		if desired.state != d.Blocked && InOrder(desired.state) && in.OriginItemID != "" && in.OriginItemID != id {
			if err := placeFrom(tx, id, in.OriginItemID, in.At, nil, roadmapRankPlan{}); err != nil {
				return SyncReport{}, err
			}
			places, err := OrderPlaces(tx.Reader())
			if err != nil {
				return SyncReport{}, err
			}
			if place := places[id]; place != 0 {
				report.Placed = append(report.Placed, SyncPlacement{ItemID: id, Place: place, From: in.OriginItemID})
			}
		}
		if err := writeDesignSyncStates(tx, []designDocHashState{{
			itemID:    id,
			docSHA256: sha256Hex(content),
			docStage:  designDocSyncStage(content, role),
		}}, in.At); err != nil {
			return SyncReport{}, err
		}
		report.Created = append(report.Created, id)
		return finishReport(report), nil
	}

	if frozenStates[stored.State] {
		report.Unchanged = append(report.Unchanged, id)
		return finishReport(report), nil
	}
	if d.IsFinished(stored.State) {
		if noChangeSettled(tx.Reader(), in.Root, stored, content) || companionPlanSettledDecided(content, role, cp) {
			report.Unchanged = append(report.Unchanged, id)
			return finishReport(report), nil
		}
		if operatorClosedDesignUnchanged(tx.Reader(), d, stored, content, role) {
			if err := writeDesignSyncStates(tx, []designDocHashState{{
				itemID:    id,
				docSHA256: sha256Hex(content),
				docStage:  designDocSyncStage(content, role),
			}}, in.At); err != nil {
				return SyncReport{}, err
			}
			report.Unchanged = append(report.Unchanged, id)
			return finishReport(report), nil
		}
		reason := fmt.Sprintf("design %s has outstanding stage %q", target, role)
		if err := reopenFinishedDesignItem(ctx, tx, id, d.Ready, in.At, MoveReceipt{
			By:             "tillr-item/sync",
			Reason:         reason,
			reopenFinished: true,
		}); err != nil {
			return SyncReport{}, err
		}
		next := stored
		next.State = d.Ready
		next.Seat = desired.seat
		next.Criteria = refreshDesignCriteria(stored, designCriterionText(target, desired.seat, cp))
		if desired.state != d.Blocked && InOrder(desired.state) && next.Rank == "" {
			var last string
			if err := tx.Reader().QueryRow(`SELECT COALESCE(MAX(rank),'') FROM items`).Scan(&last); err != nil {
				return SyncReport{}, err
			}
			next.Rank = appendKeys(last, 1)[0]
		}
		env, err := envelopeOf(RecordKind, "item-"+id, in.At, next)
		if err != nil {
			return SyncReport{}, err
		}
		if _, err := ApplyFiledWithSource(ctx, tx, env, DesignLandingFiler, IntakeSourceSyncDesign); err != nil {
			return SyncReport{}, err
		}
		if desired.waitingOn != nil {
			if _, err := SetState(ctx, tx, id, d.Blocked, in.At, *desired.waitingOn); err != nil {
				return SyncReport{}, err
			}
			report.Parked = append(report.Parked, id)
		}
		if err := writeDesignSyncStates(tx, []designDocHashState{{
			itemID:    id,
			docSHA256: sha256Hex(content),
			docStage:  designDocSyncStage(content, role),
		}}, in.At); err != nil {
			return SyncReport{}, err
		}
		report.Updated = append(report.Updated, id)
		return finishReport(report), nil
	}

	if err := writeDesignSyncStates(tx, []designDocHashState{{
		itemID:    id,
		docSHA256: sha256Hex(content),
		docStage:  designDocSyncStage(content, role),
	}}, in.At); err != nil {
		return SyncReport{}, err
	}
	if role == vantage.StageRoleReady && len(unanswered) == 0 && stored.State == d.Blocked {
		released, err := releaseDefinitionConflictHold(tx, id, in.At)
		if err != nil {
			return SyncReport{}, err
		}
		if released {
			if stored, _, err = storedItem(tx.Reader(), id); err != nil {
				return SyncReport{}, err
			}
		}
	}
	waiting, _, err := ReadWaitingOn(tx.Reader(), id)
	if err != nil {
		return SyncReport{}, err
	}
	topics, topicErr := designTopics(content, target, "")
	if topicErr != nil {
		return SyncReport{}, topicErr
	}
	tr, changed := planExistingDesignMirrorTransition(d, stored, waiting, desired, false, "", designCriterionText(target, desired.seat, cp), topics)
	if !changed {
		report.Unchanged = append(report.Unchanged, id)
		return finishReport(report), nil
	}
	next := tr.payload
	if next.State != d.Blocked && InOrder(next.State) && (tr.isUnpark || next.Rank == "") {
		var last string
		if err := tx.Reader().QueryRow(`SELECT COALESCE(MAX(rank),'') FROM items`).Scan(&last); err != nil {
			return SyncReport{}, err
		}
		next.Rank = appendKeys(last, 1)[0]
	}
	env, err := envelopeOf(RecordKind, "item-"+id, in.At, next)
	if err != nil {
		return SyncReport{}, err
	}
	if _, err := ApplyFiledWithSource(ctx, tx, env, DesignLandingFiler, IntakeSourceSyncDesign); err != nil {
		return SyncReport{}, err
	}
	if tr.waitingOn != nil {
		if _, err := SetState(ctx, tx, id, d.Blocked, in.At, *tr.waitingOn); err != nil {
			return SyncReport{}, err
		}
	}
	if tr.isPark {
		report.Parked = append(report.Parked, id)
	}
	if tr.isUnpark {
		report.Unparked = append(report.Unparked, id)
	}
	report.Updated = append(report.Updated, id)
	return finishReport(report), nil
}

// releaseDefinitionConflictHold answers the owner conflict that holds an item for an
// OBSTACLE: definition, once its design document is DECIDED with no open questions. The
// answer moves the item out of blocked and clears the conflict's own wait, so the hold
// cannot outlive the decision that settled it. A hold the conflict does not own is kept.
func releaseDefinitionConflictHold(tx *store.Tx, itemID string, at time.Time) (bool, error) {
	waiting, _, err := ReadWaitingOn(tx.Reader(), itemID)
	if err != nil || waiting == nil {
		return false, err
	}
	conflicts, err := ReadConflictsForItems(tx.Reader(), []string{itemID})
	if err != nil {
		return false, err
	}
	c, ok := conflicts[itemID]
	if !ok || c.ObstacleKind != "definition" || !c.ownsWait(*waiting) {
		return false, nil
	}
	c.Status = "answered"
	c.AnswerDetail = "design document is DECIDED with no open questions"
	if err := RecordConflict(tx, c, at); err != nil {
		return false, err
	}
	return true, nil
}

// designCriterionText is the c1 criterion of a design item. A plan-seat item without an
// existing companion plan asks for that plan by name instead of the generic stage wording.
// When a companion plan already exists in the repository, it never asks to author it again.
func designCriterionText(target, seat string, cp companionPlanSummary) string {
	if seat == "plan" && !cp.exists {
		return fmt.Sprintf("Author the companion %s for the decided design %s", companionPlanPath(target), target)
	}
	if cp.exists && cp.allTasksFinished {
		return fmt.Sprintf("Verify %s against HEAD and advance its stage to BUILT", target)
	}
	return fmt.Sprintf("Advance or settle %s per its design stage", target)
}

func isGeneratedDesignCriterion(text string) bool {
	return strings.HasPrefix(text, "Author the companion ") ||
		strings.HasPrefix(text, "Advance or settle ") ||
		strings.HasPrefix(text, "Verify ")
}

// refreshDesignCriteria resets the criterion states of a reopened design item and, unless an
// in-place edit has changed its criterion, regenerates a generated c1 for the new seat.
func refreshDesignCriteria(stored itemPayload, criterionText string) []criterion {
	next := append([]criterion(nil), stored.Criteria...)
	for i := range next {
		next[i].State = ""
	}
	if !stored.CriterionEdited && len(next) == 1 && next[0].CriterionID == "c1" && criterionText != "" && isGeneratedDesignCriterion(next[0].Text) {
		next[0].Text = criterionText
	}
	return next
}

// designDocSyncStage normalizes the stage or role recorded alongside a design document's
// content hash so sync can detect material document or stage changes after an operator close.
func designDocSyncStage(content []byte, role string) string {
	if stage := strings.ToUpper(strings.TrimSpace(designStage(content))); stage != "" {
		return stage
	}
	return strings.ToUpper(strings.TrimSpace(role))
}

// operatorClosedDesignUnchanged reports whether a design item was closed by an actor other
// than tillr-item/sync and its design document's content hash and stage have not materially
// changed since the last recorded sync state. When no baseline hash has been recorded yet,
// it returns true so sync preserves the operator's close and records the current baseline.
func operatorClosedDesignUnchanged(r *store.Reader, d definition.Definition, stored itemPayload, current []byte, role string) bool {
	if stored.State != d.Closed {
		return false
	}
	if r == nil {
		return true
	}
	hasClosedBy, err := hasReaderColumn(r, "items", "closed_by")
	if err == nil && hasClosedBy {
		var closedBy string
		if qErr := r.QueryRow(`SELECT COALESCE(closed_by, '') FROM items WHERE item_id = ?`, stored.ItemID).Scan(&closedBy); qErr == nil && closedBy == "tillr-item/sync" {
			return false
		}
	}
	hasTable, err := hasReaderTable(r, "item_design_sync_state")
	if err != nil || !hasTable {
		return true
	}
	var recordedHash, recordedStage string
	err = r.QueryRow(`SELECT doc_sha256, doc_stage FROM item_design_sync_state WHERE item_id = ?`, stored.ItemID).Scan(&recordedHash, &recordedStage)
	if err != nil || recordedHash == "" {
		return true
	}
	return recordedHash == sha256Hex(current) && strings.EqualFold(strings.TrimSpace(recordedStage), designDocSyncStage(current, role))
}

func writeDesignSyncStates(tx *store.Tx, states []designDocHashState, at time.Time) error {
	if tx == nil || len(states) == 0 {
		return nil
	}
	hasTable, err := hasReaderTable(tx.Reader(), "item_design_sync_state")
	if err != nil {
		return Internalf("checking item_design_sync_state table: %v", err)
	}
	if !hasTable {
		return nil
	}
	ts := at.UTC().UnixMilli()
	for _, st := range states {
		if st.itemID == "" || st.docSHA256 == "" {
			continue
		}
		if _, err := tx.Exec(
			`INSERT INTO item_design_sync_state (item_id, doc_sha256, doc_stage, updated_at)
			 VALUES (?, ?, ?, ?)
			 ON CONFLICT(item_id) DO UPDATE SET doc_sha256 = excluded.doc_sha256, doc_stage = excluded.doc_stage, updated_at = excluded.updated_at`,
			st.itemID, st.docSHA256, st.docStage, ts,
		); err != nil {
			return Internalf("recording design sync state for %q: %v", st.itemID, err)
		}
	}
	return nil
}

// noChangeSettled reports whether a finished design item was closed by a no_change finding
// and the design document's bytes now equal its bytes at the finding's evaluated_head, so
// the worker's verdict still stands and sync must not reopen the item. Any doubt (no
// finding, no root, an unreadable head, a changed document) answers false.
func noChangeSettled(r *store.Reader, root string, stored itemPayload, current []byte) bool {
	if r == nil || root == "" || stored.DesignDoc == "" {
		return false
	}
	var raw sql.NullString
	if err := r.QueryRow(`SELECT finding FROM items WHERE item_id = ?`, stored.ItemID).Scan(&raw); err != nil || !raw.Valid || raw.String == "" {
		return false
	}
	var f Finding
	if json.Unmarshal([]byte(raw.String), &f) != nil || f.EvaluatedHead == "" {
		return false
	}
	out, err := exec.Command("git", "-C", root, "show", f.EvaluatedHead+":"+stored.DesignDoc).Output()
	if err != nil {
		return false
	}
	return bytes.Equal(out, current)
}

// reopenFinishedDesignItem transitions a finished item-design-* row back to readyState,
// withdraws its prior verdicts, and reclassifies any lingering final landing receipt as
// early so advancing a landed design item to its next stage does not leave an open item
// with a final landed receipt (FaultFinalReceiptOpen / invalid-tuple).
func reopenFinishedDesignItem(ctx context.Context, tx *store.Tx, id, readyState string, at time.Time, receipt MoveReceipt) error {
	if _, err := SetStateWithReceipt(ctx, tx, id, readyState, at, receipt); err != nil {
		return err
	}
	if _, err := WithdrawVerdicts(ctx, tx, id, receipt.Reason, receipt.By, at); err != nil {
		return err
	}
	return demoteFinalLandingsOnReopen(tx, id)
}

func demoteFinalLandingsOnReopen(tx *store.Tx, id string) error {
	hasLandings, _, err := landingTables(tx.Reader())
	if err != nil || !hasLandings {
		return err
	}
	var hasKind bool
	if err := tx.Reader().QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('landings') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return err
	}
	if !hasKind {
		return nil
	}
	_, err = tx.Exec(`UPDATE landings SET kind = 'early' WHERE item_id = ? AND result = 'landed' AND COALESCE(NULLIF(kind, ''), 'final') = 'final'`, id)
	return err
}

func sortDependentsFirst(r *store.Reader, ids []string) ([]string, error) {
	if r == nil || len(ids) < 2 {
		return ids, nil
	}
	inSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		inSet[id] = true
	}
	deps := make(map[string][]string, len(ids))
	rows, err := r.Query(`SELECT item_id, blocked_by FROM item_edges`)
	if err != nil {
		return nil, Internalf("reading item_edges for closure order: %v", err)
	}
	for rows.Next() {
		var itemID, blocker string
		if err := rows.Scan(&itemID, &blocker); err != nil {
			rows.Close()
			return nil, Internalf("scanning item_edges for closure order: %v", err)
		}
		if inSet[itemID] && inSet[blocker] {
			deps[itemID] = append(deps[itemID], blocker)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, Internalf("iterating item_edges for closure order: %v", err)
	}
	rows.Close()

	// Post-order DFS over item -> blocker emits dependents before their blockers.
	state := make(map[string]int, len(ids)) // 1=visiting, 2=done
	out := make([]string, 0, len(ids))
	var visit func(string)
	visit = func(id string) {
		if state[id] != 0 {
			return
		}
		state[id] = 1
		for _, blocker := range deps[id] {
			visit(blocker)
		}
		state[id] = 2
		out = append(out, id)
	}
	for _, id := range ids {
		visit(id)
	}
	// Reverse post-order puts blockers first; reverse of that puts dependents first,
	// which is why we emit after visiting blockers and then reverse? Wait:
	// if A depends on B (deps[A]=[B]), visit(A) visits B first, appends B, then appends A.
	// So out = [B, A]. Reversing out gives [A, B] (dependent A before blocker B).
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}
