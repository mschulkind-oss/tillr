package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-drain/shadowpartition"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-item/rollup"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// storeDomain is the store's own rows, read inside the same read transaction as the
// snapshot and the events. It is what makes `tillr-view status --store` answer from the
// store rather than from a record stream (VIEW-2): the components are the rows the
// write faces already maintain, not a second copy of them.
type storeDomain struct {
	// loopDir is the loop directory, for reading an examining lane's pipeline steps.
	loopDir string
	// deadRuns reads the dead runs once for this snapshot; the lane and node readers share it.
	deadRuns func() (map[string]bool, error)
	residue  *syncResidue
	// waits are the recorded per-task question waits (D-PSH2), read with the items.
	waits      map[string][]questionWait
	items      []storeItem
	criteria   map[string][]storeCriterion
	edges      map[string][]storeEdge
	candidates []storeCandidate
	attempts   map[string][]storeAttempt
	runs       []storeRun
	dispatches []storeDispatch
	ticks      []storeTick
	// lanes and allocations project the live runs the query tables have no row for yet:
	// the header's runs_live must count the run a lease is working, not only the rows a
	// terminal write has created.
	lanes       []storeLane
	allocations map[string]allocation
	// history is the planner's read of the same rows, so the CLI's Dispatchable and the
	// snapshot's are one arithmetic (design §5.6).
	history *readiness.History
	// calls is every landing call the store records, derived from its call.* events.
	calls          []landingCallView
	partition      shadowpartition.Partition
	notices        []rollup.DependencyNotice
	noticesByDoc   map[string][]rollup.DependencyNotice
	cpu            *cpuSummary
	workingMethods *workingMethodCounts
}

// readStoreDomain reads every row status assembles from. A table a store does not carry
// is left empty rather than failing the whole report: a store written by a program that
// never linked a utility's package still has a schema version to report.
func readStoreDomain(r *store.Reader) (*storeDomain, error) {
	return readStoreDomainIn(r, "")
}

func readWorkingMethodCounts(r *store.Reader) (*workingMethodCounts, error) {
	rows, err := r.Query(`SELECT origin, state, COUNT(*) FROM working_methods WHERE state <> 'retired' GROUP BY origin, state`)
	if err != nil {
		if isMissingTable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	c := &workingMethodCounts{}
	for rows.Next() {
		var origin, state string
		var n int
		if err := rows.Scan(&origin, &state, &n); err != nil {
			return nil, err
		}
		if origin == "run-staged" {
			c.Unshared += n
		}
		switch state {
		case "candidate":
			c.Candidate += n
		case "suspect":
			c.Suspect += n
		}
	}
	return c, rows.Err()
}

func readStoreDomainIn(r *store.Reader, loopDir string) (*storeDomain, error) {
	return readStoreDomainMode(r, loopDir, false)
}

func readActiveStoreDomainIn(r *store.Reader, loopDir string) (*storeDomain, error) {
	return readStoreDomainMode(r, loopDir, true)
}

func readStoreDomainMode(r *store.Reader, loopDir string, activeOnly bool) (*storeDomain, error) {
	d := &storeDomain{
		deadRuns: deadRunsReader(r, loopDir),
		criteria: map[string][]storeCriterion{},
		edges:    map[string][]storeEdge{},
		attempts: map[string][]storeAttempt{},
	}
	var err error
	if d.residue, err = readSyncResidue(r); err != nil {
		return nil, err
	}
	if d.workingMethods, err = readWorkingMethodCounts(r); err != nil {
		return nil, err
	}
	if p, pErr := shadowpartition.PartitionSnapshot(r); pErr == nil {
		d.partition = p
	}
	if activeOnly {
		d.items, err = readActiveItems(r, nil)
	} else {
		d.items, err = readItems(r)
	}
	if err != nil {
		if !isMissingTable(err) {
			return nil, err
		}
		d.items = nil
	}
	if d.waits, err = readRecordedWaits(r); err != nil && !isMissingTable(err) {
		return nil, err
	}
	itemIDs := make([]string, len(d.items))
	for i := range d.items {
		itemIDs[i] = d.items[i].ItemID
	}
	if byDoc, all, nErr := readUnacknowledgedDependencyNotices(r); nErr != nil {
		return nil, nErr
	} else {
		d.noticesByDoc, d.notices = byDoc, all
	}
	criteriaSQL := `SELECT item_id, criterion_id, text, state FROM item_criteria ORDER BY item_id, ` + itemmeta.CriterionOrderSQL("criterion_id")
	criteriaArgs := []any{}
	if activeOnly && len(itemIDs) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
		criteriaSQL = `SELECT item_id, criterion_id, text, state FROM item_criteria WHERE item_id IN (` + marks + `) ORDER BY item_id, ` + itemmeta.CriterionOrderSQL("criterion_id")
		criteriaArgs = make([]any, len(itemIDs))
		for i := range itemIDs {
			criteriaArgs[i] = itemIDs[i]
		}
	}
	if activeOnly && len(itemIDs) == 0 {
		criteriaSQL = `SELECT item_id, criterion_id, text, state FROM item_criteria WHERE 0`
	}
	if rows, err := r.Query(criteriaSQL, criteriaArgs...); err == nil {
		for rows.Next() {
			var c storeCriterion
			if rows.Scan(&c.ItemID, &c.CriterionID, &c.Text, &c.State) == nil {
				d.criteria[c.ItemID] = append(d.criteria[c.ItemID], c)
			}
		}
		rows.Close()
	}
	if activeOnly {
		if edges, edgeErr := readEdgesForItems(r, itemIDs); edgeErr == nil {
			d.edges = edges
		}
	} else if edges, edgeErr := readAllEdges(r); edgeErr == nil {
		d.edges = edges
	}
	if activeOnly {
		d.candidates, err = readCandidatesForItems(r, itemIDs)
	} else {
		d.candidates, err = readCandidates(r)
	}
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	if activeOnly {
		d.runs, err = readRecentRuns(r, archiveMaxLimit)
		if err == nil {
			live, liveErr := readLiveRuns(r)
			if liveErr != nil && !isMissingTable(liveErr) {
				return nil, liveErr
			}
			seen := map[string]bool{}
			for _, run := range d.runs {
				seen[run.RunID] = true
			}
			for _, run := range live {
				if !seen[run.RunID] {
					d.runs = append(d.runs, run)
				}
			}
		}
	} else {
		d.runs, err = readRuns(r)
	}
	if err != nil {
		if !isMissingTable(err) {
			return nil, err
		}
		d.runs = nil
	}
	if activeOnly {
		d.dispatches, err = readDispatchesForItems(r, itemIDs)
	} else {
		d.dispatches, err = readAllDispatches(r)
	}
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	if activeOnly {
		d.ticks, err = readRecentDrainTicks(r, archiveMaxLimit)
	} else {
		d.ticks, err = readDrainTicks(r)
	}
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	if d.lanes, err = readLanesWith(r, d.deadRuns); err != nil && !isMissingTable(err) {
		return nil, err
	}
	if d.allocations, err = readAllocations(r); err != nil && !isMissingTable(err) {
		return nil, err
	}
	if !activeOnly {
		if d.calls, err = readLandingCalls(r); err != nil {
			return nil, err
		}
		if cpu, hasCPU, cErr := readCPUSummary(r, performanceRange{}); cErr == nil && hasCPU {
			d.cpu = cpu
		} else if cErr != nil && !isMissingTable(cErr) {
			return nil, cErr
		}
	}
	if d.history, err = readiness.ReadForItems(r, readinessRuns(d.runs), queuedItemIDs(d.items)); err != nil {
		return nil, err
	}
	for _, c := range d.candidates {
		attempts, aerr := readAttempts(r, c.CandidateID)
		if aerr != nil {
			if isMissingTable(aerr) {
				continue
			}
			return nil, aerr
		}
		d.attempts[c.CandidateID] = attempts
	}
	return d, nil
}

// boardCounts is the store's own four figures, read from the same rows the served
// snapshot reads: the items, the runs (including the live run a lease projects), the
// candidates, the attempts and the blocked_by edges. The snapshot and this face call one
// function, so the two cannot disagree about a number the header leads with (design
// §5.6).
func (d *storeDomain) reconciledRuns() []storeRun {
	if d == nil || d.deadRuns == nil {
		return d.runs
	}
	dead, err := d.deadRuns()
	if err != nil || len(dead) == 0 {
		return d.runs
	}
	return reconcileDeadRuns(d.runs, dead)
}

func (d *storeDomain) boardCounts() boardCounts {
	if d == nil {
		return boardCounts{ByState: map[string]int{}}
	}
	attempts := make([]storeAttempt, 0, len(d.attempts))
	for _, rows := range d.attempts {
		attempts = append(attempts, rows...)
	}
	baseRuns := d.reconciledRuns()
	runs := baseRuns
	if live := liveRuns(d.lanes, baseRuns, d.allocations); len(live) > 0 {
		runs = append(append([]storeRun{}, baseRuns...), live...)
	}
	counts := boardCountsOfWithPartition(d.partition, d.items, runs, d.candidates, attempts, d.edges, questionHolds(d.dispatches), d.history)
	counts.OpenLandingCalls = openLandingCalls(d.calls)
	return counts
}

// item answers one item row.
func (d *storeDomain) item(itemID string) (storeItem, bool) {
	for _, it := range d.items {
		if it.ItemID == itemID {
			return it, true
		}
	}
	return storeItem{}, false
}

// itemRecordOf is one item row as the record shape, with its criteria and its blocked_by
// edges. It is shared by the subject and the board report, so the two cannot spell one
// row two ways.
func (d *storeDomain) itemRecordOf(it storeItem) itemRecord {
	record := itemRecord{
		ItemID:           it.ItemID,
		Title:            it.Title,
		BodyRef:          it.BodyRef,
		State:            it.State,
		Rank:             it.Rank,
		DesignDoc:        it.DesignDoc,
		IntakeSource:     it.IntakeSource,
		Category:         it.Category,
		RoadmapMilestone: it.RoadmapMilestone,
	}
	for _, c := range d.criteria[it.ItemID] {
		record.Criteria = append(record.Criteria, criterion{
			CriterionID: c.CriterionID,
			Text:        c.Text,
			State:       c.State,
			ClaimClass:  c.ClaimClass,
			LiveCheck:   c.LiveCheck,
		})
	}
	for _, e := range d.edges[it.ItemID] {
		record.BlockedBy = append(record.BlockedBy, e.BlockedBy)
	}
	return record
}

// candidateStatusOf is one candidate row with the latest attempt the store holds for
// it. The store keeps no gate verdict, so LatestVerdict stays null here: a verdict lives
// only in the tick's record directory, and a null is that absence rather than a pass.
func (d *storeDomain) candidateStatusOf(c storeCandidate) candidateStatus {
	status := candidateStatus{Candidate: candidate{
		CandidateID: c.CandidateID,
		ItemID:      c.ItemID,
		BaseRef:     c.BaseRef,
		BaseSHA:     c.BaseSHA,
		HeadSHA:     c.HeadSHA,
		TreeSHA:     c.TreeSHA,
		State:       c.State,
		EnqueuedAt:  time.UnixMilli(c.EnqueuedMS).UTC().Format(time.RFC3339Nano),
	}}
	if rows := d.attempts[c.CandidateID]; len(rows) > 0 {
		last := rows[len(rows)-1]
		status.LatestAttempt = &attempt{
			AttemptID:   last.AttemptID,
			CandidateID: last.CandidateID,
			VerdictID:   last.VerdictID,
			Result:      last.Result,
			Reason:      last.Reason,
			TrunkBefore: last.TrunkBefore,
			TrunkAfter:  last.TrunkAfter,
		}
	}
	return status
}

// runRecordOf is one run row as the record shape.
func runRecordOf(run storeRun) runRecord {
	return runRecord{
		RunID:        run.RunID,
		ItemID:       run.ItemID,
		LaneID:       run.LaneID,
		Backend:      run.Backend,
		Seat:         run.Seat,
		Workflow:     run.Workflow,
		Node:         run.Node,
		State:        run.State,
		ExitCode:     run.ExitCode,
		StartedAt:    time.UnixMilli(run.StartedAtMS).UTC().Format(time.RFC3339Nano),
		FinishedAt:   time.UnixMilli(run.FinishedAtMS).UTC().Format(time.RFC3339Nano),
		ArtifactRefs: []artifactRef{},
	}
}

// assembleStoreBoard assembles the board from the store's own rows: every item with its
// criteria and edges, every candidate with its latest attempt, and every run. The three
// lists are empty rather than null for a store that holds none, so a caller can iterate
// them without special-casing an absence.
//
// The items are ordered by rankOrdered, the same rule `assembleBoard` (the record stream's
// assembly) and `serve.go`'s snapshot use, and the same one the drain's planner decides
// in. The store hands the rows over in id order, so without this cut the CLI's board report
// and the board itself would be two orderings of one queue: `tillr view status` answered
// `item-seed-01, 02, 04, 06, 08` for a store whose rank order is `04, 08, 02, 01, 06`.
func (v view) assembleStoreBoard() (boardAssembly, error) {
	board := boardAssembly{
		items:      []itemRecord{},
		candidates: []candidateStatus{},
		runs:       []runRecord{},
	}
	if v.domain == nil {
		return board, nil
	}
	baseRuns := v.domain.reconciledRuns()
	runs := baseRuns
	if live := liveRuns(v.domain.lanes, baseRuns, v.domain.allocations); len(live) > 0 {
		runs = append(append([]storeRun{}, baseRuns...), live...)
	}
	runsByItem := map[string][]storeRun{}
	for _, run := range runs {
		runsByItem[run.ItemID] = append(runsByItem[run.ItemID], run)
		board.runs = append(board.runs, runRecordOf(run))
	}
	for _, it := range v.domain.items {
		rec := v.domain.itemRecordOf(it)
		if activeRun(runsByItem[it.ItemID]) != nil {
			rec.State = "working"
		}
		board.items = append(board.items, rec)
	}
	for _, c := range v.domain.candidates {
		board.candidates = append(board.candidates, v.domain.candidateStatusOf(c))
	}
	board.items = rankOrdered(board.items)
	return board, nil
}

// assembleStoreSubject assembles the subject from the store's own rows. It computes
// presentation and never new state: every field is a row the write faces maintain, and a
// component the store does not hold — a gate verdict, which lives only in the tick's
// record directory — stays null rather than being reconstructed from a neighbour.
func (v view) assembleStoreSubject(itemID string, source vantage.QuestionSource) (subjectAssembly, error) {
	var assembly subjectAssembly
	if v.domain == nil {
		return assembly, nil
	}
	it, found := v.domain.item(itemID)
	if !found {
		return assembly, nil
	}
	record := v.domain.itemRecordOf(it)
	record.Place = itemPlaces(v.domain.items)[it.ItemID]
	assembly.item = &record

	lanes := map[string]bool{}
	for _, d := range v.domain.dispatches {
		if d.ItemID == itemID && d.LaneID != "" {
			lanes[d.LaneID] = true
		}
	}
	for _, c := range v.domain.candidates {
		if c.ItemID == itemID {
			assembly.candidates = append(assembly.candidates, v.domain.candidateStatusOf(c))
		}
	}
	for _, run := range v.domain.reconciledRuns() {
		if run.ItemID != itemID && !lanes[run.LaneID] {
			continue
		}
		assembly.runs = append(assembly.runs, runRecordOf(run))
	}

	if record.DesignDoc != "" {
		answer := readQuestions(source, record.DesignDoc)
		record.Questions = answer.Questions
		record.QuestionsSource = record.DesignDoc
		record.QuestionsState = answer.State
		assembly.questions = answer.Questions
		assembly.questionsSource = record.DesignDoc
		assembly.questionsState = answer.State
	}
	return assembly, nil
}

// decorateQuestionRollups adds each companion task's open questions and each design item's
// roll-up to the item records a status report carries.
func (d *storeDomain) decorateQuestionRollups(source vantage.QuestionSource, records ...*itemRecord) {
	if d == nil {
		return
	}
	for _, rec := range records {
		if rec != nil && rec.DesignDoc != "" && len(d.noticesByDoc[rec.DesignDoc]) > 0 {
			rec.DependencyNotices = d.noticesByDoc[rec.DesignDoc]
		}
	}
	if len(d.waits) == 0 {
		return
	}
	rollups := buildQuestionRollups(d.items, d.waits, source)
	for _, rec := range records {
		if rec == nil {
			continue
		}
		if qs := rollups.tasks[rec.ItemID]; len(qs) > 0 {
			rec.QuestionRefs = qs
		}
		if strings.HasPrefix(rec.ItemID, "item-design-") {
			if roll, ok := rollups.designs[rec.DesignDoc]; ok && roll.Partly() {
				rec.Rollup = &roll
			}
		}
	}
}

func (d *storeDomain) noOrderedWork(counts *boardCounts, items []itemRecord) *noOrderedWorkStatus {
	if d == nil || counts == nil {
		return nil
	}
	if counts.Dispatchable > 0 || counts.RunsLive > 0 || counts.ByState["working"] > 0 || counts.ByState["in_queue"] > 0 {
		return nil
	}
	byID := make(map[string]storeItem, len(d.items))
	for _, it := range d.items {
		byID[it.ItemID] = it
	}
	blockingItems := map[string]bool{}
	linkSet := map[string]bool{}
	var blockers []noOrderedWorkBlocker
	for _, it := range items {
		st := byID[it.ItemID]
		if st.Finished || it.State == "landed" || it.State == "closed" || it.State == "resolved-elsewhere" {
			continue
		}
		if len(it.QuestionRefs) > 0 {
			blockingItems[it.ItemID] = true
			for _, q := range it.QuestionRefs {
				if q.Ref != "" {
					linkSet[q.Ref] = true
				}
				blockers = append(blockers, noOrderedWorkBlocker{
					ItemID:    it.ItemID,
					Kind:      "open-question",
					Ref:       q.Ref,
					Title:     q.Title,
					Reason:    q.Reason,
					Mover:     "owner; answer " + q.Ref,
					DesignDoc: it.DesignDoc,
				})
			}
			continue
		}
		if waits := d.waits[it.ItemID]; len(waits) > 0 {
			blockingItems[it.ItemID] = true
			for _, w := range waits {
				ref := w.canonical()
				if ref != "" {
					linkSet[ref] = true
				}
				blockers = append(blockers, noOrderedWorkBlocker{
					ItemID:    it.ItemID,
					Kind:      "open-question",
					Ref:       ref,
					Title:     w.QuotedQuestion,
					Reason:    w.Reason,
					Mover:     "owner; answer " + ref,
					DesignDoc: it.DesignDoc,
				})
			}
			continue
		}
		if st.Waiter == "owner" || (it.State == "blocked" && (strings.HasPrefix(st.WaitingReason, "obstacle-owner:") || strings.HasPrefix(st.WaitingReason, "obstacle-access:") || strings.HasPrefix(st.WaitingReason, "icebox"))) {
			blockingItems[it.ItemID] = true
			mover := "owner"
			if st.WaitingReason != "" {
				mover = "owner; " + st.WaitingReason
			}
			blockers = append(blockers, noOrderedWorkBlocker{
				ItemID:    it.ItemID,
				Kind:      "owner-hold",
				Reason:    st.WaitingReason,
				Mover:     mover,
				DesignDoc: it.DesignDoc,
			})
		}
	}
	links := make([]string, 0, len(linkSet))
	for ref := range linkSet {
		links = append(links, ref)
	}
	sort.Strings(links)
	sort.Slice(blockers, func(i, j int) bool {
		if blockers[i].ItemID != blockers[j].ItemID {
			return blockers[i].ItemID < blockers[j].ItemID
		}
		if blockers[i].Kind != blockers[j].Kind {
			return blockers[i].Kind < blockers[j].Kind
		}
		return blockers[i].Ref < blockers[j].Ref
	})
	n := len(blockingItems)
	summary := "no ordered work remains: queue is idle"
	if n == 1 {
		summary = "no ordered work: 1 entry waits on your rulings"
	} else if n > 1 {
		summary = fmt.Sprintf("no ordered work: %d entries wait on your rulings", n)
	}
	return &noOrderedWorkStatus{
		Idle:              true,
		Summary:           summary,
		BlockingEntries:   n,
		OpenQuestionLinks: links,
		Blockers:          blockers,
	}
}
