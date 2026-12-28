package graphwire

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

// baseSeats are the seats the drain's backend policy declares for item graphs.
var baseSeats = []string{
	"build", "classify", "design", "docs", "edit", "mechanic", "plan", "review", "scout",
	"test-run", "test-write", "tricky", "verify", "rewrite", "triage", "work",
}

// commandNames are the tracked programs a command-kind node names.
var commandNames = map[graphstore.Kind]string{
	graphstore.KindCommand: "command", graphstore.KindJoin: "join", graphstore.KindTakeIn: "take-in",
	graphstore.KindCut: "cut", graphstore.KindGateRun: "gate", graphstore.KindLandAttempt: "land",
	graphstore.KindOwnerQuestion: "owner-question", graphstore.KindProof: "proof",
}

// Policy is the declaration the store checks nodes against: the base seats plus extra
// (a stage's own seat is declared by the backend policy that dispatched it).
func Policy(extra ...string) graphstore.Policy {
	tracked := make([]string, 0, len(commandNames))
	for _, c := range commandNames {
		tracked = append(tracked, c)
	}
	facts := append(append([]string(nil), graphpolicy.FactKinds...),
		graphstore.FactTrunkGreen,
		graphstore.FactTrunkRed,
		graphstore.FactTrunkCheckDisabled,
		graphstore.FactOwnerRelease,
		FactGraphDriven,
	)
	return graphstore.NewPolicy(append(append([]string(nil), baseSeats...), extra...), tracked, facts)
}

// Writer writes one drain store's item graphs.
// Writer applies graph changes to the store at Path. When Foreign is set, every policy
// evaluation is answered by that graph-policy hook instead of the native rule table.
type Writer struct {
	Path    string
	Foreign func(context.Context, []byte) ([]byte, error)
	// Report receives the waits and the fault of every policy evaluation, so no caller
	// can drop them. Nil reports nothing.
	Report func(itemID string, waits []graphpolicy.Wait, err error)
}

func (w Writer) open(ctx context.Context, extra ...string) (*graphstore.SQLite, error) {
	return graphstore.OpenSQLite(ctx, w.Path, Policy(extra...))
}

// NodeID is the graph node of a stage's attempt.
func NodeID(attempt int, stage string) graphstore.NodeID {
	return graphstore.NodeID(fmt.Sprintf("a%d/%s", attempt, stage))
}

// Stage is the recorded identity of one node run.
type Stage struct {
	ItemID  string
	Attempt int
	StageID string
	RunID   string
	Kind    graphstore.Kind
	Seat    string
	Write   bool
	// Brief is free text on the node (an imported node says which run it came from).
	Brief string
	// Rule marks how the node came to exist ("imported" for pre-policy runs).
	Rule string
	// Backend is the backend the scheduler chose for the run; the claim records it, and
	// rows 16 and 17 read it ("" when none was recorded, as for an imported run).
	Backend string
	// StartHead and EndHead are the item-branch heads the run started and ended at
	// ("" when not recorded). They are kept in the execution note; see ReadHeads.
	StartHead string
	EndHead   string
}

func (s Stage) node() graphstore.Node {
	n := graphstore.Node{ID: NodeID(s.Attempt, s.StageID), Kind: s.Kind, Write: s.Write, Brief: s.Brief, Rule: s.Rule}
	if cmd, ok := commandNames[s.Kind]; ok {
		n.Command = cmd
	} else {
		n.Seat = s.Seat
		if n.Seat == "" {
			n.Seat = "work"
		}
	}
	return n
}

func ensureItem(ctx context.Context, gs *graphstore.SQLite, itemID string) (graphstore.ItemView, error) {
	v, err := gs.ReadItem(ctx, itemID, 0)
	if errors.Is(err, graphstore.ErrNoSuchItem) {
		if _, err := gs.CreateItem(ctx, graphstore.CreateItemRequest{
			RequestID: "create:" + itemID, ItemID: itemID, Definition: graphstore.Definition{Title: itemID},
		}); err != nil {
			return v, err
		}
		return gs.ReadItem(ctx, itemID, 0)
	}
	return v, err
}

func refusal(r graphstore.Result, err error) error {
	if err != nil {
		return err
	}
	if r.Refusal != nil {
		return r.Refusal
	}
	return nil
}

// doneLeaves are the finished nodes nothing is after yet, in order.
func doneLeaves(g graphstore.Graph) []graphstore.NodeID {
	has := map[graphstore.NodeID]bool{}
	for _, e := range g.Edges {
		if e.Type == graphstore.EdgeAfter {
			has[e.From] = true
		}
	}
	var out []graphstore.NodeID
	for _, id := range g.NodeIDs() {
		if g.Nodes[id].CurrentState() == graphstore.StateDone && !has[id] {
			out = append(out, id)
		}
	}
	return out
}

// Record adds the stage's node (after the item's finished leaves) when the graph lacks
// it, claims it for its run and ends it with ending. A node already ended is left as it
// is: a second ending is refused by the store and is not an error here.
func (w Writer) Record(ctx context.Context, s Stage, ending graphstore.Ending) error {
	if err := statedending.ValidateEnding(s.Kind, ending); err != nil {
		return err
	}
	gs, err := w.open(ctx, s.Seat)
	if err != nil {
		return err
	}
	defer gs.Close()
	return record(ctx, gs, s, ending)
}

func record(ctx context.Context, gs *graphstore.SQLite, s Stage, ending graphstore.Ending) error {
	v, err := ensureItem(ctx, gs, s.ItemID)
	if err != nil {
		return err
	}
	n := s.node()
	req := "rec:" + s.ItemID + ":" + string(n.ID)
	existing, have := v.Graph.Nodes[n.ID]
	if have && existing.CurrentState() == graphstore.StateDone {
		return nil
	}
	if !have {
		t := graphstore.TransformRequest{RequestID: req + ":add", ItemID: s.ItemID, Base: v.Revision, Rule: s.Rule, Add: []graphstore.Node{n}}
		for _, leaf := range doneLeaves(v.Graph) {
			t.AddEdges = append(t.AddEdges, graphstore.Edge{Type: graphstore.EdgeAfter, From: leaf, To: n.ID})
		}
		if err := refusal(gs.Transform(ctx, t)); err != nil {
			return err
		}
		if v, err = gs.ReadItem(ctx, s.ItemID, 0); err != nil {
			return err
		}
	}
	if existing.CurrentState() != graphstore.StateFixed {
		by := s.RunID
		if by == "" {
			by = "drain"
		}
		if err := refusal(gs.Claim(ctx, graphstore.ClaimRequest{
			RequestID: req + ":claim", ItemID: s.ItemID, NodeID: n.ID, Base: v.Revision, By: by,
			Chosen: graphstore.Chosen{Seat: n.Seat, Backend: s.Backend},
		})); err != nil {
			return err
		}
	}
	if s.StartHead != "" || s.EndHead != "" {
		if err := refusal(gs.Note(ctx, graphstore.NoteRequest{
			RequestID: req + ":heads", ItemID: s.ItemID, NodeID: n.ID,
			Note: graphstore.NoteRecord{Kind: graphstore.NoteSegment, Text: segmentText("", s.StartHead, s.EndHead)},
		})); err != nil {
			return err
		}
	}
	return refusal(gs.End(ctx, graphstore.EndRequest{RequestID: req + ":end", ItemID: s.ItemID, NodeID: n.ID, Ending: ending}))
}

// Execution is the data a command node holds about what it ran (R-GP1): the program,
// its arguments and result, kept on the node itself as a process segment.
type Execution struct {
	Run     string
	Command string
	Result  string
	// Backend is the backend the run was chosen on, recorded at the claim ("" for a
	// command node, which runs no model).
	Backend string
	// StartHead and EndHead are the item-branch heads the run started and ended at.
	StartHead string
	EndHead   string
}

// Execute runs a policy-added command node through the store's writer: it claims the
// fog node (take-in, gate run or land attempt) for run, attaches the execution data as a
// segment on the node and ends it with ending, whose cause the store checks against the
// kind's closed list. A node that is already done is left as it is.
func (w Writer) Execute(ctx context.Context, itemID string, id graphstore.NodeID, x Execution, ending graphstore.Ending) error {
	gs, err := w.open(ctx)
	if err != nil {
		return err
	}
	defer gs.Close()
	v, err := gs.ReadItem(ctx, itemID, 0)
	if err != nil {
		return err
	}
	n, ok := v.Graph.Nodes[id]
	if !ok {
		return fmt.Errorf("graphwire: item %s has no node %s", itemID, id)
	}
	if n.Kind != graphstore.KindResume && n.Kind != graphstore.KindFork && n.Kind != graphstore.KindBackendMove {
		if err := statedending.ValidateEnding(n.Kind, ending); err != nil {
			return err
		}
	}
	if n.CurrentState() == graphstore.StateDone {
		return nil
	}
	req := "exec:" + itemID + ":" + string(id)
	by := x.Run
	if by == "" {
		by = "drain"
	}
	if n.CurrentState() == graphstore.StateFog {
		if err := refusal(gs.Claim(ctx, graphstore.ClaimRequest{
			RequestID: req + ":claim", ItemID: itemID, NodeID: id, Base: v.Revision, By: by, Premises: n.Premises,
			Chosen: graphstore.Chosen{Backend: x.Backend},
		})); err != nil {
			return err
		}
	}
	text := segmentText(strings.TrimSpace(strings.Join([]string{"run " + x.Run, x.Command, x.Result}, "; ")), x.StartHead, x.EndHead)
	if err := refusal(gs.Note(ctx, graphstore.NoteRequest{
		RequestID: req + ":segment", ItemID: itemID, NodeID: id,
		Note: graphstore.NoteRecord{Kind: graphstore.NoteSegment, Text: text},
	})); err != nil {
		return err
	}
	return refusal(gs.End(ctx, graphstore.EndRequest{RequestID: req + ":end", ItemID: itemID, NodeID: id, Ending: ending}))
}

// Choice is what the scheduler fixes when it claims a fog node, before its run starts.
type Choice struct {
	Run     string
	Seat    string
	Backend string
	Model   string
	Effort  string
	// StartHead is the item-branch head the run starts from ("" when not known).
	StartHead string
}

// Claim fixes the fog node id for the run c describes, before the run starts. The claim
// records the seat, backend, model and effort in its Chosen; the run id and start head go
// in an execution note, which ReadHeads reads back. Claiming a node that is not in fog
// is refused by the store.
func (w Writer) Claim(ctx context.Context, itemID string, id graphstore.NodeID, c Choice) error {
	gs, err := w.open(ctx)
	if err != nil {
		return err
	}
	defer gs.Close()
	v, err := gs.ReadItem(ctx, itemID, 0)
	if err != nil {
		return err
	}
	n, ok := v.Graph.Nodes[id]
	if !ok {
		return fmt.Errorf("graphwire: item %s has no node %s", itemID, id)
	}
	by := c.Run
	if by == "" {
		by = "drain"
	}
	req := "claim:" + itemID + ":" + string(id)
	if err := refusal(gs.Claim(ctx, graphstore.ClaimRequest{
		RequestID: req + ":claim", ItemID: itemID, NodeID: id, Base: v.Revision, By: by, Premises: n.Premises,
		Chosen: graphstore.Chosen{Seat: c.Seat, Backend: c.Backend, Model: c.Model, Effort: c.Effort},
	})); err != nil {
		return err
	}
	return refusal(gs.Note(ctx, graphstore.NoteRequest{
		RequestID: req + ":segment", ItemID: itemID, NodeID: id,
		Note: graphstore.NoteRecord{Kind: graphstore.NoteSegment, Text: segmentText("run "+by, c.StartHead, "")},
	}))
}

// Heads prefixes: the execution note carries the item-branch heads as lines of its text.
const (
	startHeadPrefix = "start-head: "
	endHeadPrefix   = "end-head: "
)

// segmentText is an execution note's text: the first line (skipped when empty), then the
// start and end heads when they are known.
func segmentText(first, start, end string) string {
	var lines []string
	if first != "" {
		lines = append(lines, first)
	}
	if start != "" {
		lines = append(lines, startHeadPrefix+start)
	}
	if end != "" {
		lines = append(lines, endHeadPrefix+end)
	}
	return strings.Join(lines, "\n")
}

// ReadHeads reads back the start and end heads a node's execution notes recorded (the
// last of each kept). A node whose notes carry no heads reads as not recorded: both
// heads are "" and recorded is false.
func ReadHeads(n graphstore.Node) (start, end string, recorded bool) {
	for _, note := range n.Notes {
		if note.Kind != graphstore.NoteSegment {
			continue
		}
		for _, line := range strings.Split(note.Text, "\n") {
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, startHeadPrefix):
				start = strings.TrimPrefix(line, startHeadPrefix)
			case strings.HasPrefix(line, endHeadPrefix):
				end = strings.TrimPrefix(line, endHeadPrefix)
			}
		}
	}
	return start, end, start != "" || end != ""
}

// Apply evaluates the policy function over the item's graph and hands its
// transformation to the store's writer. It returns the waits the function derived.
// A refused transformation changes nothing and is returned as the error.
func (w Writer) Apply(ctx context.Context, itemID string, f graphpolicy.Facts) ([]graphpolicy.Wait, error) {
	waits, err := w.evaluate(ctx, itemID, f)
	if w.Report != nil {
		w.Report(itemID, waits, err)
	}
	return waits, err
}

func (w Writer) evaluate(ctx context.Context, itemID string, f graphpolicy.Facts) ([]graphpolicy.Wait, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return nil, err
	}
	defer gs.Close()
	if w.Foreign != nil {
		return applyForeign(ctx, gs, itemID, w.Foreign, f)
	}
	return apply(ctx, gs, itemID, f)
}

func apply(ctx context.Context, gs *graphstore.SQLite, itemID string, f graphpolicy.Facts) ([]graphpolicy.Wait, error) {
	v, err := gs.ReadItem(ctx, itemID, 0)
	if err != nil {
		return nil, err
	}
	t, waits := graphpolicy.Evaluate(v.Graph, f)
	if t.Empty() {
		return waits, nil
	}
	ids := make([]string, 0, len(t.Add)+len(t.Remove))
	for _, n := range t.Add {
		ids = append(ids, string(n.ID))
	}
	for _, id := range t.Remove {
		ids = append(ids, "-"+string(id))
	}
	sort.Strings(ids)
	return waits, refusal(gs.Transform(ctx, graphstore.TransformRequest{
		RequestID: fmt.Sprintf("policy:%s:%d:%s", itemID, v.Revision, strings.Join(ids, ",")),
		ItemID:    itemID, Base: v.Revision, Rule: t.Rule, Facts: t.Facts,
		Add: t.Add, AddEdges: t.AddEdges, Remove: t.Remove, RemoveEdges: t.RemoveEdges,
	}))
}

// Seed is policy rule row 2: it gives an item with no nodes its template, with a rewrite
// node ahead of it when f carries an intake finding. The item is created when absent. A
// graph that already has nodes is left alone.
func (w Writer) Seed(ctx context.Context, itemID string, f graphpolicy.Facts, t graphpolicy.Template) error {
	gs, err := w.open(ctx)
	if err != nil {
		return err
	}
	defer gs.Close()
	v, err := ensureItem(ctx, gs, itemID)
	if err != nil {
		return err
	}
	tr := graphpolicy.Seed(v.Graph, f, t)
	if tr.Empty() {
		return nil
	}
	return refusal(gs.Transform(ctx, graphstore.TransformRequest{
		RequestID: "seed:" + itemID, ItemID: itemID, Base: v.Revision,
		Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges,
	}))
}

// ReviseDefinition records a definition edit the node by committed on the item branch.
// It becomes the definition in force for the briefs, the judge and the gate that follow;
// the trunk's sync definition is kept apart (D-GP9). Sending the same edit again is a
// no-op, so a node that ends twice records one revision.
func (w Writer) ReviseDefinition(ctx context.Context, itemID string, by graphstore.NodeID, def graphstore.Definition) error {
	gs, err := w.open(ctx)
	if err != nil {
		return err
	}
	defer gs.Close()
	v, err := gs.ReadItem(ctx, itemID, 0)
	if err != nil {
		return err
	}
	return refusal(gs.ReviseItem(ctx, graphstore.ReviseItemRequest{
		RequestID: fmt.Sprintf("revise:%s:%s:%d", itemID, by, v.Revision),
		ItemID:    itemID, Base: v.Revision, By: by, Definition: def,
	}))
}

// RecordTrunkDefinition records the definition the trunk's sync produced. It is the
// definition in force only while no node has edited the definition on the item branch.
func (w Writer) RecordTrunkDefinition(ctx context.Context, itemID string, def graphstore.Definition) error {
	gs, err := w.open(ctx)
	if err != nil {
		return err
	}
	defer gs.Close()
	v, err := ensureItem(ctx, gs, itemID)
	if err != nil {
		return err
	}
	return refusal(gs.ReviseItem(ctx, graphstore.ReviseItemRequest{
		RequestID: fmt.Sprintf("trunk-definition:%s:%d", itemID, v.Revision),
		ItemID:    itemID, Base: v.Revision, Definition: def,
	}))
}

// DefinitionInForce reads the item's definition in force: what downstream briefs, the
// judge and the gate read.
func (w Writer) DefinitionInForce(ctx context.Context, itemID string) (graphstore.Definition, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return graphstore.Definition{}, err
	}
	defer gs.Close()
	v, err := gs.ReadItem(ctx, itemID, 0)
	return v.Definition, err
}

// ReadGraph reads an item's graph at its latest revision.
func (w Writer) ReadGraph(ctx context.Context, itemID string) (graphstore.Graph, error) {
	gs, err := w.open(ctx)
	if err != nil {
		return graphstore.Graph{}, err
	}
	defer gs.Close()
	v, err := gs.ReadItem(ctx, itemID, 0)
	return v.Graph, err
}

// ImportLegacyRuns imports the item's runs recorded in node_runs (and node_endings) as
// done nodes, one per run in order, marked as imported by their rule and brief. A run
// with no terminal outcome is skipped; a run already imported is left alone, so the
// import can run again; except names runs a caller records live. It returns how many
// nodes it added.
func (w Writer) ImportLegacyRuns(ctx context.Context, itemID string, except ...string) (int, error) {
	type legacy struct {
		attempt                               int
		node, run, outcome, seat, kind, cause string
		actor, evidence                       string
	}
	var runs []legacy
	st, err := store.Open(ctx, w.Path, true)
	if err != nil {
		return 0, err
	}
	err = st.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT r.attempt, r.node_id, r.run_id, r.outcome, COALESCE(r.seat,''),
			COALESCE(e.node_kind,''), COALESCE(e.cause,''), COALESCE(e.next_actor,''), COALESCE(e.evidence,'')
			FROM node_runs r LEFT JOIN node_endings e
			ON e.item_id=r.item_id AND e.attempt=r.attempt AND e.node_id=r.node_id
			WHERE r.item_id=? ORDER BY r.attempt, r.rowid`, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l legacy
			if err := rows.Scan(&l.attempt, &l.node, &l.run, &l.outcome, &l.seat, &l.kind, &l.cause, &l.actor, &l.evidence); err != nil {
				return err
			}
			runs = append(runs, l)
		}
		return rows.Err()
	})
	_ = st.Close()
	if err != nil && !isNoTable(err) {
		return 0, err
	}
	var seats []string
	for _, l := range runs {
		seats = append(seats, l.seat)
	}
	gs, err := w.open(ctx, seats...)
	if err != nil {
		return 0, err
	}
	defer gs.Close()
	added := 0
	skip := map[string]bool{}
	for _, r := range except {
		skip[r] = true
	}
	for _, l := range runs {
		if skip[l.run] {
			continue
		}
		kind := graphstore.Kind(l.kind)
		if kind == "" {
			kind = statedending.NodeKindForStage("", l.seat, "", l.node)
		}
		ending := graphstore.Ending{Cause: l.cause, NextActor: l.actor, Evidence: l.evidence}
		if l.cause == "" {
			var ok bool
			if ending, ok = statedending.EndingForOutcome(kind, l.outcome); !ok {
				continue
			}
		}
		s := Stage{
			ItemID: itemID, Attempt: l.attempt, StageID: l.node, RunID: l.run, Kind: kind, Seat: l.seat,
			Write: kind == graphstore.KindWork, Brief: "imported from run " + l.run, Rule: "imported",
		}
		if v, err := gs.ReadItem(ctx, itemID, 0); err == nil {
			if _, have := v.Graph.Nodes[NodeID(l.attempt, l.node)]; have {
				continue
			}
		}
		if err := statedending.ValidateEnding(kind, ending); err != nil {
			return added, fmt.Errorf("graphwire: import run %s: %w", l.run, err)
		}
		if err := record(ctx, gs, s, ending); err != nil {
			return added, fmt.Errorf("graphwire: import run %s: %w", l.run, err)
		}
		added++
	}
	return added, nil
}

func isNoTable(err error) bool {
	return err != nil && (errors.Is(err, sql.ErrNoRows) || strings.Contains(err.Error(), "no such table"))
}

// RecordGateRefusal records a live gate refusal on the item's graph: the fog gate run the
// policy function added after the producer's submission is claimed and ended `refused`
// with the gate's output, and policy row 9 then adds an uncounted resume of the producer
// carrying that output. When trunkMoved is set (the D-GP18 undeclared-at-tip path rebased
// the lane) the facts carry it, so R8 splices a take-in ahead of the resume. An item with
// no graph, or no fog gate run, is left alone: the graph is a projection of the loop and
// a refusal never fails the loop. Every call is one cycle; nothing counts cycles.
func (w Writer) RecordGateRefusal(ctx context.Context, itemID, runID, evidence string, trunkMoved bool) error {
	if _, err := w.ReadGraph(ctx, itemID); err != nil {
		if errors.Is(err, graphstore.ErrNoSuchItem) {
			return nil
		}
		return err
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{}); err != nil {
		return err
	}
	g, err := w.ReadGraph(ctx, itemID)
	if err != nil {
		return err
	}
	var gate graphstore.NodeID
	for _, id := range g.NodeIDs() {
		if n := g.Nodes[id]; n.Kind == graphstore.KindGateRun && n.CurrentState() == graphstore.StateFog {
			gate = id
			break
		}
	}
	if gate == "" {
		return nil
	}
	if err := w.Execute(ctx, itemID, gate, Execution{Run: runID, Command: "gate", Result: "refused"}, graphstore.Ending{Cause: "refused", Evidence: evidence}); err != nil {
		return err
	}
	_, err = w.Apply(ctx, itemID, graphpolicy.Facts{TrunkMoved: trunkMoved})
	return err
}
