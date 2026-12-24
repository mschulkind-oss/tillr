package reviewrules

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mschulkind-oss/tillr/settings"
)

const designBook = `id = "design-document-style"
summary = "Design documents follow the design-doc rules."
include = ["docs/**/*.md"]
exclude = ["docs/design/*-plan.md", "**/roadmap.md"]
exclude_doc_stages = ["CURRENT"]
sources = ["design-doc"]
repair_actor = "designer"
`

const designBookRule = "\n[[rules]]\nid = \"headers\"\ntext = \"Every design has a header.\"\n"

func builtinWith(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for name, body := range files {
		m[name] = &fstest.MapFile{Data: []byte(body)}
	}
	return m
}

func repoWith(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func ids(books []Rulebook) []string {
	var out []string
	for _, b := range books {
		out = append(out, b.ID+":"+b.Origin)
	}
	return out
}

func TestReviewLoadLayeredEmbeddedBuiltinsLoad(t *testing.T) {
	if _, err := LoadLayered(t.TempDir(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestReviewLoadLayeredOverrideAndNewPolicy(t *testing.T) {
	builtin := builtinWith(map[string]string{"design.toml": designBook + designBookRule})
	root := repoWith(t, map[string]string{
		"AGENTS.md": "rules",
		"config/tillr/compliance/override.toml": `id = "design-document-style"
summary = "Repository replacement."
include = ["notes/**/*.md"]
rules = [{ text = "Be brief." }]
`,
		"config/tillr/compliance/pack.toml": `id = "repo-pack"
summary = "Pack rules."
include = ["yolo-packs/**"]
sources = ["AGENTS.md"]
`,
		"config/tillr/compliance/notes.txt": "ignored",
	})
	books, err := loadLayered(builtin, root, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"design-document-style:repository", "repo-pack:repository"}
	if got := ids(books); !reflect.DeepEqual(got, want) {
		t.Fatalf("books = %v, want %v", got, want)
	}
	if books[0].Include[0] != "notes/**/*.md" || books[0].RepairActor != DefaultRepairActor {
		t.Fatalf("override not applied: %+v", books[0])
	}
}

func TestReviewLoadLayeredBuiltinSurvivesWithoutRepositoryDir(t *testing.T) {
	builtin := builtinWith(map[string]string{"design.toml": designBook + designBookRule})
	books, err := loadLayered(builtin, t.TempDir(), "custom/dir")
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(books); !reflect.DeepEqual(got, []string{"design-document-style:builtin"}) {
		t.Fatalf("books = %v", got)
	}
}

func TestReviewLoadLayeredRefusals(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		want  string
	}{
		"malformed toml":  {map[string]string{"c/a.toml": "id = "}, "a.toml"},
		"unknown field":   {map[string]string{"c/a.toml": "id = \"a\"\nsummary = \"s\"\ninclude = [\"x\"]\nrules = [{text = \"t\"}]\nbogus = 1\n"}, "a.toml"},
		"missing source":  {map[string]string{"c/a.toml": "id = \"a\"\nsummary = \"s\"\ninclude = [\"x\"]\nsources = [\"nope.md\"]\n"}, "nope.md"},
		"escaping source": {map[string]string{"c/a.toml": "id = \"a\"\nsummary = \"s\"\ninclude = [\"x\"]\nsources = [\"../x\"]\n"}, "../x"},
		"bad id":          {map[string]string{"c/a.toml": "id = \"A b\"\nsummary = \"s\"\ninclude = [\"x\"]\nrules = [{text = \"t\"}]\n"}, "id"},
		"no include":      {map[string]string{"c/a.toml": "id = \"a\"\nsummary = \"s\"\nrules = [{text = \"t\"}]\n"}, "include"},
		"bad glob":        {map[string]string{"c/a.toml": "id = \"a\"\nsummary = \"s\"\ninclude = [\"../x\"]\nrules = [{text = \"t\"}]\n"}, "../x"},
		"bad stage":       {map[string]string{"c/a.toml": "id = \"a\"\nsummary = \"s\"\ninclude = [\"x\"]\nstages = [\"late\"]\nrules = [{text = \"t\"}]\n"}, "stages"},
		"no rules":        {map[string]string{"c/a.toml": "id = \"a\"\nsummary = \"s\"\ninclude = [\"x\"]\n"}, "rule or source"},
		"duplicate id": {map[string]string{
			"c/a.toml": "id = \"a\"\nsummary = \"s\"\ninclude = [\"x\"]\nrules = [{text = \"t\"}]\n",
			"c/b.toml": "id = \"a\"\nsummary = \"s\"\ninclude = [\"x\"]\nrules = [{text = \"t\"}]\n",
		}, "already defined"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := repoWith(t, tc.files)
			_, err := loadLayered(builtinWith(nil), root, "c")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want mention of %q", err, tc.want)
			}
		})
	}
}

func testBooks(t *testing.T) []Rulebook {
	t.Helper()
	builtin := builtinWith(map[string]string{
		"design.toml": designBook + designBookRule,
		"ref.toml": `id = "reference-document-style"
summary = "References are current truth."
include = ["docs/reference/**/*.md"]
rules = [{ text = "No bare line numbers." }]
stages = ["final_merge"]
`,
		"pack.toml": `id = "repo-pack"
summary = "Pack rules."
include = ["AGENTS.md", "yolo-packs/**"]
rules = [{ text = "Mirror the pack." }]
`,
	})
	books, err := loadLayered(builtin, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return books
}

func doc(stage, body string) string { return "---\nstage: " + stage + "\n---\n\n" + body }

func matchedIDs(c Classification) []string {
	var out []string
	for _, m := range c.Rulebooks {
		out = append(out, m.Rulebook.ID)
	}
	return out
}

func TestReviewClassifySkipsRevertAndEmpty(t *testing.T) {
	books := testBooks(t)
	for name, c := range map[string]Candidate{
		"revert": {Stage: StageFinalMerge, Revert: true, Files: []FileChange{{Path: "tools/x.go", After: "x"}}},
		"empty":  {Stage: StageFinalMerge},
	} {
		got := ClassifyCandidate(books, settings.Review{}, c)
		if got.Skipped == "" || len(got.Rulebooks) != 0 || got.Landing.Triggered || got.PlanReadiness.Triggered || got.DesignAudit.Triggered {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestReviewClassifyExcludesPlansAndRoadmapsFromDesignStyle(t *testing.T) {
	books := testBooks(t)
	// Even a repository override that forgets the excludes cannot pull a plan in.
	for i := range books {
		if books[i].ID == DesignDocumentStyleID {
			books[i].Exclude = nil
		}
	}
	got := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageEarlyCut, Files: []FileChange{
		{Path: "docs/design/topic-plan.md", After: doc("SKETCH", "## Tasks")},
		{Path: "docs/tillr/roadmap.md", After: doc("DESIGN", "x")},
		{Path: "docs/design/topic.md", After: doc("DESIGN", "x")},
	}})
	for _, m := range got.Rulebooks {
		if m.Rulebook.ID == DesignDocumentStyleID && !reflect.DeepEqual(m.Files, []string{"docs/design/topic.md"}) {
			t.Fatalf("design-document-style files = %v", m.Files)
		}
	}
	if got.Classes["docs/design/topic-plan.md"] != ClassPlan || got.Classes["docs/tillr/roadmap.md"] != ClassRoadmap {
		t.Fatalf("classes = %v", got.Classes)
	}
}

func TestReviewClassifyCollectsRulebooksIntoOneRun(t *testing.T) {
	books := testBooks(t)
	got := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageFinalMerge, Files: []FileChange{
		{Path: "tools/tillr/x.go", After: "package x"},
		{Path: "AGENTS.md", After: "rules"},
		{Path: "docs/design/topic.md", After: doc("DESIGN", "x")},
		{Path: "docs/reference/r.md", After: doc("CURRENT", "x")},
		{Path: "docs/gone.md", Deleted: true, Before: doc("DESIGN", "x")},
	}})
	want := []string{"design-document-style", "reference-document-style", "repo-pack"}
	if got := matchedIDs(got); !reflect.DeepEqual(got, want) {
		t.Fatalf("matched = %v, want %v", got, want)
	}
	// reference-document-style is final_merge only.
	early := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageEarlyCut, Files: []FileChange{
		{Path: "docs/reference/r.md", After: doc("CURRENT", "x")},
	}})
	if len(early.Rulebooks) != 0 {
		t.Fatalf("early cut matched %v", matchedIDs(early))
	}
}

func TestReviewClassifyLandingScope(t *testing.T) {
	books := testBooks(t)
	scope := settings.Review{InScope: []string{"tools/tillr/"}, OutOfScope: []string{"tools/tillr/testdata"}}
	files := func(paths ...string) []FileChange {
		var out []FileChange
		for _, p := range paths {
			out = append(out, FileChange{Path: p, After: "x"})
		}
		return out
	}
	cases := []struct {
		name      string
		stage     string
		scope     settings.Review
		files     []FileChange
		triggered bool
		program   bool
	}{
		{"in scope program", StageFinalMerge, scope, files("tools/tillr/a.go"), true, true},
		{"readme only in scope", StageFinalMerge, scope, files("tools/tillr/README.md"), true, false},
		{"out of scope tree", StageFinalMerge, scope, files("config/x.json"), false, false},
		{"out of scope exclusion", StageFinalMerge, scope, files("tools/tillr/testdata/a.go"), false, true},
		{"early cut skips", StageEarlyCut, scope, files("tools/tillr/a.go"), false, true},
		{"omitted scope defaults in", StageFinalMerge, settings.Review{}, files("config/x.json"), true, false},
		{"live design exempt", StageFinalMerge, settings.Review{}, []FileChange{{Path: "docs/design/t.md", After: doc("DESIGN", "x")}}, false, false},
		{"roadmap in scope", StageFinalMerge, settings.Review{}, []FileChange{{Path: "docs/tillr/roadmap.md", After: doc("DESIGN", "x")}}, true, false},
	}
	for _, tc := range cases {
		got := ClassifyCandidate(books, tc.scope, Candidate{Stage: tc.stage, Files: tc.files})
		if got.Landing.Triggered != tc.triggered || got.Landing.ProgramChanged != tc.program {
			t.Errorf("%s: triggered=%v program=%v, want %v/%v", tc.name, got.Landing.Triggered, got.Landing.ProgramChanged, tc.triggered, tc.program)
		}
	}
}

func TestReviewClassifyPlanReadiness(t *testing.T) {
	books := testBooks(t)
	plan := func(stage, tasks, stamp string) string {
		return doc(stage, "**Design stamped at:** "+stamp+"\n\n## Tasks\n\n"+tasks+"\n\n## Notes\n\nfree text "+stamp+"\n")
	}
	cases := []struct {
		name          string
		before, after string
		want          bool
	}{
		{"new at decided", "", plan("DECIDED", "task a", "s1"), true},
		{"sketch to decided", plan("SKETCH", "task a", "s1"), plan("DECIDED", "task a", "s1"), true},
		{"sketch draft", "", plan("SKETCH", "task a", "s1"), false},
		{"sketch edit", plan("SKETCH", "a", "s1"), plan("SKETCH", "b", "s1"), false},
		{"tasks change at decided", plan("DECIDED", "task a", "s1"), plan("DECIDED", "task b", "s1"), true},
		{"stamp only refresh", plan("DECIDED", "task a", "s1"), plan("DECIDED", "task a", "s2"), false},
		{"notes only edit", plan("DECIDED", "task a", "s1"), strings.Replace(plan("DECIDED", "task a", "s1"), "free text", "other text", 1), false},
	}
	for _, tc := range cases {
		got := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageEarlyCut, Files: []FileChange{
			{Path: "docs/design/topic-plan.md", Before: tc.before, After: tc.after},
		}})
		if got.PlanReadiness.Triggered != tc.want {
			t.Errorf("%s: triggered = %v, want %v", tc.name, got.PlanReadiness.Triggered, tc.want)
		}
	}
}

func TestReviewClassifyDesignAuditSatisfiedByConflictAnswer(t *testing.T) {
	books := testBooks(t)
	files := []FileChange{{Path: "docs/design/topic.md", After: doc("DESIGN", "x")}}
	run := func(arts ...CheckArtifact) Classification {
		return ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageEarlyCut, HeadSHA: "abc", Files: files, Artifacts: arts})
	}
	if got := run(); !got.DesignAudit.Triggered || !reflect.DeepEqual(got.DesignAudit.Files, []string{"docs/design/topic.md"}) {
		t.Fatalf("no artifact: %+v", got.DesignAudit)
	}
	if got := run(CheckArtifact{Workflow: ConflictAnswerWorkflow, HeadSHA: "abc", Passed: true}); got.DesignAudit.Triggered || got.DesignAudit.Reason == "" {
		t.Fatalf("passing artifact: %+v", got.DesignAudit)
	}
	for name, a := range map[string]CheckArtifact{
		"failed":     {Workflow: ConflictAnswerWorkflow, HeadSHA: "abc"},
		"other head": {Workflow: ConflictAnswerWorkflow, HeadSHA: "old", Passed: true},
		"other flow": {Workflow: "planned-build@v1", HeadSHA: "abc", Passed: true},
	} {
		if got := run(a); !got.DesignAudit.Triggered {
			t.Errorf("%s artifact must not satisfy the audit", name)
		}
	}
}

func readSpecimen(t *testing.T, policy, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", policy, name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestShippedAndRepoRulebooks(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	books, err := LoadLayered(root, "")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Rulebook{}
	for _, b := range books {
		byID[b.ID] = b
	}
	design, ref, repo := byID["design-document-style"], byID["reference-document-style"], byID["repo-pack-and-scope-rules"]
	if design.Origin != OriginBuiltin || design.RepairActor != "designer" {
		t.Fatalf("design-document-style = %+v", design)
	}
	for _, src := range []string{"design-doc", "vantage-docs", "tillr-prose-style"} {
		if !containsFold(design.Sources, src) {
			t.Errorf("design-document-style sources %v lack %s", design.Sources, src)
		}
	}
	if ref.Origin != OriginBuiltin || !containsFold(ref.DocStages, "CURRENT") || len(ref.Rules) == 0 {
		t.Fatalf("reference-document-style = %+v", ref)
	}
	if repo.Origin != OriginRepository || !containsFold(repo.Sources, "AGENTS.md") {
		t.Fatalf("repo-pack-and-scope-rules = %+v", repo)
	}
	for _, g := range []string{"AGENTS.md", ".tillr.toml", "config/tillr/**", ".agents/skills/**", "yolo-packs/**"} {
		if !containsFold(repo.Include, g) {
			t.Errorf("repo-pack-and-scope-rules include lacks %s", g)
		}
	}

	// Specimens: each policy matches its clean and faulted file alike; the fault is in
	// the text a reader quotes, and the clean file lacks it.
	faults := map[string]string{
		"design-document-style":     "line 42",
		"reference-document-style":  "line 42",
		"repo-pack-and-scope-rules": "$YOLO_DURABLE_DIR",
	}
	virtual := map[string]string{
		"design-document-style":     "docs/design/specimen-%s.md",
		"reference-document-style":  "docs/reference/specimen-%s.md",
		"repo-pack-and-scope-rules": "yolo-packs/tillr/skills/specimen-%s.md",
	}
	for policy, fault := range faults {
		for _, kind := range []string{"clean", "faulted"} {
			body := readSpecimen(t, policy, kind+".md")
			if strings.Contains(body, fault) != (kind == "faulted") {
				t.Errorf("%s/%s: fault marker %q presence is wrong", policy, kind, fault)
			}
			p := strings.Replace(virtual[policy], "%s", kind, 1)
			got := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageFinalMerge, Files: []FileChange{{Path: p, After: body}}})
			if !reflect.DeepEqual(matchedIDs(got), []string{policy}) {
				t.Errorf("%s/%s matched %v", policy, kind, matchedIDs(got))
			}
		}
	}

	// A reference document matches whatever its stage; a stage-less docs file is not a
	// live proposal and never reaches design-document-style.
	for _, stage := range []string{"BUILT", ""} {
		body := "# r\n"
		if stage != "" {
			body = doc(stage, "# r\n")
		}
		got := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageFinalMerge, Files: []FileChange{{Path: "docs/reference/x.md", After: body}}})
		if !reflect.DeepEqual(matchedIDs(got), []string{"reference-document-style"}) {
			t.Errorf("reference stage %q matched %v", stage, matchedIDs(got))
		}
	}
	stageless := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageFinalMerge, Files: []FileChange{{Path: "docs/research/x.md", After: "# notes\n"}}})
	for _, id := range matchedIDs(stageless) {
		if id == "design-document-style" {
			t.Errorf("stage-less docs file reached design-document-style")
		}
	}

	// A companion plan and a roadmap never reach design-document-style. A plan goes to its own
	// implementation-plan-style policy, and a roadmap matches nothing.
	plan := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageEarlyCut, Files: []FileChange{
		{Path: "docs/design/topic-plan.md", After: doc("DECIDED", "## Tasks\n")},
		{Path: "docs/roadmap.md", After: doc("DESIGN", "x")},
	}})
	if got := matchedIDs(plan); !reflect.DeepEqual(got, []string{ImplementationPlanStyleID}) {
		t.Fatalf("plan and roadmap matched %v", got)
	}

	// Generated web distribution assets under yolo-packs/ are excluded from repo-pack-and-scope-rules.
	for _, p := range []string{
		"yolo-packs/tillr/files/local/share/tillr/tillr-view/web/dist/index.html",
		"yolo-packs/tillr/files/local/share/tillr/tillr-view/web/dist/assets/index-DdxI23fp.js",
	} {
		got := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageFinalMerge, Files: []FileChange{{Path: p, After: "bundle"}}})
		if len(got.Rulebooks) != 0 {
			t.Errorf("dist asset %s matched %v", p, matchedIDs(got))
		}
	}

	// Go mirrors that `just pack-sync` writes under the tillr and statemap packs are excluded from
	// repo-pack-and-scope-rules, while a non-Go mirror file and a Go file elsewhere in the
	// pack still match.
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"yolo-packs/tillr/files/local/share/tillr/tillr/cmd/git-identity/main.go", nil},
		{"yolo-packs/tillr/files/local/share/tillr/tillr/go.mod", []string{"repo-pack-and-scope-rules"}},
		{"yolo-packs/statemap/files/local/share/statemap/cmd/statemap/main.go", nil},
		{"yolo-packs/statemap/files/local/share/statemap/go.mod", []string{"repo-pack-and-scope-rules"}},
		{"yolo-packs/tillr/skills/tillr-operating/helper.go", []string{"repo-pack-and-scope-rules"}},
	} {
		got := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageFinalMerge, Files: []FileChange{{Path: tc.path, After: "package main"}}})
		if !reflect.DeepEqual(matchedIDs(got), tc.want) && !(len(tc.want) == 0 && len(got.Rulebooks) == 0) {
			t.Errorf("%s matched %v, want %v", tc.path, matchedIDs(got), tc.want)
		}
	}

	// A mixed commit bundles every matching policy into one run.
	mixed := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageFinalMerge, Files: []FileChange{
		{Path: "AGENTS.md", After: "rules"},
		{Path: "config/tillr/backend-policy.json", After: "{}"},
		{Path: "docs/design/topic.md", After: readSpecimen(t, "design-document-style", "clean.md")},
		{Path: "docs/reference/r.md", After: readSpecimen(t, "reference-document-style", "clean.md")},
		{Path: "tools/tillr/x.go", After: "package x"},
	}})
	want := []string{"design-document-style", "reference-document-style", "repo-pack-and-scope-rules"}
	if got := matchedIDs(mixed); !reflect.DeepEqual(got, want) {
		t.Fatalf("mixed commit matched %v, want %v", got, want)
	}
}
