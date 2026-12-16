package docintake

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/definition"
)

func gitLanding(t *testing.T) definition.Definition {
	t.Helper()
	return DefaultDefinition()
}

func TestHoldClassificationIsDisjoint(t *testing.T) {
	t.Parallel()
	for reason := range LandingHolds {
		if _, both := GeneralHolds[reason]; both {
			t.Errorf("%q is classified as both a landing and a general hold", reason)
		}
	}
}

func TestHoldEnabledFollowsLandingAndPrerequisites(t *testing.T) {
	t.Parallel()
	d := gitLanding(t)
	if !HoldEnabled(d, drainmodel.ReasonGateFailed) {
		t.Fatal("a landing hold must be enabled by the git landing definition")
	}
	if !HoldEnabled(d, drainmodel.ReasonGateFailed+": detail") {
		t.Fatal("a reason's detail after the colon must not change its class")
	}
	nonLanding := d
	nonLanding.Completes = ""
	if HoldEnabled(nonLanding, drainmodel.ReasonGateFailed) {
		t.Fatal("a landing hold must be disabled when the definition does not complete by landing")
	}
	if !HoldEnabled(nonLanding, drainmodel.ReasonBlocked) {
		t.Fatal("a general hold with no prerequisite is always enabled")
	}
	noPrereqs := d
	noPrereqs.Prerequisites = nil
	if HoldEnabled(noPrereqs, ReasonDesignUnderComment) {
		t.Fatal("a hold that needs a prerequisite is disabled when the definition omits it")
	}
}

func TestGitLeanEnablesTrunkPathDirtyHold(t *testing.T) {
	t.Parallel()
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	if !HoldEnabled(d, drainmodel.ReasonTrunkPathDirty+": a.txt") {
		t.Fatalf("the built-in git-lean charter must enable %s; prerequisites = %v", drainmodel.ReasonTrunkPathDirty, d.Prerequisites)
	}
}

func TestRequireHoldNeedsTheDefinitionOnlyThroughHoldEnabled(t *testing.T) {
	t.Parallel()
	if HasPrerequisite(definition.Definition{}, "x") {
		t.Fatal("an empty definition has no prerequisite")
	}
	d := definition.Definition{Finished: []string{"landed", "closed", "resolved-elsewhere"}, Closed: "closed"}
	if !FinishedState(d, "landed") || ClosedState(d, "landed") {
		t.Fatal("landed is finished and not closed")
	}
	if BlockerSatisfied(d, "closed") || !BlockerSatisfied(d, "landed") || !BlockerSatisfied(d, "resolved-elsewhere") {
		t.Fatal("landed and resolved-elsewhere satisfy a blocker; closed without finding does not")
	}
	if !BlockerSatisfied(d, "closed", true) {
		t.Fatal("closed with a verified no_change finding must satisfy a blocker")
	}
	if EdgeSatisfied(d, "after", "") {
		t.Fatal("an unknown target never satisfies an edge")
	}
	if !EdgeSatisfied(d, "after", "closed") {
		t.Fatal("a legacy ordering edge is satisfied by any finished state")
	}
	if EdgeSatisfied(d, "blocked_by", "closed") || !EdgeSatisfied(d, "blocked_by", "closed", true) {
		t.Fatal("blocked_by requires a finding when closed")
	}
}

func TestEvidenceClaimsAlreadyFixed(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"the fix is already on trunk":            true,
		"change already landed in abc1234":       true,
		"plan-wrong: already fixed":              false,
		"":                                       false,
		"a commit removed the flag":              false,
		"The work is ALREADY IMPLEMENTED there.": true,
	}
	for in, want := range cases {
		if got := EvidenceClaimsAlreadyFixed(in); got != want {
			t.Errorf("EvidenceClaimsAlreadyFixed(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestEvidenceCommitsSkipsIdentifiersAndDeduplicates(t *testing.T) {
	t.Parallel()
	got := EvidenceCommits("fixed in ABCDEF1 and abcdef1, not item-request-3a0ae4fd31 or my_deadbeef1")
	if want := []string{"abcdef1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("EvidenceCommits = %v, want %v", got, want)
	}
	if EvidenceCommits("no hashes here") != nil {
		t.Fatal("text without a hash names no commit")
	}
}

func TestTriageDocumentAcceptsOnlyDocsMarkdown(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"docs/design/x.md#item":  "docs/design/x.md",
		"docs/a/../b.md":         "docs/b.md",
		"":                       "",
		"../docs/x.md":           "",
		"/docs/x.md":             "",
		"src/x.md":               "",
		"docs/x.txt":             "",
		`docs\x.md`:              "",
		"docs/../../etc/pass.md": "",
	}
	for in, want := range cases {
		if got := TriageDocument(in); got != want {
			t.Errorf("TriageDocument(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseNoSplitReportAndFencedJSON(t *testing.T) {
	t.Parallel()
	found, reason := ParseNoSplitReport("work\nSPLIT-ANSWER: No-Split\nREASON: one part\nREASON: ignored")
	if !found || reason != "one part" {
		t.Fatalf("ParseNoSplitReport = %v, %q", found, reason)
	}
	if found, _ := ParseNoSplitReport("SPLIT-ANSWER: split"); found {
		t.Fatal("only a no-split answer is a no-split")
	}
	raw, ok := ExtractFencedJSON("text\n```json\n {\"a\":1} \n```\nmore")
	if !ok || string(raw) != `{"a":1}` {
		t.Fatalf("ExtractFencedJSON = %q, %v", raw, ok)
	}
	if _, ok := ExtractFencedJSON("```json\nunterminated"); ok {
		t.Fatal("an unterminated fence has no JSON")
	}
}

func TestDecodeSplitAnswerRawReadsReportWhenNoFile(t *testing.T) {
	t.Parallel()
	raw, fromFile, noSplit, reason := DecodeSplitAnswerRaw([]string{"/nonexistent/split-statement.json"}, "SPLIT-ANSWER: no-split\nREASON: tangled")
	if raw != nil || fromFile || !noSplit || reason != "tangled" {
		t.Fatalf("got %q %v %v %q", raw, fromFile, noSplit, reason)
	}
	raw, fromFile, noSplit, _ = DecodeSplitAnswerRaw(nil, "```json\n{\"parts\":[]}\n```")
	if string(raw) != `{"parts":[]}` || fromFile || noSplit {
		t.Fatalf("got %q %v %v", raw, fromFile, noSplit)
	}
	raw, _, noSplit, reason = DecodeSplitAnswerRaw(nil, "```json\n{\"decision\":\"No-Split\",\"reason\":\" why \"}\n```")
	if raw == nil || !noSplit || reason != "why" {
		t.Fatalf("a JSON no-split must be read: %q %v %q", raw, noSplit, reason)
	}
	if raw, _, _, _ = DecodeSplitAnswerRaw(nil, "nothing"); raw != nil {
		t.Fatal("a report with no answer yields no raw statement")
	}
}

func TestFormatSplitCounts(t *testing.T) {
	t.Parallel()
	if got := FormatSplitCounts(3, 0, 0, 0, 0, 0); got != "split into 3 parts" {
		t.Fatalf("got %q", got)
	}
	if got := FormatSplitCounts(4, 1, 1, 0, 1, 1); got != "split into 4 parts: 1 landed, 1 working, 1 queued, 1 closed" {
		t.Fatalf("got %q", got)
	}
}

func TestSplitCallBriefCriteriaListsEveryCriterion(t *testing.T) {
	t.Parallel()
	got := SplitCallBriefCriteria([]Criterion{{"c1", "first"}, {"c2", "second"}})
	for _, want := range []string{"- c1: first", "- c2: second"} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q: %s", want, got)
		}
	}
}

func TestSplitCallWhyTextNamesTheCaller(t *testing.T) {
	t.Parallel()
	if got := SplitCallWhyText(nil); !strings.Contains(got, "verifier") {
		t.Fatalf("a missing call defaults to the verifier: %q", got)
	}
}

func TestRequestTaskAndWordsSuffix(t *testing.T) {
	t.Parallel()
	if got := RequestTask("Title"); !strings.HasPrefix(got, "Title\n\n") {
		t.Fatalf("RequestTask must lead with the title: %q", got)
	}
	if got := RequestWordsSuffix([]byte("abc")); !strings.HasSuffix(got, "(verbatim; 3 bytes)\nabc") {
		t.Fatalf("RequestWordsSuffix = %q", got)
	}
}

func TestParseRoadmapIceboxReadsParkedDesigns(t *testing.T) {
	t.Parallel()
	raw := []byte("# Roadmap\n\n## Icebox\n\n- [Parked design](design/parked.md)\n\n## Next\n\n- [Live](design/live.md)\n")
	got := parseRoadmapIcebox("docs/roadmap.md", raw)
	entry, ok := got["docs/design/parked.md"]
	if !ok || entry.Roadmap != "docs/roadmap.md" {
		t.Fatalf("parked design not found: %+v", got)
	}
	if _, live := got["docs/design/live.md"]; live {
		t.Fatal("a design outside the Icebox is not parked")
	}
	if want := ReasonIcebox + `: "` + entry.Title + `" in docs/roadmap.md`; formatIceboxHold(entry) != want {
		t.Fatalf("formatIceboxHold = %q, want %q", formatIceboxHold(entry), want)
	}
}

func TestBlobAtAnswersNilForMissingFile(t *testing.T) {
	t.Parallel()
	git := func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] == "ls-tree" {
			return "", nil
		}
		t.Fatalf("show must not run for a missing file: %v", args)
		return "", nil
	}
	if raw, err := BlobAt(context.Background(), git, "wt", "sha", "f.md"); err != nil || raw != nil {
		t.Fatalf("BlobAt = %q, %v", raw, err)
	}
}

func TestSavedQuestionsInitialSyncLoadsOnceWhenNoSavedIndexExists(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	doc := filepath.Join(root, "docs", "design.md")
	if err := os.MkdirAll(filepath.Dir(doc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(doc, []byte("# Design\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	countFile := filepath.Join(t.TempDir(), "count")
	cmd := []string{"sh", "-c", `echo x >> "$1"; printf '{"index":{"documents":[{"path":"docs/design.md","questions":[]}]}}'`, "_", countFile}

	// While a background refresh is in flight, initial sync is deferred to ErrNoIndexYet.
	deferred := NewSavedQuestionsInitialSync(root, "sha-1", cmd, nil, func() bool { return true }, nil)
	if _, err := deferred.Document("docs/design.md"); !errors.Is(err, ErrNoIndexYet) {
		t.Fatalf("Document while refreshing = %v, want ErrNoIndexYet", err)
	}

	// With no saved index and no refresh in flight, initial sync reads once and saves.
	var loadedSHA string
	q := NewSavedQuestionsInitialSync(root, "sha-1", cmd, nil, func() bool { return false }, func(sha string, _ *VantageQuestions) {
		loadedSHA = sha
	})
	if doc, err := q.Document("docs/design.md"); err != nil || !doc.Present {
		t.Fatalf("Document = %+v, %v; want present, nil", doc, err)
	}
	if loadedSHA != "sha-1" {
		t.Fatalf("loadedSHA = %q, want sha-1", loadedSHA)
	}
	if _, ok := q.(*SavedVantageQuestions).LoadedIndex(); !ok {
		t.Fatal("expected LoadedIndex to be populated after initial sync")
	}
	rawCount, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(rawCount), "x\n"); got != 1 {
		t.Fatalf("index command ran %d times, want 1", got)
	}
}
