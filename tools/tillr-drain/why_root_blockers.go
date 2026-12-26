package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// Root blockers answer one question for `tillr drain why <id>`: when an item waits on a
// chain of other items, which items at the end of the chain are the real waits, and how
// does the chain reach each of them. A wait on a split item means its unsatisfied required
// parts, which may themselves be split again. See docs/design/typed-admission-and-milestone-identity.md
// Section 3 (D-TAM4).

// blockerItem is the part of an items row the root-blocker calculation reads.
type blockerItem struct {
	ID          string
	State       string
	CloseReason string
	// HasFinding is true when the item carries a verified no_change finding.
	HasFinding bool
}

// blockerEdge is one row of item_edges. An empty Kind is a blocked_by edge.
type blockerEdge struct {
	ItemID    string
	BlockedBy string
	Kind      string
}

// blockerSnapshot is one read of the store's items, edges and split statements.
type blockerSnapshot struct {
	Items  []blockerItem
	Edges  []blockerEdge
	Splits map[string]item.SplitStatement
}

// RootBlocker is an item at the end of a chain of waits, with the path from the item asked
// about. Kind is "root", "split-leaf" (a root that is a part of a split item) or "missing"
// (an edge names an item the store does not carry). Reason and Mover are the planner's
// answer for the item when it is one of the asked item's direct rows; they are empty for
// deeper roots, which the planner does not evaluate.
type RootBlocker struct {
	ItemID string   `json:"item_id"`
	Kind   string   `json:"kind"`
	State  string   `json:"state,omitempty"`
	Path   []string `json:"path"`
	Reason string   `json:"reason,omitempty"`
	Mover  string   `json:"mover,omitempty"`
}

// BlockerLoop is a cycle of waits reached from the asked item. Path reaches the member
// nearest the asked item.
type BlockerLoop struct {
	Members []string `json:"members"`
	Path    []string `json:"path"`
}

// RootBlockers is the root-blocker answer for one item.
type RootBlockers struct {
	Roots []RootBlocker `json:"roots"`
	Loops []BlockerLoop `json:"loops"`
}

// rootBlockers computes the root blockers of start over one snapshot. It writes nothing
// and does not affect dispatch. Each root is listed once, by its shortest path from start;
// among equally short paths the one that sorts first by item ID wins.
func rootBlockers(snap blockerSnapshot, start string) RootBlockers {
	res := RootBlockers{Roots: []RootBlocker{}, Loops: []BlockerLoop{}}
	items := make(map[string]blockerItem, len(snap.Items))
	for _, it := range snap.Items {
		items[it.ID] = it
	}
	partOf := map[string]bool{}
	for parent, st := range snap.Splits {
		for _, p := range st.Parts {
			partOf[item.StoredSplitPartID(parent, p)] = true
		}
	}
	edgesOf := map[string][]readiness.Edge{}
	for _, e := range snap.Edges {
		if e.Kind == item.EdgeKindDerivedFrom {
			continue
		}
		edgesOf[e.ItemID] = append(edgesOf[e.ItemID], readiness.Edge{ItemID: e.ItemID, BlockedBy: e.BlockedBy, Kind: e.Kind})
	}

	// successors are the items that still block id: unsatisfied blocking edges, plus the
	// unsatisfied required parts of a split item. An optional part, or one replaced by
	// another part, does not block.
	successors := func(id string) []string {
		var out []string
		seen := map[string]bool{}
		add := func(next string) {
			if !seen[next] {
				seen[next] = true
				out = append(out, next)
			}
		}
		for _, e := range edgesOf[id] {
			target := items[e.BlockedBy]
			if !readiness.EdgeSatisfied(e, target.State, target.HasFinding) {
				add(e.BlockedBy)
			}
		}
		if st, ok := snap.Splits[id]; ok {
			for _, p := range st.Parts {
				if p.Required == nil || !*p.Required || len(p.ReplacedBy) != 0 {
					continue
				}
				partID := item.StoredSplitPartID(id, p)
				part, ok := items[partID]
				if !ok || !splitclosing.RequiredPartSatisfied(part.State, part.CloseReason, false) {
					add(partID)
				}
			}
		}
		sort.Strings(out)
		return out
	}

	// Breadth-first search by level. The best path to a node is the lexicographically
	// smallest among its shortest paths: each level extends the best path of every node
	// one step earlier, so the first level that reaches a node fixes its path.
	best := map[string][]string{start: {start}}
	dist := map[string]int{start: 0}
	succCache := map[string][]string{}
	frontier := []string{start}
	for len(frontier) > 0 {
		next := map[string][]string{}
		for _, u := range frontier {
			succCache[u] = successors(u)
			for _, v := range succCache[u] {
				if _, done := dist[v]; done {
					continue
				}
				cand := append(slices.Clone(best[u]), v)
				if cur, ok := next[v]; !ok || slices.Compare(cand, cur) < 0 {
					next[v] = cand
				}
			}
		}
		frontier = frontier[:0:0]
		for v, path := range next {
			best[v] = path
			dist[v] = len(path) - 1
			frontier = append(frontier, v)
		}
		sort.Strings(frontier)
	}

	nodes := make([]string, 0, len(best))
	for v := range best {
		nodes = append(nodes, v)
	}
	sort.Strings(nodes)
	for _, v := range nodes {
		if v == start || len(succCache[v]) > 0 {
			continue
		}
		// A split item is never a root: its parts are what it waits on, so the parent is
		// not listed in its place.
		if _, split := snap.Splits[v]; split {
			continue
		}
		rb := RootBlocker{ItemID: v, Path: best[v], Kind: "root"}
		if it, ok := items[v]; ok {
			rb.State = it.State
			if partOf[v] {
				rb.Kind = "split-leaf"
			}
		} else {
			rb.Kind = "missing"
		}
		res.Roots = append(res.Roots, rb)
	}

	for _, comp := range stronglyConnected(nodes, succCache) {
		if len(comp) == 1 && !slices.Contains(succCache[comp[0]], comp[0]) {
			continue
		}
		members := slices.Clone(comp)
		sort.Strings(members)
		entry := members[0]
		for _, m := range members[1:] {
			if dist[m] < dist[entry] {
				entry = m
			}
		}
		res.Loops = append(res.Loops, BlockerLoop{Members: members, Path: best[entry]})
	}
	sort.SliceStable(res.Loops, func(i, j int) bool { return res.Loops[i].Members[0] < res.Loops[j].Members[0] })
	return res
}

// stronglyConnected returns Tarjan's strongly connected components over the reached nodes.
// Each component is returned in discovery order; the caller keeps the ones that contain a
// cycle.
func stronglyConnected(nodes []string, succ map[string][]string) [][]string {
	index := map[string]int{}
	low := map[string]int{}
	onStack := map[string]bool{}
	var stack []string
	var comps [][]string
	counter := 0
	var connect func(v string)
	connect = func(v string) {
		index[v] = counter
		low[v] = counter
		counter++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range succ[v] {
			if _, seen := index[w]; !seen {
				connect(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] == index[v] {
			var comp []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			comps = append(comps, comp)
		}
	}
	for _, v := range nodes {
		if _, seen := index[v]; !seen {
			connect(v)
		}
	}
	return comps
}

// readRootBlockerSnapshot reads the items, dependency edges and split statements that
// rootBlockers needs. A store without the close_reason, kind or edge tables reads as empty
// values for them, as the rest of the drain's why reads do.
func readRootBlockerSnapshot(r *store.Reader) (blockerSnapshot, error) {
	var snap blockerSnapshot
	itemRows, err := r.Query(`SELECT item_id, state, COALESCE(close_reason, ''), COALESCE(finding, '') != '' FROM items`)
	if err != nil && strings.Contains(err.Error(), "no such column: close_reason") {
		itemRows, err = r.Query(`SELECT item_id, state, '', COALESCE(finding, '') != '' FROM items`)
	}
	if err != nil {
		return snap, err
	}
	for itemRows.Next() {
		var it blockerItem
		if err := itemRows.Scan(&it.ID, &it.State, &it.CloseReason, &it.HasFinding); err != nil {
			itemRows.Close()
			return snap, err
		}
		snap.Items = append(snap.Items, it)
	}
	if err := itemRows.Err(); err != nil {
		itemRows.Close()
		return snap, err
	}
	itemRows.Close()

	edgeRows, err := r.Query(`SELECT item_id, blocked_by, COALESCE(kind, '') FROM item_edges`)
	if err != nil && strings.Contains(err.Error(), "no such column: kind") {
		edgeRows, err = r.Query(`SELECT item_id, blocked_by, '' FROM item_edges`)
	}
	if err != nil && !strings.Contains(err.Error(), "no such table: item_edges") {
		return snap, err
	}
	if err == nil {
		for edgeRows.Next() {
			var e blockerEdge
			if err := edgeRows.Scan(&e.ItemID, &e.BlockedBy, &e.Kind); err != nil {
				edgeRows.Close()
				return snap, err
			}
			snap.Edges = append(snap.Edges, e)
		}
		if err := edgeRows.Err(); err != nil {
			edgeRows.Close()
			return snap, err
		}
		edgeRows.Close()
	}

	splits, err := item.ReadAllSplits(r)
	if err != nil {
		return snap, err
	}
	snap.Splits = splits
	return snap, nil
}

// rootBlockerLines renders the root blockers for the text output of `why <id>`. It returns
// nothing when the item waits on no chain.
func rootBlockerLines(res RootBlockers) []string {
	var lines []string
	for _, r := range res.Roots {
		desc := r.Kind
		if r.State != "" {
			desc = r.Kind + ", " + r.State
		}
		lines = append(lines, fmt.Sprintf("root blocker: %s (%s) via %s", r.ItemID, desc, strings.Join(r.Path, " > ")))
		if r.Reason != "" || r.Mover != "" {
			lines = append(lines, fmt.Sprintf("  held: %s; mover: %s", r.Reason, r.Mover))
		}
	}
	for _, l := range res.Loops {
		lines = append(lines, fmt.Sprintf("blocker loop: %s via %s", strings.Join(l.Members, ", "), strings.Join(l.Path, " > ")))
	}
	return lines
}
