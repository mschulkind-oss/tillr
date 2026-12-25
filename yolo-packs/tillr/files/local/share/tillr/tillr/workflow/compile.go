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

func compileTOML(raw []byte, source string, opts CompileOptions) (*Workflow, error) {
	doc, err := decodeTOML(raw, source)
	if err != nil {
		return nil, err
	}
	doc, err = resolveExtends(doc, source, opts.WorkflowLayers)
	if err != nil {
		return nil, err
	}
	if doc.Workflow == "" {
		return nil, fmt.Errorf("workflow-identity: %s: workflow name is required", source)
	}
	version := doc.Version
	if version == 0 {
		version = 1
	} else if version < 0 {
		return nil, fmt.Errorf("workflow-identity: %s: version must be >= 1", source)
	}
	if len(doc.Steps) == 0 {
		return nil, fmt.Errorf("workflow-empty-stages: %s: workflow must declare at least one step", source)
	}

	seenIDs := map[string]bool{}
	for _, s := range doc.Steps {
		if s.ID == "" || strings.ContainsAny(s.ID, "/\r\n\t") {
			return nil, fmt.Errorf("workflow-stage-id: %q: id must be nonempty and contain no slash or control whitespace", s.ID)
		}
		if seenIDs[s.ID] {
			return nil, fmt.Errorf("workflow-duplicate-id: %s: duplicate step id %q", source, s.ID)
		}
		seenIDs[s.ID] = true
	}

	// Order matters: variables resolve first, then every knob that may carry a
	// {{var}} reference is substituted before it is parsed or validated.
	vars, varSpecs, err := resolveVars(doc.Vars, opts.Vars, source)
	if err != nil {
		return nil, err
	}
	defs, err := resolveDefaults(doc.Defaults, vars, opts.InlineLimitBytes, source)
	if err != nil {
		return nil, err
	}
	scopes := map[string]Scope{}
	for name, sc := range doc.Scopes {
		if sc.OnFail != "abort_scope" {
			return nil, fmt.Errorf("workflow-scope: %s: scope %q on_fail must be \"abort_scope\", got %q", source, name, sc.OnFail)
		}
		scopes[name] = Scope{Name: name, OnFail: sc.OnFail}
	}

	maxParallel := DefaultMaxParallel
	if doc.MaxParallel != nil {
		mp, err := parseTOMLIntWithVars(doc.MaxParallel, "max_parallel", vars, source)
		if err != nil {
			return nil, fmt.Errorf("workflow-max-parallel: %s: %w", source, err)
		}
		if mp < 1 || mp > 8 {
			return nil, fmt.Errorf("workflow-max-parallel: %s: expected 1 through 8, got %d", source, mp)
		}
		maxParallel = mp
	}

	stages := make([]Stage, 0, len(doc.Steps))
	edges := append([]Edge(nil), doc.Edges...)
	for _, raw := range doc.Steps {
		s, err := substituteStep(raw, vars, source)
		if err != nil {
			return nil, err
		}
		st, err := buildStageFromTOML(s, defs, vars, source)
		if err != nil {
			return nil, err
		}
		stages = append(stages, st)
		for _, dep := range s.Needs {
			edges = append(edges, Edge{From: dep, To: st.ID})
		}
	}
	stages, edges, err = pruneConditions(stages, edges, doc.Exit, vars, source)
	if err != nil {
		return nil, err
	}
	stages, err = resolveDescriptionFiles(stages, opts, defs.DescriptionFileInlineLimitBytes, source)
	if err != nil {
		return nil, err
	}
	if err := validateTOMLStages(stages, scopes, source); err != nil {
		return nil, err
	}
	stages, edges, err = expandCheckStages(stages, edges, source)
	if err != nil {
		return nil, err
	}

	checkpoint := false
	if doc.Checkpoint != nil {
		checkpoint = *doc.Checkpoint
	}

	wf := &Workflow{
		Name:         doc.Workflow,
		Version:      version,
		Format:       "toml",
		MaxParallel:  maxParallel,
		Checkpoint:   checkpoint,
		Extends:      doc.Extends,
		Precondition: doc.Precondition,
		Watch:        doc.Watch,
		Inputs:       doc.Inputs,
		Outputs:      doc.Outputs,
		Exit:         doc.Exit,
		Vars:         varSpecs,
		ResolvedVars: vars,
		Scopes:       scopes,
		Defaults:     defs,
		Stages:       stages,
		Edges:        edges,
	}
	if err := validateCompiledWorkflow(wf); err != nil {
		return nil, err
	}
	return wf, nil
}

func buildStageFromTOML(s tomlStep, defs Defaults, vars map[string]string, source string) (Stage, error) {
	kind := s.Kind
	if kind == "" {
		kind = "agent"
	}

	ws, err := parseTOMLWriteScope(s.WriteScope, s.ID)
	if err != nil {
		return Stage{}, err
	}

	if s.Prompt != "" && s.DescriptionFile != "" {
		return Stage{}, fmt.Errorf("workflow-description-conflict: %s: step %q sets both prompt and description_file", source, s.ID)
	}
	prompt := s.Prompt
	if prompt == "" && s.DescriptionFile == "" {
		prompt = s.Description
	}

	var timeoutMS int
	if s.TimeoutMS != nil {
		timeoutMS, err = parseTOMLIntWithVars(s.TimeoutMS, "timeout_ms", vars, source)
		if err != nil {
			return Stage{}, fmt.Errorf("workflow-timeout: %s: step %q: %w", source, s.ID, err)
		}
	}

	// Only check_group steps inherit the default liveness timeout; an ordinary step
	// gains one only by declaring its own check_timeout.
	var checkTimeout string
	var checkTimeoutDuration time.Duration
	if kind == "check_group" {
		checkTimeout, checkTimeoutDuration = defs.CheckTimeout, defs.CheckTimeoutDuration
	}
	if s.CheckTimeout != "" {
		d, err := time.ParseDuration(s.CheckTimeout)
		if err != nil || d <= 0 {
			return Stage{}, fmt.Errorf("workflow-check-timeout: %s: step %q check_timeout must be > 0s, got %q", source, s.ID, s.CheckTimeout)
		}
		checkTimeout, checkTimeoutDuration = s.CheckTimeout, d
	}
	for _, b := range s.InfraBackoff {
		if d, err := time.ParseDuration(b); err != nil || d < 0 {
			return Stage{}, fmt.Errorf("workflow-check-backoff: %s: step %q invalid duration %q", source, s.ID, b)
		}
	}

	var inputs map[string]string
	var optInputs map[string]bool
	if len(s.Inputs) > 0 {
		inputs = make(map[string]string, len(s.Inputs))
		for name, rawVal := range s.Inputs {
			switch v := rawVal.(type) {
			case string:
				inputs[name] = v
			case map[string]any:
				typ, _ := v["type"].(string)
				if typ == "" {
					return Stage{}, fmt.Errorf("workflow-input: %s: input %q missing type", s.ID, name)
				}
				inputs[name] = typ
				if opt, _ := v["optional"].(bool); opt {
					if optInputs == nil {
						optInputs = map[string]bool{}
					}
					optInputs[name] = true
				}
			default:
				return Stage{}, fmt.Errorf("workflow-input: %s: input %q must be a type string or table", s.ID, name)
			}
		}
	}

	checkpoint := false
	if s.Checkpoint != nil {
		checkpoint = *s.Checkpoint
	}
	var check *CheckSpec
	if s.Check != nil {
		check, err = buildCheckSpec(s.Check, s.ID, source, defs)
		if err != nil {
			return Stage{}, err
		}
	}

	// A check_group with no infra_backoff of its own inherits the resolved
	// [defaults] value, which is the built-in 10s/30s/90s unless overridden.
	infraBackoff := append([]string(nil), s.InfraBackoff...)
	if kind == "check_group" && len(s.InfraBackoff) == 0 {
		infraBackoff = append([]string(nil), defs.InfraBackoff...)
	}

	return Stage{
		ID:                   s.ID,
		Title:                s.Title,
		Description:          s.Description,
		Prompt:               prompt,
		DescriptionFile:      s.DescriptionFile,
		Kind:                 kind,
		Seat:                 s.Seat,
		Access:               s.Access,
		Role:                 s.Role,
		Scope:                s.Scope,
		Checkpoint:           checkpoint,
		Needs:                s.Needs,
		Condition:            s.Condition,
		CommandRef:           s.CommandRef,
		Flags:                s.Flags,
		Argv:                 s.Argv,
		TimeoutMS:            timeoutMS,
		Skippable:            s.Skippable,
		Precondition:         s.Precondition,
		WriteScope:           ws,
		Workflow:             s.Workflow,
		Args:                 s.Args,
		Repeat:               s.Repeat,
		Inputs:               inputs,
		OptionalInputs:       optInputs,
		Outputs:              s.Outputs,
		MayReplace:           s.MayReplace,
		JudgeClasses:         s.JudgeClasses,
		Check:                check,
		Children:             s.Children,
		RepairActorOrder:     s.RepairActorOrder,
		SandboxProbe:         s.SandboxProbe,
		OnFindings:           s.OnFindings,
		OnStall:              s.OnStall,
		CheckTimeout:         checkTimeout,
		CheckTimeoutDuration: checkTimeoutDuration,
		InfraBackoff:         infraBackoff,
	}, nil
}

func buildCheckSpec(raw *tomlCheck, stageID, source string, defs Defaults) (*CheckSpec, error) {
	spec := &CheckSpec{
		Mode:              raw.Mode,
		Argv:              append([]string(nil), raw.Argv...),
		Seat:              raw.Seat,
		Access:            raw.Access,
		Prompt:            raw.Prompt,
		DescriptionFile:   raw.DescriptionFile,
		SandboxProbe:      raw.SandboxProbe,
		Timeout:           raw.Timeout,
		InfraRetryMax:     defs.InfraRetryMax,
		InfraBackoff:      append([]string(nil), defs.InfraBackoff...),
		MalformedRetryMax: defs.MalformedRetryMax,
		OnFindings:        raw.OnFindings,
		OnStall:           raw.OnStall,
	}
	if spec.Mode == "" {
		if len(spec.Argv) > 0 {
			spec.Mode = "exec"
		} else {
			spec.Mode = "agent"
		}
	}
	if spec.Timeout == "" {
		spec.Timeout = defs.CheckTimeout
	}
	spec.TimeoutDuration, _ = time.ParseDuration(spec.Timeout)
	if spec.TimeoutDuration <= 0 {
		return nil, fmt.Errorf("workflow-check-timeout: %s: step %q timeout must be > 0s", source, stageID)
	}
	if len(raw.InfraBackoff) > 0 {
		spec.InfraBackoff = append([]string(nil), raw.InfraBackoff...)
	}
	for _, value := range spec.InfraBackoff {
		d, err := time.ParseDuration(value)
		if err != nil || d < 0 {
			return nil, fmt.Errorf("workflow-check-backoff: %s: step %q invalid duration %q", source, stageID, value)
		}
		spec.InfraBackoffDurations = append(spec.InfraBackoffDurations, d)
	}
	return spec, nil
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

	// Validate edges and topological acyclicity. Each edge orders its target after
	// its source, and each requires_passed entry orders the target after that stage.
	// A (from, to) pair counts once.
	indegree := map[string]int{}
	next := map[string][]string{}
	seenPair := map[[2]string]bool{}
	addDependency := func(from, to string) {
		pair := [2]string{from, to}
		if seenPair[pair] {
			return
		}
		seenPair[pair] = true
		indegree[to]++
		next[from] = append(next[from], to)
	}
	for _, e := range w.Edges {
		if e.WhenOutcome != "" && e.WhenOutcome != "pass" && e.WhenOutcome != "fail" && e.WhenOutcome != "skip" {
			return fmt.Errorf("workflow-outcome: %s: %s", e.To, e.WhenOutcome)
		}
		if !ids[e.From] || !ids[e.To] {
			return fmt.Errorf("workflow-unknown-node: %s -> %s", e.From, e.To)
		}
		addDependency(e.From, e.To)
		for _, r := range e.RequiresPassed {
			if !ids[r] {
				return fmt.Errorf("workflow-unknown-node: requires_passed %q on %s -> %s names no step", r, e.From, e.To)
			}
			addDependency(r, e.To)
		}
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
