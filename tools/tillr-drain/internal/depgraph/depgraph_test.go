package depgraph_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/depgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/vantage"
)

func TestProjectBlockersNestedSplitKeepsWaitsOutOfActionableLeaves(t *testing.T) {
	ready := depgraph.WaitItem{State: "in-queue", BuildReady: true}
	owner := depgraph.WaitItem{State: "in-queue", HoldReason: drainmodel.ReasonQuestionOpen, Mover: "owner"}
	// Even a build-ready hint cannot override an unresolved hold in the snapshot.
	design := depgraph.WaitItem{State: "in-queue", HoldReason: drainmodel.ReasonAwaitingReplan, Mover: "designer", BuildReady: true}
	closed := depgraph.WaitItem{State: "closed", BuildReady: true}
	graph := depgraph.ItemWaitGraph{
		Items: map[string]depgraph.WaitItem{
			"waiter": ready, "parent": ready, "nested": ready, "child": ready,
			"grandchild": ready, "owner": owner, "design": design,
			"landed":  {State: drainmodel.StateLanded, BuildReady: true},
			"settled": {State: "closed", SplitPartSettled: true, BuildReady: true},
			"closed":  closed, "optional": ready, "done-split": ready,
		},
		BlockedBy: map[string][]string{"waiter": {"parent", "done-split"}},
		RequiredParts: map[string][]string{
			"parent":     {"nested", "child", "owner"},
			"nested":     {"grandchild", "landed", "settled", "closed", "design"},
			"done-split": {"landed"},
		},
	}
	want := []depgraph.RootBlocker{
		{ItemID: "child", Path: []string{"waiter", "parent", "child"}, Item: ready, SplitLeaf: true},
		{ItemID: "closed", Path: []string{"waiter", "parent", "nested", "closed"}, Item: closed, SplitLeaf: true},
		{ItemID: "design", Path: []string{"waiter", "parent", "nested", "design"}, Item: design, SplitLeaf: true},
		{ItemID: "grandchild", Path: []string{"waiter", "parent", "nested", "grandchild"}, Item: ready, SplitLeaf: true},
		{ItemID: "owner", Path: []string{"waiter", "parent", "owner"}, Item: owner, SplitLeaf: true},
	}
	got := depgraph.ProjectBlockers(graph, "waiter")
	if !reflect.DeepEqual(got.Roots, want) {
		t.Errorf("Roots = %+v, want %+v", got.Roots, want)
	}
	if leaves := []depgraph.RootBlocker{want[0], want[3]}; !reflect.DeepEqual(got.ActionableSplitLeaves, leaves) {
		t.Errorf("ActionableSplitLeaves = %+v, want %+v", got.ActionableSplitLeaves, leaves)
	}
	if len(got.Cycles) != 0 {
		t.Errorf("Cycles = %+v, want none", got.Cycles)
	}
}

func TestProjectBlockersSharedRootsUseShortestThenLexicographicPath(t *testing.T) {
	ready := depgraph.WaitItem{State: "in-queue", BuildReady: true}
	graph := depgraph.ItemWaitGraph{
		Items: map[string]depgraph.WaitItem{
			"start": ready, "a": ready, "z": ready, "via": ready, "short": ready, "tied": ready,
		},
		BlockedBy: map[string][]string{
			"start": {"z", "a", "z"},
			"a":     {"via", "tied"},
			"via":   {"short"},
		},
		RequiredParts: map[string][]string{"z": {"tied", "short", "tied"}},
	}
	want := []depgraph.RootBlocker{
		{ItemID: "short", Path: []string{"start", "z", "short"}, Item: ready, SplitLeaf: true},
		{ItemID: "tied", Path: []string{"start", "a", "tied"}, Item: ready, SplitLeaf: true},
	}
	for range 2 {
		got := depgraph.ProjectBlockers(graph, "start")
		if !reflect.DeepEqual(got.Roots, want) || !reflect.DeepEqual(got.ActionableSplitLeaves, want) || len(got.Cycles) != 0 {
			t.Fatalf("ProjectBlockers = %+v, want roots and actionable leaves %+v, no cycles", got, want)
		}
		slices.Reverse(graph.BlockedBy["start"])
		slices.Reverse(graph.BlockedBy["a"])
		slices.Reverse(graph.RequiredParts["z"])
	}
}

func TestProjectBlockersReportsCyclesAlongsideOtherRoots(t *testing.T) {
	ready := depgraph.WaitItem{State: "in-queue", BuildReady: true}
	graph := depgraph.ItemWaitGraph{
		Items: map[string]depgraph.WaitItem{
			"start": ready, "a": ready, "b": ready, "self": ready, "leaf": ready, "ordinary": ready,
		},
		BlockedBy: map[string][]string{
			"start": {"self", "b", "ordinary"},
			"b":     {"a"},
			"self":  {"self"},
		},
		RequiredParts: map[string][]string{"a": {"leaf", "b", "missing"}},
	}
	wantRoots := []depgraph.RootBlocker{
		{ItemID: "leaf", Path: []string{"start", "b", "a", "leaf"}, Item: ready, SplitLeaf: true},
		{ItemID: "missing", Path: []string{"start", "b", "a", "missing"}, Missing: true},
		{ItemID: "ordinary", Path: []string{"start", "ordinary"}, Item: ready},
	}
	wantCycles := []depgraph.BlockerCycle{
		{Members: []string{"a", "b"}, Path: []string{"start", "b"}},
		{Members: []string{"self"}, Path: []string{"start", "self"}},
	}
	got := depgraph.ProjectBlockers(graph, "start")
	if !reflect.DeepEqual(got.Roots, wantRoots) || !reflect.DeepEqual(got.ActionableSplitLeaves, wantRoots[:1]) {
		t.Errorf("Projection = %+v, want roots %+v with only leaf actionable", got, wantRoots)
	}
	if !reflect.DeepEqual(got.Cycles, wantCycles) {
		t.Errorf("Cycles = %+v, want %+v", got.Cycles, wantCycles)
	}
	if got := depgraph.ProjectBlockers(graph, "leaf"); !reflect.DeepEqual(got, depgraph.BlockerProjection{}) {
		t.Errorf("ProjectBlockers(unblocked leaf) = %+v, want empty projection", got)
	}
}

func parseTestIndex(t *testing.T, rawJSON string) vantage.VantageIndex {
	t.Helper()
	idx := vantage.ParseIndex([]byte(rawJSON), "test-index")
	if err := idx.Err(); err != nil {
		t.Fatalf("ParseIndex: %v", err)
	}
	return idx
}

func TestResolveBlockedOnTargetChainAndExternalRoot(t *testing.T) {
	// 1. Multi-hop chain: docs/a.md#OQ-1 -> docs/b.md#OQ-2 -> external "owner-ready-to-run-a-round".
	raw := `{
		"index": {
			"documents": [
				{
					"path": "docs/a.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-1",
						"state": "open",
						"title": "Question A1",
						"blockedOn": [{"kind": "target", "raw": "./b.md#OQ-2", "target": "docs/b.md", "fragment": "OQ-2"}]
					}]
				},
				{
					"path": "docs/b.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-2",
						"state": "open",
						"title": "Question B2",
						"blockedOn": [{"kind": "external", "name": "owner-ready-to-run-a-round"}]
					}]
				},
				{
					"path": "docs/c.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-3",
						"state": "open",
						"title": "Question C3",
						"blockedOn": [{"kind": "external", "name": "taking-out-of-icebox"}]
					}]
				}
			]
		}
	}`
	idx := parseTestIndex(t, raw)
	r := depgraph.NewResolver(t.TempDir(), idx)

	res, err := r.EvaluateDocument("docs/a.md", nil)
	if err != nil {
		t.Fatalf("EvaluateDocument(a.md): %v", err)
	}
	if res.Reason != drainmodel.ReasonQuestionBlocked {
		t.Fatalf("Reason = %q, want %q", res.Reason, drainmodel.ReasonQuestionBlocked)
	}
	if !slices.Equal(res.TargetChain, []string{"docs/b.md#OQ-2"}) {
		t.Fatalf("TargetChain = %v, want [docs/b.md#OQ-2]", res.TargetChain)
	}
	if !slices.Equal(res.ExternalNames, []string{"owner-ready-to-run-a-round"}) {
		t.Fatalf("ExternalNames = %v, want [owner-ready-to-run-a-round]", res.ExternalNames)
	}
	if !strings.Contains(res.Why, "docs/b.md#OQ-2") || !strings.Contains(res.Why, "owner-ready-to-run-a-round") {
		t.Fatalf("Why = %q, want upstream target and external root", res.Why)
	}

	// Direct external blocker emits ReasonQuestionBlockedExternal with mover: owner.
	resC, err := r.EvaluateDocument("docs/c.md", nil)
	if err != nil {
		t.Fatalf("EvaluateDocument(c.md): %v", err)
	}
	if resC.Reason != drainmodel.ReasonQuestionBlockedExternal {
		t.Fatalf("Reason(c.md) = %q, want %q", resC.Reason, drainmodel.ReasonQuestionBlockedExternal)
	}
	if !strings.HasPrefix(resC.Mover, "owner;") || !strings.Contains(resC.Why, "taking-out-of-icebox") {
		t.Fatalf("c.md diagnostic = (Why=%q, Mover=%q), want owner mover and external name", resC.Why, resC.Mover)
	}

	// 2. OQ-DDQ2 Option A: answering docs/b.md#OQ-2 moves docs/a.md#OQ-1 from question-blocked
	// to question-open rather than lifting the hold past unanswered docs/a.md#OQ-1.
	rawAnsweredB := strings.Replace(raw, `"id": "OQ-2",`+"\n\t\t\t\t\t\t"+`"state": "open"`, `"id": "OQ-2",`+"\n\t\t\t\t\t\t"+`"state": "answered"`, 1)
	rawAnsweredB = strings.Replace(rawAnsweredB, `"state": "open",`+"\n\t\t\t\t\t\t"+`"title": "Question B2"`, `"state": "answered",`+"\n\t\t\t\t\t\t"+`"title": "Question B2"`, 1)
	idx2 := parseTestIndex(t, rawAnsweredB)
	r2 := depgraph.NewResolver(t.TempDir(), idx2)

	res2, err := r2.EvaluateDocument("docs/a.md", nil)
	if err != nil {
		t.Fatalf("EvaluateDocument(a.md after B#OQ-2 answered): %v", err)
	}
	if res2.Reason != drainmodel.ReasonQuestionOpen {
		t.Fatalf("after B#OQ-2 answered: Reason = %q, want %q (OQ-DDQ2 Option A)", res2.Reason, drainmodel.ReasonQuestionOpen)
	}
	if res2.QuestionID != "OQ-1" {
		t.Fatalf("QuestionID = %q, want OQ-1", res2.QuestionID)
	}
}

func TestDetectQuestionDependencyCycleWithoutLooping(t *testing.T) {
	// Cycle: docs/a.md#OQ-1 -> docs/b.md#OQ-2 -> docs/c.md#OQ-3 -> docs/a.md#OQ-1
	// Also docs/d.md#OQ-4 -> docs/b.md#OQ-2 (enters the cycle).
	raw := `{
		"index": {
			"documents": [
				{
					"path": "docs/a.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-1",
						"state": "open",
						"title": "Q1",
						"blockedOn": [{"kind": "target", "target": "docs/b.md", "fragment": "OQ-2"}]
					}]
				},
				{
					"path": "docs/b.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-2",
						"state": "open",
						"title": "Q2",
						"blockedOn": [{"kind": "target", "target": "docs/c.md", "fragment": "OQ-3"}]
					}]
				},
				{
					"path": "docs/c.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-3",
						"state": "open",
						"title": "Q3",
						"blockedOn": [{"kind": "target", "target": "docs/a.md", "fragment": "OQ-1"}]
					}]
				},
				{
					"path": "docs/d.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-4",
						"state": "open",
						"title": "Q4",
						"blockedOn": [{"kind": "target", "target": "docs/b.md", "fragment": "OQ-2"}]
					}]
				}
			]
		}
	}`
	idx := parseTestIndex(t, raw)
	r := depgraph.NewResolver(t.TempDir(), idx)

	for _, doc := range []string{"docs/a.md", "docs/b.md", "docs/c.md", "docs/d.md"} {
		res, err := r.EvaluateDocument(doc, nil)
		if err != nil {
			t.Fatalf("EvaluateDocument(%s): %v", doc, err)
		}
		if res.Reason != drainmodel.ReasonDependencyCycle {
			t.Fatalf("%s: Reason = %q, want %q", doc, res.Reason, drainmodel.ReasonDependencyCycle)
		}
		if len(res.CyclePath) < 3 || res.CyclePath[0] != res.CyclePath[len(res.CyclePath)-1] {
			t.Fatalf("%s: CyclePath = %v, want closed cycle", doc, res.CyclePath)
		}
		if !strings.HasPrefix(res.Mover, "owner") {
			t.Fatalf("%s: Mover = %q, want owner mover", doc, res.Mover)
		}
		if !strings.HasPrefix(res.Why, "cycle: ") {
			t.Fatalf("%s: Why = %q, want cycle path", doc, res.Why)
		}
	}
}

func TestMissingTargetAndMissingFragmentHoldWithDiagnostic(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/existing.md"), []byte("# Existing\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	raw := `{
		"index": {
			"documents": [
				{
					"path": "docs/missing-doc.md",
					"stage": "DESIGN",
					"dependsOn": [{"raw": "./does-not-exist.md", "target": "docs/does-not-exist.md", "fragment": null}]
				},
				{
					"path": "docs/missing-frag.md",
					"stage": "DESIGN",
					"dependsOn": [{"raw": "./existing.md#OQ-999", "target": "docs/existing.md", "fragment": "OQ-999"}]
				},
				{
					"path": "docs/missing-blocker.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-1",
						"state": "open",
						"title": "Blocked on missing",
						"blockedOn": [{"kind": "target", "target": "docs/existing.md", "fragment": "OQ-404"}]
					}]
				},
				{
					"path": "docs/existing.md",
					"stage": "DECIDED",
					"questions": []
				}
			]
		}
	}`
	idx := parseTestIndex(t, raw)
	r := depgraph.NewResolver(root, idx)

	cases := []struct {
		doc        string
		wantTarget string
	}{
		{"docs/missing-doc.md", "docs/does-not-exist.md"},
		{"docs/missing-frag.md", "docs/existing.md#OQ-999"},
		{"docs/missing-blocker.md", "docs/existing.md#OQ-404"},
	}
	for _, tc := range cases {
		res, err := r.EvaluateDocument(tc.doc, nil)
		if err != nil {
			t.Fatalf("EvaluateDocument(%s): %v", tc.doc, err)
		}
		if res.Reason != drainmodel.ReasonDependencyTargetMissing {
			t.Fatalf("%s: Reason = %q, want %q", tc.doc, res.Reason, drainmodel.ReasonDependencyTargetMissing)
		}
		if res.SourceDoc != tc.doc {
			t.Fatalf("%s: SourceDoc = %q, want %q", tc.doc, res.SourceDoc, tc.doc)
		}
		if res.MissingTarget != tc.wantTarget {
			t.Fatalf("%s: MissingTarget = %q, want %q", tc.doc, res.MissingTarget, tc.wantTarget)
		}
		if !strings.Contains(res.Why, tc.doc) || !strings.Contains(res.Why, tc.wantTarget) {
			t.Fatalf("%s: Why = %q, want source doc and missing target", tc.doc, res.Why)
		}
	}
}
