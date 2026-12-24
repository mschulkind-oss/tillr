package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tillrrun "github.com/mschulkind-oss/tillr-run/run"
)

// The template's placeholders, filled here rather than read from the template's specimen so
// a case can state every value the brief's ten sections require. The values are inert: this
// case is about the adapter's backend check and the extractor's report, not about the brief.
var briefValues = map[string]string{
	"ITEM_ID":            "item_042",
	"TITLE":              "a seated run reaches its adapter",
	"RUN_ID":             "run-item_042-20261115T000000Z",
	"BACKEND":            "pi-designer",
	"BASE_SHA":           strings.Repeat("0", 40),
	"TARGET":             "worktree",
	"TARGET_KIND":        "lane worktree",
	"DATE":               "2026-11-15",
	"TIMEOUT_SECONDS":    "1800",
	"DRIVER_REASON":      "unused in the worktree form",
	"MAIN_STATUS_BEFORE": "unused in the worktree form",
	"TASK":               "Say the one line the item asks for.",
	"CRITERION_1":        "the extractor reads a RESULT footer",
	"OUT_OF_FENCE_PATHS": "- everything else",
	"LEFT_UNDONE_RULE":   "",
	"SEAT_LINES":         "- `build` — Build the change.",
	"SETTLED":            "- a backend is the adapter's name or a `<adapter>-<role>` alias.",
	"FACTS":              "- backends/ holds one directory per adapter.",
	"METHOD":             "Run the adapter, then the extractor.",
	"VERIFICATION":       "```\ntrue\n```",
}

// filledBrief answers the template with every placeholder filled, which is the only form the
// adapter's preflight accepts.
func filledBrief(t *testing.T, target string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("backends", "brief-template.md"))
	if err != nil {
		t.Fatalf("reading the brief template failed: %v", err)
	}
	text := string(raw)
	for name, value := range briefValues {
		if name == "TARGET" {
			value = target
		}
		text = strings.ReplaceAll(text, "{{"+name+"}}", value)
	}
	return text
}

func TestBriefPreflightRequiresSeats(t *testing.T) {
	base := scratch(t, "missing-seats")
	brief := filepath.Join(base, "brief.md")
	body := strings.Replace(filledBrief(t, base), "## Seats\n", "## Omitted seats\n", 1)
	if err := os.WriteFile(brief, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(brief), "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	preflight, err := filepath.Abs(filepath.Join("backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `. "$1"; PROG=test; preflight_brief "$2"`, "test", preflight, brief)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "no '## Seats' section") {
		t.Fatalf("missing Seats accepted or wrong refusal: %v: %s", err, out)
	}
}

// writeExecutable writes one executable shell script.
func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating %s failed: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("writing %s failed: %v", path, err)
	}
}

// TestThePiAdapterAcceptsASeatAliasAndItsExtractorReadsTheReport is criterion 1 end to end.
// The design seat's backend is `pi-designer`, the same adapter on the design seat's model,
// so the adapter's preflight must accept a backend name that is an alias of its own
// (`<adapter>-<role>`) and the `extract-report` beside that adapter must read the report the
// run produced. The 2026-11-15 incident was this exact run exiting 2 in 0s — the preflight
// compared the backend name to the adapter's name and refused `pi-designer` — which the loop
// then read as an infrastructure failure and answered on the floor model.
func TestThePiAdapterDeliversLargeBriefsWithoutArgvLimits(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
	if err != nil {
		t.Fatal(err)
	}
	base := scratch(t, "large-pi-brief")
	bin := filepath.Join(base, "bin")
	input := filepath.Join(base, "input.txt")
	resumePrompt := filepath.Join(base, "enclosing-resume.txt")
	if err := os.WriteFile(resumePrompt, []byte("enclosing continuation, not the fixture brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_RESUME_PROMPT_FILE", resumePrompt)
	t.Setenv("TILLR_SESSION_MODE", "resume")
	writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\ncat > \"$STUB_INPUT\"\n")
	worktree := filepath.Join(base, "lane", "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	brief := filledBrief(t, worktree) + "\n" + strings.Repeat("conflict evidence\n", 20000)
	if err := os.WriteFile(filepath.Join(base, "lane", "brief.md"), []byte(brief), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "lane", "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "lane", "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "lane", "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium")
	cmd.Dir = worktree
	// This fixture starts fresh even when its enclosing worker is a continuation.
	// Keep the parent's environment intact and remove only continuation inputs.
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TILLR_RESUME_PROMPT_FILE=") && !strings.HasPrefix(entry, "TILLR_SESSION_MODE=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_INPUT="+input)
	if out, err := cmd.CombinedOutput(); err != nil {
		stderr, _ := os.ReadFile(filepath.Join(base, "lane", "stream.err"))
		t.Fatalf("large brief failed to launch: %v: %s %s", err, out, stderr)
	}
	got, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != brief {
		t.Fatalf("stdin brief changed: got %d bytes, want %d", len(got), len(brief))
	}
}

func TestThePiAdapterAcceptsASeatAliasAndItsExtractorReadsTheReport(t *testing.T) {
	ensureTillrRunBin(t)
	adapter, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
	if err != nil {
		t.Fatalf("resolving the adapter failed: %v", err)
	}
	extractor, err := filepath.Abs(filepath.Join("backends", "pi", "extract-report"))
	if err != nil {
		t.Fatalf("resolving the extractor failed: %v", err)
	}
	stream, err := filepath.Abs(filepath.Join("backends", "pi", "testdata", "complete.jsonl"))
	if err != nil {
		t.Fatalf("resolving the fixture stream failed: %v", err)
	}

	// The harness stub: `pi` prints the fixture stream and exits 0. The adapter's job is to
	// run it and let the stream reach stdout, so the stub is the whole model here.
	bin := filepath.Join(scratch(t, "stub"), "bin")
	stub := filepath.Join(bin, "pi")
	writeExecutable(t, stub, "#!/bin/sh\ncat \"$STUB_STREAM\"\n")

	lane := filepath.Join(scratch(t, "lane"), "lane")
	worktree := filepath.Join(lane, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatalf("creating the worktree failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
		t.Fatalf("writing the brief failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	run := exec.Command(adapter, "--backend", "pi-designer", "--model", "fixture-model", "--effort", "medium")
	run.Dir = worktree
	run.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_STREAM="+stream,
	)
	out, err := run.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("the adapter refused backend pi-designer with exit %d: %s", exit.ExitCode(), exit.Stderr)
		}
		t.Fatalf("running the adapter failed: %v", err)
	}
	if len(out) == 0 {
		t.Fatalf("the adapter produced no stream, so the run log would be empty")
	}

	// The stream the adapter produced is the run's log; the extractor beside the adapter must
	// read it and its report must carry the RESULT footer the brief asks for.
	extract := exec.Command(extractor, "--backend", "pi-designer", "--model", "fixture-model", "--effort", "medium", "--exit-code", "0", stream)
	report, err := extract.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("the extractor answered exit %d: %s", exit.ExitCode(), exit.Stderr)
		}
		t.Fatalf("running the extractor failed: %v", err)
	}
	body := string(report)
	for _, want := range []string{"backend: pi-designer", "complete: yes", "result: done", "RESULT: done"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the report does not carry %q:\n%s", want, body)
		}
	}
}

// The claude adapter takes the same seat alias form (`claude-designer` is the design seat's
// backend on the work machine), passes the policy row's harness arguments through after its
// own fixed flags, and its extractor reads the report and the usage the stream's `result`
// line carries (docs/reference/tillr-claude-backend.md, "The adapter" and
// "Controlling what a seat may use").
func TestTheClaudeAdapterAcceptsASeatAliasAndPassesItsHarnessArgs(t *testing.T) {
	ensureTillrRunBin(t)
	adapter, err := filepath.Abs(filepath.Join("backends", "claude", "run-claude"))
	if err != nil {
		t.Fatalf("resolving the adapter failed: %v", err)
	}
	extractor, err := filepath.Abs(filepath.Join("backends", "claude", "extract-report"))
	if err != nil {
		t.Fatalf("resolving the extractor failed: %v", err)
	}
	stream, err := filepath.Abs(filepath.Join("backends", "claude", "testdata", "complete.jsonl"))
	if err != nil {
		t.Fatalf("resolving the fixture stream failed: %v", err)
	}

	// The harness stub records its argv one argument per line and replays the fixture.
	bin := filepath.Join(scratch(t, "stub"), "bin")
	argvLog := filepath.Join(filepath.Dir(bin), "argv.log")
	writeExecutable(t, filepath.Join(bin, "claude"),
		"#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$STUB_ARGV\"\ncat \"$STUB_STREAM\"\n")

	lane := filepath.Join(scratch(t, "lane"), "lane")
	worktree := filepath.Join(lane, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatalf("creating the worktree failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
		t.Fatalf("writing the brief failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	run := exec.Command(adapter, "--backend", "claude-designer", "--model", "model-x", "--effort", "medium",
		"--", "--disallowed-tools", "WebSearch", "Bash(git push *)")
	run.Dir = worktree
	run.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_STREAM="+stream,
		"STUB_ARGV="+argvLog,
	)
	if out, err := run.Output(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("the adapter refused backend claude-designer with exit %d: %s", exit.ExitCode(), exit.Stderr)
		}
		t.Fatalf("running the adapter failed: %v", err)
	} else if len(out) == 0 {
		t.Fatalf("the adapter produced no stream, so the run log would be empty")
	}
	recorded, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatalf("the stub recorded no argv: %v", err)
	}
	argv := strings.Split(strings.TrimSuffix(string(recorded), "\n"), "\n")
	want := []string{"--strict-mcp-config", "--dangerously-skip-permissions", "--disallowed-tools", "WebSearch", "Bash(git push *)"}
	if len(argv) < len(want) || strings.Join(argv[len(argv)-len(want):], "|") != strings.Join(want, "|") {
		t.Fatalf("the harness argv %q does not end with the fixed flags and then the harness arguments %q", argv, want)
	}

	report, err := exec.Command(extractor, "--backend", "claude-designer", "--model", "model-x", "--effort", "medium", "--exit-code", "0", stream).Output()
	if err != nil {
		t.Fatalf("the extractor failed on the complete stream: %v", err)
	}
	for _, want := range []string{"backend: claude-designer", "complete: yes", "result: done", "tokens: 58831", "cost usd: 0.004100"} {
		if !strings.Contains(string(report), want) {
			t.Fatalf("the report does not carry %q:\n%s", want, report)
		}
	}
}

func TestTheClaudeAdapterAccountSubscriptionStripsBedrockEnvAndPassesSettings(t *testing.T) {
	ensureTillrRunBin(t)
	adapter, err := filepath.Abs(filepath.Join("backends", "claude", "run-claude"))
	if err != nil {
		t.Fatalf("resolving the adapter failed: %v", err)
	}
	extractor, err := filepath.Abs(filepath.Join("backends", "claude", "extract-report"))
	if err != nil {
		t.Fatalf("resolving the extractor failed: %v", err)
	}
	stream, err := filepath.Abs(filepath.Join("backends", "claude", "testdata", "complete.jsonl"))
	if err != nil {
		t.Fatalf("resolving the fixture stream failed: %v", err)
	}
	rateLimited, err := filepath.Abs(filepath.Join("backends", "claude", "testdata", "rate-limited.jsonl"))
	if err != nil {
		t.Fatalf("resolving the rate-limited fixture failed: %v", err)
	}

	bin := filepath.Join(scratch(t, "stub"), "bin")
	argvLog := filepath.Join(filepath.Dir(bin), "argv.log")
	envLog := filepath.Join(filepath.Dir(bin), "env.log")
	writeExecutable(t, filepath.Join(bin, "claude"),
		"#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$STUB_ARGV\"\nenv > \"$STUB_ENV\"\ncat \"$STUB_STREAM\"\n")

	lane := filepath.Join(scratch(t, "lane"), "lane")
	worktree := filepath.Join(lane, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatalf("creating the worktree failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
		t.Fatalf("writing the brief failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	run := exec.Command(adapter, "--backend", "claude", "--model", "model-x", "--effort", "medium", "--account", "subscription")
	run.Dir = worktree
	run.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_STREAM="+stream,
		"STUB_ARGV="+argvLog,
		"STUB_ENV="+envLog,
		"CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS=1",
		"CLAUDE_CODE_USE_BEDROCK=1",
		"ANTHROPIC_BEDROCK_REGION_PREFIX=global",
		"ANTHROPIC_SMALL_FAST_MODEL=fixture-small",
		"ANTHROPIC_DEFAULT_MODEL=fixture-default",
		"ANTHROPIC_DEFAULT_CUSTOM_MODEL=fixture-custom",
	)
	if out, err := run.Output(); err != nil {
		t.Fatalf("running adapter with --account subscription failed: %v: %s", err, out)
	}
	recordedArgv, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatalf("reading argv log failed: %v", err)
	}
	if !strings.Contains(string(recordedArgv), "--settings\n") || !strings.Contains(string(recordedArgv), `"CLAUDE_CODE_USE_BEDROCK":""`) {
		t.Fatalf("subscription run did not pass --settings overriding CLAUDE_CODE_USE_BEDROCK:\n%s", recordedArgv)
	}
	recordedEnv, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatalf("reading env log failed: %v", err)
	}
	if !strings.Contains(string(recordedEnv), "CLAUDE_CODE_DROP_UNAVAILABLE_DEFERRED_TOOL=1\n") {
		t.Fatalf("claude env does not carry CLAUDE_CODE_DROP_UNAVAILABLE_DEFERRED_TOOL=1:\n%s", recordedEnv)
	}
	for _, forbidden := range []string{
		"CLAUDE_CODE_USE_BEDROCK=",
		"ANTHROPIC_BEDROCK_REGION_PREFIX=",
		"ANTHROPIC_SMALL_FAST_MODEL=",
		"ANTHROPIC_DEFAULT_MODEL=",
		"ANTHROPIC_DEFAULT_CUSTOM_MODEL=",
		// The harness refuses to start headless when this is set (exit 1), and the
		// adapter already passes --dangerously-skip-permissions itself.
		"CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS=",
	} {
		if strings.Contains(string(recordedEnv), forbidden) {
			t.Fatalf("subscription run leaked %q into claude env", forbidden)
		}
	}

	// Unknown --account values are refused at preflight (exit 2).
	bad := exec.Command(adapter, "--backend", "claude", "--model", "model-x", "--effort", "medium", "--account", "bogus")
	bad.Dir = worktree
	bad.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := bad.CombinedOutput(); err == nil {
		t.Fatalf("expected exit 2 for unknown --account, got 0: %s", out)
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
		t.Fatalf("expected exit 2 for unknown --account, got %v: %s", err, out)
	}

	// The rate-limited fixture extracts the rejected five_hour window.
	report, err := exec.Command(extractor, "--backend", "claude", "--model", "model-x", "--effort", "medium", "--exit-code", "1", rateLimited).CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit from extractor on rate-limited fixture, got 0:\n%s", report)
	}
	for _, want := range []string{"rate limit kind: five_hour", "fraction: 1.02", "status: rejected", "reset: 1795128600"} {
		if !strings.Contains(string(report), want) {
			t.Fatalf("rate-limited report does not carry %q:\n%s", want, report)
		}
	}
}

func TestDefaultBriefTemplateHasNoRepoSpecificRules(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("backends", "brief-template.md"))
	if err != nil {
		t.Fatalf("reading default brief template: %v", err)
	}
	body := string(raw)
	for _, forbidden := range []string{
		"pack mirror",
		"pack-sync",
		"go-test-shards",
		"just done",
		"tools/tillr-drain",
		"tools/tillr-gate",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("default brief-template.md must not carry this repository's rule %q", forbidden)
		}
	}
}

func TestNonLandingBriefTemplatePassesPiPreflight(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("backends", "brief-template-non-landing.md"))
	if err != nil {
		t.Fatalf("reading non-landing brief template: %v", err)
	}
	body := string(raw)
	for _, forbidden := range []string{
		"pack mirror",
		"pack-sync",
		"go-test-shards",
		"just done",
		"{{BASE_SHA}}",
		"{{OUT_OF_FENCE_PATHS}}",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("brief-template-non-landing.md must not contain %q", forbidden)
		}
	}

	adapter, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := filepath.Abs(filepath.Join("backends", "pi", "testdata", "complete.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	base := scratch(t, "non-landing-pi")
	bin := filepath.Join(base, "bin")
	writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\ncat \"$STUB_STREAM\"\n")
	lane := filepath.Join(base, "lane")
	work := filepath.Join(lane, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	plainValues := map[string]string{
		"ITEM_ID":         "finding-001",
		"TITLE":           "verify non-landing brief preflight",
		"RUN_ID":          "run-finding-001-a1",
		"BACKEND":         "pi",
		"TARGET":          work,
		"TARGET_KIND":     "plain directory",
		"DATE":            "2026-11-26",
		"TIMEOUT_SECONDS": "none",
		"DURABLE_DIR":     filepath.Join(lane, "durable"),
		"TASK":            "Investigate the finding and record evidence.",
		"CRITERION_1":     "the pi adapter accepts the staged brief",
		"SEAT_LINES":      "- `investigate` — Investigate the finding.",
		"SETTLED":         "None recorded.",
		"FACTS":           "None carried.",
		"METHOD":          "Run the investigation.",
		"VERIFICATION":    "None recorded.",
	}
	rendered := body
	for k, v := range plainValues {
		rendered = strings.ReplaceAll(rendered, "{{"+k+"}}", v)
	}
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(rendered), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "low")
	cmd.Dir = work
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TILLR_RESUME_PROMPT_FILE=") && !strings.HasPrefix(entry, "TILLR_SESSION_MODE=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_STREAM="+stream,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		stderr, _ := os.ReadFile(filepath.Join(lane, "stream.err"))
		t.Fatalf("pi adapter refused non-landing brief: %v: %s %s", err, out, stderr)
	}
}

func TestTriageBriefTemplatePreflightAndNoLandingHooks(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("backends", "brief-template-triage.md"))
	if err != nil {
		t.Fatalf("reading brief-template-triage.md: %v", err)
	}
	template := string(raw)

	requiredPlaceholders := []string{
		"ALERT_ID", "RULE_ID", "RUN_ID", "BACKEND", "STORE_PATH",
		"REPO_ROOT", "TARGET", "DURABLE_DIR", "DATE", "TIMEOUT_SECONDS",
		"SEAT_LINES", "EPISODE_METADATA", "TIMELINE_BUNDLE", "CORRELATION_CONTEXT",
	}
	for _, ph := range requiredPlaceholders {
		if !strings.Contains(template, "{{"+ph+"}}") {
			t.Fatalf("brief-template-triage.md missing placeholder {{%s}}", ph)
		}
	}
	if !strings.Contains(template, "- **Target:** {{TARGET}} (read-only root view)") {
		t.Fatalf("brief-template-triage.md must set `- **Target:** {{TARGET}} (read-only root view)`")
	}

	requiredHeadings := []string{
		"## Header",
		"## Task",
		"## Scope and boundaries",
		"## Seats",
		"## Settled decisions",
		"## Facts carried",
		"## Method",
		"## Verification commands",
		"## Report shape",
		"## Stop conditions",
	}
	for _, h := range requiredHeadings {
		if !strings.Contains(template, h) {
			t.Fatalf("brief-template-triage.md missing heading %q", h)
		}
	}
	for _, want := range []string{
		"ci-run-failed",
		"ci-watch-unavailable",
		"log_path",
		"ci:<target>:<workflow>:<failure_signature>",
		"--ordinary",
		"delivery_ref",
	} {
		if !strings.Contains(template, want) {
			t.Fatalf("brief-template-triage.md missing hosted-CI guidance %q", want)
		}
	}

	base := scratch(t, "triage-brief")
	lane := filepath.Join(base, "lane")
	work := filepath.Join(lane, "work")
	durable := filepath.Join(lane, "durable")
	for _, d := range []string{work, durable} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	values := map[string]string{
		"ALERT_ID":            "alert-001",
		"RULE_ID":             "drain-item-fault",
		"RUN_ID":              "run-triage-1",
		"BACKEND":             "pi-scout",
		"STORE_PATH":          filepath.Join(base, ".tillr", "state.db"),
		"REPO_ROOT":           base,
		"TARGET":              work,
		"DURABLE_DIR":         durable,
		"DATE":                "2026-11-26",
		"TIMEOUT_SECONDS":     "300",
		"SEAT_LINES":          "- `triage` (read-only) — Triage alerts.",
		"EPISODE_METADATA":    "state=open, repeat_count=1",
		"TIMELINE_BUNDLE":     "seq=10 drain.item-fault",
		"CORRELATION_CONTEXT": "none",
	}
	rendered := template
	for k, v := range values {
		rendered = strings.ReplaceAll(rendered, "{{"+k+"}}", v)
	}
	briefPath := filepath.Join(lane, "brief.md")
	if err := os.WriteFile(briefPath, []byte(rendered), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(briefPath), "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	preflight, err := filepath.Abs(filepath.Join("backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	preflightCmd := exec.Command("sh", "-c", `. "$1"; PROG=test; preflight_brief "$2"`, "test", preflight, briefPath)
	if out, err := preflightCmd.CombinedOutput(); err != nil {
		t.Fatalf("preflight_brief rejected rendered triage brief: %v: %s", err, out)
	}

	// Verify run-pi accepts it and does not enable lane-worktree keep-going or landing hooks.
	adapter, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := filepath.Abs(filepath.Join("backends", "pi", "testdata", "complete.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(base, "bin")
	argvFile := filepath.Join(base, "argv.txt")
	writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CAPTURE_ARGV\"\ncat \"$STUB_STREAM\"\n")
	if err := os.WriteFile(filepath.Join(lane, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(adapter, "--backend", "pi-scout", "--model", "fixture-model", "--effort", "medium")
	cmd.Dir = work
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TILLR_RESUME_PROMPT_FILE=") && !strings.HasPrefix(entry, "TILLR_SESSION_MODE=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_STREAM="+stream,
		"CAPTURE_ARGV="+argvFile,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		stderr, _ := os.ReadFile(filepath.Join(lane, "stream.err"))
		t.Fatalf("pi adapter refused triage brief: %v: %s %s", err, out, stderr)
	}
	argvBytes, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	argvStr := string(argvBytes)
	if strings.Contains(argvStr, "keep-going.ts") || strings.Contains(argvStr, "land.ts") {
		t.Fatalf("triage brief unexpectedly enabled lane-worktree hooks:\n%s", argvStr)
	}
}

func TestBriefPreflightAcceptsPostGateReaderBriefs(t *testing.T) {
	preflight, err := filepath.Abs(filepath.Join("backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runPreflight := func(brief string) ([]byte, error) {
		cmd := exec.Command("sh", "-c", `. "$1"; PROG=test; preflight_brief "$2"`, "test", preflight, brief)
		return cmd.CombinedOutput()
	}

	complianceBrief := "You are the compliance officer for a change before it lands. You did not write\nit. Nothing you do may change this worktree.\n\n## Files\n\n- Change: aaa..bbb\n- Verdict file: /tmp/verdict.json\n\n## Policies\n\n### Policy p1\n"
	landingBrief := "You are reviewing a change before it lands on the main branch. You did not\nwrite it. Nothing you do may change this worktree.\n\n## Files\n\n- Diff: /tmp/candidate.diff\n- Verdict file: /tmp/verdict.json\n\n## Item\n\nFix bug\n"
	bespokeBrief := "Custom non-template reader brief.\n\n## Instructions\n\nCheck the diff.\n"
	evaluatorBrief := "# Judge candidate\n\n## Header\nItem: item-a; run: run-1; seat: review; target: /tmp/work\n\n## Task\nAct as an independent read-only judge.\n\n## Scope and boundaries\nDo not modify the working directory.\n\n## Seats\n- review\n\n## Settled decisions\nThe item criteria are the bar.\n\n## Facts carried\nEvaluated digest: sha256:abc\n\n## Criteria\n- c1: works\n"
	evaluatorMissingCriteria := "# Judge candidate\n\n## Header\nItem: item-a\n\n## Task\nJudge.\n\n## Scope and boundaries\nRead-only.\n\n## Seats\n- review\n\n## Settled decisions\nBar.\n\n## Facts carried\nNone.\n"

	for _, tc := range []struct {
		name      string
		body      string
		briefKind string // empty means omit brief-kind file
		literals  string
		wantOK    bool
		wantMsg   string
	}{
		{
			name:      "compliance brief with brief-kind marker",
			body:      complianceBrief,
			briefKind: "post-gate-reader\n",
			literals:  "0\n",
			wantOK:    true,
		},
		{
			name:      "landing brief with brief-kind marker",
			body:      landingBrief,
			briefKind: "post-gate-reader\n",
			literals:  "0\n",
			wantOK:    true,
		},
		{
			name:      "compliance brief without brief-kind marker",
			body:      complianceBrief,
			briefKind: "",
			literals:  "0\n",
			wantOK:    true,
		},
		{
			name:      "landing brief without brief-kind marker",
			body:      landingBrief,
			briefKind: "",
			literals:  "0\n",
			wantOK:    true,
		},
		{
			name:      "bespoke brief with brief-kind marker",
			body:      bespokeBrief,
			briefKind: "bespoke\n",
			literals:  "0\n",
			wantOK:    true,
		},
		{
			name:      "post-gate reader brief still refuses unfilled placeholder",
			body:      complianceBrief + "\n{{UNFILLED}}\n",
			briefKind: "post-gate-reader\n",
			literals:  "0\n",
			wantOK:    false,
			wantMsg:   "unfilled template placeholder",
		},
		{
			name:      "post-gate reader brief still refuses empty file",
			body:      "",
			briefKind: "post-gate-reader\n",
			literals:  "0\n",
			wantOK:    false,
			wantMsg:   "missing or empty",
		},
		{
			name:      "invalid brief-kind is refused",
			body:      complianceBrief,
			briefKind: "unknown-kind\n",
			literals:  "0\n",
			wantOK:    false,
			wantMsg:   "invalid brief-kind",
		},
		{
			name:      "non-reader brief missing Header is still refused",
			body:      bespokeBrief,
			briefKind: "",
			literals:  "0\n",
			wantOK:    false,
			wantMsg:   "no '## Header' section",
		},
		{
			name:      "evaluator brief with brief-kind marker",
			body:      evaluatorBrief,
			briefKind: "bespoke\n",
			literals:  "0\n",
			wantOK:    true,
		},
		{
			name:      "evaluator brief without brief-kind marker",
			body:      evaluatorBrief,
			briefKind: "",
			literals:  "0\n",
			wantOK:    true,
		},
		{
			name:      "evaluator brief missing Criteria without brief-kind is refused",
			body:      evaluatorMissingCriteria,
			briefKind: "",
			literals:  "0\n",
			wantOK:    false,
			wantMsg:   "no '## Criteria' section",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := scratch(t, strings.ReplaceAll(tc.name, " ", "-"))
			brief := filepath.Join(dir, "brief.md")
			if err := os.WriteFile(brief, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte(tc.literals), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.briefKind != "" {
				if err := os.WriteFile(filepath.Join(dir, "brief-kind"), []byte(tc.briefKind), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out, err := runPreflight(brief)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("preflight_brief refused %s: %v: %s", tc.name, err, out)
				}
				return
			}
			if err == nil {
				t.Fatalf("preflight_brief accepted %s, want refusal containing %q", tc.name, tc.wantMsg)
			}
			if !strings.Contains(string(out), tc.wantMsg) {
				t.Fatalf("preflight_brief refusal for %s = %q, want substring %q", tc.name, string(out), tc.wantMsg)
			}
		})
	}
}

func TestPiAdapterCacheRetentionPerBackend(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
	if err != nil {
		t.Fatal(err)
	}
	runBin := ensureTillrRunBin(t)
	base := scratch(t, "pi-cache-retention")
	bin := filepath.Join(base, "bin")
	captured := filepath.Join(base, "pi-cache-retention.txt")
	// Stub pi records whether PI_CACHE_RETENTION is set and its value.
	writeExecutable(t, filepath.Join(bin, "pi"), `#!/bin/sh
if [ "${PI_CACHE_RETENTION+set}" = set ]; then
  printf 'set:%s\n' "$PI_CACHE_RETENTION" > "$STUB_CAPTURE"
else
  printf 'unset\n' > "$STUB_CAPTURE"
fi
printf '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop"}}\n'
`)
	lane := filepath.Join(base, "lane")
	worktree := filepath.Join(lane, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	loopEnv := func() []string {
		var env []string
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "PI_CACHE_RETENTION=") &&
				!strings.HasPrefix(entry, "TILLR_RESUME_PROMPT_FILE=") &&
				!strings.HasPrefix(entry, "TILLR_SESSION_MODE=") {
				env = append(env, entry)
			}
		}
		return append(env,
			"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"TILLR_RUN_BIN="+runBin,
			"PI_CACHE_RETENTION=long",
			"TILLR_PI_FEATURES=parked-tool-calls",
			"PI_CODING_AGENT_DIR="+t.TempDir(),
			"STUB_CAPTURE="+captured,
		)
	}

	runBackend := func(name string, b tillrrun.Backend, probe bool) string {
		t.Helper()
		_ = os.Remove(captured)
		var argv []string
		if probe {
			var err error
			argv, err = b.ProbeCommand(name, "")
			if err != nil {
				t.Fatalf("ProbeCommand(%s): %v", name, err)
			}
		} else {
			argv = b.Request("item_042", "lane-1", "run-1", name).Command
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = worktree
		cmd.Env = loopEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			stderr, _ := os.ReadFile(filepath.Join(lane, "stream.err"))
			t.Fatalf("%s (probe=%v) failed: %v\nout: %s\nstderr: %s", name, probe, err, out, stderr)
		}
		got, err := os.ReadFile(captured)
		if err != nil {
			t.Fatalf("reading captured PI_CACHE_RETENTION for %s: %v", name, err)
		}
		return strings.TrimSpace(string(got))
	}

	// Criterion 5: backend declared not to accept long cache retention ("short" / "none")
	// does not pass PI_CACHE_RETENTION=long to the launched pi process.
	shortBackend := tillrrun.Backend{Adapter: adapter, Model: "github-copilot/gpt-4o", Effort: "medium", CacheRetention: "short"}
	if got := runBackend("pi-classify", shortBackend, false); got != "unset" {
		t.Fatalf("pi-classify (cache_retention=short) launched pi with %q, want unset", got)
	}
	if got := runBackend("pi-classify", shortBackend, true); got != "unset" {
		t.Fatalf("pi-classify --probe (cache_retention=short) launched pi with %q, want unset", got)
	}

	noneBackend := tillrrun.Backend{Adapter: adapter, Model: "github-copilot/gpt-4o", Effort: "medium", CacheRetention: "none"}
	if got := runBackend("pi-classify", noneBackend, false); got != "unset" {
		t.Fatalf("pi-classify (cache_retention=none) launched pi with %q, want unset", got)
	}

	// Criterion 6: backend that accepts long cache retention still receives PI_CACHE_RETENTION=long
	// in the same loop (both when cache_retention is omitted and when explicitly "long").
	ambientBackend := tillrrun.Backend{Adapter: adapter, Model: "anthropic/claude-opus-4-5", Effort: "medium"}
	if got := runBackend("pi-designer", ambientBackend, false); got != "set:long" {
		t.Fatalf("pi-designer (omitted cache_retention) launched pi with %q, want set:long", got)
	}
	if got := runBackend("pi-designer", ambientBackend, true); got != "set:long" {
		t.Fatalf("pi-designer --probe (omitted cache_retention) launched pi with %q, want set:long", got)
	}

	longBackend := tillrrun.Backend{Adapter: adapter, Model: "anthropic/claude-opus-4-5", Effort: "medium", CacheRetention: "long"}
	if got := runBackend("pi-designer", longBackend, false); got != "set:long" {
		t.Fatalf("pi-designer (cache_retention=long) launched pi with %q, want set:long", got)
	}

	// Unknown --cache-retention value is refused at preflight with exit 2.
	bad := exec.Command(adapter, "--backend", "pi", "--model", "m", "--effort", "medium", "--cache-retention", "bogus")
	bad.Dir = worktree
	bad.Env = loopEnv()
	out, err := bad.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("unknown --cache-retention exit = %v, want exit 2: %s", err, out)
	}
}

func TestRunAgyUsesStdinInputFormat(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "agy", "run-agy"))
	if err != nil {
		t.Fatal(err)
	}
	base := scratch(t, "agy-print-last")
	binDir := filepath.Join(base, "bin")
	argvFile := filepath.Join(base, "argv.txt")
	writeExecutable(t, filepath.Join(binDir, "agy"), `#!/bin/sh
printf '%s\n' "$@" > "$STUB_ARGV"
printf '{"status":"SUCCESS","response":"ok","usage":{"input_tokens":3,"output_tokens":1}}\n'
`)

	lane := filepath.Join(base, "lane")
	worktree := filepath.Join(lane, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	baseEnv := func() []string {
		var env []string
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "TILLR_RESUME_PROMPT_FILE=") && !strings.HasPrefix(entry, "TILLR_SESSION_MODE=") {
				env = append(env, entry)
			}
		}
		return append(env,
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"TILLR_RUN_BIN="+ensureTillrRunBin(t),
			"STUB_ARGV="+argvFile,
		)
	}

	cases := []struct {
		name        string
		args        []string
		wantTimeout string
	}{
		{
			name:        "probe",
			args:        []string{"--probe", "--backend", "agy", "--model", "gemini-flash-low", "--timeout", "15"},
			wantTimeout: "15s",
		},
		{
			name: "normal-unbounded",
			args: []string{"--backend", "agy", "--model", "gemini-flash-low"},
		},
		{
			name:        "normal-bounded",
			args:        []string{"--backend", "agy", "--model", "gemini-flash-low", "--timeout", "15"},
			wantTimeout: "15s",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(argvFile)
			cmd := exec.Command(adapter, tc.args...)
			cmd.Dir = worktree
			cmd.Env = baseEnv()
			if out, err := cmd.CombinedOutput(); err != nil {
				stderr, _ := os.ReadFile(filepath.Join(lane, "stream.err"))
				t.Fatalf("run-agy %v failed: %v\nout: %s\nstderr: %s", tc.args, err, out, stderr)
			}
			raw, err := os.ReadFile(argvFile)
			if err != nil {
				t.Fatalf("reading captured argv: %v", err)
			}
			got := strings.Split(strings.TrimSpace(string(raw)), "\n")
			for i, arg := range got {
				if arg == "--print" {
					t.Fatalf("unexpected bare --print at index %d in %q", i, got)
				}
			}
			joined := strings.Join(got, " ")
			for _, want := range []string{"--input-format text", "--output-format stream-json", "--model gemini-flash-low", "--dangerously-skip-permissions"} {
				if !strings.Contains(joined, want) {
					t.Fatalf("argv %q missing %q", got, want)
				}
			}
			if tc.wantTimeout != "" && !strings.Contains(joined, "--print-timeout "+tc.wantTimeout) {
				t.Fatalf("argv %q missing --print-timeout %s", got, tc.wantTimeout)
			}
		})
	}
}
