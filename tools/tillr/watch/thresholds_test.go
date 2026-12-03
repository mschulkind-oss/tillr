package watch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestThresholdsSchemaExpressionOverrideAndTune(t *testing.T) {
	register(t, "test.threshold.timing")

	shippedFS := fstest.MapFS{
		"rules/timing.toml": &fstest.MapFile{Data: []byte(`
[[rule]]
id = "timing-slow"
scope = "core"
severity = "warning"

[rule.reads]
events = ["test.threshold.timing"]

[rule.thresholds]
wall_ms = 60000
min_ms = 100

[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > threshold.wall_ms and threshold.min_ms <= event.wall_ms'
window = "1h"

[rule.guidance]
summary = "Check {{subject}} took {{event.wall_ms}} ms (limit {{threshold.wall_ms}} ms, min {{threshold.min_ms}} ms, window {{when.window}})."
check = ["Inspect {{subject}}."]
do = ["Reduce runtime below {{threshold.wall_ms}} ms."]

[rule.delivery]
remediation = "auto-item"
`)},
	}

	// 1. Shipped rule loads, binds thresholds, and evaluates on both sides of comparisons.
	shipped, err := LoadRuleLayers(shippedFS, "")
	if err != nil {
		t.Fatalf("LoadRuleLayers(shipped): %v", err)
	}
	if len(shipped) != 1 || shipped[0].Thresholds["wall_ms"] != 60000 || shipped[0].Thresholds["min_ms"] != 100 {
		t.Fatalf("unexpected shipped thresholds: %+v", shipped)
	}
	if !shipped[0].When.Match.Supported() {
		t.Fatal("expected expression with bound threshold.<name> to be Supported()")
	}
	if shipped[0].When.Match.Eval(func(k string) any {
		if k == "wall_ms" {
			return int64(60000)
		}
		return nil
	}) {
		t.Fatal("expected wall_ms == 60000 not to match > threshold.wall_ms")
	}
	if !shipped[0].When.Match.Eval(func(k string) any {
		if k == "wall_ms" {
			return int64(60001)
		}
		return nil
	}) {
		t.Fatal("expected wall_ms == 60001 to match > threshold.wall_ms")
	}

	// Left-hand `in [...]` with threshold.<name>.
	inExpr, err := ParseExpression(`threshold.code in [10, 20]`)
	if err != nil {
		t.Fatalf("ParseExpression(in): %v", err)
	}
	inExpr.bindThresholds(map[string]int64{"code": 20})
	if !inExpr.Eval(func(string) any { return nil }) {
		t.Fatal("expected threshold.code=20 in [10, 20] to evaluate true")
	}

	// 2. Override merges [override.thresholds] and updates definitionHash / ruleEqual.
	overrideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(overrideDir, "override.toml"), []byte(`
[[override]]
id = "timing-slow"
[override.thresholds]
wall_ms = 420000
`), 0o644); err != nil {
		t.Fatal(err)
	}
	overridden, err := LoadRuleLayers(shippedFS, overrideDir)
	if err != nil {
		t.Fatalf("LoadRuleLayers(override): %v", err)
	}
	if overridden[0].Thresholds["wall_ms"] != 420000 || overridden[0].Thresholds["min_ms"] != 100 {
		t.Fatalf("unexpected merged thresholds: %+v", overridden[0].Thresholds)
	}
	if definitionHash(shipped[0]) == definitionHash(overridden[0]) {
		t.Fatal("definitionHash must change when [rule.thresholds] changes")
	}
	if ruleEqual(shipped[0], overridden[0]) {
		t.Fatal("ruleEqual must distinguish different [rule.thresholds]")
	}

	// Rules without [rule.thresholds] preserve identical definitionHash.
	plainA, err := LoadRuleDocument("plain.toml", []byte(`
[[rule]]
id = "plain"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > 1000'
window = "1h"
[rule.guidance]
summary = "Slow."
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`))
	if err != nil {
		t.Fatal(err)
	}
	plainB := plainA[0]
	plainB.Thresholds = map[string]int64{}
	if definitionHash(plainA[0]) != definitionHash(plainB) {
		t.Fatal("empty vs nil Thresholds must produce identical definitionHash")
	}

	// ruleEqual distinguishes Guidance, ThresholdCommits, ThresholdDuration.
	gChanged := plainA[0]
	gChanged.Guidance.Summary = "Different."
	if ruleEqual(plainA[0], gChanged) {
		t.Fatal("ruleEqual must distinguish Guidance.Summary")
	}
	tdChanged := plainA[0]
	tdChanged.When.ThresholdDuration = 5 * time.Minute
	if ruleEqual(plainA[0], tdChanged) {
		t.Fatal("ruleEqual must distinguish ThresholdDuration")
	}
	tcChanged := plainA[0]
	tcChanged.When.ThresholdCommits = 3
	if ruleEqual(plainA[0], tcChanged) {
		t.Fatal("ruleEqual must distinguish ThresholdCommits")
	}

	// 3. RuleStore.Tune updates [rule.thresholds].
	ctx := context.Background()
	s := watchStore(t)
	rs := RuleStore{Store: s}
	encoded, err := EncodeRules(shipped)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.Add(ctx, "timing", encoded, "operator"); err != nil {
		t.Fatalf("RuleStore.Add: %v", err)
	}
	if err := rs.Tune(ctx, "timing-slow", []string{"thresholds.wall_ms=99000"}, "operator"); err != nil {
		t.Fatalf("RuleStore.Tune: %v", err)
	}
	var tunedRules []Rule
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		tunedRules, err = ReadStoredRules(rd)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(tunedRules) != 1 || tunedRules[0].Thresholds["wall_ms"] != 99000 {
		t.Fatalf("expected tuned wall_ms=99000, got %+v", tunedRules)
	}
	if !tunedRules[0].When.Match.Eval(func(k string) any {
		if k == "wall_ms" {
			return int64(99001)
		}
		return nil
	}) {
		t.Fatal("expected tuned expression to match 99001 > 99000")
	}
}

func TestThresholdsValidationAndLintRefusals(t *testing.T) {
	register(t, "test.threshold.timing")

	invalidDocs := []struct {
		name string
		toml string
	}{
		{
			name: "non-integer string",
			toml: `
[[rule]]
id = "bad"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.thresholds]
wall_ms = "60000"
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > threshold.wall_ms'
window = "1h"
[rule.guidance]
summary = "s"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "non-integer float",
			toml: `
[[rule]]
id = "bad"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.thresholds]
wall_ms = 60.5
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > threshold.wall_ms'
window = "1h"
[rule.guidance]
summary = "s"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "empty thresholds table",
			toml: `
[[rule]]
id = "bad"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.thresholds]
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > 10'
window = "1h"
[rule.guidance]
summary = "s"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "invalid identifier",
			toml: `
[[rule]]
id = "bad"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.thresholds]
bad-name = 10
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > 10'
window = "1h"
[rule.guidance]
summary = "s"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "undeclared threshold in expression",
			toml: `
[[rule]]
id = "bad"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > threshold.missing'
window = "1h"
[rule.guidance]
summary = "s"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "unused threshold in thresholds table",
			toml: `
[[rule]]
id = "bad"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.thresholds]
wall_ms = 60000
unused_ms = 100
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > threshold.wall_ms'
window = "1h"
[rule.guidance]
summary = "s"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "undeclared threshold placeholder in guidance",
			toml: `
[[rule]]
id = "bad"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > 10'
window = "1h"
[rule.guidance]
summary = "over {{threshold.missing}}"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "when.threshold on predicate_match",
			toml: `
[[rule]]
id = "bad"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > 10'
window = "1h"
[rule.guidance]
summary = "over {{when.threshold}}"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "when.threshold_duration on predicate_match",
			toml: `
[[rule]]
id = "bad"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > 10'
window = "1h"
[rule.guidance]
summary = "over {{when.threshold_duration}}"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
	}

	for _, tc := range invalidDocs {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadRuleDocument("bad.toml", []byte(tc.toml)); err == nil {
				t.Fatalf("expected LoadRuleDocument to refuse %s", tc.name)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "bad.toml"), []byte(tc.toml), 0o644); err != nil {
				t.Fatal(err)
			}
			findings, err := Lint(context.Background(), LintOptions{
				Root:           dir,
				RulesPath:      dir,
				NoShippedRules: true,
			})
			if err != nil {
				t.Fatalf("Lint: %v", err)
			}
			if len(findings) == 0 {
				t.Fatalf("expected Lint to emit finding for %s", tc.name)
			}
		})
	}

	// Mistyped [override.thresholds] key must fail both LoadRuleLayers and Lint.
	shippedFS := fstest.MapFS{
		"rules/timing.toml": &fstest.MapFile{Data: []byte(`
[[rule]]
id = "timing-slow"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.thresholds]
wall_ms = 60000
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > threshold.wall_ms'
window = "1h"
[rule.guidance]
summary = "over {{threshold.wall_ms}}"
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`)},
	}
	overrideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(overrideDir, "override.toml"), []byte(`
[[override]]
id = "timing-slow"
[override.thresholds]
wall_msec = 480000
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRuleLayers(shippedFS, overrideDir); err == nil {
		t.Fatal("expected LoadRuleLayers to refuse mistyped [override.thresholds] key")
	}
	findings, err := Lint(context.Background(), LintOptions{
		Root:      overrideDir,
		RulesPath: overrideDir,
		ShippedFS: shippedFS,
	})
	if err != nil {
		t.Fatalf("Lint(override): %v", err)
	}
	if len(findings) == 0 {
		t.Fatal("expected Lint to emit finding for mistyped [override.thresholds] key")
	}
}

func TestBundleThresholdAndWhenPlaceholders(t *testing.T) {
	if got := formatRuleDuration(50 * time.Minute); got != "50m" {
		t.Fatalf("formatRuleDuration(50m) = %q, want 50m", got)
	}
	if got := formatRuleDuration(3650 * time.Second); got != "3650s" {
		t.Fatalf("formatRuleDuration(3650s) = %q, want 3650s", got)
	}
	if got := formatRuleDuration(24 * time.Hour); got != "24h" {
		t.Fatalf("formatRuleDuration(24h) = %q, want 24h", got)
	}

	r := Rule{
		ID:       "r1",
		Severity: "warning",
		Thresholds: map[string]int64{
			"wall_ms": 420000,
		},
		When: When{
			Pattern:   CountInWindow,
			Threshold: 5,
			Window:    30 * time.Minute,
		},
		Guidance: Guidance{
			Summary: "limit={{threshold.wall_ms}} count_limit={{when.threshold}} window={{when.window}}",
			Check:   []string{"check {{threshold.wall_ms}}"},
			Do:      []string{"do {{when.window}}"},
		},
	}
	raw, err := makeBundle(r, "subj", "alert-1", &condition{})
	if err != nil {
		t.Fatalf("makeBundle: %v", err)
	}
	var b Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if b.Guidance.Summary != "limit=420000 count_limit=5 window=30m" {
		t.Fatalf("unexpected summary: %q", b.Guidance.Summary)
	}
	if b.Guidance.Check[0] != "check 420000" || b.Guidance.Do[0] != "do 30m" {
		t.Fatalf("unexpected check/do: %+v", b.Guidance)
	}
}

func TestWatchLintRepeatedThreshold(t *testing.T) {
	register(t, "test.threshold.timing")

	cases := []struct {
		name string
		toml string
	}{
		{
			name: "direct integer literal in summary",
			toml: `
[[rule]]
id = "r-direct"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > 60000'
window = "1h"
[rule.guidance]
summary = "Took over 60000 ms."
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "time-unit scaled in summary",
			toml: `
[[rule]]
id = "r-scaled"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.when]
group_by = "check"
pattern = "predicate_match"
match = 'event.wall_ms > 60000'
window = "1h"
[rule.guidance]
summary = "Took longer than 60 seconds."
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "threshold_duration in guidance.do",
			toml: `
[[rule]]
id = "r-duration-do"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.when]
group_by = "check"
pattern = "duration_without_event"
after = 'event.kind == "test.threshold.timing"'
match = 'event.kind == "test.threshold.timing"'
threshold_duration = "3650s"
window = "24h"
[rule.guidance]
summary = "Overdue {{elapsed}} (limit {{when.threshold_duration}})."
check = ["c"]
do = ["Exceeded 3,650 s limit."]

[rule.delivery]
remediation = "auto-item"
`,
		},
		{
			name: "threshold_duration in guidance.summary",
			toml: `
[[rule]]
id = "r-duration-summary"
severity = "warning"
[rule.reads]
events = ["test.threshold.timing"]
[rule.when]
group_by = "check"
pattern = "duration_without_event"
after = 'event.kind == "test.threshold.timing"'
match = 'event.kind == "test.threshold.timing"'
threshold_duration = "50m"
window = "24h"
[rule.guidance]
summary = "Overdue {{elapsed}} (limit 50m)."
check = ["c"]
do = ["d"]

[rule.delivery]
remediation = "auto-item"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shippedFS := fstest.MapFS{
				"rules/test.toml": &fstest.MapFile{Data: []byte(tc.toml)},
			}
			findings, err := Lint(context.Background(), LintOptions{
				Root:      t.TempDir(),
				ShippedFS: shippedFS,
			})
			if err != nil {
				t.Fatalf("Lint: %v", err)
			}
			found := false
			for _, f := range findings {
				if f.Code == CodeWatchLintRepeatedThreshold {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected %s finding, got %+v", CodeWatchLintRepeatedThreshold, findings)
			}

			// Repository-local [[rule]] with the same literal must NOT emit watch-lint-repeated-threshold.
			repoDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(repoDir, "repo.toml"), []byte(tc.toml), 0o644); err != nil {
				t.Fatal(err)
			}
			repoFindings, err := Lint(context.Background(), LintOptions{
				Root:           repoDir,
				RulesPath:      repoDir,
				NoShippedRules: true,
			})
			if err != nil {
				t.Fatalf("Lint(repo): %v", err)
			}
			for _, f := range repoFindings {
				if f.Code == CodeWatchLintRepeatedThreshold {
					t.Fatalf("repository-local rule must not emit %s: %+v", CodeWatchLintRepeatedThreshold, repoFindings)
				}
			}
		})
	}

	_ = strings.Contains
}
