package graphpolicy

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/mschulkind-oss/tillr-drain/internal/evidencenorm"
	gs "github.com/mschulkind-oss/tillr/graphstore"
)

// repeatedInstructionBrief is what a diagnosing session is told when its instruction
// equals one earlier in its chain (a missing-output ending of row 19).
const repeatedInstructionBrief = "missing output: the instruction repeats an earlier one in this chain; name an instruction that differs from every earlier one, or object to the owner or the tooling with its question or defect"

// Row 19 (docs/design/tillr-graph-is-the-path.md, Section 7, D-GP11). An ending is an
// identical repeat when its cause and evidence key equal those of any earlier ending in
// its chain: the nodes linked by resumes, backend moves and the endings between them.
// backend-closed has no key and never repeats (D-GP30). A repeat is answered by a design
// answer as diagnosis in place of the resume the row would add.

// keyedCauses are the causes that carry an evidence key. A submitted, passing or landed
// ending says nothing about the work that failed, so it never repeats.
var keyedCauses = map[string]bool{
	"refused-by-check": true, "missing-output": true, "refused": true, "fail": true,
	"conflict": true, "objection": true, "answered": true,
}

// repeatCause reports that a resume would answer n's ending, so a repeat of it is
// diagnosed instead (row 19). A judge fails, a gate refuses, a take-in, land attempt, cut
// or join conflicts, and an agent node is refused or misses its output.
func repeatCause(n gs.Node, k gs.Kind) bool {
	switch n.Ending.Cause {
	case "refused-by-check", "missing-output":
		return isAgent(k)
	case "refused":
		return n.Kind == gs.KindGateRun
	case "fail":
		return k == gs.KindJudge
	case "conflict":
		return n.Kind == gs.KindTakeIn || n.Kind == gs.KindLandAttempt || n.Kind == gs.KindCut || n.Kind == gs.KindJoin
	}
	return false
}

// endingKey is an ending's evidence key: its cause, the next actor it names and the
// normalized evidence text, hashed. "" when the ending carries no key.
func endingKey(n gs.Node) string {
	e := n.Ending
	if e == nil || !keyedCauses[e.Cause] {
		return ""
	}
	sum := sha256.Sum256([]byte(e.Cause + "\x00" + e.NextActor + "\x00" + evidencenorm.Normalize(e.Evidence, "")))
	return hex.EncodeToString(sum[:])
}

// chainEndings are the endings earlier than n in its chain. The walk follows the resumes
// and after edges into each link: a continuation (a resume, backend move or fork) or a
// node with a keyed ending, such as a refused gate or a diagnosis. It stops at a node that
// is neither, typically the producer's submission that began the repair, which is an
// ending of the chain but not a link in it.
func chainEndings(g gs.Graph, n gs.Node) []gs.Node {
	seen := map[gs.NodeID]bool{n.ID: true}
	queue := []gs.NodeID{n.ID}
	var out []gs.Node
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, e := range g.Edges {
			if e.To != id || (e.Type != gs.EdgeAfter && e.Type != gs.EdgeResumes) || seen[e.From] {
				continue
			}
			src, ok := g.Nodes[e.From]
			if !ok {
				continue
			}
			seen[src.ID] = true
			if src.Ending != nil {
				out = append(out, src)
			}
			if isContinuation(src.Kind) || endingKey(src) != "" {
				queue = append(queue, src.ID)
			}
		}
	}
	return out
}

func isContinuation(k gs.Kind) bool {
	return k == gs.KindResume || k == gs.KindBackendMove || k == gs.KindFork
}

// identicalRepeat reports that n's key equals the key of an earlier ending of its chain.
func identicalRepeat(g gs.Graph, n gs.Node) bool {
	key := endingKey(n)
	if key == "" {
		return false
	}
	for _, e := range chainEndings(g, n) {
		if endingKey(e) == key {
			return true
		}
	}
	return false
}

// diagnosis is the design answer that diagnoses an identical repeat. It must end with a
// distinct instruction to the producer, an owner objection with its question, or a
// tooling objection with a defect (Section 7).
func diagnosis(g gs.Graph, n gs.Node) ([]gs.Node, []gs.Edge) {
	id := gs.NodeID("diagnose-of-" + string(n.ID))
	brief := "identical repeat: the ending " + n.Ending.Cause + " repeats an earlier ending of this chain with the same evidence. " +
		"Name an instruction to the producer that differs from every earlier one, or object to the owner with a question, or to the tooling with a defect.\n" +
		n.Ending.Evidence
	node := gs.Node{ID: id, Kind: gs.KindDesignAnswer, Seat: "design", Write: true, Brief: brief, Rule: "row-19", Premises: premiseOf(n.ID)}
	edges := []gs.Edge{{Type: gs.EdgeAfter, From: n.ID, To: id}}
	if d, ok := lastDesigner(g); ok {
		edges = append(edges, gs.Edge{Type: gs.EdgeForks, From: d, To: id})
	}
	return []gs.Node{node}, edges
}

// isDiagnosis is a row-19 design answer or the resume that continues one.
func isDiagnosis(g gs.Graph, n gs.Node) bool {
	k := kindOf(g, n)
	return ruleOf(g, n) == "row-19" && (k == gs.KindDesignAnswer || k == gs.KindResume)
}

// diagnosedProducer is the session an instruction from a diagnosis goes to: the producer
// of the first node above the diagnosis chain that is not itself a diagnosis.
func diagnosedProducer(g gs.Graph, n gs.Node) gs.Node {
	seen := map[gs.NodeID]bool{n.ID: true}
	cur := n
	for isDiagnosis(g, cur) {
		next, ok := predecessor(g, cur, seen)
		if !ok {
			break
		}
		cur = next
	}
	return producer(g, cur)
}

// predecessor is the node that cur is after or that cur resumes, if any.
func predecessor(g gs.Graph, cur gs.Node, seen map[gs.NodeID]bool) (gs.Node, bool) {
	for _, e := range g.Edges {
		if e.To != cur.ID || (e.Type != gs.EdgeAfter && e.Type != gs.EdgeResumes) || seen[e.From] {
			continue
		}
		if p, ok := g.Nodes[e.From]; ok {
			seen[p.ID] = true
			return p, true
		}
	}
	return gs.Node{}, false
}
