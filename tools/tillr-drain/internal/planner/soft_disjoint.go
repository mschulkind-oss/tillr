package planner

import (
	"iter"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/dispatchorder"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/pathclaims"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
)

// Where a touch-set came from, in precedence order: the first source that names a file wins.
const (
	TouchSourceCandidate  = "candidate"
	TouchSourceWriteScope = "write-scope"
	TouchSourceDelivery   = "delivery"
	TouchSourceStatic     = "static"
	TouchSourceRequest    = "request"
	// TouchSourceUnknown marks an item no source names a file for. It is not disjoint work.
	TouchSourceUnknown = "unknown"
)

// How far a touch-set can be trusted.
const (
	TouchConfidenceCommitted = "committed"
	TouchConfidenceDeclared  = "declared"
	TouchConfidenceInferred  = "inferred"
	TouchConfidenceNone      = "none"
)

// AntiCollision records what the soft disjoint preference saw when a dispatch was chosen
// (D-FP1). It is present only when there was other work to compare with. It explains a
// dispatch and never holds one.
type AntiCollision struct {
	// Source and Confidence describe the dispatched item's own touch-set.
	Source     string `json:"source"`
	Confidence string `json:"confidence"`
	// Contended names the overlap when no disjoint peer existed and the item was
	// dispatched anyway, in queue order.
	Contended *TouchOverlap `json:"contended,omitempty"`
	// Skipped names the earlier queue item this one was preferred to, and its overlap.
	// That item stays queued.
	Skipped *TouchOverlap `json:"skipped,omitempty"`
}

// TouchOverlap is one item's overlap with the work that already holds some of its files.
type TouchOverlap struct {
	ItemID string   `json:"item_id"`
	Holder string   `json:"holder"`
	Paths  []string `json:"paths"`
}

// touchSet is one item's predicted conflict set: its normalized paths without the derived
// ones. Known separates an empty conflict set (only derived files) from no prediction.
type touchSet struct {
	paths              []string
	source, confidence string
}

func (t touchSet) known() bool { return t.source != TouchSourceUnknown }

// softDisjoint chooses among ready peers of one priority class in one planning pass.
type softDisjoint struct {
	p       *planner
	items   []ItemRow
	works   map[string]*PendingWork
	pre     *passPreloaded
	derived pathclaims.DerivedPaths
	// peer items may be passed over and may pass others; hard items may do neither.
	peer, hard []bool
	sets       map[string]touchSet
	// holders maps a path to the running or already planned item that claims it.
	holders map[string]string
	// skipped is the overlap of the item the current one was preferred to.
	skipped *TouchOverlap
	moved   bool
}

func (p *planner) newSoftDisjoint(items []ItemRow, edges map[string][]itemEdge, faults map[string]runhistory.ItemFault, works map[string]*PendingWork, pre *passPreloaded) *softDisjoint {
	d := p.Tick.DerivedPaths
	s := &softDisjoint{
		p: p, items: items, works: works, pre: pre,
		derived: pathclaims.NewDerivedPaths(d.PlannerRevision, d.LanderRevision, d.Patterns),
		peer:    make([]bool, len(items)), hard: make([]bool, len(items)),
		sets: map[string]touchSet{}, holders: map[string]string{},
	}
	if p.Root == "" {
		return s // no repository to read claims from: plain queue order
	}
	blocks := map[string]bool{}
	for _, it := range items {
		if p.finished(it.State) {
			continue
		}
		for _, e := range edges[it.ItemID] {
			if e.Kind == item.EdgeKindBlockedBy {
				blocks[e.Target] = true
			}
		}
		if target, ok := strings.CutPrefix(p.waits[it.ItemID].Waiter, "item:"); ok {
			blocks[target] = true
		}
	}
	for i, it := range items {
		work := works[it.ItemID]
		if work != nil && !work.Done {
			if len(p.OwnPaths[it.ItemID]) > 0 || p.movingWork(it.ItemID, work, p.waits[it.ItemID].Waiter != "") {
				s.claim(it, work.Decision)
			}
			continue
		}
		if !s.startable(it, edges[it.ItemID], faults) {
			continue
		}
		ending := p.returnedEnding(it.ItemID)
		s.hard[i] = it.Express || it.Exclusive || it.TrunkRepair || blocks[it.ItemID] ||
			dispatchClass(it) != dispatchorder.ClassOrdinary ||
			(ending != nil && ending.Cause == runhistory.RefusalConflict)
		s.peer[i] = !s.hard[i]
	}
	return s
}

// startable answers whether an item with no pending work could start this pass, from the
// holds that are already in memory. An item held for another reason is decided in place.
func (s *softDisjoint) startable(it ItemRow, edges []itemEdge, faults map[string]runhistory.ItemFault) bool {
	p := s.p
	_, faulted := faults[it.ItemID]
	_, waiting := p.waits[it.ItemID]
	_, obstructed := p.ObstacleHolds[it.ItemID]
	return it.State == lifecycleFor(p.rules(), it.Kind).Ready && p.Tick.PlansItem(it.ItemID, nil) &&
		!faulted && !waiting && !obstructed && it.OwnerOwed == nil && p.Tick.LoopHolds[it.ItemID] == "" &&
		!p.notDue(it) && !p.dependencyBlocked(edges) && p.heldByDispatchScope(it) == ""
}

// order yields every item once with its queue index. It is the queue's own order until the
// next ready peer overlaps running or already planned work; then the first peer known to be
// disjoint goes ahead of it. With no such peer the overlapping item goes, so the preference
// costs no dispatch. note must see each decision before the next item is asked for.
func (s *softDisjoint) order() iter.Seq2[int, ItemRow] {
	return func(yield func(int, ItemRow) bool) {
		done := make([]bool, len(s.items))
		for head := 0; head < len(s.items); {
			if done[head] {
				head++
				continue
			}
			pick := head
			s.skipped = nil
			if overlap := s.overlap(head); overlap != nil {
				if pick = s.disjointAfter(head, done); pick != head {
					s.moved = true
					if s.peer[pick] {
						s.skipped = overlap
					}
				}
			}
			done[pick] = true
			if !yield(pick, s.items[pick]) {
				return
			}
		}
	}
}

// inQueueOrder puts decisions back in queue order: the preference changes who takes a slot,
// not the order the plan reports. decided holds each decision's queue index.
func (s *softDisjoint) inQueueOrder(decisions []record.Envelope, decided []int) []record.Envelope {
	if !s.moved {
		return decisions
	}
	byIndex := make([]int, len(decided))
	for i := range byIndex {
		byIndex[i] = i
	}
	slices.SortFunc(byIndex, func(a, b int) int { return decided[a] - decided[b] })
	out := make([]record.Envelope, len(decisions))
	for i, from := range byIndex {
		out[i] = decisions[from]
	}
	return out
}

// disjointAfter answers the first peer after head known to be disjoint, or head when there
// is none before the next hard item. An undecided item that is not a peer (running work, a
// blocked item) goes before a peer that would pass it: only peers are passed over.
func (s *softDisjoint) disjointAfter(head int, done []bool) int {
	between := -1
	for i := head + 1; i < len(s.items) && !s.hard[i]; i++ {
		switch {
		case done[i]:
		case !s.peer[i]:
			if between < 0 {
				between = i
			}
		case s.touchSet(s.items[i]).known() && s.overlap(i) == nil:
			if between >= 0 {
				return between
			}
			return i
		}
	}
	return head
}

// overlap answers what peer i shares with running and already planned work, nil for none.
func (s *softDisjoint) overlap(i int) *TouchOverlap {
	if !s.peer[i] || len(s.holders) == 0 {
		return nil
	}
	return s.overlapOf(s.items[i].ItemID, s.touchSet(s.items[i]))
}

func (s *softDisjoint) overlapOf(id string, set touchSet) *TouchOverlap {
	var out *TouchOverlap
	for _, path := range set.paths {
		holder := s.holders[path]
		if holder == "" || holder == id {
			continue
		}
		if out == nil {
			out = &TouchOverlap{ItemID: id, Holder: holder}
		}
		if holder == out.Holder {
			out.Paths = append(out.Paths, path)
		}
	}
	return out
}

// note records a planned dispatch's claim for the rest of the pass and, for a peer, what
// the preference saw.
func (s *softDisjoint) note(i int, decision *Decision) {
	if s.p.Root == "" || !policyPkg.IsDispatchAction(decision.Action) {
		return
	}
	it := s.items[i]
	if s.peer[i] && len(s.holders) > 0 {
		set := s.touchSet(it)
		decision.AntiCollision = &AntiCollision{
			Source: set.source, Confidence: set.confidence,
			Contended: s.overlapOf(it.ItemID, set), Skipped: s.skipped,
		}
	}
	s.claim(it, *decision)
}

func (s *softDisjoint) claim(it ItemRow, d Decision) {
	for _, path := range s.predict(it, d).paths {
		if s.holders[path] == "" {
			s.holders[path] = it.ItemID
		}
	}
}

// touchSet is the prediction for an item that has no decision yet.
func (s *softDisjoint) touchSet(it ItemRow) touchSet {
	set, ok := s.sets[it.ItemID]
	if !ok {
		d := Decision{}
		if s.pre != nil {
			if w := s.pre.workflows[it.ItemID]; w.err == nil {
				d = firstWriteNode(w.w)
			}
		}
		set = s.predict(it, d)
		s.sets[it.ItemID] = set
	}
	return set
}

// firstWriteNode answers a decision at the workflow's first writing stage, which carries
// the write scope and the seat an unstarted item's edit will run under.
func firstWriteNode(w *flowgraph.Workflow) Decision {
	if w != nil {
		for i, stage := range w.Stages {
			if stage.Access == "write" {
				return Decision{Workflow: w, NodeIndex: i}
			}
		}
	}
	return Decision{}
}

// predict derives an item's conflict set from the first source that names a file.
func (s *softDisjoint) predict(it ItemRow, d Decision) touchSet {
	p := s.p
	set := func(paths []string, source, confidence string) touchSet {
		return touchSet{paths: s.derived.Remove(paths), source: source, confidence: confidence}
	}
	if p.committedBase[it.ItemID] && len(p.OwnPaths[it.ItemID]) > 0 {
		return set(p.OwnPaths[it.ItemID], TouchSourceCandidate, TouchConfidenceCommitted)
	}
	var scope []string
	for _, node := range ParallelNodes(d) {
		if w := node.Workflow; w != nil && node.NodeIndex >= 0 && node.NodeIndex < len(w.Stages) && w.Stages[node.NodeIndex].Access == "write" {
			scope = append(scope, w.Stages[node.NodeIndex].WriteScope.Paths...)
		}
	}
	if len(scope) > 0 {
		if paths := pathclaims.DeclaredPaths(p.Root, pathclaims.Declared{NodeScope: scope}); len(paths) > 0 {
			return set(paths, TouchSourceWriteScope, TouchConfidenceDeclared)
		}
	}
	if paths := p.declaredClaims(it, Decision{}); len(paths) > 0 {
		return set(paths, TouchSourceDelivery, TouchConfidenceDeclared)
	}
	if paths := p.staticClaims(it, d); len(paths) > 0 {
		return set(paths, TouchSourceStatic, TouchConfidenceDeclared)
	}
	if paths := pathclaims.DeclaredPaths(p.Root, pathclaims.Declared{NodeScope: s.requestFiles(it)}); len(paths) > 0 {
		return set(paths, TouchSourceRequest, TouchConfidenceInferred)
	}
	return touchSet{source: TouchSourceUnknown, confidence: TouchConfidenceNone}
}

// requestFiles answers the concrete files an item's fence names or, when the fence names
// none, the ones its title and request words name. A directory or glob names no file. A bare
// file name in prose says nothing about its directory, so it is left out rather than guessed.
func (s *softDisjoint) requestFiles(it ItemRow) []string {
	files := []string{}
	add := func(raw string) {
		if file, ok := normalizeConcreteFilePath(raw); ok && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	for _, allowed := range it.Allowed {
		add(allowed)
	}
	if len(files) > 0 {
		return files
	}
	for _, word := range strings.Fields(it.Title + "\n" + s.p.FiledRequestWords[it.ItemID]) {
		word = strings.TrimRight(strings.TrimLeft(word, "`'\"([{<"), "`'\")]}>,;:!?.")
		if strings.Contains(word, "/") && !strings.Contains(word, "://") && !strings.Contains(word, "@") {
			add(word)
		}
	}
	return files
}
