package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStatedEndingAllCausesAndValidation(t *testing.T) {
	f, l, _ := restartGraphFixture(t)
	ctx := context.Background()

	// Advance through first node (submitted).
	result := &LoopResult{}
	graphPass(t, l, result)
	graphPass(t, l, result)

	var cause, nodeKind, source string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT cause, node_kind, source FROM node_endings WHERE item_id='item-a' AND attempt=1 AND node_id='one'`).Scan(&cause, &nodeKind, &source)
	})
	if cause != "submitted" || nodeKind != string(graphstore.KindWork) {
		t.Fatalf("node 'one' ending = (%q, %q, %q), want (submitted, work)", cause, nodeKind, source)
	}

	// Verify closed cause list validation rejects invalid causes and incomplete objections.
	if err := statedending.ValidateEnding(graphstore.KindWork, graphstore.Ending{Cause: "pass"}); err == nil {
		t.Fatal("KindWork accepted 'pass', want refusal")
	}
	if err := statedending.ValidateEnding(graphstore.KindWork, graphstore.Ending{Cause: "objection", NextActor: "owner"}); err == nil {
		t.Fatal("objection without evidence accepted, want refusal")
	}
	if err := statedending.ValidateEnding(graphstore.KindWork, graphstore.Ending{Cause: "objection", Evidence: "#OQ-1"}); err == nil {
		t.Fatal("objection without next_actor accepted, want refusal")
	}
	for _, ending := range []graphstore.Ending{
		{Cause: "submitted"},
		{Cause: "objection", NextActor: "owner", Evidence: "docs/d.md#OQ-1"},
		{Cause: "backend-closed", Evidence: "quota window"},
		{Cause: "missing-output"},
		{Cause: "refused-by-check", Evidence: "protected path"},
	} {
		if err := statedending.ValidateEnding(graphstore.KindWork, ending); err != nil {
			t.Errorf("valid work ending %+v rejected: %v", ending, err)
		}
	}

	// Verify reportedBlock records objection with next_actor and evidence on node_endings.
	p := decisionFor(t, l, "item-a")
	ok, work, err := l.applyPlan(ctx, p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan: %v/%v", ok, err)
	}
	if err := l.reportedBlock(ctx, work.Decision, "OBSTACLE: owner\nQUESTION: docs/d.md#OQ-1\nRESULT: blocked\n"); err != nil {
		t.Fatalf("reportedBlock: %v", err)
	}
	var nextActor, evidence string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT cause, next_actor, evidence FROM node_endings WHERE item_id='item-a' AND attempt=1 AND node_id=?`,
			work.Decision.Workflow.Stages[work.Decision.NodeIndex].ID).Scan(&cause, &nextActor, &evidence)
	})
	if cause != "objection" || nextActor != "owner" || evidence != "docs/d.md#OQ-1" {
		t.Fatalf("objection ending = (%q, %q, %q), want (objection, owner, docs/d.md#OQ-1)", cause, nextActor, evidence)
	}

	// Verify structured adapter records supply backend-closed, missing-output, refused-by-check.
	exit0 := 0
	exit1 := 1
	exit2 := 2
	for _, tc := range []struct {
		name  string
		input statedending.StructuredInput
		want  string
	}{
		{"backend-closed", statedending.StructuredInput{Record: run.Record{State: run.StateExited, EndCause: run.EndProviderError, ProviderError: "rate limit", ExitCode: &exit1}}, "backend-closed"},
		{"missing-output", statedending.StructuredInput{Record: run.Record{State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: &exit0}}, "missing-output"},
		{"refused-by-check", statedending.StructuredInput{Record: run.Record{State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: &exit2}, CheckRefusal: "fence escape"}, "refused-by-check"},
	} {
		got, _, ok := statedending.FromStructuredInput(tc.input)
		if !ok || got.Cause != tc.want {
			t.Errorf("%s: got (%+v, %v), want cause %q", tc.name, got, ok, tc.want)
		}
	}
}
