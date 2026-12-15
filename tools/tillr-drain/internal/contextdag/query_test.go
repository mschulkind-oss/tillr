package contextdag

import (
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
