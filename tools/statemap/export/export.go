package export

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"text/template"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

// Options configures Markdown export.
type Options struct {
	TemplatePath string
}

// Section groups transitions for Markdown rendering.
type Section struct {
	Name        string
	Rationale   string
	Transitions []spec.Transition
}

// TemplateData is passed to the Markdown text/template.
type TemplateData struct {
	*spec.Machine
	Sections []Section
}

// RenderMarkdown validates m and renders deterministic Markdown + Mermaid output.
func RenderMarkdown(m *spec.Machine, opts Options) ([]byte, error) {
	res := check.Check(m)
	if !res.OK {
		var lines []string
		for _, d := range res.Diagnostics {
			lines = append(lines, d.String())
		}
		return nil, fmt.Errorf("cannot export invalid spec:\n%s", strings.Join(lines, "\n"))
	}

	tmplText := defaultMarkdownTemplate
	if opts.TemplatePath != "" {
		b, err := os.ReadFile(opts.TemplatePath)
		if err != nil {
			return nil, fmt.Errorf("read template %s: %w", opts.TemplatePath, err)
		}
		tmplText = string(b)
	}

	eventsByName := make(map[string]spec.Event, len(m.Events))
	for _, ev := range m.Events {
		eventsByName[ev.Name] = ev
	}

	funcs := template.FuncMap{
		"escapeCell": escapeCell,
		"codeSpan": func(s string) string {
			if s == "" {
				return "—"
			}
			return "`" + escapeCell(s) + "`"
		},
		"orDash": func(s string) string {
			if strings.TrimSpace(s) == "" {
				return "—"
			}
			return escapeCell(s)
		},
		"triggerCell": func(eventName string) string {
			ev, ok := eventsByName[eventName]
			if !ok || len(ev.Input) == 0 {
				return "`" + escapeCell(eventName) + "`"
			}
			var fields []string
			for _, f := range ev.Input {
				fields = append(fields, f.Name)
			}
			return fmt.Sprintf("`%s(%s)`", escapeCell(eventName), escapeCell(strings.Join(fields, ", ")))
		},
		"progressCell": func(tr spec.Transition) string {
			if tr.Witness != "" {
				return "`" + escapeCell(tr.Witness) + "`"
			}
			if tr.Bounded != nil {
				progress := fmt.Sprintf("`%s < %d` (escalate -> `%s`)", escapeCell(tr.Bounded.Counter), tr.Bounded.Max, escapeCell(tr.Bounded.Escalate))
				if tr.Bounded.EscalateEffect != "" {
					progress += " escalate_effect `" + escapeCell(tr.Bounded.EscalateEffect) + "`"
				}
				return progress
			}
			return "—"
		},
		"effectCell": func(tr spec.Transition) string {
			if tr.Effect == "" {
				return "—"
			}
			ev, ok := eventsByName[tr.Event]
			if ok && len(ev.Output) > 0 {
				var fields []string
				for _, f := range ev.Output {
					fields = append(fields, f.Name)
				}
				return fmt.Sprintf("`%s` -> `{%s}`", escapeCell(tr.Effect), escapeCell(strings.Join(fields, ", ")))
			}
			return "`" + escapeCell(tr.Effect) + "`"
		},
		"mermaidID": mermaidID,
		"mermaidLabel": func(tr spec.Transition) string {
			label := tr.Event
			if tr.OnError != "" {
				label += " on_error " + tr.OnError
			}
			if tr.Guard != "" {
				label += " [" + tr.Guard + "]"
			}
			if tr.Witness != "" {
				label += " / witness: " + tr.Witness
			} else if tr.Bounded != nil {
				label += fmt.Sprintf(" / %s < %d", tr.Bounded.Counter, tr.Bounded.Max)
			}
			if tr.Admission != "" {
				label += " / admission: " + tr.Admission
			}
			if t := m.TriggerOf(tr); t != "" {
				label += " (" + string(t) + ")"
			}
			return strings.ReplaceAll(label, "\n", " ")
		},
		"actorCell": func(tr spec.Transition) string {
			cell := "—"
			if tr.Actor != "" {
				cell = "`" + escapeCell(tr.Actor) + "`"
			}
			if t := m.TriggerOf(tr); t != "" {
				cell += ", " + string(t)
			}
			if tr.Admission != "" {
				cell += ", admission `" + escapeCell(tr.Admission) + "`"
			}
			return cell
		},
		"stateAnnotations": stateAnnotations,
		"stateFlags": func(st spec.State) string {
			var flags []string
			if st.Initial {
				flags = append(flags, "initial")
			}
			if st.Terminal {
				flags = append(flags, "terminal")
			}
			if st.Kind != "" && st.Kind != spec.StateNormal {
				flags = append(flags, string(st.Kind))
			}
			if st.Role != "" {
				flags = append(flags, "role="+string(st.Role))
			}
			if annotations := stateAnnotations(st); annotations != "" {
				flags = append(flags, annotations)
			}
			if len(flags) == 0 {
				return "normal"
			}
			return strings.Join(flags, ", ")
		},
		"hasTransitionRationale": func(trs []spec.Transition) bool {
			for _, tr := range trs {
				if tr.Rationale != "" {
					return true
				}
			}
			return false
		},
	}

	tmpl, err := template.New("statemap-md").Funcs(funcs).Parse(tmplText)
	if err != nil {
		return nil, fmt.Errorf("parse markdown template: %w", err)
	}

	data := TemplateData{
		Machine:  m,
		Sections: buildSections(m),
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("execute markdown template: %w", err)
	}
	return buf.Bytes(), nil
}

func buildSections(m *spec.Machine) []Section {
	var sections []Section
	var topLevel []spec.Transition
	for _, tr := range m.Transitions {
		if tr.Subsystem == "" {
			topLevel = append(topLevel, tr)
		}
	}
	if len(topLevel) > 0 {
		sections = append(sections, Section{
			Name:        "",
			Transitions: topLevel,
		})
	}
	for _, sub := range m.Subsystems {
		sections = append(sections, Section{
			Name:        sub.Name,
			Rationale:   sub.Rationale,
			Transitions: sub.Transitions,
		})
	}
	return sections
}

func stateAnnotations(st spec.State) string {
	var annotations []string
	if len(st.Locks) > 0 {
		annotations = append(annotations, "locks="+strings.Join(st.Locks, ","))
	}
	if st.Held {
		annotations = append(annotations, "held")
	}
	return strings.Join(annotations, ", ")
}

func mermaidID(s string) string {
	return strings.ReplaceAll(s, "-", "_")
}

func escapeCell(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.TrimSpace(s)
}

// CheckDrift compares generated content against an existing file on disk.
func CheckDrift(outPath string, generated []byte) error {
	existing, err := os.ReadFile(outPath)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("drift detected: %s does not exist (regenerate without --check)", outPath)
		}
		return fmt.Errorf("read %s: %w", outPath, err)
	}
	if bytes.Equal(existing, generated) {
		return nil
	}
	return fmt.Errorf("drift detected in %s: %s", outPath, firstDiffSummary(existing, generated))
}

func firstDiffSummary(actual, expected []byte) string {
	aLines := strings.Split(string(actual), "\n")
	eLines := strings.Split(string(expected), "\n")
	limit := len(aLines)
	if len(eLines) < limit {
		limit = len(eLines)
	}
	for i := 0; i < limit; i++ {
		if aLines[i] != eLines[i] {
			return fmt.Sprintf("first difference at line %d\n  have: %q\n  want: %q", i+1, aLines[i], eLines[i])
		}
	}
	return fmt.Sprintf("line count differs (have %d lines, want %d lines)", len(aLines), len(eLines))
}

const defaultMarkdownTemplate = `# {{ .Name }}
{{- if .Rationale }}

{{ .Rationale }}
{{- end }}

## State Diagram

` + "```mermaid" + `
stateDiagram-v2
{{- range .States }}
{{- if .Initial }}
    [*] --> {{ mermaidID .Name }}
{{- end }}
{{- if eq .Kind "wait" }}
    state "{{ .Name }} (wait: owner={{ .Owner }}, timeout={{ .Timeout }})" as {{ mermaidID .Name }}
{{- else if eq .Kind "human_wait" }}
    state "{{ .Name }} (human_wait: owner={{ .Owner }})" as {{ mermaidID .Name }}
{{- else if ne (mermaidID .Name) .Name }}
    state "{{ .Name }}" as {{ mermaidID .Name }}
{{- end }}
{{- if stateAnnotations . }}
    note right of {{ mermaidID .Name }}
        {{ stateAnnotations . }}
    end note
{{- end }}
{{- end }}
{{- range .Transitions }}
    {{ mermaidID .From }} --> {{ mermaidID .To }}: {{ mermaidLabel . }}
{{- if .Bounded }}
    {{ mermaidID .From }} --> {{ mermaidID .Bounded.Escalate }}: exhausted ({{ .Bounded.Counter }} >= {{ .Bounded.Max }}){{ with .Bounded.EscalateEffect }} / escalate_effect {{ . }}{{ end }}
{{- end }}
{{- end }}
{{- range .States }}
{{- if and (eq .Kind "wait") .Escalate }}
    {{ mermaidID .Name }} --> {{ mermaidID .Escalate }}: timeout ({{ .Timeout }})
{{- end }}
{{- if .Terminal }}
    {{ mermaidID .Name }} --> [*]
{{- end }}
{{- end }}
` + "```" + `

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
{{- range .States }}
| ` + "`{{ .Name }}`" + ` | {{ stateFlags . }} | {{ orDash .Owner }} | {{- if .Timeout }} ` + "`{{ .Timeout }}`" + ` -> ` + "`{{ .Escalate }}`" + ` {{- else }} — {{- end }} | {{ orDash .Rationale }} |
{{- end }}
{{- if .Actors }}

## Actors

| Actor | Trigger |
| :--- | :--- |
{{- range .Actors }}
| {{ codeSpan .Name }} | {{ .Trigger }} |
{{- end }}
{{- end }}

{{- if .Errors }}

## Error Classes

| Error | Retry policy | Escalate | Code | Rationale |
| :--- | :--- | :--- | :--- | :--- |
{{- range .Errors }}
| {{ codeSpan .Name }} | {{ if .NonRetryable }}non_retryable{{ else }}retryable{{ end }} | {{ codeSpan .Escalate }} | {{ codeSpan .Code }} | {{ orDash .Rationale }} |
{{- end }}
{{- end }}

## Transitions
{{- range .Sections }}
{{- if .Name }}

### {{ .Name }}
{{- end }}
{{- if .Rationale }}

{{ .Rationale }}
{{- end }}

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
{{- range .Transitions }}
| ` + "`{{ .From }}`" + ` | {{ triggerCell .Event }}{{ with .OnError }} on_error {{ codeSpan . }}{{ end }} | {{ codeSpan .Guard }} | {{ progressCell . }} | {{ effectCell . }} | ` + "`{{ .To }}`" + ` | {{ actorCell . }} | {{ codeSpan .Code }} |
{{- end }}
{{- if hasTransitionRationale .Transitions }}

**Transition rationale:**
{{- range .Transitions }}
{{- if .Rationale }}
- ` + "`{{ .From }}`" + ` on ` + "`{{ .Event }}`" + ` -> ` + "`{{ .To }}`" + `: {{ escapeCell .Rationale }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
`
