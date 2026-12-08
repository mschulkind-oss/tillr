package trials

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// Trial3 walks every act of tillr-storage.md Section 4.2 that touches two items, or an
// item and the queue, as single-log writes, kills the writer between every pair of
// writes, evaluates the act again with the same request ids, and compares the store with
// the one an uninterrupted run left.
type Trial3 struct {
	Acts            []ActRow `json:"acts"`
	KillPoints      int      `json:"kill_points"`
	Counterexamples int      `json:"counterexamples"`
}

// ActRow is one act on one structure.
type ActRow struct {
	Structure string `json:"structure"`
	Act       string `json:"act"`
	Writes    int    `json:"writes"`
	// Kills is the number of points a kill was tried at: after each write.
	Kills     int `json:"kill_points"`
	Converged int `json:"converged"`
	// Between is what the store held after the first write and a kill, before the act ran
	// again: the state the design's table calls "a kill between them leaves".
	Between string `json:"state_after_first_write_and_kill"`
}

type actStep func(ctx context.Context, st graphstore.Store) (graphstore.Result, error)

type act struct {
	name  string
	setup []actStep
	steps []actStep
}

func workNode(id string) graphstore.Node {
	return graphstore.Node{ID: graphstore.NodeID(id), Kind: graphstore.KindWork, Seat: "build", Write: true}
}

func landNode(id string) graphstore.Node {
	return graphstore.Node{ID: graphstore.NodeID(id), Kind: graphstore.KindLandAttempt, Command: "land"}
}

func revOf(ctx context.Context, st graphstore.Store, item string) int64 {
	v, err := st.ReadItem(ctx, item, 0)
	if err != nil {
		return -1
	}
	return v.Revision
}

func qrevOf(ctx context.Context, st graphstore.Store) int64 {
	q, err := st.ReadQueue(ctx)
	if err != nil {
		return -1
	}
	return q.Revision
}

func create(id, item, body string) actStep {
	return func(ctx context.Context, st graphstore.Store) (graphstore.Result, error) {
		return st.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: id, ItemID: item, Definition: graphstore.Definition{Title: item, Body: body}})
	}
}

func plan(id, item string, nodes ...graphstore.Node) actStep {
	return func(ctx context.Context, st graphstore.Store) (graphstore.Result, error) {
		return st.Transform(ctx, graphstore.TransformRequest{RequestID: id, ItemID: item, Base: revOf(ctx, st, item), Rule: "r", Add: nodes})
	}
}

func claim(id, item, node, lane string) actStep {
	return func(ctx context.Context, st graphstore.Store) (graphstore.Result, error) {
		return st.Claim(ctx, graphstore.ClaimRequest{RequestID: id, ItemID: item, NodeID: graphstore.NodeID(node), Base: revOf(ctx, st, item), By: "w", Lane: lane})
	}
}

func end(id, item, node, cause string) actStep {
	return func(ctx context.Context, st graphstore.Store) (graphstore.Result, error) {
		return st.End(ctx, graphstore.EndRequest{RequestID: id, ItemID: item, NodeID: graphstore.NodeID(node), Ending: graphstore.Ending{Cause: cause}})
	}
}

func revise(id, item, body string) actStep {
	return func(ctx context.Context, st graphstore.Store) (graphstore.Result, error) {
		return st.ReviseItem(ctx, graphstore.ReviseItemRequest{RequestID: id, ItemID: item, Base: revOf(ctx, st, item), Definition: graphstore.Definition{Title: item, Body: body}})
	}
}

func queue(id string, c graphstore.QueueChange, facts ...string) actStep {
	return func(ctx context.Context, st graphstore.Store) (graphstore.Result, error) {
		return st.ChangeQueue(ctx, graphstore.ChangeQueueRequest{RequestID: id, Base: qrevOf(ctx, st), Facts: facts, Change: c})
	}
}

func fact(id, kind, subject, value string) actStep {
	return func(ctx context.Context, st graphstore.Store) (graphstore.Result, error) {
		return st.RecordFact(ctx, graphstore.RecordFactRequest{RequestID: id, Kind: kind, Subject: subject, Value: value})
	}
}

func note(id, item, node, child string) actStep {
	return func(ctx context.Context, st graphstore.Store) (graphstore.Result, error) {
		return st.Note(ctx, graphstore.NoteRequest{RequestID: id, ItemID: item, NodeID: graphstore.NodeID(node), Note: graphstore.NoteRecord{Kind: graphstore.NoteChild, Child: graphstore.NodeID(child)}})
	}
}

func rank(item string, r int64) graphstore.QueueChange {
	return graphstore.QueueChange{SetRank: &graphstore.RankChange{ItemID: item, Rank: r}}
}

func edge(from, to string) graphstore.QueueChange {
	return graphstore.QueueChange{AddEdge: &graphstore.QueueEdge{From: from, To: to}}
}

// acts is every act of the table of Section 4.2, in its order.
func acts() []act {
	return []act{
		{name: "landing",
			setup: []actStep{create("s/1", "a", ""), plan("s/2", "a", landNode("land"))},
			steps: []actStep{claim("land/claim", "a", "land", ""), end("land/end", "a", "land", "landed")}},
		{name: "close against land",
			setup: []actStep{create("s/1", "a", ""), plan("s/2", "a", landNode("land")), claim("s/3", "a", "land", "")},
			steps: []actStep{revise("close/revise", "a", "closed")}},
		{name: "running-agent limit and checkout ownership",
			setup: []actStep{create("s/1", "a", ""), plan("s/2", "a", workNode("n1"), workNode("n2"))},
			steps: []actStep{claim("lane/claim", "a", "n1", "lane-1")}},
		{name: "filing an item with an after prerequisite",
			setup: []actStep{create("s/1", "a", "")},
			steps: []actStep{create("file/create", "b", "after a"), queue("file/queue", edge("a", "b"), "a:open")}},
		{name: "splitting an item into parts",
			setup: []actStep{create("s/1", "p", "")},
			steps: []actStep{create("split/c1", "p-1", "split_from=p"), create("split/c2", "p-2", "split_from=p"),
				queue("split/queue", rank("p-1", 0)), revise("split/parent", "p", "split into p-1 and p-2")}},
		{name: "an inter-item edge or queue-plan proposal",
			setup: []actStep{create("s/1", "a", ""), create("s/2", "b", ""), plan("s/3", "a", workNode("planner")), claim("s/4", "a", "planner", "")},
			steps: []actStep{end("edge/end", "a", "planner", "submitted"), queue("edge/queue", edge("a", "b"), "planner:a")}},
		{name: "proof failure to a mechanic item",
			setup: []actStep{create("s/1", "a", "")},
			steps: []actStep{fact("proof/fact", "proof", "a", "red"), create("proof/fixer", "fixer", "fix the trunk"), queue("proof/queue", rank("fixer", 0), "proof:a")}},
		{name: "early design landing and companion sync",
			setup: []actStep{create("s/1", "d", ""), plan("s/2", "d", workNode("design")), claim("s/3", "d", "design", "")},
			steps: []actStep{end("sync/end", "d", "design", "submitted"), create("sync/t1", "d-t1", "companion"), create("sync/t2", "d-t2", "companion"), queue("sync/queue", rank("d-t2", 0))}},
		{name: "hoisting a dispatched child subagent",
			setup: []actStep{create("s/1", "parent", ""), plan("s/2", "parent", workNode("n1")), claim("s/3", "parent", "n1", "")},
			steps: []actStep{create("hoist/child", "child", "hoisted from parent"), note("hoist/note", "parent", "n1", "child")}},
		{name: "filing a request linked to a watch alert",
			setup: nil,
			steps: []actStep{create("alert/create", "req", "linked_alerts=A1"), fact("alert/link", "alert-link", "req", "A1")}},
	}
}

func runSteps(ctx context.Context, st graphstore.Store, steps []actStep) error {
	for i, s := range steps {
		r, err := s(ctx, st)
		if err != nil {
			return err
		}
		if !r.Applied {
			return fmt.Errorf("write %d refused: %+v", i+1, r.Refusal)
		}
	}
	return nil
}

func eventKinds(ctx context.Context, st graphstore.Store, skip int) string {
	evs, err := st.EventsSince(ctx, 0, 0)
	if err != nil {
		return "unreadable: " + err.Error()
	}
	var kinds []string
	for i, ev := range evs {
		if i >= skip {
			kinds = append(kinds, ev.Kind)
		}
	}
	return strings.Join(kinds, ", ")
}

func (e *env) trial3(ctx context.Context) error {
	t := &Trial3{}
	e.res.Trial3 = t
	allActs := acts()
	structs := []string{StructL, StructB}
	type actState struct {
		structure string
		act       act
		want      string
		row       ActRow
		kResults  []killPointResult
	}
	states := make([]*actState, 0, len(structs)*len(allActs))
	type kpJob struct {
		state *actState
		k     int
	}
	var jobs []kpJob
	for _, structure := range structs {
		for _, a := range allActs {
			e.logf("trial 3 %s %s", structure, a.name)
			// The reference: the same act, uninterrupted, in process.
			rdir := e.dir("t3ref", structure)
			ref, rdone, err := OpenInProcess(ctx, structure, rdir)
			if err != nil {
				return err
			}
			if err := runSteps(ctx, ref, a.setup); err != nil {
				return fmt.Errorf("%s setup: %w", a.name, err)
			}
			if err := runSteps(ctx, ref, a.steps); err != nil {
				return fmt.Errorf("%s reference: %w", a.name, err)
			}
			want, err := Fingerprint(ctx, ref)
			rdone()
			if err != nil {
				return err
			}
			st := &actState{
				structure: structure,
				act:       a,
				want:      want,
				row:       ActRow{Structure: structure, Act: a.name, Writes: len(a.steps)},
				kResults:  make([]killPointResult, len(a.steps)),
			}
			states = append(states, st)
			for k := 1; k <= len(a.steps); k++ {
				jobs = append(jobs, kpJob{state: st, k: k})
			}
		}
	}

	workers := runtime.NumCPU()
	if workers > 6 {
		workers = 6
	}
	if workers < 1 {
		workers = 1
	}
	jobCh := make(chan kpJob, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				j.state.kResults[j.k-1] = e.runTrial3KillPoint(ctx, j.state.structure, j.state.act, j.state.want, j.k)
			}
		}()
	}
	wg.Wait()

	for _, st := range states {
		setupEvents := len(st.act.setup)
		_ = setupEvents
		for k, res := range st.kResults {
			if res.err != nil {
				return res.err
			}
			if k == 0 {
				st.row.Between = res.between
			}
			st.row.Kills++
			t.KillPoints++
			if res.counterexample {
				t.Counterexamples++
			} else {
				st.row.Converged++
			}
		}
		t.Acts = append(t.Acts, st.row)
	}
	return nil
}

type killPointResult struct {
	between        string
	counterexample bool
	err            error
}

func (e *env) runTrial3KillPoint(ctx context.Context, structure string, a act, want string, k int) killPointResult {
	var res killPointResult
	dir := e.dir("t3", structure)
	c := NewClient(ClientConfig{Dir: dir, Kind: structure, Idle: e.opt.Idle})
	if err := runSteps(ctx, c, a.setup); err != nil {
		killWriter(dir)
		res.err = fmt.Errorf("%s setup: %w", a.name, err)
		return res
	}
	if err := runSteps(ctx, c, a.steps[:k]); err != nil {
		killWriter(dir)
		res.err = fmt.Errorf("%s first %d writes: %w", a.name, k, err)
		return res
	}
	if k == 1 {
		res.between = eventKinds(ctx, c, len(a.setup))
	}
	killWriter(dir)
	// Evaluate the act again, whole, with the same request ids.
	if err := runSteps(ctx, c, a.steps); err != nil {
		killWriter(dir)
		e.violate("trial 3 %s %q: after a kill following write %d the act could not be evaluated again: %v", structure, a.name, k, err)
		res.counterexample = true
		return res
	}
	got, err := Fingerprint(ctx, c)
	killWriter(dir)
	if err != nil {
		res.err = err
		return res
	}
	if got != want {
		res.counterexample = true
		e.violate("trial 3 %s %q: after a kill following write %d the store differs from the uninterrupted run", structure, a.name, k)
	}
	return res
}
