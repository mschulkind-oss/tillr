package export

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

const validSpec = `
machine alert_triage
  rationale:
    Watch alert-episode triage routing outside the ordinary item-lane pool.

state eligible initial
state claimed wait owner=seat:triage timeout=15m escalate=escalated
  rationale:
    Waiting for triage seat completion.
state settled terminal
state escalated terminal

event claim
  input  { AlertID string, RunID string }
  output { Slot string }

event finish
  input  { AlertID string, RunID string, ExitCode int, TimedOut bool }
  output { DefectItemID string }

subsystem triage_lifecycle
  rationale:
    Terminal monotonicity forbids hijacking settled into escalated.

  from eligible on claim -> claimed
    guard  HasRunnableTriageSeat
    effect ClaimAndStageTriage
    actor  seat:triage
    code   "(*Loop).dispatchAlertTriage in alert_triage.go"

  from claimed on finish -> settled
    guard  EpisodeAlreadySettled
    actor  drain
    code   "(*Loop).finishAlertTriage in alert_triage.go"

  from claimed on finish -> escalated
    guard  RunFailedOrUnrecorded
    effect RecordTriageFailureAndDefect
    actor  whale
    code   "(*Loop).finishAlertTriage in alert_triage.go"
`

func TestRenderMarkdownDefaultTemplate(t *testing.T) {
	m, err := spec.ParseString("alert-triage.sm", validSpec)
	if err != nil {
		t.Fatalf("ParseString failed: %v", err)
	}
	out, err := RenderMarkdown(m, Options{})
	if err != nil {
		t.Fatalf("RenderMarkdown failed: %v", err)
	}
	text := string(out)

	wants := []string{
		"# alert_triage",
		"Watch alert-episode triage routing",
		"```mermaid\nstateDiagram-v2",
		"[*] --> eligible",
		"claimed --> escalated: timeout (15m)",
		"settled --> [*]",
		"### triage_lifecycle",
		"Terminal monotonicity forbids hijacking settled into escalated.",
		"| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |",
		"`claim(AlertID, RunID)`",
		"`HasRunnableTriageSeat`",
		"`ClaimAndStageTriage` -> `{Slot}`",
		"`(*Loop).dispatchAlertTriage in alert_triage.go`",
	}
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Errorf("rendered markdown missing %q\n--- OUTPUT ---\n%s", w, text)
		}
	}
}

func TestRenderMarkdownRefusesInvalidSpec(t *testing.T) {
	bad := `
machine broken
state a initial
state dead
event go
from a on go -> dead
`
	m, err := spec.ParseString("broken.sm", bad)
	if err != nil {
		t.Fatalf("ParseString failed: %v", err)
	}
	if _, err := RenderMarkdown(m, Options{}); err == nil {
		t.Fatal("expected RenderMarkdown to refuse invalid spec")
	}
}

func TestRenderMarkdownCustomTemplate(t *testing.T) {
	m, err := spec.ParseString("alert-triage.sm", validSpec)
	if err != nil {
		t.Fatalf("ParseString failed: %v", err)
	}
	dir := t.TempDir()
	tmplPath := filepath.Join(dir, "custom.tmpl")
	if err := os.WriteFile(tmplPath, []byte("CUSTOM: {{ .Name }} ({{ len .States }} states)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := RenderMarkdown(m, Options{TemplatePath: tmplPath})
	if err != nil {
		t.Fatalf("RenderMarkdown with custom template failed: %v", err)
	}
	if got := string(out); got != "CUSTOM: alert_triage (4 states)\n" {
		t.Fatalf("got %q, want %q", got, "CUSTOM: alert_triage (4 states)\n")
	}
}

func TestCheckDrift(t *testing.T) {
	m, err := spec.ParseString("alert-triage.sm", validSpec)
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderMarkdown(m, Options{})
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	docPath := filepath.Join(dir, "transitions.md")

	// Missing file -> drift error.
	if err := CheckDrift(docPath, out); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("expected missing-file drift error, got %v", err)
	}

	// Matching file -> nil.
	if err := os.WriteFile(docPath, out, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckDrift(docPath, out); err != nil {
		t.Fatalf("expected no drift, got %v", err)
	}

	// Modified file -> drift error with line hint.
	drifted := strings.Replace(string(out), "alert_triage", "alert_triage_stale", 1)
	if err := os.WriteFile(docPath, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckDrift(docPath, out); err == nil || !strings.Contains(err.Error(), "first difference at line 1") {
		t.Fatalf("expected line 1 drift hint, got %v", err)
	}
}

func TestRenderMarkdownEscapesHyphenatedMermaidIDs(t *testing.T) {
	hyphenSpec := `
machine hyphen_flow

state pre-queued initial
state wait-step wait owner=drain timeout=5m escalate=retry-exhausted
state human-check human_wait owner=owner
state retry-exhausted terminal
state done-ok terminal

event start
event approve
event retry

from pre-queued on start -> wait-step
from wait-step on retry -> human-check
  bounded retries max=2 escalate=retry-exhausted
from human-check on approve -> done-ok
`
	m, err := spec.ParseString("hyphen-flow.sm", hyphenSpec)
	if err != nil {
		t.Fatalf("ParseString failed: %v", err)
	}
	out, err := RenderMarkdown(m, Options{})
	if err != nil {
		t.Fatalf("RenderMarkdown failed: %v", err)
	}
	text := string(out)

	wants := []string{
		"[*] --> pre_queued",
		`state "pre-queued" as pre_queued`,
		`state "wait-step (wait: owner=drain, timeout=5m)" as wait_step`,
		`state "human-check (human_wait: owner=owner)" as human_check`,
		`state "retry-exhausted" as retry_exhausted`,
		`state "done-ok" as done_ok`,
		"pre_queued --> wait_step: start",
		"wait_step --> human_check: retry",
		"wait_step --> retry_exhausted: exhausted (retries >= 2)",
		"human_check --> done_ok: approve",
		"wait_step --> retry_exhausted: timeout (5m)",
		"retry_exhausted --> [*]",
		"done_ok --> [*]",
	}
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Errorf("rendered markdown missing %q\n--- OUTPUT ---\n%s", w, text)
		}
	}
}
