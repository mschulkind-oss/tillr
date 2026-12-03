package graphstore

// branchEditKinds are the node kinds whose edits to the item's block or design document
// are committed on the item branch (D-GP9).
var branchEditKinds = map[Kind]bool{KindRewrite: true, KindTriage: true, KindDesignAnswer: true}

// ReviseDefinition computes the definition in force after req against the one now in
// force. A request with By set is a branch edit: the revising node must be a rewrite,
// triage or design-answer node of g, and the edit becomes the definition in force. A
// request without By is a trunk sync definition: it is recorded as Trunk, and it
// becomes the definition in force only while no branch edit is, so a later sync never
// replaces what a node committed on the branch. Downstream briefs, the judge and the
// gate all read the definition in force.
func ReviseDefinition(g Graph, cur Definition, req ReviseItemRequest) (Definition, *Refusal) {
	next := Definition{Title: req.Definition.Title, Body: req.Definition.Body, Trunk: cur.Trunk}
	if req.By == "" {
		trunk := next
		trunk.Trunk = nil
		next.Trunk = &trunk
		if cur.By != "" {
			// The branch edit stays in force.
			next.Title, next.Body, next.By = cur.Title, cur.Body, cur.By
		}
		return next, nil
	}
	n, ok := g.Nodes[req.By]
	switch {
	case !ok:
		return cur, refuse(ReasonMalformed, "definition edit names node %q, which the item does not have", req.By)
	case !branchEditKinds[n.Kind]:
		return cur, refuse(ReasonMalformed, "node %q is a %s node; only rewrite, triage and design-answer nodes edit a definition", req.By, n.Kind)
	}
	next.By = req.By
	return next, nil
}
