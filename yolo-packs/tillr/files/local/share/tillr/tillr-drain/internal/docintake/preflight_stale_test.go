package docintake

import (
	"reflect"
	"testing"
)

const (
	ct0Item     = "item-constant-time-critical-paths-ct0"
	ct0BodyRef  = "docs/design/constant-time-critical-paths-plan.md#task-ct0-profile-planner-pass"
	ct0Subject  = "feat(tillr-drain): add planner pass subphase profiling and attribution boundaries (ct0)"
	ct0Title    = "Task ct0: Profile planner pass subphases and attribution boundaries"
	ct0SHA      = "693b73db64398738b6d3849aa745c075aed7d0cc"
	gp0aBodyRef = "docs/design/gp0a-plan.md#task-gp0a-handle-stuff"
)

func TestExtractResolvesViaLeads(t *testing.T) {
	text := "Intro\n- **Resolves via:** commit:693B73DB64398738B6D3849AA745C075AED7D0CC, item:other-item, doc:x.md\n" +
		"Closes-via: commit:abc1234 item:item-self\n" +
		"Resolves via: prose only\n" +
		"```\nResolves via: commit:ffffffff\n```\n" +
		"Resolves via: commit:zz12345 item:-bad item:other-item\n"
	commits, items := ExtractResolvesViaLeads(text, "item-self")
	if want := []string{"693b73db64398738b6d3849aa745c075aed7d0cc", "abc1234"}; !reflect.DeepEqual(commits, want) {
		t.Fatalf("commits = %v, want %v", commits, want)
	}
	if want := []string{"other-item"}; !reflect.DeepEqual(items, want) {
		t.Fatalf("items = %v, want %v", items, want)
	}
}

func TestExtractResolvesViaLeadsDegenerate(t *testing.T) {
	for _, text := range []string{"", "no pointers here", "Resolves via:", "Resolves via: item:"} {
		c, i := ExtractResolvesViaLeads(text, "self")
		if len(c) != 0 || len(i) != 0 {
			t.Fatalf("%q yielded leads %v %v", text, c, i)
		}
	}
}

func TestNormalizeSubjectTokens(t *testing.T) {
	got := NormalizeSubjectTokens(ct0Subject, true)
	want := []string{"planner", "pass", "subphase", "profiling", "attribution", "boundaries", "ct0"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tokens = %v, want %v", got, want)
	}
	if got := NormalizeSubjectTokens("", true); len(got) != 0 {
		t.Fatalf("empty subject tokens = %v", got)
	}
	if got := NormalizeSubjectTokens("Task ct0: Profile the planner", false); !reflect.DeepEqual(got, []string{"profile", "planner"}) {
		t.Fatalf("title tokens = %v", got)
	}
}

func TestLocalTaskID(t *testing.T) {
	if got := LocalTaskID(ct0BodyRef); got != "ct0" {
		t.Fatalf("ct0 local id = %q", got)
	}
	if got := LocalTaskID("plain/path.md"); got != "" {
		t.Fatalf("no task ref gave %q", got)
	}
}

func TestEvaluateStaleCommitPreflightExplicitID(t *testing.T) {
	in := StaleCommitInput{ItemID: ct0Item, BodyRef: ct0BodyRef, Title: ct0Title}
	commits := []StaleCommit{
		{SHA: ct0SHA, Subject: ct0Subject, Pos: 0},
		{SHA: "1111111111111111111111111111111111111111", Subject: "chore: bump deps (1) (v2) (ci) (WIP)", Pos: 1},
	}
	got := RankPreflightCandidates(EvaluateStaleCommitPreflight(in, commits))
	if len(got) != 1 || got[0].SHA != ct0SHA || got[0].Basis != BasisExplicitID {
		t.Fatalf("ct0 candidates = %+v", got)
	}
}

func TestEvaluateStaleCommitPreflightRejectsShortParentheticals(t *testing.T) {
	in := StaleCommitInput{ItemID: "item-other", BodyRef: "docs/x.md#task-v2-thing", Title: "Task v2: thing"}
	commits := []StaleCommit{{SHA: ct0SHA, Subject: "fix: thing (v2) and (ci) (1)", Pos: 0}}
	if got := EvaluateStaleCommitPreflight(in, commits); len(got) != 0 {
		t.Fatalf("short parentheticals matched: %+v", got)
	}
}

func TestEvaluateStaleCommitPreflightGp0aShape(t *testing.T) {
	in := StaleCommitInput{ItemID: "item-gp0a-x", BodyRef: gp0aBodyRef, Title: "Task gp0a: Handle stuff"}
	commits := []StaleCommit{{SHA: ct0SHA, Subject: "feat: handle stuff (gp0a)", Pos: 3}}
	got := EvaluateStaleCommitPreflight(in, commits)
	if len(got) != 1 || got[0].Basis != BasisExplicitID || got[0].Pos != 3 {
		t.Fatalf("gp0a candidates = %+v", got)
	}
}

func TestEvaluateStaleCommitPreflightSubjectOverlap(t *testing.T) {
	in := StaleCommitInput{ItemID: "item-x", Title: "Profile planner subphases and attribution boundaries"}
	match := StaleCommit{SHA: ct0SHA, Subject: "feat(tillr-drain): profile planner subphases attribution", Pos: 0}
	got := EvaluateStaleCommitPreflight(in, []StaleCommit{match})
	if len(got) != 1 || got[0].Basis != BasisSubjectOverlap || got[0].Shared < 4 {
		t.Fatalf("overlap candidates = %+v", got)
	}
	// Three shared tokens with ratio below 0.60 must not match.
	weak := StaleCommit{SHA: ct0SHA, Subject: "docs: planner unrelated words here everywhere", Pos: 0}
	if got := EvaluateStaleCommitPreflight(in, []StaleCommit{weak}); len(got) != 0 {
		t.Fatalf("weak overlap matched: %+v", got)
	}
}

func TestEvaluateStaleCommitPreflightDegenerate(t *testing.T) {
	if got := EvaluateStaleCommitPreflight(StaleCommitInput{ItemID: "x", Title: ""}, nil); len(got) != 0 {
		t.Fatalf("empty window gave %+v", got)
	}
	short := []StaleCommit{{SHA: "short", Subject: ct0Subject, Pos: 0}}
	if got := EvaluateStaleCommitPreflight(StaleCommitInput{ItemID: ct0Item, BodyRef: ct0BodyRef, Title: ct0Title}, short); len(got) != 0 {
		t.Fatalf("malformed sha matched: %+v", got)
	}
	tiny := StaleCommitInput{ItemID: "x", Title: "one two"}
	if got := EvaluateStaleCommitPreflight(tiny, []StaleCommit{{SHA: ct0SHA, Subject: "one two three four", Pos: 0}}); len(got) != 0 {
		t.Fatalf("under-three tokens matched: %+v", got)
	}
}

func TestRankPreflightCandidatesCapsAndDedupes(t *testing.T) {
	cands := []PreflightCandidate{
		{SHA: "a", Basis: BasisSubjectOverlap, Priority: 2, Shared: 4, Ratio: 1, Pos: 0},
		{SHA: "b", Basis: BasisExplicitID, Priority: 1, Pos: 5},
		{SHA: "b", Basis: BasisSubjectOverlap, Priority: 2, Shared: 5, Ratio: 1, Pos: 1},
		{SHA: "c", Basis: BasisResolvesVia, Priority: 0, Pos: 9},
		{SHA: "d", Basis: BasisExplicitID, Priority: 1, Pos: 2},
	}
	got := RankPreflightCandidates(cands)
	var shas []string
	for _, c := range got {
		shas = append(shas, c.SHA)
	}
	if want := []string{"c", "d", "b"}; !reflect.DeepEqual(shas, want) {
		t.Fatalf("ranked = %v, want %v", shas, want)
	}
	if RankPreflightCandidates(nil) != nil {
		t.Fatal("nil input should rank to nil")
	}
}
