// Package definition reads the vocabulary and rules for one use of tillr.
// It also reads a store's declaration. It does not execute hooks or check prerequisites.
package definition

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// legacyGitLandingName is the retired charter name. A store declaring it is aliased to
// git-lean when it is read; nothing else names it.
const legacyGitLandingName = "git-landing"

var kindNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// These are the closed prerequisite vocabulary. A definition selects checks;
// this package validates their names but does not perform them.
const (
	PrerequisiteFence           = "fence"
	PrerequisiteDesignDocument  = "design-document"
	PrerequisiteDesignQuestions = "design-questions"
	PrerequisiteOwnerClean      = "owner-clean"
)

// Closed set of intake_source values recording which door created an item (D-IN2, §4).
const (
	IntakeSourceSyncDesign  = "sync-design"
	IntakeSourceSyncPlan    = "sync-plan"
	IntakeSourceSyncBlock   = "sync-block"
	IntakeSourceIdea        = "idea"
	IntakeSourceComment     = "comment"
	IntakeSourceRequest     = "request"
	IntakeSourceDocTriage   = "doc-triage"
	IntakeSourceSplit       = "split"
	IntakeSourceGenerated   = "generated"
	IntakeSourceApply       = "apply"
	IntakeSourceAlertTriage = "alert-triage"
)

var validIntakeSources = map[string]bool{
	IntakeSourceSyncDesign:  true,
	IntakeSourceSyncPlan:    true,
	IntakeSourceSyncBlock:   true,
	IntakeSourceIdea:        true,
	IntakeSourceComment:     true,
	IntakeSourceRequest:     true,
	IntakeSourceDocTriage:   true,
	IntakeSourceSplit:       true,
	IntakeSourceGenerated:   true,
	IntakeSourceApply:       true,
	IntakeSourceAlertTriage: true,
}

// AllIntakeSources returns the closed set of intake_source values in canonical order.
func AllIntakeSources() []string {
	return []string{
		IntakeSourceSyncDesign,
		IntakeSourceSyncPlan,
		IntakeSourceSyncBlock,
		IntakeSourceIdea,
		IntakeSourceComment,
		IntakeSourceRequest,
		IntakeSourceDocTriage,
		IntakeSourceSplit,
		IntakeSourceGenerated,
		IntakeSourceApply,
		IntakeSourceAlertTriage,
	}
}

// ValidIntakeSource reports whether source is one of the closed intake_source values.
func ValidIntakeSource(source string) bool {
	return validIntakeSources[source]
}

// Lifecycle declares one state vocabulary, its role states, finished states,
// and allowed transitions, plus optional per-kind dispatch and candidate-check settings.
type Lifecycle struct {
	States      []string     `json:"states"`
	Ready       string       `json:"ready"`
	Blocked     string       `json:"blocked"`
	Closed      string       `json:"closed"`
	Finished    []string     `json:"finished"`
	Transitions []Transition `json:"transitions"`
	// DecisionMoves lists unfinished-state transitions whose --reason and --by are stored.
	DecisionMoves           []Transition       `json:"decision_moves,omitempty"`
	DefaultSeat             string             `json:"default_seat,omitempty"`
	DefaultWorkflow         string             `json:"default_workflow,omitempty"`
	Express                 bool               `json:"express,omitempty"`
	CandidateCheck          []string           `json:"candidate_check,omitempty"`
	AllowsResolvedElsewhere bool               `json:"allows_resolved_elsewhere,omitempty"`
	DefaultCriteria         []DefaultCriterion `json:"default_criteria,omitempty"`
}

// HasState reports whether the lifecycle declares the state.
func (lc Lifecycle) HasState(state string) bool { return slices.Contains(lc.States, state) }

// IsFinished reports whether the state finishes the work under this lifecycle.
func (lc Lifecycle) IsFinished(state string) bool { return slices.Contains(lc.Finished, state) }

// Allows reports whether the lifecycle lists the move. Same-state writes are not moves.
func (lc Lifecycle) Allows(from, to string) bool {
	return slices.Contains(lc.Transitions, Transition{From: from, To: to})
}

// IsDecisionMove reports whether the lifecycle stores a move's --reason and --by.
func (lc Lifecycle) IsDecisionMove(from, to string) bool {
	return slices.Contains(lc.DecisionMoves, Transition{From: from, To: to})
}

func (lc Lifecycle) isEmpty() bool {
	return len(lc.States) == 0 && lc.Ready == "" && lc.Blocked == "" && lc.Closed == "" && len(lc.Finished) == 0 && len(lc.Transitions) == 0 && len(lc.DecisionMoves) == 0
}

func (lc Lifecycle) validate(prefix string) error {
	if len(lc.States) == 0 {
		return fmt.Errorf("%sstates: must declare at least one state", prefix)
	}
	states := make(map[string]bool, len(lc.States))
	for _, state := range lc.States {
		if strings.TrimSpace(state) == "" {
			return fmt.Errorf("%sstates: empty state name", prefix)
		}
		if states[state] {
			return fmt.Errorf("%sstates: state %q is named twice", prefix, state)
		}
		states[state] = true
	}
	for _, role := range []struct{ key, state string }{{"ready", lc.Ready}, {"blocked", lc.Blocked}, {"closed", lc.Closed}} {
		if !states[role.state] {
			return fmt.Errorf("%s%s: undeclared state %q", prefix, role.key, role.state)
		}
	}
	for _, state := range lc.Finished {
		if !states[state] {
			return fmt.Errorf("%sfinished: undeclared state %q", prefix, state)
		}
	}
	for i, move := range lc.Transitions {
		if !states[move.From] {
			return fmt.Errorf("%stransitions[%d].from: undeclared state %q", prefix, i, move.From)
		}
		if !states[move.To] {
			return fmt.Errorf("%stransitions[%d].to: undeclared state %q", prefix, i, move.To)
		}
	}
	for i, move := range lc.DecisionMoves {
		if !lc.Allows(move.From, move.To) {
			return fmt.Errorf("%sdecision_moves[%d]: %q to %q is not a listed transition", prefix, i, move.From, move.To)
		}
		if lc.IsFinished(move.From) || lc.IsFinished(move.To) {
			return fmt.Errorf("%sdecision_moves[%d]: %q to %q touches a finished state; finished moves already store their receipt", prefix, i, move.From, move.To)
		}
	}
	return nil
}

// Definition is the version 1 JSON contract. Optional fields retain their Go
// zero values, except retention, which Read defaults to keep.
type Definition struct {
	Name            string               `json:"definition"`
	Version         int                  `json:"version"`
	States          []string             `json:"states"`
	Ready           string               `json:"ready"`
	Blocked         string               `json:"blocked"`
	Closed          string               `json:"closed"`
	Finished        []string             `json:"finished"`
	Transitions     []Transition         `json:"transitions"`
	DecisionMoves   []Transition         `json:"decision_moves,omitempty"`
	Kinds           map[string]Lifecycle `json:"kinds,omitempty"`
	DefaultKind     string               `json:"default_kind,omitempty"`
	Prerequisites   []string             `json:"prerequisites"`
	Completes       string               `json:"completes"`
	Retention       string               `json:"retention"`
	BriefTemplate   string               `json:"brief_template"`
	DefaultCriteria []DefaultCriterion   `json:"default_criteria,omitempty"`
	// DocumentPaths are repository-relative glob patterns for prose a person
	// reads and no program builds or runs. A landing whose every changed path
	// matches one is a documents-only landing.
	DocumentPaths       []string             `json:"document_paths,omitempty"`
	IntakeSources       []string             `json:"intake_sources,omitempty"`
	GraphPolicyFixtures []GraphPolicyFixture `json:"graph_policy_fixtures,omitempty"`
	Hooks               *Hooks               `json:"hooks"`
	Observability       *Observability       `json:"observability,omitempty"`
	GraphPolicy         *GraphPolicy         `json:"graph_policy,omitempty"`
}

// GraphPolicyFixture checks a foreign policy against an exact request and response.
type GraphPolicyFixture struct {
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
	Want  json.RawMessage `json:"want"`
}

// GraphPolicy is the charter's optional policy for reshaping a running
// workflow graph and bounding its size. It never relaxes the core invariants:
// a started node is never altered, a proposer never replaces itself, and the
// downstream input/output shape is always checked.
type GraphPolicy struct {
	// AllowDownstreamInsert lets a running stage's graph proposal insert one
	// tracked stage or sub-workflow immediately downstream of itself.
	AllowDownstreamInsert bool `json:"allow_downstream_insert,omitempty"`
	// AllowAppendAfterFinished lets stages be appended when a finished item is
	// reopened. Valid only when a finished state can move back to ready.
	AllowAppendAfterFinished bool `json:"allow_append_after_finished,omitempty"`
	// MaxExpandedNodes bounds an item's expanded workflow; 0 is unlimited.
	MaxExpandedNodes int `json:"max_expanded_nodes,omitempty"`
}

// hasReopenTransition reports whether any lifecycle declares a move from a
// finished state back to its ready state.
func (d Definition) hasReopenTransition() bool {
	lifecycles := []Lifecycle{d.topLifecycle()}
	for _, k := range d.sortedKindNames() {
		if lc, ok := d.LifecycleFor(k); ok {
			lifecycles = append(lifecycles, lc)
		}
	}
	for _, lc := range lifecycles {
		for _, tr := range lc.Transitions {
			if lc.IsFinished(tr.From) && tr.To == lc.Ready {
				return true
			}
		}
	}
	return false
}

// DefaultCriterion is a criterion declared by a charter to apply to items
// applied without their own criteria.
type DefaultCriterion struct {
	CriterionID string `json:"criterion_id"`
	Text        string `json:"text"`
	ClaimClass  string `json:"claim_class,omitempty"`
}

func (d Definition) topLifecycle() Lifecycle {
	return Lifecycle{
		States:        d.States,
		Ready:         d.Ready,
		Blocked:       d.Blocked,
		Closed:        d.Closed,
		Finished:      d.Finished,
		Transitions:   d.Transitions,
		DecisionMoves: d.DecisionMoves,
	}
}

func (d Definition) sortedKindNames() []string {
	names := make([]string, 0, len(d.Kinds))
	for k := range d.Kinds {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// LifecycleFor returns the effective lifecycle for kind. When no kinds are
// declared, only kind == "" resolves to the top-level lifecycle. When kinds
// are declared, kind == "" resolves via DefaultKind if set.
func (d Definition) LifecycleFor(kind string) (Lifecycle, bool) {
	if len(d.Kinds) == 0 {
		if kind != "" {
			return Lifecycle{}, false
		}
		return d.topLifecycle(), true
	}
	if kind == "" {
		if d.DefaultKind == "" {
			return Lifecycle{}, false
		}
		kind = d.DefaultKind
	}
	lc, ok := d.Kinds[kind]
	if !ok {
		return Lifecycle{}, false
	}
	if len(lc.States) == 0 {
		top := d.topLifecycle()
		top.DefaultSeat = lc.DefaultSeat
		top.DefaultWorkflow = lc.DefaultWorkflow
		top.Express = lc.Express
		top.CandidateCheck = slices.Clone(lc.CandidateCheck)
		top.AllowsResolvedElsewhere = lc.AllowsResolvedElsewhere
		top.DefaultCriteria = slices.Clone(lc.DefaultCriteria)
		return top, true
	}
	return lc, true
}

// DefaultCriteriaFor returns the effective default criteria for kind: the kind's
// own default_criteria when declared and non-empty, otherwise the top-level
// default_criteria.
func (d Definition) DefaultCriteriaFor(kind string) []DefaultCriterion {
	if lc, ok := d.LifecycleFor(kind); ok && len(lc.DefaultCriteria) > 0 {
		return lc.DefaultCriteria
	}
	return d.DefaultCriteria
}

// AllStates returns the union of all declared states across kinds (or top-level States).
func (d Definition) AllStates() []string {
	if len(d.Kinds) == 0 {
		return slices.Clone(d.States)
	}
	var out []string
	seen := make(map[string]bool)
	for _, k := range d.sortedKindNames() {
		lc, _ := d.LifecycleFor(k)
		for _, s := range lc.States {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// AllFinished returns the union of all finished states across kinds (or top-level Finished).
func (d Definition) AllFinished() []string {
	if len(d.Kinds) == 0 {
		return slices.Clone(d.Finished)
	}
	var out []string
	seen := make(map[string]bool)
	for _, k := range d.sortedKindNames() {
		lc, _ := d.LifecycleFor(k)
		for _, s := range lc.Finished {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// HasState reports whether the definition declares the state.
func (d Definition) HasState(state string) bool {
	if len(d.Kinds) == 0 {
		return slices.Contains(d.States, state)
	}
	return slices.Contains(d.AllStates(), state)
}

// IsFinished reports whether the state finishes the work under this definition.
func (d Definition) IsFinished(state string) bool {
	if len(d.Kinds) == 0 {
		return slices.Contains(d.Finished, state)
	}
	return slices.Contains(d.AllFinished(), state)
}

// Allows reports whether the definition lists the move. Same-state writes are not moves.
func (d Definition) Allows(from, to string) bool {
	if len(d.Kinds) == 0 {
		return slices.Contains(d.Transitions, Transition{From: from, To: to})
	}
	for _, k := range d.sortedKindNames() {
		if lc, ok := d.LifecycleFor(k); ok && lc.Allows(from, to) {
			return true
		}
	}
	return false
}

// AllowsIntakeSource reports whether the charter accepts items created through
// the named door. An omitted or empty intake_sources list accepts all values.
func (d Definition) AllowsIntakeSource(source string) bool {
	if len(d.IntakeSources) == 0 {
		return true
	}
	return slices.Contains(d.IntakeSources, source)
}

// Transition is one allowed state move. Finished states may have outgoing moves.
type Transition struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Hooks names one program's argument vector and the hook names it answers.
// Argv is passed directly to a process, never interpreted as shell syntax.
type Hooks struct {
	Argv  []string `json:"argv"`
	Names []string `json:"names"`
}

// Observability names optional charter-level watch bindings.
type Observability struct {
	ProgressEvent string `json:"progress_event,omitempty"`
	RulePack      string `json:"rule_pack,omitempty"`
}

// Load reads and validates a definition file. It does not consult a store.
func Load(path string) (Definition, error) {
	file, err := os.Open(path)
	if err != nil {
		return Definition{}, fmt.Errorf("definition file %q: %w", path, err)
	}
	defer file.Close()
	return Read(file)
}

// Read accepts exactly one JSON object, rejects unknown keys at every level,
// applies defaults, and validates its vocabulary. No partial value escapes on error.
func Read(r io.Reader) (Definition, error) {
	d := Definition{Retention: "keep"}
	decoder := json.NewDecoder(r)
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		return Definition{}, fmt.Errorf("definition: %w", err)
	}
	// encoding/json replaces invalid UTF-8 in strings. Refuse those bytes so a
	// validated declaration can be stored and printed without changing its hash.
	if !utf8.Valid(raw) {
		return Definition{}, fmt.Errorf("definition: content must be valid UTF-8")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Definition{}, fmt.Errorf("definition: expected one JSON object")
		}
		return Definition{}, fmt.Errorf("definition: trailing data: %w", err)
	}
	if err := checkJSONKeys(raw, reflect.TypeFor[Definition](), "definition"); err != nil {
		return Definition{}, err
	}
	decoder = json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&d); err != nil {
		return Definition{}, fmt.Errorf("definition: %w", err)
	}
	var rawObs struct {
		Observability *struct {
			ProgressEvent *string `json:"progress_event"`
			RulePack      *string `json:"rule_pack"`
		} `json:"observability"`
	}
	if err := json.Unmarshal(raw, &rawObs); err != nil {
		return Definition{}, fmt.Errorf("definition: %w", err)
	}
	if rawObs.Observability != nil {
		if rawObs.Observability.ProgressEvent != nil && strings.TrimSpace(*rawObs.Observability.ProgressEvent) == "" {
			return Definition{}, fmt.Errorf("observability.progress_event: must be non-blank")
		}
		if rawObs.Observability.RulePack != nil && strings.TrimSpace(*rawObs.Observability.RulePack) == "" {
			return Definition{}, fmt.Errorf("observability.rule_pack: must be a clean relative .toml path")
		}
	}
	if err := d.Validate(); err != nil {
		return Definition{}, err
	}
	return d, nil
}

// checkJSONKeys uses the struct tags as the key vocabulary. The standard JSON
// decoder alone is insufficient: it accepts case-insensitive field spellings.
func checkJSONKeys(raw json.RawMessage, shape reflect.Type, key string) error {
	// Fixture payloads have their own closed wire schema, checked by the drain.
	if shape == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	if shape.Kind() == reflect.Pointer {
		shape = shape.Elem()
	}
	switch shape.Kind() {
	case reflect.String, reflect.Int, reflect.Bool:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s: null is not a %s", key, shape.Kind())
		}
	case reflect.Struct:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		opening, err := decoder.Token()
		if err != nil || opening != json.Delim('{') {
			return fmt.Errorf("%s: expected an object", key)
		}
		fields := make(map[string]reflect.Type, shape.NumField())
		for i := 0; i < shape.NumField(); i++ {
			field := shape.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			fields[name] = field.Type
		}
		seen := make(map[string]bool, shape.NumField())
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			name, ok := token.(string)
			if !ok {
				return fmt.Errorf("%s: expected a key", key)
			}
			if seen[name] {
				return fmt.Errorf("%s: duplicate key %q", key, name)
			}
			seen[name] = true
			field, ok := fields[name]
			if !ok {
				return fmt.Errorf("%s: unknown key %q", key, name)
			}
			var value json.RawMessage
			if err := decoder.Decode(&value); err != nil {
				return fmt.Errorf("%s.%s: %w", key, name, err)
			}
			if err := checkJSONKeys(value, field, key+"."+name); err != nil {
				return err
			}
		}
	case reflect.Map:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s: null is not a map", key)
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		opening, err := decoder.Token()
		if err != nil || opening != json.Delim('{') {
			return fmt.Errorf("%s: expected an object", key)
		}
		seen := make(map[string]bool)
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			name, ok := token.(string)
			if !ok {
				return fmt.Errorf("%s: expected a key", key)
			}
			if seen[name] {
				return fmt.Errorf("%s: duplicate key %q", key, name)
			}
			seen[name] = true
			if shape.Key().Kind() == reflect.String && key == "definition.kinds" && !kindNamePattern.MatchString(name) {
				return fmt.Errorf("%s.%s: invalid kind name %q", key, name, name)
			}
			var value json.RawMessage
			if err := decoder.Decode(&value); err != nil {
				return fmt.Errorf("%s.%s: %w", key, name, err)
			}
			if shape.Elem().Kind() == reflect.Struct && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return fmt.Errorf("%s.%s: null is not an object", key, name)
			}
			if err := checkJSONKeys(value, shape.Elem(), key+"."+name); err != nil {
				return err
			}
		}
	case reflect.Slice:
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		for i, entry := range entries {
			if err := checkJSONKeys(entry, shape.Elem(), fmt.Sprintf("%s[%d]", key, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Validate checks values and references. It permits outgoing moves from finished
// states: being finished satisfies dependencies, not necessarily permanent closure.
func (d Definition) Validate() error {
	if strings.TrimSpace(d.Name) == "" {
		return fmt.Errorf("definition: must be a non-empty name")
	}
	if d.Version != 1 {
		return fmt.Errorf("version: unsupported %d; expected 1", d.Version)
	}
	top := d.topLifecycle()
	hasTop := !top.isEmpty()
	if len(d.Kinds) == 0 {
		if d.DefaultKind != "" {
			return fmt.Errorf("default_kind: requires kinds to be declared")
		}
		if err := top.validate(""); err != nil {
			return err
		}
	} else {
		if hasTop {
			if err := top.validate(""); err != nil {
				return err
			}
		}
		kindNames := d.sortedKindNames()
		for _, k := range kindNames {
			if !kindNamePattern.MatchString(k) {
				return fmt.Errorf("kinds.%s: invalid kind name %q", k, k)
			}
			lc := d.Kinds[k]
			if len(lc.States) == 0 {
				if !lc.isEmpty() {
					return fmt.Errorf("kinds.%s: partial lifecycle inheritance is not allowed; declare states or omit all lifecycle fields to inherit top-level lifecycle", k)
				}
				if !hasTop {
					return fmt.Errorf("kinds.%s.states: must declare at least one state", k)
				}
			} else {
				if err := lc.validate("kinds." + k + "."); err != nil {
					return err
				}
			}
			if lc.DefaultSeat != "" && strings.TrimSpace(lc.DefaultSeat) != lc.DefaultSeat {
				return fmt.Errorf("kinds.%s.default_seat: must be trimmed", k)
			}
			if lc.DefaultWorkflow != "" && strings.TrimSpace(lc.DefaultWorkflow) != lc.DefaultWorkflow {
				return fmt.Errorf("kinds.%s.default_workflow: must be trimmed", k)
			}
			if lc.CandidateCheck != nil {
				if len(lc.CandidateCheck) == 0 || strings.TrimSpace(lc.CandidateCheck[0]) == "" {
					return fmt.Errorf("kinds.%s.candidate_check: must name a program", k)
				}
				if slices.Contains(strings.Split(strings.ReplaceAll(lc.CandidateCheck[0], "\\", "/"), "/"), "..") {
					return fmt.Errorf("kinds.%s.candidate_check[0]: must not contain '..' segment", k)
				}
			}
		}
		if d.DefaultKind != "" {
			if _, ok := d.Kinds[d.DefaultKind]; !ok {
				return fmt.Errorf("default_kind: unknown kind %q", d.DefaultKind)
			}
		}
		type stateRole struct {
			ready, blocked, closed, finished bool
		}
		roles := make(map[string]stateRole)
		var sharedClosed string
		checkLifecycle := func(label string, lc Lifecycle) error {
			if sharedClosed == "" {
				sharedClosed = lc.Closed
			} else if lc.Closed != sharedClosed {
				return fmt.Errorf("%s.closed: must match shared closed state %q, got %q", label, sharedClosed, lc.Closed)
			}
			for _, s := range lc.States {
				r := stateRole{
					ready:    s == lc.Ready,
					blocked:  s == lc.Blocked,
					closed:   s == lc.Closed,
					finished: lc.IsFinished(s),
				}
				if prev, seen := roles[s]; seen {
					if prev != r {
						return fmt.Errorf("%s: state %q has conflicting role across kinds", label, s)
					}
				} else {
					roles[s] = r
				}
			}
			return nil
		}
		if hasTop {
			if err := checkLifecycle("definition", top); err != nil {
				return err
			}
		}
		for _, k := range kindNames {
			lc, _ := d.LifecycleFor(k)
			if err := checkLifecycle("kinds."+k, lc); err != nil {
				return err
			}
		}
	}
	for _, prerequisite := range d.Prerequisites {
		switch prerequisite {
		case PrerequisiteFence, PrerequisiteDesignDocument, PrerequisiteDesignQuestions, PrerequisiteOwnerClean:
		default:
			return fmt.Errorf("prerequisites: unknown name %q", prerequisite)
		}
	}
	if d.Completes != "landing" && d.Completes != "hook" {
		return fmt.Errorf("completes: must be landing or hook, got %q", d.Completes)
	}
	if d.Retention != "keep" {
		return fmt.Errorf("retention: only keep is supported, got %q", d.Retention)
	}
	if err := validateDefaultCriteria("default_criteria", d.DefaultCriteria); err != nil {
		return err
	}
	for _, k := range d.sortedKindNames() {
		if err := validateDefaultCriteria("kinds."+k+".default_criteria", d.Kinds[k].DefaultCriteria); err != nil {
			return err
		}
	}
	seenPaths := map[string]bool{}
	for i, pattern := range d.DocumentPaths {
		if !validDocumentPath(pattern) {
			return fmt.Errorf("document_paths[%d]: must be a clean non-empty relative slash pattern with no leading /, .. segment, backslash or invalid glob, got %q", i, pattern)
		}
		if seenPaths[pattern] {
			return fmt.Errorf("document_paths[%d]: duplicate pattern %q", i, pattern)
		}
		seenPaths[pattern] = true
	}
	seenSources := make(map[string]bool, len(d.IntakeSources))
	for i, src := range d.IntakeSources {
		if strings.TrimSpace(src) == "" {
			return fmt.Errorf("intake_sources[%d]: must be non-blank", i)
		}
		if !ValidIntakeSource(src) {
			return fmt.Errorf("intake_sources[%d]: unknown intake_source %q", i, src)
		}
		if seenSources[src] {
			return fmt.Errorf("intake_sources[%d]: duplicate intake_source %q", i, src)
		}
		seenSources[src] = true
	}
	if d.Observability != nil {
		if d.Observability.ProgressEvent != "" {
			if strings.TrimSpace(d.Observability.ProgressEvent) == "" || strings.TrimSpace(d.Observability.ProgressEvent) != d.Observability.ProgressEvent {
				return fmt.Errorf("observability.progress_event: must be non-blank and trimmed")
			}
		}
		if d.Observability.RulePack != "" {
			if !validRulePackPath(d.Observability.RulePack) {
				return fmt.Errorf("observability.rule_pack: must be a clean relative .toml path, got %q", d.Observability.RulePack)
			}
		}
	}
	if gp := d.GraphPolicy; gp != nil {
		if gp.MaxExpandedNodes < 0 {
			return fmt.Errorf("graph_policy.max_expanded_nodes: must not be negative, got %d", gp.MaxExpandedNodes)
		}
		if gp.AllowAppendAfterFinished && !d.hasReopenTransition() {
			return fmt.Errorf("graph_policy.allow_append_after_finished: requires a transition from a finished state back to ready")
		}
	}
	hasGraphPolicy := d.Hooks != nil && slices.Contains(d.Hooks.Names, "graph-policy")
	if hasGraphPolicy && len(d.GraphPolicyFixtures) == 0 {
		return fmt.Errorf("graph-policy: graph_policy_fixtures must be nonempty")
	}
	if !hasGraphPolicy && len(d.GraphPolicyFixtures) != 0 {
		return fmt.Errorf("graph_policy_fixtures: requires graph-policy hook")
	}
	seenFixtures := map[string]bool{}
	for _, fixture := range d.GraphPolicyFixtures {
		if strings.TrimSpace(fixture.Name) == "" || seenFixtures[fixture.Name] {
			return fmt.Errorf("graph-policy: fixture name %q must be nonblank and unique", fixture.Name)
		}
		seenFixtures[fixture.Name] = true
		for label, value := range map[string]json.RawMessage{"input": fixture.Input, "want": fixture.Want} {
			if !json.Valid(value) || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return fmt.Errorf("graph-policy fixture %q: %s must be present non-null JSON", fixture.Name, label)
			}
		}
	}
	if d.Hooks == nil {
		if d.Completes == "hook" {
			return fmt.Errorf("hooks: hook completion requires a program")
		}
		return nil
	}
	if len(d.Hooks.Argv) == 0 || strings.TrimSpace(d.Hooks.Argv[0]) == "" {
		return fmt.Errorf("hooks.argv: must name a program")
	}
	if len(d.Hooks.Names) == 0 {
		return fmt.Errorf("hooks.names: must name at least one hook")
	}
	for _, name := range d.Hooks.Names {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("hooks.names: empty hook name")
		}
	}
	return nil
}

func validateDefaultCriteria(prefix string, criteria []DefaultCriterion) error {
	seenCriteria := make(map[string]bool, len(criteria))
	for i, c := range criteria {
		if strings.TrimSpace(c.CriterionID) == "" {
			return fmt.Errorf("%s[%d].criterion_id: must be non-blank", prefix, i)
		}
		if strings.TrimSpace(c.Text) == "" {
			return fmt.Errorf("%s[%d].text: must be non-blank", prefix, i)
		}
		if seenCriteria[c.CriterionID] {
			return fmt.Errorf("%s: duplicate criterion_id %q", prefix, c.CriterionID)
		}
		seenCriteria[c.CriterionID] = true
		switch c.ClaimClass {
		case "", "verification-only", "red-gate-triage", "direction", "owner-only":
		default:
			return fmt.Errorf("%s[%d].claim_class: unknown claim class %q", prefix, i, c.ClaimClass)
		}
	}
	return nil
}

func validRulePackPath(rp string) bool {
	if rp == "" || rp == ".toml" || strings.TrimSpace(rp) != rp {
		return false
	}
	if !strings.HasSuffix(rp, ".toml") || strings.HasPrefix(rp, "/") || strings.Contains(rp, "\\") {
		return false
	}
	if path.Clean(rp) != rp {
		return false
	}
	for _, seg := range strings.Split(rp, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// validDocumentPath accepts a non-blank, clean, repository-relative slash
// pattern: no leading slash, no backslash, no "." or ".." or empty segment, and
// every segment a valid path.Match glob.
func validDocumentPath(pattern string) bool {
	if strings.TrimSpace(pattern) == "" || strings.TrimSpace(pattern) != pattern || strings.HasPrefix(pattern, "/") || strings.Contains(pattern, "\\") {
		return false
	}
	for _, seg := range strings.Split(pattern, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		if _, err := path.Match(seg, ""); err != nil {
			return false
		}
	}
	return true
}

// MatchesDocumentPath reports whether the slash-separated repository-relative
// path matches any document_paths pattern. A "**" segment matches zero or more
// whole path segments; every other segment is a path.Match glob.
func (d Definition) MatchesDocumentPath(relPath string) bool {
	if relPath == "" || strings.HasPrefix(relPath, "/") {
		return false
	}
	segs := strings.Split(relPath, "/")
	for _, pattern := range d.DocumentPaths {
		if matchSegments(strings.Split(pattern, "/"), segs) {
			return true
		}
	}
	return false
}

func matchSegments(pattern, segs []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for len(pattern) > 1 && pattern[1] == "**" {
				pattern = pattern[1:]
			}
			rest := pattern[1:]
			for i := 0; i <= len(segs); i++ {
				if matchSegments(rest, segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		if ok, err := path.Match(pattern[0], segs[0]); err != nil || !ok {
			return false
		}
		pattern, segs = pattern[1:], segs[1:]
	}
	return len(segs) == 0
}
