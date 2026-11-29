package graphstore

import "sort"

// NodeID names one node within one item's graph.
type NodeID string

// Kind is a node kind of tillr-graph-is-the-path.md Section 3.1.
type Kind string

// The item-graph node kinds. Proof and queue plan live in the queue's graph and are
// not item kinds.
const (
	KindWork          Kind = "work"
	KindRewrite       Kind = "rewrite"
	KindTriage        Kind = "triage"
	KindDesignAnswer  Kind = "design-answer"
	KindJudge         Kind = "judge"
	KindCommand       Kind = "command"
	KindJoin          Kind = "join"
	KindTakeIn        Kind = "take-in"
	KindCut           Kind = "cut"
	KindGateRun       Kind = "gate-run"
	KindLandAttempt   Kind = "land-attempt"
	KindOwnerQuestion Kind = "owner-question"
	KindResume        Kind = "resume"
	KindFork          Kind = "fork"
	KindBackendMove   Kind = "backend-move"
	KindHoistedChild  Kind = "hoisted-child"
)

// State is where a node is in its life.
type State string

// A node is in fog until claimed, fixed (running) from its claim, and done from its
// ending. The zero value reads as fog.
const (
	StateFog   State = "fog"
	StateFixed State = "fixed"
	StateDone  State = "done"
)

// EdgeType is an edge of tillr-graph-is-the-path.md Section 3.5.
type EdgeType string

// The five edge types.
const (
	EdgeAfter   EdgeType = "after"
	EdgeInput   EdgeType = "input"
	EdgeResumes EdgeType = "resumes"
	EdgeForks   EdgeType = "forks"
	EdgeWithin  EdgeType = "within"
)

// Edge says the To node depends on the From node in the way Type names.
type Edge struct {
	Type EdgeType `json:"type"`
	From NodeID   `json:"from"`
	To   NodeID   `json:"to"`
}

// Input is one output a node reads, by producer node, output name and content hash.
type Input struct {
	Producer NodeID `json:"producer"`
	Output   string `json:"output"`
	Hash     string `json:"hash,omitempty"`
}

// Premise is something a node was predicated on: a producer output, or the ending of
// a node a rule answered.
type Premise struct {
	Node   NodeID `json:"node"`
	Output string `json:"output,omitempty"`
	Hash   string `json:"hash,omitempty"`
}

// Chosen is what the scheduler chose at a claim.
type Chosen struct {
	Seat    string `json:"seat,omitempty"`
	Backend string `json:"backend,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

// ClaimRecord is what a claim fixes about a node.
type ClaimRecord struct {
	By       string    `json:"by"`
	Lane     string    `json:"lane,omitempty"`
	Premises []Premise `json:"premises,omitempty"`
	Chosen   Chosen    `json:"chosen"`
	Revision int64     `json:"revision"`
}

// Ending is the record a node is done with.
type Ending struct {
	Cause     string `json:"cause"`
	Evidence  string `json:"evidence,omitempty"`
	NextActor string `json:"next_actor,omitempty"`
}

// NoteKind is a kind of bookkeeping against a running node.
type NoteKind string

// The bookkeeping kinds of tillr-storage.md Section 6.
const (
	NoteSegment   NoteKind = "segment"
	NoteException NoteKind = "exception"
	NoteProgress  NoteKind = "progress"
	NoteChild     NoteKind = "child"
)

// NoteRecord is one bookkeeping entry. It never advances the item's revision.
type NoteRecord struct {
	Kind NoteKind `json:"kind"`
	Text string   `json:"text,omitempty"`
	// Child names the hoisted child when Kind is NoteChild.
	Child NodeID `json:"child,omitempty"`
}

// Node is one act. Its definition is the fields from ID through Assets; State, Claim,
// Ending, Notes and Children are its execution record, held by the node itself.
type Node struct {
	ID         NodeID   `json:"id"`
	Kind       Kind     `json:"kind"`
	Seat       string   `json:"seat,omitempty"`
	Command    string   `json:"command,omitempty"`
	Write      bool     `json:"write,omitempty"`
	Dispatched bool     `json:"dispatched,omitempty"`
	Brief      string   `json:"brief,omitempty"`
	Rule       string   `json:"rule,omitempty"`
	Facts      []string `json:"facts,omitempty"`
	Inputs     []Input  `json:"inputs,omitempty"`
	Outputs    []string `json:"outputs,omitempty"`
	Assets     []string `json:"assets,omitempty"`
	// Premises are what a rule read to add this node; they are held from its birth.
	Premises []Premise `json:"premises,omitempty"`

	State    State        `json:"state,omitempty"`
	Claim    *ClaimRecord `json:"claim,omitempty"`
	Ending   *Ending      `json:"ending,omitempty"`
	Notes    []NoteRecord `json:"notes,omitempty"`
	Children []NodeID     `json:"children,omitempty"`
}

// CurrentState reads the zero value as fog.
func (n Node) CurrentState() State {
	if n.State == "" {
		return StateFog
	}
	return n.State
}

// Graph is one item's graph at one revision.
type Graph struct {
	ItemID   string          `json:"item_id"`
	Revision int64           `json:"revision"`
	Nodes    map[NodeID]Node `json:"nodes"`
	Edges    []Edge          `json:"edges,omitempty"`
}

// NewGraph is an empty graph at revision 0.
func NewGraph(itemID string) Graph {
	return Graph{ItemID: itemID, Nodes: map[NodeID]Node{}}
}

// NodeIDs lists the nodes in order.
func (g Graph) NodeIDs() []NodeID {
	ids := make([]NodeID, 0, len(g.Nodes))
	for id := range g.Nodes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// Clone copies the graph so a check or an application never aliases the caller's.
func (g Graph) Clone() Graph {
	out := Graph{ItemID: g.ItemID, Revision: g.Revision, Nodes: make(map[NodeID]Node, len(g.Nodes))}
	for id, n := range g.Nodes {
		out.Nodes[id] = n.Clone()
	}
	out.Edges = append([]Edge(nil), g.Edges...)
	return out
}

// Clone deep-copies the node.
func (n Node) Clone() Node {
	c := n
	c.Facts = append([]string(nil), n.Facts...)
	c.Inputs = append([]Input(nil), n.Inputs...)
	c.Outputs = append([]string(nil), n.Outputs...)
	c.Assets = append([]string(nil), n.Assets...)
	c.Premises = append([]Premise(nil), n.Premises...)
	c.Notes = append([]NoteRecord(nil), n.Notes...)
	c.Children = append([]NodeID(nil), n.Children...)
	if n.Claim != nil {
		cl := *n.Claim
		cl.Premises = append([]Premise(nil), n.Claim.Premises...)
		c.Claim = &cl
	}
	if n.Ending != nil {
		e := *n.Ending
		c.Ending = &e
	}
	return c
}

// NodeRef names a node in an item, for "who holds it" answers.
type NodeRef struct {
	ItemID string `json:"item_id"`
	NodeID NodeID `json:"node_id"`
	By     string `json:"by,omitempty"`
}
