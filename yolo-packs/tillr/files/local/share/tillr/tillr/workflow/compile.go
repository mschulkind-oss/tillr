package workflow

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	workflowRefShape = regexp.MustCompile(`^[a-z][a-z0-9-]*@v[1-9][0-9]*$`)
	seatNameShape    = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// Layer represents a named directory or fs.FS in a priority stack (highest priority first).
type Layer struct {
	Name string
	Root string
	FS   fs.FS
}

// CompileOptions configures workflow compilation.
type CompileOptions struct {
	Vars             map[string]string
	WorkflowLayers   []Layer
	AssetLayers      []Layer
	InlineLimitBytes int
	Ref              string
	Format           string // optional: "toml" or "json"; auto-detected when empty
}

func defaultDefaults() Defaults {
	return Defaults{
		CheckTimeout:                    DefaultCheckTimeoutString,
		CheckTimeoutDuration:            DefaultCheckTimeout,
		InfraRetryMax:                   DefaultInfraRetryMax,
		InfraBackoff:                    append([]string(nil), DefaultInfraBackoff...),
		InfraBackoffDurations:           []time.Duration{10 * time.Second, 30 * time.Second, 90 * time.Second},
		MalformedRetryMax:               DefaultMalformedRetryMax,
		DescriptionFileInlineLimitBytes: DefaultDescriptionFileInlineLimit,
	}
}

// CompileFile reads and compiles a TOML or JSON workflow file into the compiled IR.
func CompileFile(filePath string, opts CompileOptions) (*Workflow, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("workflow-read: %w", err)
	}
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		absPath = filePath
	}
	if len(opts.WorkflowLayers) == 0 {
		opts.WorkflowLayers = []Layer{{Name: "local", Root: filepath.Dir(absPath)}}
	}
	if len(opts.AssetLayers) == 0 {
		opts.AssetLayers = []Layer{{Name: "local", Root: filepath.Dir(filepath.Dir(absPath))}}
	}
	return CompileBytes(raw, filePath, opts)
}

// CompileBytes compiles raw TOML or JSON workflow bytes into the compiled IR.
func CompileBytes(raw []byte, source string, opts CompileOptions) (*Workflow, error) {
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = detectFormat(raw, source)
	}
	switch format {
	case "json":
		return decodeJSON(raw, source, opts.Ref)
	case "toml":
		return compileTOML(raw, source, opts)
	default:
		return nil, fmt.Errorf("workflow-format: %s: unsupported format %q", source, format)
	}
}

func detectFormat(raw []byte, source string) string {
	ext := strings.ToLower(filepath.Ext(source))
	switch ext {
	case ".json":
		return "json"
	case ".toml":
		return "toml"
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "{") {
		return "json"
	}
	return "toml"
}

func compileTOML(raw []byte, source string, _ CompileOptions) (*Workflow, error) {
	if _, err := decodeTOML(raw, source); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("workflow-toml: %s: TOML compilation not yet implemented", source)
}

func validWorkflowRef(ref string) bool {
	return workflowRefShape.MatchString(ref)
}

func validSeatName(seat string) bool {
	return seatNameShape.MatchString(seat)
}

func validateCompiledWorkflow(w *Workflow) error {
	if len(w.Stages) == 0 {
		return fmt.Errorf("workflow-empty-stages: %s", w.Name)
	}
	ids := map[string]bool{}
	seats := map[string]bool{}
	for i := range w.Stages {
		s := &w.Stages[i]
		if s.ID == "" || strings.ContainsAny(s.ID, "/\r\n\t") {
			return fmt.Errorf("workflow-stage-id: %q: id must be nonempty and contain no slash or control whitespace", s.ID)
		}
		if ids[s.ID] {
			return fmt.Errorf("workflow-duplicate-id: %s", s.ID)
		}
		ids[s.ID] = true

		switch s.Kind {
		case "agent", "command", "workflow", "join", "check", "check_group":
		default:
			return fmt.Errorf("workflow-kind: %s: unexpected kind %q", s.ID, s.Kind)
		}
		if s.Kind == "workflow" {
			if !validWorkflowRef(s.Workflow) {
				return fmt.Errorf("workflow-reference: %s: %q", s.ID, s.Workflow)
			}
			continue
		}
		if s.Kind == "command" && s.CommandRef == "" && len(s.Argv) == 0 {
			return fmt.Errorf("workflow-kind: %s: command needs command_ref or argv", s.ID)
		}
		if s.Kind == "agent" && s.Seat != "" && !validSeatName(s.Seat) {
			return fmt.Errorf("workflow-unknown-seat: %s: invalid seat %q", s.ID, s.Seat)
		}
		if s.Seat != "" {
			seats[s.Seat] = true
		}
		if s.Access != "" && s.Access != "read_only" && s.Access != "write" {
			return fmt.Errorf("workflow-access: %s: invalid access %q", s.ID, s.Access)
		}
		if s.WriteScope.Explicit && s.Access == "read_only" {
			return fmt.Errorf("workflow-write-scope-read-only: %s", s.ID)
		}
		if s.TimeoutMS < 0 {
			return fmt.Errorf("workflow-timeout: %s: timeout_ms must be >= 0", s.ID)
		}
		if s.Precondition != nil && s.Kind == "join" {
			return fmt.Errorf("workflow-command: %s: join cannot have precondition", s.ID)
		}
	}

	// Validate watch references (including expanded <stage-id>.check nodes).
	if w.Watch != nil {
		allowed := make(map[string]bool, len(ids)+len(seats))
		for id := range ids {
			allowed[id] = true
		}
		for seat := range seats {
			allowed[seat] = true
		}
		if ca := w.Watch.CycleAnchor; ca != nil {
			if ca.From == "" || ca.To == "" {
				return fmt.Errorf("workflow-watch: watch.cycle_anchor: from and to must be non-empty")
			}
			if ca.From == ca.To {
				return fmt.Errorf("workflow-watch: watch.cycle_anchor: from and to must differ")
			}
			if ca.MaxCycles < 1 {
				return fmt.Errorf("workflow-watch: watch.cycle_anchor.max_cycles: must be >= 1")
			}
			if !allowed[ca.From] {
				return fmt.Errorf("workflow-watch: watch.cycle_anchor.from: unknown stage %q", ca.From)
			}
			if !allowed[ca.To] {
				return fmt.Errorf("workflow-watch: watch.cycle_anchor.to: unknown stage %q", ca.To)
			}
		}
		for i := range w.Watch.OscillationPairs {
			pair := &w.Watch.OscillationPairs[i]
			if pair.A == "" || pair.B == "" {
				return fmt.Errorf("workflow-watch: watch.oscillation_pairs[%d]: a and b must be non-empty", i)
			}
			if pair.A == pair.B {
				return fmt.Errorf("workflow-watch: watch.oscillation_pairs[%d]: a and b must differ", i)
			}
			if pair.Threshold == 0 {
				pair.Threshold = 4
			}
			if pair.Threshold < 2 {
				return fmt.Errorf("workflow-watch: watch.oscillation_pairs[%d].threshold: must be >= 2", i)
			}
			if !allowed[pair.A] && pair.A != "design" {
				return fmt.Errorf("workflow-watch: watch.oscillation_pairs[%d].a: unknown stage %q", i, pair.A)
			}
			if !allowed[pair.B] && pair.B != "design" {
				return fmt.Errorf("workflow-watch: watch.oscillation_pairs[%d].b: unknown stage %q", i, pair.B)
			}
		}
	}

	if w.Exit != nil {
		if w.Exit.RequiresCandidate != "" && w.Exit.RequiresCandidate != "commit_required" && w.Exit.RequiresCandidate != "commit_optional" && w.Exit.RequiresCandidate != "no_commit" {
			return fmt.Errorf("workflow-exit: requires_candidate must be commit_required, commit_optional, or no_commit")
		}
		if len(w.Exit.RequiresNodes) == 0 {
			return fmt.Errorf("workflow-exit: requires_nodes must not be empty")
		}
		for _, id := range w.Exit.RequiresNodes {
			if !ids[id] {
				return fmt.Errorf("workflow-exit: unknown stage %q", id)
			}
		}
		if w.Exit.EvaluatorSlot != "" && !ids[w.Exit.EvaluatorSlot] {
			return fmt.Errorf("workflow-exit: unknown evaluator_slot %q", w.Exit.EvaluatorSlot)
		}
	}

	// Validate edges and topological acyclicity.
	indegree := map[string]int{}
	next := map[string][]string{}
	for _, e := range w.Edges {
		if e.WhenOutcome != "" && e.WhenOutcome != "pass" && e.WhenOutcome != "fail" && e.WhenOutcome != "skip" {
			return fmt.Errorf("workflow-outcome: %s: %s", e.To, e.WhenOutcome)
		}
		if !ids[e.From] || !ids[e.To] {
			return fmt.Errorf("workflow-unknown-node: %s -> %s", e.From, e.To)
		}
		indegree[e.To]++
		next[e.From] = append(next[e.From], e.To)
	}
	ordered := make([]Stage, 0, len(w.Stages))
	taken := map[string]bool{}
	for len(ordered) < len(w.Stages) {
		found := false
		for _, s := range w.Stages {
			if !taken[s.ID] && indegree[s.ID] == 0 {
				ordered = append(ordered, s)
				taken[s.ID] = true
				for _, id := range next[s.ID] {
					indegree[id]--
				}
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("workflow-cycle: %s", w.Name)
		}
	}
	w.Stages = ordered
	return nil
}
