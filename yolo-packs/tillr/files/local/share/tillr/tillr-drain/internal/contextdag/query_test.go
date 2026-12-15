package contextdag

import (
	"errors"
	"strings"
	"testing"
)

func TestContextQueryMatchesParameterizedSeatSection(t *testing.T) {
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "base\n")
	base := commitRepo(t, repo, "base")
	writeRepoFile(t, repo, "docs/design/query.md", "updated design\n")
	head := commitRepo(t, repo, "design")
	topic := "docs:design-pair:query"
	params := map[string]string{"topic": topic}
	_, err := NewStore(repo).Put(Snapshot{
		NodeID: "topic-overview", Params: params, ParamsHash: hashParams(params),
		BaseSHA: base, WatchPaths: []string{"docs/design/query.md", "docs/design/query-plan.md"},
		Body: "cached topic body",
	})
	if err != nil {
		t.Fatal(err)
	}

	query, err := QueryNodeBundle(t.Context(), "classify", RouteInput{RepoRoot: repo, ExplicitTags: []string{topic}}, "topic-overview", params, base, head)
	if err != nil {
		t.Fatal(err)
	}
	seat := SeatBundle(t.Context(), "classify", RouteInput{RepoRoot: repo, ExplicitTags: []string{topic}}, base, head)
	if !strings.Contains(seat.Rendered, query.Rendered) {
		t.Fatalf("query section is not byte-identical to the pc9 seat section:\nquery:\n%s\nseat:\n%s", query.Rendered, seat.Rendered)
	}
	if !strings.Contains(query.Rendered, "cached topic body") || !strings.Contains(query.Rendered, "Delta since ") {
		t.Fatalf("query did not return cached body plus delta:\n%s", query.Rendered)
	}
}

func TestContextQueryTopicOverviewMissingParamIsInvalid(t *testing.T) {
	repo := initTestGitRepo(t)
	_, err := QueryNodeBundle(t.Context(), "classify", RouteInput{RepoRoot: repo}, "topic-overview", nil, "", "")
	if err == nil {
		t.Fatal("topic-overview query without topic was accepted")
	}
	if !errors.Is(err, ErrInvalidQueryParams) {
		t.Fatalf("missing topic error = %v, want ErrInvalidQueryParams", err)
	}
	if !strings.Contains(err.Error(), "requires --param topic=<tag>") {
		t.Fatalf("missing topic error = %q", err)
	}
}

func TestContextQueryTopicOverviewMissReturnsNodeNotCached(t *testing.T) {
	repo := initTestGitRepo(t)
	topic := "uncached-topic"
	params := map[string]string{"topic": topic}
	_, err := QueryNodeBundle(t.Context(), "classify", RouteInput{RepoRoot: repo, ExplicitTags: []string{topic}}, "topic-overview", params, "", "")
	if err == nil {
		t.Fatal("uncached topic-overview query unexpectedly resolved")
	}
	var notCached *NodeNotCachedError
	if !errors.As(err, &notCached) {
		t.Fatalf("uncached topic-overview error = %T %v, want *NodeNotCachedError", err, err)
	}
	if notCached.NodeID != "topic-overview" {
		t.Fatalf("not-cached node = %q, want topic-overview", notCached.NodeID)
	}
	var unknown *UnknownNodeError
	if errors.As(err, &unknown) {
		t.Fatalf("uncached topic-overview returned contradictory UnknownNodeError: %v", err)
	}
}

func TestContextQueryUnknownNodeRefusesAndListsValidIDs(t *testing.T) {
	repo := initTestGitRepo(t)
	_, err := QueryNodeBundle(t.Context(), "classify", RouteInput{RepoRoot: repo}, "not-a-node", nil, "", "")
	if err == nil {
		t.Fatal("unknown node was accepted")
	}
	for _, want := range []string{"unknown context node", "valid node ids", LeafBuildContract, "topic-overview"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q missing %q", err, want)
		}
	}
}
