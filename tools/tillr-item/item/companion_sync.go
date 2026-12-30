// Architecture and invariants: docs/reference/tillr-per-step-question-holds.md Section 1.1
package item

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// companionResult is what reading the companion plans decided: the item writes it adds to
// the design mirror's, the findings it refuses plans with, and the question waits each
// imported task records.
type companionResult struct {
	creates       []designMirrorTransition
	updates       []designMirrorTransition
	closes        []designMirrorTransition
	unchanged     []string
	frozen        []SyncNote
	warnings      []SyncNote
	findings      []SyncNote
	skipped       []string
	ids           []string
	placements    []sourcePlacement
	parked        []string
	unparked      []string
	read          int
	skippedSketch int
	// waits maps every task's item id to its plan-declared waits; a task that waits on
	// nothing is present with no refs, which releases it from the whole-document hold.
	waits map[string][]QuestionRef
	// conditions maps every task's item id to the outside conditions its plan declares.
	conditions    map[string][]ConditionRef
	tasksByParent map[string][]string
}

const ruleCompanionOverlap = "companion-overlap"

// planCompanionPlans reads the DECIDED companion plan of every outstanding routed design
// and plans the items its tasks declare. A plan with a finding writes nothing.
// declared names the ids document blocks already declare, and blockDesignOwners maps
// cleaned design paths to block-declared item ids referencing them.
func planCompanionPlans(r *store.Reader, in SyncInput, rd routedDesigns, index vantage.VantageIndex, held map[string]storedState, d definition.Definition, finished func(string) bool, declared map[string]bool, blockDesignOwners map[string][]string) (companionResult, error) {
	out := companionResult{waits: map[string][]QuestionRef{}, conditions: map[string][]ConditionRef{}, tasksByParent: map[string][]string{}}
	partialNoRoadmap := in.Partial && len(in.Roadmaps) == 0
	candidates := companionCandidates(rd, held, finished)
	if partialNoRoadmap {
		candidates = partialCompanionCandidates(in.Documents)
	}
	var plans []companionPlan
	for _, planPath := range candidates {
		parent := companionParentPath(planPath)
		planDoc := rd.byPath[planPath]
		if line := planHasQuestionDirective(planDoc.Content); line > 0 {
			out.findings = append(out.findings, SyncNote{File: planPath, Line: line, Rule: ruleHasQuestion,
				Message: "a companion plan carries no `question` or `oq` directive: owner questions live in " + parent})
			out.skipped = append(out.skipped, planPath)
			continue
		}
		planRole, err := index.StageRole(planPath)
		if err != nil {
			return out, Externalf("index-unreadable: %v", err)
		}
		if partialNoRoadmap && planRole == "" && strings.EqualFold(designStage(planDoc.Content), "DECIDED") {
			planRole = vantage.StageRoleReady
		}
		if planRole != vantage.StageRoleReady {
			if planRole == vantage.StageRoleOpen || strings.EqualFold(designStage(planDoc.Content), "SKETCH") {
				out.skippedSketch++
			}
			continue
		}
		parentRole, err := designRole(index, rd.byPath, parent)
		if err != nil {
			return out, Externalf("index-unreadable: %v", err)
		}
		if parentRole != "" && parentRole != vantage.StageRoleOpen && parentRole != vantage.StageRoleReady {
			continue
		}
		out.read++
		plan := parseCompanionPlan(planDoc, parent, rd.byPath, &index)
		if len(plan.findings) > 0 {
			for _, f := range plan.findings {
				if f.Rule == ruleTaskInvalid {
					out.warnings = append(out.warnings, f)
				} else {
					out.findings = append(out.findings, f)
				}
			}
			out.skipped = append(out.skipped, planPath)
			continue
		}
		plans = append(plans, plan)
	}

	// One id, one declaration: across plans, and against document blocks.
	owners := map[string][]string{}
	for _, plan := range plans {
		for _, t := range plan.tasks {
			owners[t.payload.ItemID] = append(owners[t.payload.ItemID], plan.path)
		}
	}
	bad := map[string]bool{}
	for _, plan := range plans {
		for _, t := range plan.tasks {
			id := t.payload.ItemID
			if len(owners[id]) > 1 || declared[id] {
				out.warnings = append(out.warnings, SyncNote{File: plan.path, Heading: t.heading, Line: t.line, ItemID: id, Rule: ruleTaskInvalid,
					Message: fmt.Sprintf("item %q is declared more than once (%s)", id, strings.Join(owners[id], ", "))})
				bad[plan.path] = true
			}
		}
	}
	for _, plan := range plans {
		if bad[plan.path] {
			continue
		}
		planTaskIDs := make(map[string]bool, len(plan.tasks))
		for _, t := range plan.tasks {
			planTaskIDs[t.payload.ItemID] = true
		}
		overlapSet := map[string]bool{}
		designID := designItemID(plan.parent)
		for id, st := range held {
			if finished(st.state) || id == designID || isDesignStoredItem(id, st) || isCompanionPiece(st, plan.parent) || planTaskIDs[id] {
				continue
			}
			docRef := cleanDocRef(st.designDoc)
			bodyRef := cleanDocRef(st.bodyRef)
			if docRef == plan.parent || docRef == plan.path || bodyRef == plan.parent || bodyRef == plan.path {
				overlapSet[id] = true
			}
		}
		for _, id := range blockDesignOwners[plan.parent] {
			if id != designID && !planTaskIDs[id] {
				overlapSet[id] = true
			}
		}
		if len(overlapSet) > 0 {
			overlap := make([]string, 0, len(overlapSet))
			for id := range overlapSet {
				overlap = append(overlap, id)
			}
			sort.Strings(overlap)
			out.warnings = append(out.warnings, SyncNote{
				File:    plan.path,
				Rule:    ruleCompanionOverlap,
				Message: fmt.Sprintf("companion plan %q overlaps unfinished item(s) covering %s (%s); skipping companion task creation to avoid parallel duplicate work", plan.path, plan.parent, strings.Join(overlap, ", ")),
			})
			bad[plan.path] = true
		}
	}
	// A blocker is a task of a plan that imports, a block, or an item the store holds.
	for changed := true; changed; {
		changed = false
		avail := map[string]bool{}
		for _, plan := range plans {
			if bad[plan.path] {
				continue
			}
			for _, t := range plan.tasks {
				avail[t.payload.ItemID] = true
			}
		}
		for _, plan := range plans {
			if bad[plan.path] {
				continue
			}
			for _, t := range plan.tasks {
				for _, blocker := range t.payload.BlockedBy {
					if avail[blocker] || declared[blocker] {
						continue
					}
					if _, ok := held[blocker]; ok {
						continue
					}
					out.warnings = append(out.warnings, SyncNote{File: plan.path, Heading: t.heading, Line: t.line, ItemID: t.payload.ItemID, Rule: ruleTaskInvalid,
						Message: fmt.Sprintf("After names %q, which no plan task declares and the store does not hold", blocker)})
					bad[plan.path], changed = true, true
				}
			}
		}
	}
	var live []companionPlan
	for _, plan := range plans {
		if bad[plan.path] {
			out.skipped = append(out.skipped, plan.path)
			continue
		}
		live = append(live, plan)
	}

	// A task the ruling cancels is closed, never landed; a finished item is left alone.
	// Close refuses an item an open item still depends on, so the closes run dependents first.
	var closes []designMirrorTransition
	for _, plan := range live {
		for _, c := range plan.cancelled {
			out.ids = append(out.ids, c.itemID)
			st, exists := held[c.itemID]
			if !exists || finished(st.state) {
				continue
			}
			reason := "cancelled by ruling " + c.ref
			if c.reason != "" {
				reason += ": " + c.reason
			}
			closedState := d.Closed
			if st, found, _ := storedItem(r, c.itemID); found {
				if lc, ok := d.LifecycleFor(st.Kind); ok {
					closedState = lc.Closed
				}
			} else if lc, ok := d.LifecycleFor(""); ok {
				closedState = lc.Closed
			}
			closes = append(closes, designMirrorTransition{id: c.itemID, toState: closedState, receipt: MoveReceipt{By: "tillr-item/sync", Reason: reason}})
		}
	}
	orderedCloses, err := closesDependentsFirst(r, closes)
	if err != nil {
		return out, err
	}
	out.closes = orderedCloses

	// Blockers first, so a blocker is written before the item it blocks.
	var ordered []planTask
	for _, plan := range live {
		for _, t := range plan.tasks {
			ordered = append(ordered, planTask{plan.parent, t})
		}
	}
	ordered = blockersFirst(ordered)

	for _, pt := range ordered {
		parent, t := pt.parent, pt.task
		id := t.payload.ItemID
		out.ids = append(out.ids, id)
		out.tasksByParent[parent] = append(out.tasksByParent[parent], id)
		parkedOnly := !partialNoRoadmap && rd.parkedLinked[parent] && !rd.spineLinked[parent]
		desired := t.payload
		if !partialNoRoadmap && !parkedOnly {
			desired.RoadmapMilestone = rd.milestoneByTarget[parent]
		}
		desired.Topics = withMilestoneTopic(t.payload.Topics, desired.RoadmapMilestone)
		st, exists := held[id]
		if exists && finished(st.state) {
			out.unchanged = append(out.unchanged, id)
			continue
		}
		out.waits[id] = t.waits
		out.conditions[id] = t.conditions
		if !exists {
			lc, _ := d.LifecycleFor(desired.Kind)
			desired.State = lc.Ready
			var wait *WaitingOn
			if parkedOnly {
				desired.State = lc.Blocked
				wait = &WaitingOn{Waiter: "owner", Reason: "icebox"}
			} else {
				out.placements = append(out.placements, sourcePlacement{id, designItemID(parent)})
			}
			out.creates = append(out.creates, designMirrorTransition{id: id, toState: desired.State, waitingOn: wait, isCreate: true, intakeSource: IntakeSourceSyncPlan, applyUpdate: true, payload: desired})
			continue
		}
		stored, found, err := storedItem(r, id)
		if err != nil {
			return out, err
		}
		if !found {
			continue
		}
		lc, _ := d.LifecycleFor(stored.Kind)
		waiting, _, err := ReadWaitingOn(r, id)
		if err != nil {
			return out, err
		}
		park := !partialNoRoadmap && stored.State == lc.Ready && parkedOnly
		unpark := !partialNoRoadmap && stored.State == lc.Blocked && waiting != nil && waiting.Reason == "icebox" && !parkedOnly
		if partialNoRoadmap {
			desired.RoadmapMilestone = stored.RoadmapMilestone
			desired.Topics = withMilestoneTopic(t.payload.Topics, desired.RoadmapMilestone)
		}
		desired.AllowedPaths, desired.After = stored.AllowedPaths, stored.After
		// An operator's explicit seat (tillr-item edit --seat) is stored state the plan does not
		// own: the plan's default must not reset it.
		if stored.SeatOverride {
			desired.Seat = stored.Seat
		}
		if desired.BlockedBy, err = preserveRuntimeBlockedBy(r, held, id, desired.BlockedBy, stored.BlockedBy); err != nil {
			return out, err
		}
		field := definitionDiff(desired, stored)
		milestoneChanged := desired.RoadmapMilestone != stored.RoadmapMilestone
		if field == "" && !park && !unpark && !milestoneChanged {
			out.unchanged = append(out.unchanged, id)
			continue
		}
		// Routing is not part of the frozen definition: judge the plan's own topics against the
		// stored milestone's slug, so a milestone move alone does not freeze topics.
		frozenDesired := desired
		frozenDesired.Topics = withMilestoneTopic(t.payload.Topics, stored.RoadmapMilestone)
		if judged := judgedCriterion(stored); judged != "" && definitionDiff(frozenDesired, stored) != "" {
			field := definitionDiff(frozenDesired, stored)
			out.frozen = append(out.frozen, SyncNote{File: pt.file(), Heading: t.heading, Line: t.line, ItemID: id, Rule: "definition-frozen",
				Message: fmt.Sprintf("the plan's %s differs from the store's, and criterion %q already carries the state %q, so the stored definition stands: a presented criterion is not rewritten", field, judged, criterionState(stored, judged))})
			if !park && !unpark && !milestoneChanged {
				continue
			}
			m := desired.RoadmapMilestone
			desired = stored
			desired.RoadmapMilestone = m
			desired.Topics = withMilestoneTopic(stored.Topics, m)
		}
		desired.State, desired.Rank = stored.State, stored.Rank
		var wait *WaitingOn
		if park {
			desired.State, desired.Rank = lc.Blocked, ""
			wait = &WaitingOn{Waiter: "owner", Reason: "icebox"}
			out.parked = append(out.parked, id)
		}
		if unpark {
			desired.State, desired.Rank = lc.Ready, ""
			out.unparked = append(out.unparked, id)
			out.placements = append(out.placements, sourcePlacement{id, designItemID(parent)})
		}
		out.updates = append(out.updates, designMirrorTransition{id: id, toState: desired.State, waitingOn: wait, isPark: park, isUnpark: unpark, applyUpdate: true, payload: desired})
	}
	return out, nil
}

// closesDependentsFirst orders the cancelled-task closes so an item closes before the items
// it is blocked by. The store's blocked-by edges decide the order, and plan order breaks ties;
// a cycle keeps plan order for the rest, and Close then refuses the edge that cannot go first.
func closesDependentsFirst(r *store.Reader, closes []designMirrorTransition) ([]designMirrorTransition, error) {
	if len(closes) < 2 {
		return closes, nil
	}
	hasEdges, err := hasReaderTable(r, "item_edges")
	if err != nil {
		return nil, Internalf("checking item_edges table: %v", err)
	}
	if !hasEdges {
		return closes, nil
	}
	inSet := map[string]bool{}
	for _, c := range closes {
		inSet[c.id] = true
	}
	query := `SELECT item_id, blocked_by FROM item_edges`
	hasKind, err := hasReaderColumn(r, "item_edges", "kind")
	if err != nil {
		return nil, Internalf("checking item_edges.kind column: %v", err)
	}
	if hasKind {
		query += ` WHERE COALESCE(NULLIF(kind, ''), '` + EdgeKindBlockedBy + `') = '` + EdgeKindBlockedBy + `'`
	}
	rows, err := r.Query(query)
	if err != nil {
		return nil, Internalf("reading item edges: %v", err)
	}
	defer rows.Close()
	blockers := map[string][]string{} // a cancelled item -> the cancelled items it is blocked by
	dependents := map[string]int{}    // a cancelled item -> cancelled items still to close that are blocked by it
	for rows.Next() {
		var item, blocker string
		if err := rows.Scan(&item, &blocker); err != nil {
			return nil, Internalf("scanning item edges: %v", err)
		}
		if item != blocker && inSet[item] && inSet[blocker] {
			blockers[item] = append(blockers[item], blocker)
			dependents[blocker]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading item edges: %v", err)
	}
	done := make([]bool, len(closes))
	out := make([]designMirrorTransition, 0, len(closes))
	for len(out) < len(closes) {
		progressed := false
		for i, c := range closes {
			if done[i] || dependents[c.id] > 0 {
				continue
			}
			done[i], progressed = true, true
			out = append(out, c)
			for _, b := range blockers[c.id] {
				dependents[b]--
			}
		}
		if !progressed {
			for i, c := range closes {
				if !done[i] {
					done[i] = true
					out = append(out, c)
				}
			}
		}
	}
	return out, nil
}

type planTask struct {
	parent string
	task   companionTask
}

func (p planTask) file() string { return companionPlanPath(p.parent) }

// blockersFirst orders tasks so each follows the tasks that block it; plan order breaks ties.
func blockersFirst(tasks []planTask) []planTask {
	byID := map[string]bool{}
	for _, t := range tasks {
		byID[t.task.payload.ItemID] = true
	}
	done := map[string]bool{}
	var out []planTask
	for len(out) < len(tasks) {
		progressed := false
		for _, t := range tasks {
			if done[t.task.payload.ItemID] {
				continue
			}
			ready := true
			for _, b := range t.task.payload.BlockedBy {
				if byID[b] && !done[b] {
					ready = false
				}
			}
			if ready {
				done[t.task.payload.ItemID] = true
				out = append(out, t)
				progressed = true
			}
		}
		if !progressed {
			// A cycle across plans: keep the rest in plan order; Apply refuses the edge.
			for _, t := range tasks {
				if !done[t.task.payload.ItemID] {
					done[t.task.payload.ItemID] = true
					out = append(out, t)
				}
			}
		}
	}
	return out
}

// companionPlanIDs lists the ids the companion plans among docs declare, whatever their
// stage: those items are shared through the plan, not private store residue.
func companionPlanIDs(docs []SyncDocument) map[string]bool {
	byPath := make(map[string]SyncDocument, len(docs))
	for _, doc := range docs {
		byPath[doc.Path] = doc
	}
	ids := map[string]bool{}
	for _, doc := range docs {
		parent := companionParentPath(doc.Path)
		if parent == "" {
			continue
		}
		if _, ok := byPath[parent]; !ok {
			continue
		}
		plan := parseCompanionPlan(doc, parent, byPath, nil)
		for _, t := range plan.tasks {
			ids[t.payload.ItemID] = true
		}
		for _, c := range plan.cancelled {
			ids[c.itemID] = true
		}
	}
	return ids
}

// writeCompanionWaits replaces the question waits each imported task's plan declares,
// leaving worker-added waits and overrides alone. A task that waits on nothing keeps one
// sentinel row, so the reader treats it as recorded rather than legacy.
func writeCompanionWaits(tx *store.Tx, waits map[string][]QuestionRef) error {
	ids := make([]string, 0, len(waits))
	for id := range waits {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		var exists bool
		if err := tx.Reader().QueryRow(`SELECT EXISTS (SELECT 1 FROM items WHERE item_id = ?)`, id).Scan(&exists); err != nil {
			return Internalf("checking item %s: %v", id, err)
		}
		if !exists {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM item_question_waits WHERE item_id = ? AND source = 'plan'`, id); err != nil {
			return Internalf("replacing the plan waits of %s: %v", id, err)
		}
		refs := waits[id]
		if len(refs) == 0 {
			refs = []QuestionRef{{Key: planWaitSentinel}}
		}
		for _, q := range refs {
			if _, err := tx.Exec(`INSERT INTO item_question_waits(item_id, ref_key, doc_path, question_id, heading_slug, quoted_question, section_sha256, reason, source)
 VALUES(?,?,?,?,?,?,?,?,'plan') ON CONFLICT(item_id, ref_key) DO NOTHING`,
				id, q.Key, q.DocPath, q.QuestionID, q.HeadingSlug, q.QuotedQuestion, q.SectionSHA256, q.Reason); err != nil {
				return Internalf("writing the plan waits of %s: %v", id, err)
			}
		}
	}
	return nil
}
