package depgraph

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/vantage"
)

// ItemWaitGraph is a read-only snapshot. BlockedBy contains only unsatisfied
// blocking edges; callers resolve edge satisfaction and omit history edges.
// RequiredParts contains the current required (not optional or replaced) parts.
// A key in RequiredParts identifies a split parent, even if it has no such parts.
type ItemWaitGraph struct {
	Items         map[string]WaitItem
	BlockedBy     map[string][]string
	RequiredParts map[string][]string
}

type WaitItem struct {
	State            string
	HoldReason       string
	Mover            string
	BuildReady       bool // Positive classification from the caller, not inferred from State.
	SplitPartSettled bool // For outcomes other than landed that satisfy a required-part wait.
}

type RootBlocker struct {
	ItemID    string
	Path      []string
	Item      WaitItem
	Missing   bool
	SplitLeaf bool
}

// BlockerCycle reports a mutually blocking group (or a self-loop). Path reaches
// the group from the requested item; Members lists the group in item ID order.
type BlockerCycle struct {
	Members []string
	Path    []string
}

type BlockerProjection struct {
	Roots                 []RootBlocker
	ActionableSplitLeaves []RootBlocker
	Cycles                []BlockerCycle
}

// ProjectBlockers finds the root blockers of start. Roots are sorted by item ID
// and use the shortest path, with ties broken lexicographically by item ID.
// A held split leaf stays in Roots with its reason and mover, outside the build subset.
func ProjectBlockers(graph ItemWaitGraph, start string) BlockerProjection {
	parts := make(map[string]bool)
	for _, ids := range graph.RequiredParts {
		for _, id := range ids {
			parts[id] = true
		}
	}

	// In a BFS with sorted successors, the first path to each item is already
	// the lexicographically earliest shortest path. Store predecessors until needed.
	queue := []string{start}
	parent := map[string]string{start: start}
	successors := make(map[string][]string)
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		next := blockerSuccessors(graph, id)
		successors[id] = next
		for _, target := range next {
			if _, seen := parent[target]; !seen {
				parent[target] = id
				queue = append(queue, target)
			}
		}
	}
	pathTo := func(id string) []string {
		p := []string{id}
		for id != start {
			id = parent[id]
			p = append(p, id)
		}
		slices.Reverse(p)
		return p
	}

	var result BlockerProjection
	for _, id := range slices.Sorted(maps.Keys(successors)) {
		if id == start || len(successors[id]) != 0 {
			continue
		}
		it, exists := graph.Items[id]
		_, split := graph.RequiredParts[id]
		if exists && split && !drainmodel.IsStaticTerminalState(it.State) {
			continue // An open split parent is not a substitute for its parts.
		}
		root := RootBlocker{ItemID: id, Path: pathTo(id), Item: it, Missing: !exists, SplitLeaf: exists && parts[id] && !split}
		result.Roots = append(result.Roots, root)
		if root.SplitLeaf && it.BuildReady && it.HoldReason == "" && !it.SplitPartSettled && !drainmodel.IsStaticTerminalState(it.State) {
			result.ActionableSplitLeaves = append(result.ActionableSplitLeaves, root)
		}
	}
	result.Cycles = blockerCycles(queue, successors, pathTo)
	return result
}

func blockerSuccessors(graph ItemWaitGraph, id string) []string {
	if it, exists := graph.Items[id]; !exists || drainmodel.IsStaticTerminalState(it.State) {
		return nil // Missing and terminal blockers cannot be moved by stale outgoing edges.
	}
	next := slices.Clone(graph.BlockedBy[id])
	for _, part := range graph.RequiredParts[id] {
		it := graph.Items[part]
		if !it.SplitPartSettled && it.State != drainmodel.StateLanded {
			next = append(next, part)
		}
	}
	slices.Sort(next)
	return slices.Compact(next)
}

// blockerCycles uses Tarjan's algorithm to report each cyclic component once.
// bfs is in shortest-path order, with lexicographic ties.
func blockerCycles(bfs []string, successors map[string][]string, pathTo func(string) []string) []BlockerCycle {
	rank := make(map[string]int, len(bfs))
	for i, id := range bfs {
		rank[id] = i
	}
	index := make(map[string]int)
	low := make(map[string]int)
	onStack := make(map[string]bool)
	var stack []string
	var cycles []BlockerCycle
	var visit func(string)
	visit = func(id string) {
		index[id] = len(index)
		low[id] = index[id]
		stack = append(stack, id)
		onStack[id] = true
		for _, target := range successors[id] {
			if _, seen := index[target]; !seen {
				visit(target)
				low[id] = min(low[id], low[target])
			} else if onStack[target] {
				low[id] = min(low[id], index[target])
			}
		}
		if low[id] != index[id] {
			return
		}
		var members []string
		entry := id
		for {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[top] = false
			members = append(members, top)
			if rank[top] < rank[entry] {
				entry = top
			}
			if top == id {
				break
			}
		}
		if len(members) > 1 || slices.Contains(successors[id], id) {
			slices.Sort(members)
			cycles = append(cycles, BlockerCycle{Members: members, Path: pathTo(entry)})
		}
	}
	visit(bfs[0]) // Every item in bfs is reachable from its first item.
	slices.SortFunc(cycles, func(a, b BlockerCycle) int { return cmp.Compare(a.Members[0], b.Members[0]) })
	return cycles
}

// IndexSource is the read-only document/question index surface required by depgraph.
// vantage.VantageIndex implements IndexSource directly.
type IndexSource interface {
	Questions(path string) ([]vantage.Question, error)
	DependsOn(path string) ([]vantage.Dependency, error)
	StageRole(path string) (string, error)
	ResolveFragment(root, target, fragment string) (vantage.FragmentResolution, error)
}

// QuestionRefInput identifies one question wait reference (typically from item_question_waits).
type QuestionRefInput struct {
	DocPath    string
	QuestionID string
}

// Result is the dependency-graph evaluation for a question, document, or set of refs.
// An empty Reason means no question or dependency hold applies.
type Result struct {
	Reason        string
	QuestionID    string
	QuestionRefs  []string
	SourceDoc     string
	MissingTarget string
	TargetChain   []string
	ExternalNames []string
	CyclePath     []string
	Why           string
	Mover         string
}

// DeferredDetail returns a compact, deterministic summary suitable for Decision.DeferredBy
// so decision IDs distinguish distinct blocker chains, cycles, and missing targets.
func (r Result) DeferredDetail() string {
	switch r.Reason {
	case drainmodel.ReasonDependencyCycle:
		return strings.Join(r.CyclePath, " -> ")
	case drainmodel.ReasonDependencyTargetMissing:
		if r.SourceDoc != "" && r.MissingTarget != "" {
			return r.SourceDoc + " -> " + r.MissingTarget
		}
		return r.MissingTarget
	case drainmodel.ReasonQuestionBlocked:
		parts := append([]string(nil), r.TargetChain...)
		for _, ext := range r.ExternalNames {
			parts = append(parts, "external:"+ext)
		}
		return strings.Join(parts, " -> ")
	case drainmodel.ReasonQuestionBlockedExternal:
		return strings.Join(r.ExternalNames, ", ")
	default:
		return ""
	}
}

// SourceFromQuestionSource returns an IndexSource backed by src's loaded VantageIndex
// when available, falling back to a QuestionSource adapter for test stubs.
func SourceFromQuestionSource(src vantage.QuestionSource) IndexSource {
	if src == nil {
		return nil
	}
	if loaded, ok := src.(interface {
		LoadedIndex() (vantage.VantageIndex, bool)
	}); ok {
		if idx, ok := loaded.LoadedIndex(); ok && idx.Err() == nil {
			return idx
		}
	}
	return &questionSourceAdapter{src: src}
}

type questionSourceAdapter struct {
	src vantage.QuestionSource
}

func (a *questionSourceAdapter) Questions(p string) ([]vantage.Question, error) {
	doc, err := a.src.Document(p)
	if err != nil {
		return nil, err
	}
	return doc.Questions, nil
}

func (a *questionSourceAdapter) DependsOn(p string) ([]vantage.Dependency, error) {
	if depSrc, ok := a.src.(interface {
		DependsOn(string) ([]vantage.Dependency, error)
	}); ok {
		return depSrc.DependsOn(p)
	}
	return nil, nil
}

func (a *questionSourceAdapter) StageRole(p string) (string, error) {
	if roleSrc, ok := a.src.(interface {
		StageRole(string) (string, error)
	}); ok {
		return roleSrc.StageRole(p)
	}
	return "", nil
}

func (a *questionSourceAdapter) ResolveFragment(root, target, fragment string) (vantage.FragmentResolution, error) {
	if resSrc, ok := a.src.(interface {
		ResolveFragment(string, string, string) (vantage.FragmentResolution, error)
	}); ok {
		return resSrc.ResolveFragment(root, target, fragment)
	}
	frag := strings.TrimSpace(fragment)
	targetKey := cleanDoc(root, target)
	if targetKey == "" {
		return vantage.FragmentResolution{Kind: vantage.FragmentMissingDocument, Fragment: frag}, nil
	}
	doc, err := a.src.Document(targetKey)
	if err != nil {
		return vantage.FragmentResolution{}, err
	}
	if !doc.Present {
		if root == "" {
			return vantage.FragmentResolution{Kind: vantage.FragmentMissingDocument, Target: targetKey, Fragment: frag}, nil
		}
		diskPath := filepath.Join(root, filepath.FromSlash(targetKey))
		if _, statErr := os.Stat(diskPath); statErr != nil {
			return vantage.FragmentResolution{Kind: vantage.FragmentMissingDocument, Target: targetKey, Fragment: frag}, nil
		}
	}
	if frag == "" {
		return vantage.FragmentResolution{Kind: vantage.FragmentWholeDocument, Target: targetKey}, nil
	}
	for _, q := range doc.Questions {
		if strings.EqualFold(q.ID, frag) {
			if q.State == vantage.QuestionAnswered {
				return vantage.FragmentResolution{Kind: vantage.FragmentSettled, Target: targetKey, Fragment: frag, Question: q}, nil
			}
			return vantage.FragmentResolution{Kind: vantage.FragmentActiveQuestion, Target: targetKey, Fragment: frag, Question: q}, nil
		}
	}
	for _, id := range doc.LedgerIDs {
		if strings.EqualFold(id, frag) {
			return vantage.FragmentResolution{Kind: vantage.FragmentSettled, Target: targetKey, Fragment: frag}, nil
		}
	}
	for _, id := range doc.AnchorIDs {
		if strings.EqualFold(id, frag) {
			return vantage.FragmentResolution{Kind: vantage.FragmentSettled, Target: targetKey, Fragment: frag}, nil
		}
	}
	return vantage.FragmentResolution{Kind: vantage.FragmentMissingFragment, Target: targetKey, Fragment: frag}, nil
}

// Resolver evaluates question blockers, transitive target chains, cycles, and missing targets.
type Resolver struct {
	root string
	src  IndexSource
}

// NewResolver constructs a Resolver rooted at root using src.
func NewResolver(root string, src IndexSource) *Resolver {
	return &Resolver{root: root, src: src}
}

type nodeOutcome struct {
	cyclePath     []string
	missingSource string
	missingTarget string
	targetChain   []string
	targetTitles  map[string]string
	externalNames []string
}

type dfsState struct {
	color        map[string]int
	memo         map[string]nodeOutcome
	stackKeys    []string
	stackDisplay []string
}

func newDFSState() *dfsState {
	return &dfsState{
		color: make(map[string]int),
		memo:  make(map[string]nodeOutcome),
	}
}

// EvaluateQuestion resolves a single question (including its transitive blockedOn chain).
func (r *Resolver) EvaluateQuestion(doc string, q vantage.Question) (Result, error) {
	if q.State == vantage.QuestionAnswered {
		return Result{}, nil
	}
	docKey := cleanDoc(r.root, doc)
	if q.SourceDoc != "" {
		docKey = cleanDoc(r.root, q.SourceDoc)
	}
	dfs := newDFSState()
	out, err := r.visitQuestion(dfs, docKey, q)
	if err != nil {
		return Result{}, err
	}
	return outcomeToResult(docKey, q, out), nil
}

// EvaluateDocument evaluates a document's depends-on references and unanswered own questions.
// Precedence: cycle > missing target > blocked/open question.
func (r *Resolver) EvaluateDocument(doc string, excludeQuestionIDs []string) (Result, error) {
	if r == nil || r.src == nil || doc == "" {
		return Result{}, nil
	}
	docKey := cleanDoc(r.root, doc)
	dfs := newDFSState()

	var firstMissing *Result
	var depQuestions []vantage.Question

	deps, err := r.src.DependsOn(docKey)
	if err != nil {
		return Result{}, err
	}
	for _, dep := range deps {
		targetDoc := cleanDoc(r.root, dep.Target)
		if targetDoc == "" || targetDoc == "." {
			targetDoc = docKey
		}
		res, err := r.src.ResolveFragment(r.root, targetDoc, dep.Fragment)
		if err != nil {
			return Result{}, err
		}
		switch res.Kind {
		case vantage.FragmentMissingDocument, vantage.FragmentMissingFragment:
			if firstMissing == nil {
				missing := formatRef(targetDoc, dep.Fragment)
				firstMissing = &Result{
					Reason:        drainmodel.ReasonDependencyTargetMissing,
					SourceDoc:     docKey,
					MissingTarget: missing,
					Why:           fmt.Sprintf("%s references missing %s", docKey, missing),
					Mover:         fmt.Sprintf("designer; fix broken reference in %s", docKey),
				}
			}
		case vantage.FragmentActiveQuestion:
			q := res.Question
			q.SourceDoc = res.Target
			depQuestions = append(depQuestions, q)
		}
	}

	own, err := r.src.Questions(docKey)
	if err != nil {
		return Result{}, err
	}
	var candidates []vantage.Question
	for _, q := range own {
		if q.State == vantage.QuestionAnswered || slices.Contains(excludeQuestionIDs, q.ID) {
			continue
		}
		q.SourceDoc = docKey
		candidates = append(candidates, q)
	}
	candidates = append(candidates, depQuestions...)

	var firstBlockedOrOpen *Result
	for _, q := range candidates {
		qDoc := q.SourceDoc
		if qDoc == "" {
			qDoc = docKey
		}
		out, err := r.visitQuestion(dfs, qDoc, q)
		if err != nil {
			return Result{}, err
		}
		res := outcomeToResult(qDoc, q, out)
		if res.Reason == drainmodel.ReasonDependencyCycle {
			return res, nil
		}
		if res.Reason == drainmodel.ReasonDependencyTargetMissing {
			if firstMissing == nil {
				copyRes := res
				firstMissing = &copyRes
			}
			continue
		}
		if res.Reason != "" && firstBlockedOrOpen == nil {
			copyRes := res
			firstBlockedOrOpen = &copyRes
		}
	}

	if firstMissing != nil {
		return *firstMissing, nil
	}
	if firstBlockedOrOpen != nil {
		return *firstBlockedOrOpen, nil
	}
	return Result{}, nil
}

// EvaluateRefs evaluates a list of recorded question references (e.g. item_question_waits).
// Answered/settled refs are ignored; missing refs are skipped here so the caller can
// distinguish question-removed vs awaiting-replan as appropriate.
func (r *Resolver) EvaluateRefs(refs []QuestionRefInput) (Result, error) {
	if r == nil || r.src == nil || len(refs) == 0 {
		return Result{}, nil
	}
	dfs := newDFSState()
	var firstMissing *Result
	var firstBlocked *Result
	var openRefs []string
	var firstOpenQ *vantage.Question
	var firstOpenDoc string

	for _, ref := range refs {
		if ref.QuestionID == "" {
			continue
		}
		docKey := cleanDoc(r.root, ref.DocPath)
		qs, err := r.src.Questions(docKey)
		if err != nil {
			return Result{}, err
		}
		var found *vantage.Question
		for i := range qs {
			if strings.EqualFold(qs[i].ID, ref.QuestionID) {
				found = &qs[i]
				break
			}
		}
		if found == nil || found.State == vantage.QuestionAnswered {
			continue
		}
		out, err := r.visitQuestion(dfs, docKey, *found)
		if err != nil {
			return Result{}, err
		}
		res := outcomeToResult(docKey, *found, out)
		switch res.Reason {
		case drainmodel.ReasonDependencyCycle:
			return res, nil
		case drainmodel.ReasonDependencyTargetMissing:
			if firstMissing == nil {
				copyRes := res
				firstMissing = &copyRes
			}
		case drainmodel.ReasonQuestionBlocked, drainmodel.ReasonQuestionBlockedExternal:
			if firstBlocked == nil {
				copyRes := res
				firstBlocked = &copyRes
			}
		case drainmodel.ReasonQuestionOpen:
			openRefs = append(openRefs, formatRef(docKey, found.ID))
			if firstOpenQ == nil {
				qCopy := *found
				firstOpenQ = &qCopy
				firstOpenDoc = docKey
			}
		}
	}

	if firstMissing != nil {
		return *firstMissing, nil
	}
	if firstBlocked != nil {
		return *firstBlocked, nil
	}
	if firstOpenQ != nil {
		return Result{
			Reason:       drainmodel.ReasonQuestionOpen,
			QuestionID:   firstOpenQ.ID,
			QuestionRefs: openRefs,
			Why:          fmt.Sprintf("waits on %s (%q)", formatRef(firstOpenDoc, firstOpenQ.ID), strings.TrimSpace(firstOpenQ.Title)),
			Mover:        fmt.Sprintf("owner; answer %s", formatRef(firstOpenDoc, firstOpenQ.ID)),
		}, nil
	}
	return Result{}, nil
}

func (r *Resolver) visitQuestion(dfs *dfsState, doc string, q vantage.Question) (nodeOutcome, error) {
	docKey := cleanDoc(r.root, doc)
	key := canonicalKey(docKey, q.ID)
	display := formatRef(docKey, q.ID)

	if dfs.color[key] == 1 {
		idx := slices.Index(dfs.stackKeys, key)
		var cycle []string
		if idx >= 0 {
			cycle = append(cycle, dfs.stackDisplay[idx:]...)
		}
		cycle = append(cycle, display)
		return nodeOutcome{cyclePath: cycle}, nil
	}
	if dfs.color[key] == 2 {
		return dfs.memo[key], nil
	}

	dfs.color[key] = 1
	dfs.stackKeys = append(dfs.stackKeys, key)
	dfs.stackDisplay = append(dfs.stackDisplay, display)

	out := nodeOutcome{
		targetTitles: make(map[string]string),
	}

	for _, b := range q.BlockedOn {
		switch b.Kind {
		case vantage.BlockerKindExternal, vantage.BlockerKindUnknown:
			name := strings.TrimSpace(b.Display())
			if name != "" {
				out.externalNames = appendUnique(out.externalNames, name)
			}
		case vantage.BlockerKindTarget:
			targetDoc := cleanDoc(r.root, b.Target)
			if targetDoc == "" && strings.HasPrefix(strings.TrimSpace(b.Raw), "#") {
				targetDoc = docKey
			}
			res, err := r.src.ResolveFragment(r.root, targetDoc, b.Fragment)
			if err != nil {
				dfs.pop(key, out)
				return nodeOutcome{}, err
			}
			switch res.Kind {
			case vantage.FragmentMissingDocument, vantage.FragmentMissingFragment:
				out.missingSource = docKey
				out.missingTarget = formatRef(targetDoc, b.Fragment)
				if out.missingTarget == "" {
					out.missingTarget = strings.TrimSpace(b.Raw)
				}
				dfs.pop(key, out)
				return out, nil
			case vantage.FragmentSettled:
				// Satisfied under OQ-DDQ2 Option A; lifts this upstream blocker.
			case vantage.FragmentWholeDocument:
				role, err := r.src.StageRole(res.Target)
				if err != nil {
					dfs.pop(key, out)
					return nodeOutcome{}, err
				}
				tqs, err := r.src.Questions(res.Target)
				if err != nil {
					dfs.pop(key, out)
					return nodeOutcome{}, err
				}
				uq, hasUQ := vantage.FirstUnanswered(tqs)
				if (role == vantage.StageRoleReady || role == vantage.StageRoleBuilt || role == vantage.StageRoleDone) && !hasUQ {
					// Satisfied whole-document target.
					continue
				}
				if hasUQ {
					childRef := formatRef(res.Target, uq.ID)
					out.targetChain = appendUnique(out.targetChain, childRef)
					if uq.Title != "" {
						out.targetTitles[childRef] = strings.TrimSpace(uq.Title)
					}
					childOut, err := r.visitQuestion(dfs, res.Target, uq)
					if err != nil {
						dfs.pop(key, out)
						return nodeOutcome{}, err
					}
					if len(childOut.cyclePath) > 0 {
						out.cyclePath = childOut.cyclePath
						dfs.pop(key, out)
						return out, nil
					}
					if childOut.missingTarget != "" {
						out.missingSource = childOut.missingSource
						out.missingTarget = childOut.missingTarget
						dfs.pop(key, out)
						return out, nil
					}
					mergeOutcome(&out, childOut)
				} else {
					out.targetChain = appendUnique(out.targetChain, res.Target)
				}
			case vantage.FragmentActiveQuestion:
				childRef := formatRef(res.Target, res.Question.ID)
				out.targetChain = appendUnique(out.targetChain, childRef)
				if res.Question.Title != "" {
					out.targetTitles[childRef] = strings.TrimSpace(res.Question.Title)
				}
				childOut, err := r.visitQuestion(dfs, res.Target, res.Question)
				if err != nil {
					dfs.pop(key, out)
					return nodeOutcome{}, err
				}
				if len(childOut.cyclePath) > 0 {
					out.cyclePath = childOut.cyclePath
					dfs.pop(key, out)
					return out, nil
				}
				if childOut.missingTarget != "" {
					out.missingSource = childOut.missingSource
					out.missingTarget = childOut.missingTarget
					dfs.pop(key, out)
					return out, nil
				}
				mergeOutcome(&out, childOut)
			}
		}
	}

	dfs.pop(key, out)
	return out, nil
}

func (dfs *dfsState) pop(key string, out nodeOutcome) {
	dfs.stackKeys = dfs.stackKeys[:len(dfs.stackKeys)-1]
	dfs.stackDisplay = dfs.stackDisplay[:len(dfs.stackDisplay)-1]
	dfs.color[key] = 2
	dfs.memo[key] = out
}

func mergeOutcome(dst *nodeOutcome, child nodeOutcome) {
	for _, t := range child.targetChain {
		dst.targetChain = appendUnique(dst.targetChain, t)
	}
	for k, v := range child.targetTitles {
		if _, ok := dst.targetTitles[k]; !ok {
			dst.targetTitles[k] = v
		}
	}
	for _, ext := range child.externalNames {
		dst.externalNames = appendUnique(dst.externalNames, ext)
	}
}

func outcomeToResult(doc string, q vantage.Question, out nodeOutcome) Result {
	ref := formatRef(doc, q.ID)
	if len(out.cyclePath) > 0 {
		return Result{
			Reason:       drainmodel.ReasonDependencyCycle,
			QuestionID:   q.ID,
			QuestionRefs: []string{ref},
			CyclePath:    out.cyclePath,
			Why:          "cycle: " + strings.Join(out.cyclePath, " -> "),
			Mover:        "owner; break question dependency cycle",
		}
	}
	if out.missingTarget != "" {
		return Result{
			Reason:        drainmodel.ReasonDependencyTargetMissing,
			QuestionID:    q.ID,
			QuestionRefs:  []string{ref},
			SourceDoc:     out.missingSource,
			MissingTarget: out.missingTarget,
			Why:           fmt.Sprintf("%s references missing %s", out.missingSource, out.missingTarget),
			Mover:         fmt.Sprintf("designer; fix broken reference in %s", out.missingSource),
		}
	}
	if len(out.targetChain) > 0 {
		rootTarget := out.targetChain[len(out.targetChain)-1]
		var chainParts []string
		for _, t := range out.targetChain {
			if title := out.targetTitles[t]; title != "" {
				chainParts = append(chainParts, fmt.Sprintf("%s (%q)", t, title))
			} else {
				chainParts = append(chainParts, t)
			}
		}
		why := fmt.Sprintf("%s blocked on %s", ref, strings.Join(chainParts, " -> "))
		mover := fmt.Sprintf("owner; answer %s", rootTarget)
		if len(out.externalNames) > 0 {
			why += fmt.Sprintf(" -> external: %q", strings.Join(out.externalNames, ", "))
			mover = fmt.Sprintf("owner; satisfy %q and answer %s", out.externalNames[0], rootTarget)
		}
		return Result{
			Reason:        drainmodel.ReasonQuestionBlocked,
			QuestionID:    q.ID,
			QuestionRefs:  []string{ref},
			TargetChain:   out.targetChain,
			ExternalNames: out.externalNames,
			Why:           why,
			Mover:         mover,
		}
	}
	if len(out.externalNames) > 0 {
		firstExt := out.externalNames[0]
		return Result{
			Reason:        drainmodel.ReasonQuestionBlockedExternal,
			QuestionID:    q.ID,
			QuestionRefs:  []string{ref},
			ExternalNames: out.externalNames,
			Why:           fmt.Sprintf("%s blocked on external %q", ref, firstExt),
			Mover:         fmt.Sprintf("owner; satisfy %q and answer %s", firstExt, ref),
		}
	}
	return Result{
		Reason:       drainmodel.ReasonQuestionOpen,
		QuestionID:   q.ID,
		QuestionRefs: []string{ref},
		Why:          fmt.Sprintf("waits on %s (%q)", ref, strings.TrimSpace(q.Title)),
		Mover:        fmt.Sprintf("owner; answer %s", ref),
	}
}

func cleanDoc(root, p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if root != "" && filepath.IsAbs(trimmed) {
		if absRoot, err := filepath.Abs(root); err == nil {
			if rel, err := filepath.Rel(absRoot, trimmed); err == nil && !strings.HasPrefix(rel, "..") {
				trimmed = rel
			}
		}
	}
	return path.Clean(filepath.ToSlash(trimmed))
}

func formatRef(doc, frag string) string {
	frag = strings.TrimSpace(frag)
	if doc == "" {
		return frag
	}
	if frag == "" {
		return doc
	}
	return doc + "#" + frag
}

func canonicalKey(doc, id string) string {
	return doc + "#" + strings.ToUpper(strings.TrimSpace(id))
}

func appendUnique(slice []string, item string) []string {
	if slices.Contains(slice, item) {
		return slice
	}
	return append(slice, item)
}
