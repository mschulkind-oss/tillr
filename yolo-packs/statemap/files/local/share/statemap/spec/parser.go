package spec

import (
	"fmt"
	"go/token"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ParseError reports a syntax error at a specific file and 1-based line number.
type ParseError struct {
	File    string
	Line    int
	Message string
}

func (e *ParseError) Error() string {
	file := e.File
	if file == "" {
		file = "<input>"
	}
	return fmt.Sprintf("%s:%d: %s", file, e.Line, e.Message)
}

// ParseFile reads and parses a .sm file from disk.
func ParseFile(path string) (*Machine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(path, f)
}

// Parse parses a .sm specification from r, tagging AST nodes and errors with filename.
func Parse(filename string, r io.Reader) (*Machine, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return ParseString(filename, string(data))
}

type rawLine struct {
	num     int
	indent  int
	raw     string
	trimmed string
}

// ParseString parses a .sm specification from text.
func ParseString(filename, text string) (*Machine, error) {
	rawLines := splitLines(text)
	p := &parser{
		file:  filename,
		lines: rawLines,
		m: &Machine{
			File: filename,
		},
	}
	if err := p.parse(); err != nil {
		return nil, err
	}
	return p.m, nil
}

func splitLines(text string) []rawLine {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	parts := strings.Split(text, "\n")
	out := make([]rawLine, len(parts))
	for i, line := range parts {
		indent := 0
		for _, ch := range line {
			if ch == ' ' {
				indent++
			} else if ch == '\t' {
				indent += 2
			} else {
				break
			}
		}
		out[i] = rawLine{
			num:     i + 1,
			indent:  indent,
			raw:     line,
			trimmed: strings.TrimSpace(line),
		}
	}
	return out
}

type parser struct {
	file  string
	lines []rawLine
	idx   int
	m     *Machine
}

func (p *parser) errf(line int, format string, args ...any) error {
	return &ParseError{
		File:    p.file,
		Line:    line,
		Message: fmt.Sprintf(format, args...),
	}
}

func (p *parser) parse() error {
	var hasMachine bool
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" || strings.HasPrefix(ln.trimmed, "#") {
			p.idx++
			continue
		}
		if ln.indent != 0 {
			return p.errf(ln.num, "unexpected indentation at top level: %q", ln.trimmed)
		}
		kw, rest := splitFirstWord(ln.trimmed)
		switch kw {
		case "machine":
			if hasMachine {
				return p.errf(ln.num, "duplicate machine declaration")
			}
			if rest == "" || strings.ContainsAny(rest, " \t") {
				return p.errf(ln.num, "machine requires a single identifier")
			}
			hasMachine = true
			p.m.Line = ln.num
			p.m.Name = rest
			p.idx++
			if err := p.parseMachineBody(); err != nil {
				return err
			}
		case "error":
			if err := p.parseErrorClass(ln); err != nil {
				return err
			}
		case "state":
			if err := p.parseState(ln); err != nil {
				return err
			}
		case "event":
			if err := p.parseEvent(ln); err != nil {
				return err
			}
		case "struct", "type":
			if err := p.parseStruct(ln); err != nil {
				return err
			}
		case "subsystem":
			if err := p.parseSubsystem(ln); err != nil {
				return err
			}
		case "actor":
			if err := p.parseActor(ln); err != nil {
				return err
			}
		case "slot":
			if err := p.parseSlot(ln); err != nil {
				return err
			}
		case "from":
			tr, err := p.parseTransition(ln, "", 0)
			if err != nil {
				return err
			}
			p.m.Transitions = append(p.m.Transitions, tr)
		default:
			return p.errf(ln.num, "unknown top-level directive %q", kw)
		}
	}
	if !hasMachine {
		return p.errf(1, "missing required machine declaration")
	}
	return nil
}

func (p *parser) parseMachineBody() error {
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" || strings.HasPrefix(ln.trimmed, "#") {
			p.idx++
			continue
		}
		if ln.indent == 0 {
			return nil
		}
		kw, rest := splitFirstWord(ln.trimmed)
		switch kw {
		case "package":
			if rest == "" || strings.ContainsAny(rest, " \t") {
				return p.errf(ln.num, "package requires a single identifier")
			}
			p.m.Package = rest
			p.idx++
		case "storage", "storage:":
			if rest != "" {
				return p.errf(ln.num, "storage block takes no inline arguments")
			}
			p.idx++
			if err := p.parseStorageBlock(ln.indent); err != nil {
				return err
			}
		case "rationale:":
			p.idx++
			text := p.parseRationaleBlock(ln.indent, rest)
			p.m.Rationale = joinProse(p.m.Rationale, text)
		case "strict":
			if rest != "" {
				return p.errf(ln.num, "strict takes no arguments")
			}
			if p.m.Storage != nil {
				return p.errf(ln.num, "strict conflicts with storage")
			}
			p.m.Strict = true
			p.idx++
		default:
			return p.errf(ln.num, "unknown machine attribute %q", kw)
		}
	}
	return nil
}

func (p *parser) parseStorageBlock(parentIndent int) error {
	if p.m.Storage != nil {
		return p.errf(p.lines[p.idx-1].num, "duplicate storage block")
	}
	sc := &StorageConfig{Line: p.lines[p.idx-1].num}
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" || strings.HasPrefix(ln.trimmed, "#") {
			p.idx++
			continue
		}
		if ln.indent <= parentIndent {
			break
		}
		kw, rest := splitFirstWord(ln.trimmed)
		if rest == "" || strings.ContainsAny(rest, " \t") {
			return p.errf(ln.num, "%s requires a single SQL identifier", kw)
		}
		switch kw {
		case "table":
			sc.Table = rest
		case "id_column":
			sc.IDColumn = rest
		case "state_column":
			sc.StateColumn = rest
		case "generation_column":
			sc.GenerationColumn = rest
		case "retry_column":
			if !isIdentifier(rest) {
				return p.errf(ln.num, "retry_column requires a single SQL identifier")
			}
			sc.RetryColumns = append(sc.RetryColumns, rest)
		case "error_column":
			if !isIdentifier(rest) {
				return p.errf(ln.num, "error_column requires a single SQL identifier")
			}
			sc.ErrorColumn = rest
		default:
			return p.errf(ln.num, "unknown storage attribute %q", kw)
		}
		p.idx++
	}
	p.m.Storage = sc
	return nil
}

func (p *parser) parseErrorClass(header rawLine) error {
	tokens := strings.Fields(header.trimmed)
	if len(tokens) < 3 || len(tokens) > 4 || !isIdentifier(tokens[1]) || (tokens[2] != "retryable" && tokens[2] != "non_retryable") {
		return p.errf(header.num, "error requires a name and retryable or non_retryable class")
	}
	e := ErrorClass{Line: header.num, Name: tokens[1], NonRetryable: tokens[2] == "non_retryable"}
	if len(tokens) == 4 {
		k, v, ok := strings.Cut(tokens[3], "=")
		if !ok || k != "escalate" || !isEscalationTarget(v) {
			return p.errf(header.num, "invalid error attribute %q", tokens[3])
		}
		e.Escalate = v
	}
	p.idx++
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" || strings.HasPrefix(ln.trimmed, "#") {
			p.idx++
			continue
		}
		if ln.indent <= header.indent {
			break
		}
		kw, rest := splitFirstWord(ln.trimmed)
		switch kw {
		case "code":
			if rest == "" {
				return p.errf(ln.num, "code requires a code anchor")
			}
			if strings.HasPrefix(rest, "\"") {
				code, err := strconv.Unquote(rest)
				if err != nil {
					return p.errf(ln.num, "invalid quoted code anchor: %v", err)
				}
				e.Code = code
			} else {
				e.Code = rest
			}
			p.idx++
		case "rationale:":
			p.idx++
			e.Rationale = joinProse(e.Rationale, p.parseRationaleBlock(ln.indent, rest))
		default:
			return p.errf(ln.num, "unknown error attribute %q", kw)
		}
	}
	p.m.Errors = append(p.m.Errors, e)
	return nil
}

func (p *parser) parseState(header rawLine) error {
	tokens := strings.Fields(header.trimmed)
	if len(tokens) < 2 {
		return p.errf(header.num, "state requires a name")
	}
	st := State{
		Line: header.num,
		Name: tokens[1],
		Kind: StateNormal,
	}
	for _, tok := range tokens[2:] {
		if err := applyStateAttr(&st, tok); err != nil {
			return p.errf(header.num, "%s", err.Error())
		}
	}
	p.idx++
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" || strings.HasPrefix(ln.trimmed, "#") {
			p.idx++
			continue
		}
		if ln.indent <= header.indent {
			break
		}
		kw, rest := splitFirstWord(ln.trimmed)
		switch kw {
		case "rationale:":
			p.idx++
			st.Rationale = joinProse(st.Rationale, p.parseRationaleBlock(ln.indent, rest))
		case "held":
			for _, tok := range strings.Fields(ln.trimmed) {
				if err := applyStateAttr(&st, tok); err != nil {
					return p.errf(ln.num, "%s", err.Error())
				}
			}
			p.idx++
		case "owner":
			if rest == "" {
				return p.errf(ln.num, "owner requires a value")
			}
			st.Owner = rest
			p.idx++
		case "timeout":
			if rest == "" {
				return p.errf(ln.num, "timeout requires a duration")
			}
			st.Timeout = rest
			p.idx++
		case "escalate":
			if rest == "" {
				return p.errf(ln.num, "escalate requires a target state")
			}
			st.Escalate = rest
			p.idx++
		default:
			if strings.Contains(ln.trimmed, "=") {
				for _, tok := range strings.Fields(ln.trimmed) {
					if err := applyStateAttr(&st, tok); err != nil {
						return p.errf(ln.num, "%s", err.Error())
					}
				}
				p.idx++
			} else {
				return p.errf(ln.num, "unknown state attribute %q", kw)
			}
		}
	}
	p.m.States = append(p.m.States, st)
	return nil
}

func applyStateAttr(st *State, tok string) error {
	switch tok {
	case "held":
		st.Held = true
		return nil
	case "initial":
		st.Initial = true
		return nil
	case "terminal":
		st.Terminal = true
		return nil
	case "reclaimable":
		st.Reclaimable = true
		return nil
	case "wait":
		st.Kind = StateWait
		return nil
	case "human_wait":
		st.Kind = StateHumanWait
		return nil
	}
	k, v, ok := strings.Cut(tok, "=")
	if !ok || v == "" {
		return fmt.Errorf("unknown state attribute %q", tok)
	}
	switch k {
	case "locks":
		for _, lock := range strings.Split(v, ",") {
			if !isIdentifier(lock) {
				return fmt.Errorf("invalid locks attribute %q", tok)
			}
			st.Locks = append(st.Locks, lock)
		}
	case "owner":
		st.Owner = v
	case "timeout":
		st.Timeout = v
	case "escalate":
		st.Escalate = v
	case "awaits":
		if !isIdentifier(v) {
			return fmt.Errorf("invalid awaits attribute %q", tok)
		}
		st.Awaits = v
	case "role":
		role, known := ParseRole(v)
		if !known {
			return fmt.Errorf("unknown state role %q", v)
		}
		if st.Role != "" {
			return fmt.Errorf("repeated state role %q", tok)
		}
		st.Role = role
	default:
		return fmt.Errorf("unknown state attribute %q", tok)
	}
	return nil
}

// parseActor reads a top-level `actor <name> trigger=<trigger>` line.
func (p *parser) parseActor(header rawLine) error {
	fields := strings.Fields(header.trimmed)
	if len(fields) != 3 || !strings.HasPrefix(fields[2], "trigger=") {
		return p.errf(header.num, "actor requires a name and trigger=<automatic|manual|shutdown|observation>")
	}
	name := fields[1]
	if !validActorName(name) {
		return p.errf(header.num, "invalid actor name %q (use a name, or prefix:* for a family)", name)
	}
	trig, ok := ParseTrigger(strings.TrimPrefix(fields[2], "trigger="))
	if !ok {
		return p.errf(header.num, "unknown trigger %q", strings.TrimPrefix(fields[2], "trigger="))
	}
	p.m.Actors = append(p.m.Actors, ActorDecl{Line: header.num, Name: name, Trigger: trig})
	p.idx++
	return nil
}

func validActorName(s string) bool {
	base, wild := strings.CutSuffix(s, ":*")
	if !wild {
		base = s
		if strings.Contains(base, "*") {
			return false
		}
	}
	return base != "" && !strings.ContainsAny(base, "=*")
}

func (p *parser) parseEvent(header rawLine) error {
	_, rest := splitFirstWord(header.trimmed)
	if rest == "" || strings.ContainsAny(rest, " \t") {
		return p.errf(header.num, "event requires a single identifier")
	}
	ev := Event{
		Line: header.num,
		Name: rest,
	}
	p.idx++
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" || strings.HasPrefix(ln.trimmed, "#") {
			p.idx++
			continue
		}
		if ln.indent <= header.indent {
			break
		}
		kw, arg := splitFirstWord(ln.trimmed)
		switch kw {
		case "error_field":
			if !token.IsIdentifier(arg) {
				return p.errf(ln.num, "error_field requires a single identifier")
			}
			ev.ErrorField = arg
			p.idx++
		case "input":
			fields, err := p.parseFieldList(ln, arg)
			if err != nil {
				return err
			}
			ev.Input = append(ev.Input, fields...)
		case "output":
			fields, err := p.parseFieldList(ln, arg)
			if err != nil {
				return err
			}
			ev.Output = append(ev.Output, fields...)
		case "rationale:":
			p.idx++
			ev.Rationale = joinProse(ev.Rationale, p.parseRationaleBlock(ln.indent, arg))
		default:
			return p.errf(ln.num, "unknown event attribute %q", kw)
		}
	}
	p.m.Events = append(p.m.Events, ev)
	return nil
}

func (p *parser) parseStruct(header rawLine) error {
	_, rest := splitFirstWord(header.trimmed)
	name, after := splitFirstWord(rest)
	if name == "" {
		return p.errf(header.num, "struct requires a name")
	}
	sd := StructDef{
		Line: header.num,
		Name: name,
	}
	if after != "" {
		fields, err := p.parseFieldList(header, after)
		if err != nil {
			return err
		}
		sd.Fields = fields
		p.m.Structs = append(p.m.Structs, sd)
		return nil
	}
	p.idx++
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" || strings.HasPrefix(ln.trimmed, "#") {
			p.idx++
			continue
		}
		if ln.indent <= header.indent {
			break
		}
		f, err := parseSingleField(ln.num, ln.trimmed)
		if err != nil {
			return p.errf(ln.num, "%s", err.Error())
		}
		sd.Fields = append(sd.Fields, f)
		p.idx++
	}
	p.m.Structs = append(p.m.Structs, sd)
	return nil
}

// parseFieldList parses `{ Field Type, ... }` starting on ln with body in arg.
// Advances p.idx past the closing brace.
func (p *parser) parseFieldList(ln rawLine, arg string) ([]Field, error) {
	if !strings.HasPrefix(arg, "{") {
		return nil, p.errf(ln.num, "expected '{' to start field list, got %q", arg)
	}
	var buf strings.Builder
	buf.WriteString(arg[1:])
	startLine := ln.num
	p.idx++

	foundClose := false
	for {
		cur := buf.String()
		if closeIdx := strings.IndexByte(cur, '}'); closeIdx >= 0 {
			trailing := strings.TrimSpace(cur[closeIdx+1:])
			if trailing != "" && !strings.HasPrefix(trailing, "#") {
				return nil, p.errf(startLine, "unexpected trailing tokens after '}': %q", trailing)
			}
			cur = cur[:closeIdx]
			foundClose = true
			return parseFieldsContent(startLine, cur, p.file)
		}
		if p.idx >= len(p.lines) {
			break
		}
		next := p.lines[p.idx]
		p.idx++
		if strings.HasPrefix(next.trimmed, "#") {
			continue
		}
		buf.WriteByte(',')
		buf.WriteString(next.trimmed)
	}
	if !foundClose {
		return nil, p.errf(startLine, "unterminated field list (missing '}')")
	}
	return nil, nil
}

func parseFieldsContent(line int, body, file string) ([]Field, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return nil, nil
	}
	parts := strings.Split(body, ",")
	var fields []Field
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		f, err := parseSingleField(line, part)
		if err != nil {
			return nil, &ParseError{File: file, Line: line, Message: err.Error()}
		}
		fields = append(fields, f)
	}
	return fields, nil
}

func parseSingleField(line int, expr string) (Field, error) {
	name, typ := splitFirstWord(expr)
	if name == "" || typ == "" {
		return Field{}, fmt.Errorf("invalid field declaration %q (expected '<Name> <Type>')", expr)
	}
	return Field{Line: line, Name: name, Type: typ}, nil
}

func (p *parser) parseSubsystem(header rawLine) error {
	_, rest := splitFirstWord(header.trimmed)
	if rest == "" || strings.ContainsAny(rest, " \t") {
		return p.errf(header.num, "subsystem requires a single identifier")
	}
	sub := Subsystem{
		Line: header.num,
		Name: rest,
	}
	p.idx++
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" || strings.HasPrefix(ln.trimmed, "#") {
			p.idx++
			continue
		}
		if ln.indent <= header.indent {
			break
		}
		kw, arg := splitFirstWord(ln.trimmed)
		switch kw {
		case "rationale:":
			p.idx++
			sub.Rationale = joinProse(sub.Rationale, p.parseRationaleBlock(ln.indent, arg))
		case "from":
			tr, err := p.parseTransition(ln, sub.Name, ln.indent)
			if err != nil {
				return err
			}
			sub.Transitions = append(sub.Transitions, tr)
			p.m.Transitions = append(p.m.Transitions, tr)
		default:
			return p.errf(ln.num, "unknown subsystem directive %q", kw)
		}
	}
	p.m.Subsystems = append(p.m.Subsystems, sub)
	return nil
}

func (p *parser) parseTransition(header rawLine, subsystem string, headerIndent int) (Transition, error) {
	// Expected: from <state> on <event> -> <next_state>
	tokens := strings.Fields(header.trimmed)
	if len(tokens) != 6 || tokens[0] != "from" || tokens[2] != "on" || tokens[4] != "->" {
		return Transition{}, p.errf(header.num, "invalid transition syntax %q (expected 'from <state> on <event> -> <next_state>')", header.trimmed)
	}
	tr := Transition{
		Line:      header.num,
		Subsystem: subsystem,
		From:      tokens[1],
		Event:     tokens[3],
		To:        tokens[5],
	}
	p.idx++
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" || strings.HasPrefix(ln.trimmed, "#") {
			p.idx++
			continue
		}
		if ln.indent <= headerIndent {
			break
		}
		kw, rest := splitFirstWord(ln.trimmed)
		switch kw {
		case "on_error":
			if !isIdentifier(rest) {
				return Transition{}, p.errf(ln.num, "on_error requires a single identifier")
			}
			tr.OnError = rest
			p.idx++
		case "guard":
			if rest == "" || strings.ContainsAny(rest, " \t") {
				return Transition{}, p.errf(ln.num, "guard requires a single identifier")
			}
			tr.Guard = rest
			p.idx++
		case "witness", "progress_witness":
			if rest == "" {
				return Transition{}, p.errf(ln.num, "%s requires an expression", kw)
			}
			tr.Witness = unquoteIfQuoted(rest)
			p.idx++
		case "bounded":
			b, err := parseBounded(ln.num, rest, p.file)
			if err != nil {
				return Transition{}, err
			}
			tr.Bounded = b
			p.idx++
		case "max_retries":
			b, err := parseMaxRetries(ln.num, rest, p.file)
			if err != nil {
				return Transition{}, err
			}
			tr.Bounded = b
			p.idx++
		case "effect":
			if rest == "" || strings.ContainsAny(rest, " \t") {
				return Transition{}, p.errf(ln.num, "effect requires a single identifier")
			}
			tr.Effect = rest
			p.idx++
		case "trigger":
			trig, known := ParseTrigger(rest)
			if !known {
				return Transition{}, p.errf(ln.num, "unknown trigger %q", rest)
			}
			if tr.Trigger != "" {
				return Transition{}, p.errf(ln.num, "repeated trigger line")
			}
			tr.Trigger = trig
			p.idx++
		case "spawns":
			sp, err := parseSpawns(ln.num, rest)
			if err != nil {
				return Transition{}, err
			}
			tr.Spawns = sp
			p.idx++
		case "awaits":
			aw, err := parseAwaits(ln.num, rest)
			if err != nil {
				return Transition{}, err
			}
			tr.Awaits = aw
			p.idx++
		case "admission":
			if rest != AdmissionCommitted && rest != AdmissionFailed {
				return Transition{}, p.errf(ln.num, "admission must be %q or %q, not %q", AdmissionCommitted, AdmissionFailed, rest)
			}
			if tr.Admission != "" {
				return Transition{}, p.errf(ln.num, "repeated admission line")
			}
			tr.Admission = rest
			p.idx++
		case "actor", "next_actor":
			if rest == "" {
				return Transition{}, p.errf(ln.num, "%s requires an actor name", kw)
			}
			tr.Actor = unquoteIfQuoted(rest)
			p.idx++
		case "code", "code_anchor":
			if rest == "" {
				return Transition{}, p.errf(ln.num, "%s requires a code anchor", kw)
			}
			tr.Code = unquoteIfQuoted(rest)
			p.idx++
		case "rationale:":
			p.idx++
			tr.Rationale = joinProse(tr.Rationale, p.parseRationaleBlock(ln.indent, rest))
		default:
			return Transition{}, p.errf(ln.num, "unknown transition attribute %q", kw)
		}
	}
	return tr, nil
}

func parseBounded(line int, rest, file string) (*BoundedSpec, error) {
	tokens := strings.Fields(rest)
	if len(tokens) == 0 {
		return nil, &ParseError{File: file, Line: line, Message: "bounded requires a counter field name"}
	}
	if !isIdentifier(tokens[0]) {
		return nil, &ParseError{File: file, Line: line, Message: "bounded requires a counter field name"}
	}
	b := &BoundedSpec{Counter: tokens[0]}
	var hasMax, hasEscalate bool
	for _, tok := range tokens[1:] {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			return nil, &ParseError{File: file, Line: line, Message: fmt.Sprintf("invalid bounded attribute %q", tok)}
		}
		switch k {
		case "max", "max_retries":
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, &ParseError{File: file, Line: line, Message: fmt.Sprintf("invalid bounded %s value %q: %v", k, v, err)}
			}
			b.Max = n
			hasMax = true
		case "escalate":
			if !isEscalationTarget(v) {
				return nil, &ParseError{File: file, Line: line, Message: "bounded escalate requires a value"}
			}
			b.Escalate = v
			hasEscalate = true
		case "escalate_effect":
			if !token.IsIdentifier(v) {
				return nil, &ParseError{File: file, Line: line, Message: "bounded escalate_effect requires a value"}
			}
			b.EscalateEffect = v
		case "scope":
			if v != BoundScopeEpisode {
				return nil, &ParseError{File: file, Line: line, Message: fmt.Sprintf("bounded scope must be %q, not %q", BoundScopeEpisode, v)}
			}
			b.Scope = v
		default:
			return nil, &ParseError{File: file, Line: line, Message: fmt.Sprintf("unknown bounded attribute %q", tok)}
		}
	}
	if !hasMax || !hasEscalate {
		return nil, &ParseError{File: file, Line: line, Message: "bounded requires max and escalate attributes"}
	}
	return b, nil
}

func parseMaxRetries(line int, rest, file string) (*BoundedSpec, error) {
	tokens := strings.Fields(rest)
	if len(tokens) == 0 {
		return nil, &ParseError{File: file, Line: line, Message: "max_retries requires an integer limit"}
	}
	n, err := strconv.Atoi(tokens[0])
	if err != nil {
		return nil, &ParseError{File: file, Line: line, Message: fmt.Sprintf("invalid max_retries value %q: %v", tokens[0], err)}
	}
	b := &BoundedSpec{Counter: "retries", Max: n}
	for _, tok := range tokens[1:] {
		k, v, ok := strings.Cut(tok, "=")
		if !ok || k != "escalate" {
			return nil, &ParseError{File: file, Line: line, Message: fmt.Sprintf("invalid max_retries attribute %q", tok)}
		}
		b.Escalate = v
	}
	return b, nil
}

func (p *parser) parseRationaleBlock(headerIndent int, inline string) string {
	var lines []string
	if inline != "" {
		lines = append(lines, inline)
	}
	var block []rawLine
	for p.idx < len(p.lines) {
		ln := p.lines[p.idx]
		if ln.trimmed == "" {
			block = append(block, ln)
			p.idx++
			continue
		}
		if ln.indent <= headerIndent {
			break
		}
		block = append(block, ln)
		p.idx++
	}
	// Trim trailing blank lines.
	for len(block) > 0 && block[len(block)-1].trimmed == "" {
		block = block[:len(block)-1]
	}
	for _, ln := range block {
		lines = append(lines, ln.trimmed)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func joinProse(existing, added string) string {
	if existing == "" {
		return added
	}
	if added == "" {
		return existing
	}
	return existing + "\n" + added
}

// State names are single tokens, not Go identifiers. An extra '='
// in an escalate attribute is a malformed assignment.
func isEscalationTarget(value string) bool {
	return value != "" && !strings.Contains(value, "=")
}

func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		if c == '_' || unicode.IsLetter(c) || i > 0 && unicode.IsDigit(c) {
			continue
		}
		return false
	}
	return true
}

func splitFirstWord(s string) (string, string) {
	s = strings.TrimSpace(s)
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' {
			return s[:i], strings.TrimSpace(s[i+1:])
		}
	}
	return s, ""
}

func unquoteIfQuoted(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	return s
}

// parseSlot reads a top-level `slot <name> machine=<m> entry=<s> [outcomes=...] [deadline=<d>]` line.
func (p *parser) parseSlot(header rawLine) error {
	tokens := strings.Fields(header.trimmed)
	if len(tokens) < 3 || !isIdentifier(tokens[1]) {
		return p.errf(header.num, "slot requires a name, machine= and entry=")
	}
	sd := SlotDecl{Line: header.num, Name: tokens[1]}
	seen := map[string]bool{}
	for _, tok := range tokens[2:] {
		k, v, ok := strings.Cut(tok, "=")
		if !ok || v == "" {
			return p.errf(header.num, "invalid slot attribute %q", tok)
		}
		if seen[k] {
			return p.errf(header.num, "repeated slot attribute %q", k)
		}
		seen[k] = true
		switch k {
		case "machine":
			sd.Machine = v
		case "entry":
			sd.Entry = v
		case "outcomes":
			outs, err := parseOutcomeList(v)
			if err != nil {
				return p.errf(header.num, "%s", err.Error())
			}
			sd.Outcomes = outs
		case "deadline":
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				return p.errf(header.num, "slot deadline must be a positive duration, not %q", v)
			}
			sd.Deadline = v
		default:
			return p.errf(header.num, "unknown slot attribute %q", k)
		}
	}
	if sd.Machine == "" || sd.Entry == "" {
		return p.errf(header.num, "slot requires machine= and entry=")
	}
	p.m.Slots = append(p.m.Slots, sd)
	p.idx++
	return nil
}

// parseSpawns reads `spawns <machine> entry=<state> slot=<slot>`.
func parseSpawns(line int, rest string) (*SpawnSpec, error) {
	tokens := strings.Fields(rest)
	if len(tokens) != 3 || !isIdentifier(tokens[0]) {
		return nil, &ParseError{Line: line, Message: "spawns requires <machine> entry=<state> slot=<slot>"}
	}
	sp := &SpawnSpec{Line: line, Machine: tokens[0]}
	for _, tok := range tokens[1:] {
		k, v, ok := strings.Cut(tok, "=")
		if !ok || v == "" {
			return nil, &ParseError{Line: line, Message: fmt.Sprintf("invalid spawns attribute %q", tok)}
		}
		switch k {
		case "entry":
			sp.Entry = v
		case "slot":
			sp.Slot = v
		default:
			return nil, &ParseError{Line: line, Message: fmt.Sprintf("unknown spawns attribute %q", tok)}
		}
	}
	if sp.Entry == "" || sp.Slot == "" {
		return nil, &ParseError{Line: line, Message: "spawns requires entry= and slot="}
	}
	return sp, nil
}

// parseAwaits reads `awaits <slot> outcome=<o1[,o2,...]>`.
func parseAwaits(line int, rest string) (*AwaitSpec, error) {
	tokens := strings.Fields(rest)
	if len(tokens) != 2 || !isIdentifier(tokens[0]) {
		return nil, &ParseError{Line: line, Message: "awaits requires <slot> outcome=<o1[,o2,...]>"}
	}
	k, v, ok := strings.Cut(tokens[1], "=")
	if !ok || k != "outcome" {
		return nil, &ParseError{Line: line, Message: fmt.Sprintf("invalid awaits attribute %q", tokens[1])}
	}
	outs, err := parseOutcomeList(v)
	if err != nil {
		return nil, &ParseError{Line: line, Message: err.Error()}
	}
	return &AwaitSpec{Line: line, Slot: tokens[0], Outcomes: outs}, nil
}

// parseOutcomeList splits a comma-separated list of distinct outcome tokens.
func parseOutcomeList(v string) ([]string, error) {
	var outs []string
	seen := map[string]bool{}
	for _, o := range strings.Split(v, ",") {
		if !isOutcomeToken(o) {
			return nil, fmt.Errorf("invalid outcome %q", o)
		}
		if seen[o] {
			return nil, fmt.Errorf("duplicate outcome %q", o)
		}
		seen[o] = true
		outs = append(outs, o)
	}
	return outs, nil
}

// isOutcomeToken reports whether s is an observation outcome: an identifier that may contain dashes.
func isOutcomeToken(s string) bool {
	if s == "" || !(s[0] == '_' || s[0] >= 'A' && s[0] <= 'Z' || s[0] >= 'a' && s[0] <= 'z') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '_' || c == '-' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}
