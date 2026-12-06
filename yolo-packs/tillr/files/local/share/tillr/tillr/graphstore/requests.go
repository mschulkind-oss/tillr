package graphstore

// Definition is the item definition in force (D-GP9). A definition edit made on the item
// branch by a rewrite, triage or design-answer node is the one in force, and By names
// that node. The definition the trunk's sync last produced is kept apart in Trunk, so a
// sync can neither erase a branch revision nor be mistaken for one.
type Definition struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	// By is the node whose branch edit is in force; empty when no branch edit is.
	By NodeID `json:"by,omitempty"`
	// Trunk is the latest definition recorded from trunk sync, nil before the first.
	Trunk *Definition `json:"trunk,omitempty"`
}

// Policy is what the store checks declared things against: the seats the backend
// policy declares, the templates and commands that are tracked, and the fact kinds
// the policy function may read (refusal 10 and Section 6's "kind is not declared").
type Policy struct {
	Seats     map[string]bool
	Tracked   map[string]bool
	FactKinds map[string]bool
}

// NewPolicy builds a Policy from lists.
func NewPolicy(seats, tracked, factKinds []string) Policy {
	set := func(xs []string) map[string]bool {
		m := make(map[string]bool, len(xs))
		for _, x := range xs {
			m[x] = true
		}
		return m
	}
	return Policy{Seats: set(seats), Tracked: set(tracked), FactKinds: set(factKinds)}
}

// TransformRequest adds, replaces or removes nodes and edges in fog, computed against
// the item revision Base. Rule and Facts are the premises it records.
type TransformRequest struct {
	RequestID   string   `json:"request_id"`
	ItemID      string   `json:"item_id"`
	Base        int64    `json:"base"`
	Rule        string   `json:"rule,omitempty"`
	Facts       []string `json:"facts,omitempty"`
	Add         []Node   `json:"add,omitempty"`
	Replace     []Node   `json:"replace,omitempty"`
	Remove      []NodeID `json:"remove,omitempty"`
	AddEdges    []Edge   `json:"add_edges,omitempty"`
	RemoveEdges []Edge   `json:"remove_edges,omitempty"`
}

// ClaimRequest fixes a node, at the revision read.
type ClaimRequest struct {
	RequestID string    `json:"request_id"`
	ItemID    string    `json:"item_id"`
	NodeID    NodeID    `json:"node_id"`
	Base      int64     `json:"base"`
	By        string    `json:"by"`
	Lane      string    `json:"lane,omitempty"`
	Premises  []Premise `json:"premises,omitempty"`
	Chosen    Chosen    `json:"chosen"`
}

// EndRequest makes a node done.
type EndRequest struct {
	RequestID string `json:"request_id"`
	ItemID    string `json:"item_id"`
	NodeID    NodeID `json:"node_id"`
	Ending    Ending `json:"ending"`
}

// NoteRequest records bookkeeping against a running node.
type NoteRequest struct {
	RequestID string     `json:"request_id"`
	ItemID    string     `json:"item_id"`
	NodeID    NodeID     `json:"node_id"`
	Note      NoteRecord `json:"note"`
}

// CreateItemRequest starts an item's log.
type CreateItemRequest struct {
	RequestID  string     `json:"request_id"`
	ItemID     string     `json:"item_id"`
	Definition Definition `json:"definition"`
}

// ReviseItemRequest records a new definition, against the revision read. With By empty
// it is a trunk sync definition; with By set it is the branch edit that node committed
// (see ReviseDefinition for which one is in force).
type ReviseItemRequest struct {
	RequestID  string     `json:"request_id"`
	ItemID     string     `json:"item_id"`
	Base       int64      `json:"base"`
	Definition Definition `json:"definition"`
	// By is the rewrite, triage or design-answer node that committed the edit on the
	// item branch; it must be a node of this item's graph.
	By NodeID `json:"by,omitempty"`
}

// QueueChange is one change to the queue.
type QueueChange struct {
	// SetRank sets an item's rank when SetRank is non-nil.
	SetRank *RankChange `json:"set_rank,omitempty"`
	// AddEdge makes To wait until every node of From is done.
	AddEdge    *QueueEdge `json:"add_edge,omitempty"`
	RemoveEdge *QueueEdge `json:"remove_edge,omitempty"`
}

// RankChange is a new rank for one item. Lower ranks come first.
type RankChange struct {
	ItemID string `json:"item_id"`
	Rank   int64  `json:"rank"`
}

// QueueEdge is an inter-item edge: To does not start until From is finished.
type QueueEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ChangeQueueRequest changes the queue at the queue revision read, with the item facts
// the change was predicated on.
type ChangeQueueRequest struct {
	RequestID string      `json:"request_id"`
	Base      int64       `json:"base"`
	Facts     []string    `json:"facts,omitempty"`
	Change    QueueChange `json:"change"`
}

// RecordFactRequest appends a fact the policy function may read.
type RecordFactRequest struct {
	RequestID string `json:"request_id"`
	Kind      string `json:"kind"`
	Subject   string `json:"subject,omitempty"`
	Value     string `json:"value"`
}

// Fact is a recorded fact.
type Fact struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject,omitempty"`
	Value   string `json:"value"`
	Seq     int64  `json:"seq"`
}

// QueueItem is one item in the queue.
type QueueItem struct {
	ItemID string `json:"item_id"`
	Rank   int64  `json:"rank"`
}

// TransformQueueRequest adds, replaces or removes queue-graph nodes and edges in fog
// at the queue revision Base.
type TransformQueueRequest struct {
	RequestID   string      `json:"request_id"`
	Base        int64       `json:"base"`
	Rule        string      `json:"rule,omitempty"`
	Facts       []string    `json:"facts,omitempty"`
	Add         []QueueNode `json:"add,omitempty"`
	Replace     []QueueNode `json:"replace,omitempty"`
	Remove      []NodeID    `json:"remove,omitempty"`
	AddEdges    []Edge      `json:"add_edges,omitempty"`
	RemoveEdges []Edge      `json:"remove_edges,omitempty"`
}

// ClaimQueueNodeRequest fixes a queue-graph node at the queue revision read.
type ClaimQueueNodeRequest struct {
	RequestID string    `json:"request_id"`
	NodeID    NodeID    `json:"node_id"`
	Base      int64     `json:"base"`
	By        string    `json:"by"`
	Lane      string    `json:"lane,omitempty"`
	Premises  []Premise `json:"premises,omitempty"`
	Chosen    Chosen    `json:"chosen"`
}

// EndQueueNodeRequest makes a queue-graph node done.
type EndQueueNodeRequest struct {
	RequestID string `json:"request_id"`
	NodeID    NodeID `json:"node_id"`
	Ending    Ending `json:"ending"`
}

// NoteQueueNodeRequest records bookkeeping against a running queue-graph node.
type NoteQueueNodeRequest struct {
	RequestID string     `json:"request_id"`
	NodeID    NodeID     `json:"node_id"`
	Note      NoteRecord `json:"note"`
}

// Queue is what belongs to no single item.
type Queue struct {
	Revision   int64              `json:"revision"`
	Items      []QueueItem        `json:"items"`
	Edges      []QueueEdge        `json:"edges,omitempty"`
	Nodes      []QueueNode        `json:"nodes,omitempty"`
	NodeEdges  []Edge             `json:"node_edges,omitempty"`
	LanesInUse map[string]NodeRef `json:"lanes_in_use,omitempty"`
	Facts      []Fact             `json:"facts,omitempty"`
	Seq        int64              `json:"seq"`
}

// ItemView is a read of an item.
type ItemView struct {
	ItemID     string     `json:"item_id"`
	Definition Definition `json:"definition"`
	Graph      Graph      `json:"graph"`
	Revision   int64      `json:"revision"`
	// Seq is the store sequence the read was answered at.
	Seq int64 `json:"seq"`
}

// ReadyNode is a node in fog whose sources are done and which no inter-item edge holds.
type ReadyNode struct {
	ItemID   string `json:"item_id"`
	NodeID   NodeID `json:"node_id"`
	Kind     Kind   `json:"kind"`
	Revision int64  `json:"revision"`
}

// Event is one record of the store's cursor.
type Event struct {
	Seq       int64  `json:"seq"`
	Kind      string `json:"kind"`
	ItemID    string `json:"item_id,omitempty"`
	NodeID    NodeID `json:"node_id,omitempty"`
	Revision  int64  `json:"revision"`
	RequestID string `json:"request_id,omitempty"`
	Body      string `json:"body,omitempty"`
}

// Result is the answer to a write: the new revision and the store sequence, or a
// refusal. A refusal advances the store sequence (it is recorded) and not the revision.
type Result struct {
	Applied bool `json:"applied"`
	// Revision is the item's revision after the write (the queue's, for the queue
	// calls; 0 for a fact).
	Revision int64    `json:"revision"`
	Seq      int64    `json:"seq"`
	Refusal  *Refusal `json:"refusal,omitempty"`
}
