package reviewcheck

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/diffreview"
	"github.com/mschulkind-oss/tillr/reviewrules"
)

func complianceIn() ComplianceInput {
	return ComplianceInput{
		BaseSHA: "aaa", HeadSHA: "bbb", VerdictPath: "v.json",
		Policies: []reviewrules.RulebookMatch{
			{Rulebook: reviewrules.Rulebook{ID: "design-document-style", RepairActor: "designer",
				Rules: []reviewrules.Rule{{ID: "options", Text: "Options say what the person would see."}}}, Files: []string{"docs/a.md"}},
			{Rulebook: reviewrules.Rulebook{ID: "repo-pack", Rules: []reviewrules.Rule{{ID: "scope", Text: "Pack files stay in scope."}}}, Files: []string{"AGENTS.md"}},
		},
		Files: []ComplianceFile{{Path: "docs/a.md", Content: "# Q\n- Option A: bare label\n", Diff: "+- Option A: bare label"}, {Path: "AGENTS.md", Content: "x\n"}},
	}
}

func TestReviewCheckComplianceBriefBundlesPolicies(t *testing.T) {
	t.Parallel()
	b := ComplianceBrief(complianceIn())
	for _, want := range []string{"Policy design-document-style", "Policy repo-pack", "Repaired by: designer", "Repaired by: worker",
		"Options say what", "aaa..bbb", "Option A: bare label", "docs/a.md", "AGENTS.md"} {
		if !strings.Contains(b, want) {
			t.Errorf("brief lacks %q", want)
		}
	}
	if strings.Contains(b, "truncated:") || strings.Contains(b, "omitted:") {
		t.Errorf("small brief unexpectedly truncated: %s", b)
	}
}

func TestReviewCheckComplianceBriefBoundsLargeFiles(t *testing.T) {
	t.Parallel()
	bigLine := strings.Repeat("a", 1024) + "\n"
	bigContent := strings.Repeat(bigLine, 120) // ~120 KiB
	bigDiff := "+" + strings.Repeat("b", 80*1024)

	// Single oversized file is truncated within ComplianceMaxFileBytes.
	in := ComplianceInput{
		BaseSHA: "aaa", HeadSHA: "bbb", VerdictPath: "v.json",
		Policies: []reviewrules.RulebookMatch{
			{Rulebook: reviewrules.Rulebook{ID: "repo-pack"}, Files: []string{"yolo-packs/big.go"}},
		},
		Files: []ComplianceFile{{Path: "yolo-packs/big.go", Content: bigContent, Diff: bigDiff}},
	}
	single := ComplianceBrief(in)
	if len(single) > ComplianceMaxFileBytes+8*1024 {
		t.Fatalf("single-file brief too large: %d bytes", len(single))
	}
	if !strings.Contains(single, "[truncated:") || !strings.Contains(single, "read yolo-packs/big.go in worktree") {
		t.Errorf("missing truncation notice in single-file brief")
	}

	// Many large files are bounded by ComplianceMaxTotalBytes and overflow files are omitted.
	in.Files = nil
	in.Policies[0].Files = nil
	for i := range 6 {
		p := strings.Replace("yolo-packs/fileN.go", "N", string(rune('0'+i)), 1)
		in.Policies[0].Files = append(in.Policies[0].Files, p)
		in.Files = append(in.Files, ComplianceFile{Path: p, Content: bigContent, Diff: "+x\n"})
	}
	multi := ComplianceBrief(in)
	if len(multi) > ComplianceMaxTotalBytes+16*1024 {
		t.Fatalf("multi-file brief exceeded budget: %d bytes", len(multi))
	}
	if !strings.Contains(multi, "Content and diff omitted: compliance brief size budget") {
		t.Errorf("expected omission notice for overflow files")
	}
	if !strings.Contains(multi, "yolo-packs/file5.go") {
		t.Errorf("expected overflow file path to still be listed")
	}
}

func TestReviewCheckComplianceVerdict(t *testing.T) {
	t.Parallel()
	in := complianceIn()
	good := `{"outcome":"objection","findings":[{"policy":"design-document-style","heading":"options","rule_quote":"Options say what  the person","file":"docs/a.md","place":"Q","line_quote":"- Option A: bare label","why":"bare label"}]}`
	if _, err := ValidateCompliance([]byte(good), in); err != nil {
		t.Fatalf("good verdict refused: %v", err)
	}
	bad := map[string]string{
		"rule not in text": strings.Replace(good, "Options say what  the person", "Options are fine", 1),
		"line not in file": strings.Replace(good, "- Option A: bare label", "- invented", 1),
		"unknown policy":   strings.Replace(good, `"policy":"design-document-style"`, `"policy":"nope"`, 1),
		"wrong file":       strings.Replace(good, `"file":"docs/a.md"`, `"file":"AGENTS.md"`, 1),
		"wrong field type": strings.Replace(good, `"objection"`, `123`, 1),
		"pass w/ finding":  strings.Replace(good, "objection", "pass", 1),
		"empty objection":  `{"outcome":"objection","findings":[]}`,
		"empty place":      strings.Replace(good, `"place":"Q"`, `"place":""`, 1),
	}
	for name, raw := range bad {
		if _, err := ValidateCompliance([]byte(raw), in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ValidateCompliance([]byte(`{"outcome":"pass","findings":[]}`), in); err != nil {
		t.Errorf("pass refused: %v", err)
	}
	extra := strings.Replace(good, `"outcome"`, `"summary":"extra","score":1,"outcome"`, 1)
	if _, err := ValidateCompliance([]byte(extra), in); err != nil {
		t.Errorf("compliance verdict with extra fields refused: %v", err)
	}
}

func TestReviewCheckComplianceKey(t *testing.T) {
	t.Parallel()
	a := ComplianceFinding{Policy: "p", Heading: "h", File: "f", Place: "OQ-1", Why: "one wording", LineQuote: "x"}
	b := ComplianceFinding{Policy: "p", Heading: "h", File: "g", Place: "OQ-2"}
	a2 := a
	a2.Why, a2.RuleQuote = "other words", "z"
	if ComplianceKey([]ComplianceFinding{a, b}) != ComplianceKey([]ComplianceFinding{b, a2, a}) {
		t.Error("key depends on order, wording or duplicates")
	}
	c := a
	c.Place = "OQ-3"
	if ComplianceKey([]ComplianceFinding{a}) == ComplianceKey([]ComplianceFinding{c}) {
		t.Error("place not in key")
	}
	d := a
	d.LineQuote = "a different offending term"
	if ComplianceKey([]ComplianceFinding{a}) == ComplianceKey([]ComplianceFinding{d}) {
		t.Error("offending line not in key")
	}
}

// shippedDesignStyle loads the built-in design-document-style rulebook from the repository root.
func shippedDesignStyle(t *testing.T) reviewrules.Rulebook {
	t.Helper()
	books, err := reviewrules.LoadLayered(filepath.Join("..", "..", "..", ".."), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range books {
		if b.ID == "design-document-style" {
			return b
		}
	}
	t.Fatal("design-document-style is not a shipped rulebook")
	return reviewrules.Rulebook{}
}

func ruleText(t *testing.T, rb reviewrules.Rulebook, id string) string {
	t.Helper()
	for _, r := range rb.Rules {
		if r.ID == id {
			return r.Text
		}
	}
	t.Fatalf("design-document-style has no rule %s", id)
	return ""
}

func TestComplianceShippedDesignStyleEnforcesWalkthroughAndProse(t *testing.T) {
	t.Parallel()
	rb := shippedDesignStyle(t)
	walkthrough := ruleText(t, rb, "design-doc-open-question-walkthrough")
	for _, want := range []string{"four beats", "who and what they have", "why that leaves a choice", "internal id"} {
		if !strings.Contains(walkthrough, want) {
			t.Errorf("walkthrough rule lacks %q: %s", want, walkthrough)
		}
	}
	dash := ruleText(t, rb, "prose-style-no-em-dash")
	if !strings.Contains(dash, "em-dash") {
		t.Errorf("em-dash rule lacks em-dash: %s", dash)
	}

	// Positive control: the brief the drain sends the compliance seat carries both rules,
	// and an objection quoting the em-dash rule against a dashed line validates.
	const line = "The drain reads the queue, then it stops — quietly."
	in := ComplianceInput{
		BaseSHA: "aaa", HeadSHA: "bbb", VerdictPath: "v.json",
		Policies: []reviewrules.RulebookMatch{{Rulebook: rb, Files: []string{"docs/design/topic.md"}}},
		Files:    []ComplianceFile{{Path: "docs/design/topic.md", Content: line + "\n", Diff: "+" + line}},
	}
	b := ComplianceBrief(in)
	for _, want := range []string{walkthrough, dash} {
		if !strings.Contains(b, want) {
			t.Errorf("brief lacks rule text %q", want)
		}
	}
	good := `{"outcome":"objection","findings":[{"policy":"design-document-style","heading":"prose-style-no-em-dash","rule_quote":"Human-facing prose uses no em-dashes","file":"docs/design/topic.md","place":"opening","line_quote":"The drain reads the queue, then it stops — quietly.","why":"em-dash in prose"}]}`
	if _, err := ValidateCompliance([]byte(good), in); err != nil {
		t.Fatalf("em-dash objection refused: %v", err)
	}

	// Negative control: a verdict whose rule quote is not in the shipped rule is refused.
	bad := strings.Replace(good, "Human-facing prose uses no em-dashes", "Dashes are fine in prose", 1)
	if _, err := ValidateCompliance([]byte(bad), in); err == nil {
		t.Error("objection with a rule quote absent from the shipped rule was accepted")
	}
}

func landingIn(program bool, criteria ...diffreview.Criterion) LandingInput {
	return LandingInput{
		BriefInput:     diffreview.BriefInput{ItemTitle: "t", Criteria: criteria, CommitMessage: "m", DiffPath: "d", VerdictPath: "v"},
		ProgramChanged: program, ChangedPaths: []string{"config/x.toml", "main.go"},
	}
}

const landingRaw = `{"outcome":"objection","criteria":[{"id":"c1","status":"met"}],
"findings":[{"category":"missing-test","path":"config/x.toml","line":1,"what":"w","why":"y"}],
"paths":[{"path":"config/x.toml","read":true},{"path":"main.go","read":true}]}`

func TestReviewCheckLandingExemption(t *testing.T) {
	t.Parallel()
	crit := diffreview.Criterion{ID: "c1", Text: "Adds the option."}
	if b := LandingBrief(landingIn(false, crit)); !strings.Contains(b, "D-RJ3") || !strings.Contains(b, "missing-test") {
		t.Error("brief lacks the D-RJ3 rule")
	}
	withWords := landingIn(false, crit)
	withWords.RequestWordsSuffix = "\n## Saved request words (verbatim; 11 bytes)\nadd feature"
	if b := LandingBrief(withWords); !strings.HasSuffix(b, withWords.RequestWordsSuffix) {
		t.Fatalf("expected saved request words suffix at end of landing brief, got:\n%s", b)
	}
	v, dropped, err := ValidateLanding([]byte(landingRaw), landingIn(false, crit))
	if err != nil || len(dropped) != 1 || len(v.Findings) != 0 || v.Outcome != OutcomePass {
		t.Fatalf("exempt finding not dropped: %+v %v %v", v, dropped, err)
	}
	// Program behavior changed: kept.
	if v, d, err := ValidateLanding([]byte(landingRaw), landingIn(true, crit)); err != nil || len(d) != 0 || len(v.Findings) != 1 {
		t.Errorf("program change must keep it: %+v %v %v", v, d, err)
	}
	// A criterion asks for a test: kept.
	tc := diffreview.Criterion{ID: "c1", Text: "Has a test for it."}
	if v, d, _ := ValidateLanding([]byte(landingRaw), landingIn(false, tc)); len(d) != 0 || len(v.Findings) != 1 {
		t.Errorf("criterion test must keep it: %+v %v", v, d)
	}
	// A Go file is never exempt.
	goRaw := strings.Replace(landingRaw, "config/x.toml\",\"line", "main.go\",\"line", 1)
	if v, _, _ := ValidateLanding([]byte(goRaw), landingIn(false, crit)); len(v.Findings) != 1 {
		t.Error("go path exempted")
	}
}

func TestReviewCheckLandingValidation(t *testing.T) {
	t.Parallel()
	crit := diffreview.Criterion{ID: "c1", Text: "x"}
	in := landingIn(true, crit)
	cases := map[string]string{
		"missing criterion": strings.Replace(landingRaw, `{"id":"c1","status":"met"}`, "", 1),
		"bad category":      strings.Replace(landingRaw, "missing-test", "taste", 1),
		"unread path":       strings.Replace(landingRaw, `{"path":"main.go","read":true}`, "", 1),
		"pass with finding": strings.Replace(landingRaw, "objection", "pass", 1),
		"bad outcome":       strings.Replace(landingRaw, "objection", "maybe", 1),
	}
	for name, raw := range cases {
		if _, _, err := ValidateLanding([]byte(raw), in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	v, _, _ := ValidateLanding([]byte(landingRaw), in)
	same := strings.Replace(landingRaw, `"what":"w","why":"y"`, `"what":"other","why":"words"`, 1)
	v2, _, _ := ValidateLanding([]byte(same), in)
	if LandingKey(v) != LandingKey(v2) {
		t.Error("landing key depends on wording")
	}
}

func TestReviewCheckPlanReadiness(t *testing.T) {
	t.Parallel()
	in := PlanInput{PlanPath: "p-plan.md", TopicPath: "p.md", OpenQuestions: []string{"OQ-X1"}, VerdictPath: "v"}
	if b := PlanBrief(in); !strings.Contains(b, "OQ-X1") || !strings.Contains(b, "Waits on questions") {
		t.Error("brief incomplete")
	}
	ok := `{"outcome":"objection","findings":[{"task":"t1","check":"question-hold","question":"OQ-X1","why":"w"},{"task":"t2","check":"coverage","section":"## 4","why":"w"}]}`
	coverageWithoutTask := `{"outcome":"objection","findings":[{"task":"","check":"coverage","section":"## 4","why":"uncovered settled section"}]}`
	if _, err := ValidatePlan([]byte(coverageWithoutTask), in); err != nil {
		t.Fatalf("coverage finding without task refused: %v", err)
	}
	v, err := ValidatePlan([]byte(ok), in)
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"closed question":            strings.Replace(ok, "OQ-X1", "OQ-Z", 1),
		"no section":                 strings.Replace(ok, `"section":"## 4",`, "", 1),
		"taste check":                strings.Replace(ok, "coverage", "elegance", 1),
		"empty task without section": strings.Replace(coverageWithoutTask, `"section":"## 4",`, "", 1),
		"empty task without why":     strings.Replace(coverageWithoutTask, `"why":"uncovered settled section"`, `"why":""`, 1),
		"empty task on question":     strings.Replace(ok, `"task":"t1"`, `"task":""`, 1),
	} {
		if _, err := ValidatePlan([]byte(raw), in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	v2, _ := ValidatePlan([]byte(strings.ReplaceAll(ok, `"why":"w"`, `"why":"different"`)), in)
	if PlanKey(v.Findings) != PlanKey(v2.Findings) {
		t.Error("plan key depends on wording")
	}
}

func TestReviewCheckDesignAudit(t *testing.T) {
	t.Parallel()
	b := AuditBrief(AuditInput{DocPath: "d.md", Ledgers: []string{"l.md"}})
	for _, c := range AuditCategories {
		if !strings.Contains(b, c) {
			t.Errorf("brief lacks %s", c)
		}
	}
	if !strings.Contains(b, "Subjective critique is forbidden") {
		t.Error("brief does not forbid critique")
	}
	ok := `{"outcome":"objection","findings":[{"category":"stale-built-status","path":"d.md","claim":"c","checked":"rg  x","actual":"a"}]}`
	v, err := ValidateAudit([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateAudit([]byte(strings.Replace(ok, "stale-built-status", "unclear-design", 1))); err == nil {
		t.Error("subjective category accepted")
	}
	if _, err := ValidateAudit([]byte(strings.Replace(ok, `"actual":"a"`, `"actual":""`, 1))); err == nil {
		t.Error("empty actual accepted")
	}
	v2, _ := ValidateAudit([]byte(strings.Replace(strings.Replace(ok, `"claim":"c"`, `"claim":"z"`, 1), "rg  x", "rg x", 1)))
	if AuditKey(v.Findings) != AuditKey(v2.Findings) {
		t.Error("audit key depends on wording")
	}
}

func TestReviewCheckCombineAndRepeat(t *testing.T) {
	t.Parallel()
	objs := []Objection{
		{Reader: ReaderReview, Actor: ActorWorker, File: "z.go", Text: "bug"},
		{Reader: ReaderCompliance, Actor: ActorDesigner, File: "docs/a.md", Text: "style"},
		{Reader: ReaderReview, Actor: ActorWorker, File: "docs/a.md", Text: "mismatch"},
	}
	one := CombineReturn(objs, true)
	if len(one) != 1 || one[0].Objections[0].File != "docs/a.md" || one[0].Objections[2].File != "z.go" || one[0].Objections[0].Reader != ReaderCompliance {
		t.Fatalf("same-writer batch wrong: %+v", one)
	}
	two := CombineReturn(objs, false)
	if len(two) != 2 || two[0].Actor != ActorDesigner || len(two[0].Objections) != 1 || two[1].Actor != ActorWorker || len(two[1].Objections) != 2 {
		t.Fatalf("split batches wrong: %+v", two)
	}
	if got := FormatBatch(two[0]); !strings.Contains(got, "designer") || !strings.Contains(got, "[compliance] docs/a.md") {
		t.Errorf("format: %s", got)
	}
	if CombineReturn(nil, true) != nil {
		t.Error("empty input made a batch")
	}
	if r := IdenticalRepeats([]string{"a", "b"}, []string{"c", "b"}); len(r) != 1 || r[0] != "b" {
		t.Errorf("repeat: %v", r)
	}
	if r := IdenticalRepeats(nil, []string{"c"}); len(r) != 0 {
		t.Errorf("false repeat: %v", r)
	}
}

func TestReviewCheckGeminiExtraFieldsAndBriefSchemas(t *testing.T) {
	t.Parallel()
	crit := diffreview.Criterion{ID: "c1", Text: "Adds the option."}
	in := landingIn(true, crit)

	// Regression: gemini-4-neon verdict.json payloads include top-level summary and
	// criteria[].evidence fields.
	geminiPass := `{
		"outcome": "pass",
		"summary": "All criteria are met and all changed paths were read.",
		"criteria": [
			{"id": "c1", "status": "met", "evidence": "Verified in main.go and config/x.toml."}
		],
		"findings": [],
		"paths": [
			{"path": "config/x.toml", "read": true},
			{"path": "main.go", "read": true}
		]
	}`
	vPass, dropped, err := ValidateLanding([]byte(geminiPass), in)
	if err != nil {
		t.Fatalf("ValidateLanding(geminiPass) refused: %v", err)
	}
	if vPass.Outcome != OutcomePass || len(dropped) != 0 || len(vPass.Criteria) != 1 || vPass.Criteria[0].Status != "met" {
		t.Fatalf("unexpected decoded pass verdict: %+v", vPass)
	}

	geminiObjection := `{
		"outcome": "objection",
		"summary": "Found one bug in main.go.",
		"criteria": [
			{"id": "c1", "status": "not-met", "evidence": "Missing nil check in main.go:12."}
		],
		"findings": [
			{"category": "bug", "path": "main.go", "line": 12, "what": "nil deref", "why": "panics on nil", "extra": "ignored"}
		],
		"paths": [
			{"path": "config/x.toml", "read": true},
			{"path": "main.go", "read": true}
		]
	}`
	vObj, _, err := ValidateLanding([]byte(geminiObjection), in)
	if err != nil {
		t.Fatalf("ValidateLanding(geminiObjection) refused: %v", err)
	}
	if vObj.Outcome != OutcomeObjection || len(vObj.Findings) != 1 || vObj.Findings[0].Category != "bug" {
		t.Fatalf("unexpected decoded objection verdict: %+v", vObj)
	}

	// Required fields and types remain strictly validated even with extra fields present.
	if _, _, err := ValidateLanding([]byte(`{"outcome":"pass","summary":"x","criteria":[{"id":"c1","status":"met","evidence":"e"}],"findings":[],"paths":[{"path":"config/x.toml","read":"yes"},{"path":"main.go","read":true}]}`), in); err == nil {
		t.Error("invalid bool type in paths[].read was accepted")
	}
	if _, _, err := ValidateLanding([]byte(`{"outcome":"pass","summary":"x","criteria":[],"findings":[],"paths":[{"path":"config/x.toml","read":true},{"path":"main.go","read":true}]}`), in); err == nil {
		t.Error("missing criterion entry was accepted")
	}

	// Sibling post-gate decoders accept extra fields while validating required fields.
	planIn := PlanInput{PlanPath: "p-plan.md", TopicPath: "p.md", OpenQuestions: []string{"OQ-X1"}, VerdictPath: "v"}
	if _, err := ValidatePlan([]byte(`{"outcome":"pass","summary":"looks good","findings":[]}`), planIn); err != nil {
		t.Errorf("ValidatePlan with summary refused: %v", err)
	}
	if _, err := ValidateAudit([]byte(`{"outcome":"pass","summary":"facts match","findings":[]}`)); err != nil {
		t.Errorf("ValidateAudit with summary refused: %v", err)
	}

	// LandingBrief and sibling post-gate prompts explicitly state the exact verdict.json schema.
	lb := LandingBrief(in)
	for _, want := range []string{`"outcome": "pass"|"objection"|"cannot-judge"`, `"criteria":`, `"findings":`, `"paths":`} {
		if !strings.Contains(lb, want) {
			t.Errorf("LandingBrief missing schema token %s", want)
		}
	}
	cb := ComplianceBrief(complianceIn())
	for _, want := range []string{`"outcome": "pass"|"objection"`, `"findings":`, `"rule_quote":`, `"line_quote":`} {
		if !strings.Contains(cb, want) {
			t.Errorf("ComplianceBrief missing schema token %s", want)
		}
	}
	pb := PlanBrief(planIn)
	for _, want := range []string{`"outcome": "pass"|"objection"`, `"findings":`, `"task":`, `"check":`} {
		if !strings.Contains(pb, want) {
			t.Errorf("PlanBrief missing schema token %s", want)
		}
	}
	ab := AuditBrief(AuditInput{DocPath: "d.md"})
	for _, want := range []string{`"outcome": "pass"|"objection"`, `"findings":`, `"category":`, `"actual":`} {
		if !strings.Contains(ab, want) {
			t.Errorf("AuditBrief missing schema token %s", want)
		}
	}
}

func TestProseOnlyComplianceHelpers(t *testing.T) {
	t.Parallel()
	if !IsProseOnlyCompliance("design-document-style", "design-doc-tradeoffs") {
		t.Fatal("design-document-style / design-doc-tradeoffs must be prose-only")
	}
	if !IsProseOnlyCompliance("custom-policy", "design-doc-tradeoffs") {
		t.Fatal("design-doc-tradeoffs heading must be prose-only regardless of policy")
	}
	if !IsProseOnlyCompliance("reference-document-style", "reference-present-tense") {
		t.Fatal("reference-document-style must be prose-only")
	}
	if IsProseOnlyCompliance("repo-pack-and-scope-rules", "agents-no-scratch-citation") {
		t.Fatal("repo-pack-and-scope-rules must not be prose-only")
	}
	if IsProseOnlyCompliance("notes-style", "no-todo") {
		t.Fatal("non-prose rulebook must not be prose-only")
	}

	key := ComplianceKey([]ComplianceFinding{
		{Policy: "design-document-style", Heading: "design-doc-tradeoffs", File: "docs/design/a.md", Place: "Section 3"},
		{Policy: "repo-pack-and-scope-rules", Heading: "agents-no-scratch-citation", File: "AGENTS.md", Place: "top"},
	})
	tuples := ComplianceKeyTuples(key)
	if len(tuples) != 2 {
		t.Fatalf("ComplianceKeyTuples = %+v, want 2 tuples", tuples)
	}
	if tuples[0] != [4]string{"design-document-style", "design-doc-tradeoffs", "docs/design/a.md", "Section 3"} {
		t.Fatalf("tuples[0] = %+v", tuples[0])
	}
	if got := ComplianceKeyTuples("landing:bug:a.go"); got != nil {
		t.Fatalf("non-compliance key tuples = %+v, want nil", got)
	}

	recomputed := ComplianceKeyFromObjections([]Objection{
		{Reader: ReaderCompliance, Policy: "repo-pack-and-scope-rules", Heading: "agents-no-scratch-citation", File: "AGENTS.md", Place: "top"},
	})
	want := ComplianceKey([]ComplianceFinding{
		{Policy: "repo-pack-and-scope-rules", Heading: "agents-no-scratch-citation", File: "AGENTS.md", Place: "top"},
	})
	if recomputed != want {
		t.Fatalf("ComplianceKeyFromObjections = %q, want %q", recomputed, want)
	}
}

<<<<<<< ours
func TestComplianceRepeatsKeysSpecificFindingByPlace(t *testing.T) {
=======
func TestComplianceRepeatsMatchesFindingPlaceAndIgnoresWording(t *testing.T) {
>>>>>>> theirs
	t.Parallel()
	prior := []string{ComplianceKey([]ComplianceFinding{
		{Policy: "p", Heading: "h", File: "a.md", Place: "S1", LineQuote: "old term"},
		{Policy: "p", Heading: "g", File: "a.md", Place: "S2", LineQuote: "fixed term"},
	})}
<<<<<<< ours
	moved := []Objection{
		{Policy: "p", Heading: "h", File: "a.md", Place: "S9", Text: "reworded"},
		{Policy: "p", Heading: "h", File: "a.md", Place: "S10"},
		{Policy: "p", Heading: "h", File: "b.md", Place: "S1"},
		{Policy: "", Heading: "h", File: "a.md", Place: "S1"},
	}
	if got := ComplianceRepeats(prior, moved); len(got) != 0 {
		t.Fatalf("moved findings repeated: %q", got)
	}

	same := []Objection{{Policy: "p", Heading: "h", File: "a.md", Place: "S1", Text: "different wording"}}
	got := ComplianceRepeats(prior, same)
	if len(got) != 1 || got[0] != "compliance-repeat:p\x1fh\x1fa.md\x1fS1" {
		t.Fatalf("ComplianceRepeats = %q, want the same wording-independent finding key", got)
=======
	objs := []Objection{
		{Policy: "p", Heading: "h", File: "a.md", Place: "S1", LineQuote: "old term", Text: "reworded"},
		{Policy: "p", Heading: "h", File: "a.md", Place: "S1", LineQuote: "new term", Text: "same place, different finding"},
		{Policy: "p", Heading: "h", File: "a.md", Place: "S9", LineQuote: "old term", Text: "same rule, different place"},
		{Policy: "p", Heading: "h", File: "b.md", Place: "S1"},
		{Policy: "", Heading: "h", File: "a.md", Place: "S1"},
	}
	got := ComplianceRepeats(prior, objs)
	if len(got) != 1 || !strings.Contains(got[0], "p\x1fh\x1fa.md\x1fS1") {
		t.Fatalf("ComplianceRepeats = %q, want one repeat of (p, h, a.md, S1)", got)
>>>>>>> theirs
	}
	if r := ComplianceRepeats(nil, same); len(r) != 0 {
		t.Fatalf("no prior must not repeat: %q", r)
	}
}

func TestExpansionBriefsIncludeFactCheckRulingsAndQueryGuidance(t *testing.T) {
	fc := "### Deterministic Fact-Check Preflight (`fact_check_report`)\n- Paths checked: 1 (missing: 0)\n"
	rr := "# docs:rulings-roadmap\n- Ruling A\n"

	compBrief := ComplianceBrief(ComplianceInput{
		BaseSHA:         "base",
		HeadSHA:         "head",
		VerdictPath:     "verdict.json",
		FactCheckReport: fc,
		RulingsRoadmap:  rr,
	})
	landBrief := LandingBrief(LandingInput{
		ChangedPaths:    []string{"tools/a.go"},
		FactCheckReport: fc,
		RulingsRoadmap:  rr,
	})
	planBrief := PlanBrief(PlanInput{
		PlanPath:        "docs/design/x-plan.md",
		TopicPath:       "docs/design/x.md",
		VerdictPath:     "verdict.json",
		FactCheckReport: fc,
		RulingsRoadmap:  rr,
	})
	auditBrief := AuditBrief(AuditInput{
		DocPath:         "docs/design/x.md",
		VerdictPath:     "verdict.json",
		FactCheckReport: fc,
		RulingsRoadmap:  rr,
	})

	for name, brief := range map[string]string{
		"compliance": compBrief,
		"landing":    landBrief,
		"plan":       planBrief,
		"audit":      auditBrief,
	} {
		for _, want := range []string{"## Fact-Check Preflight", "Paths checked: 1", "## Rulings & Roadmap Digest", "Ruling A", "tillr-drain context query <node_id> [--param k=v]", "use only"} {
			if !strings.Contains(brief, want) {
				t.Fatalf("%s brief missing %q:\n%s", name, want, brief)
			}
		}
	}
}

func TestValidateLandingExcludesBuiltWebDistPaths(t *testing.T) {
	t.Parallel()
	criterion := diffreview.Criterion{ID: "c1", Text: "Updates the UI."}
	in := LandingInput{
		ProgramChanged: true,
		BriefInput:     diffreview.BriefInput{Criteria: []diffreview.Criterion{criterion}},
		ChangedPaths: []string{
			"tools/tillr-view/web/src/App.tsx",
			"tools/tillr-drain/internal/example.go",
			"tools/tillr-view/web/dist/index.html",
			"tools/tillr-view/web/dist/assets/index-abc123.js",
			"tools/tillr-view/web/dist-source-digest",
			"yolo-packs/tillr/tillr-view/web/dist/assets/index-abc123.js",
			"web/dist/bundle.js",
		},
	}

	passWithSourceRead := `{"outcome":"pass","criteria":[{"id":"c1","status":"met"}],"findings":[],"paths":[{"path":"tools/tillr-view/web/src/App.tsx","read":true},{"path":"tools/tillr-drain/internal/example.go","read":true}]}`
	if verdict, _, err := ValidateLanding([]byte(passWithSourceRead), in); err != nil || verdict.Outcome != OutcomePass {
		t.Fatalf("ValidateLanding with omitted built paths = %+v, %v; want pass", verdict, err)
	}

	passWithUnreadBuiltPath := `{"outcome":"pass","criteria":[{"id":"c1","status":"met"}],"findings":[],"paths":[{"path":"tools/tillr-view/web/src/App.tsx","read":true},{"path":"tools/tillr-drain/internal/example.go","read":true},{"path":"tools/tillr-view/web/dist/assets/index-abc123.js","read":false}]}`
	if _, _, err := ValidateLanding([]byte(passWithUnreadBuiltPath), in); err != nil {
		t.Fatalf("ValidateLanding with unread built path failed: %v", err)
	}

	missingSource := `{"outcome":"pass","criteria":[{"id":"c1","status":"met"}],"findings":[],"paths":[{"path":"tools/tillr-view/web/src/App.tsx","read":true},{"path":"tools/tillr-view/web/dist/index.html","read":true}]}`
	if _, _, err := ValidateLanding([]byte(missingSource), in); err == nil {
		t.Fatal("ValidateLanding accepted omitted tools source path")
	}

	unreadSource := `{"outcome":"pass","criteria":[{"id":"c1","status":"met"}],"findings":[],"paths":[{"path":"tools/tillr-view/web/src/App.tsx","read":true},{"path":"tools/tillr-drain/internal/example.go","read":false}]}`
	if _, _, err := ValidateLanding([]byte(unreadSource), in); err == nil {
		t.Fatal("ValidateLanding accepted unread tools source path")
	}
}

func TestReviewCheckPlanAcceptsSettledQuestionHoldFromPlanText(t *testing.T) {
	t.Parallel()
	in := PlanInput{PlanPath: "p-plan.md", TopicPath: "p.md", OpenQuestions: []string{"OQ-X1"}, VerdictPath: "v",
		PlanText: "## Task t1\n\nWaits on questions: OQ-X1, OQ-GW1\n"}
	settled := `{"outcome":"objection","findings":[{"task":"t1","check":"question-hold","question":"OQ-GW1","why":"settled question still listed"}]}`
	if _, err := ValidatePlan([]byte(settled), in); err != nil {
		t.Fatalf("settled question-hold finding from plan text refused: %v", err)
	}
	for name, q := range map[string]string{
		"empty question":       ``,
		"bare prefix":          `OQ-`,
		"invented question":    `OQ-ZZ9`,
		"prefix of plan id":    `OQ-GW`,
		"not an OQ id in plan": `GW1`,
	} {
		raw := strings.Replace(settled, `"question":"OQ-GW1"`, `"question":"`+q+`"`, 1)
		if _, err := ValidatePlan([]byte(raw), in); err == nil {
			t.Errorf("%s: accepted question %q", name, q)
		}
	}
	unknown := strings.Replace(settled, "OQ-GW1", "OQ-NOPE", 1)
	if _, err := ValidatePlan([]byte(unknown), in); err == nil {
		t.Error("question absent from open list and plan text accepted")
	}
}

func TestReviewCheckComplianceAcceptsPolicyPrefix(t *testing.T) {
	t.Parallel()
	in := complianceIn()
	prefixed := `{"outcome":"objection","findings":[{"policy":"Policy design-document-style","heading":"options","rule_quote":"Options say what  the person","file":"docs/a.md","place":"Q","line_quote":"- Option A: bare label","why":"bare label"}]}`
	v, err := ValidateCompliance([]byte(prefixed), in)
	if err != nil {
		t.Fatalf("'Policy <id>' verdict refused: %v", err)
	}
	if got := v.Findings[0].Policy; got != "design-document-style" {
		t.Errorf("policy normalized to %q, want bare id", got)
	}
	if key := ComplianceKey(v.Findings); !strings.Contains(key, "design-document-style\x1foptions") || strings.Contains(key, "Policy ") {
		t.Errorf("compliance key not canonical: %q", key)
	}
	unknown := strings.Replace(prefixed, "Policy design-document-style", "Policy nope", 1)
	if _, err := ValidateCompliance([]byte(unknown), in); err == nil {
		t.Error("'Policy <unknown id>' accepted")
	}
}

func TestReviewCheckComplianceBriefStatesBarePolicyAndEscaping(t *testing.T) {
	t.Parallel()
	b := ComplianceBrief(complianceIn())
	for _, want := range []string{"bare rulebook ID", "without the \"Policy \" prefix", "must be written as \\\""} {
		if !strings.Contains(b, want) {
			t.Errorf("brief lacks %q", want)
		}
	}
}
