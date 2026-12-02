// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package vantage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
)

// This package is the item command's, board's and planner's shared source of
// design-document question state. It reads Vantage's own index rather than parsing
// the documents here, because all three must answer "what is still open" the same way:
// a second parser in
// this repository is a second answer, and documents that number their questions already
// produced one disagreement (six queued items the dash-bullet parser reported as carrying
// none).

// Question is one question Vantage's index reports for a design document, as the index
// states it.
//
// The planner reads the identifier and the state; the board reads the title and carries
// `preference`, `leaning` and `blockedOn` through to its own payload. All of them are the
// index's fields, decoded once here so the two faces cannot read the same question two
// ways. The item command likewise reads the identifier, title and state here.
type Question struct {
	ID         string   `json:"id"`
	State      string   `json:"state"`
	Title      string   `json:"title"`
	Line       int      `json:"line"`
	Preference bool     `json:"preference"`
	Leaning    string   `json:"leaning"`
	BlockedOn  Blockers `json:"blockedOn"`
}

// BlockerKind classifies one entry in a question's blockedOn list.
type BlockerKind string

const (
	BlockerKindTarget   BlockerKind = "target"
	BlockerKindExternal BlockerKind = "external"
	BlockerKindUnknown  BlockerKind = "unknown"
)

// Blocker is one structured entry in a question's blockedOn list as reported by
// vantage-check 0.12 (or a legacy bare string decoded as BlockerKindExternal).
type Blocker struct {
	Kind     BlockerKind `json:"kind"`
	Name     string      `json:"name,omitempty"`
	Raw      string      `json:"raw,omitempty"`
	Target   string      `json:"target,omitempty"`
	Fragment string      `json:"fragment,omitempty"`
}

// Display returns a stable human-readable string for the blocker.
func (b Blocker) Display() string {
	switch b.Kind {
	case BlockerKindTarget:
		if b.Target != "" && b.Fragment != "" {
			return b.Target + "#" + b.Fragment
		}
		if b.Target != "" {
			return b.Target
		}
		if b.Raw != "" {
			return b.Raw
		}
		return b.Name
	case BlockerKindExternal, BlockerKindUnknown:
		if b.Name != "" {
			return b.Name
		}
		return b.Raw
	default:
		if b.Name != "" {
			return b.Name
		}
		if b.Target != "" && b.Fragment != "" {
			return b.Target + "#" + b.Fragment
		}
		if b.Target != "" {
			return b.Target
		}
		return b.Raw
	}
}

// Blockers is a question's blockedOn list. vantage-check 0.12 reports each blocker as an
// object (`{"kind":"external","name":...}` or `{"kind":"target","raw":...,"target":...,
// "fragment":...}`); an older index used bare strings. Both decode here into structured
// Blocker values, while unrecognized object shapes decode as BlockerKindUnknown with compact
// JSON in Name.
type Blockers []Blocker

// UnmarshalJSON accepts strings and structured blocker objects in one list.
func (b *Blockers) UnmarshalJSON(data []byte) error {
	var entries []json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	out := make(Blockers, 0, len(entries))
	for _, entry := range entries {
		var text string
		if json.Unmarshal(entry, &text) == nil {
			out = append(out, Blocker{
				Kind: BlockerKindExternal,
				Name: strings.TrimSpace(text),
			})
			continue
		}
		var object struct {
			Kind     string `json:"kind"`
			Name     string `json:"name"`
			Raw      string `json:"raw"`
			Target   string `json:"target"`
			Fragment string `json:"fragment"`
		}
		if err := json.Unmarshal(entry, &object); err != nil {
			return err
		}
		switch strings.ToLower(strings.TrimSpace(object.Kind)) {
		case string(BlockerKindTarget):
			target := strings.TrimSpace(object.Target)
			if target != "" {
				target = cleanDocumentPath(target)
			}
			out = append(out, Blocker{
				Kind:     BlockerKindTarget,
				Raw:      strings.TrimSpace(object.Raw),
				Target:   target,
				Fragment: strings.TrimSpace(object.Fragment),
			})
		case string(BlockerKindExternal):
			out = append(out, Blocker{
				Kind: BlockerKindExternal,
				Name: strings.TrimSpace(object.Name),
			})
		default:
			var compact bytes.Buffer
			if err := json.Compact(&compact, entry); err != nil {
				return err
			}
			out = append(out, Blocker{
				Kind: BlockerKindUnknown,
				Name: compact.String(),
			})
		}
	}
	*b = out
	return nil
}

// QuestionAnswered is the one state that settles a question. Every other state is
// unanswered, including one Vantage adds later, because the two mistakes are not equal: a
// hold on a settled question costs a person one look, and a dispatch on an open one spends a
// run on work the design has not decided.
const QuestionAnswered = "answered"

// FirstUnanswered answers the first question in the document's own order that is not
// settled, and whether there is one. The index reports a document's questions in line
// order, so "first" is the question nearest the top of the document.
func FirstUnanswered(questions []Question) (Question, bool) {
	for _, question := range questions {
		if question.State != QuestionAnswered {
			return question, true
		}
	}
	return Question{}, false
}

// DocumentQuestions is one design document's answer, and its three answers are kept apart on
// purpose (see QuestionSource).
type DocumentQuestions struct {
	// Present is whether the tree holds the document. A document that is not there is a
	// broken reference, which is a different fact from a design with nothing open.
	Present bool
	// Questions is every question the index reports for the document, in document order.
	Questions []Question
	// LedgerIDs identifies rulings retained after question compaction.
	LedgerIDs []string
	// AnchorIDs identifies HTML anchor IDs reported by Vantage for the document.
	AnchorIDs []string
}

// Dependency is one entry in a document's `dependsOn` list as reported by Vantage's index.
type Dependency struct {
	Raw      string `json:"raw"`
	Target   string `json:"target"`
	Fragment string `json:"fragment"`
	Line     int    `json:"line"`
}

// StageRole constants returned by VantageIndex.StageRole and VantageQuestions.StageRole.
const (
	StageRoleOpen  = "open"
	StageRoleReady = "ready"
	StageRoleBuilt = "built"
	StageRoleDone  = "done"
)

// QuestionSource answers, for a design document an item names, whether the tree holds it and
// what questions it carries.
//
// It is the seam the planner reads instead of a parser, and it has three answers rather than
// two: the document is there with questions, the document is there with none, or this source
// cannot say. The last is an error on purpose. A source that answered an empty list for an
// index it could not read would dispatch work whose design is still open, which is the one
// outcome the three-answer shape exists to prevent.
type QuestionSource interface {
	// Document answers one design document. The path is the item's design_doc as the item
	// stores it: relative to the repository, or absolute. An error answers `unknown`.
	Document(path string) (DocumentQuestions, error)
}

// VantageQuestions is the production QuestionSource: the tree decides whether a document is
// there, and Vantage's index decides what it asks.
//
// The index is read on first use rather than at construction, because a tick whose items
// name no design document must not pay for a subprocess that walks the tree — and a
// subprocess per tick is a cost the suite that drives a hundred ticks would otherwise pay a
// hundred times.
type VantageQuestions struct {
	// Root is the repository the items' relative design_doc references resolve against.
	Root string
	// Command is the program that answers the index, as one argv. Empty is
	// DefaultIndexCommand.
	Command []string
	// Context is the tick's context, so a cancelled tick stops the tool. Nil is a background
	// context.
	Context context.Context

	read  bool
	index VantageIndex
}

// DocumentPresence answers only whether the tree holds the document. It never
// starts the questions index, so a presence check does not depend on that tool.
func (v *VantageQuestions) DocumentPresence(path string) (DocumentQuestions, error) {
	if path == "" || v == nil {
		return DocumentQuestions{}, nil
	}
	resolved := path
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(v.Root, resolved)
	}
	if _, err := os.Stat(resolved); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// The reference names no file in the tree, so no index can answer for it. This is
			// the tree's answer and it does not need the tool: it stays `design-doc-missing`
			// even when the tool is absent.
			return DocumentQuestions{}, nil
		}
		return DocumentQuestions{}, err
	}
	return DocumentQuestions{Present: true}, nil
}

// Document answers one design document's presence and indexed questions.
func (v *VantageQuestions) Document(path string) (DocumentQuestions, error) {
	present, err := v.DocumentPresence(path)
	if err != nil || !present.Present {
		return present, err
	}
	// The index names documents relative to the root it walked, so an absolute reference is
	// keyed the way the index spells it.
	key := path
	if filepath.IsAbs(key) {
		root, err := filepath.Abs(v.Root)
		if err != nil {
			return DocumentQuestions{}, fmt.Errorf("resolving question index root: %w", err)
		}
		key, err = filepath.Rel(root, key)
		if err != nil {
			return DocumentQuestions{}, fmt.Errorf("resolving question index document: %w", err)
		}
	}
	questions, err := v.questions(key)
	if err != nil {
		return DocumentQuestions{}, err
	}
	cleanKey := cleanDocumentPath(key)
	return DocumentQuestions{
		Present:   true,
		Questions: questions,
		LedgerIDs: v.index.ledger[cleanKey],
		AnchorIDs: v.index.anchorIDs[cleanKey],
	}, nil
}

// Done shares the lazy index with question reads; retirement does not start a
// second index subprocess for every pass at the same repository revision.
func (v *VantageQuestions) Done(path string) (bool, error) {
	if _, err := v.questions(path); err != nil {
		return false, err
	}
	return v.index.Done(path)
}

// StageRole shares the lazy index with question reads and returns the four-valued stage role
// ("open", "ready", "built", "done", or "" when unstaged/unmapped) for path.
func (v *VantageQuestions) StageRole(path string) (string, error) {
	if _, err := v.questions(path); err != nil {
		return "", err
	}
	return v.index.StageRole(path)
}

// Status shares the lazy index with question reads and returns the document's frontmatter status.
func (v *VantageQuestions) Status(path string) (string, error) {
	if _, err := v.questions(path); err != nil {
		return "", err
	}
	return v.index.Status(path)
}

// DependsOn shares the lazy index with question reads and returns the document's dependsOn entries.
func (v *VantageQuestions) DependsOn(path string) ([]Dependency, error) {
	if _, err := v.questions(path); err != nil {
		return nil, err
	}
	return v.index.DependsOn(path)
}

// DesignUnansweredQuestions shares the lazy index with question reads and returns every
// unanswered question on path itself plus any unanswered question referenced by a #OQ-*
// fragment in path's dependsOn list.
func (v *VantageQuestions) DesignUnansweredQuestions(path string) ([]Question, error) {
	if _, err := v.questions(path); err != nil {
		return nil, err
	}
	return v.index.DesignUnansweredQuestions(path)
}

// LoadedIndex returns the index if it has already been read (including via Preloaded),
// and whether it was read. It never starts the index command.
func (v *VantageQuestions) LoadedIndex() (VantageIndex, bool) {
	if v == nil || !v.read {
		return VantageIndex{}, false
	}
	return v.index, true
}

// questions answers one document's questions from the index, reading the index first if this
// is the first document asked about.
func (v *VantageQuestions) questions(path string) ([]Question, error) {
	if !v.read {
		ctx := v.Context
		if ctx == nil {
			ctx = context.Background()
		}
		v.index = ReadVantageIndex(ctx, v.Root, v.Command)
		v.read = true
	}
	return v.index.Questions(path)
}

// errIndexNotRead is the refusal of a VantageIndex that was never read. It exists so the
// zero value cannot be mistaken for an index that answered "no questions".
var errIndexNotRead = errors.New("the question index was never read")

// VantageIndex is what `vantage-check index --format json` reported for one tree: the
// questions each document carries, keyed by the repository-relative path the index names.
//
// The zero value is deliberately not "no questions". An index nobody read refuses, and the
// planner turns that refusal into `questions-unknown` — never into a dispatch.
type VantageIndex struct {
	documents  map[string][]Question
	ledger     map[string][]string
	anchorIDs  map[string][]string
	stageRoles map[string]string
	statuses   map[string]string
	dependsOn  map[string][]Dependency
	read       bool
	err        error
}

// Done answers whether Vantage assigned the document's stage the done role.
func (v VantageIndex) Done(path string) (bool, error) {
	role, err := v.StageRole(path)
	if err != nil {
		return false, err
	}
	return role == StageRoleDone, nil
}

// StageRole returns the four-valued stage role ("open", "ready", "built", "done", or ""
// when unstaged/unmapped) for path.
func (v VantageIndex) StageRole(path string) (string, error) {
	if v.err != nil {
		return "", v.err
	}
	if !v.read {
		return "", errIndexNotRead
	}
	return v.stageRoles[cleanDocumentPath(path)], nil
}

// Status returns the document's frontmatter status from the index.
func (v VantageIndex) Status(path string) (string, error) {
	if v.err != nil {
		return "", v.err
	}
	if !v.read {
		return "", errIndexNotRead
	}
	return v.statuses[cleanDocumentPath(path)], nil
}

// DependsOn returns a copy of the document's dependsOn entries from the index.
func (v VantageIndex) DependsOn(path string) ([]Dependency, error) {
	if v.err != nil {
		return nil, v.err
	}
	if !v.read {
		return nil, errIndexNotRead
	}
	deps := v.dependsOn[cleanDocumentPath(path)]
	if len(deps) == 0 {
		return nil, nil
	}
	out := make([]Dependency, len(deps))
	copy(out, deps)
	return out, nil
}

// DesignUnansweredQuestions returns every unanswered question (State != QuestionAnswered)
// on path itself plus any unanswered question referenced by a fragment in path's
// dependsOn list (regardless of question ID prefix).
func (v VantageIndex) DesignUnansweredQuestions(path string) ([]Question, error) {
	own, err := v.Questions(path)
	if err != nil {
		return nil, err
	}
	key := cleanDocumentPath(path)
	type qKey struct {
		doc string
		id  string
	}
	seen := make(map[qKey]bool)
	var out []Question
	for _, q := range own {
		if q.State == QuestionAnswered {
			continue
		}
		k := qKey{doc: key, id: strings.ToUpper(q.ID)}
		if !seen[k] {
			seen[k] = true
			out = append(out, q)
		}
	}
	for _, dep := range v.dependsOn[key] {
		frag := strings.TrimSpace(dep.Fragment)
		if frag == "" {
			continue
		}
		targetKey := cleanDocumentPath(dep.Target)
		if targetKey == "" || targetKey == "." {
			targetKey = key
		}
		for _, q := range v.documents[targetKey] {
			if !strings.EqualFold(q.ID, frag) {
				continue
			}
			if q.State == QuestionAnswered {
				break
			}
			k := qKey{doc: targetKey, id: strings.ToUpper(q.ID)}
			if !seen[k] {
				seen[k] = true
				out = append(out, q)
			}
			break
		}
	}
	return out, nil
}

// FragmentKind classifies the resolution of a dependsOn or blockedOn target reference.
type FragmentKind string

const (
	FragmentWholeDocument   FragmentKind = "whole-document"
	FragmentActiveQuestion  FragmentKind = "active-question"
	FragmentSettled         FragmentKind = "settled"
	FragmentMissingDocument FragmentKind = "missing-document"
	FragmentMissingFragment FragmentKind = "missing-fragment"
)

// FragmentResolution is the outcome of resolving a target document and optional fragment.
type FragmentResolution struct {
	Kind     FragmentKind
	Target   string
	Fragment string
	Question Question
}

// ResolveFragment resolves a target document and optional fragment against the Vantage index
// (with Markdown HTML id and ATX heading slug fallback under root when provided).
func (v VantageIndex) ResolveFragment(root, target, fragment string) (FragmentResolution, error) {
	if v.err != nil {
		return FragmentResolution{}, v.err
	}
	if !v.read {
		return FragmentResolution{}, errIndexNotRead
	}
	frag := strings.TrimSpace(fragment)
	if strings.TrimSpace(target) == "" {
		return FragmentResolution{Kind: FragmentMissingDocument, Fragment: frag}, nil
	}
	targetKey := cleanDocumentPath(target)
	if !v.hasDocument(targetKey) {
		if root == "" {
			return FragmentResolution{Kind: FragmentMissingDocument, Target: targetKey, Fragment: frag}, nil
		}
		diskPath := target
		if !filepath.IsAbs(diskPath) {
			diskPath = filepath.Join(root, targetKey)
		}
		if _, err := os.Stat(diskPath); err != nil {
			return FragmentResolution{Kind: FragmentMissingDocument, Target: targetKey, Fragment: frag}, nil
		}
	}
	if frag == "" {
		return FragmentResolution{Kind: FragmentWholeDocument, Target: targetKey}, nil
	}
	for _, q := range v.documents[targetKey] {
		if strings.EqualFold(q.ID, frag) {
			if q.State == QuestionAnswered {
				return FragmentResolution{
					Kind:     FragmentSettled,
					Target:   targetKey,
					Fragment: frag,
					Question: q,
				}, nil
			}
			return FragmentResolution{
				Kind:     FragmentActiveQuestion,
				Target:   targetKey,
				Fragment: frag,
				Question: q,
			}, nil
		}
	}
	for _, id := range v.ledger[targetKey] {
		if strings.EqualFold(id, frag) {
			return FragmentResolution{Kind: FragmentSettled, Target: targetKey, Fragment: frag}, nil
		}
	}
	for _, id := range v.anchorIDs[targetKey] {
		if strings.EqualFold(id, frag) {
			return FragmentResolution{Kind: FragmentSettled, Target: targetKey, Fragment: frag}, nil
		}
	}
	if root != "" {
		diskPath := target
		if !filepath.IsAbs(diskPath) {
			diskPath = filepath.Join(root, targetKey)
		}
		if raw, err := os.ReadFile(diskPath); err == nil {
			if markdownHasFragment(string(raw), frag) {
				return FragmentResolution{Kind: FragmentSettled, Target: targetKey, Fragment: frag}, nil
			}
		}
	}
	return FragmentResolution{Kind: FragmentMissingFragment, Target: targetKey, Fragment: frag}, nil
}

func (v VantageIndex) hasDocument(key string) bool {
	if _, ok := v.documents[key]; ok {
		return true
	}
	if _, ok := v.ledger[key]; ok {
		return true
	}
	if _, ok := v.anchorIDs[key]; ok {
		return true
	}
	if _, ok := v.stageRoles[key]; ok {
		return true
	}
	if _, ok := v.statuses[key]; ok {
		return true
	}
	if _, ok := v.dependsOn[key]; ok {
		return true
	}
	return false
}

var (
	htmlIDAttrRe   = regexp.MustCompile(`\bid\s*=\s*(?:"([^"]+)"|'([^']+)')`)
	mdInlineLinkRe = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdHTMLTagRe    = regexp.MustCompile(`<[^>]+>`)
)

func markdownHasFragment(content, fragment string) bool {
	if fragment == "" {
		return false
	}
	seenSlugs := make(map[string]int)
	var fenceChar byte
	fenceLen := 0
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if ch, n, ok := fencePrefix(trimmed); ok {
			if fenceChar == 0 {
				fenceChar = ch
				fenceLen = n
				continue
			}
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				fenceChar = 0
				fenceLen = 0
				continue
			}
		}
		if fenceChar != 0 {
			continue
		}
		for _, match := range htmlIDAttrRe.FindAllStringSubmatch(line, -1) {
			id := match[1]
			if id == "" {
				id = match[2]
			}
			if strings.EqualFold(strings.TrimSpace(id), fragment) {
				return true
			}
		}
		if heading, ok := parseATXHeadingText(line); ok {
			base := slugifyHeading(heading)
			if base == "" {
				continue
			}
			count := seenSlugs[base]
			seenSlugs[base] = count + 1
			slug := base
			if count > 0 {
				slug = fmt.Sprintf("%s-%d", base, count)
			}
			if strings.EqualFold(slug, fragment) {
				return true
			}
		}
	}
	return false
}

func fencePrefix(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

func parseATXHeadingText(line string) (string, bool) {
	spaces := 0
	for spaces < len(line) && spaces < 4 && line[spaces] == ' ' {
		spaces++
	}
	if spaces >= 4 || spaces >= len(line) || line[spaces] != '#' {
		return "", false
	}
	rest := line[spaces:]
	hashes := 0
	for hashes < len(rest) && hashes <= 6 && rest[hashes] == '#' {
		hashes++
	}
	if hashes == 0 || hashes > 6 {
		return "", false
	}
	if hashes < len(rest) && rest[hashes] != ' ' && rest[hashes] != '\t' {
		return "", false
	}
	text := strings.TrimSpace(rest[hashes:])
	if trimmed := strings.TrimRight(text, "#"); len(trimmed) < len(text) {
		if trimmed == "" || strings.HasSuffix(trimmed, " ") || strings.HasSuffix(trimmed, "\t") {
			text = strings.TrimSpace(trimmed)
		}
	}
	return text, true
}

func slugifyHeading(heading string) string {
	s := mdInlineLinkRe.ReplaceAllString(heading, "$1")
	s = mdHTMLTagRe.ReplaceAllString(s, "")
	s = strings.NewReplacer("`", "", "*", "", "_", "", "~", "").Replace(s)
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == ' ' || r == '-':
			b.WriteByte('-')
		case r == '_':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Questions answers one document's questions, keyed by its repository-relative path. A
// document the index does not report carries no questions: the index answered for the tree,
// and a document it does not list is one it found nothing to ask about.
func (v VantageIndex) Questions(path string) ([]Question, error) {
	if v.err != nil {
		return nil, v.err
	}
	if !v.read {
		return nil, errIndexNotRead
	}
	return v.documents[cleanDocumentPath(path)], nil
}

// cleanDocumentPath is the spelling the index and an item's design_doc are compared in: a
// slash-separated, cleaned path, so `./docs/x.md` and `docs/x.md` are one document.
func cleanDocumentPath(path string) string {
	return filepath.ToSlash(filepath.Clean(path))
}

// DefaultIndexCommand is the program that answers Vantage's index, spelled as this
// repository's intended installation invokes it: through uvx, without requiring a
// standalone checker on PATH. Callers may explicitly override the command. A missing
// or failed command produces questions-unknown, never an empty question list.
var DefaultIndexCommand = []string{"uvx", "vantage-check", "index", "--format", "json"}

// IndexTimeout bounds the index command. It is a wall on the tool and not a budget on the
// tick: a tool that has not answered by then is the `questions-unknown` case, and the item is
// held rather than dispatched on a guess. It is generous because the index walks every
// planning document in the tree, which on a repository this size takes seconds.
const IndexTimeout = 2 * time.Minute

// IndexWaitDelay is how long the command's pipes may stay open after the timeout killed it.
const IndexWaitDelay = 5 * time.Second

// ReadVantageIndex runs the index command over root and answers the questions it reports.
//
// The failure is carried in the value rather than returned beside it because every caller
// has to make the same decision about an unreadable index, and a value that cannot be
// mistaken for "no questions" is what makes that decision impossible to get wrong.
func ReadVantageIndex(ctx context.Context, root string, command []string) VantageIndex {
	out, err := RunIndexCommand(ctx, root, command)
	if err != nil {
		return VantageIndex{err: err}
	}
	return ParseIndex(out, IndexCommandName(command))
}

// IndexCommandName is how a refusal names the index command: the argv as one line, the
// default when none was given.
func IndexCommandName(command []string) string {
	if len(command) == 0 {
		command = DefaultIndexCommand
	}
	return strings.Join(command, " ")
}

var allowDefaultIndexInTest bool

// RunIndexCommand runs the index command over root and answers its raw JSON. It is the
// half of ReadVantageIndex a caller that keeps the document — the observatory's index cache,
// which hands one walk to several readers — needs on its own.
func RunIndexCommand(ctx context.Context, root string, command []string) ([]byte, error) {
	named := IndexCommandName(command)
	if testing.Testing() && !allowDefaultIndexInTest && (len(command) == 0 || command[0] == "uvx") {
		return nil, fmt.Errorf("running %s: refused under go test; pass a test index command or Preloaded", named)
	}
	if len(command) == 0 {
		command = DefaultIndexCommand
	}
	ctx, cancel := context.WithTimeout(ctx, IndexTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = root
	// A launcher such as uvx leaves its child holding the stdout pipe after the launcher is
	// killed at the timeout; without a delay Output waits on that pipe indefinitely.
	cmd.WaitDelay = IndexWaitDelay
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" && ctx.Err() != nil {
			detail = ctx.Err().Error()
		}
		return nil, fmt.Errorf("running %s: %w: %s", named, err, detail)
	}
	return out, nil
}

// ParseIndex reads an index document a caller already holds. A document that is not an
// index answers the same refusal ReadVantageIndex would, named after where it came from.
func ParseIndex(raw []byte, from string) VantageIndex {
	index, err := parseVantageIndex(raw)
	if err != nil {
		return VantageIndex{err: fmt.Errorf("reading %s: %w", from, err)}
	}
	return index
}

// IndexError is an index that could not be read, carrying why: every question asked of it
// refuses with that error, which the planner and the board answer as `questions-unknown`.
func IndexError(err error) VantageIndex {
	return VantageIndex{err: err}
}

// Preloaded is a VantageQuestions whose index was already read, so asking it a question
// starts no subprocess. The answers are the index's, exactly as if this source had run the
// command itself: a refused index still refuses every document.
func Preloaded(root string, index VantageIndex) *VantageQuestions {
	return &VantageQuestions{Root: root, read: true, index: index}
}

// parseVantageIndex reads the two things the answer needs out of the index document: the
// documents, and the tool's own refusal.
//
// A field that is missing is refused rather than read as empty. `{"index":{}}` is not a tree
// with no documents — it is not an index — and reading it as one would answer "no questions"
// for every item at once, which is exactly the failure this file exists to rule out.
func parseVantageIndex(raw []byte) (VantageIndex, error) {
	var document struct {
		Index *struct {
			Config struct {
				Stages map[string]string `json:"stages"`
			} `json:"config"`
			Refused   bool            `json:"refused"`
			Documents json.RawMessage `json:"documents"`
		} `json:"index"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return VantageIndex{}, err
	}
	if document.Index == nil {
		return VantageIndex{}, errors.New("it carries no index section")
	}
	if document.Index.Refused {
		return VantageIndex{}, errors.New("the tool refused the tree")
	}
	if len(document.Index.Documents) == 0 || string(document.Index.Documents) == "null" {
		return VantageIndex{}, errors.New("it carries no documents")
	}
	var entries []struct {
		Path      string       `json:"path"`
		Status    string       `json:"status"`
		Stage     string       `json:"stage"`
		DependsOn []Dependency `json:"dependsOn"`
		Questions []Question   `json:"questions"`
		LedgerIDs []string     `json:"ledgerIds"`
		AnchorIDs []string     `json:"ids"`
	}
	if err := json.Unmarshal(document.Index.Documents, &entries); err != nil {
		return VantageIndex{}, err
	}
	normalizedStages := make(map[string]string, len(document.Index.Config.Stages))
	for stageWord, role := range document.Index.Config.Stages {
		word := strings.ToUpper(strings.TrimSpace(stageWord))
		r := strings.ToLower(strings.TrimSpace(role))
		switch r {
		case StageRoleOpen, StageRoleReady, StageRoleBuilt, StageRoleDone:
			normalizedStages[word] = r
		}
	}
	documents := make(map[string][]Question, len(entries))
	ledger := make(map[string][]string, len(entries))
	anchorIDs := make(map[string][]string, len(entries))
	stageRoles := make(map[string]string, len(entries))
	statuses := make(map[string]string, len(entries))
	dependsOn := make(map[string][]Dependency, len(entries))
	for _, entry := range entries {
		key := cleanDocumentPath(entry.Path)
		documents[key] = entry.Questions
		ledger[key] = entry.LedgerIDs
		anchorIDs[key] = entry.AnchorIDs
		statuses[key] = entry.Status
		dependsOn[key] = entry.DependsOn
		if stage := strings.ToUpper(strings.TrimSpace(entry.Stage)); stage != "" {
			stageRoles[key] = normalizedStages[stage]
		}
	}
	return VantageIndex{
		documents:  documents,
		ledger:     ledger,
		anchorIDs:  anchorIDs,
		stageRoles: stageRoles,
		statuses:   statuses,
		dependsOn:  dependsOn,
		read:       true,
	}, nil
}

// WithoutQuestions answers the questions whose ids are not in ids, in the same order. A
// question the loop published for one item is that item's hold alone, so a reader drops
// the ids published for other items before asking FirstUnanswered.
func WithoutQuestions(questions []Question, ids []string) []Question {
	if len(ids) == 0 {
		return questions
	}
	kept := make([]Question, 0, len(questions))
	for _, question := range questions {
		if !slices.Contains(ids, question.ID) {
			kept = append(kept, question)
		}
	}
	return kept
}
