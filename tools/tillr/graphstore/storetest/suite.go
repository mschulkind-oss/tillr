// Package storetest is the conformance suite every graphstore.Store implementation
// runs. An implementation passes by calling Run from its own test with a factory that
// opens a fresh, empty store under the policy the suite passes it.
package storetest

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// Factory opens a fresh, empty store that applies p, and closes it when t ends.
type Factory func(t *testing.T, p graphstore.Policy) graphstore.Store

// Policy is the policy the suite runs under.
func Policy() graphstore.Policy {
	return graphstore.NewPolicy([]string{"build", "design"}, []string{"gate", "land"}, []string{
		"backend-reopens",
		graphstore.FactTrunkGreen,
		graphstore.FactTrunkRed,
		graphstore.FactTrunkCheckDisabled,
		graphstore.FactOwnerRelease,
	})
}

var ctx = context.Background()

type fixture struct {
	t *testing.T
	s graphstore.Store
	n int
}

func (f *fixture) id() string {
	f.n++
	return fmt.Sprintf("req-%d", f.n)
}

func (f *fixture) ok(r graphstore.Result, err error) graphstore.Result {
	f.t.Helper()
	if err != nil {
		f.t.Fatalf("call failed: %v", err)
	}
	if !r.Applied {
		f.t.Fatalf("refused: %+v", r.Refusal)
	}
	return r
}

// no asserts a call was refused for reason ("" accepts any reason).
func (f *fixture) no(reason graphstore.Reason) func(graphstore.Result, error) graphstore.Result {
	return func(r graphstore.Result, err error) graphstore.Result {
		f.t.Helper()
		if err != nil {
			f.t.Fatalf("call failed: %v", err)
		}
		if r.Applied || r.Refusal == nil || (reason != "" && r.Refusal.Reason != reason) {
			f.t.Fatalf("want refusal %q, got %+v", reason, r)
		}
		return r
	}
}

func (f *fixture) item(item string) graphstore.Result {
	return f.ok(f.s.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: f.id(), ItemID: item, Definition: graphstore.Definition{Title: item}}))
}

func work(id string) graphstore.Node {
	return graphstore.Node{ID: graphstore.NodeID(id), Kind: graphstore.KindWork, Seat: "build", Write: true}
}

func (f *fixture) add(item string, base int64, nodes []graphstore.Node, edges ...graphstore.Edge) graphstore.Result {
	return f.ok(f.s.Transform(ctx, graphstore.TransformRequest{RequestID: f.id(), ItemID: item, Base: base, Rule: "r", Add: nodes, AddEdges: edges}))
}

func (f *fixture) read(item string) graphstore.ItemView {
	f.t.Helper()
	v, err := f.s.ReadItem(ctx, item, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

// Run runs every case against stores the factory opens.
func Run(t *testing.T, newStore Factory) {
	cases := []struct {
		name string
		run  func(*fixture)
	}{
		{"CreateItemAndReadItem", caseCreateRead},
		{"TransformAndStaleRefusal", caseTransform},
		{"RefusalIsRecordedWithoutAdvancingTheRevision", caseRefusalRecorded},
		{"ClaimEndAndNote", caseClaimEndNote},
		{"ReviseItem", caseRevise},
		{"DefinitionInForce", caseDefinitionInForce},
		{"ReadItemAtAnEarlierRevision", caseReadRevision},
		{"ListReadyNodesInRankOrder", caseReady},
		{"ChangeQueueAndReadQueue", caseQueue},
		{"RecordFact", caseFact},
		{"QueueGraphNodesAndFogChecks", caseQueueGraph},
		{"TrunkFactsRoundTrip", caseTrunkFacts},
		{"RequestIDDeduplicates", caseDedup},
		{"ConcurrentClaimHasOneWinner", caseConcurrentClaim},
		{"CursorReplay", caseCursor},
		{"WaitPast", caseWaitPast},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.run(&fixture{t: t, s: newStore(t, Policy())})
		})
	}
}

func caseCreateRead(f *fixture) {
	r := f.item("a")
	if r.Revision != 1 || r.Seq != 1 {
		f.t.Fatalf("created at revision %d seq %d", r.Revision, r.Seq)
	}
	v := f.read("a")
	if v.Revision != 1 || v.Definition.Title != "a" || len(v.Graph.Nodes) != 0 || v.Seq != 1 {
		f.t.Fatalf("view = %+v", v)
	}
	f.no("")(f.s.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: f.id(), ItemID: "a"}))
	if _, err := f.s.ReadItem(ctx, "missing", 0); err != graphstore.ErrNoSuchItem {
		f.t.Fatalf("read of a missing item: %v", err)
	}
	if _, err := f.s.ReadItem(ctx, "a", 99); err != graphstore.ErrNoSuchRevision {
		f.t.Fatalf("read of a missing revision: %v", err)
	}
	if _, err := f.s.CreateItem(ctx, graphstore.CreateItemRequest{ItemID: "z"}); err != graphstore.ErrNoRequestID {
		f.t.Fatalf("a write with no request id: %v", err)
	}
}

func caseTransform(f *fixture) {
	f.item("a")
	r := f.add("a", 1, []graphstore.Node{work("n1"), work("n2")}, graphstore.Edge{Type: graphstore.EdgeAfter, From: "n1", To: "n2"})
	if r.Revision != 2 {
		f.t.Fatalf("revision %d", r.Revision)
	}
	v := f.read("a")
	if len(v.Graph.Nodes) != 2 || len(v.Graph.Edges) != 1 || v.Graph.Nodes["n1"].Rule != "r" {
		f.t.Fatalf("graph = %+v", v.Graph)
	}
	f.no(graphstore.ReasonStale)(f.s.Transform(ctx, graphstore.TransformRequest{RequestID: f.id(), ItemID: "a", Base: 1, Add: []graphstore.Node{work("n3")}}))
	f.no("")(f.s.Transform(ctx, graphstore.TransformRequest{RequestID: f.id(), ItemID: "missing", Base: 0}))
	f.no(graphstore.ReasonUndeclared)(f.s.Transform(ctx, graphstore.TransformRequest{RequestID: f.id(), ItemID: "a", Base: 2, Add: []graphstore.Node{{ID: "n3", Kind: graphstore.KindWork, Seat: "nope"}}}))
	rep := work("n1")
	rep.Brief = "h"
	f.ok(f.s.Transform(ctx, graphstore.TransformRequest{RequestID: f.id(), ItemID: "a", Base: 2, Replace: []graphstore.Node{rep}}))
	f.ok(f.s.Transform(ctx, graphstore.TransformRequest{RequestID: f.id(), ItemID: "a", Base: 3, Remove: []graphstore.NodeID{"n2"}}))
	if v := f.read("a"); len(v.Graph.Nodes) != 1 || v.Graph.Nodes["n1"].Brief != "h" || len(v.Graph.Edges) != 0 {
		f.t.Fatalf("graph = %+v", v.Graph)
	}
}

// caseRefusalRecorded: every refusal is recorded as an event and none advances the
// item's revision.
func caseRefusalRecorded(f *fixture) {
	f.item("a")
	before := f.read("a").Revision
	head, _ := f.s.Head(ctx)
	r, err := f.s.Transform(ctx, graphstore.TransformRequest{RequestID: "stale", ItemID: "a", Base: 0})
	if err != nil || r.Applied || r.Refusal.Reason != graphstore.ReasonStale {
		f.t.Fatalf("result = %+v, %v", r, err)
	}
	if r.Seq <= head {
		f.t.Fatalf("a refusal is recorded: seq %d, head was %d", r.Seq, head)
	}
	if got := f.read("a").Revision; got != before {
		f.t.Fatalf("revision moved from %d to %d on a refusal", before, got)
	}
	evs, err := f.s.EventsSince(ctx, head, 0)
	if err != nil || len(evs) != 1 || evs[0].Kind != "refused" || evs[0].RequestID != "stale" || evs[0].Seq != r.Seq {
		f.t.Fatalf("events = %+v, %v", evs, err)
	}
}

func caseClaimEndNote(f *fixture) {
	f.item("a")
	f.add("a", 1, []graphstore.Node{work("n1"), work("n2")}, graphstore.Edge{Type: graphstore.EdgeAfter, From: "n1", To: "n2"})
	claim := func(node string, base int64, by string) (graphstore.Result, error) {
		return f.s.Claim(ctx, graphstore.ClaimRequest{RequestID: f.id(), ItemID: "a", NodeID: graphstore.NodeID(node), Base: base, By: by, Chosen: graphstore.Chosen{Seat: "build", Backend: "b"}})
	}
	f.no("")(claim("n2", 2, "w"))
	f.no(graphstore.ReasonNotRunning)(f.s.Note(ctx, graphstore.NoteRequest{RequestID: f.id(), ItemID: "a", NodeID: "n1", Note: graphstore.NoteRecord{Kind: graphstore.NoteProgress}}))
	r := f.ok(claim("n1", 2, "worker-1"))
	if r.Revision != 3 {
		f.t.Fatalf("revision %d", r.Revision)
	}
	if n := f.read("a").Graph.Nodes["n1"]; n.CurrentState() != graphstore.StateFixed || n.Claim == nil || n.Claim.By != "worker-1" {
		f.t.Fatalf("node = %+v", n)
	}
	n := f.ok(f.s.Note(ctx, graphstore.NoteRequest{RequestID: f.id(), ItemID: "a", NodeID: "n1", Note: graphstore.NoteRecord{Kind: graphstore.NoteProgress, Text: "half"}}))
	if n.Revision != 3 {
		f.t.Fatalf("a note advanced the revision to %d", n.Revision)
	}
	f.ok(f.s.Note(ctx, graphstore.NoteRequest{RequestID: f.id(), ItemID: "a", NodeID: "n1", Note: graphstore.NoteRecord{Kind: graphstore.NoteChild, Child: "kid"}}))
	if got := f.read("a").Graph.Nodes["n1"]; len(got.Notes) != 2 || len(got.Children) != 1 {
		f.t.Fatalf("node = %+v", got)
	}
	f.no(graphstore.ReasonEnding)(f.s.End(ctx, graphstore.EndRequest{RequestID: f.id(), ItemID: "a", NodeID: "n1", Ending: graphstore.Ending{Cause: "pass"}}))
	e := f.ok(f.s.End(ctx, graphstore.EndRequest{RequestID: f.id(), ItemID: "a", NodeID: "n1", Ending: graphstore.Ending{Cause: "submitted"}}))
	if e.Revision != 4 {
		f.t.Fatalf("revision %d", e.Revision)
	}
	f.no(graphstore.ReasonEnding)(f.s.End(ctx, graphstore.EndRequest{RequestID: f.id(), ItemID: "a", NodeID: "n1", Ending: graphstore.Ending{Cause: "submitted"}}))
	f.no(graphstore.ReasonNotRunning)(f.s.Note(ctx, graphstore.NoteRequest{RequestID: f.id(), ItemID: "a", NodeID: "n1", Note: graphstore.NoteRecord{Kind: graphstore.NoteProgress}}))
	f.ok(claim("n2", 4, "worker-2"))
}

func caseRevise(f *fixture) {
	f.item("a")
	r := f.ok(f.s.ReviseItem(ctx, graphstore.ReviseItemRequest{RequestID: f.id(), ItemID: "a", Base: 1, Definition: graphstore.Definition{Title: "b"}}))
	if r.Revision != 2 || f.read("a").Definition.Title != "b" {
		f.t.Fatalf("revise = %+v", r)
	}
	f.no(graphstore.ReasonStale)(f.s.ReviseItem(ctx, graphstore.ReviseItemRequest{RequestID: f.id(), ItemID: "a", Base: 1}))
	f.no(graphstore.ReasonNoSuchItem)(f.s.ReviseItem(ctx, graphstore.ReviseItemRequest{RequestID: f.id(), ItemID: "x", Base: 0}))
}

// caseDefinitionInForce: a branch edit by a rewrite node is the definition in force; a
// trunk sync definition stays apart and never replaces it (D-GP9).
func caseDefinitionInForce(f *fixture) {
	f.item("a")
	f.add("a", 1, []graphstore.Node{work("n1"), {ID: "rw", Kind: graphstore.KindRewrite, Seat: "build", Write: true}})
	rev := func(by graphstore.NodeID, title string) graphstore.Result {
		base := f.read("a").Revision
		return f.ok(f.s.ReviseItem(ctx, graphstore.ReviseItemRequest{RequestID: f.id(), ItemID: "a", Base: base, By: by, Definition: graphstore.Definition{Title: title}}))
	}
	rev("", "sync one")
	if d := f.read("a").Definition; d.Title != "sync one" || d.By != "" || d.Trunk == nil || d.Trunk.Title != "sync one" {
		f.t.Fatalf("trunk definition = %+v", d)
	}
	rev("rw", "branch rewrite")
	if d := f.read("a").Definition; d.Title != "branch rewrite" || d.By != "rw" || d.Trunk.Title != "sync one" {
		f.t.Fatalf("branch edit not in force: %+v", d)
	}
	rev("", "sync two")
	d := f.read("a").Definition
	if d.Title != "branch rewrite" || d.By != "rw" || d.Trunk == nil || d.Trunk.Title != "sync two" {
		f.t.Fatalf("sync replaced the branch edit or was not kept apart: %+v", d)
	}
	base := f.read("a").Revision
	f.no(graphstore.ReasonMalformed)(f.s.ReviseItem(ctx, graphstore.ReviseItemRequest{RequestID: f.id(), ItemID: "a", Base: base, By: "n1", Definition: graphstore.Definition{Title: "x"}}))
	f.no(graphstore.ReasonMalformed)(f.s.ReviseItem(ctx, graphstore.ReviseItemRequest{RequestID: f.id(), ItemID: "a", Base: base, By: "ghost", Definition: graphstore.Definition{Title: "x"}}))
	if got := f.read("a").Definition.Title; got != "branch rewrite" {
		f.t.Fatalf("refused edit changed the definition: %q", got)
	}
}

func caseReadRevision(f *fixture) {
	f.item("a")
	f.add("a", 1, []graphstore.Node{work("n1")})
	old, err := f.s.ReadItem(ctx, "a", 1)
	if err != nil || len(old.Graph.Nodes) != 0 || old.Revision != 1 {
		f.t.Fatalf("revision 1 = %+v, %v", old, err)
	}
	if now := f.read("a"); len(now.Graph.Nodes) != 1 || now.Revision != 2 {
		f.t.Fatalf("latest = %+v", now)
	}
}

func caseReady(f *fixture) {
	f.item("a")
	f.item("b")
	f.add("a", 1, []graphstore.Node{work("a1"), work("a2")}, graphstore.Edge{Type: graphstore.EdgeAfter, From: "a1", To: "a2"})
	f.add("b", 1, []graphstore.Node{work("b1")})
	ready, err := f.s.ListReadyNodes(ctx, 0)
	if err != nil || len(ready) != 2 || ready[0].ItemID != "a" || ready[0].NodeID != "a1" || ready[1].ItemID != "b" {
		f.t.Fatalf("ready = %+v, %v", ready, err)
	}
	if one, _ := f.s.ListReadyNodes(ctx, 1); len(one) != 1 || one[0].NodeID != "a1" {
		f.t.Fatalf("limit 1 = %+v", one)
	}
	q, _ := f.s.ReadQueue(ctx)
	f.ok(f.s.ChangeQueue(ctx, graphstore.ChangeQueueRequest{RequestID: f.id(), Base: q.Revision, Change: graphstore.QueueChange{SetRank: &graphstore.RankChange{ItemID: "b", Rank: -1}}}))
	if ready, _ = f.s.ListReadyNodes(ctx, 0); ready[0].ItemID != "b" {
		f.t.Fatalf("after ranking b first: %+v", ready)
	}
}

func caseQueue(f *fixture) {
	f.item("a")
	f.item("b")
	f.add("a", 1, []graphstore.Node{work("a1")})
	f.add("b", 1, []graphstore.Node{work("b1")})
	q, err := f.s.ReadQueue(ctx)
	if err != nil || q.Revision != 0 || len(q.Items) != 2 || q.Items[0].ItemID != "a" {
		f.t.Fatalf("queue = %+v, %v", q, err)
	}
	edge := &graphstore.QueueEdge{From: "a", To: "b"}
	f.no(graphstore.ReasonStale)(f.s.ChangeQueue(ctx, graphstore.ChangeQueueRequest{RequestID: f.id(), Base: 7, Change: graphstore.QueueChange{AddEdge: edge}}))
	r := f.ok(f.s.ChangeQueue(ctx, graphstore.ChangeQueueRequest{RequestID: f.id(), Base: 0, Facts: []string{"fact-x"}, Change: graphstore.QueueChange{AddEdge: edge}}))
	if r.Revision != 1 {
		f.t.Fatalf("queue revision %d", r.Revision)
	}
	if ready, _ := f.s.ListReadyNodes(ctx, 0); len(ready) != 1 || ready[0].ItemID != "a" {
		f.t.Fatalf("b is held by the edge: %+v", ready)
	}
	f.no(graphstore.ReasonCycle)(f.s.ChangeQueue(ctx, graphstore.ChangeQueueRequest{RequestID: f.id(), Base: 1, Change: graphstore.QueueChange{AddEdge: &graphstore.QueueEdge{From: "b", To: "a"}}}))
	f.ok(f.s.ChangeQueue(ctx, graphstore.ChangeQueueRequest{RequestID: f.id(), Base: 1, Change: graphstore.QueueChange{RemoveEdge: edge}}))
	// An item with a claimed node cannot gain an edge.
	f.ok(f.s.Claim(ctx, graphstore.ClaimRequest{RequestID: f.id(), ItemID: "b", NodeID: "b1", Base: 2, By: "w", Lane: "L1"}))
	f.no(graphstore.ReasonEdgeConstrains)(f.s.ChangeQueue(ctx, graphstore.ChangeQueueRequest{RequestID: f.id(), Base: 2, Change: graphstore.QueueChange{AddEdge: edge}}))
	q, _ = f.s.ReadQueue(ctx)
	if h, ok := q.LanesInUse["L1"]; !ok || h.ItemID != "b" || h.NodeID != "b1" {
		f.t.Fatalf("lanes in use = %+v", q.LanesInUse)
	}
	f.no(graphstore.ReasonLaneInUse)(f.s.Claim(ctx, graphstore.ClaimRequest{RequestID: f.id(), ItemID: "a", NodeID: "a1", Base: 2, By: "w2", Lane: "L1"}))
}

func caseFact(f *fixture) {
	f.no(graphstore.ReasonFactKind)(f.s.RecordFact(ctx, graphstore.RecordFactRequest{RequestID: f.id(), Kind: "undeclared", Value: "x"}))
	r := f.ok(f.s.RecordFact(ctx, graphstore.RecordFactRequest{RequestID: f.id(), Kind: "backend-reopens", Subject: "claude", Value: "9:00"}))
	f.ok(f.s.RecordFact(ctx, graphstore.RecordFactRequest{RequestID: f.id(), Kind: "backend-reopens", Subject: "claude", Value: "10:00"}))
	q, _ := f.s.ReadQueue(ctx)
	if len(q.Facts) != 1 || q.Facts[0].Value != "10:00" || q.Facts[0].Seq <= r.Seq {
		f.t.Fatalf("facts = %+v", q.Facts)
	}
}

func caseDedup(f *fixture) {
	f.item("a")
	req := graphstore.TransformRequest{RequestID: "same", ItemID: "a", Base: 1, Add: []graphstore.Node{work("n1")}}
	first := f.ok(f.s.Transform(ctx, req))
	head, _ := f.s.Head(ctx)
	again, err := f.s.Transform(ctx, req)
	if err != nil || again.Seq != first.Seq || again.Revision != first.Revision || !again.Applied {
		f.t.Fatalf("second answer %+v, first %+v, %v", again, first, err)
	}
	if h, _ := f.s.Head(ctx); h != head {
		f.t.Fatalf("a repeated request wrote: head %d -> %d", head, h)
	}
	// A repeated refusal answers with the first refusal, not a second record.
	bad := graphstore.TransformRequest{RequestID: "bad", ItemID: "a", Base: 1}
	r1, _ := f.s.Transform(ctx, bad)
	h1, _ := f.s.Head(ctx)
	r2, _ := f.s.Transform(ctx, bad)
	if r1.Refusal == nil || r2.Refusal == nil || r1.Seq != r2.Seq || r1.Refusal.Reason != r2.Refusal.Reason {
		f.t.Fatalf("refusals %+v %+v", r1, r2)
	}
	if h2, _ := f.s.Head(ctx); h2 != h1 {
		f.t.Fatal("a repeated refusal wrote")
	}
	// The same id on a different call still answers the first.
	other, _ := f.s.End(ctx, graphstore.EndRequest{RequestID: "same", ItemID: "a", NodeID: "n1", Ending: graphstore.Ending{Cause: "submitted"}})
	if other.Seq != first.Seq {
		f.t.Fatalf("same request id answered %+v", other)
	}
}

func caseConcurrentClaim(f *fixture) {
	f.item("a")
	f.add("a", 1, []graphstore.Node{work("n1")})
	const claimers = 8
	results := make([]graphstore.Result, claimers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < claimers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r, err := f.s.Claim(ctx, graphstore.ClaimRequest{RequestID: fmt.Sprintf("c%d", i), ItemID: "a", NodeID: "n1", Base: 2, By: fmt.Sprintf("w%d", i)})
			if err != nil {
				f.t.Error(err)
			}
			results[i] = r
		}()
	}
	close(start)
	wg.Wait()
	winner := -1
	for i, r := range results {
		if r.Applied {
			if winner >= 0 {
				f.t.Fatalf("claimers %d and %d both won", winner, i)
			}
			winner = i
		}
	}
	if winner < 0 {
		f.t.Fatal("no claimer won")
	}
	for i, r := range results {
		if i == winner {
			continue
		}
		if r.Refusal == nil || r.Refusal.Holder == nil || r.Refusal.Holder.By != fmt.Sprintf("w%d", winner) {
			f.t.Fatalf("loser %d was not told the winner: %+v", i, r.Refusal)
		}
	}
	if f.read("a").Revision != 3 {
		f.t.Fatalf("revision %d after one claim", f.read("a").Revision)
	}
}

func caseCursor(f *fixture) {
	if h, err := f.s.Head(ctx); err != nil || h != 0 {
		f.t.Fatalf("empty store head %d, %v", h, err)
	}
	if evs, err := f.s.EventsSince(ctx, 0, 0); err != nil || len(evs) != 0 {
		f.t.Fatalf("empty store events %+v, %v", evs, err)
	}
	f.item("a")
	f.add("a", 1, []graphstore.Node{work("n1")})
	f.ok(f.s.Claim(ctx, graphstore.ClaimRequest{RequestID: f.id(), ItemID: "a", NodeID: "n1", Base: 2, By: "w"}))
	head, _ := f.s.Head(ctx)
	if head != 3 {
		f.t.Fatalf("head %d", head)
	}
	all, err := f.s.EventsSince(ctx, 0, 0)
	if err != nil || len(all) != 3 {
		f.t.Fatalf("events %+v, %v", all, err)
	}
	for i, e := range all {
		if e.Seq != int64(i+1) {
			f.t.Fatalf("event %d has seq %d", i, e.Seq)
		}
	}
	if all[0].Kind != "item.created" || all[1].Kind != "graph.transformed" || all[2].Kind != "node.claimed" || all[2].NodeID != "n1" || all[2].Revision != 3 {
		f.t.Fatalf("events %+v", all)
	}
	tail, _ := f.s.EventsSince(ctx, 1, 0)
	if len(tail) != 2 || tail[0].Seq != 2 {
		f.t.Fatalf("resume after 1: %+v", tail)
	}
	if one, _ := f.s.EventsSince(ctx, 0, 1); len(one) != 1 || one[0].Seq != 1 {
		f.t.Fatalf("limit 1: %+v", one)
	}
	if none, _ := f.s.EventsSince(ctx, head, 0); len(none) != 0 {
		f.t.Fatalf("past the head: %+v", none)
	}
}

func caseWaitPast(f *fixture) {
	f.item("a")
	head, _ := f.s.Head(ctx)
	if got, err := f.s.WaitPast(ctx, head-1); err != nil || got != head {
		f.t.Fatalf("already past: %d, %v", got, err)
	}
	done := make(chan int64, 1)
	go func() {
		got, err := f.s.WaitPast(ctx, head)
		if err != nil {
			f.t.Error(err)
		}
		done <- got
	}()
	select {
	case got := <-done:
		f.t.Fatalf("WaitPast returned %d before a write", got)
	case <-time.After(100 * time.Millisecond):
	}
	f.item("b")
	select {
	case got := <-done:
		if got <= head {
			f.t.Fatalf("WaitPast returned %d, head was %d", got, head)
		}
	case <-time.After(5 * time.Second):
		f.t.Fatal("WaitPast did not wake on a write")
	}
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	h, _ := f.s.Head(ctx)
	if _, err := f.s.WaitPast(cctx, h); err == nil {
		f.t.Fatal("WaitPast ignored its context")
	}
}

func caseQueueGraph(f *fixture) {
	// Item graph + item ListReadyNodes remain isolated from queue-graph nodes.
	f.item("a")
	f.add("a", 1, []graphstore.Node{work("n1")})

	// Item Transform refuses queue-only kinds.
	f.no(graphstore.ReasonMalformed)(f.s.Transform(ctx, graphstore.TransformRequest{
		RequestID: f.id(), ItemID: "a", Base: 2,
		Add: []graphstore.Node{{ID: "bad-proof", Kind: graphstore.KindProof}},
	}))

	fullProof := graphstore.QueueNode{
		ID:      "proof-full",
		Kind:    graphstore.KindProof,
		Command: "gate",
		Proof:   &graphstore.ProofSpec{Mode: "full", CommitSHA: "tip-1", Checks: []string{"k1", "k2"}},
	}
	bisectProof := graphstore.QueueNode{
		ID:   "proof-bisect",
		Kind: graphstore.KindProof,
		Proof: &graphstore.ProofSpec{
			Mode: "bisect", CommitSHA: "mid-1", Checks: []string{"k2"},
			BisectCheck: "k2", GreenSHA: "green-0", RedSHA: "tip-1", ParentProofID: "proof-full", CandidateLandingID: "land-1",
		},
	}
	qPlan := graphstore.QueueNode{ID: "qplan-1", Kind: graphstore.KindQueuePlan, Seat: "design"}
	revertNode := graphstore.QueueNode{
		ID:      "rev-1",
		Kind:    graphstore.KindLandAttempt,
		Command: "land",
		Revert: &graphstore.RevertSpec{
			Target: "revert", CheckID: "k2", AttributedLandingID: "land-1",
			AttributedItemID: "item-1", AttributedCommitSHA: "mid-1", BaseTipSHA: "tip-1",
		},
	}

	// TransformQueue request-id idempotency.
	tReq := graphstore.TransformQueueRequest{
		RequestID: "tq-1",
		Base:      0,
		Rule:      "r-queue",
		Add:       []graphstore.QueueNode{fullProof, bisectProof, qPlan, revertNode},
		AddEdges:  []graphstore.Edge{{Type: graphstore.EdgeAfter, From: "proof-full", To: "proof-bisect"}},
	}
	first := f.ok(f.s.TransformQueue(ctx, tReq))
	again := f.ok(f.s.TransformQueue(ctx, tReq))
	if again.Seq != first.Seq || again.Revision != first.Revision {
		f.t.Fatalf("TransformQueue dedup mismatch: first=%+v again=%+v", first, again)
	}

	// Queue nodes never appear in item ListReadyNodes.
	ready, err := f.s.ListReadyNodes(ctx, 0)
	if err != nil || len(ready) != 1 || ready[0].ItemID != "a" || ready[0].NodeID != "n1" {
		f.t.Fatalf("ListReadyNodes polluted: %+v, %v", ready, err)
	}

	// Cannot claim bisect before proof-full is done.
	f.no(graphstore.ReasonClaim)(f.s.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{
		RequestID: f.id(), NodeID: "proof-bisect", Base: first.Revision, By: "drain",
	}))

	// Claim proof-full.
	cRes := f.ok(f.s.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{
		RequestID: f.id(), NodeID: "proof-full", Base: first.Revision, By: "drain", Lane: "L-proof",
	}))
	// Fixed proof node cannot be modified or removed.
	badMod := fullProof
	badMod.Proof = &graphstore.ProofSpec{Mode: "full", CommitSHA: "other", Checks: []string{"k1"}}
	f.no(graphstore.ReasonFixedField)(f.s.TransformQueue(ctx, graphstore.TransformQueueRequest{
		RequestID: f.id(), Base: cRes.Revision, Replace: []graphstore.QueueNode{badMod},
	}))

	// NoteQueueNode preserves NoteProgress and NoteException without advancing queue revision.
	n1 := f.ok(f.s.NoteQueueNode(ctx, graphstore.NoteQueueNodeRequest{
		RequestID: f.id(), NodeID: "proof-full",
		Note: graphstore.NoteRecord{
			Kind:     graphstore.NoteProgress,
			Progress: &graphstore.ProofProgressNote{CheckID: "k1", Status: "pass", OutputHash: "h1"},
		},
	}))
	n2 := f.ok(f.s.NoteQueueNode(ctx, graphstore.NoteQueueNodeRequest{
		RequestID: f.id(), NodeID: "proof-full",
		Note: graphstore.NoteRecord{
			Kind:      graphstore.NoteException,
			Exception: &graphstore.ExceptionNote{Observation: "no-verdict: restart", InterruptedChecks: []string{"k2"}},
		},
	}))
	if n1.Revision != cRes.Revision || n2.Revision != cRes.Revision {
		f.t.Fatalf("NoteQueueNode changed revision: %d -> %d / %d", cRes.Revision, n1.Revision, n2.Revision)
	}

	// EndQueueNode refuses "no-verdict" under check 8, then accepts red with structured outputs.
	f.no(graphstore.ReasonEnding)(f.s.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: f.id(), NodeID: "proof-full",
		Ending: graphstore.Ending{Cause: "no-verdict"},
	}))
	eRes := f.ok(f.s.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: f.id(), NodeID: "proof-full",
		Ending: graphstore.Ending{
			Cause: "red",
			Proof: &graphstore.ProofEnding{
				CommitSHA:     "tip-1",
				PassingChecks: []string{"k1"},
				FailingChecks: []graphstore.ProofCheckOutput{{CheckID: "k2", OutputHash: "h2", OutputExcerpt: "failed", Reads: []string{"tools/"}}},
			},
		},
	}))

	// Claim and end bisect (green), qplan (proposed), and revert (refused).
	_ = f.ok(f.s.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{
		RequestID: f.id(), NodeID: "proof-bisect", Base: eRes.Revision, By: "drain",
	}))
	bEnd := f.ok(f.s.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: f.id(), NodeID: "proof-bisect",
		Ending: graphstore.Ending{
			Cause: "green",
			Proof: &graphstore.ProofEnding{CommitSHA: "mid-1", ChecksPassed: []string{"k2"}, OutputHashes: map[string]string{"k2": "h-ok"}},
		},
	}))
	_ = f.ok(f.s.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{
		RequestID: f.id(), NodeID: "qplan-1", Base: bEnd.Revision, By: "planner",
	}))
	qEnd := f.ok(f.s.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: f.id(), NodeID: "qplan-1",
		Ending: graphstore.Ending{Cause: "proposed", Evidence: "ranked"},
	}))
	_ = f.ok(f.s.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{
		RequestID: f.id(), NodeID: "rev-1", Base: qEnd.Revision, By: "lander",
	}))
	f.ok(f.s.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: f.id(), NodeID: "rev-1",
		Ending: graphstore.Ending{Cause: "refused", Evidence: "check-k-still-fails"},
	}))

	q, err := f.s.ReadQueue(ctx)
	if err != nil {
		f.t.Fatalf("ReadQueue: %v", err)
	}
	if len(q.Nodes) != 4 || len(q.NodeEdges) != 1 {
		f.t.Fatalf("ReadQueue nodes/edges = %d/%d, want 4/1", len(q.Nodes), len(q.NodeEdges))
	}
	byID := map[graphstore.NodeID]graphstore.QueueNode{}
	for _, n := range q.Nodes {
		byID[n.ID] = n
	}
	if pf := byID["proof-full"]; pf.State != graphstore.StateDone || len(pf.Notes) != 2 || pf.Notes[0].Kind != graphstore.NoteProgress || pf.Notes[1].Kind != graphstore.NoteException || pf.Ending == nil || pf.Ending.Proof == nil || len(pf.Ending.Proof.FailingChecks) != 1 {
		f.t.Fatalf("proof-full round-trip = %+v", pf)
	}
	if pb := byID["proof-bisect"]; pb.State != graphstore.StateDone || pb.Proof == nil || pb.Proof.Mode != "bisect" || pb.Ending == nil || pb.Ending.Cause != "green" {
		f.t.Fatalf("proof-bisect round-trip = %+v", pb)
	}
	if rv := byID["rev-1"]; rv.State != graphstore.StateDone || rv.Revert == nil || rv.Revert.Target != "revert" || rv.Ending == nil || rv.Ending.Cause != "refused" {
		f.t.Fatalf("rev-1 round-trip = %+v", rv)
	}
}

func caseTrunkFacts(f *fixture) {
	greenReq, err := graphstore.NewTrunkGreenFactRequest(f.id(), "main", graphstore.TrunkGreenFact{
		CommitSHA: "sha-green", ProofNodeID: "p-1", ProvedSeq: 12,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.ok(f.s.RecordFact(ctx, greenReq))

	redReq, err := graphstore.NewTrunkRedFactRequest(f.id(), graphstore.TrunkRedFact{
		CheckID: "chk-a", Status: graphstore.TrunkRedStatusCleared,
		RedCommitSHA: "sha-red", ProofNodeID: "p-2", OutputHash: "h-red",
		Reads: []string{"tools/"}, Attribution: graphstore.AttributionAttributed,
		AttributedLandingID: "land-1", AttributedItemID: "item-1", AttributedCommitSHA: "sha-red",
		RemedyKind: graphstore.RemedyMechanic, RemedyItemID: "mech-1",
		OpenedSeq: 15, ClearedSeq: 22,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.ok(f.s.RecordFact(ctx, redReq))

	wrongJudgeReq, err := graphstore.NewTrunkRedFactRequest(f.id(), graphstore.TrunkRedFact{
		CheckID: "chk-b", Status: graphstore.TrunkRedStatusRed,
		RedCommitSHA: "sha-red2", ProofNodeID: "p-3",
		Attribution: graphstore.AttributionWrongJudge, RemedyKind: graphstore.RemedyNone,
		OpenedSeq: 25,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.ok(f.s.RecordFact(ctx, wrongJudgeReq))

	disReq, err := graphstore.NewTrunkCheckDisabledFactRequest(f.id(), graphstore.TrunkCheckDisabledFact{
		CheckID: "chk-flaky", Disabled: true, ContradictedCommitSHA: "sha-red",
		RedProofNodeID: "p-2", GreenProofNodeID: "p-4", DefectItemID: "def-1",
		Reason: "contradicted-flaky",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.ok(f.s.RecordFact(ctx, disReq))

	relReq, err := graphstore.NewOwnerReleaseFactRequest(f.id(), graphstore.OwnerReleaseFact{
		ItemID: "item-2", CheckID: "chk-b", Reason: "owner approved", CommitSHA: "sha-red2",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.ok(f.s.RecordFact(ctx, relReq))

	q, err := f.s.ReadQueue(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	greens, err := graphstore.TrunkGreenFacts(q.Facts)
	if err != nil || greens["main"].CommitSHA != "sha-green" || greens["main"].ProvedSeq != 12 {
		f.t.Fatalf("greens = %+v, %v", greens, err)
	}
	reds, err := graphstore.TrunkRedFacts(q.Facts)
	if err != nil || len(reds) != 2 || reds[0].RemedyKind != graphstore.RemedyMechanic || reds[1].Attribution != graphstore.AttributionWrongJudge {
		f.t.Fatalf("reds = %+v, %v", reds, err)
	}
	dis, err := graphstore.TrunkCheckDisabledFacts(q.Facts)
	if err != nil || !dis["chk-flaky"].Disabled || dis["chk-flaky"].DefectItemID != "def-1" {
		f.t.Fatalf("disabled = %+v, %v", dis, err)
	}
	rels, err := graphstore.OwnerReleaseFacts(q.Facts)
	if err != nil || len(rels) != 1 || rels[0].Reason != "owner approved" {
		f.t.Fatalf("releases = %+v, %v", rels, err)
	}
}
