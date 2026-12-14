package export

import (
	"bytes"
	"encoding/json"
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
	if strings.Contains(text, "## Error Classes") {
		t.Error("unexpected error classes for a spec without errors")
	}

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
  input { retries int }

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

const fullJSONSpec = `
machine lead
  package charter
  rationale:
    Lead lifecycle machine.

struct Meta { Source string }

state open initial
state waiting wait owner=worker timeout=10m escalate=closed
  rationale:
    Waiting for automated check.
state awaiting_owner human_wait owner=owner
state closed terminal

event review
  input  { Note string }
  output { Accepted bool }
  rationale:
    Review transition trigger.

event retry
  input { attempts int }

event approve

subsystem triage
  rationale:
    Initial review transitions.

  from open on review -> open
    guard   NeedsMoreInfo
    witness revision_count
    effect  RecordReview
    actor   reviewer
    code    "(*Router).review in lead.go"
    rationale:
      Request more detail.

  from open on review -> waiting
    guard  ReadyForCheck
    actor  worker

  from waiting on retry -> waiting
    bounded attempts max=3 escalate=closed
    actor   worker

  from waiting on approve -> awaiting_owner
    actor owner

  from awaiting_owner on approve -> closed
    actor owner
`

func TestRenderJSONSchemaAndFields(t *testing.T) {
	m, err := spec.ParseString("/worktree/a/lead.sm", fullJSONSpec)
	if err != nil {
		t.Fatalf("ParseString: %v", err)
	}
	raw, err := RenderJSON(m)
	if err != nil {
		t.Fatalf("RenderJSON: %v", err)
	}

	if !bytes.HasSuffix(raw, []byte("\n")) || bytes.HasSuffix(raw, []byte("\n\n")) {
		t.Fatalf("expected single trailing newline, got tail %q", string(raw[len(raw)-4:]))
	}
	if strings.Contains(string(raw), "/worktree/a/lead.sm") {
		t.Fatalf("JSON output must omit source File path:\n%s", string(raw))
	}

	// Verify no "line" or "file" keys appear in the serialized JSON.
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("json.Unmarshal generic: %v", err)
	}
	if _, hasFile := generic["file"]; hasFile {
		t.Fatal("JSON output must not contain 'file' field")
	}
	if _, hasLine := generic["line"]; hasLine {
		t.Fatal("JSON output must not contain 'line' field")
	}

	var doc JSONMachine
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("json.Unmarshal JSONMachine: %v", err)
	}
	if doc.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", doc.SchemaVersion)
	}
	if doc.Name != "lead" || doc.Package != "charter" || doc.Rationale != "Lead lifecycle machine." {
		t.Fatalf("unexpected machine header: %+v", doc)
	}
	if doc.Storage != nil {
		t.Fatalf("expected nil storage on behavioral spec, got %+v", doc.Storage)
	}
	if len(doc.Structs) != 1 || doc.Structs[0].Name != "Meta" || len(doc.Structs[0].Fields) != 1 {
		t.Fatalf("unexpected structs: %+v", doc.Structs)
	}
	if len(doc.States) != 4 {
		t.Fatalf("states len = %d, want 4", len(doc.States))
	}
	if !doc.States[0].Initial || doc.States[0].Kind != "normal" {
		t.Fatalf("unexpected state[0]: %+v", doc.States[0])
	}
	if doc.States[1].Kind != "wait" || doc.States[1].Owner != "worker" || doc.States[1].Timeout != "10m" || doc.States[1].Escalate != "closed" {
		t.Fatalf("unexpected state[1]: %+v", doc.States[1])
	}
	if doc.States[2].Kind != "human_wait" || doc.States[2].Owner != "owner" {
		t.Fatalf("unexpected state[2]: %+v", doc.States[2])
	}
	if !doc.States[3].Terminal || doc.States[3].Kind != "normal" {
		t.Fatalf("unexpected state[3]: %+v", doc.States[3])
	}
	if len(doc.Events) != 3 || doc.Events[0].Name != "review" || len(doc.Events[0].Input) != 1 || len(doc.Events[0].Output) != 1 {
		t.Fatalf("unexpected events: %+v", doc.Events)
	}
	if len(doc.Subsystems) != 1 || doc.Subsystems[0].Name != "triage" || doc.Subsystems[0].Rationale != "Initial review transitions." {
		t.Fatalf("unexpected subsystems: %+v", doc.Subsystems)
	}
	if len(doc.Transitions) != 5 {
		t.Fatalf("transitions len = %d, want 5", len(doc.Transitions))
	}
	tr0 := doc.Transitions[0]
	if tr0.Subsystem != "triage" || tr0.Guard != "NeedsMoreInfo" || tr0.Witness != "revision_count" || tr0.Effect != "RecordReview" || tr0.Actor != "reviewer" || tr0.Code != "(*Router).review in lead.go" {
		t.Fatalf("unexpected transition[0]: %+v", tr0)
	}
	tr2 := doc.Transitions[2]
	if tr2.Bounded == nil || tr2.Bounded.Counter != "attempts" || tr2.Bounded.Max != 3 || tr2.Bounded.Escalate != "closed" {
		t.Fatalf("unexpected bounded transition[2]: %+v", tr2)
	}
}

func TestRenderJSONDeterministicAcrossPathsAndComments(t *testing.T) {
	m1, err := spec.ParseString("/tmp/worktree-one/lead.sm", fullJSONSpec)
	if err != nil {
		t.Fatalf("ParseString 1: %v", err)
	}
	commented := "# Extra header comment\n\n# Another comment\n" + fullJSONSpec + "\n# Trailing comment\n"
	m2, err := spec.ParseString("/other/dir/sub/renamed.sm", commented)
	if err != nil {
		t.Fatalf("ParseString 2: %v", err)
	}

	out1, err := RenderJSON(m1)
	if err != nil {
		t.Fatalf("RenderJSON 1: %v", err)
	}
	out2, err := RenderJSON(m2)
	if err != nil {
		t.Fatalf("RenderJSON 2: %v", err)
	}
	if !bytes.Equal(out1, out2) {
		t.Fatalf("RenderJSON is not byte-identical across paths/comments:\n--- OUT1 ---\n%s\n--- OUT2 ---\n%s", string(out1), string(out2))
	}
}

func TestRenderJSONStorageMode(t *testing.T) {
	storageSpec := `
machine candidate
  package schema
  storage
    table candidate_records
    id_column candidate_id
    state_column state
    generation_column generation

state captured initial
state rejected terminal reclaimable

event reject
from captured on reject -> rejected
`
	m, err := spec.ParseString("candidate.sm", storageSpec)
	if err != nil {
		t.Fatalf("ParseString: %v", err)
	}
	raw, err := RenderJSON(m)
	if err != nil {
		t.Fatalf("RenderJSON: %v", err)
	}
	var doc JSONMachine
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if doc.Storage == nil || doc.Storage.Table != "candidate_records" || doc.Storage.IDColumn != "candidate_id" || doc.Storage.StateColumn != "state" || doc.Storage.GenerationColumn != "generation" {
		t.Fatalf("unexpected storage: %+v", doc.Storage)
	}
	if !doc.States[1].Reclaimable {
		t.Fatalf("expected reclaimable=true on rejected state, got %+v", doc.States[1])
	}
}

func TestRenderJSONRefusesInvalidSpec(t *testing.T) {
	bad := `
machine broken
state a initial
state dead
event go
from a on go -> dead
`
	m, err := spec.ParseString("broken.sm", bad)
	if err != nil {
		t.Fatalf("ParseString: %v", err)
	}
	if _, err := RenderJSON(m); err == nil {
		t.Fatal("expected RenderJSON to refuse invalid spec")
	}
}

func TestRenderMarkdownLiveness(t *testing.T) {
	m, err := spec.ParseFile("../testdata/annotations.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, err := RenderMarkdown(m, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckDrift("../testdata/annotations.md", got); err != nil {
		t.Fatal(err)
	}
}
