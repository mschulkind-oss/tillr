package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

// The whole-life item graph (tillr-graph-is-the-path.md Section 11) is read from the
// graph store's own tables (gs_items, gs_revisions). An item the graph store does not
// hold is drawn as one node, never as an empty graph.

const (
	lifeSourceGraphstore = "graphstore"
	lifeSourceSingleNode = "single-node"
	singleNodeID         = "item"
)

type lifeNode struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Seat       string `json:"seat,omitempty"`
	Rule       string `json:"rule,omitempty"`
	Write      bool   `json:"write,omitempty"`
	Dispatched bool   `json:"dispatched,omitempty"`
	State      string `json:"state"`
	// Fog marks a node not yet claimed; Rule is then the rule that added it.
	Fog   bool `json:"fog"`
	Layer int  `json:"layer"`
	// Chain is the index of the resumes chain the node continues, or -1.
	Chain           int                 `json:"chain"`
	Sources         []string            `json:"sources"`
	Inputs          []string            `json:"inputs,omitempty"`
	Outputs         []string            `json:"outputs,omitempty"`
	Claim           *lifeClaim          `json:"claim,omitempty"`
	Ending          *lifeEnding         `json:"ending,omitempty"`
	Segments        int                 `json:"segments"`
	Progress        []string            `json:"progress,omitempty"`
	Exceptions      []string            `json:"exceptions"`
	Children        []lifeChild         `json:"children,omitempty"`
	ChildrenUnknown bool                `json:"children_unknown,omitempty"`
	Executions      []itemNodeExecution `json:"executions,omitempty"`
}

type lifeClaim struct {
	By      string `json:"by"`
	Lane    string `json:"lane,omitempty"`
	Seat    string `json:"seat,omitempty"`
	Backend string `json:"backend,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

type lifeEnding struct {
	Cause     string `json:"cause"`
	Evidence  string `json:"evidence,omitempty"`
	NextActor string `json:"next_actor,omitempty"`
}

type lifeChild struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Origin string `json:"origin"` // dispatched or observed
	State  string `json:"state"`
}

type lifeEdge struct {
	Type string `json:"type"`
	From string `json:"from"`
	To   string `json:"to"`
}

// lifeJoin is a join node with the parallel branches that feed it.
type lifeJoin struct {
	ID       string   `json:"id"`
	Branches []string `json:"branches"`
}

// lifeWait is drawn where the next node would be, with its reason and its mover.
type lifeWait struct {
	After  []string `json:"after"`
	Reason string   `json:"reason"`
	Mover  string   `json:"mover"`
	// MoverItem is set when the mover is an item the page can link to.
	MoverItem string `json:"mover_item,omitempty"`
}

type lifeRevision struct {
	Revision int64    `json:"revision"`
	Seq      int64    `json:"seq"`
	Nodes    int      `json:"nodes"`
	Added    []string `json:"added"`
	Removed  []string `json:"removed"`
	// Rules is the rule that added each added node, by node id; empty for a request.
	Rules map[string]string `json:"rules,omitempty"`
}

type lifeDefinition struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	// By is the node whose branch edit is in force.
	By string `json:"by,omitempty"`
	// Trunk is the definition on the trunk; absent before the first trunk sync.
	Trunk   *lifeDefinition `json:"trunk,omitempty"`
	Differs bool            `json:"differs"`
}

type itemLife struct {
	Source         string         `json:"source"`
	Revision       int64          `json:"revision"`
	Nodes          []lifeNode     `json:"nodes"`
	Edges          []lifeEdge     `json:"edges"`
	Layers         [][]string     `json:"layers"`
	Chains         [][]string     `json:"chains"`
	Joins          []lifeJoin     `json:"joins"`
	Waits          []lifeWait     `json:"waits"`
	ExceptionCount int            `json:"exception_count"`
	Revisions      []lifeRevision `json:"revisions"`
	Definition     lifeDefinition `json:"definition"`
	OpenQuestions  []string       `json:"open_questions"`
}

// lifeInput is what a page adds to the stored graph: the facts a wait is derived from.
type lifeInput struct {
	Title            string
	State            string // projected item state, for the single-node case
	OpenBlockers     []string
	Mover            string
	Executions       map[string][]itemNodeExecution
	ChildrenRecorded map[string]bool
}

// readGraphstoreItems reads every stored item graph; a store with no graph tables
// answers nothing, and every item then draws as one node.
func readGraphstoreItemsFor(r *store.Reader, itemIDs []string) (map[string]graphstore.ItemView, error) {
	if len(itemIDs) == 0 {
		return map[string]graphstore.ItemView{}, nil
	}
	return readGraphstoreItems(r, itemIDs...)
}

func readGraphstoreItems(r *store.Reader, only ...string) (map[string]graphstore.ItemView, error) {
	out := map[string]graphstore.ItemView{}
	if len(only) > 1 {
		const chunk = 200
		for start := 0; start < len(only); start += chunk {
			end := start + chunk
			if end > len(only) {
				end = len(only)
			}
			batch := only[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rows, err := r.Query(`SELECT item_id,revision,graph,definition FROM gs_items WHERE item_id IN (`+placeholders+`)`, args...)
			if isMissingTable(err) {
				return out, nil
			}
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var id string
				var rev int64
				var g, d []byte
				if err := rows.Scan(&id, &rev, &g, &d); err != nil {
					rows.Close()
					return nil, err
				}
				v, err := decodeItemView(id, rev, g, d)
				if err != nil {
					rows.Close()
					return nil, err
				}
				out[id] = v
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, err
			}
			rows.Close()
		}
		return out, nil
	}
	query, args := `SELECT item_id,revision,graph,definition FROM gs_items`, []any{}
	if len(only) == 1 {
		query, args = query+` WHERE item_id=?`, []any{only[0]}
	}
	rows, err := r.Query(query, args...)
	if isMissingTable(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var rev int64
		var g, d []byte
		if err := rows.Scan(&id, &rev, &g, &d); err != nil {
			return nil, err
		}
		v, err := decodeItemView(id, rev, g, d)
		if err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

func decodeItemView(id string, rev int64, g, d []byte) (graphstore.ItemView, error) {
	v := graphstore.ItemView{ItemID: id, Revision: rev}
	if err := json.Unmarshal(g, &v.Graph); err != nil {
		return v, fmt.Errorf("graph of %s: %w", id, err)
	}
	if len(d) > 0 {
		if err := json.Unmarshal(d, &v.Definition); err != nil {
			return v, fmt.Errorf("definition of %s: %w", id, err)
		}
	}
	if v.Graph.Nodes == nil {
		v.Graph.Nodes = map[graphstore.NodeID]graphstore.Node{}
	}
	return v, nil
}

func readGraphstoreRevisions(r *store.Reader, id string) ([]graphstore.Graph, []int64, error) {
	rows, err := r.Query(`SELECT revision,seq,graph FROM gs_revisions WHERE item_id=? ORDER BY revision`, id)
	if isMissingTable(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var graphs []graphstore.Graph
	var seqs []int64
	for rows.Next() {
		var rev, seq int64
		var raw []byte
		if err := rows.Scan(&rev, &seq, &raw); err != nil {
			return nil, nil, err
		}
		var g graphstore.Graph
		if err := json.Unmarshal(raw, &g); err != nil {
			return nil, nil, fmt.Errorf("revision %d of %s: %w", rev, id, err)
		}
		g.Revision = rev
		graphs = append(graphs, g)
		seqs = append(seqs, seq)
	}
	return graphs, seqs, rows.Err()
}

// openOwnerQuestions are the owner-question nodes with no ending, in id order.
func openOwnerQuestions(g graphstore.Graph) []string {
	out := []string{}
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.Kind == graphstore.KindOwnerQuestion && n.Ending == nil {
			out = append(out, string(id))
		}
	}
	return out
}

func singleNodeLife(in lifeInput) itemLife {
	state := "fog"
	switch in.State {
	case "running", "dispatched":
		state = "fixed"
	case "landed", "closed", "resolved-elsewhere":
		state = "done"
	}
	life := itemLife{
		Source: lifeSourceSingleNode,
		Nodes: []lifeNode{{ID: singleNodeID, Kind: string(graphstore.KindWork), State: state, Fog: state == "fog",
			Chain: -1, Sources: []string{}, Exceptions: []string{}, Executions: in.Executions[singleNodeID]}},
		Edges: []lifeEdge{}, Layers: [][]string{{singleNodeID}}, Chains: [][]string{}, Joins: []lifeJoin{},
		Revisions: []lifeRevision{}, OpenQuestions: []string{}, Definition: lifeDefinition{Title: in.Title},
	}
	life.Waits = lifeWaits(life, in)
	return life
}

// buildItemLife derives the page's graph from a stored item. It never mutates the store.
func buildItemLife(v graphstore.ItemView, revs []graphstore.Graph, seqs []int64, in lifeInput) itemLife {
	g := v.Graph
	if len(g.Nodes) == 0 {
		return singleNodeLife(in)
	}
	life := itemLife{Source: lifeSourceGraphstore, Revision: v.Revision, Edges: []lifeEdge{}, Joins: []lifeJoin{},
		Chains: [][]string{}, Revisions: []lifeRevision{}, OpenQuestions: openOwnerQuestions(g)}
	ids := g.NodeIDs()
	sources := map[graphstore.NodeID][]graphstore.NodeID{}
	within := map[graphstore.NodeID]bool{}
	resumesTo := map[graphstore.NodeID]graphstore.NodeID{}
	resumedBy := map[graphstore.NodeID]graphstore.NodeID{}
	for _, e := range g.Edges {
		life.Edges = append(life.Edges, lifeEdge{Type: string(e.Type), From: string(e.From), To: string(e.To)})
		switch e.Type {
		case graphstore.EdgeWithin:
			within[e.To] = true // the child sits inside its parent (From)
			continue
		case graphstore.EdgeResumes:
			resumesTo[e.From] = e.To
			resumedBy[e.To] = e.From
		}
		sources[e.To] = append(sources[e.To], e.From)
	}
	// Causal layer: one past the deepest source. The cycle check is the store's, but a
	// guard keeps a malformed read from looping.
	layer := map[graphstore.NodeID]int{}
	var depth func(id graphstore.NodeID, seen map[graphstore.NodeID]bool) int
	depth = func(id graphstore.NodeID, seen map[graphstore.NodeID]bool) int {
		if l, ok := layer[id]; ok {
			return l
		}
		if seen[id] {
			return 0
		}
		seen[id] = true
		l := 0
		for _, s := range sources[id] {
			if _, ok := g.Nodes[s]; ok {
				if d := depth(s, seen) + 1; d > l {
					l = d
				}
			}
		}
		layer[id] = l
		return l
	}
	// resumes chains
	chainOf := map[graphstore.NodeID]int{}
	for _, id := range ids {
		if _, isResume := resumedBy[id]; isResume {
			continue
		}
		if _, starts := resumesTo[id]; !starts {
			continue
		}
		var chain []string
		for cur, ok := id, true; ok; cur, ok = resumesTo[cur] {
			if _, dup := chainOf[cur]; dup {
				break
			}
			chainOf[cur] = len(life.Chains)
			chain = append(chain, string(cur))
		}
		life.Chains = append(life.Chains, chain)
	}
	maxLayer := 0
	for _, id := range ids {
		if within[id] {
			continue
		}
		if l := depth(id, map[graphstore.NodeID]bool{}); l > maxLayer {
			maxLayer = l
		}
	}
	life.Layers = make([][]string, maxLayer+1)
	for _, id := range ids {
		n := g.Nodes[id]
		ln := lifeNode{ID: string(id), Kind: string(n.Kind), Seat: n.Seat, Rule: n.Rule, Write: n.Write, Dispatched: n.Dispatched,
			State: string(n.CurrentState()), Chain: -1, Sources: []string{}, Outputs: n.Outputs, Exceptions: []string{},
			Executions: in.Executions[string(id)]}
		ln.Fog = n.CurrentState() == graphstore.StateFog
		if c, ok := chainOf[id]; ok {
			ln.Chain = c
		}
		for _, s := range sources[id] {
			ln.Sources = append(ln.Sources, string(s))
		}
		sort.Strings(ln.Sources)
		for _, i := range n.Inputs {
			ln.Inputs = append(ln.Inputs, fmt.Sprintf("%s/%s", i.Producer, i.Output))
		}
		if c := n.Claim; c != nil {
			ln.Claim = &lifeClaim{By: c.By, Lane: c.Lane, Seat: c.Chosen.Seat, Backend: c.Chosen.Backend, Model: c.Chosen.Model, Effort: c.Chosen.Effort}
		}
		if e := n.Ending; e != nil {
			ln.Ending = &lifeEnding{Cause: e.Cause, Evidence: e.Evidence, NextActor: e.NextActor}
		}
		for _, note := range n.Notes {
			switch note.Kind {
			case graphstore.NoteSegment:
				ln.Segments++
			case graphstore.NoteException:
				ln.Exceptions = append(ln.Exceptions, note.Text)
			case graphstore.NoteProgress:
				ln.Progress = append(ln.Progress, note.Text)
			}
		}
		life.ExceptionCount += len(ln.Exceptions)
		for _, cid := range n.Children {
			child, ok := g.Nodes[cid]
			if !ok {
				continue
			}
			origin := "observed"
			if child.Dispatched {
				origin = "dispatched"
			}
			ln.Children = append(ln.Children, lifeChild{ID: string(cid), Kind: string(child.Kind), Origin: origin, State: string(child.CurrentState())})
		}
		if isLifeAgentNode(n.Kind) && len(ln.Executions) > 0 && len(ln.Children) == 0 {
			ln.ChildrenUnknown = true
			for _, execution := range ln.Executions {
				if in.ChildrenRecorded[execution.RunID] {
					ln.ChildrenUnknown = false
					break
				}
			}
		}
		if n.Kind == graphstore.KindJoin {
			j := lifeJoin{ID: string(id), Branches: ln.Sources}
			life.Joins = append(life.Joins, j)
		}
		life.Nodes = append(life.Nodes, ln)
		if !within[id] {
			l := layer[id]
			life.Layers[l] = append(life.Layers[l], string(id))
		}
	}
	for i := range life.Nodes {
		life.Nodes[i].Layer = layer[graphstore.NodeID(life.Nodes[i].ID)]
	}
	life.Waits = lifeWaits(life, in)
	life.Revisions = lifeRevisions(revs, seqs)
	life.Definition = lifeDefinitionOf(v.Definition, in.Title)
	return life
}

func isLifeAgentNode(kind graphstore.Kind) bool {
	switch kind {
	case graphstore.KindWork, graphstore.KindRewrite, graphstore.KindTriage, graphstore.KindDesignAnswer,
		graphstore.KindJudge, graphstore.KindResume, graphstore.KindFork, graphstore.KindBackendMove:
		return true
	default:
		return false
	}
}

func lifeDefinitionOf(d graphstore.Definition, fallbackTitle string) lifeDefinition {
	out := lifeDefinition{Title: d.Title, Body: d.Body, By: string(d.By)}
	if out.Title == "" {
		out.Title = fallbackTitle
	}
	if d.Trunk != nil {
		t := lifeDefinition{Title: d.Trunk.Title, Body: d.Trunk.Body}
		out.Trunk = &t
		out.Differs = t.Title != out.Title || t.Body != out.Body
	}
	return out
}

func lifeRevisions(graphs []graphstore.Graph, seqs []int64) []lifeRevision {
	out := []lifeRevision{}
	var prev graphstore.Graph
	for i, g := range graphs {
		rev := lifeRevision{Revision: g.Revision, Seq: seqs[i], Nodes: len(g.Nodes), Added: []string{}, Removed: []string{}, Rules: map[string]string{}}
		for _, id := range g.NodeIDs() {
			if _, had := prev.Nodes[id]; !had {
				rev.Added = append(rev.Added, string(id))
				if r := g.Nodes[id].Rule; r != "" {
					rev.Rules[string(id)] = r
				}
			}
		}
		for _, id := range prev.NodeIDs() {
			if _, has := g.Nodes[id]; !has {
				rev.Removed = append(rev.Removed, string(id))
			}
		}
		out = append(out, rev)
		prev = g
	}
	return out
}

// lifeWaits derives what the item waits on, from the graph's own state and the facts
// the page already read. Each wait names its mover; none is stored.
func lifeWaits(life itemLife, in lifeInput) []lifeWait {
	waits := []lifeWait{}
	done := map[string]bool{}
	for _, n := range life.Nodes {
		done[n.ID] = n.State == string(graphstore.StateDone)
	}
	allDone := true
	var running, ready []string
	for _, n := range life.Nodes {
		if n.State == string(graphstore.StateDone) {
			continue
		}
		allDone = false
		if n.State == string(graphstore.StateFixed) {
			running = append(running, n.ID)
			continue
		}
		if n.Kind == string(graphstore.KindOwnerQuestion) {
			continue
		}
		open := false
		for _, s := range n.Sources {
			if !done[s] {
				open = true
			}
		}
		if !open {
			ready = append(ready, n.ID)
		}
	}
	for _, q := range life.OpenQuestions {
		waits = append(waits, lifeWait{After: []string{q}, Reason: "owner question " + q + " is unanswered", Mover: "owner"})
	}
	for _, b := range in.OpenBlockers {
		waits = append(waits, lifeWait{After: []string{}, Reason: "waits on item " + b, Mover: b, MoverItem: b})
	}
	if len(running) > 0 {
		waits = append(waits, lifeWait{After: running, Reason: "running", Mover: "the node's worker"})
	}
	if len(ready) > 0 && len(running) == 0 && len(life.OpenQuestions) == 0 && len(in.OpenBlockers) == 0 {
		waits = append(waits, lifeWait{After: ready, Reason: "ready, not yet claimed", Mover: "the drain"})
	}
	if in.Mover != "" && !allDone {
		waits = append(waits, lifeWait{After: []string{}, Reason: "item waiting", Mover: in.Mover})
	}
	return waits
}

// lifeListRow is one top-level row: an unfinished item and the graph facts it sorts by.
type lifeListRow struct {
	ItemID        string   `json:"item_id"`
	Title         string   `json:"title"`
	State         string   `json:"state"`
	CostUSD       *float64 `json:"-"` // orders the list; the HTTP face carries no price
	SpendRecorded bool     `json:"spend_recorded"`
	Nodes         int      `json:"nodes"`
	Source        string   `json:"graph_source"`
	OpenQuestions []string `json:"open_questions"`
}

// splitTopLevel is the two lists of Section 11: "Needs you" holds exactly the items with
// an owner-question node not answered; "Draining" holds every other unfinished item,
// largest spend first (an item with no recorded spend comes last, then by id).
func splitTopLevel(rows []lifeListRow) (needs, draining []lifeListRow) {
	needs, draining = []lifeListRow{}, []lifeListRow{}
	for _, row := range rows {
		if len(row.OpenQuestions) > 0 {
			needs = append(needs, row)
		} else {
			draining = append(draining, row)
		}
	}
	spend := func(r lifeListRow) float64 {
		if r.CostUSD == nil {
			return -1
		}
		return *r.CostUSD
	}
	sort.SliceStable(draining, func(i, j int) bool {
		if a, b := spend(draining[i]), spend(draining[j]); a != b {
			return a > b
		}
		return draining[i].ItemID < draining[j].ItemID
	})
	return needs, draining
}

func lifeListRows(views []itemView, stored map[string]graphstore.ItemView) []lifeListRow {
	rows := []lifeListRow{}
	for _, v := range views {
		if terminalItemStates[v.Projected.RawState] || terminalItemStates[v.Projected.State] {
			continue
		}
		row := lifeListRow{ItemID: v.ItemID, Title: v.Title, State: v.Projected.State, CostUSD: v.CostUSD, SpendRecorded: v.CostUSD != nil, Nodes: 1,
			Source: lifeSourceSingleNode, OpenQuestions: []string{}}
		if s, ok := stored[v.ItemID]; ok && len(s.Graph.Nodes) > 0 {
			row.Nodes = len(s.Graph.Nodes)
			row.Source = lifeSourceGraphstore
			row.OpenQuestions = openOwnerQuestions(s.Graph)
		}
		rows = append(rows, row)
	}
	return rows
}

// readItemLife reads one item's graph and joins the execution records the page
// already holds to the node they belong to.
func readItemLife(r *store.Reader, id string, page itemData) (itemLife, error) {
	in := lifeInput{
		Title: page.Item.Title, State: page.Item.Projected.State, Mover: page.Mover,
		Executions: map[string][]itemNodeExecution{}, ChildrenRecorded: map[string]bool{},
	}
	if len(page.GraphAttempts) > 0 {
		for _, n := range page.GraphAttempts[0].Nodes {
			in.Executions[n.ID] = n.Executions
			for runID, children := range n.Children {
				in.ChildrenRecorded[runID] = children.Recorded
			}
		}
	}
	closed := map[string]bool{}
	for _, c := range page.ClosedBlockers {
		closed[c] = true
	}
	for _, b := range page.BlockedBy {
		if !closed[b] {
			in.OpenBlockers = append(in.OpenBlockers, b)
		}
	}
	stored, err := readGraphstoreItems(r, id)
	if err != nil {
		return itemLife{}, err
	}
	v, ok := stored[id]
	if !ok {
		return singleNodeLife(in), nil
	}
	revs, seqs, err := readGraphstoreRevisions(r, id)
	if err != nil {
		return itemLife{}, err
	}
	return buildItemLife(v, revs, seqs, in), nil
}
