package definition

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const sample = `{"definition":"findings","version":1,"states":["queued","waiting","closed","done"],"ready":"queued","blocked":"waiting","closed":"closed","finished":["done","closed"],"transitions":[{"from":"queued","to":"done"},{"from":"done","to":"queued"}],"prerequisites":[],"completes":"hook","hooks":{"argv":["checker","--verbose"],"names":["complete-item"]}}`

func TestRead(t *testing.T) {
	d, err := Read(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "findings" || d.Version != 1 || d.Retention != "keep" || d.BriefTemplate != "" || d.Transitions[1] != (Transition{From: "done", To: "queued"}) || !reflect.DeepEqual(d.Hooks, &Hooks{Argv: []string{"checker", "--verbose"}, Names: []string{"complete-item"}}) {
		t.Fatalf("decoded: %+v", d)
	}
	withEmptyArgument, err := Read(strings.NewReader(strings.Replace(sample, `"--verbose"`, `""`, 1)))
	if err != nil || withEmptyArgument.Hooks.Argv[1] != "" {
		t.Fatalf("valid empty argument: %+v, %v", withEmptyArgument, err)
	}
	path := filepath.Join(t.TempDir(), "definition.json")
	if err := os.WriteFile(path, []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil || !reflect.DeepEqual(loaded, d) {
		t.Fatalf("Load: %+v, %v", loaded, err)
	}
	if _, err := Load(path + ".missing"); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestReadRefusals(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, key string }{
		{"unknown", `"version":1`, `"surprise":true,"version":1`, "surprise"},
		{"unknown role spelling", `"ready":"queued"`, `"READY":"queued"`, "READY"},
		{"unknown transition spelling", `"from":"queued"`, `"FROM":"queued"`, "FROM"},
		{"unknown hook spelling", `"argv":["checker","--verbose"]`, `"ARGV":["checker","--verbose"]`, "ARGV"},
		{"duplicate parent bypass", `"hooks":{"argv":["checker","--verbose"],"names":["complete-item"]}`, `"hooks":{"ARGV":["checker","--verbose"]},"hooks":{"names":["complete-item"]}`, "ARGV"},
		{"duplicate parent", `"hooks":{"argv":["checker","--verbose"],"names":["complete-item"]}`, `"hooks":{"argv":["checker"]},"hooks":{"names":["complete-item"]}`, "hooks"},
		{"duplicate nested key", `"from":"queued"`, `"from":"missing","from":"queued"`, "from"},
		{"null argument", `"argv":["checker","--verbose"]`, `"argv":["checker",null]`, "argv"},
		{"null prerequisite", `"prerequisites":[]`, `"prerequisites":[null]`, "prerequisites"},
		{"duplicate state", `"queued","waiting"`, `"queued","queued"`, "states"},
		{"empty state", `"queued","waiting"`, `"queued",""`, "states"},
		{"ready", `"ready":"queued"`, `"ready":"missing"`, "ready"},
		{"blocked", `"blocked":"waiting"`, `"blocked":"missing"`, "blocked"},
		{"closed", `"closed":"closed"`, `"closed":"missing"`, "closed"},
		{"finished", `"finished":["done","closed"]`, `"finished":["missing"]`, "finished"},
		{"from", `"from":"queued"`, `"from":"missing"`, "transitions"},
		{"to", `"to":"done"`, `"to":"missing"`, "transitions"},
		{"unknown transition key", `"from":"queued"`, `"from":"queued","unless":true`, "unless"},
		{"prerequisite", `"prerequisites":[]`, `"prerequisites":["magic"]`, "prerequisites"},
		{"name", `"definition":"findings"`, `"definition":""`, "definition"},
		{"version", `"version":1`, `"version":2`, "version"},
		{"version type", `"version":1`, `"version":"1"`, "version"},
		{"completion", `"completes":"hook"`, `"completes":"anything"`, "completes"},
		{"retention", `"version":1`, `"version":1,"retention":"delete"`, "retention"},
		{"empty retention", `"version":1`, `"version":1,"retention":""`, "retention"},
		{"null retention", `"version":1`, `"version":1,"retention":null`, "retention"},
		{"null template", `"version":1`, `"version":1,"brief_template":null`, "brief_template"},
		{"no hook program", `"argv":["checker","--verbose"]`, `"argv":[]`, "hooks"},
		{"blank executable", `"argv":["checker","--verbose"]`, `"argv":[" "]`, "hooks"},
		{"no hook names", `"names":["complete-item"]`, `"names":[]`, "hooks"},
		{"blank hook name", `"names":["complete-item"]`, `"names":[""]`, "hooks"},
		{"unknown hook key", `"names":["complete-item"]`, `"names":["complete-item"],"shell":true`, "shell"},
		{"observability unknown key", `"version":1`, `"version":1,"observability":{"extra":true}`, "extra"},
		{"observability duplicate key", `"version":1`, `"version":1,"observability":{"progress_event":"a","progress_event":"b"}`, "progress_event"},
		{"observability null progress_event", `"version":1`, `"version":1,"observability":{"progress_event":null}`, "progress_event"},
		{"observability null rule_pack", `"version":1`, `"version":1,"observability":{"rule_pack":null}`, "rule_pack"},
		{"observability empty progress_event", `"version":1`, `"version":1,"observability":{"progress_event":""}`, "progress_event"},
		{"observability blank progress_event", `"version":1`, `"version":1,"observability":{"progress_event":"  "}`, "progress_event"},
		{"observability untrimmed progress_event", `"version":1`, `"version":1,"observability":{"progress_event":" land.landing "}`, "progress_event"},
		{"observability empty rule_pack", `"version":1`, `"version":1,"observability":{"rule_pack":""}`, "rule_pack"},
		{"observability leading slash rule_pack", `"version":1`, `"version":1,"observability":{"rule_pack":"/charters/a.toml"}`, "rule_pack"},
		{"observability parent segment rule_pack", `"version":1`, `"version":1,"observability":{"rule_pack":"../a.toml"}`, "rule_pack"},
		{"observability dot segment rule_pack", `"version":1`, `"version":1,"observability":{"rule_pack":"./a.toml"}`, "rule_pack"},
		{"observability empty segment rule_pack", `"version":1`, `"version":1,"observability":{"rule_pack":"charters//a.toml"}`, "rule_pack"},
		{"observability backslash rule_pack", `"version":1`, `"version":1,"observability":{"rule_pack":"charters\\a.toml"}`, "rule_pack"},
		{"observability non-toml rule_pack", `"version":1`, `"version":1,"observability":{"rule_pack":"charters/a.json"}`, "rule_pack"},
		{"observability bare toml rule_pack", `"version":1`, `"version":1,"observability":{"rule_pack":".toml"}`, "rule_pack"},
		{"default_criteria blank id", `"version":1`, `"version":1,"default_criteria":[{"criterion_id":" ","text":"ok"}]`, "default_criteria"},
		{"default_criteria blank text", `"version":1`, `"version":1,"default_criteria":[{"criterion_id":"c1","text":"  "}]`, "default_criteria"},
		{"default_criteria duplicate id", `"version":1`, `"version":1,"default_criteria":[{"criterion_id":"c1","text":"a"},{"criterion_id":"c1","text":"b"}]`, "default_criteria"},
		{"default_criteria unknown claim_class", `"version":1`, `"version":1,"default_criteria":[{"criterion_id":"c1","text":"a","claim_class":"magic"}]`, "claim_class"},
		{"default_criteria unknown key", `"version":1`, `"version":1,"default_criteria":[{"criterion_id":"c1","text":"a","extra":true}]`, "extra"},
		{"intake_sources null element", `"version":1`, `"version":1,"intake_sources":["request",null]`, "intake_sources"},
		{"intake_sources blank", `"version":1`, `"version":1,"intake_sources":[" "]`, "intake_sources"},
		{"intake_sources unknown", `"version":1`, `"version":1,"intake_sources":["magic"]`, "intake_sources"},
		{"intake_sources duplicate", `"version":1`, `"version":1,"intake_sources":["request","request"]`, "intake_sources"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Read(strings.NewReader(strings.Replace(sample, tc.old, tc.replacement, 1)))
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("want error naming %s, got %v", tc.key, err)
			}
		})
	}
	for _, input := range []string{"", "null", "[]", sample + `{}`, sample + ` garbage`} {
		if _, err := Read(strings.NewReader(input)); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(sample), &record); err != nil {
		t.Fatal(err)
	}
	delete(record, "hooks")
	body, _ := json.Marshal(record)
	if _, err := Read(strings.NewReader(string(body))); err == nil || !strings.Contains(err.Error(), "hooks") {
		t.Fatalf("hook completion without hooks: %v", err)
	}
}

func TestDefaultsAndIndependentReads(t *testing.T) {
	d, err := Read(strings.NewReader(`{"definition":"minimal","version":1,"states":["ready"],"ready":"ready","blocked":"ready","closed":"ready","completes":"landing"}`))
	if err != nil {
		t.Fatal(err)
	}
	if d.Retention != "keep" || d.BriefTemplate != "" || d.Hooks != nil || len(d.Finished) != 0 || len(d.Transitions) != 0 || len(d.Prerequisites) != 0 || len(d.DefaultCriteria) != 0 {
		t.Fatalf("defaults: %+v", d)
	}
	nullCriteria, err := Read(strings.NewReader(`{"definition":"minimal","version":1,"states":["ready"],"ready":"ready","blocked":"ready","closed":"ready","completes":"landing","default_criteria":null}`))
	if err != nil || len(nullCriteria.DefaultCriteria) != 0 {
		t.Fatalf("null default_criteria: %+v, %v", nullCriteria, err)
	}
	withCriteria, err := Read(strings.NewReader(`{"definition":"minimal","version":1,"states":["ready"],"ready":"ready","blocked":"ready","closed":"ready","completes":"landing","default_criteria":[{"criterion_id":"c1","text":"First"},{"criterion_id":"c2","text":"Second","claim_class":"direction"}]}`))
	if err != nil {
		t.Fatalf("valid default_criteria: %v", err)
	}
	if !reflect.DeepEqual(withCriteria.DefaultCriteria, []DefaultCriterion{
		{CriterionID: "c1", Text: "First"},
		{CriterionID: "c2", Text: "Second", ClaimClass: "direction"},
	}) {
		t.Fatalf("decoded default_criteria: %+v", withCriteria.DefaultCriteria)
	}
	d.Retention = ""
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "retention") {
		t.Fatalf("Validate must not apply defaults: %v", err)
	}
	first, err := GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	first.States[0] = "mutated"
	second, err := GitLanding()
	if err != nil || second.States[0] != "not-started" {
		t.Fatalf("shared embedded data: %+v, %v", second, err)
	}
}

func TestPerKindDefaultCriteria(t *testing.T) {
	raw := `{
		"definition": "mixed",
		"version": 1,
		"states": ["queued", "waiting", "closed", "done"],
		"ready": "queued",
		"blocked": "waiting",
		"closed": "closed",
		"finished": ["done", "closed"],
		"transitions": [{"from": "queued", "to": "done"}],
		"completes": "hook",
		"hooks": {"argv": ["hook"], "names": ["complete-item"]},
		"default_kind": "task",
		"default_criteria": [
			{"criterion_id": "top1", "text": "Top-level check"}
		],
		"kinds": {
			"task": {
				"default_seat": "build"
			},
			"finding": {
				"default_criteria": [
					{"criterion_id": "f1", "text": "Finding is verified"},
					{"criterion_id": "f2", "text": "Disposition is recorded", "claim_class": "direction"}
				]
			},
			"audit": {
				"states": ["queued", "waiting", "closed", "done"],
				"ready": "queued",
				"blocked": "waiting",
				"closed": "closed",
				"finished": ["done", "closed"],
				"transitions": [{"from": "queued", "to": "done"}],
				"default_criteria": [
					{"criterion_id": "a1", "text": "Audit report filed"}
				]
			}
		}
	}`
	d, err := Read(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("Read per-kind default_criteria: %v", err)
	}
	wantTop := []DefaultCriterion{{CriterionID: "top1", Text: "Top-level check"}}
	wantFinding := []DefaultCriterion{
		{CriterionID: "f1", Text: "Finding is verified"},
		{CriterionID: "f2", Text: "Disposition is recorded", ClaimClass: "direction"},
	}
	wantAudit := []DefaultCriterion{{CriterionID: "a1", Text: "Audit report filed"}}

	if got := d.DefaultCriteriaFor("finding"); !reflect.DeepEqual(got, wantFinding) {
		t.Fatalf("DefaultCriteriaFor(finding) = %+v, want %+v", got, wantFinding)
	}
	if got := d.DefaultCriteriaFor("audit"); !reflect.DeepEqual(got, wantAudit) {
		t.Fatalf("DefaultCriteriaFor(audit) = %+v, want %+v", got, wantAudit)
	}
	if got := d.DefaultCriteriaFor("task"); !reflect.DeepEqual(got, wantTop) {
		t.Fatalf("DefaultCriteriaFor(task) = %+v, want fallback %+v", got, wantTop)
	}
	if got := d.DefaultCriteriaFor(""); !reflect.DeepEqual(got, wantTop) {
		t.Fatalf("DefaultCriteriaFor('') = %+v, want default_kind fallback %+v", got, wantTop)
	}

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{
			name: "blank id",
			body: `{"definition":"m","version":1,"states":["ready"],"ready":"ready","blocked":"ready","closed":"ready","completes":"landing","kinds":{"finding":{"default_criteria":[{"criterion_id":" ","text":"ok"}]}}}`,
			want: "kinds.finding.default_criteria[0].criterion_id",
		},
		{
			name: "blank text",
			body: `{"definition":"m","version":1,"states":["ready"],"ready":"ready","blocked":"ready","closed":"ready","completes":"landing","kinds":{"finding":{"default_criteria":[{"criterion_id":"f1","text":"  "}]}}}`,
			want: "kinds.finding.default_criteria[0].text",
		},
		{
			name: "duplicate id",
			body: `{"definition":"m","version":1,"states":["ready"],"ready":"ready","blocked":"ready","closed":"ready","completes":"landing","kinds":{"finding":{"default_criteria":[{"criterion_id":"f1","text":"a"},{"criterion_id":"f1","text":"b"}]}}}`,
			want: "kinds.finding.default_criteria: duplicate",
		},
		{
			name: "unknown claim_class",
			body: `{"definition":"m","version":1,"states":["ready"],"ready":"ready","blocked":"ready","closed":"ready","completes":"landing","kinds":{"finding":{"default_criteria":[{"criterion_id":"f1","text":"a","claim_class":"magic"}]}}}`,
			want: "kinds.finding.default_criteria[0].claim_class",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Read(strings.NewReader(tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Read(%s) = %v, want %q", tc.name, err, tc.want)
			}
		})
	}
}

func TestGitLandingAcceptsTillrLoopHooksWithoutChangingDefault(t *testing.T) {
	d, err := GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	if d.Hooks != nil {
		t.Fatal("embedded definition must leave hooks unset")
	}
	d.Hooks = &Hooks{Argv: []string{"tillr-loop"}, Names: []string{"gate", "land", "verdict", "fixer-gate", "replay", "rolling"}}
	body, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Read(strings.NewReader(string(body)))
	if err != nil || !reflect.DeepEqual(got, d) {
		t.Fatalf("Git landing with tillr-loop: %+v / %v", got, err)
	}
	fresh, err := GitLanding()
	if err != nil || fresh.Hooks != nil {
		t.Fatalf("hook opt-in changed embedded default: %+v / %v", fresh, err)
	}
}

func TestGitLandingLiteralValues(t *testing.T) {
	got, err := GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	want := Definition{
		Name: GitLandingName, Version: 1,
		States: []string{"not-started", "blocked", "in-queue", "landed", "resolved-elsewhere", "closed"},
		Ready:  "in-queue", Blocked: "blocked", Closed: "closed",
		Finished: []string{"landed", "resolved-elsewhere", "closed"},
		Transitions: []Transition{
			{"not-started", "blocked"}, {"not-started", "in-queue"}, {"not-started", "landed"}, {"not-started", "resolved-elsewhere"}, {"not-started", "closed"},
			{"blocked", "not-started"}, {"blocked", "in-queue"}, {"blocked", "landed"}, {"blocked", "resolved-elsewhere"}, {"blocked", "closed"},
			{"in-queue", "not-started"}, {"in-queue", "blocked"}, {"in-queue", "landed"}, {"in-queue", "resolved-elsewhere"}, {"in-queue", "closed"},
			{"landed", "in-queue"},
			{"resolved-elsewhere", "in-queue"},
			{"closed", "not-started"}, {"closed", "blocked"}, {"closed", "in-queue"},
		},
		Prerequisites: []string{"design-document", "design-questions", "owner-clean"},
		Completes:     "landing", Retention: "keep", BriefTemplate: "", Hooks: nil,
		DocumentPaths: []string{"docs/**/*.md"},
		IntakeSources: []string{
			IntakeSourceSyncDesign, IntakeSourceSyncPlan, IntakeSourceSyncBlock,
			IntakeSourceIdea, IntakeSourceComment, IntakeSourceRequest,
			IntakeSourceDocTriage, IntakeSourceSplit, IntakeSourceGenerated,
			IntakeSourceAlertTriage,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("embedded definition:\n got %+v\nwant %+v", got, want)
	}
}

func TestObservability(t *testing.T) {
	base := `{"definition":"minimal","version":1,"states":["ready"],"ready":"ready","blocked":"ready","closed":"ready","completes":"landing"`
	for _, tc := range []struct {
		name string
		raw  string
		want *Observability
	}{
		{"omitted", base + `}`, nil},
		{"null", base + `,"observability":null}`, nil},
		{"empty object", base + `,"observability":{}}`, &Observability{}},
		{"valid both", base + `,"observability":{"progress_event":"land.landing","rule_pack":"charters/default.toml"}}`, &Observability{ProgressEvent: "land.landing", RulePack: "charters/default.toml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := Read(strings.NewReader(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(d.Observability, tc.want) {
				t.Fatalf("got %+v, want %+v", d.Observability, tc.want)
			}
		})
	}
	d, err := Read(strings.NewReader(base + `}`))
	if err != nil {
		t.Fatal(err)
	}
	d.Observability = &Observability{ProgressEvent: " "}
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "observability.progress_event") {
		t.Fatalf("Validate blank progress_event: %v", err)
	}
	d.Observability = &Observability{RulePack: "../bad.toml"}
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "observability.rule_pack") {
		t.Fatalf("Validate invalid rule_pack: %v", err)
	}
}

func TestIntakeSources(t *testing.T) {
	base := `{"definition":"minimal","version":1,"states":["ready"],"ready":"ready","blocked":"ready","closed":"ready","completes":"landing"`
	omitted, err := Read(strings.NewReader(base + `}`))
	if err != nil {
		t.Fatalf("omitted intake_sources: %v", err)
	}
	if len(omitted.IntakeSources) != 0 {
		t.Fatalf("omitted IntakeSources=%v, want empty", omitted.IntakeSources)
	}
	for _, src := range AllIntakeSources() {
		if !omitted.AllowsIntakeSource(src) {
			t.Errorf("omitted charter should allow %q", src)
		}
	}

	nulled, err := Read(strings.NewReader(base + `,"intake_sources":null}`))
	if err != nil {
		t.Fatalf("null intake_sources: %v", err)
	}
	if !nulled.AllowsIntakeSource(IntakeSourceApply) {
		t.Errorf("null intake_sources should allow %q", IntakeSourceApply)
	}

	restricted, err := Read(strings.NewReader(base + `,"intake_sources":["request","idea"]}`))
	if err != nil {
		t.Fatalf("restricted intake_sources: %v", err)
	}
	if !restricted.AllowsIntakeSource(IntakeSourceRequest) || !restricted.AllowsIntakeSource(IntakeSourceIdea) {
		t.Errorf("restricted charter should allow listed sources")
	}
	if restricted.AllowsIntakeSource(IntakeSourceApply) || restricted.AllowsIntakeSource(IntakeSourceSyncDesign) {
		t.Errorf("restricted charter should reject unlisted sources")
	}

	gl, err := GitLanding()
	if err != nil {
		t.Fatalf("GitLanding: %v", err)
	}
	if gl.AllowsIntakeSource(IntakeSourceApply) {
		t.Errorf("%s must exclude %q", GitLandingName, IntakeSourceApply)
	}
	for _, src := range AllIntakeSources() {
		if src == IntakeSourceApply {
			continue
		}
		if !gl.AllowsIntakeSource(src) {
			t.Errorf("%s should allow %q", GitLandingName, src)
		}
	}
}

func TestNameOnlyInOneConstantAndOnlyLifecycleConsumers(t *testing.T) {
	defDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("locating source: %v", err)
	}
	modules, err := filepath.Glob(filepath.Join(defDir, "..", "..", "tillr*"))
	if err != nil || len(modules) == 0 {
		t.Fatalf("locating modules: %v", err)
	}
	count := 0
	for _, module := range modules {
		err := filepath.WalkDir(module, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			n := strings.Count(string(body), "git"+"-landing")
			count += n
			parsed, err := parser.ParseFile(token.NewFileSet(), path, body, 0)
			if err != nil {
				return err
			}
			for _, imp := range parsed.Imports {
				value, _ := strconv.Unquote(imp.Path.Value)
				// tillr-cli is allowed because doctor validates [charter].definition and store charter drift;
				// setupcheck is allowed because it resolves built-in charters and charter workflows.
				if value == "github.com/mschulkind-oss/tillr/definition" &&
					filepath.Base(module) != "tillr-store" && filepath.Base(module) != "tillr-item" && filepath.Base(module) != "tillr-drain" && filepath.Base(module) != "tillr-view" && filepath.Base(module) != "tillr-watch" && filepath.Base(module) != "tillr-cli" && filepath.Dir(path) != defDir && filepath.Clean(filepath.Dir(path)) != filepath.Join(defDir, "..", "watch") && filepath.Clean(filepath.Dir(path)) != filepath.Join(defDir, "..", "loops") && filepath.Clean(filepath.Dir(path)) != filepath.Join(defDir, "..", "setupcheck") {
					t.Errorf("utility other than store, item, drain, view, watch, loops, setupcheck or cli imports definition: %s", path)
				}
			}
			if n == 0 {
				return nil
			}
			found := false
			for _, decl := range parsed.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					v := spec.(*ast.ValueSpec)
					if len(v.Names) != 1 || v.Names[0].Name != "GitLandingName" || len(v.Values) != 1 {
						continue
					}
					lit, ok := v.Values[0].(*ast.BasicLit)
					if !ok {
						continue
					}
					value, _ := strconv.Unquote(lit.Value)
					found = value == GitLandingName && filepath.Clean(path) == filepath.Join(defDir, "definition.go")
				}
			}
			if !found || n != 1 {
				t.Errorf("name outside its sole constant: %s", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if count != 1 {
		t.Fatalf("name occurrences = %d, want 1", count)
	}
}

func TestDocumentPaths(t *testing.T) {
	withPaths := func(paths string) string {
		return strings.Replace(sample, `"completes":"hook"`, `"document_paths":`+paths+`,"completes":"hook"`, 1)
	}
	d, err := Read(strings.NewReader(withPaths(`["docs/**/*.md","notes/*.txt"]`)))
	if err != nil || !reflect.DeepEqual(d.DocumentPaths, []string{"docs/**/*.md", "notes/*.txt"}) {
		t.Fatalf("valid document_paths: %+v, %v", d.DocumentPaths, err)
	}
	for _, bad := range []string{`[""]`, `["  "]`, `["/docs/*.md"]`, `["../docs/*.md"]`, `["docs/../x.md"]`, `["docs\\*.md"]`, `[null]`, `["docs/*.md","docs/*.md"]`, `["docs//x.md"]`, `["./docs/x.md"]`, `["docs/[x.md"]`, `["docs/"]`} {
		if _, err := Read(strings.NewReader(withPaths(bad))); err == nil {
			t.Fatalf("document_paths %s accepted", bad)
		}
	}
	landing, err := GitLanding()
	if err != nil || !reflect.DeepEqual(landing.DocumentPaths, []string{"docs/**/*.md"}) {
		t.Fatalf("landing document_paths: %+v, %v", landing.DocumentPaths, err)
	}
}

func TestMatchesDocumentPath(t *testing.T) {
	landing, err := GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"docs/foo.md", "docs/design/bar.md", "docs/a/b/c.md"} {
		if !landing.MatchesDocumentPath(p) {
			t.Errorf("%s not matched", p)
		}
	}
	for _, p := range []string{"README.md", "tools/tillr-drain/README.md", "config/tillr/brief-template.md", "yolo-packs/tillr/README.md", "docs/x.txt", "/docs/x.md", ""} {
		if landing.MatchesDocumentPath(p) {
			t.Errorf("%s matched", p)
		}
	}
	mid := Definition{DocumentPaths: []string{"a/**/b.md"}}
	if !mid.MatchesDocumentPath("a/b.md") || !mid.MatchesDocumentPath("a/x/y/b.md") || mid.MatchesDocumentPath("a/x/c.md") {
		t.Error("middle ** mismatch")
	}
}

func TestKindsAndLifecycleFor(t *testing.T) {
	twoKind := `{
	  "definition": "product-qa",
	  "version": 1,
	  "kinds": {
	    "finding": {
	      "states": ["in-queue", "blocked", "confirmed", "rejected", "closed"],
	      "ready": "in-queue",
	      "blocked": "blocked",
	      "closed": "closed",
	      "finished": ["confirmed", "rejected", "closed"],
	      "transitions": [
	        {"from": "in-queue", "to": "blocked"},
	        {"from": "in-queue", "to": "confirmed"},
	        {"from": "in-queue", "to": "rejected"},
	        {"from": "in-queue", "to": "closed"},
	        {"from": "blocked", "to": "in-queue"},
	        {"from": "blocked", "to": "closed"},
	        {"from": "closed", "to": "in-queue"}
	      ]
	    },
	    "bug": {
	      "states": ["in-queue", "blocked", "awaiting-owner", "approved", "reported", "dismissed", "closed"],
	      "ready": "in-queue",
	      "blocked": "blocked",
	      "closed": "closed",
	      "finished": ["reported", "dismissed", "closed"],
	      "transitions": [
	        {"from": "in-queue", "to": "blocked"},
	        {"from": "in-queue", "to": "awaiting-owner"},
	        {"from": "in-queue", "to": "closed"},
	        {"from": "awaiting-owner", "to": "approved"},
	        {"from": "awaiting-owner", "to": "in-queue"},
	        {"from": "approved", "to": "reported"},
	        {"from": "blocked", "to": "in-queue"},
	        {"from": "blocked", "to": "closed"},
	        {"from": "closed", "to": "in-queue"}
	      ]
	    }
	  },
	  "completes": "hook",
	  "hooks": {"argv": ["hook"], "names": ["complete-item"]}
	}`
	d, err := Read(strings.NewReader(twoKind))
	if err != nil {
		t.Fatalf("two-kind charter rejected: %v", err)
	}
	if _, ok := d.LifecycleFor(""); ok {
		t.Fatal("LifecycleFor(\"\") succeeded without default_kind")
	}
	if _, ok := d.LifecycleFor("unknown"); ok {
		t.Fatal("LifecycleFor(\"unknown\") succeeded")
	}
	findingLC, ok := d.LifecycleFor("finding")
	if !ok || !findingLC.HasState("confirmed") || findingLC.HasState("reported") || !findingLC.IsFinished("confirmed") || !findingLC.Allows("in-queue", "confirmed") {
		t.Fatalf("finding lifecycle unexpected: ok=%v lc=%+v", ok, findingLC)
	}
	bugLC, ok := d.LifecycleFor("bug")
	if !ok || !bugLC.HasState("awaiting-owner") || bugLC.HasState("confirmed") || bugLC.IsFinished("awaiting-owner") || !bugLC.IsFinished("reported") || !bugLC.Allows("in-queue", "awaiting-owner") {
		t.Fatalf("bug lifecycle unexpected: ok=%v lc=%+v", ok, bugLC)
	}
	wantStates := []string{"in-queue", "blocked", "awaiting-owner", "approved", "reported", "dismissed", "closed", "confirmed", "rejected"}
	if !reflect.DeepEqual(d.AllStates(), wantStates) {
		t.Fatalf("AllStates() = %v, want %v", d.AllStates(), wantStates)
	}
	wantFinished := []string{"reported", "dismissed", "closed", "confirmed", "rejected"}
	if !reflect.DeepEqual(d.AllFinished(), wantFinished) {
		t.Fatalf("AllFinished() = %v, want %v", d.AllFinished(), wantFinished)
	}

	// default_kind resolves LifecycleFor("").
	withDefault := strings.Replace(twoKind, `"completes": "hook"`, `"default_kind": "finding", "completes": "hook"`, 1)
	dDefault, err := Read(strings.NewReader(withDefault))
	if err != nil {
		t.Fatalf("two-kind with default_kind rejected: %v", err)
	}
	if got, ok := dDefault.LifecycleFor(""); !ok || !reflect.DeepEqual(got, findingLC) {
		t.Fatalf("LifecycleFor(\"\") with default_kind = %+v, %v", got, ok)
	}

	// Shared top-level lifecycle inheritance.
	shared := `{
	  "definition": "shared-kinds",
	  "version": 1,
	  "states": ["in-queue", "blocked", "landed", "closed"],
	  "ready": "in-queue",
	  "blocked": "blocked",
	  "closed": "closed",
	  "finished": ["landed", "closed"],
	  "transitions": [{"from": "in-queue", "to": "landed"}],
	  "kinds": {"idea": {}, "design": {}, "build": {}},
	  "default_kind": "build",
	  "completes": "landing"
	}`
	dShared, err := Read(strings.NewReader(shared))
	if err != nil {
		t.Fatalf("shared-lifecycle kinds rejected: %v", err)
	}
	for _, k := range []string{"", "idea", "design", "build"} {
		lc, ok := dShared.LifecycleFor(k)
		if !ok || lc.Ready != "in-queue" || !lc.IsFinished("landed") || !lc.Allows("in-queue", "landed") {
			t.Fatalf("LifecycleFor(%q) = %+v, %v", k, lc, ok)
		}
	}

	// Single-kind charter still requires kind == "".
	single, err := GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := single.LifecycleFor("finding"); ok {
		t.Fatal("single-kind LifecycleFor(\"finding\") succeeded")
	}
	if lc, ok := single.LifecycleFor(""); !ok || lc.Ready != "in-queue" {
		t.Fatalf("single-kind LifecycleFor(\"\") = %+v, %v", lc, ok)
	}
}

func TestKindsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "partial lifecycle inheritance",
			raw:  `{"definition":"x","version":1,"states":["in-queue","blocked","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"],"kinds":{"finding":{"ready":"in-queue"}},"completes":"landing"}`,
			want: "partial lifecycle inheritance",
		},
		{
			name: "invalid kind name uppercase",
			raw:  `{"definition":"x","version":1,"states":["in-queue","blocked","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"],"kinds":{"Finding":{}},"completes":"landing"}`,
			want: "invalid kind name",
		},
		{
			name: "invalid kind name underscore",
			raw:  `{"definition":"x","version":1,"states":["in-queue","blocked","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"],"kinds":{"bad_kind":{}},"completes":"landing"}`,
			want: "invalid kind name",
		},
		{
			name: "default_kind without kinds",
			raw:  `{"definition":"x","version":1,"states":["in-queue","blocked","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"],"default_kind":"finding","completes":"landing"}`,
			want: "default_kind",
		},
		{
			name: "default_kind unknown kind",
			raw:  `{"definition":"x","version":1,"states":["in-queue","blocked","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"],"kinds":{"finding":{}},"default_kind":"bug","completes":"landing"}`,
			want: "default_kind",
		},
		{
			name: "null kinds map",
			raw:  `{"definition":"x","version":1,"states":["in-queue","blocked","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"],"kinds":null,"completes":"landing"}`,
			want: "kinds",
		},
		{
			name: "null kind lifecycle",
			raw:  `{"definition":"x","version":1,"states":["in-queue","blocked","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"],"kinds":{"finding":null},"completes":"landing"}`,
			want: "kinds.finding",
		},
		{
			name: "duplicate kind key in JSON",
			raw:  `{"definition":"x","version":1,"states":["in-queue","blocked","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"],"kinds":{"finding":{},"finding":{}},"completes":"landing"}`,
			want: "duplicate key",
		},
		{
			name: "unknown key inside kind lifecycle",
			raw:  `{"definition":"x","version":1,"kinds":{"finding":{"states":["in-queue","blocked","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"],"extra":true}},"completes":"landing"}`,
			want: "extra",
		},
		{
			name: "role conflict ready vs blocked on shared state",
			raw:  `{"definition":"x","version":1,"kinds":{"a":{"states":["s1","s2","closed"],"ready":"s1","blocked":"s2","closed":"closed","finished":["closed"]},"b":{"states":["s1","s2","closed"],"ready":"s2","blocked":"s1","closed":"closed","finished":["closed"]}},"completes":"landing"}`,
			want: "conflicting role",
		},
		{
			name: "role conflict finished vs unfinished on shared state",
			raw:  `{"definition":"x","version":1,"kinds":{"a":{"states":["in-queue","blocked","done","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["done","closed"]},"b":{"states":["in-queue","blocked","done","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["closed"]}},"completes":"landing"}`,
			want: "conflicting role",
		},
		{
			name: "different closed state across kinds",
			raw:  `{"definition":"x","version":1,"kinds":{"a":{"states":["in-queue","blocked","closed-a"],"ready":"in-queue","blocked":"blocked","closed":"closed-a","finished":["closed-a"]},"b":{"states":["in-queue","blocked","closed-b"],"ready":"in-queue","blocked":"blocked","closed":"closed-b","finished":["closed-b"]}},"completes":"landing"}`,
			want: "shared closed state",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Read(strings.NewReader(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestReadAcceptsReleaseRunHook(t *testing.T) {
	raw := strings.Replace(sample, `"names":["complete-item"]`, `"names":["complete-item","release-run"]`, 1)
	d, err := Read(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("Read with release-run hook: %v", err)
	}
	if !reflect.DeepEqual(d.Hooks.Names, []string{"complete-item", "release-run"}) {
		t.Fatalf("Hooks.Names = %v", d.Hooks.Names)
	}
}

func TestKindsGitLandingFields(t *testing.T) {
	charter := `{
	  "definition": "test-landing",
	  "version": 1,
	  "states": ["not-started", "blocked", "in-queue", "landed", "resolved-elsewhere", "closed"],
	  "ready": "in-queue",
	  "blocked": "blocked",
	  "closed": "closed",
	  "finished": ["landed", "resolved-elsewhere", "closed"],
	  "transitions": [
	    {"from": "in-queue", "to": "landed"},
	    {"from": "in-queue", "to": "resolved-elsewhere"},
	    {"from": "in-queue", "to": "closed"}
	  ],
	  "default_kind": "build",
	  "kinds": {
	    "idea": {
	      "default_seat": "design",
	      "express": true,
	      "candidate_check": ["scripts/check-idea.sh", "--strict"],
	      "allows_resolved_elsewhere": true
	    },
	    "design": {
	      "default_seat": "design",
	      "default_workflow": "scouted-design@v1"
	    },
	    "build": {}
	  },
	  "completes": "landing",
	  "retention": "keep"
	}`
	d, err := Read(strings.NewReader(charter))
	if err != nil {
		t.Fatalf("Read charter: %v", err)
	}
	ideaLC, ok := d.LifecycleFor("idea")
	if !ok {
		t.Fatal("LifecycleFor(idea) missing")
	}
	if ideaLC.DefaultSeat != "design" || !ideaLC.Express || !ideaLC.AllowsResolvedElsewhere || !reflect.DeepEqual(ideaLC.CandidateCheck, []string{"scripts/check-idea.sh", "--strict"}) {
		t.Fatalf("unexpected idea lifecycle: %+v", ideaLC)
	}
	if !ideaLC.HasState("in-queue") || !ideaLC.IsFinished("resolved-elsewhere") {
		t.Fatalf("idea should inherit top-level lifecycle states: %+v", ideaLC)
	}
	designLC, ok := d.LifecycleFor("design")
	if !ok || designLC.DefaultSeat != "design" || designLC.DefaultWorkflow != "scouted-design@v1" || designLC.Express {
		t.Fatalf("unexpected design lifecycle: ok=%v %+v", ok, designLC)
	}
	buildLC, ok := d.LifecycleFor("")
	if !ok || buildLC.DefaultSeat != "" || buildLC.Express || buildLC.AllowsResolvedElsewhere {
		t.Fatalf("unexpected default build lifecycle: ok=%v %+v", ok, buildLC)
	}

	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "empty candidate_check",
			raw:  strings.Replace(charter, `"scripts/check-idea.sh", "--strict"`, ``, 1),
			want: "candidate_check: must name a program",
		},
		{
			name: "dotdot candidate_check",
			raw:  strings.Replace(charter, `"scripts/check-idea.sh"`, `"../evil.sh"`, 1),
			want: "must not contain '..'",
		},
		{
			name: "untrimmed default_seat",
			raw:  strings.Replace(charter, `"default_seat": "design"`, `"default_seat": " design "`, 1),
			want: "default_seat: must be trimmed",
		},
		{
			name: "untrimmed default_workflow",
			raw:  strings.Replace(charter, `"default_workflow": "scouted-design@v1"`, `"default_workflow": " scouted-design@v1"`, 1),
			want: "default_workflow: must be trimmed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Read(strings.NewReader(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestGraphPolicy(t *testing.T) {
	base := `{"definition":"findings","version":1,"states":["queued","waiting","closed","done"],"ready":"queued","blocked":"waiting","closed":"closed","finished":["done","closed"],"transitions":[{"from":"queued","to":"done"}%s],"prerequisites":[],"completes":"landing"%s}`
	reopen := `,{"from":"done","to":"queued"}`
	for _, tc := range []struct {
		name, transitions, policy, wantErr string
		want                               *GraphPolicy
	}{
		{"omitted", "", "", "", nil},
		{"all fields", reopen, `,"graph_policy":{"allow_downstream_insert":true,"allow_append_after_finished":true,"max_expanded_nodes":12}`, "", &GraphPolicy{true, true, 12}},
		{"empty object", "", `,"graph_policy":{}`, "", &GraphPolicy{}},
		{"append needs reopen", "", `,"graph_policy":{"allow_append_after_finished":true}`, "graph_policy.allow_append_after_finished", nil},
		{"negative budget", "", `,"graph_policy":{"max_expanded_nodes":-1}`, "graph_policy.max_expanded_nodes", nil},
		{"unknown key", "", `,"graph_policy":{"surprise":true}`, "surprise", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := Read(strings.NewReader(fmt.Sprintf(base, tc.transitions, tc.policy)))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(d.GraphPolicy, tc.want) {
				t.Fatalf("got %+v, want %+v", d.GraphPolicy, tc.want)
			}
		})
	}
}
