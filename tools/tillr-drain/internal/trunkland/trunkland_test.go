package trunkland

import (
	"reflect"
	"testing"
)

func TestTrunkFixerIDRoundTrips(t *testing.T) {
	id := TrunkFixerID(" ABCDEF0123456789 ")
	if want := "fixer-main-abcdef012345"; id != want {
		t.Fatalf("TrunkFixerID = %q, want %q", id, want)
	}
	if got := TrunkFixerSHA(id); got != "abcdef012345" {
		t.Fatalf("TrunkFixerSHA = %q", got)
	}
	if got := TrunkFixerSHA("item-ordinary"); got != "" {
		t.Fatalf("TrunkFixerSHA(non-fixer) = %q, want empty", got)
	}
}

func TestFixerFenceSubtractsGateCodeAndTraversal(t *testing.T) {
	got := TrunkFixerFence([]string{"tools/a.go", "../escape", "tools/gate/x.go", "tools/a.go"}, []string{"docs/"})
	if want := []string{"docs/", "tools/a.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("fence = %v, want %v", got, want)
	}
	if !GateCode("tools/tillr-gate/main.go") || GateCode("docs/x.md") {
		t.Fatal("GateCode misjudged a path")
	}
}

func TestIntersectingRedPathsDefaultsUndeclaredReadsToWholeTree(t *testing.T) {
	got := IntersectingRedPaths([]string{"a", "b"}, map[string][]string{"a": {"docs"}}, []string{"docs/x.md", "src/y.go"})
	if want := []string{"docs/x.md", "src/y.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	got = IntersectingRedPaths([]string{"a"}, map[string][]string{"a": {"docs"}}, []string{"docs/x.md", "src/y.go"})
	if want := []string{"docs/x.md"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if IntersectingRedPaths([]string{"a"}, nil, nil) != nil {
		t.Fatal("no changed paths must answer nil")
	}
}

func TestIntersectingRedPathsScopesGoTestSelectorsToModule(t *testing.T) {
	const leaf = "go-test:tools/tillr:github.com/mschulkind-oss/tillr/scenario:TestFoo"
	const docs = "docs/foo.md"
	const otherModule = "tools/tillr-view/main.go"
	const moduleFile = "tools/tillr/scenario/foo.go"
	const moduleTest = "tools/tillr/scenario/z_test.go"
	parentReads := map[string][]string{"go-test-tillr": {"tools/tillr/", "docs/", "tools/tillr-view/"}}
	tests := []struct {
		name, selector string
		reads          map[string][]string
		changed, want  []string
	}{
		{"docs only", leaf, parentReads, []string{docs}, nil},
		{"other module", leaf, parentReads, []string{otherModule}, nil},
		{"module paths sorted and deduplicated", leaf, parentReads, []string{moduleTest, docs, moduleFile, otherModule, moduleTest}, []string{moduleFile, moduleTest}},
		{"short selector", "go-test:tools/tillr:scenario", nil, []string{docs, moduleFile}, []string{moduleFile}},
		{"exact reads take precedence", leaf, map[string][]string{leaf: {"docs/"}}, []string{docs, moduleFile}, []string{docs}},
		{"exact empty reads retain whole-tree default", leaf, map[string][]string{leaf: {}}, []string{docs, otherModule}, []string{docs, otherModule}},
		{"opaque check", "unknown-check", parentReads, []string{docs, otherModule}, []string{docs, otherModule}},
		{"missing module", "go-test::scenario:TestFoo", nil, []string{docs}, []string{docs}},
		{"root module", "go-test:.:scenario:TestFoo", nil, []string{docs}, []string{docs}},
		{"absolute module", "go-test:/tools/tillr:scenario:TestFoo", nil, []string{docs}, []string{docs}},
		{"escaping module", "go-test:../tools/tillr:scenario:TestFoo", nil, []string{docs}, []string{docs}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IntersectingRedPaths([]string{tt.selector}, tt.reads, tt.changed)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("IntersectingRedPaths(%q) = %v, want %v", tt.selector, got, tt.want)
			}
		})
	}
}

func TestCheckLogJoinersAndSets(t *testing.T) {
	if got := JoinCheckLogs(map[string]string{"a": "1", "b": "2"}, map[string]string{"b": "3"}); got["b"] != "3" || got["a"] != "1" {
		t.Fatalf("JoinCheckLogs = %v", got)
	}
	if got := PreferReplayCheckLogs(map[string]string{"a": "1"}, map[string]string{"a": "", "b": "2"}); got["a"] != "1" || got["b"] != "2" {
		t.Fatalf("PreferReplayCheckLogs = %v", got)
	}
	if !AllIn([]string{"a"}, []string{"a", "b"}) || AllIn([]string{"c"}, []string{"a"}) {
		t.Fatal("AllIn wrong")
	}
	if got := CheckWatches(map[string][]string{"b": {"y", " "}, "a": {"x", "y"}}, []string{"b", "a"}); !reflect.DeepEqual(got, []string{"x", "y"}) {
		t.Fatalf("CheckWatches = %v", got)
	}
}

func TestHistoryStateTracksPinnedRewriteAndTip(t *testing.T) {
	var h HistoryState
	if h.Pinned() || h.RewriteChecked("o", "t") || h.LastLandedTip() != "" {
		t.Fatal("zero state must be empty")
	}
	h.MarkPinned()
	h.MarkRewriteChecked("o", "t")
	h.SetLastLandedTip("tip")
	if !h.Pinned() || !h.RewriteChecked("o", "t") || h.RewriteChecked("o", "u") || h.LastLandedTip() != "tip" {
		t.Fatal("state not recorded")
	}
}
