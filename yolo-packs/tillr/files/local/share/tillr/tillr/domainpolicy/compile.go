package domainpolicy

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/escalation"
)

//go:embed all:builtin/default
var builtinDefaultFS embed.FS

// EffectivePolicy is the immutable, validated policy compiled from a repository
// or the embedded default baseline pack.
type EffectivePolicy struct {
	snapshot Snapshot
}

// Snapshot returns a defensive copy of the record_version: 1 policy snapshot.
func (p *EffectivePolicy) Snapshot() Snapshot {
	if p == nil {
		return Snapshot{
			RecordVersion:      RecordVersion,
			PackGraph:          PackGraph{Imports: []PackEdge{}, Packs: []PackNode{}},
			Loops:              []CompiledLoop{},
			EscalationHandlers: []EscalationHandler{},
			StateMachineChecks: []StateMachineCheck{},
		}
	}
	return cloneSnapshot(p.snapshot)
}

// SnapshotJSON serializes the deterministic record_version: 1 JSON snapshot.
func (p *EffectivePolicy) SnapshotJSON() ([]byte, error) {
	return json.MarshalIndent(p.Snapshot(), "", "  ")
}

// PackGraph returns a copy of the resolved pack graph.
func (p *EffectivePolicy) PackGraph() PackGraph {
	return p.Snapshot().PackGraph
}

// Loops returns a copy of the compiled loops.
func (p *EffectivePolicy) Loops() []CompiledLoop {
	return p.Snapshot().Loops
}

// EscalationHandlers returns a copy of the bound escalation handlers.
func (p *EffectivePolicy) EscalationHandlers() []EscalationHandler {
	return p.Snapshot().EscalationHandlers
}

// StateMachineChecks returns a copy of the .sm cross-check results.
func (p *EffectivePolicy) StateMachineChecks() []StateMachineCheck {
	return p.Snapshot().StateMachineChecks
}

type compileConfig struct {
	packValidators       []PackValidator
	loopValidators       []ReviewLoopsValidator
	escalationValidators []EscalationValidator
	smCheckers           []StateMachineChecker
	escalationOptions    []escalation.Option
	knownSMStates        map[string]bool
	registeredHandlers   map[string]bool
}

// Option configures Compile behavior and validator hooks.
type Option func(*compileConfig)

// WithPackValidator plugs an additional PackValidator hook into Compile.
func WithPackValidator(v PackValidator) Option {
	return func(c *compileConfig) {
		if v != nil {
			c.packValidators = append(c.packValidators, v)
		}
	}
}

// WithReviewLoopsValidator plugs an additional ReviewLoopsValidator hook into Compile.
func WithReviewLoopsValidator(v ReviewLoopsValidator) Option {
	return func(c *compileConfig) {
		if v != nil {
			c.loopValidators = append(c.loopValidators, v)
		}
	}
}

// WithEscalationValidator plugs an additional EscalationValidator hook into Compile.
func WithEscalationValidator(v EscalationValidator) Option {
	return func(c *compileConfig) {
		if v != nil {
			c.escalationValidators = append(c.escalationValidators, v)
		}
	}
}

// WithStateMachineChecker plugs an additional StateMachineChecker hook into Compile.
func WithStateMachineChecker(ch StateMachineChecker) Option {
	return func(c *compileConfig) {
		if ch != nil {
			c.smCheckers = append(c.smCheckers, ch)
		}
	}
}

// WithKnownSMStates overrides the set of known .sm states used for cross-checking.
func WithKnownSMStates(states ...string) Option {
	return func(c *compileConfig) {
		c.knownSMStates = map[string]bool{}
		for _, s := range states {
			if s != "" {
				c.knownSMStates[s] = true
			}
		}
		c.escalationOptions = append(c.escalationOptions, escalation.WithKnownSMStates(states...))
	}
}

// WithRegisteredHandlers supplies live registered handler IDs for .sm/handler cross-checking.
func WithRegisteredHandlers(handlers ...string) Option {
	return func(c *compileConfig) {
		c.registeredHandlers = map[string]bool{}
		for _, h := range handlers {
			if h != "" {
				c.registeredHandlers[h] = true
			}
		}
		c.escalationOptions = append(c.escalationOptions, escalation.WithRegisteredHandlers(handlers...))
	}
}

// WithLoopHandlers supplies live drain:* handlers to the authoritative escalation compiler.
func WithLoopHandlers(handlers ...string) Option {
	return func(c *compileConfig) {
		c.escalationOptions = append(c.escalationOptions, escalation.WithLoopHandlers(handlers...))
	}
}

// WithSeatHandlers supplies live seat:* handlers to the authoritative escalation compiler.
func WithSeatHandlers(handlers ...string) Option {
	return func(c *compileConfig) {
		c.escalationOptions = append(c.escalationOptions, escalation.WithSeatHandlers(handlers...))
	}
}

// WithHookHandlers supplies an explicitly discovered hook capability set.
func WithHookHandlers(handlers ...string) Option {
	return func(c *compileConfig) {
		c.escalationOptions = append(c.escalationOptions, escalation.WithHookHandlers(handlers...))
	}
}

// WithStateMachineTopology supplies compiled .sm states, edges, and rung bindings.
func WithStateMachineTopology(states []escalation.StateMachineState, edges []escalation.StateMachineEdge, rungs map[string]string) Option {
	return func(c *compileConfig) {
		c.escalationOptions = append(c.escalationOptions,
			escalation.WithStateMachineStates(states...),
			escalation.WithStateMachineEdges(edges...),
			escalation.WithRungStateBindings(rungs),
		)
	}
}

// WithEscalationOption forwards one compiler-native verification option.
func WithEscalationOption(option escalation.Option) Option {
	return func(c *compileConfig) {
		if option != nil {
			c.escalationOptions = append(c.escalationOptions, option)
		}
	}
}

// Compile resolves, decodes, validates, and compiles the domain policy in dir into
// an immutable EffectivePolicy before any store or worker state is touched.
//
// An empty repository (no pack.toml, packs.lock, loops/, or escalation/) resolves
// cleanly to the embedded default pack. Invalid configurations fail
// immediately without partial-default fallback.
func Compile(dir string, opts ...Option) (*EffectivePolicy, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.ToSlash(dir), err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s: expected a directory", filepath.ToSlash(dir))
	}

	cfg := &compileConfig{
		packValidators: []PackValidator{PackValidatorFunc(defaultValidatePack)},
		loopValidators: []ReviewLoopsValidator{ReviewLoopsValidatorFunc(defaultValidateLoops)},
		knownSMStates:  map[string]bool{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	packPath := filepath.Join(dir, "pack.toml")
	lockPath := filepath.Join(dir, "packs.lock")
	loopsDir := filepath.Join(dir, "loops")
	escDir := filepath.Join(dir, "escalation")

	hasPackFile, err := pathExists(packPath)
	if err != nil {
		return nil, err
	}
	hasLock, err := pathExists(lockPath)
	if err != nil {
		return nil, err
	}
	hasLoops, err := pathExists(loopsDir)
	if err != nil {
		return nil, err
	}
	hasEsc, err := pathExists(escDir)
	if err != nil {
		return nil, err
	}

	var (
		hasPack bool
		rawPack []byte
	)
	if hasPackFile {
		rawPack, err = os.ReadFile(packPath)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.ToSlash(packPath), err)
		}
		hasPack, err = hasPackTable(packPath, rawPack)
		if err != nil {
			return nil, err
		}
	}

	// Zero-config repository: resolve cleanly to the embedded default pack.
	if !hasPack && !hasLock && !hasLoops && !hasEsc {
		return compileBuiltinDefault(cfg)
	}

	var (
		manifestFile = filepath.ToSlash(packPath)
		manifest     PackManifest
		lockFile     = filepath.ToSlash(lockPath)
		lock         *PackLock
	)

	if hasPack {
		if err := DecodeStrictTOML(manifestFile, rawPack, &manifest); err != nil {
			return nil, err
		}
	} else {
		manifestFile = filepath.ToSlash(filepath.Join(dir, "pack.toml")) + " (implicit)"
		manifest = PackManifest{
			Pack: PackMeta{
				Name:   filepath.Base(filepath.Clean(dir)),
				Schema: 1,
			},
		}
		if !slugPattern.MatchString(manifest.Pack.Name) {
			manifest.Pack.Name = "repo-policy"
		}
	}

	if hasLock {
		raw, err := os.ReadFile(lockPath)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", lockFile, err)
		}
		var parsed PackLock
		if err := DecodeStrictTOML(lockFile, raw, &parsed); err != nil {
			return nil, err
		}
		lock = &parsed
	}

	for _, v := range cfg.packValidators {
		if err := v.ValidatePack(PackValidationContext{
			ManifestFile: manifestFile,
			Manifest:     manifest,
			LockFile:     lockFile,
			Lock:         lock,
			HasLock:      hasLock,
		}); err != nil {
			return nil, err
		}
	}

	var (
		loadedLoops []LoadedLoop
		loadedEscs  []LoadedEscalation
		edges       = []PackEdge{}
		nodes       = []PackNode{{
			Name:        manifest.Pack.Name,
			Schema:      manifest.Pack.Schema,
			Origin:      "repository",
			Source:      filepath.ToSlash(dir),
			Description: manifest.Pack.Description,
		}}
	)

	// Resolve declared imports deterministically.
	bindings := make([]string, 0, len(manifest.Imports))
	for b := range manifest.Imports {
		bindings = append(bindings, b)
	}
	sort.Strings(bindings)

	for _, binding := range bindings {
		imp := manifest.Imports[binding]
		edge := PackEdge{
			Binding: binding,
			Source:  imp.Source,
			Version: imp.Version,
		}
		if lock != nil {
			for _, le := range lock.Entries {
				if le.Binding == binding {
					edge.ResolvedSHA = le.ResolvedSHA
					break
				}
			}
		}
		edges = append(edges, edge)

		if strings.HasPrefix(imp.Source, BuiltinScheme) {
			sub, err := fs.Sub(builtinDefaultFS, "builtin/default")
			if err != nil {
				return nil, err
			}
			bMan, bLoops, bEscs, err := loadPackFromFS(sub, imp.Source, binding)
			if err != nil {
				return nil, err
			}
			if strings.TrimPrefix(imp.Source, BuiltinScheme) != bMan.Pack.Name {
				return nil, fmt.Errorf("%s: unknown builtin pack %q", manifestFile, imp.Source)
			}
			nodes = append(nodes, PackNode{
				Name:        bMan.Pack.Name,
				Schema:      bMan.Pack.Schema,
				Origin:      "builtin",
				Source:      imp.Source,
				Description: bMan.Pack.Description,
			})
			loadedLoops = append(loadedLoops, bLoops...)
			loadedEscs = append(loadedEscs, bEscs...)
		}
	}

	if hasLoops {
		lInfo, err := os.Stat(loopsDir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.ToSlash(loopsDir), err)
		}
		if !lInfo.IsDir() {
			return nil, fmt.Errorf("%s: expected a directory", filepath.ToSlash(loopsDir))
		}
		repoLoops, err := loadLoopsFromFS(os.DirFS(loopsDir), filepath.ToSlash(loopsDir), "")
		if err != nil {
			return nil, err
		}
		loadedLoops = append(loadedLoops, repoLoops...)
	}

	if hasEsc {
		eInfo, err := os.Stat(escDir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.ToSlash(escDir), err)
		}
		if !eInfo.IsDir() {
			return nil, fmt.Errorf("%s: expected a directory", filepath.ToSlash(escDir))
		}
		repoEscs, err := loadEscalationsFromFS(os.DirFS(escDir), filepath.ToSlash(escDir), "")
		if err != nil {
			return nil, err
		}
		loadedEscs = append(loadedEscs, repoEscs...)
	}

	graph := PackGraph{
		Root:    manifest.Pack.Name,
		Schema:  manifest.Pack.Schema,
		Origin:  "repository",
		Source:  filepath.ToSlash(dir),
		Imports: edges,
		Packs:   nodes,
	}

	return finalizePolicy(cfg, graph, manifest, loadedLoops, loadedEscs)
}

func compileBuiltinDefault(cfg *compileConfig) (*EffectivePolicy, error) {
	sub, err := fs.Sub(builtinDefaultFS, "builtin/default")
	if err != nil {
		return nil, err
	}
	rawPack, err := fs.ReadFile(sub, "pack.toml")
	if err != nil {
		return nil, fmt.Errorf("builtin/default/pack.toml: %w", err)
	}
	var peek PackManifest
	if err := DecodeStrictTOML("builtin/default/pack.toml", rawPack, &peek); err != nil {
		return nil, err
	}
	source := BuiltinScheme + peek.Pack.Name
	manifest, loadedLoops, loadedEscs, err := loadPackFromFS(sub, source, "")
	if err != nil {
		return nil, err
	}
	for _, v := range cfg.packValidators {
		if err := v.ValidatePack(PackValidationContext{
			ManifestFile: source + "/pack.toml",
			Manifest:     manifest,
		}); err != nil {
			return nil, err
		}
	}
	graph := PackGraph{
		Root:    manifest.Pack.Name,
		Schema:  manifest.Pack.Schema,
		Origin:  "builtin",
		Source:  source,
		Imports: []PackEdge{},
		Packs: []PackNode{{
			Name:        manifest.Pack.Name,
			Schema:      manifest.Pack.Schema,
			Origin:      "builtin",
			Source:      source,
			Description: manifest.Pack.Description,
		}},
	}
	return finalizePolicy(cfg, graph, manifest, loadedLoops, loadedEscs)
}

func finalizePolicy(
	cfg *compileConfig,
	graph PackGraph,
	manifest PackManifest,
	loadedLoops []LoadedLoop,
	loadedEscs []LoadedEscalation,
) (*EffectivePolicy, error) {
	for _, v := range cfg.loopValidators {
		if err := v.ValidateLoops(LoopsValidationContext{Loops: loadedLoops}); err != nil {
			return nil, err
		}
	}
	escalationFiles := make([]escalation.LoadedFile, 0, len(loadedEscs))
	for _, loaded := range loadedEscs {
		escalationFiles = append(escalationFiles, escalation.LoadedFile{
			File: loaded.File, Binding: loaded.Binding, Spec: loaded.Spec,
		})
	}
	compiledEscalation, err := escalation.CompileFiles(escalationFiles, cfg.escalationOptions...)
	if err != nil {
		return nil, err
	}
	for _, v := range cfg.escalationValidators {
		if err := v.ValidateEscalation(EscalationValidationContext{Escalations: loadedEscs}); err != nil {
			return nil, err
		}
	}

	// Build deterministic compiled loops.
	compiledLoops := make([]CompiledLoop, 0, len(loadedLoops))
	loopIndex := map[string]int{}
	for _, ll := range loadedLoops {
		id := ll.Spec.Workflow
		if ll.Binding != "" {
			id = ll.Binding + "." + ll.Spec.Workflow
		}
		steps := make([]CompiledStep, 0, len(ll.Spec.Steps))
		for _, st := range ll.Spec.Steps {
			timeout := st.CheckTimeout
			if timeout == "" && manifest.Defaults.CheckTimeout != "" {
				timeout = manifest.Defaults.CheckTimeout
			}
			var children []string
			if len(st.Children) > 0 {
				children = append([]string{}, st.Children...)
			}
			steps = append(steps, CompiledStep{
				ID:              st.ID,
				Kind:            st.Kind,
				Seat:            st.Seat,
				Access:          st.Access,
				Condition:       st.Condition,
				DescriptionFile: st.DescriptionFile,
				Children:        children,
				OnFindings:      st.OnFindings,
				OnStall:         st.OnStall,
				CheckTimeout:    timeout,
			})
		}
		loopIndex[id] = len(compiledLoops)
		compiledLoops = append(compiledLoops, CompiledLoop{
			ID:       id,
			Binding:  ll.Binding,
			Workflow: ll.Spec.Workflow,
			Version:  ll.Spec.Version,
			Extends:  ll.Spec.Extends,
			Source:   ll.File,
			Steps:    steps,
		})
	}

	// Validate and apply [[patches.loop]] targets.
	for _, patch := range manifest.Patches.Loop {
		idx, ok := loopIndex[patch.Target]
		if !ok {
			return nil, fmt.Errorf("patches.loop: target %q not found", patch.Target)
		}
		if patch.Seat != "" {
			for i := range compiledLoops[idx].Steps {
				if compiledLoops[idx].Steps[i].Kind == "agent" {
					compiledLoops[idx].Steps[i].Seat = patch.Seat
				}
			}
		}
		if patch.CheckTimeout != "" {
			for i := range compiledLoops[idx].Steps {
				compiledLoops[idx].Steps[i].CheckTimeout = patch.CheckTimeout
			}
		}
	}

	sort.Slice(compiledLoops, func(i, j int) bool {
		return compiledLoops[i].ID < compiledLoops[j].ID
	})

	// Build deterministic escalation handlers from the authoritative compiler.
	handlers := make([]EscalationHandler, 0, len(compiledEscalation.Holds))
	for _, h := range compiledEscalation.Holds {
		handlers = append(handlers, EscalationHandler{
			ID:          h.ID,
			Domain:      h.Domain,
			Binding:     h.Binding,
			MatchPrefix: h.MatchPrefix,
			Class:       h.Class,
			Where:       h.Where,
			Mover:       h.Mover,
			HandlerKind: string(h.HandlerKind),
			HandlerID:   h.HandlerID,
			SMState:     h.SMState,
			Timeout:     h.Timeout,
			OnTimeout:   h.OnTimeout,
			Source:      h.Source,
		})
	}
	sort.Slice(handlers, func(i, j int) bool {
		if handlers[i].ID != handlers[j].ID {
			return handlers[i].ID < handlers[j].ID
		}
		return handlers[i].Source < handlers[j].Source
	})

	// Preserve compiler-produced state/handler checks, then run optional custom hooks.
	smChecks := make([]StateMachineCheck, 0, len(compiledEscalation.StateMachineChecks))
	for _, check := range compiledEscalation.StateMachineChecks {
		smChecks = append(smChecks, StateMachineCheck{
			Target: check.Target, SMState: check.SMState, Handler: check.Handler, Status: check.Status,
		})
	}
	for _, ch := range cfg.smCheckers {
		res, err := ch.CheckStateMachine(StateMachineCheckContext{
			Handlers:           handlers,
			KnownSMStates:      cfg.knownSMStates,
			RegisteredHandlers: cfg.registeredHandlers,
		})
		if err != nil {
			return nil, err
		}
		smChecks = append(smChecks, res...)
	}
	sort.Slice(smChecks, func(i, j int) bool {
		if smChecks[i].Target != smChecks[j].Target {
			return smChecks[i].Target < smChecks[j].Target
		}
		if smChecks[i].SMState != smChecks[j].SMState {
			return smChecks[i].SMState < smChecks[j].SMState
		}
		return smChecks[i].Handler < smChecks[j].Handler
	})

	sort.Slice(graph.Packs, func(i, j int) bool {
		if graph.Packs[i].Name != graph.Packs[j].Name {
			return graph.Packs[i].Name < graph.Packs[j].Name
		}
		return graph.Packs[i].Source < graph.Packs[j].Source
	})
	sort.Slice(graph.Imports, func(i, j int) bool {
		return graph.Imports[i].Binding < graph.Imports[j].Binding
	})

	return &EffectivePolicy{
		snapshot: Snapshot{
			RecordVersion:      RecordVersion,
			PackGraph:          graph,
			Loops:              compiledLoops,
			EscalationHandlers: handlers,
			StateMachineChecks: smChecks,
		},
	}, nil
}

func loadPackFromFS(fsys fs.FS, baseLabel, binding string) (PackManifest, []LoadedLoop, []LoadedEscalation, error) {
	rawPack, err := fs.ReadFile(fsys, "pack.toml")
	if err != nil {
		return PackManifest{}, nil, nil, fmt.Errorf("%s/pack.toml: %w", baseLabel, err)
	}
	var manifest PackManifest
	if err := DecodeStrictTOML(baseLabel+"/pack.toml", rawPack, &manifest); err != nil {
		return PackManifest{}, nil, nil, err
	}

	var loops []LoadedLoop
	if sub, err := fs.Sub(fsys, "loops"); err == nil {
		if _, statErr := fs.Stat(fsys, "loops"); statErr == nil {
			loops, err = loadLoopsFromFS(sub, baseLabel+"/loops", binding)
			if err != nil {
				return PackManifest{}, nil, nil, err
			}
		}
	}

	var escs []LoadedEscalation
	if sub, err := fs.Sub(fsys, "escalation"); err == nil {
		if _, statErr := fs.Stat(fsys, "escalation"); statErr == nil {
			escs, err = loadEscalationsFromFS(sub, baseLabel+"/escalation", binding)
			if err != nil {
				return PackManifest{}, nil, nil, err
			}
		}
	}

	return manifest, loops, escs, nil
}

func loadLoopsFromFS(fsys fs.FS, dirLabel, binding string) ([]LoadedLoop, error) {
	files, err := sortedTOMLFiles(fsys)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dirLabel, err)
	}
	out := make([]LoadedLoop, 0, len(files))
	for _, name := range files {
		fileLabel := dirLabel + "/" + name
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", fileLabel, err)
		}
		var spec LoopSpec
		if err := DecodeStrictTOML(fileLabel, raw, &spec); err != nil {
			return nil, err
		}
		out = append(out, LoadedLoop{
			File:    fileLabel,
			Binding: binding,
			Spec:    spec,
		})
	}
	return out, nil
}

func loadEscalationsFromFS(fsys fs.FS, dirLabel, binding string) ([]LoadedEscalation, error) {
	files, err := sortedTOMLFiles(fsys)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dirLabel, err)
	}
	out := make([]LoadedEscalation, 0, len(files))
	for _, name := range files {
		fileLabel := dirLabel + "/" + name
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", fileLabel, err)
		}
		var spec EscalationSpec
		if err := DecodeStrictTOML(fileLabel, raw, &spec); err != nil {
			return nil, err
		}
		out = append(out, LoadedEscalation{
			File:    fileLabel,
			Binding: binding,
			Spec:    spec,
		})
	}
	return out, nil
}

func sortedTOMLFiles(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".toml") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func pathExists(p string) (bool, error) {
	_, err := os.Stat(p)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("%s: %w", filepath.ToSlash(p), err)
}

func cloneSnapshot(s Snapshot) Snapshot {
	out := Snapshot{
		RecordVersion: s.RecordVersion,
		PackGraph: PackGraph{
			Root:    s.PackGraph.Root,
			Schema:  s.PackGraph.Schema,
			Origin:  s.PackGraph.Origin,
			Source:  s.PackGraph.Source,
			Imports: append([]PackEdge{}, s.PackGraph.Imports...),
			Packs:   append([]PackNode{}, s.PackGraph.Packs...),
		},
		Loops:              make([]CompiledLoop, len(s.Loops)),
		EscalationHandlers: append([]EscalationHandler{}, s.EscalationHandlers...),
		StateMachineChecks: append([]StateMachineCheck{}, s.StateMachineChecks...),
	}
	for i, l := range s.Loops {
		cl := l
		cl.Steps = make([]CompiledStep, len(l.Steps))
		for j, st := range l.Steps {
			cst := st
			if st.Children != nil {
				cst.Children = append([]string{}, st.Children...)
			}
			cl.Steps[j] = cst
		}
		out.Loops[i] = cl
	}
	return out
}
