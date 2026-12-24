package workflow

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	varNameShape = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	varRefShape  = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
)

// resolveVars validates [vars.<name>] declarations against supplied values and
// returns the resolved variable values plus the declarations for the IR.
func resolveVars(decl map[string]tomlVar, supplied map[string]string, source string) (map[string]string, map[string]VarSpec, error) {
	names := make([]string, 0, len(decl))
	for name := range decl {
		names = append(names, name)
	}
	sort.Strings(names)
	resolved := map[string]string{}
	specs := map[string]VarSpec{}
	for _, name := range names {
		if !varNameShape.MatchString(name) {
			return nil, nil, fmt.Errorf("workflow-var: %s: invalid var name %q", source, name)
		}
		v := decl[name]
		if v.Required && v.Default != nil {
			return nil, nil, fmt.Errorf("workflow-var: %s: var %q cannot be both required and have a default", source, name)
		}
		def, hasDef, err := formatScalarDefault(v.Default)
		if err != nil {
			return nil, nil, fmt.Errorf("workflow-var: %s: var %q: %w", source, name, err)
		}
		specs[name] = VarSpec{Default: def, HasDefault: hasDef, Required: v.Required, Pattern: v.Pattern}
		value, have := supplied[name]
		if !have {
			if v.Required {
				return nil, nil, fmt.Errorf("workflow-var-missing: %s: required var %q is not set", source, name)
			}
			if !hasDef {
				continue
			}
			value = def
		}
		if v.Pattern != "" {
			re, err := regexp.Compile("^(?:" + v.Pattern + ")$")
			if err != nil {
				return nil, nil, fmt.Errorf("workflow-var: %s: var %q pattern: %w", source, name, err)
			}
			if !re.MatchString(value) {
				return nil, nil, fmt.Errorf("workflow-var-pattern: %s: var %q value %q does not match %q", source, name, value, v.Pattern)
			}
		}
		resolved[name] = value
	}
	for name := range supplied {
		if _, ok := decl[name]; !ok {
			return nil, nil, fmt.Errorf("workflow-var: %s: undeclared var %q", source, name)
		}
	}
	return resolved, specs, nil
}

// substituteVars replaces {{var}} references; an unresolved reference is an error.
func substituteVars(s string, vars map[string]string, source string) (string, error) {
	var firstErr error
	out := varRefShape.ReplaceAllStringFunc(s, func(m string) string {
		name := varRefShape.FindStringSubmatch(m)[1]
		v, ok := vars[name]
		if !ok {
			if firstErr == nil {
				firstErr = fmt.Errorf("workflow-var-unresolved: %s: unresolved {{%s}}", source, name)
			}
			return m
		}
		return v
	})
	if firstErr != nil {
		return "", firstErr
	}
	return out, nil
}

// parseTOMLIntWithVars reads an integer knob. A string value may carry a {{var}}
// reference, which is substituted before the base-10 parse.
func parseTOMLIntWithVars(raw any, field string, vars map[string]string, source string) (int, error) {
	switch v := raw.(type) {
	case int64:
		return int(v), nil
	case int:
		return v, nil
	case string:
		sub, err := substituteVars(v, vars, source)
		if err != nil {
			return 0, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(sub))
		if err != nil {
			return 0, fmt.Errorf("%s: expected integer, got %q", field, sub)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("%s: expected integer, got %T", field, raw)
	}
}

// substituteStep substitutes {{var}} into every text and duration field of a step.
// It deliberately leaves Condition raw: pruneConditions substitutes it, so a
// variable that resolves to "" is falsy rather than indistinguishable from an
// omitted condition.
func substituteStep(s tomlStep, vars map[string]string, source string) (tomlStep, error) {
	var err error
	sub := func(p *string) {
		if err != nil || *p == "" {
			return
		}
		*p, err = substituteVars(*p, vars, source)
	}
	subList := func(list []string) []string {
		out := make([]string, len(list))
		for i, item := range list {
			if err != nil {
				return list
			}
			out[i], err = substituteVars(item, vars, source)
		}
		return out
	}
	sub(&s.Title)
	sub(&s.Description)
	sub(&s.Prompt)
	sub(&s.DescriptionFile)
	sub(&s.CheckTimeout)
	if s.Argv != nil {
		s.Argv = subList(s.Argv)
	}
	if s.InfraBackoff != nil {
		s.InfraBackoff = subList(s.InfraBackoff)
	}
	if err != nil {
		return tomlStep{}, err
	}
	if s.Check != nil {
		c := *s.Check
		if c.Argv != nil {
			c.Argv = subList(c.Argv)
		}
		if c.InfraBackoff != nil {
			c.InfraBackoff = subList(c.InfraBackoff)
		}
		sub(&c.Timeout)
		sub(&c.Prompt)
		sub(&c.DescriptionFile)
		if err != nil {
			return tomlStep{}, err
		}
		s.Check = &c
	}
	return s, nil
}

// resolveDefaults applies [defaults] over the built-in defaults and validates them.
// Retry-count knobs are rejected earlier by decodeTOML, so they are never read here.
func resolveDefaults(d *tomlDefaults, vars map[string]string, inlineOverride int, source string) (Defaults, error) {
	defs := defaultDefaults()
	if d != nil {
		if d.CheckTimeout != "" {
			raw, err := substituteVars(d.CheckTimeout, vars, source)
			if err != nil {
				return Defaults{}, err
			}
			dur, err := time.ParseDuration(raw)
			if err != nil || dur <= 0 {
				return Defaults{}, fmt.Errorf("workflow-defaults: %s: check_timeout must be a duration > 0s, got %q", source, raw)
			}
			defs.CheckTimeout, defs.CheckTimeoutDuration = raw, dur
		}
		if d.InfraBackoff != nil {
			durs := make([]time.Duration, 0, len(d.InfraBackoff))
			backoff := make([]string, 0, len(d.InfraBackoff))
			for _, b := range d.InfraBackoff {
				sb, err := substituteVars(b, vars, source)
				if err != nil {
					return Defaults{}, err
				}
				dur, err := time.ParseDuration(sb)
				if err != nil || dur < 0 {
					return Defaults{}, fmt.Errorf("workflow-defaults: %s: infra_backoff entry %q is not a duration", source, sb)
				}
				backoff = append(backoff, sb)
				durs = append(durs, dur)
			}
			defs.InfraBackoff, defs.InfraBackoffDurations = backoff, durs
		}
		if d.DescriptionFileInlineLimitBytes != nil {
			v, err := parseTOMLIntWithVars(d.DescriptionFileInlineLimitBytes, "description_file_inline_limit_bytes", vars, source)
			if err != nil {
				return Defaults{}, fmt.Errorf("workflow-defaults: %s: %w", source, err)
			}
			if v <= 0 {
				return Defaults{}, fmt.Errorf("workflow-defaults: %s: description_file_inline_limit_bytes must be > 0", source)
			}
			defs.DescriptionFileInlineLimitBytes = v
		}
	}
	if inlineOverride > 0 {
		defs.DescriptionFileInlineLimitBytes = inlineOverride
	}
	return defs, nil
}

func conditionTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "false", "0", "no", "off":
		return false
	}
	return true
}

// conditionSides substitutes variables into each side of a comparison and unquotes
// the result. Substitution happens after the split, never before it.
func conditionSides(left, right string, vars map[string]string, source string) (string, string, error) {
	l, err := substituteVars(left, vars, source)
	if err != nil {
		return "", "", err
	}
	r, err := substituteVars(right, vars, source)
	if err != nil {
		return "", "", err
	}
	return unquoteCondition(l), unquoteCondition(r), nil
}

func unquoteCondition(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		if u, err := strconv.Unquote(v); err == nil {
			return u
		}
		return v[1 : len(v)-1]
	}
	return v
}

// evalCondition evaluates a raw condition. Supported forms: "X", "!X", "A == B",
// "A != B", where {{var}} references are substituted into each side. The raw
// expression is split before substitution, so a variable value that contains
// "==" or "!=" cannot change which comparison runs. An omitted (blank)
// condition holds; a condition that substitutes to "" is falsy.
func evalCondition(expr string, vars map[string]string, source string) (bool, error) {
	if strings.TrimSpace(expr) == "" {
		return true, nil
	}
	if i := strings.Index(expr, "!="); i >= 0 {
		l, r, err := conditionSides(expr[:i], expr[i+2:], vars, source)
		if err != nil {
			return false, err
		}
		return l != r, nil
	}
	if i := strings.Index(expr, "=="); i >= 0 {
		l, r, err := conditionSides(expr[:i], expr[i+2:], vars, source)
		if err != nil {
			return false, err
		}
		return l == r, nil
	}
	e, err := substituteVars(expr, vars, source)
	if err != nil {
		return false, err
	}
	e = strings.TrimSpace(e)
	if strings.HasPrefix(e, "!") {
		return !conditionTruthy(e[1:]), nil
	}
	return conditionTruthy(e), nil
}

// pruneConditions removes stages whose condition evaluates false, along with their
// edges, needs, children, and requires_passed references. It fails if a required
// exit node is pruned or if pruning leaves a required exit node unreachable.
func pruneConditions(stages []Stage, edges []Edge, exit *Exit, vars map[string]string, source string) ([]Stage, []Edge, error) {
	excluded := map[string]bool{}
	for _, s := range stages {
		ok, err := evalCondition(s.Condition, vars, source)
		if err != nil {
			return nil, nil, fmt.Errorf("workflow-condition: %s: step %q: %w", source, s.ID, err)
		}
		if !ok {
			excluded[s.ID] = true
		}
	}
	if len(excluded) == 0 {
		return stages, edges, nil
	}
	if exit != nil {
		for _, id := range exit.RequiresNodes {
			if excluded[id] {
				return nil, nil, fmt.Errorf("workflow-condition-exit: %s: condition prunes required exit node %q", source, id)
			}
		}
		if exit.EvaluatorSlot != "" && excluded[exit.EvaluatorSlot] {
			return nil, nil, fmt.Errorf("workflow-condition-exit: %s: condition prunes evaluator_slot %q", source, exit.EvaluatorSlot)
		}
	}
	preIndegree := map[string]int{}
	for _, e := range edges {
		preIndegree[e.To]++
	}
	kept := make([]Stage, 0, len(stages))
	for _, s := range stages {
		if excluded[s.ID] {
			continue
		}
		s.Needs = filterOut(s.Needs, excluded)
		s.Children = filterOut(s.Children, excluded)
		kept = append(kept, s)
	}
	keptEdges := make([]Edge, 0, len(edges))
	for _, e := range edges {
		if excluded[e.From] || excluded[e.To] {
			continue
		}
		e.RequiresPassed = filterOut(e.RequiresPassed, excluded)
		keptEdges = append(keptEdges, e)
	}
	if exit != nil {
		if err := checkExitStillConnected(kept, keptEdges, preIndegree, exit, source); err != nil {
			return nil, nil, err
		}
	}
	return kept, keptEdges, nil
}

// filterOut returns a fresh slice without the excluded IDs; it never aliases the input.
func filterOut(list []string, excluded map[string]bool) []string {
	if list == nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, id := range list {
		if !excluded[id] {
			out = append(out, id)
		}
	}
	return out
}

// checkExitStillConnected fails when a required exit stage that had upstream
// stages before pruning can no longer be reached from a surviving entry stage.
func checkExitStillConnected(kept []Stage, edges []Edge, preIndegree map[string]int, exit *Exit, source string) error {
	next := map[string][]string{}
	for _, e := range edges {
		next[e.From] = append(next[e.From], e.To)
	}
	reached := map[string]bool{}
	var queue []string
	for _, s := range kept {
		if preIndegree[s.ID] == 0 {
			reached[s.ID] = true
			queue = append(queue, s.ID)
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, to := range next[id] {
			if !reached[to] {
				reached[to] = true
				queue = append(queue, to)
			}
		}
	}
	for _, r := range exit.RequiresNodes {
		if !reached[r] {
			return fmt.Errorf("workflow-condition-exit: %s: pruning disconnects required exit stage %q", source, r)
		}
	}
	return nil
}

// validateTOMLStages checks check_group shape, declared scopes, and role values.
func validateTOMLStages(stages []Stage, scopes map[string]Scope, source string) error {
	ids := map[string]bool{}
	for _, s := range stages {
		ids[s.ID] = true
	}
	for _, s := range stages {
		if s.Role != "" && s.Role != "teardown" {
			return fmt.Errorf("workflow-role: %s: step %q role %q is not supported", source, s.ID, s.Role)
		}
		if s.Scope != "" {
			if _, ok := scopes[s.Scope]; !ok {
				return fmt.Errorf("workflow-scope: %s: step %q references undeclared scope %q", source, s.ID, s.Scope)
			}
		}
		if s.Kind != "check_group" {
			continue
		}
		if len(s.Children) == 0 {
			return fmt.Errorf("workflow-check-group: %s: check_group %q needs non-empty children", source, s.ID)
		}
		if len(s.RepairActorOrder) == 0 {
			return fmt.Errorf("workflow-check-group: %s: check_group %q needs non-empty repair_actor_order", source, s.ID)
		}
		for _, c := range s.Children {
			if !ids[c] {
				return fmt.Errorf("workflow-check-group: %s: check_group %q child %q is not a declared step", source, s.ID, c)
			}
		}
	}
	return nil
}
