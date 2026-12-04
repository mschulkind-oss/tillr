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
